package postgres

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"

	sq "github.com/Masterminds/squirrel"
	a "github.com/StuHelper/stuhelper-reviews/auditquery"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

var _ a.Reader = (*Repository)(nil)

var psql = sq.StatementBuilder.PlaceholderFormat(sq.Dollar)

func existsSubquery(b sq.SelectBuilder) sq.Sqlizer {
	return b.Prefix("EXISTS(").Suffix(")")
}

func auditText(v string, n int) bool {
	return len(v) <= n && !strings.ContainsFunc(v, unicode.IsControl)
}

// ReadAudit reads only explicitly projected fields inside a repeatable-read
// transaction. Visibility excludes late commits; epoch invalidates changed data.
func (r *Repository) ReadAudit(ctx context.Context, q a.Request) (out a.Batch, err error) {
	out.Records = []a.Record{}
	if q.Limit < 1 || q.Limit > 101 || len(q.Scopes) > 1000 || q.Until.IsZero() || (!q.From.IsZero() && !q.From.Before(q.Until)) || len(q.Snapshot) > 256 {
		return out, a.ErrInvalid
	}
	for _, v := range []string{q.Actor, q.Target} {
		if !auditText(v, 2048) {
			return out, a.ErrInvalid
		}
	}
	if !auditText(q.Action, 128) {
		return out, a.ErrInvalid
	}
	for _, s := range q.Scopes {
		for _, v := range []string{s.School, s.Group, s.Module} {
			if v == "" || !auditText(v, 256) {
				return out, a.ErrInvalid
			}
		}
	}
	if q.Before != nil && (q.Before.Time.IsZero() || q.Before.ID == "" || !auditText(q.Before.ID, 256) || q.Before.Source == "" || !auditText(q.Before.Source, 64)) {
		return out, a.ErrInvalid
	}
	defer func() {
		if err != nil && err != a.ErrInvalid {
			if ctx.Err() != nil {
				err = ctx.Err()
			} else {
				err = a.ErrUnavailable
			}
		}
	}()
	tx, err := r.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	queries := db.New(tx)
	epoch, err := queries.GetAuditRetentionEpoch(ctx)
	if err != nil {
		return out, err
	}
	var visibility string
	if q.Snapshot == "" {
		visibility, err = queries.GetCurrentSnapshot(ctx)
		if err != nil {
			return out, err
		}
	} else {
		previous, token, ok := strings.Cut(q.Snapshot, "|")
		if !ok || previous != strconv.FormatInt(epoch, 10) {
			return out, a.ErrUnavailable
		}
		visibility = token
	}
	out.Snapshot = strconv.FormatInt(epoch, 10) + "|" + visibility
	if len(out.Snapshot) > 256 {
		return out, a.ErrUnavailable
	}
	scopes, _ := json.Marshal(append([]a.Scope{}, q.Scopes...))

	scopeExists := existsSubquery(
		sq.Select("1").
			From(`jsonb_to_recordset(?::jsonb) s(school text,"group" text,module text)`).
			Where("(s.school = '*' OR s.school = a.audit_school)").
			Where(`(s."group" = '*' OR s."group" = a.audit_group)`).
			Where("s.module IN ('*','reviews')"),
	)
	scopeSQL, _, err := scopeExists.ToSql()
	if err != nil {
		return out, err
	}

	sb := psql.Select(
		"id::text", "audit_actor", "audit_target", "audit_action",
		"audit_school", "audit_group", "reason", "result", "audit_time",
	).
		From("reviews.audit a").
		Where(sq.Expr("pg_visible_in_snapshot(recorded_xid, ?::pg_snapshot)", visibility)).
		Where(sq.Expr(scopeSQL, scopes)).
		Where(sq.Lt{"audit_time": q.Until})

	if q.Actor != "" {
		sb = sb.Where(sq.Eq{"audit_actor": q.Actor})
	}
	if q.Target != "" {
		sb = sb.Where(sq.Eq{"audit_target": q.Target})
	}
	if q.Action != "" {
		sb = sb.Where(sq.Eq{"audit_action": q.Action})
	}
	if !q.From.IsZero() {
		sb = sb.Where(sq.GtOrEq{"audit_time": q.From})
	}
	if q.Before != nil {
		sb = sb.Where(sq.Expr(
			`(audit_time, 'reviews' COLLATE "C", id::text COLLATE "C") < (?, ?::text COLLATE "C", ?::text COLLATE "C")`,
			q.Before.Time, q.Before.Source, q.Before.ID,
		))
	}

	query, args, err := sb.
		OrderBy("audit_time DESC", `id::text COLLATE "C" DESC`).
		Limit(uint64(q.Limit)).
		ToSql()
	if err != nil {
		return out, err
	}

	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		v := a.Record{Source: "reviews", Scope: a.Scope{Module: "reviews"}}
		if err = rows.Scan(&v.ID, &v.Actor, &v.Target, &v.Action, &v.Scope.School, &v.Scope.Group, &v.Reason, &v.Result, &v.CreatedAt); err != nil {
			return out, err
		}
		// Invalid or oversized free-text reasons are omitted from the public summary.
		if !auditText(v.Reason, 512) {
			v.Reason = ""
		}
		out.Records = append(out.Records, v)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	err = tx.Commit(ctx)
	return out, err
}
