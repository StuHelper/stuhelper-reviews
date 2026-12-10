package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	m "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/internal/activityday"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

var _ m.ActivityReader = (*Repository)(nil)

type activityCursor struct {
	Version           int
	From, To          time.Time
	Limit             int
	After, Visibility string
	Epoch             int64
	Expires           time.Time
}

func (r *Repository) ReadActivity(ctx context.Context, id string) (m.Activity, error) {
	var d m.Activity
	if _, _, e := m.ParseActivityID(id); e != nil {
		return d, e
	}
	raw, e := db.New(r.Pool).GetActivityBucket(ctx, id)
	if e != nil {
		return d, safe(e)
	}
	if json.Unmarshal(raw, &d) != nil {
		return d, m.ErrUnavailable
	}
	return d, nil
}

func (r *Repository) ActivitySnapshot(ctx context.Context, fromDay, toDay time.Time, cursor string, limit int) ([]m.Activity, string, error) {
	out := []m.Activity{}
	if !m.ActivityDay(fromDay) || !m.ActivityDay(toDay) || limit < 1 || limit > 100 || len(cursor) > 16384 {
		return out, "", m.ErrInput
	}
	fromDay, toDay = activityday.Date(fromDay), activityday.Date(toDay)
	if !fromDay.Before(toDay) {
		return out, "", m.ErrInput
	}
	state := activityCursor{Version: 2, From: fromDay, To: toDay, Limit: limit, Expires: time.Now().Add(5 * time.Minute)}
	if cursor != "" {
		raw, e := base64.RawURLEncoding.DecodeString(cursor)
		if e != nil || json.Unmarshal(raw, &state) != nil || state.Version != 2 || !state.From.Equal(fromDay) || !state.To.Equal(toDay) || state.Limit != limit || state.After == "" || len(state.After) > 512 || state.Visibility == "" || !time.Now().Before(state.Expires) {
			return out, "", m.ErrInput
		}
	}
	tx, e := r.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, "", safe(e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	epoch, e := q.GetActivityRetentionEpoch(ctx)
	if e != nil {
		return out, "", safe(e)
	}
	if cursor == "" {
		state.Epoch = epoch
		if state.Visibility, e = q.GetCurrentSnapshot(ctx); e != nil {
			return out, "", safe(e)
		}
	} else if state.Epoch != epoch {
		return out, "", m.ErrUnavailable
	}
	if len(state.Visibility) > 8192 {
		return out, "", m.ErrUnavailable
	}
	rawRows, e := q.ListActivitySnapshot(ctx, db.ListActivitySnapshotParams{
		Column1: pgDate(fromDay),
		Column2: pgDate(toDay),
		Column3: state.After,
		Column4: state.Visibility,
		Limit:   int32(limit + 1),
	})
	if e != nil {
		return out, "", safe(e)
	}
	for _, raw := range rawRows {
		var d m.Activity
		if json.Unmarshal(raw, &d) != nil {
			return out, "", m.ErrUnavailable
		}
		out = append(out, d)
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		state.After = out[len(out)-1].ID
		raw, e := json.Marshal(state)
		if e != nil {
			return nil, "", m.ErrUnavailable
		}
		next = base64.RawURLEncoding.EncodeToString(raw)
	}
	if e = tx.Commit(ctx); e != nil {
		return nil, "", safe(e)
	}
	return out, next, nil
}

// PruneActivityHistory preserves the latest revision, including zero tombstones.
// Removing older versions invalidates cursors through the same-transaction epoch.
func (r *Repository) PruneActivityHistory(ctx context.Context, beforeDay time.Time, limit int) (int64, error) {
	if !m.ActivityDay(beforeDay) || limit < 1 || limit > 1000 {
		return 0, m.ErrInput
	}
	n, e := db.New(r.Pool).PruneActivityHistory(ctx, db.PruneActivityHistoryParams{
		Column1: pgDate(activityday.Date(beforeDay)),
		Limit:   int32(limit),
	})
	return n, safe(e)
}
