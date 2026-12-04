package postgres

import (
	"context"
	"time"
)

func (r *Repository) CommunityCursorKey(ctx context.Context) (key []byte, err error) {
	start := time.Now()
	err = r.DB.QueryRowContext(ctx, `SELECT key FROM reviews.list_cursor_key WHERE singleton`).Scan(&key)
	return key, r.safeOp("community_cursor_key", start, err)
}
