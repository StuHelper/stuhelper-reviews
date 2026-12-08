package reviews_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/StuHelper/stuhelper-platform/policy"
	reviews "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

type stubReviewsPolicyRepo struct {
	policy.Repository
	values map[policy.Target]json.RawMessage
	err    error
}

func (r *stubReviewsPolicyRepo) Effective(_ context.Context, target policy.Target) (policy.Persisted, error) {
	if r.err != nil {
		return policy.Persisted{}, r.err
	}
	if v, ok := r.values[target]; ok {
		return policy.Persisted{Target: target, Revision: policy.Revision{Revision: 1, Value: v}}, nil
	}
	if target.SchoolID != "" {
		global := policy.Target{Key: target.Key}
		if v, ok := r.values[global]; ok {
			return policy.Persisted{Target: global, Revision: policy.Revision{Revision: 1, Value: v}}, nil
		}
	}
	return policy.Persisted{}, policy.ErrNotFound
}

func TestReviewsPolicyDescriptorsAndDynamicEvaluation(t *testing.T) {
	reg := policy.NewRegistry()
	descs := reviews.PolicyDescriptors()
	if len(descs) != 7 {
		t.Fatalf("expected 7 review policy descriptors, got %d", len(descs))
	}
	for _, d := range descs {
		if err := reg.Register(d); err != nil {
			t.Fatalf("register %s: %v", d.Key, err)
		}
	}
	repo := &stubReviewsPolicyRepo{values: map[policy.Target]json.RawMessage{}}
	store := policy.NewStore(reg, repo, time.Minute)
	svc := &reviews.Service{Policies: store}

	fold, err := svc.LowScoreFoldThreshold(t.Context(), "school-a")
	if err != nil || fold != -10 {
		t.Fatalf("default fold=%d err=%v", fold, err)
	}
	faqDur, err := svc.FAQMinReadDuration(t.Context())
	if err != nil || faqDur != 20*time.Second {
		t.Fatalf("default faq=%v err=%v", faqDur, err)
	}

	repo.values[policy.Target{Key: reviews.PolicyLowScoreFoldThreshold, SchoolID: "school-a"}] = json.RawMessage(`-25`)
	repo.values[policy.Target{Key: reviews.PolicyFAQMinReadSeconds}] = json.RawMessage(`45`)
	store.Invalidate("")

	fold, err = svc.LowScoreFoldThreshold(t.Context(), "school-a")
	if err != nil || fold != -25 {
		t.Fatalf("override fold=%d err=%v", fold, err)
	}
	faqDur, err = svc.FAQMinReadDuration(t.Context())
	if err != nil || faqDur != 45*time.Second {
		t.Fatalf("override faq=%v err=%v", faqDur, err)
	}

	// Display policies fall back to last-known on outage, while gating policies fail closed.
	repo.err = errors.New("db down")
	store.Invalidate("")
	fold, err = svc.LowScoreFoldThreshold(t.Context(), "school-a")
	if err != nil || fold != -25 {
		t.Fatalf("fallback fold=%d err=%v", fold, err)
	}
	if _, err := svc.FAQMinReadDuration(t.Context()); !errors.Is(err, reviews.ErrUnavailable) {
		t.Fatalf("expected FAQMinReadDuration to fail closed on outage, got %v", err)
	}
}

