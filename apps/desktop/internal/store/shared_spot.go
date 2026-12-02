package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
)

func sharedID(exchange, quote string) (string, error) {
	if !slices.Contains(market.Exchanges, exchange) || !currency.MatchString(quote) || len(quote) < 2 {
		return "", errors.New("invalid spot account settlement")
	}
	return "paper:shared-spot:v1:" + exchange + ":" + quote, nil
}

func (s *Store) SharedSpot(ctx context.Context, exchange, quote string) (*engine.SpotAccount, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	id, err := sharedID(exchange, quote)
	if err != nil {
		return nil, err
	}
	a, err := decode[engine.SpotAccount](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_shared_spot WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, s.LiveAllowed(ctx)
	}
	if err != nil {
		return nil, err
	}
	return &a, s.LiveAllowed(ctx)
}

func (s *Store) OpenSharedSpot(ctx context.Context, exchange, quote string) (engine.SpotAccount, error) {
	id, err := sharedID(exchange, quote)
	if err != nil {
		return engine.SpotAccount{}, err
	}
	a := engine.NewSpotAccount(id, exchange, quote, time.Now().UnixMilli())
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		raw, err := json.Marshal(a)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO desktop_shared_spot VALUES (?,?) ON CONFLICT(id) DO NOTHING", id, raw); err != nil {
			return err
		}
		a, err = decode[engine.SpotAccount](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_shared_spot WHERE id=?", id))
		return err
	})
	return a, err
}

func readSpot(ctx context.Context, q queryer, id string) (engine.SpotAccount, error) {
	a, err := decode[engine.SpotAccount](q.QueryRowContext(ctx, "SELECT payload FROM desktop_shared_spot WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return a, errors.New("open the spot Paper account for this settlement currency first")
	}
	return a, err
}

func writeSpot(ctx context.Context, tx *sql.Tx, account engine.SpotAccount) error {
	raw, err := json.Marshal(account)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE desktop_shared_spot SET payload=? WHERE id=?", raw, account.ID)
	return err
}
