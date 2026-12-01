package reviews_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
	"github.com/StuHelper/stuhelper-reviews/postgres"
)

func TestReadingPolicyRoutesAndFalsePositives(t *testing.T) {
	f := fixture(t)
	f.service.Catalog = &summaryCatalog{catalog: f.catalog}
	repo := f.service.Repo.(*postgres.Repository)
	var privacy atomic.Bool
	policy, err := r.NewReadingAccess(repo, r.ReadingAccessSettings{
		RejectScript: true, AutoSuspend: true, InspectionUser: "isolated-inspector",
		EvidenceKey: make([]byte, 32), EvidenceVersion: "test", PrivacyCurrent: func(context.Context) bool { return privacy.Load() },
	})
	if err != nil {
		t.Fatal(err)
	}
	internalTarget := create(t, f, "published", input("course", "autumn", 5)).ID
	target := publicEntryID(t, f.service, internalTarget)
	h := httpapi.Handler{
		Service: f.service, ReadingAccess: policy,
		Authenticate: func(req *http.Request) (r.Principal, error) {
			return r.Principal{Subject: req.Header.Get("X-Fixture-Account")}, nil
		},
		ReadingNetworkAddress: func(*http.Request) netip.Addr { return netip.MustParseAddr("192.0.2.42") },
	}.Routes()
	request := func(method, path, owner, ua string, status int, code string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Fixture-Account", owner)
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		req.Header.Set("X-Forwarded-For", "192.0.2.60")
		req.Header.Set("X-Devtools", "true")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || code != "" && !strings.Contains(w.Body.String(), code) {
			t.Fatalf("%s %s: got %d %s, wanted %d %s", method, path, w.Code, w.Body, status, code)
		}
		if method == http.MethodHead && w.Body.Len() != 0 {
			t.Fatal("HEAD returned a body")
		}
		return w
	}
	const base = "/api/v1/reviews"
	for _, path := range []string{base, base + "/" + target, base + "/statistics?kind=course&target_id=course", base + "/summaries?kind=course&ids=course"} {
		request("GET", path, "", "curl/8.2.1", 401, "unauthenticated")
		request("GET", path, "member", "curl/8.2.1", 403, "admission_required")
		request("GET", path, "reader", "python-requests/2.32.3", 403, "automation_request_rejected")
		request("HEAD", path, "reader", "Go-http-client/2.0", 403, "")
		request("GET", path, "reader", "", 200, "")
	}
	for _, agent := range []string{"HeadlessChrome/131.0", "old-WebView", "Mozilla/5.0 (curl/8.2.1)", "curlish/8", "Helper curl/8"} {
		request("GET", base+"/"+target, "reader", agent, 200, "")
	}
	request("GET", base+"/me/entries", student.Subject, "curl/8.2.1", 200, "")
	request("GET", base+"/presentation?school_id=school", student.Subject, "curl/8.2.1", 200, "")

	var data int
	if err = repo.DB.QueryRow(`SELECT (SELECT count(*) FROM reviews.reading_coverage)+(SELECT count(*) FROM reviews.reading_evidence)`).Scan(&data); err != nil || data != 0 {
		t.Fatalf("unpublished privacy recorded evidence: %d %v", data, err)
	}
	privacy.Store(true)
	coverageReader := r.Principal{Subject: "coverage-reader"}
	internalView, err := f.service.Get(t.Context(), coverageReader, internalTarget)
	if err != nil {
		t.Fatal(err)
	}
	policy.ObserveDetail(t.Context(), coverageReader, internalView)
	request("GET", base+"/"+target, coverageReader.Subject, "", 200, "")
	assertReadingCount(t, repo.DB, `SELECT count(DISTINCT object_digest) FROM reviews.reading_coverage WHERE owner='coverage-reader'`, 1)
	for i := range 35 {
		request("GET", base+"/"+target, fmt.Sprintf("nat-%d", i), "", 200, "")
	}
	for range 30 {
		request("GET", base, "isolated-inspector", "curl/8.2.1", 200, "")
	}
	w := request("GET", base, "isolated-inspector", "curl/8.2.1", 429, "rate_limited")
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("missing retry value")
	}
	request("GET", base, "reader", "curl/8.2.1", 403, "automation_request_rejected")
	if err = repo.DB.QueryRow(`SELECT count(*) FROM reviews.reading_evidence`).Scan(&data); err != nil || data != 0 {
		t.Fatalf("weak behavior counted as strong: %d %v", data, err)
	}
}

