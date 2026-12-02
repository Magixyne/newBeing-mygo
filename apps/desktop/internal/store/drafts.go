package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type StrategyDraft struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Source      string         `json:"source"`
	Parameters  map[string]any `json:"parameters"`
	Revision    int            `json:"revision"`
	Updated     int64          `json:"updatedAt"`
	Executable  bool           `json:"executable"`
}

func (s *Store) Drafts(ctx context.Context) ([]StrategyDraft, error) {
	return readLocalList[StrategyDraft](ctx, s, "SELECT payload FROM desktop_settings WHERE key LIKE 'draft:%' ORDER BY key")
}
func (s *Store) Draft(ctx context.Context, id string) (StrategyDraft, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return StrategyDraft{}, err
	}
	d, err := decode[StrategyDraft](s.db.QueryRowContext(ctx, "SELECT payload FROM desktop_settings WHERE key=?", "draft:"+id))
	if err != nil {
		return d, err
	}
	return d, s.LiveAllowed(ctx)
}
func (s *Store) SaveDraft(ctx context.Context, d StrategyDraft) (StrategyDraft, error) {
	if strings.TrimSpace(d.Name) == "" || len(d.Name) > 160 || len(d.Source) > 64_000 || len(d.Description) > 1000 || len(d.Parameters) > 100 {
		return d, errors.New("invalid draft name, source, or parameter count")
	}
	if d.ID == "" {
		d.ID = "draft-" + newID()
	}
	if !(strings.HasPrefix(d.ID, "draft-") || strings.HasPrefix(d.ID, "custom-")) || len(d.ID) > 90 {
		return d, errors.New("invalid draft identity")
	}
	d.Executable = false
	d.Updated = time.Now().UnixMilli()
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := liveAllowed(ctx, tx); err != nil {
			return err
		}
		key := "draft:" + d.ID
		prior, err := decode[StrategyDraft](tx.QueryRowContext(ctx, "SELECT payload FROM desktop_settings WHERE key=?", key))
		switch {
		case err == nil && d.Revision != prior.Revision:
			return fmt.Errorf("draft version changed: %w", ErrConflict)
		case errors.Is(err, sql.ErrNoRows) && d.Revision != 0:
			return err
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		}
		d.Revision++
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO desktop_settings VALUES (?,?) ON CONFLICT(key) DO UPDATE SET payload=excluded.payload", key, raw)
		return err
	})
	return d, err
}
