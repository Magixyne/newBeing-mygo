package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func sharedID(exchange, quote string) (string, error) {
	if !slices.Contains(model.Exchanges, exchange) || !currency.MatchString(quote) || len(quote) < 2 {
		return "", errors.New("invalid spot account settlement")
	}
	return "paper:shared-spot:v1:" + exchange + ":" + quote, nil
}

func (s *Store) SharedSpot(ctx context.Context, exchange, quote string) (*engine.SpotAccount, error) {
	return readLocal(ctx, s, func() (*engine.SpotAccount, error) {
		id, err := sharedID(exchange, quote)
		if err != nil {
			return nil, err
		}
		a, err := readSpotAccount(ctx, s.db, id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &a, nil
	})
}

func (s *Store) OpenSharedSpot(ctx context.Context, exchange, quote string) (engine.SpotAccount, error) {
	id, err := sharedID(exchange, quote)
	if err != nil {
		return engine.SpotAccount{}, err
	}
	a := engine.NewSpotAccount(id, exchange, quote, time.Now().UnixMilli())
	err = s.writeLive(ctx, func(tx *sql.Tx) error {
		raw, err := json.Marshal(a)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO desktop_shared_spot VALUES (?,?) ON CONFLICT(id) DO NOTHING", id, raw); err != nil {
			return err
		}
		a, err = readSpotAccount(ctx, tx, id)
		return err
	})
	return a, err
}

func readSpotState(ctx context.Context, q queryer, id string) (engine.SpotAccount, error) {
	a, err := decode[engine.SpotAccount](q.QueryRowContext(ctx, "SELECT payload FROM desktop_shared_spot WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return a, errors.New("open the spot Paper account for this settlement currency first")
	}
	if err == nil && a.ID != id {
		return engine.SpotAccount{}, errors.New("spot account identity mismatch")
	}
	return a, err
}

type spotJournal struct {
	Orders []engine.SpotOrder  `json:"orders"`
	Ledger []engine.SpotLedger `json:"ledger"`
}

type spotReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Each account and its journal are read from a single SQLite snapshot.
const spotAccountRows = `SELECT id, sequence, payload FROM (
	SELECT id, 0 AS sequence, payload FROM desktop_shared_spot
	UNION ALL SELECT account_id, sequence, payload FROM desktop_spot_journal
)`

func readSpotAccounts(ctx context.Context, q spotReader, query string, args ...any) ([]engine.SpotAccount, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	accounts := []engine.SpotAccount{}
	for rows.Next() {
		var id string
		var sequence int64
		var payload sql.RawBytes
		if err := rows.Scan(&id, &sequence, &payload); err != nil {
			return nil, err
		}
		if sequence == 0 {
			var a engine.SpotAccount
			if err := json.Unmarshal(payload, &a); err != nil {
				return nil, err
			}
			if a.ID != id {
				return nil, errors.New("spot account identity mismatch")
			}
			accounts = append(accounts, a)
			continue
		}
		if len(accounts) == 0 || accounts[len(accounts)-1].ID != id {
			return nil, errors.New("spot journal has no matching account")
		}
		var journal spotJournal
		if err := json.Unmarshal(payload, &journal); err != nil {
			return nil, err
		}
		a := &accounts[len(accounts)-1]
		a.Orders = append(a.Orders, journal.Orders...)
		a.Ledger = append(a.Ledger, journal.Ledger...)
	}
	return accounts, rows.Err()
}

func readSpotAccount(ctx context.Context, q spotReader, id string) (engine.SpotAccount, error) {
	accounts, err := readSpotAccounts(ctx, q, spotAccountRows+` WHERE id=? ORDER BY sequence`, id)
	if err != nil {
		return engine.SpotAccount{}, err
	}
	if len(accounts) == 0 {
		return engine.SpotAccount{}, sql.ErrNoRows
	}
	return accounts[0], nil
}

// The first fill moves legacy inline history into the journal. Subsequent
// writes carry only new entries. The account, journal and review commit together.
func writeSpot(ctx context.Context, tx *sql.Tx, account engine.SpotAccount) error {
	journal, err := json.Marshal(spotJournal{Orders: account.Orders, Ledger: account.Ledger})
	if err != nil {
		return err
	}
	account.Orders, account.Ledger = nil, nil
	raw, err := json.Marshal(account)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE desktop_shared_spot SET payload=? WHERE id=?", raw, account.ID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO desktop_spot_journal (account_id,payload) VALUES (?,?)", account.ID, journal)
	return err
}
