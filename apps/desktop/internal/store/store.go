package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
	_ "modernc.org/sqlite"
)

var (
	ErrReplay   = errors.New("finish the active Replay before accessing public market data, research or normal Paper")
	ErrNoNext   = errors.New("the frozen dataset has no further bars")
	ErrConflict = errors.New("replay changed in another window; reload and try again")
)

//go:embed arbitrage.sql
var arbitrageSchema string

type Store struct {
	db *sql.DB
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(dir, "newbeing-v2.sqlite"))
	if err != nil {
		return nil, err
	}
	// Use SQLite URI parameters on every connection, including connections
	// opened after a busy error, with an immediate lock for every mutation.
	file := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	file.RawQuery = "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_txlock=immediate"
	db, err := sql.Open("sqlite", file.String())
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS desktop_settings (key TEXT PRIMARY KEY, payload BLOB NOT NULL);
		CREATE TABLE IF NOT EXISTS desktop_datasets (id TEXT PRIMARY KEY, payload BLOB NOT NULL);
		CREATE TABLE IF NOT EXISTS desktop_results (
			id TEXT PRIMARY KEY, dataset_id TEXT NOT NULL REFERENCES desktop_datasets(id),
			created_at INTEGER NOT NULL, payload BLOB NOT NULL
		);
		CREATE TABLE IF NOT EXISTS desktop_evaluations (
			id TEXT PRIMARY KEY, dataset_id TEXT NOT NULL REFERENCES desktop_datasets(id),
			created_at INTEGER NOT NULL, payload BLOB NOT NULL
		);
		CREATE TABLE IF NOT EXISTS desktop_sweeps (
			id TEXT PRIMARY KEY, dataset_id TEXT NOT NULL REFERENCES desktop_datasets(id),
			created_at INTEGER NOT NULL, payload BLOB NOT NULL
		);
		CREATE TABLE IF NOT EXISTS desktop_replays (
			id TEXT PRIMARY KEY, dataset_id TEXT NOT NULL REFERENCES desktop_datasets(id),
			finished INTEGER NOT NULL CHECK(finished IN (0,1)), payload BLOB NOT NULL
		);
		CREATE UNIQUE INDEX IF NOT EXISTS desktop_replays_active ON desktop_replays(finished) WHERE finished=0;
		CREATE TABLE IF NOT EXISTS desktop_contract_accounts (id TEXT PRIMARY KEY, payload BLOB NOT NULL);
		CREATE TABLE IF NOT EXISTS desktop_contract_fills (
			account_id TEXT NOT NULL REFERENCES desktop_contract_accounts(id),
			id TEXT NOT NULL, payload BLOB NOT NULL, PRIMARY KEY (account_id,id)
		);
		CREATE TABLE IF NOT EXISTS desktop_previews (id TEXT PRIMARY KEY, created_at INTEGER NOT NULL, payload BLOB NOT NULL);
		CREATE TABLE IF NOT EXISTS desktop_shared_spot (id TEXT PRIMARY KEY, payload BLOB NOT NULL);
	` + arbitrageSchema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) write(ctx context.Context, do func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := do(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func liveAllowed(ctx context.Context, q queryer) error {
	var active bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM desktop_replays WHERE finished=0)").Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrReplay
	}
	return nil
}

func (s *Store) LiveAllowed(ctx context.Context) error { return liveAllowed(ctx, s.db) }

func decode[T any](row *sql.Row) (T, error) {
	var value T
	var payload []byte
	if err := row.Scan(&payload); err != nil {
		return value, err
	}
	err := json.Unmarshal(payload, &value)
	return value, err
}

func (s *Store) Market(ctx context.Context) (engine.Market, error) {
	m, err := decode[engine.Market](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_settings WHERE key='market'"))
	if errors.Is(err, sql.ErrNoRows) {
		return engine.Market{Exchange: "binance", Symbol: "BTC/USDT", Timeframe: "15m"}, nil
	}
	return m, err
}

func (s *Store) SetMarket(ctx context.Context, m engine.Market) error {
	if err := market.Validate(m); err != nil {
		return err
	}
	payload, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO desktop_settings VALUES ('market',?) ON CONFLICT(key) DO UPDATE SET payload=excluded.payload", payload)
		return err
	})
}

type Dataset struct {
	engine.Market
	History market.History `json:"history"`
}

func datasetID(payload []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(payload)) }

func putDataset(ctx context.Context, tx *sql.Tx, data Dataset) (string, error) {
	payload, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	id := datasetID(payload)
	_, err = tx.ExecContext(ctx, "INSERT INTO desktop_datasets VALUES (?,?) ON CONFLICT(id) DO NOTHING", id, payload)
	return id, err
}

func getDataset(ctx context.Context, q queryer, id string) (Dataset, error) {
	var payload []byte
	if err := q.QueryRowContext(ctx, "SELECT payload FROM desktop_datasets WHERE id=?", id).Scan(&payload); err != nil {
		return Dataset{}, err
	}
	if datasetID(payload) != id {
		return Dataset{}, errors.New("frozen candle dataset failed digest verification")
	}
	var data Dataset
	err := json.Unmarshal(payload, &data)
	return data, err
}

func (s *Store) SaveResult(ctx context.Context, data Dataset, result engine.Result) (engine.Result, error) {
	if data.Market != result.Market {
		return engine.Result{}, errors.New("result and dataset markets differ")
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		id, err := putDataset(ctx, tx, data)
		if err != nil {
			return err
		}
		result, err = putResult(ctx, tx, id, result)
		return err
	})
	return result, err
}

func (s *Store) Results(ctx context.Context) ([]engine.Result, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT payload FROM desktop_results
		WHERE NOT EXISTS (SELECT 1 FROM desktop_replays WHERE finished=0)
		AND json_extract(payload, '$.segment') IS NULL
		ORDER BY created_at DESC, id DESC LIMIT 30`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results := []engine.Result{}
	for rows.Next() {
		var payload []byte
		var result engine.Result
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(payload, &result); err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, rows.Err()
}

