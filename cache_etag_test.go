package reviews_test

import (
	"net/http"
	"net/http/httptest"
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
