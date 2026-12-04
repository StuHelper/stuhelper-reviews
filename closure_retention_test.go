package reviews_test

import (
	"errors"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
)

func TestClosedOwnerExpiresOnlyAfterRecordedCompletion(t *testing.T) {
	runtime, ownerDB := database(t)
	ctx := t.Context()
	var role string
	if err := runtime.DB.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerDB.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION reviews.mark_closure_completed(text,text,timestamptz),reviews.prune_closure_markers(integer) TO "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	for _, account := range []string{"expired", "current", "incomplete"} {
		if _, err := ownerDB.ExecContext(ctx, "INSERT INTO reviews.closed_owners(owner,closure_id) VALUES($1,$2)", account, "closure-"+account); err != nil {
			t.Fatal(err)
		}
	}
	finished := time.Now().UTC().AddDate(-1, 0, -1).Truncate(time.Microsecond)
	if err := runtime.RecordClosureCompletion(ctx, "expired", "wrong", finished); err == nil {
		t.Fatal("accepted another closure")
	}
	for range 2 {
		if err := runtime.RecordClosureCompletion(ctx, "expired", "closure-expired", finished); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtime.RecordClosureCompletion(ctx, "expired", "closure-expired", finished.Add(time.Hour)); err == nil {
		t.Fatal("changed completion time")
	}
	if err := runtime.RecordClosureCompletion(ctx, "current", "closure-current", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{1, 0} {
		n, err := runtime.PruneClosureMarkers(ctx, 1)
		if err != nil || n != want {
			t.Fatalf("bounded purge: %d %v", n, err)
		}
	}
	var retained int
	if err := ownerDB.QueryRowContext(ctx, "SELECT count(*) FROM reviews.closed_owners WHERE owner IN ('current','incomplete')").Scan(&retained); err != nil || retained != 2 {
		t.Fatalf("current markers: %d %v", retained, err)
	}
}

func TestClosedTeacherReplyStopsBeingPublicBeforeAndAfterMarkerPruning(t *testing.T) {
	f := fixture(t)
	repo, migration := database(t)
	f.service.Repo = repo
	root := create(t, f, "closure-root", input("course", "spring", 3))
	f.service.Disclosures = factsFor(f, true)
	ctx := t.Context()
	teacher := r.Principal{Subject: "teacher-account"}
	reader := r.Principal{Subject: "reader"}
	reply, err := f.service.Reply(ctx, teacher, root.ID, "teacher-reply", r.Input{
		Kind: "reply", TargetID: "course", Body: "Instructor reply", Disclosures: []string{"real_name", "teacher"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Get(ctx, reader, reply.ID); err != nil {
		t.Fatal(err)
	}
	const closure = "11111111-1111-4111-8111-111111111111"
	if err := f.service.AnonymizeOwner(ctx, teacher.Subject, closure); err != nil {
		t.Fatal(err)
	}
	assertHidden := func() {
		t.Helper()
		if _, err := f.service.Get(ctx, reader, reply.ID); !errors.Is(err, r.ErrNotFound) {
			t.Errorf("closed teacher reply exposed by detail: %v", err)
		}
		roots, err := f.service.List(ctx, reader, r.Filter{Kind: "course", Limit: 10, IncludeReplyPreview: true})
		if err != nil || len(roots.Items) != 1 || roots.Items[0].ReplyCount == nil || *roots.Items[0].ReplyCount != 0 ||
			roots.Items[0].ReplyPreview == nil || len(*roots.Items[0].ReplyPreview) != 0 {
			t.Errorf("closed teacher reply exposed by preview/count: %+v %v", roots, err)
		}
	}
	assertHidden()
	if _, err := migration.ExecContext(ctx, `UPDATE reviews.closed_owners SET closure_completed_at=now()-interval '13 months' WHERE owner=$1`, teacher.Subject); err != nil {
		t.Fatal(err)
	}
	if _, err := migration.ExecContext(ctx, `SELECT reviews.prune_closure_markers(1)`); err != nil {
		t.Fatal(err)
	}
	assertHidden()
	var state string
	if err := migration.QueryRowContext(ctx, `SELECT state FROM reviews.entries WHERE id=$1`, reply.ID).Scan(&state); err != nil || state != "hidden" {
		t.Errorf("reply did not retain a hidden entry: %s %v", state, err)
	}
}
