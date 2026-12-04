package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
	"github.com/shopspring/decimal"
)

func previewPrice(d *model.PaperPreview, q model.Quote, now time.Time) (decimal.Decimal, error) {
	if q.Market != d.Market {
		return decimal.Zero, errors.New("quote does not belong to the preview market")
	}
	at := q.FreshnessTime()
	if now.Before(at) || now.Sub(at) > 10*time.Second || q.Bid.Sign() <= 0 || q.Ask.LessThan(q.Bid) {
		return decimal.Zero, errors.New("the public bid/ask is unavailable or has expired")
	}
	if d.Side == "buy" {
		return q.Ask, nil
	}
	return q.Bid, nil
}

func simulatePreview(d *model.PaperPreview, a *engine.SpotAccount, price decimal.Decimal, at int64) (engine.Fill, error) {
	if d.Side == "buy" && price.GreaterThan(d.Protection) || d.Side == "sell" && price.LessThan(d.Protection) {
		return engine.Fill{}, model.ErrPriceMoved
	}
	_, _, err := a.Reserve(engine.SpotIntent{ID: d.ID, Symbol: d.Market.Symbol, Side: d.Side, Quantity: d.Quantity, Protection: d.Protection}, at)
	if err != nil {
		return engine.Fill{}, err
	}
	order, err := a.Settle(d.ID, price, at)
	if err != nil {
		return engine.Fill{}, err
	}
	if order.Fill == nil {
		return engine.Fill{}, errors.New(order.Detail)
	}
	return *order.Fill, nil
}

func (s *Store) CreatePreview(ctx context.Context, m engine.Market, side string, quantity decimal.Decimal, protection *decimal.Decimal, q model.Quote) (model.PaperPreview, error) {
	if err := model.ValidateMarket(m); err != nil {
		return model.PaperPreview{}, err
	}
	if side != "buy" && side != "sell" || quantity.Sign() <= 0 || quantity.Exponent() < -24 || quantity.Exponent() > 24 ||
		quantity.GreaterThan(decimal.NewFromInt(1_000_000)) {
		return model.PaperPreview{}, errors.New("invalid Paper order quantity or side")
	}
	now := time.Now()
	d := model.PaperPreview{ID: newID(), Market: m, Side: side, Quantity: quantity, Created: now.UnixMilli(), Expires: now.Add(5 * time.Minute).UnixMilli(), Status: "prepared"}
	_, settle, _ := strings.Cut(m.Symbol, "/")
	id, err := sharedID(m.Exchange, settle)
	if err != nil {
		return d, err
	}
	err = s.writeLive(ctx, func(tx *sql.Tx) error {
		price, err := previewPrice(&d, q, time.Now())
		if err != nil {
			return err
		}
		d.Price, d.Protection = price, price
		if protection != nil {
			d.Protection = *protection
		}
		a, err := readSpotState(ctx, tx, id)
		if err != nil {
			return err
		}
		fill, err := simulatePreview(&d, &a, price, now.UnixMilli())
		if err != nil {
			return err
		}
		d.Notional, d.Fee = quantity.Mul(price).Round(8), fill.Fee
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_previews VALUES (?,?,?)", d.ID, d.Created, raw)
		return err
	})
	return d, err
}

func (s *Store) Previews(ctx context.Context) ([]model.PaperPreview, error) {
	return readLocalList[model.PaperPreview](ctx, s, "SELECT payload FROM desktop_previews WHERE json_extract(payload,'$.status')='prepared' AND json_extract(payload,'$.expiresAt')>? ORDER BY created_at DESC,id DESC LIMIT 30", time.Now().UnixMilli())
}

func (s *Store) ConfirmPreview(ctx context.Context, id string, quote model.Quote) (model.PaperPreview, engine.SpotAccount, error) {
	return s.confirmPreview(ctx, id, quote, true)
}

// ConfirmPreviewReceipt returns the durable fill without reading wallet history.
func (s *Store) ConfirmPreviewReceipt(ctx context.Context, id string, quote model.Quote) (model.PaperPreview, error) {
	preview, _, err := s.confirmPreview(ctx, id, quote, false)
	if err != nil {
		return model.PaperPreview{}, err
	}
	return preview, nil
}

func (s *Store) confirmPreview(ctx context.Context, id string, quote model.Quote, includeHistory bool) (model.PaperPreview, engine.SpotAccount, error) {
	var d model.PaperPreview
	var account engine.SpotAccount
	err := s.writeLive(ctx, func(tx *sql.Tx) error {
		var err error
		d, err = decode[model.PaperPreview](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_previews WHERE id=?", id))
		if err != nil {
			return err
		}
		if quote.Market != d.Market {
			return errors.New("quote does not belong to the preview market")
		}
		if !includeHistory && d.Status == "confirmed" {
			return nil
		}
		_, settle, _ := strings.Cut(d.Market.Symbol, "/")
		key, err := sharedID(d.Market.Exchange, settle)
		if err != nil {
			return err
		}
		if d.Status == "confirmed" {
			account, err = readSpotAccount(ctx, tx, key)
			return err
		}
		account, err = readSpotState(ctx, tx, key)
		if err != nil {
			return err
		}
		now := time.Now()
		if d.Status != "prepared" || now.UnixMilli() >= d.Expires {
			return errors.New("this order review is no longer active")
		}
		price, err := previewPrice(&d, quote, now)
		if err != nil {
			return err
		}
		fill, err := simulatePreview(&d, &account, price, now.UnixMilli())
		if err != nil {
			return err
		}
		if err := writeSpot(ctx, tx, account); err != nil {
			return err
		}
		d.Status, d.Fill = "confirmed", &fill
		if err := writePreview(ctx, tx, d); err != nil {
			return err
		}
		if includeHistory {
			account, err = readSpotAccount(ctx, tx, key)
		}
		return err
	})
	return d, account, err
}

func (s *Store) DismissPreview(ctx context.Context, id string) error {
	return s.writeLive(ctx, func(tx *sql.Tx) error {
		d, err := decode[model.PaperPreview](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_previews WHERE id=?", id))
		if err != nil || d.Status != "prepared" {
			return err
		}
		d.Status = "dismissed"
		return writePreview(ctx, tx, d)
	})
}

func writePreview(ctx context.Context, tx *sql.Tx, p model.PaperPreview) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE desktop_previews SET payload=? WHERE id=?", raw, p.ID)
	return err
}
