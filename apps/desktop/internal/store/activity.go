package store

import (
	"context"
	"encoding/json"

	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func (s *Store) Activity(ctx context.Context) (model.WorkspaceActivity, error) {
	var out model.WorkspaceActivity
	var navigation []byte
	// The cursor and navigation request come from the same SQLite snapshot.
	// Polling never deserializes the revealed history or returns navigation during Replay.
	err := s.db.QueryRowContext(ctx, `SELECT
		CASE WHEN r.id IS NULL THEN COALESCE(n.payload,'{}') ELSE '{}' END,
		COALESCE(r.id,''), COALESCE(json_extract(r.payload,'$.revision'),0)
		FROM (SELECT 1) LEFT JOIN desktop_settings n ON n.key='navigation'
		LEFT JOIN desktop_replays r ON r.finished=0`).Scan(&navigation, &out.ReplayID, &out.ReplayRevision)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(navigation, &out.Navigation)
}
