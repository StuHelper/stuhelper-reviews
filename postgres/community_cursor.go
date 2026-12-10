package postgres

import (
	"context"
	"time"

	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (r *Repository) CommunityCursorKey(ctx context.Context) (key []byte, err error) {
	start := time.Now()
	key, err = db.New(r.Pool).GetCommunityCursorKey(ctx)
	return key, r.safeOp(ctx, "community_cursor_key", start, err)
}
