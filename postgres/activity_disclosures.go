package postgres

import (
	"context"
	"time"

	m "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (r *Repository) ActivityDisclosureEntries(ctx context.Context, id string, limit int) ([]string, error) {
	target, day, e := m.ParseActivityID(id)
	if e != nil {
		return nil, e
	}
	if limit < 1 || limit > 100 {
		return nil, m.ErrInput
	}
	out, e := db.New(r.Pool).ListActivityDisclosureEntries(ctx, db.ListActivityDisclosureEntriesParams{
		Column1: target.Kind,
		Column2: target.ID,
		Column3: ts(day),
		Column4: ts(day.AddDate(0, 0, 1)),
		Limit:   int32(limit + 1),
	})
	if e != nil {
		return nil, safe(e)
	}
	if len(out) > limit {
		return nil, m.ErrUnavailable
	}
	return out, nil
}

func (t *transaction) ActivityDisclosureCandidates(ids []string) ([]m.Entry, error) {
	start := time.Now()
	rows, err := t.q.ListActivityDisclosureCandidates(t.ctx, ids)
	return decodeMany[m.Entry](t, "list", start, rows, err)
}
