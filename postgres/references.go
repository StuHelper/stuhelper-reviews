package postgres

import (
	"time"

	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (t *transaction) OwnedReferences(subject string, ids []string, now time.Time) ([]string, error) {
	out, err := t.q.ListOwnedReferences(t.ctx, db.ListOwnedReferencesParams{
		Owner:     subject,
		Column2:   ids,
		ExpiresAt: ts(now),
	})
	return out, safe(err)
}
