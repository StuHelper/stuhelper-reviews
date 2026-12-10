package postgres

import (
	"context"

	reviews "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/internal/activityday"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

// CheckRuntime rejects migration identities and privileges crossing module schemas.
func (r *Repository) CheckRuntime(ctx context.Context) error {
	unsafe, err := db.New(r.Pool).CheckRuntime(ctx, activityday.Zone)
	if err != nil || unsafe {
		return reviews.ErrUnavailable
	}
	return nil
}
