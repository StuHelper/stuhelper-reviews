package postgres

import (
	"context"

	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RollbackActivityCalendar rebuilds UTC day contributions from the current
// review and vote facts. Run it as the schema owner with the application and
// relay stopped, then rebuild the search projection from the restored sources.
func RollbackActivityCalendar(ctx context.Context, pool *pgxpool.Pool) error {
	q := db.New(pool)
	exists, err := q.HasSetActivityTimezone(ctx)
	if err != nil {
		return safe(err)
	}
	if !exists {
		return nil
	}
	return safe(q.SetActivityTimezoneUTC(ctx))
}
