package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/StuHelper/stuhelper-platform/outbox"
	reviews "github.com/StuHelper/stuhelper-reviews"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openIsolatedAdminDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("STUHELPER_REVIEWS_TEST_DSN")
	if dsn == "" {
		t.Fatal("STUHELPER_REVIEWS_TEST_DSN is required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := "reviews_std_" + hex.EncodeToString(b)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	dbCfg := cfg.Copy()
	dbCfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, dbCfg)
	if err != nil {
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close()
	})
	return pool, name
}

func TestReviewsLegacyUpgradeAndGooseIdempotency(t *testing.T) {
	ctx := context.Background()
	pool, _ := openIsolatedAdminDB(t)

	legacyDDL, err := os.ReadFile("testdata/legacy_v0140_schema.ddl")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(legacyDDL)); err != nil {
		t.Fatalf("apply legacy v0.14.0 DDL: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `INSERT INTO reviews.outbox(id, data, sent_at) VALUES
		('legacy-pending', jsonb_build_object('specversion','1.0','id','legacy-pending','source','reviews','type','reviews.created.v1','subject','entry/1','time',$1::text,'data',jsonb_build_object('revision',1)), NULL),
		('legacy-delivered', jsonb_build_object('specversion','1.0','id','legacy-delivered','source','reviews','type','reviews.discovery.v1','subject','entry/2','time',$1::text,'data',jsonb_build_object('revision',2,'visible',false)), $2::timestamptz)`, now.Format(time.RFC3339Nano), now); err != nil {
		t.Fatalf("seed legacy outbox rows: %v", err)
	}

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("first Migrate over legacy DB: %v", err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second idempotent Migrate: %v", err)
	}

	var legacyExists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('reviews.outbox') IS NOT NULL`).Scan(&legacyExists); err != nil || legacyExists {
		t.Fatalf("legacy reviews.outbox still exists: exists=%v err=%v", legacyExists, err)
	}
	var pendingCount, deliveredCount int
	if err := pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE payload->>'id' = 'legacy-pending' AND status = 'pending' AND sent_at IS NULL),
		count(*) FILTER (WHERE payload->>'id' = 'legacy-delivered' AND status = 'delivered' AND sent_at IS NOT NULL)
		FROM reviews.outbox_events`).Scan(&pendingCount, &deliveredCount); err != nil || pendingCount != 1 || deliveredCount != 1 {
		t.Fatalf("migrated outbox rows mismatch: pending=%d delivered=%d err=%v", pendingCount, deliveredCount, err)
	}

	// Verify checksum tamper detection.
	if _, err := pool.Exec(ctx, `UPDATE reviews.schema_migration_checksums SET sha256 = repeat('0', 64) WHERE version = 1`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err == nil {
		t.Fatal("Migrate accepted tampered migration checksum")
	}
}

func TestReviewsOutboxConcurrentRelayLease(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := activityDatabase(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	for i := range 6 {
		id := "lease-evt-" + string(rune('a'+i))
		if err := repo.Transaction(ctx, func(tx reviews.Transaction) error {
			return tx.Event(reviews.Event{
				ID:       id,
				Type:     "reviews.created.v1",
				Subject:  "entry/" + id,
				SchoolID: "school",
				Actor:    "anonymous",
				Revision: 1,
				At:       now,
			})
		}); err != nil {
			t.Fatal(err)
		}
	}

	q := repo.OutboxQueue()
	var mu sync.Mutex
	delivered := map[string]int{}
	var wg sync.WaitGroup
	for worker := range 2 {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for range 10 {
				n, err := q.RelayBatch(ctx, repo.Pool, 2, func(_ context.Context, msg outbox.Event) error {
					var env reviews.Envelope
					if err := json.Unmarshal(msg.Payload, &env); err != nil {
						return err
					}
					mu.Lock()
					delivered[env.ID]++
					mu.Unlock()
					return nil
				})
				if err != nil {
					t.Errorf("worker %d relay failed: %v", workerID, err)
					return
				}
				if n == 0 {
					return
				}
			}
		}(worker)
	}
	wg.Wait()

	if len(delivered) != 6 {
		t.Fatalf("expected 6 distinct delivered events, got %d (%v)", len(delivered), delivered)
	}
	for id, count := range delivered {
		if count != 1 {
			t.Fatalf("event %s delivered %d times, want 1", id, count)
		}
	}

	// Verify expired lease takeover, dead-letter transition, RequeueDeadLetter, and RecordInbox.
	if err := repo.Transaction(ctx, func(tx reviews.Transaction) error {
		return tx.Event(reviews.Event{
			ID:       "lease-dead-letter",
			Type:     "reviews.created.v1",
			Subject:  "entry/lease-dead-letter",
			SchoolID: "school",
			Actor:    "anonymous",
			Revision: 1,
			At:       now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Pool.Exec(ctx,
		`UPDATE reviews.outbox_events SET status = 'delivering', lease_owner = 'crashed-worker', lease_until = clock_timestamp() - interval '1 minute', next_attempt_at = clock_timestamp() - interval '1 minute' WHERE aggregate_id = 'entry/lease-dead-letter'`,
	); err != nil {
		t.Fatal(err)
	}
	q2, err := outbox.New("reviews")
	if err != nil {
		t.Fatal(err)
	}
	q2.WorkerID = "takeover-worker"
	for range 25 {
		if _, err := repo.Pool.Exec(ctx,
			`UPDATE reviews.outbox_events SET next_attempt_at = clock_timestamp() - interval '1 second', first_failed_at = COALESCE(first_failed_at, clock_timestamp() - interval '25 hours') WHERE aggregate_id = 'entry/lease-dead-letter' AND status IN ('pending', 'delivering')`,
		); err != nil {
			t.Fatal(err)
		}
		n, err := q2.RelayBatch(ctx, repo.Pool, 10, func(context.Context, outbox.Event) error {
			return errors.New("downstream_unavailable")
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	deadLetters, err := q2.ListDeadLetters(ctx, repo.Pool, 10)
	if err != nil || len(deadLetters) != 1 || deadLetters[0].AggregateID != "entry/lease-dead-letter" {
		t.Fatalf("expected 1 dead letter, got %+v err=%v", deadLetters, err)
	}
	if err := q2.RequeueDeadLetter(ctx, repo.Pool, deadLetters[0].ID); err != nil {
		t.Fatalf("RequeueDeadLetter: %v", err)
	}
	var recovered int
	n, err := q2.RelayBatch(ctx, repo.Pool, 10, func(cbCtx context.Context, ev outbox.Event) error {
		if err := pgx.BeginFunc(cbCtx, repo.Pool, func(tx pgx.Tx) error {
			dup, err := q2.RecordInbox(cbCtx, tx, ev.ID, ev.AggregateID, ev.Revision)
			if err != nil || dup {
				return errors.New("first RecordInbox failed")
			}
			dup2, err := q2.RecordInbox(cbCtx, tx, ev.ID, ev.AggregateID, ev.Revision)
			if err != nil || !dup2 {
				return errors.New("duplicate RecordInbox failed")
			}
			return nil
		}); err != nil {
			return err
		}
		recovered++
		return nil
	})
	if err != nil || n != 1 || recovered != 1 {
		t.Fatalf("requeued dead letter failed: n=%d recovered=%d err=%v", n, recovered, err)
	}
}

func TestReviewsSquirrelSQLSafetyInjection(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := activityDatabase(t)
	injection := "' OR 1=1; DROP TABLE reviews.entries; --"
	err := repo.Transaction(ctx, func(tx reviews.Transaction) error {
		items, err := tx.List(reviews.Filter{
			SchoolID: injection,
			Kind:     "course",
			TargetID: injection,
			TermID:   injection,
			Sort:     "newest",
			Limit:    10,
			Now:      time.Now().UTC(),
		})
		if err != nil {
			return err
		}
		if len(items) != 0 {
			t.Fatalf("expected 0 items for injection filter, got %d", len(items))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("parameterized squirrel filter failed: %v", err)
	}
}
