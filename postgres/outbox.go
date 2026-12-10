package postgres

import (
	"context"
	"encoding/json"
	"time"

	"github.com/StuHelper/stuhelper-platform/outbox"
	m "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

var _ m.OutboxInspector = (*Repository)(nil)

func (r *Repository) PruneOutbox(ctx context.Context, before time.Time, limit int) (int64, error) {
	if before.IsZero() || limit < 1 || limit > 1000 {
		return 0, m.ErrInput
	}
	n, e := db.New(r.Pool).PruneOutbox(ctx, db.PruneOutboxParams{
		Column1: ts(before),
		Column2: int32(limit),
	})
	return n, safe(e)
}

func (r *Repository) OutboxMetrics(ctx context.Context) (m.OutboxStats, error) {
	start := time.Now()
	q := r.outboxQueue()
	if q == nil {
		return m.OutboxStats{}, m.ErrUnavailable
	}
	stats, err := q.BacklogStats(ctx, r.Pool)
	if err != nil {
		return m.OutboxStats{}, r.safeOp(ctx, "outbox_metrics", start, err)
	}
	return m.OutboxStats{
		PendingCount:    stats.PendingCount,
		OldestPendingAt: stats.OldestPendingAt,
	}, nil
}

func (t *transaction) saveEnvelope(v m.Envelope) error {
	if v.SpecVersion != "1.0" || v.Source != "reviews" || v.ID == "" || len(v.ID) > 200 || v.Subject == "" || len(v.Subject) > 512 || v.Type == "" || v.Time.IsZero() {
		return m.ErrInput
	}
	q := t.repo.outboxQueue()
	if q == nil {
		return m.ErrUnavailable
	}
	var rev struct {
		Revision int64 `json:"revision"`
	}
	_ = json.Unmarshal(v.Data, &rev)
	if rev.Revision < 1 {
		rev.Revision = 1
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return m.ErrInput
	}
	start := time.Now()
	if _, err := q.Enqueue(t.ctx, t.tx, outbox.Event{
		Topic:       v.Type,
		AggregateID: v.Subject,
		Revision:    rev.Revision,
		Payload:     raw,
	}); err != nil {
		return t.repo.safeOp(t.ctx, "save", start, err)
	}
	return nil
}