func TestReviewsSummariesConditionalETagAndLiveRevocation(t *testing.T) {
	f := fixture(t)
	f.service.Catalog = &summaryCatalog{
		catalog:   f.catalog,
		aliases:   map[string]map[string]string{},
		orderKeys: map[string]int{"autumn": 20263},
	}
	f.now = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	create(t, f, "sum-etag-1", input("course", "autumn", 4))

	reader := reviews.Principal{Subject: "reader-1"}
	router := (httpapi.Handler{
		Service:      f.service,
		Authenticate: func(*http.Request) (reviews.Principal, error) { return reader, nil },
	}).Routes()

	get := func(path, inm string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	first := get("/api/v1/reviews/summaries?kind=course&ids=course", "")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag == "" || first.Header().Get("Cache-Control") != "private, no-cache" || first.Header().Get("Vary") == "" {
		t.Fatalf("first summaries: code=%d header=%v body=%s", first.Code, first.Header(), first.Body.String())
	}
	// Advance clock (GeneratedAt changes) — ETag must still match and return 304.
	f.now = f.now.Add(30 * time.Second)
	second := get("/api/v1/reviews/summaries?kind=course&ids=course", tag)
	if second.Code != http.StatusNotModified || second.Body.Len() != 0 || second.Header().Get("ETag") != tag {
		t.Fatalf("conditional 304 summaries: code=%d header=%v body=%s", second.Code, second.Header(), second.Body.String())
	}
	// Verify paginated community list exposes low_score_fold_threshold and stable ETag/304 with next cursor.
	createAs(t, f, reviews.Principal{Subject: "student-2"}, "sum-etag-2", input("course", "autumn", 5))
	listFirst := get("/api/v1/reviews?kind=course&limit=1", "")
	listTag := listFirst.Header().Get("ETag")
	if listFirst.Code != http.StatusOK || listTag == "" || listFirst.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("first list: code=%d header=%v body=%s", listFirst.Code, listFirst.Header(), listFirst.Body.String())
	}
	var decodedPage reviews.Page
	if err := json.Unmarshal(listFirst.Body.Bytes(), &decodedPage); err != nil {
		t.Fatal(err)
	}
	if decodedPage.Next == "" || decodedPage.LowScoreFoldThreshold == nil || *decodedPage.LowScoreFoldThreshold != -10 {
		t.Fatalf("unexpected page fields: next=%q fold=%v", decodedPage.Next, decodedPage.LowScoreFoldThreshold)
	}
	listSecond := get("/api/v1/reviews?kind=course&limit=1", listTag)
	if listSecond.Code != http.StatusNotModified || listSecond.Body.Len() != 0 || listSecond.Header().Get("ETag") != listTag {
		t.Fatalf("conditional 304 list: code=%d header=%v body=%s", listSecond.Code, listSecond.Header(), listSecond.Body.String())
	}
	// After creating a new review, summary cache invalidates immediately and returns a new ETag.
	afterWrite := get("/api/v1/reviews/summaries?kind=course&ids=course", tag)
	if afterWrite.Code != http.StatusOK || afterWrite.Header().Get("ETag") == "" || afterWrite.Header().Get("ETag") == tag {
		t.Fatalf("post-write summaries should miss 304 and emit new ETag: code=%d old=%s new=%s", afterWrite.Code, tag, afterWrite.Header().Get("ETag"))
	}
	tagAfterWrite := afterWrite.Header().Get("ETag")

	// BatchApprove invalidates summaries immediately so old ETag does not 304.
	f.moderation.outcome = "pending"
	pending := createAs(t, f, reviews.Principal{Subject: "student-3"}, "sum-etag-3", input("course", "autumn", 5))
	f.moderation.outcome = ""
	if _, err := f.service.BatchApprove(t.Context(), reviews.Principal{Subject: "admin"}, "batch-approve-etag", reviews.AdminBatchApproveRequest{
		SchoolID: "school",
		Items:    []reviews.AdminBatchItem{{ObjectID: pending.ID, Revision: pending.Revision}},
	}); err != nil {
		t.Fatalf("BatchApprove: %v", err)
	}
	afterBatch := get("/api/v1/reviews/summaries?kind=course&ids=course", tagAfterWrite)
	if afterBatch.Code != http.StatusOK || afterBatch.Header().Get("ETag") == tagAfterWrite {
		t.Fatalf("post-BatchApprove summaries returned stale ETag: code=%d old=%s new=%s", afterBatch.Code, tagAfterWrite, afterBatch.Header().Get("ETag"))
	}

	// Cross-instance visibility: a second Service sharing the same PG18 DB sees hides immediately.
	peer, err := reviews.New(f.service.Repo, f.service.Catalog, f.access, f.moderation, profiles{}, reviews.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	peer.Clock = func() time.Time { return f.now }
	peerBefore, err := peer.ReadSummaries(t.Context(), reader, "course", []string{"course"}, false)
	if err != nil || len(peerBefore.Items) != 1 || peerBefore.Items[0].ReviewCount != 3 {
		t.Fatalf("peer before hide: %+v err=%v", peerBefore, err)
	}
	if _, err := f.service.Apply(t.Context(), reviews.Principal{Subject: "admin"}, reviews.Decision{
		ID: "hide-cross-instance", ObjectID: pending.ID, Revision: pending.Revision + 1, Action: "hide", Reason: "cross instance check",
	}); err != nil {
		t.Fatalf("Apply hide: %v", err)
	}
	peerAfter, err := peer.ReadSummaries(t.Context(), reader, "course", []string{"course"}, false)
	if err != nil || len(peerAfter.Items) != 1 || peerAfter.Items[0].ReviewCount != 2 {
		t.Fatalf("peer after hide should see count=2 immediately, got %+v err=%v", peerAfter, err)
	}

	// Catalog course merge invalidates summary cache immediately even with no Reviews write.
	createAs(t, f, reviews.Principal{Subject: "student-merge"}, "sum-etag-merge", input("other", "autumn", 5))
	catPort := f.service.Catalog.(*summaryCatalog)
	beforeMerge, err := f.service.ReadSummaries(t.Context(), reader, "course", []string{"course"}, false)
	if err != nil || len(beforeMerge.Items) != 1 || beforeMerge.Items[0].ReviewCount != 2 {
		t.Fatalf("before merge: %+v err=%v", beforeMerge, err)
	}
	catPort.aliases["course"] = map[string]string{"other": "course"}
	afterMerge, err := f.service.ReadSummaries(t.Context(), reader, "course", []string{"course"}, false)
	if err != nil || len(afterMerge.Items) != 1 || afterMerge.Items[0].ReviewCount != 3 {
		t.Fatalf("after catalog merge should see count=3 immediately, got %+v err=%v", afterMerge, err)
	}

	// Revoking access must return 403 no-store with no ETag even with matching If-None-Match or '*'.
	f.access.revoked = true
	for _, inm := range []string{tag, "*"} {
		denied := get("/api/v1/reviews/summaries?kind=course&ids=course", inm)
		if denied.Code != http.StatusForbidden || denied.Header().Get("Cache-Control") != "no-store" || denied.Header().Get("ETag") != "" {
			t.Fatalf("revoked summaries (%s): code=%d header=%v", inm, denied.Code, denied.Header())
		}
	}
}
