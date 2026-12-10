package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/StuHelper/stuhelper-platform/outbox"
	m "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func rerunActivityMigrate(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS reviews.goose_db_version, reviews.schema_migration_checksums`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
}

func activityDatabase(t *testing.T) (*Repository, *Repository, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("STUHELPER_REVIEWS_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated PostgreSQL required")
	}
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		t.Fatal(e)
	}
	admin, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	name := fmt.Sprintf("activity_%d", time.Now().UnixNano())
	role := name + "_runtime"
	cleaner := name + "_maintenance"
	if _, e = admin.Exec(ctx, `CREATE DATABASE `+name); e != nil {
		t.Fatal(e)
	}
	dbCfg := cfg.Copy()
	dbCfg.ConnConfig.Database = name
	pool, e := pgxpool.NewWithConfig(ctx, dbCfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = Migrate(ctx, pool); e != nil {
		t.Fatal(e)
	}
	if _, e = admin.Exec(ctx, `CREATE ROLE `+role+` LOGIN; CREATE ROLE `+cleaner+` LOGIN`); e != nil {
		t.Fatal(e)
	}
	grants := `
		REVOKE ALL ON SCHEMA public FROM PUBLIC;
		GRANT USAGE ON SCHEMA reviews TO ` + role + `,` + cleaner + `;
		GRANT SELECT ON reviews.activity_buckets TO ` + cleaner + `;
		GRANT SELECT,DELETE ON reviews.activity_history TO ` + cleaner + `;
		GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA reviews TO ` + role + `;
		GRANT SELECT,INSERT,UPDATE,DELETE ON reviews.entries,reviews.votes,reviews.drafts,reviews.replays,reviews.activity_contributions,reviews.teacher_notes TO ` + role + `;
		GRANT SELECT,INSERT,UPDATE ON reviews.identities,reviews.presentations,reviews.activity_buckets,reviews.outbox_events,reviews.inbox_receipts,reviews.inbox_revisions TO ` + role + `;
		GRANT SELECT,INSERT ON reviews.audit,reviews.history,reviews.presentation_history,reviews.discovery_history,reviews.activity_history,reviews.closed_owners TO ` + role + `;
		GRANT SELECT ON reviews.audit_retention,reviews.discovery_retention,reviews.activity_retention TO ` + role + `;
		GRANT SELECT ON reviews.entry_public_ids,reviews.list_cursor_key TO ` + role + `;
	`
	if _, e = pool.Exec(ctx, grants); e != nil {
		t.Fatal(e)
	}
	runtimeCfg := dbCfg.Copy()
	runtimeCfg.ConnConfig.User = role
	runtime, e := pgxpool.NewWithConfig(ctx, runtimeCfg)
	if e != nil {
		t.Fatal(e)
	}
	cleanerCfg := dbCfg.Copy()
	cleanerCfg.ConnConfig.User = cleaner
	maintenance, e := pgxpool.NewWithConfig(ctx, cleanerCfg)
	if e != nil {
		t.Fatal(e)
	}
	repo := &Repository{Pool: runtime}
	if err := repo.CheckRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		maintenance.Close()
		runtime.Close()
		pool.Close()
		if _, e := admin.Exec(ctx, `DROP DATABASE `+name+` WITH(FORCE)`); e != nil {
			t.Error(e)
		}
		if _, e := admin.Exec(ctx, `DROP ROLE `+role+`,`+cleaner); e != nil {
			t.Error(e)
		}
		admin.Close()
	})
	return repo, &Repository{Pool: maintenance}, pool
}

