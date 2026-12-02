package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/SwufeFox/newBeing/desktop/internal/engine"
	"github.com/SwufeFox/newBeing/desktop/internal/market"
)

type Preferences struct {
	Language  string  `json:"language,omitempty"`
	Inspector float32 `json:"inspectorWidth"`
	Watchlist float32 `json:"watchlistWidth"`
	Contrast  bool    `json:"alternateDirectionColors"`
}

func (s *Store) Preferences(ctx context.Context) (Preferences, error) {
	p, err := decode[Preferences](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_settings WHERE key='preferences'"))
	if errors.Is(err, sql.ErrNoRows) {
		return Preferences{Inspector: 310, Watchlist: 188}, nil
	}
	return p, err
}
func (s *Store) SavePreferences(ctx context.Context, p Preferences) error {
	if p.Language != "" && p.Language != "en" && p.Language != "zh-CN" {
		return errors.New("unsupported interface language")
	}
	if p.Inspector < 240 || p.Inspector > 500 || p.Watchlist < 140 || p.Watchlist > 280 {
		return errors.New("invalid pane dimensions")
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO desktop_settings VALUES ('preferences',?) ON CONFLICT(key) DO UPDATE SET payload=excluded.payload", raw)
	return err
}

func defaultWatchlist(exchange string) []string {
	quote := "USDT"
	if exchange == "coinbaseexchange" || exchange == "kraken" {
		quote = "USD"
	}
	return []string{"BTC/" + quote, "ETH/" + quote, "SOL/" + quote}
}
func readWatchlist(ctx context.Context, q queryer, exchange string) ([]string, error) {
	items, err := decode[[]string](q.QueryRowContext(ctx, "SELECT payload FROM desktop_settings WHERE key=?", "watchlist:"+exchange))
	if errors.Is(err, sql.ErrNoRows) {
		return defaultWatchlist(exchange), nil
	}
	return items, err
}
func (s *Store) Watchlist(ctx context.Context, exchange string) ([]string, error) {
	if !slices.Contains(market.Exchanges, exchange) {
		return nil, errors.New("unsupported watchlist venue")
	}
	if err := s.LiveAllowed(ctx); err != nil {
		return nil, err
	}
	items, err := readWatchlist(ctx, s.db, exchange)
	if err != nil {
		return nil, err
	}
	return items, s.LiveAllowed(ctx)
}

func (s *Store) EditWatchlist(ctx context.Context, exchange, pair, action string) ([]string, error) {
	if err := market.Validate(engine.Market{Exchange: exchange, Symbol: pair, Timeframe: "15m"}); err != nil {
		return nil, err
	}
	var items []string
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		var err error
		items, err = readWatchlist(ctx, tx, exchange)
		if err != nil {
			return err
		}
		i := slices.Index(items, pair)
		switch action {
		case "add":
			if i >= 0 {
				return nil
			}
			if len(items) >= 200 {
				return errors.New("watchlist already contains 200 pairs")
			}
			items = append(items, pair)
		case "remove":
			if i >= 0 {
				items = slices.Delete(items, i, i+1)
			}
		case "up", "down":
			offset := -1
			if action == "down" {
				offset = 1
			}
			if other := i + offset; i >= 0 && other >= 0 && other < len(items) {
				items[i], items[other] = items[other], items[i]
			}
		default:
			return errors.New("unsupported watchlist change")
		}
		raw, err := json.Marshal(items)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_settings VALUES (?,?) ON CONFLICT(key) DO UPDATE SET payload=excluded.payload", "watchlist:"+exchange, raw)
		return err
	})
	return items, err
}

func ExportWatchlist(exchange string, symbols []string) (string, error) {
	if !slices.Contains(market.Exchanges, exchange) {
		return "", errors.New("unsupported export venue")
	}
	prefix := strings.ToUpper(exchange)
	if exchange == "coinbaseexchange" {
		prefix = "COINBASE"
	}
	out := make([]string, 0, len(symbols))
	for _, pair := range symbols {
		if err := market.Validate(engine.Market{Exchange: exchange, Symbol: pair, Timeframe: "15m"}); err != nil {
			return "", err
		}
		out = append(out, prefix+":"+strings.ReplaceAll(pair, "/", ""))
	}
	return strings.Join(out, ","), nil
}

type Navigation struct {
	ID        string `json:"id"`
	Workspace string `json:"workspace"`
	ResultID  string `json:"resultId,omitempty"`
	ReplayID  string `json:"replayId,omitempty"`
	At        int64  `json:"requestedAt"`
}

func (s *Store) Navigation(ctx context.Context) (Navigation, error) {
	n, err := decode[Navigation](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_settings WHERE key='navigation'"))
	if errors.Is(err, sql.ErrNoRows) {
		return Navigation{}, nil
	}
	return n, err
}
func (s *Store) RequestNavigation(ctx context.Context, n Navigation) (Navigation, error) {
	if n.Workspace == "backtest" {
		n.Workspace = "research"
	}
	if !slices.Contains([]string{"markets", "research", "replay", "derivatives", "arbitrage"}, n.Workspace) {
		return n, errors.New("unknown workspace")
	}
	n.ID, n.At = newID(), time.Now().UnixMilli()
	err := s.write(ctx, func(tx *sql.Tx) error {
		if n.Workspace == "replay" {
			var id string
			err := tx.QueryRowContext(ctx, "SELECT id FROM desktop_replays WHERE finished=0").Scan(&id)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && n.ReplayID != "" && n.ReplayID != id) {
				return errors.New("only the active frozen replay can be opened")
			}
			if err != nil {
				return err
			}
			n.ReplayID, n.ResultID = id, ""
		} else if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		if n.ResultID != "" {
			var exists bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM desktop_results WHERE id=?)", n.ResultID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return errors.New("saved result not found")
			}
		}
		raw, err := json.Marshal(n)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_settings VALUES ('navigation',?) ON CONFLICT(key) DO UPDATE SET payload=excluded.payload", raw)
		return err
	})
	return n, err
}
