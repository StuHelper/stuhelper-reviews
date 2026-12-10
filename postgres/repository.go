// Package postgres owns review persistence and migrations.
package postgres

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/StuHelper/stuhelper-platform/migrate"
	"github.com/StuHelper/stuhelper-platform/outbox"
	reviews "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrate applies embedded Goose SQL migrations for the reviews schema.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return migrate.Up(ctx, pool, migrate.Options{
		Schema: "reviews",
		FS:     migrationsFS,
		Dir:    "migrations",
	})
}

type Repository struct {
	revision   atomic.Uint64
	Pool       *pgxpool.Pool
	outboxOnce sync.Once
	outboxQ    *outbox.Queue
}

func (r *Repository) outboxQueue() *outbox.Queue {
	r.outboxOnce.Do(func() {
		q, err := outbox.New("reviews")
		if err == nil {
			r.outboxQ = q
		}
	})
	return r.outboxQ
}

// OutboxQueue returns the shared platform outbox queue for the reviews schema.
func (r *Repository) OutboxQueue() *outbox.Queue {
	return r.outboxQueue()
}

// DirectoryRevision changes before a committed local mutation returns.
func (r *Repository) DirectoryRevision() uint64 { return r.revision.Load() }

type transaction struct {
	metricsChanged bool
	tx             pgx.Tx
	q              *db.Queries
	ctx            context.Context
	repo           *Repository
}

func ts(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func tsPtr(t *time.Time) pgtype.Timestamptz {
	if t == nil || t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func pgDate(t time.Time) pgtype.Date {
	return pgtype.Date{Time: time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), Valid: true}
}

func safe(e error) error {
	if e == nil {
		return nil
	}
	if errors.Is(e, pgx.ErrNoRows) {
		return reviews.ErrNotFound
	}
	if errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) {
		return e
	}
	var pg *pgconn.PgError
	if errors.As(e, &pg) && (pg.Code == "23505" || pg.Code == "40001" || pg.Code == "40P01") {
		return reviews.ErrConflict
	}
	return reviews.ErrUnavailable
}

func (r *Repository) safeOp(ctx context.Context, op string, start time.Time, raw error) error {
	mapped := safe(raw)
	if raw != nil && !errors.Is(raw, pgx.ErrNoRows) {
		var pg *pgconn.PgError
		sqlState := ""
		if errors.As(raw, &pg) {
			sqlState = reviews.SanitizeSQLState(pg.Code)
		}
		reviews.RecordDiagnosticSpan(ctx, op, "postgres", reviews.ClassifyDiagnosticCategory(mapped), sqlState, start)
	}
	return mapped
}

func (r *Repository) emitCorruptJSON(ctx context.Context, op string, start time.Time) error {
	reviews.RecordDiagnosticSpan(ctx, op, "postgres", "json_corrupt", "", start)
	return reviews.ErrUnavailable
}

func (r *Repository) Transaction(ctx context.Context, run func(reviews.Transaction) error) error {
	start := time.Now()
	tx, e := r.Pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return r.safeOp(ctx, "begin_tx", start, e)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	work := &transaction{tx: tx, q: db.New(tx), ctx: ctx, repo: r}
	if e = run(work); e != nil {
		return e
	}
	commitStart := time.Now()
	err := r.safeOp(ctx, "commit_tx", commitStart, tx.Commit(ctx))
	if work.metricsChanged && err == nil {
		r.revision.Add(1)
	}
	return err
}

func (t *transaction) Lock(key string) error {
	start := time.Now()
	e := t.q.AdvisoryLock(t.ctx, "reviews:"+key)
	return t.repo.safeOp(t.ctx, "lock", start, e)
}

func decodeOne[T any](t *transaction, op string, start time.Time, raw []byte, err error) (T, error) {
	var v T
	if err != nil {
		return v, t.repo.safeOp(t.ctx, op, start, err)
	}
	if json.Unmarshal(raw, &v) != nil {
		return v, t.repo.emitCorruptJSON(t.ctx, op+"_decode", start)
	}
	return v, nil
}

