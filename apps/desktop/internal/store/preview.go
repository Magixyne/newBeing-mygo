package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
	"github.com/shopspring/decimal"
)

type PaperPreview struct {
	ID         string          `json:"id"`
	Market     engine.Market   `json:"market"`
	Side       string          `json:"side"`
	Quantity   decimal.Decimal `json:"quantity"`
	Price      decimal.Decimal `json:"referencePrice"`
	Protection decimal.Decimal `json:"priceProtection"`
	Notional   decimal.Decimal `json:"estimatedNotional"`
	Fee        decimal.Decimal `json:"estimatedFee"`
	Status     string          `json:"status"`
	Created    int64           `json:"createdAt"`
	Expires    int64           `json:"expiresAt"`
	Fill       *engine.Fill    `json:"fill,omitempty"`
}

var ErrPriceMoved = errors.New("the public quote is outside your price protection")

func (d PaperPreview) price(q market.Quote, now time.Time) (decimal.Decimal, error) {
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

func (d PaperPreview) simulate(a *engine.SpotAccount, price decimal.Decimal, at int64) (engine.Fill, error) {
	if d.Side == "buy" && price.GreaterThan(d.Protection) || d.Side == "sell" && price.LessThan(d.Protection) {
		return engine.Fill{}, ErrPriceMoved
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

func (s *Store) CreatePreview(ctx context.Context, m engine.Market, side string, quantity decimal.Decimal, protection *decimal.Decimal, q market.Quote) (PaperPreview, error) {
	if err := market.Validate(m); err != nil {
		return PaperPreview{}, err
	}
	if side != "buy" && side != "sell" || quantity.Sign() <= 0 || quantity.Exponent() < -24 || quantity.Exponent() > 24 ||
		quantity.GreaterThan(decimal.NewFromInt(1_000_000)) {
		return PaperPreview{}, errors.New("invalid Paper order quantity or side")
	}
	now := time.Now()
	d := PaperPreview{ID: newID(), Market: m, Side: side, Quantity: quantity, Created: now.UnixMilli(), Expires: now.Add(5 * time.Minute).UnixMilli(), Status: "prepared"}
	_, settle, _ := strings.Cut(m.Symbol, "/")
	id, err := sharedID(m.Exchange, settle)
	if err != nil {
		return d, err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		price, err := d.price(q, time.Now())
		if err != nil {
			return err
		}
		d.Price, d.Protection = price, price
		if protection != nil {
			d.Protection = *protection
		}
		a, err := readSpot(ctx, tx, id)
		if err != nil {
			return err
		}
		fill, err := d.simulate(&a, price, now.UnixMilli())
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

func (s *Store) Previews(ctx context.Context) ([]PaperPreview, error) {
	return readLocalList[PaperPreview](ctx, s, "SELECT payload FROM desktop_previews WHERE json_extract(payload,'$.status')='prepared' AND json_extract(payload,'$.expiresAt')>? ORDER BY created_at DESC,id DESC LIMIT 30", time.Now().UnixMilli())
}

func (s *Store) ConfirmPreview(ctx context.Context, id string, quote market.Quote) (PaperPreview, engine.SpotAccount, error) {
	var d PaperPreview
	var account engine.SpotAccount
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		var err error
		d, err = decode[PaperPreview](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_previews WHERE id=?", id))
		if err != nil {
			return err
		}
		if quote.Market != d.Market {
			return errors.New("quote does not belong to the preview market")
		}
		_, settle, _ := strings.Cut(d.Market.Symbol, "/")
		key, err := sharedID(d.Market.Exchange, settle)
		if err != nil {
			return err
		}
		account, err = readSpot(ctx, tx, key)
		if err != nil || d.Status == "confirmed" {
			return err
		}
		now := time.Now()
		if d.Status != "prepared" || now.UnixMilli() >= d.Expires {
			return errors.New("this order review is no longer active")
		}
		price, err := d.price(quote, now)
		if err != nil {
			return err
		}
		fill, err := d.simulate(&account, price, now.UnixMilli())
		if err != nil {
			return err
		}
		if err := writeSpot(ctx, tx, account); err != nil {
			return err
		}
		d.Status, d.Fill = "confirmed", &fill
		return writePreview(ctx, tx, d)
	})
	return d, account, err
}

func (s *Store) DismissPreview(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		d, err := decode[PaperPreview](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_previews WHERE id=?", id))
		if err != nil || d.Status != "prepared" {
			return err
		}
		d.Status = "dismissed"
		return writePreview(ctx, tx, d)
	})
}

func writePreview(ctx context.Context, tx *sql.Tx, p PaperPreview) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE desktop_previews SET payload=? WHERE id=?", raw, p.ID)
	return err
}