func TestReadingQuotaSharedAcrossInstances(t *testing.T) {
	repo, db := database(t)
	ctx := context.Background()
	repo2 := &postgres.Repository{DB: repo.DB}
	var allowed, limited atomic.Int32
	parallelReading(t, 260, func(i int) error {
		servers := [2]*postgres.Repository{repo, repo2}
		wait, err := servers[i%2].TakeReadingQuota(ctx, "one-account", 240)
		switch {
		case err != nil:
			return err
		case wait == 0:
			allowed.Add(1)
		case wait >= 1 && wait <= 60:
			limited.Add(1)
		default:
			return fmt.Errorf("invalid retry delay: %d", wait)
		}
		return nil
	})
	if allowed.Load() != 240 || limited.Load() != 20 {
		t.Fatalf("allowed/limited: %d/%d", allowed.Load(), limited.Load())
	}
	if wait, err := repo2.TakeReadingQuota(ctx, "different-account", 240); err != nil || wait != 0 {
		t.Fatalf("different account: %d %v", wait, err)
	}
	execReading(t, db, `UPDATE reviews.reading_quota SET until_at=now()-interval '1 second' WHERE owner='one-account'`)
	if wait, err := repo2.TakeReadingQuota(ctx, "one-account", 240); err != nil || wait != 0 {
		t.Fatalf("fixed window did not reset: %d %v", wait, err)
	}
}

func TestReadingCaseConcurrentThirdHitAndAppeals(t *testing.T) {
	repo, db := database(t)
	ctx := context.Background()
	seedPriorReadingHits(t, db, "reader")
	execReading(t, db, `ALTER TABLE reviews.outbox ADD CONSTRAINT stop_reading_event CHECK (data->>'type'<>'reviews.reading_case_changed.v1')`)
	if state, created, err := repo.RecordReadingHit(ctx, "reader", "unit", ""); err == nil || created || state.State != "clear" {
		t.Fatalf("outbox failure did not roll back: %+v %v %v", state, created, err)
	}
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_cases`, 0)
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_case_audit`, 0)
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_evidence`, 2)
	execReading(t, db, `ALTER TABLE reviews.outbox DROP CONSTRAINT stop_reading_event`)
	var created atomic.Int32
	parallelReading(t, 24, func(int) error {
		state, first, err := repo.RecordReadingHit(ctx, "reader", "unit", "redacted")
		if first {
			created.Add(1)
		}
		if err == nil && (state.State != "temporary" || state.Until == nil || state.AppealPath == "") {
			return fmt.Errorf("wrong restriction state: %+v", state)
		}
		return err
	})
	if created.Load() != 1 {
		t.Fatalf("concurrent third hit created %d cases", created.Load())
	}
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_evidence WHERE case_id IS NOT NULL`, 3)
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_case_audit WHERE action='automatic'`, 1)
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.outbox`, 1)
	state, err := repo.CurrentReadingState(ctx, "reader")
	if err != nil || time.Until(*state.Until) <= 23*time.Hour {
		t.Fatalf("wrong temporary expiry: %+v %v", state, err)
	}
	if _, err = repo.SubmitReadingAppeal(ctx, "somebody-else", state.CaseID, "test", "challenge"); !errors.Is(err, r.ErrNotFound) {
		t.Fatalf("appeal disclosed another account's case: %v", err)
	}
	receipt, err := repo.SubmitReadingAppeal(ctx, "reader", state.CaseID, "test", "challenge")
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := repo.SubmitReadingAppeal(ctx, "reader", state.CaseID, "test", "challenge")
	if err != nil || repeated != receipt {
		t.Fatalf("replay: %+v vs %+v, %v", repeated, receipt, err)
	}
	if _, err = repo.SubmitReadingAppeal(ctx, "reader", state.CaseID, "test", "different"); !errors.Is(err, r.ErrConflict) {
		t.Fatalf("mutable appeal replay: %v", err)
	}
	decision := r.ReadingDecision{Action: "permanent", ExpectedRevision: 2, Reason: "verified case"}
	parallelReading(t, 10, func(int) error {
		c, err := repo.MakeReadingDecision(ctx, "owner", state.CaseID, "decision", decision)
		if err == nil && (c.Revision != 3 || c.Restriction.State != "permanent") {
			return fmt.Errorf("wrong decision replay: %+v", c)
		}
		return err
	})
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_case_audit WHERE action='permanent'`, 1)
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.outbox`, 3)
	_, err = repo.MakeReadingDecision(ctx, "owner", state.CaseID, "stale", r.ReadingDecision{Action: "lift", ExpectedRevision: 2, Reason: "too old"})
	if !errors.Is(err, r.ErrConflict) {
		t.Fatalf("stale decision accepted: %v", err)
	}
	if _, err = repo.MakeReadingDecision(ctx, "owner", state.CaseID, "lift", r.ReadingDecision{Action: "lift", ExpectedRevision: 3, Reason: "restored"}); err != nil {
		t.Fatal(err)
	}
	other := &postgres.Repository{DB: repo.DB}
	clear, err := other.CurrentReadingState(ctx, "reader")
	if err != nil || clear.State != "clear" {
		t.Fatalf("lift not visible to other instance: %+v %v", clear, err)
	}
	_, createdAgain, err := other.RecordReadingHit(ctx, "reader", "unit", "")
	if err != nil || createdAgain {
		t.Fatalf("old evidence reactivated after a lift: %v %v", createdAgain, err)
	}
}