func decodeMany[T any](t *transaction, op string, start time.Time, rows [][]byte, err error) ([]T, error) {
	if err != nil {
		return nil, t.repo.safeOp(t.ctx, op, start, err)
	}
	out := make([]T, 0, len(rows))
	for _, b := range rows {
		var v T
		if json.Unmarshal(b, &v) != nil {
			return nil, t.repo.emitCorruptJSON(t.ctx, op+"_decode", start)
		}
		out = append(out, v)
	}
	return out, nil
}

func (t *transaction) Entry(id string) (reviews.Entry, error) {
	start := time.Now()
	raw, err := t.q.GetEntry(t.ctx, id)
	return decodeOne[reviews.Entry](t, "read", start, raw, err)
}

func (t *transaction) SaveEntry(e reviews.Entry) error {
	if err := t.saveEntryRows(e); err != nil {
		return err
	}
	return t.refreshActivity(e.RootID, e.UpdatedAt)
}

// Batch callers hold the discussion locks. Take all owner locks before touching
// entries, then apply activity changes in bucket order across all discussions.
func (t *transaction) SaveEntryBatch(entries []reviews.Entry) error {
	owners := make(map[string]bool)
	roots := make(map[string]time.Time)
	for _, e := range entries {
		owners[e.Owner] = true
		if e.UpdatedAt.After(roots[e.RootID]) {
			roots[e.RootID] = e.UpdatedAt
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(owners)) {
		if err := t.Lock("closure-owner:" + owner); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if err := t.saveEntryRows(e); err != nil {
			return err
		}
	}
	var changes []activityChange
	for _, root := range slices.Sorted(maps.Keys(roots)) {
		batch, err := t.rootActivityChanges(root, roots[root])
		if err != nil {
			return err
		}
		changes = append(changes, batch...)
	}
	return t.applyActivityChanges(changes)
}

func (t *transaction) saveEntryRows(e reviews.Entry) error {
	t.metricsChanged = true
	if err := t.closedEntry(&e); err != nil {
		return err
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return reviews.ErrInput
	}
	start := time.Now()
	if err := t.q.UpsertEntry(t.ctx, db.UpsertEntryParams{
		ID:               e.ID,
		RootID:           e.RootID,
		Owner:            e.Owner,
		SchoolID:         e.SchoolID,
		Kind:             e.Input.Kind,
		TargetID:         e.Input.TargetID,
		TermID:           e.Input.TermID,
		State:            e.State,
		ExpiresAt:        tsPtr(e.ExpiresAt),
		FirstPublishedAt: tsPtr(e.FirstPublishedAt),
		CreatedAt:        ts(e.CreatedAt.Round(time.Microsecond)),
		Data:             raw,
	}); err != nil {
		return t.repo.safeOp(t.ctx, "save", start, err)
	}
	if err := t.q.InsertHistory(t.ctx, db.InsertHistoryParams{
		ID:       e.ID,
		Revision: e.Revision,
		Data:     raw,
	}); err != nil {
		return t.repo.safeOp(t.ctx, "save", start, err)
	}
	return t.saveDiscovery(e)
}

func (t *transaction) DeleteEntry(e reviews.Entry) error {
	t.metricsChanged = true
	current, err := t.Entry(e.ID)
	if err != nil {
		return err
	}
	e.Revision = max(e.Revision, current.Revision+1)
	if e.State != "deleted" && e.ExpiresAt != nil {
		e.UpdatedAt = *e.ExpiresAt
	}
	e.State = "deleted"
	if err = t.saveDiscovery(e); err != nil {
		return err
	}
	if e.ID == e.RootID {
		err = t.q.DeleteEntriesByRootID(t.ctx, e.ID)
	} else {
		err = t.q.DeleteEntryByID(t.ctx, e.ID)
	}
	if err != nil {
		return safe(err)
	}
	return t.refreshActivity(e.RootID, e.UpdatedAt)
}

func (t *transaction) projected(q string, args ...any) ([]reviews.Entry, error) {
	rows, err := t.tx.Query(t.ctx, q, args...)
	if err != nil {
		return nil, safe(err)
	}
	defer rows.Close()
	out := []reviews.Entry{}
	for rows.Next() {
		var entry reviews.Entry
		var raw, identity []byte
		projection := &reviews.Projection{}
		if rows.Scan(&raw, &identity, &projection.Upvotes, &projection.Downvotes, &projection.MyVote) != nil || json.Unmarshal(raw, &entry) != nil || json.Unmarshal(identity, &projection.Identity) != nil {
			return nil, reviews.ErrUnavailable
		}
		entry.Projection = projection
		out = append(out, entry)
	}
	return out, safe(rows.Err())
}

func (t *transaction) Expired(now time.Time, limit int) ([]reviews.Entry, error) {
	start := time.Now()
	rows, err := t.q.ListExpiredEntries(t.ctx, db.ListExpiredEntriesParams{
		ExpiresAt: ts(now),
		Limit:     int32(limit),
	})
	return decodeMany[reviews.Entry](t, "list", start, rows, err)
}

func (t *transaction) Identity(root, subject string) (reviews.Identity, error) {
	start := time.Now()
	raw, err := t.q.GetIdentity(t.ctx, db.GetIdentityParams{RootID: root, Subject: subject})
	return decodeOne[reviews.Identity](t, "read", start, raw, err)
}

func (t *transaction) SaveIdentity(v reviews.Identity) error {
	if e := t.Lock("closure-owner:" + v.Subject); e != nil {
		return e
	}
	closed, e := t.ClosedOwners([]string{v.Subject})
	if e != nil {
		return e
	}
	if closed[v.Subject] {
		exists, e := t.q.IdentityExists(t.ctx, db.IdentityExistsParams{RootID: v.RootID, Subject: v.Subject})
		if e != nil {
			return safe(e)
		}
		if !exists || v.Signed {
			return reviews.ErrForbidden
		}
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return reviews.ErrInput
	}
	start := time.Now()
	return t.repo.safeOp(t.ctx, "save", start, t.q.UpsertIdentity(t.ctx, db.UpsertIdentityParams{
		RootID:  v.RootID,
		Subject: v.Subject,
		Data:    raw,
	}))
}

func (t *transaction) Vote(id, subject string) (int, error) {
	v, e := t.q.GetVote(t.ctx, db.GetVoteParams{ID: id, Subject: subject})
	return int(v), safe(e)
}

func (t *transaction) SetVote(id, subject string, v int, at time.Time) error {
	if e := t.Lock("closure-owner:" + subject); e != nil {
		return e
	}
	closed, e := t.ClosedOwners([]string{subject})
	if e != nil {
		return e
	}
	if closed[subject] {
		return reviews.NewErrorDetail(reviews.ErrForbidden, "account_closed", "", nil)
	}
	if v == 0 {
		_, e = t.q.DeleteVote(t.ctx, db.DeleteVoteParams{ID: id, Subject: subject})
	} else {
		e = t.q.UpsertVote(t.ctx, db.UpsertVoteParams{
			ID:        id,
			Subject:   subject,
			Value:     int32(v),
			CreatedAt: ts(at),
		})
	}
	if e != nil {
		return safe(e)
	}
	entry, e := t.Entry(id)
	if e != nil {
		return e
	}
	return t.refreshActivity(entry.RootID, at)
}

func (t *transaction) VoteCounts(id string) (int, int, error) {
	row, e := t.q.GetVoteCounts(t.ctx, id)
	return int(row.Upvotes), int(row.Downvotes), safe(e)
}

func (t *transaction) Voted(subject, after string, limit int, now time.Time) ([]reviews.Entry, error) {
	rows, err := t.q.ListVotedEntries(t.ctx, db.ListVotedEntriesParams{
		Subject:   subject,
		ID:        after,
		Limit:     int32(limit),
		ExpiresAt: ts(now),
	})
	if err != nil {
		return nil, safe(err)
	}
	out := make([]reviews.Entry, 0, len(rows))
	for _, row := range rows {
		var entry reviews.Entry
		projection := &reviews.Projection{
			Upvotes:   int(row.Upvotes),
			Downvotes: int(row.Downvotes),
			MyVote:    int(row.MyVote),
		}
		if json.Unmarshal(row.EntryData, &entry) != nil || json.Unmarshal(row.IdentityData, &projection.Identity) != nil {
			return nil, reviews.ErrUnavailable
		}
		entry.Projection = projection
		out = append(out, entry)
	}
	return out, nil
}

func (t *transaction) Draft(id string) (reviews.Draft, error) {
	start := time.Now()
	raw, err := t.q.GetDraft(t.ctx, id)
	return decodeOne[reviews.Draft](t, "read", start, raw, err)
}

func (t *transaction) SaveDraft(v reviews.Draft) error {
	if e := t.Lock("closure-owner:" + v.Owner); e != nil {
		return e
	}
	closed, e := t.ClosedOwners([]string{v.Owner})
	if e != nil {
		return e
	}
	if closed[v.Owner] {
		return reviews.ErrForbidden
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return reviews.ErrInput
	}
	start := time.Now()
	return t.repo.safeOp(t.ctx, "save", start, t.q.UpsertDraft(t.ctx, db.UpsertDraftParams{
		ID:    v.ID,
		Owner: v.Owner,
		Data:  raw,
	}))
}

func (t *transaction) DeleteDraft(id string) error {
	return safe(t.q.DeleteDraft(t.ctx, id))
}

func (t *transaction) Drafts(subject, after string, limit int) ([]reviews.Draft, error) {
	start := time.Now()
	rows, err := t.q.ListDrafts(t.ctx, db.ListDraftsParams{
		Owner: subject,
		ID:    after,
		Limit: int32(limit),
	})
	return decodeMany[reviews.Draft](t, "list", start, rows, err)
}

func (t *transaction) Withdrawals(subject, after string, limit int, now time.Time) ([]reviews.Entry, error) {
	rows, err := t.q.ListWithdrawals(t.ctx, db.ListWithdrawalsParams{
		Owner:     subject,
		ID:        after,
		Limit:     int32(limit),
		ExpiresAt: ts(now),
	})
	if err != nil {
		return nil, safe(err)
	}
	out := make([]reviews.Entry, 0, len(rows))
	for _, row := range rows {
		var entry reviews.Entry
		var identity reviews.Identity
		if json.Unmarshal(row.EntryData, &entry) != nil || json.Unmarshal(row.IdentityData, &identity) != nil {
			return nil, reviews.ErrUnavailable
		}
		entry.Input.Signed = identity.Signed
		out = append(out, entry)
	}
	return out, nil
}

func (t *transaction) Replay(key string) (reviews.Replay, error) {
	start := time.Now()
	raw, err := t.q.GetReplay(t.ctx, key)
	return decodeOne[reviews.Replay](t, "read", start, raw, err)
}

func (t *transaction) SaveReplay(key string, v reviews.Replay) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return reviews.ErrInput
	}
	var expires pgtype.Timestamptz
	if !v.Until.IsZero() {
		expires = ts(v.Until)
	}
	start := time.Now()
	return t.repo.safeOp(t.ctx, "save", start, t.q.UpsertReplay(t.ctx, db.UpsertReplayParams{
		Key:       key,
		ObjectID:  v.ObjectID,
		Owner:     v.Owner,
		ExpiresAt: expires,
		Data:      raw,
	}))
}

func (r *Repository) PruneReplays(ctx context.Context, before time.Time, limit int) (int64, error) {
	if before.IsZero() || limit < 1 || limit > 1000 {
		return 0, reviews.ErrInput
	}
	n, err := db.New(r.Pool).PruneReplays(ctx, db.PruneReplaysParams{
		ExpiresAt: ts(before),
		Limit:     int32(limit),
	})
	return n, safe(err)
}

func (t *transaction) Event(v reviews.Event) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return reviews.ErrInput
	}
	start := time.Now()
	if err := t.q.InsertAudit(t.ctx, db.InsertAuditParams{
		ID:     v.ID,
		Reason: v.Reason,
		Data:   raw,
	}); err != nil {
		return t.repo.safeOp(t.ctx, "save", start, err)
	}
	data, e := json.Marshal(map[string]any{"revision": v.Revision})
	if e != nil {
		return reviews.ErrInput
	}
	return t.saveEnvelope(reviews.Envelope{
		SpecVersion: "1.0",
		ID:          v.ID,
		Source:      "reviews",
		Type:        v.Type,
		Subject:     v.Subject,
		Time:        v.At,
		Data:        data,
	})
}
