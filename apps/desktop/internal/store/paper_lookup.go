package store

import (
	"context"

	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func (s *Store) Preview(ctx context.Context, id string) (model.PaperPreview, error) {
	if err := s.LiveAllowed(ctx); err != nil {
		return model.PaperPreview{}, err
	}
	preview, err := decode[model.PaperPreview](s.db.QueryRowContext(ctx, `SELECT payload FROM desktop_previews WHERE id=?
		AND NOT EXISTS (SELECT 1 FROM desktop_replays WHERE finished=0)`, id))
	if blocked := s.LiveAllowed(ctx); blocked != nil {
		return model.PaperPreview{}, blocked
	}
	return preview, err
}