func TestReadingExpiryAndRetention(t *testing.T) {
	repo, db := database(t)
	ctx := context.Background()
	execReading(t, db, `INSERT INTO reviews.reading_cases(id,owner,revision,state,until_at,created_at,updated_at,resolved_at) VALUES
 ('expired','reader',1,'temporary',now()-interval '1 second',now()-interval '25 hours',now(),NULL),
 ('resolved','another',2,'clear',NULL,now()-interval '200 days',now()-interval '181 days',now()-interval '181 days'),
 ('appealed','third',2,'temporary',now()-interval '150 days',now()-interval '151 days',now(),NULL)`)
	execReading(t, db, `INSERT INTO reviews.reading_appeals VALUES ('receipt','appealed','key','appeal',now()-interval '200 days')`)
	execReading(t, db, `INSERT INTO reviews.reading_evidence(owner,window_start,recorded_at,coverage,key_version,network_digest,case_id) VALUES
 ('third',now()-interval '150 days',now()-interval '150 days',60,'unit','','appealed'),
 ('reader',now()-interval '31 days',now()-interval '31 days',60,'unit','','expired')`)
	state, err := repo.CurrentReadingState(ctx, "reader")
	if err != nil || state.State != "clear" {
		t.Fatalf("expired restriction still active: %+v %v", state, err)
	}
	if err = repo.PruneReadingAccess(ctx, 100); err != nil {
		t.Fatal(err)
	}
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_cases WHERE id='resolved'`, 0)
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_evidence WHERE owner='reader'`, 0)
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_evidence WHERE owner='third'`, 1)
	assertReadingCount(t, db, `SELECT count(*) FROM reviews.reading_appeals WHERE case_id='appealed'`, 1)
}

func seedPriorReadingHits(t *testing.T, db *sql.DB, owner string) {
	t.Helper()
	execReading(t, db, `INSERT INTO reviews.reading_evidence(owner,window_start,recorded_at,coverage,key_version,network_digest)
 SELECT $1,now()-i*interval '5 minutes',now()-i*interval '5 minutes'-interval '10 minutes',60,'unit',''
 FROM generate_series(1,2) AS old(i)`, owner)
	execReading(t, db, `INSERT INTO reviews.reading_coverage(owner,window_start,key_version,object_digest)
 SELECT $1,date_bin(interval '1 minute',now(),timestamp with time zone '2000-01-01 UTC'),'unit',i::text FROM generate_series(1,60) AS seen(i)`, owner)
}

func execReading(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func assertReadingCount(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("count %d; expected %d, error %v", got, want, err)
	}
}

func parallelReading(t *testing.T, n int, op func(int) error) {
	t.Helper()
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if err := op(i); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}
