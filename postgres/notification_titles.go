package postgres

import (
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (t *transaction) NotificationCandidates(ids []string, school string, now time.Time) ([]r.NotificationCandidate, error) {
	start := time.Now()
	rows, err := t.q.ListNotificationCandidates(t.ctx, db.ListNotificationCandidatesParams{
		Column1:   ids,
		SchoolID:  school,
		ExpiresAt: ts(now),
	})
	return decodeMany[r.NotificationCandidate](t, "list", start, rows, err)
}