func (s *Store) ResearchDataset(ctx context.Context, id string) (Dataset, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return Dataset{}, err
	}
	data, err := getDataset(ctx, s.db, id)
	if err != nil {
		return Dataset{}, err
	}
	return data, s.LiveAllowed(ctx)
}

func (s *Store) StartReplay(ctx context.Context, data Dataset, cutoff time.Time) (engine.Replay, error) {
	interval := market.Interval(data.Timeframe)
	if interval <= 0 || cutoff.After(time.Now()) {
		return engine.Replay{}, errors.New("invalid timeframe or future Replay cutoff")
	}
	bars := data.History.Bars
	if err := engine.ValidateHistory(bars, interval.Milliseconds()); err != nil {
		return engine.Replay{}, err
	}
	if bars[len(bars)-1].Timestamp > time.Now().UnixMilli()-interval.Milliseconds() {
		return engine.Replay{}, errors.New("Replay dataset contains a forming or future candle")
	}
	revealed := 0
	for revealed < len(bars) && bars[revealed].Timestamp <= cutoff.UnixMilli()-interval.Milliseconds() {
		revealed++
	}
	if revealed < 2 || revealed == len(bars) {
		return engine.Replay{}, errors.New("cutoff must leave at least two completed seed bars and one hidden bar in the selected history")
	}
	replay, err := engine.NewReplay(data.Market, bars[:revealed], interval)
	if err != nil {
		return replay, err
	}
	replay.ID = newID()
	replay.Source = data.History.Source
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		id, err := putDataset(ctx, tx, data)
		if err != nil {
			return err
		}
		replay.DatasetID = id
		payload, err := json.Marshal(replay)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_replays VALUES (?,?,0,?)", replay.ID, id, payload)
		return err
	})
	return replay, err
}

func (s *Store) ActiveReplay(ctx context.Context) (*engine.Replay, error) {
	replay, err := decode[engine.Replay](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_replays WHERE finished=0"))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &replay, err
}

type ReplayCommand struct {
	Action      string
	Order       engine.ReplayOrder
	CancelID    string
	Notes       string
	Tags        []string
	SaveJournal bool
}

func (s *Store) ReplayCommand(ctx context.Context, id string, revision int, cmd ReplayCommand) (engine.Replay, error) {
	var replay engine.Replay
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		replay, err = decode[engine.Replay](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_replays WHERE id=? AND finished=0", id))
		if errors.Is(err, sql.ErrNoRows) || err == nil && replay.Revision != revision {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		switch cmd.Action {
		case "step":
			data, err := getDataset(ctx, tx, replay.DatasetID)
			if err != nil {
				return err
			}
			bars, cursor := data.History.Bars, len(replay.Bars)
			if cursor >= len(bars) {
				return ErrNoNext
			}
			if err := replay.Reveal(bars[cursor], market.Interval(replay.Timeframe)); err != nil {
				return err
			}
		case "order":
			if err := replay.Submit(cmd.Order); err != nil {
				return err
			}
		case "cancel":
			if err := replay.Cancel(cmd.CancelID); err != nil {
				return err
			}
		case "journal":
			if err := replay.Journal(cmd.Notes, cmd.Tags); err != nil {
				return err
			}
		case "finish":
			if cmd.SaveJournal {
				if err := replay.Journal(cmd.Notes, cmd.Tags); err != nil {
					return err
				}
			}
			replay.Finish()
		default:
			return errors.New("unsupported replay action")
		}
		replay.Revision++
		payload, err := json.Marshal(replay)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE desktop_replays SET payload=?, finished=? WHERE id=?", payload, replay.Finished, id)
		return err
	})
	if err != nil {
		return engine.Replay{}, err
	}
	return replay, nil
}