func TestActivitySnapshotSchemaRollbackAndBoundedCleanup(t *testing.T) {
	repo, maintenance, pool := activityDatabase(t)
	ctx := context.Background()
	if e := repo.CheckRuntime(ctx); e != nil {
		t.Fatal(e)
	}
	day := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	change := func(tx pgx.Tx, id string, delta int64) error {
		return (&transaction{tx: tx, q: db.New(tx), ctx: ctx, repo: repo}).changeActivity("course", id, "school", day, delta, 0, nil, day)
	}
	apply := func(id string, delta int64) error {
		tx, e := repo.Pool.BeginTx(ctx, pgx.TxOptions{})
		if e != nil {
			return e
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if e = change(tx, id, delta); e != nil {
			return e
		}
		return tx.Commit(ctx)
	}
	listener, e := repo.Pool.Acquire(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Release()
	if _, e = listener.Exec(ctx, "LISTEN "+m.OutboxChannel); e != nil {
		t.Fatal(e)
	}
	// Business-independent repository fixture observes the public snapshot and relay ports.
	tx, e := repo.Pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		t.Fatal(e)
	}
	if e = change(tx, "rolled-back", 1); e != nil {
		t.Fatal(e)
	}
	if e = tx.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	wait, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	_, e = listener.Conn().WaitForNotification(wait)
	cancel()
	if !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("rollback notified", e)
	}
	var pendingCount int
	if e = repo.Pool.QueryRow(ctx, `SELECT count(*) FROM reviews.outbox_events WHERE status='pending'`).Scan(&pendingCount); e != nil || pendingCount != 0 {
		t.Fatal(pendingCount, e)
	}
	if e = apply("a", 1); e != nil {
		t.Fatal(e)
	}
	if e = apply("b", 1); e != nil {
		t.Fatal(e)
	}
	wait, cancel = context.WithTimeout(ctx, time.Second)
	n, e := listener.Conn().WaitForNotification(wait)
	cancel()
	if e != nil {
		t.Fatal(e)
	}
	if n.Channel != m.OutboxChannel || n.Payload != "reviews" {
		t.Error(n)
	}
	late, e := repo.Pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = late.Rollback(ctx) }()
	if e = change(late, "z-late", 1); e != nil {
		t.Fatal(e)
	}
	page, cursor, e := repo.ActivitySnapshot(ctx, day, day.AddDate(0, 0, 1), "", 1)
	if e != nil || len(page) != 1 || cursor == "" {
		t.Fatal(page, cursor, e)
	}
	firstCursor := cursor
	// Runtime role cannot delete activity history; maintenance role performs cleanup.
	if _, e := repo.PruneActivityHistory(ctx, day, 1); !errors.Is(e, m.ErrUnavailable) {
		t.Fatalf("runtime identity deleted activity history: %v", e)
	}
	// Empty cleanup does not invalidate a reader when no history was removed.
	if pruned, e := maintenance.PruneActivityHistory(ctx, day, 1); e != nil || pruned != 0 {
		t.Fatal(pruned, e)
	}
	if _, _, e := repo.ActivitySnapshot(ctx, day, day.AddDate(0, 0, 1), firstCursor, 1); e != nil {
		t.Fatal("empty cleanup invalidated cursor", e)
	}
	if e = late.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	if e = apply("b", -1); e != nil {
		t.Fatal(e)
	}
	seen := append([]m.Activity{}, page...)
	for cursor != "" {
		before := cursor
		page, cursor, e = repo.ActivitySnapshot(ctx, day, day.AddDate(0, 0, 1), cursor, 1)
		if e != nil || cursor == before {
			t.Fatal(page, cursor, e)
		}
		seen = append(seen, page...)
	}
	if len(seen) != 2 || !seen[1].Visible || seen[1].Revision != 1 {
		t.Fatal(seen)
	}
	fresh, _, e := repo.ActivitySnapshot(ctx, day, day.AddDate(0, 0, 1), "", 100)
	if e != nil || len(fresh) != 3 || fresh[1].Visible || fresh[1].Revision != 2 {
		t.Fatal(fresh, e)
	}
	for _, cnt := range fresh[1].Metrics {
		if cnt != 0 {
			t.Fatal("tombstone retained a count", fresh[1])
		}
	}
	if _, _, e = repo.ActivitySnapshot(ctx, day, day.AddDate(0, 0, 2), firstCursor, 1); e == nil {
		t.Fatal("window changed")
	}
	if _, _, e = repo.ActivitySnapshot(ctx, day, day.AddDate(0, 0, 1), firstCursor, 2); e == nil {
		t.Fatal("limit changed")
	}
	if _, _, e = repo.ActivitySnapshot(ctx, day.Add(time.Hour), day.AddDate(0, 0, 1), firstCursor, 1); e != nil {
		t.Fatal("same Beijing date changed the cursor window", e)
	}
	if _, _, e = repo.ActivitySnapshot(ctx, day, day.Add(time.Hour), "", 1); !errors.Is(e, m.ErrInput) {
		t.Fatal("empty date window accepted", e)
	}
	raw, e := os.ReadFile("../contracts/discovery-activity.schema.json")
	if e != nil {
		t.Fatal(e)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != "6aad9d98484b0d8eefeaaa437b962f6655f96c2cfe74f5f497bee7206e93d70c" {
		t.Fatal("activity contract drift")
	}
	var definition any
	if e = json.Unmarshal(raw, &definition); e != nil {
		t.Fatal(e)
	}
	compiler := jsonschema.NewCompiler()
	if e = compiler.AddResource("urn:activity", definition); e != nil {
		t.Fatal(e)
	}
	schema, e := compiler.Compile("urn:activity")
	if e != nil {
		t.Fatal(e)
	}
	q := repo.OutboxQueue()
	if q == nil {
		t.Fatal("nil outbox queue")
	}
	var pending []m.Envelope
	for {
		n, err := q.RelayBatch(ctx, repo.Pool, 100, func(_ context.Context, ev outbox.Event) error {
			var env m.Envelope
			if err := json.Unmarshal(ev.Payload, &env); err != nil {
				return err
			}
			pending = append(pending, env)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	for _, event := range pending {
		raw, e := json.Marshal(event)
		if e != nil {
			t.Fatal(e)
		}
		var value any
		if e = json.Unmarshal(raw, &value); e != nil {
			t.Fatal(e)
		}
		if e = schema.Validate(value); e != nil {
			t.Fatal(e, string(raw))
		}
		var envelope struct {
			Subject string     `json:"subject"`
			Data    m.Activity `json:"data"`
		}
		if e = json.Unmarshal(raw, &envelope); e != nil {
			t.Fatal(e)
		}
		if envelope.Subject != envelope.Data.ID || envelope.Data.ID != m.ActivityID(envelope.Data.Target.Kind, envelope.Data.Target.ID, day) {
			t.Fatal(envelope)
		}
		if strings.Contains(string(raw), "owner") || strings.Contains(string(raw), "actor") {
			t.Fatal("identity leaked", string(raw))
		}
	}
	if e = apply("a", 1); e != nil {
		t.Fatal(e)
	}
	if e = apply("a", 1); e != nil {
		t.Fatal(e)
	}
	pruned, e := maintenance.PruneActivityHistory(ctx, day.AddDate(0, 0, 1), 1)
	if e != nil || pruned != 1 {
		t.Fatal(pruned, e)
	}
	if _, _, e = repo.ActivitySnapshot(ctx, day, day.AddDate(0, 0, 1), firstCursor, 1); !errors.Is(e, m.ErrUnavailable) {
		t.Fatal("retention didn't invalidate", e)
	}
	current, e := repo.ReadActivity(ctx, m.ActivityID("course", "b", day))
	if e != nil || current.Visible {
		t.Fatal("latest tombstone removed", current, e)
	}
	// A failed outbox insert cannot leave a partial counter revision.
	if _, e = pool.Exec(ctx, `ALTER TABLE reviews.outbox_events ADD CONSTRAINT fail_activity CHECK(topic<>'discovery.activity.v2') NOT VALID`); e != nil {
		t.Fatal(e)
	}
	current, e = repo.ReadActivity(ctx, m.ActivityID("course", "a", day))
	if e != nil {
		t.Fatal(e)
	}
	if e = apply("a", 1); e == nil {
		t.Fatal("outbox failure ignored")
	}
	after, e := repo.ReadActivity(ctx, current.ID)
	if e != nil || after.Revision != current.Revision {
		t.Fatal(after, e)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, _, e = repo.ActivitySnapshot(cancelled, day, day.AddDate(0, 0, 1), "", 1); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
