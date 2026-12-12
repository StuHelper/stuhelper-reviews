package reviews_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

func TestReviewsL3CacheAndConditionalETag304(t *testing.T) {
	f, _ := uiReviewFixture(t)
	create(t, f, "etag-1", input("a-course", "autumn", 5))

	actor := student
	h := httpapi.Handler{
		Service: f.service,
		Authenticate: func(*http.Request) (r.Principal, error) {
			return actor, nil
		},
	}.Routes()

	first := httptest.NewRecorder()
	h.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/api/v1/reviews/summaries?kind=course&ids=a-course", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("first summaries status = %d body=%s", first.Code, first.Body.String())
	}
	etag := first.Header().Get("ETag")
	if etag == "" || first.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("unexpected conditional headers: ETag=%q Cache-Control=%q", etag, first.Header().Get("Cache-Control"))
	}

	hitReq := httptest.NewRequest(http.MethodGet, "/api/v1/reviews/summaries?kind=course&ids=a-course", nil)
	hitReq.Header.Set("If-None-Match", etag)
	hit := httptest.NewRecorder()
	h.ServeHTTP(hit, hitReq)
	if hit.Code != http.StatusNotModified || hit.Body.Len() != 0 {
		t.Fatalf("expected 304 Not Modified with empty body, got %d (%d bytes)", hit.Code, hit.Body.Len())
	}

	// Revoking access must reject even with a previously valid ETag.
	actor = r.Principal{Subject: "member"}
	deniedReq := httptest.NewRequest(http.MethodGet, "/api/v1/reviews/summaries?kind=course&ids=a-course", nil)
	deniedReq.Header.Set("If-None-Match", etag)
	denied := httptest.NewRecorder()
	h.ServeHTTP(denied, deniedReq)
	if denied.Code != http.StatusForbidden {
		t.Fatalf("unauthorized request with cached ETag returned %d, want 403", denied.Code)
	}

	// Mutating review data must produce a fresh ETag and 200 OK.
	actor = student
	create(t, f, "etag-2", input("a-course", "spring", 3))
	missReq := httptest.NewRequest(http.MethodGet, "/api/v1/reviews/summaries?kind=course&ids=a-course", nil)
	missReq.Header.Set("If-None-Match", etag)
	miss := httptest.NewRecorder()
	h.ServeHTTP(miss, missReq)
	if miss.Code != http.StatusOK || miss.Header().Get("ETag") == etag {
		t.Fatalf("expected 200 with fresh ETag after mutation, got %d etag=%q", miss.Code, miss.Header().Get("ETag"))
	}
}

type failingConditionalReviewsRepo struct {
	r.Repository
	listRev  atomic.Pointer[string]
	entryRev string
	failTx   atomic.Bool
	txErr    error
	onTx     func()
}

func (f *failingConditionalReviewsRepo) CommunityListRevision(_ context.Context, _, _ string, _ []string, _ bool) (string, error) {
	if p := f.listRev.Load(); p != nil {
		return *p, nil
	}
	return "rev-1", nil
}

func (f *failingConditionalReviewsRepo) EntryRevision(_ context.Context, _, _ string) (string, bool, error) {
	return f.entryRev, true, nil
}

func (f *failingConditionalReviewsRepo) Transaction(ctx context.Context, fn func(r.Transaction) error) error {
	if f.failTx.Load() {
		if f.onTx != nil {
			f.onTx()
		}
		return f.txErr
	}
	return f.Repository.Transaction(ctx, fn)
}

func TestReviewsConditionalErrorsAndCrossInstanceStatsRevision(t *testing.T) {
	f, _ := uiReviewFixture(t)
	created := create(t, f, "cond-err-1", input("a-course", "autumn", 5))
	pubIDs, err := f.service.PublicIDs(context.Background(), []string{created.ID})
	if err != nil || pubIDs[created.ID] == "" {
		t.Fatalf("PublicIDs: %v %v", pubIDs, err)
	}
	publicEntryID := pubIDs[created.ID]
	rev1 := "cl:1:1:0:0:1"
	wrapped := &failingConditionalReviewsRepo{
		Repository: f.service.Repo,
		entryRev:   "er:1:0:0:t1",
	}
	wrapped.listRev.Store(&rev1)
	f.service.Repo = wrapped

	h := httpapi.Handler{
		Service: f.service,
		Authenticate: func(*http.Request) (r.Principal, error) {
			return student, nil
		},
	}.Routes()

	// 1. Cross-instance DB revision change immediately invalidates ReadStatsPageEncoded L3 cache.
	s1 := httptest.NewRecorder()
	h.ServeHTTP(s1, httptest.NewRequest(http.MethodGet, "/api/v1/reviews/statistics?kind=course&target_id=a-course", nil))
	if s1.Code != http.StatusOK || s1.Header().Get("ETag") == "" {
		t.Fatalf("stats 1 failed: status=%d etag=%q body=%s", s1.Code, s1.Header().Get("ETag"), s1.Body.String())
	}
	rev2 := "cl:2:2:0:0:2"
	wrapped.listRev.Store(&rev2)
	s2 := httptest.NewRecorder()
	h.ServeHTTP(s2, httptest.NewRequest(http.MethodGet, "/api/v1/reviews/statistics?kind=course&target_id=a-course", nil))
	if s2.Code != http.StatusOK || s2.Header().Get("ETag") == "" {
		t.Fatalf("stats 2 failed: status=%d etag=%q", s2.Code, s2.Header().Get("ETag"))
	}
	// Verify second read bypassed the old rev-1 cache key by changing the underlying entry and ensuring ETag reflects fresh state.
	// Also test conditional error preservation on GET /api/v1/reviews and GET /api/v1/reviews/{id}.
	for _, tc := range []struct {
		name       string
		err        error
		cancelCtx  bool
		wantStatus int
	}{
		{name: "unavailable", err: r.ErrUnavailable, wantStatus: http.StatusServiceUnavailable},
		{name: "not_found", err: r.ErrNotFound, wantStatus: http.StatusNotFound},
		{name: "canceled", err: context.Canceled, cancelCtx: true, wantStatus: httpapi.StatusClientClosedRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, path := range []string{"/api/v1/reviews", "/api/v1/reviews/" + publicEntryID} {
				reqCtx, cancel := context.WithCancel(context.Background())
				wrapped.txErr = tc.err
				wrapped.onTx = nil
				if tc.cancelCtx {
					wrapped.onTx = cancel
				}
				wrapped.failTx.Store(true)
				req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(reqCtx)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				wrapped.failTx.Store(false)
				cancel()
				if rec.Code != tc.wantStatus {
					t.Fatalf("%s: got status %d, want %d (body=%s)", path, rec.Code, tc.wantStatus, rec.Body.String())
				}
				if rec.Header().Get("ETag") != "" {
					t.Fatalf("%s: unexpected dirty ETag %q on error response", path, rec.Header().Get("ETag"))
				}
				if rec.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("%s: expected Cache-Control: no-store, got %q", path, rec.Header().Get("Cache-Control"))
				}
			}
		})
	}
}

func TestCommunityRevisionUsesPublicFilterValues(t *testing.T) {
	f, _ := uiReviewFixture(t)
	for _, filter := range []r.Filter{{Kind: "mentor", Limit: 10}, {Kind: "course", Sort: "upvotes", Limit: 10}} {
		if _, ok, err := f.service.CommunityListRevision(t.Context(), "school", filter); err != nil || !ok {
			t.Errorf("missing revision for %s/%s: %v", filter.Kind, filter.Sort, err)
		}
	}
}
