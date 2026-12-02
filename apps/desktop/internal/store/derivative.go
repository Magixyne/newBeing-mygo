package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/shopspring/decimal"
)

var currency = regexp.MustCompile(`^[A-Z0-9]{1,20}$`)

func contractKey(venue, settle string) (string, error) {
	if venue != "okx" && venue != "deribit" || !currency.MatchString(settle) {
		return "", errors.New("invalid derivatives account")
	}
	return venue + ":" + settle, nil
}

func (s *Store) ContractAccount(ctx context.Context, venue, settle string) (*engine.ContractAccount, error) {
	id, err := contractKey(venue, settle)
	if err != nil {
		return nil, err
	}
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	account, err := decode[engine.ContractAccount](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_contract_accounts WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &account, s.LiveAllowed(ctx)
}

func (s *Store) OpenContractAccount(ctx context.Context, venue, settle string, capital decimal.Decimal) (engine.ContractAccount, error) {
	id, err := contractKey(venue, settle)
	if err != nil {
		return engine.ContractAccount{}, err
	}
	if capital.Sign() <= 0 || capital.GreaterThan(decimal.NewFromInt(1e9)) {
		return engine.ContractAccount{}, errors.New("invalid initial Paper balance")
	}
	account := engine.ContractAccount{Venue: venue, Settle: settle, Available: capital, FeeRate: decimal.New(1, -3), Positions: []engine.ContractPosition{}}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		bytes, err := json.Marshal(account)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO desktop_contract_accounts VALUES (?,?) ON CONFLICT(id) DO NOTHING", id, bytes); err != nil {
			return err
		}
		account, err = decode[engine.ContractAccount](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_contract_accounts WHERE id=?", id))
		return err
	})
	return account, err
}

func (s *Store) ContractFill(ctx context.Context, i engine.Instrument, q engine.ContractQuote, o engine.ContractOrder) (engine.ContractAccount, engine.ContractFill, error) {
	id, err := contractKey(i.Venue, i.Settle)
	if err != nil {
		return engine.ContractAccount{}, engine.ContractFill{}, err
	}
	var account engine.ContractAccount
	var fill engine.ContractFill
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		var err error
		account, err = decode[engine.ContractAccount](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_contract_accounts WHERE id=?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("open an isolated Paper account first")
		}
		if err != nil {
			return err
		}
		fill, err = decode[engine.ContractFill](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_contract_fills WHERE account_id=? AND id=?", id, o.ID))
		if err == nil {
			prev := fill.ContractOrder
			if prev.ID != o.ID || prev.InstrumentID != o.InstrumentID || prev.Action != o.Action || prev.Side != o.Side ||
				prev.Leverage != o.Leverage || !prev.Quantity.Equal(o.Quantity) || !prev.Limit.Equal(o.Limit) {
				return errors.New("duplicate derivatives order ID has different terms")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		account, fill, err = engine.ExecuteContract(account, i, q, o, time.Now())
		if err != nil {
			return err
		}
		accountBytes, err := json.Marshal(account)
		if err != nil {
			return err
		}
		fillBytes, err := json.Marshal(fill)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE desktop_contract_accounts SET payload=? WHERE id=?", accountBytes, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_contract_fills VALUES (?,?,?)", id, o.ID, fillBytes)
		return err
	})
	return account, fill, err
}
