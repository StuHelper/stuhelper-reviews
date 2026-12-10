package postgres

import (
	"context"
	"time"

	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

// RecordClosureCompletion receives the durable completion fact from the host.
func (r *Repository) RecordClosureCompletion(ctx context.Context, owner, id string, at time.Time) error {
	return db.New(r.Pool).MarkClosureCompleted(ctx, db.MarkClosureCompletedParams{
		Column1: owner,
		Column2: id,
		Column3: ts(at),
	})
}

func (r *Repository) PruneClosureMarkers(ctx context.Context, limit int) (int64, error) {
	return db.New(r.Pool).PruneClosureMarkers(ctx, int32(limit))
}
