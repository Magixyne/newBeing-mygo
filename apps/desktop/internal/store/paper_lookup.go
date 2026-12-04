package store

import (
	"context"

	"github.com/SwufeFox/newBeing/desktop/internal/model"
)

func (s *Store) Preview(ctx context.Context, id string) (model.PaperPreview, error) {
	return readLocalJSON[model.PaperPreview](ctx, s, `SELECT payload FROM desktop_previews WHERE id=?
		AND NOT EXISTS (SELECT 1 FROM desktop_replays WHERE finished=0)`, id)
}
