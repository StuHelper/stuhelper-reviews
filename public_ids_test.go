package reviews_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func publicIDFor(t *testing.T, service *r.Service, key string) string {
	t.Helper()
	ctx := context.Background()
	ids, err := service.PublicIDs(ctx, []string{key, "unassigned"})
	if err != nil || len(ids) != 1 || !r.ValidPublicID(ids[key]) {
		t.Fatalf("missing or invalid public review ID: %v, %v", ids, err)
	}
	id := ids[key]
	if resolved, err := service.ResolvePublicID(ctx, id); err != nil || resolved != key {
		t.Fatalf("public ID failed to resolve to its entry: %q, %v", resolved, err)
	}
	return id
}

func reviewRegistryFixture(t *testing.T) (*r.Service, *moderation, *pgxpool.Pool) {
	t.Helper()
	repo, migration := database(t)
	checker := &moderation{}
	service, err := r.New(repo, &catalog{}, &access{}, checker, profiles{}, r.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	service.Disclosures = ordinaryDisclosures{}
	return service, checker, migration
}

func TestReviewPublicIDCollisionAndConcurrentReplay(t *testing.T) {
	service, _, migration := reviewRegistryFixture(t)
	ctx := context.Background()
	request := input("course", "autumn", 4)
	first, err := service.Create(ctx, student, "first", request)
	if err != nil {
		t.Fatal(err)
	}
	const occupied = "Abcdefghij12"
	const allocated = "Abcdefghij13"
	const replyID = "abcdefghij13"
	if _, err := migration.Exec(ctx, `UPDATE reviews.entry_public_ids SET public_id=$2 WHERE entry_id=$1`, first.ID, occupied); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(ctx, `INSERT INTO reviews.drafts(id,owner,data) VALUES('000000000000','student','{}');
 CREATE SEQUENCE reviews.short_id_fixture_sequence;
 CREATE OR REPLACE FUNCTION reviews.random_entry_public_id() RETURNS text LANGUAGE SQL AS $$
 SELECT CASE nextval('reviews.short_id_fixture_sequence'::regclass)
  WHEN 1 THEN 'presentation' WHEN 2 THEN '000000000000' WHEN 5 THEN 'Abcdefghij13' WHEN 6 THEN 'abcdefghij13' ELSE 'Abcdefghij12' END $$`); err != nil {
		t.Fatal(err)
	}
	type attempt struct {
		result r.Result
		err    error
	}
	const writers = 8
	start := make(chan struct{})
	attempts := make(chan attempt, writers)
	for range writers {
		go func() {
			<-start
			result, err := service.Create(ctx, student, "concurrent", request)
			attempts <- attempt{result, err}
		}()
	}
	close(start)
	var sharedKey string
	for range writers {
		a := <-attempts
		if a.err != nil {
			t.Fatal(a.err)
		}
		if sharedKey == "" {
			sharedKey = a.result.ID
		}
		if a.result.ID != sharedKey || a.result.Revision != 1 {
			t.Fatalf("same mutation returned different result: %#v", a.result)
		}
	}
	if got := publicIDFor(t, service, sharedKey); got != allocated {
		t.Fatalf("retry did not allocate the first unoccupied ID: %q", got)
	}
	if got := publicIDFor(t, service, first.ID); got != occupied {
		t.Fatalf("collision replaced existing assignment: %q", got)
	}
	for _, invalid := range []string{sharedKey, "abcdefghij12", "000000000000", "presentation", "12abc-_+xyz0", "short"} {
		if _, err := service.ResolvePublicID(ctx, invalid); !errors.Is(err, r.ErrNotFound) {
			t.Fatalf("invalid, wrong-case or private key resolved: %q, %v", invalid, err)
		}
	}
	modified := request
	modified.Body = "Different payload"
	if _, err := service.Create(ctx, student, "concurrent", modified); !errors.Is(err, r.ErrConflict) {
		t.Fatalf("changed payload reused an idempotency key: %v", err)
	}
	replyInput := r.Input{Kind: "reply", TargetID: "course", ParentID: sharedKey, Body: "A reply"}
	reply, err := service.Reply(ctx, r.Principal{Subject: "replier"}, sharedKey, "reply", replyInput)
	if err != nil {
		t.Fatal(err)
	}
	replayedReply, err := service.Reply(ctx, r.Principal{Subject: "replier"}, sharedKey, "reply", replyInput)
	if err != nil || replayedReply.ID != reply.ID || publicIDFor(t, service, reply.ID) != replyID {
		t.Fatalf("reply replay changed identity or lost its case-sensitive assignment: %#v, %v", replayedReply, err)
	}
	if _, err := service.Create(ctx, student, "exhausted", request); !errors.Is(err, r.ErrUnavailable) {
		t.Fatalf("exhausted collision retries did not fail: %v", err)
	}
	var entries, ids, replays, allocations int
	if err := migration.QueryRow(ctx, `SELECT (SELECT count(*) FROM reviews.entries), (SELECT count(*) FROM reviews.entry_public_ids),
 (SELECT count(*) FROM reviews.replays), (SELECT last_value FROM reviews.short_id_fixture_sequence)`).Scan(&entries, &ids, &replays, &allocations); err != nil {
		t.Fatal(err)
	}
	if entries != 3 || ids != 3 || replays != 3 || allocations != 22 {
		t.Fatalf("duplicate or partial mutation after collision: entries=%d ids=%d replays=%d allocations=%d", entries, ids, replays, allocations)
	}
}

func TestReviewPublicIDMigrationPreservesLegacyReferences(t *testing.T) {
	service, checker, migration := reviewRegistryFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	service.Clock = func() time.Time { return now }
	request := input("course", "autumn", 4)
	root, err := service.Create(ctx, student, "legacy-root", request)
	if err != nil {
		t.Fatal(err)
	}
	replier := r.Principal{Subject: "replier"}
	reply := func(parent, key string) r.Result {
		t.Helper()
		result, err := service.Reply(ctx, replier, parent, key, r.Input{Kind: "reply", TargetID: "course", ParentID: parent, Body: "A nested reply"})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	parent := reply(root.ID, "parent")
	child := reply(parent.ID, "child")
	if _, err := service.SaveDraft(ctx, replier, "", "legacy-draft", r.Input{Kind: "reply", TargetID: "course", ParentID: parent.ID, Body: "Saved reply"}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Action(ctx, replier, parent.ID, "delete-parent", r.Action{Action: "delete", Revision: parent.Revision}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Action(ctx, replier, root.ID, "legacy-vote", r.Action{Action: "vote", Vote: 1}); err != nil {
		t.Fatal(err)
	}
	checker.outcome = "pending"
	pending, err := service.Create(ctx, student, "pending-mentor", r.Input{Kind: "mentor", TargetID: "teacher-a", Title: "Mentor", Body: "Pending review"})
	if err != nil {
		t.Fatal(err)
	}
	checker.outcome = "published"
	withdrawn, err := service.Create(ctx, student, "withdrawn-root", request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Action(ctx, student, withdrawn.ID, "withdraw", r.Action{Action: "withdraw", Revision: withdrawn.Revision}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(6 * time.Minute)
	if _, err := service.Action(ctx, student, root.ID, "legacy-append", r.Action{Action: "append", Body: "An existing append", Revision: root.Revision}); err != nil {
		t.Fatal(err)
	}
	legacyDDLBytes, err := os.ReadFile("postgres/testdata/legacy_v0140_schema.ddl")
	if err != nil {
		t.Fatal(err)
	}
	legacyDDL := string(legacyDDLBytes)
	auditOnly, outboxOnly, draftOnly := strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
	if _, err := migration.Exec(ctx, `INSERT INTO reviews.drafts(id,owner,data) VALUES('legacy-draft-only','student',
 jsonb_build_object('root_id','unassigned','input',jsonb_build_object('parent_id',$1::text)))`, draftOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(ctx, `ALTER TABLE reviews.audit DISABLE TRIGGER audit_project`); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(ctx, `INSERT INTO reviews.audit(id,data)
 SELECT 'legacy-'||target, jsonb_build_object('Actor','anonymous','Subject','entry/'||target,'Type','reviews.deleted.v1','At',now(),'SchoolID','school')
 FROM unnest($1::text[]) target`, []string{auditOnly, "unassigned"}); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(ctx, `ALTER TABLE reviews.audit ENABLE TRIGGER audit_project`); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(ctx, `CREATE TABLE IF NOT EXISTS reviews.outbox(id text PRIMARY KEY, data jsonb NOT NULL, seq bigint GENERATED ALWAYS AS IDENTITY UNIQUE, sent_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(ctx, `INSERT INTO reviews.outbox(id,data) VALUES('legacy-outbox-only',
 jsonb_build_object('specversion','1.0','id','legacy-outbox-only','source','reviews','type','reviews.deleted.v1',
  'subject','entry/'||$1::text,'time',now(),'data',jsonb_build_object('revision',1)))`, outboxOnly); err != nil {
		t.Fatal(err)
	}
	var runtimeRole string
	if err := service.Repo.(*postgres.Repository).Pool.QueryRow(ctx, `SELECT current_user`).Scan(&runtimeRole); err != nil {
		t.Fatal(err)
	}
	// Remove only the new schema objects to recreate a pre-release database with
	// the same persisted references, receipts, revisions and events as production.
	if _, err := migration.Exec(ctx, `DROP TRIGGER assign_entry_public_id ON reviews.entries; DROP TABLE reviews.entry_public_ids;`); err != nil {
		t.Fatal(err)
	}
	snapshot := func() []byte {
		t.Helper()
		var data []byte
		if err := migration.QueryRow(ctx, `SELECT jsonb_build_object(
 'entries',(SELECT jsonb_agg(t ORDER BY id) FROM reviews.entries t),
 'history',(SELECT jsonb_agg(t ORDER BY id,revision) FROM reviews.history t),
 'identities',(SELECT jsonb_agg(t ORDER BY root_id,subject) FROM reviews.identities t),
 'votes',(SELECT jsonb_agg(t ORDER BY id,subject) FROM reviews.votes t),
 'drafts',(SELECT jsonb_agg(t ORDER BY id) FROM reviews.drafts t),
 'replays',(SELECT jsonb_agg(t ORDER BY key) FROM reviews.replays t),
 'audit',(SELECT jsonb_agg(t ORDER BY id) FROM reviews.audit t),
 'outbox',(SELECT jsonb_agg(t ORDER BY seq) FROM reviews.outbox t),
 'discovery',(SELECT jsonb_agg(t ORDER BY id,revision) FROM reviews.discovery_history t),
 'activity',(SELECT jsonb_agg(t ORDER BY root_id,id) FROM reviews.activity_contributions t))`).Scan(&data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := snapshot()
	rolledBack, err := migration.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rolledBack.Rollback(ctx) })
	if _, err := rolledBack.Exec(ctx, legacyDDL); err != nil {
		t.Fatal(err)
	}
	var assigned int
	if err := rolledBack.QueryRow(ctx, `SELECT count(*) FROM reviews.entry_public_ids`).Scan(&assigned); err != nil || assigned != 8 {
		t.Fatalf("migration did not assign every legacy key before commit: %d, %v", assigned, err)
	}
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var absent bool
	if err := migration.QueryRow(ctx, `SELECT to_regclass('reviews.entry_public_ids') IS NULL`).Scan(&absent); err != nil || !absent || !bytes.Equal(snapshot(), before) {
		t.Fatalf("transaction rollback left the registry or changed prior data: absent=%v, %v", absent, err)
	}
	if _, err := migration.Exec(ctx, legacyDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(ctx, `GRANT SELECT ON reviews.entry_public_ids TO `+runtimeRole); err != nil {
		t.Fatal(err)
	}
	keys := []string{root.ID, parent.ID, child.ID, pending.ID, withdrawn.ID, auditOnly, outboxOnly, draftOnly}
	first := make(map[string]string, len(keys))
	for _, key := range keys {
		first[key] = publicIDFor(t, service, key)
	}
	if _, err := migration.Exec(ctx, `ALTER TABLE reviews.entry_public_ids DROP CONSTRAINT entry_public_ids_reserved_route`); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(ctx, legacyDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.Exec(ctx, legacyDDL); err != nil {
		t.Fatal(err)
	}
	if current := snapshot(); !bytes.Equal(current, before) {
		t.Fatal("migration rewrote legacy business data, linkage, receipts, or events")
	}
	for key, want := range first {
		if got := publicIDFor(t, service, key); got != want {
			t.Fatalf("migration changed an existing assignment: %q, want %q", got, want)
		}
	}
	if view, err := service.Get(ctx, replier, child.ID); err != nil || view.RootID != root.ID || view.ParentID != parent.ID {
		t.Fatalf("migration lost the nested reply referencing a deleted parent: %#v, %v", view, err)
	}
	if _, err := service.Get(ctx, replier, parent.ID); !errors.Is(err, r.ErrNotFound) {
		t.Fatalf("deleted parent visible again: %v", err)
	}
	if result, err := service.Create(ctx, student, "legacy-root", request); err != nil || result != root {
		t.Fatalf("legacy creation receipt lost: %#v, %v", result, err)
	}
	if _, err := migration.Exec(ctx, `INSERT INTO reviews.entry_public_ids(entry_id,public_id) VALUES('unassigned',$1)`, first[root.ID]); err == nil {
		t.Fatal("registry unique constraint accepted an existing ID")
	}
	if _, err := migration.Exec(ctx, `INSERT INTO reviews.entry_public_ids(entry_id,public_id) VALUES('unassigned',$1)`, strings.Repeat("-", 12)); err == nil {
		t.Fatal("registry check constraint accepted a non-base62 ID")
	}
	if _, err := migration.Exec(ctx, `INSERT INTO reviews.entry_public_ids(entry_id,public_id) VALUES('unassigned','presentation')`); err == nil {
		t.Fatal("registry check constraint accepted a reserved route name")
	}
}
