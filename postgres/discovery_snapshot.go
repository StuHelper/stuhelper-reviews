package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	c "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

var _ c.DiscoverySource = (*Repository)(nil)

type discoveryCursor struct {
	Visibility string
	Epoch      int64
	After      string
	Expires    time.Time
}

// DiscoverySnapshot preserves object versions using transaction visibility on
// immutable history. Retention invalidates existing cursors, never silently resets.
func (r *Repository) DiscoverySnapshot(ctx context.Context, cursor string, limit int) (out c.DiscoveryPage, err error) {
	out.Items = []c.DiscoveryDocument{}
	if limit < 1 || limit > 100 || len(cursor) > 16384 {
		return out, c.ErrInput
	}
	state := discoveryCursor{}
	if cursor != "" {
		b, e := base64.RawURLEncoding.DecodeString(cursor)
		if e != nil || json.Unmarshal(b, &state) != nil || (state.After == "" || len(state.After) > 200) || state.Visibility == "" || !time.Now().Before(state.Expires) {
			return out, c.ErrInput
		}
	}
	tx, e := r.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, safe(e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	epoch, e := q.GetDiscoveryRetentionEpoch(ctx)
	if e != nil {
		return out, safe(e)
	}
	if cursor == "" {
		state.Epoch = epoch
		state.Expires = time.Now().Add(5 * time.Minute)
		if state.Visibility, e = q.GetCurrentSnapshot(ctx); e != nil {
			return out, safe(e)
		}
	} else if epoch != state.Epoch {
		return out, c.ErrUnavailable
	}
	if len(state.Visibility) > 8192 || strings.ContainsAny(state.Visibility, "\n\r") {
		return out, c.ErrUnavailable
	}
	t := &transaction{tx: tx, q: q, ctx: ctx, repo: r}
	start := time.Now()
	rawRows, e := q.ListDiscoverySnapshot(ctx, db.ListDiscoverySnapshotParams{
		Column1: state.Visibility,
		Column2: state.After,
		Limit:   int32(limit + 1),
	})
	rows, e := decodeMany[c.DiscoveryDocument](t, "list", start, rawRows, e)
	if e != nil {
		return out, e
	}
	if len(rows) > limit {
		rows = rows[:limit]
		state.After = rows[len(rows)-1].Target.ID
		b, e := json.Marshal(state)
		if e != nil {
			return out, c.ErrUnavailable
		}
		out.Next = base64.RawURLEncoding.EncodeToString(b)
	}
	out.Items = rows
	return out, safe(tx.Commit(ctx))
}
