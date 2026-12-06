package reviews_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

func TestRecommendationPolicyHTTPPublishesGlobalRevisionAndLiveSummaries(t *testing.T) {
	f, _ := uiReviewFixture(t)
	f.access = &access{}
	f.service.Access = globalPresentationAccess{f.access}
	repo, db := database(t)
	f.service.Repo = repo
	f.service.Config.Recommendations.MinimumSamples = 1
	create(t, f, "runtime-policy-review", input("course", "autumn", 4))
	ctx := t.Context()
	checkSummary := func(samples int, level string) {
		t.Helper()
		summary, err := f.service.ReadSummaries(ctx, student, "course", []string{"course"}, false)
		if err != nil || summary.Policy.MinimumSamples != samples || len(summary.Items) != 1 || summary.Items[0].Recommendation != level {
			t.Fatalf("summary = %+v, %v", summary, err)
		}
	}
	checkSummary(1, "recommended")

	const path = "/api/v1/reviews/admin/recommendation-policy"
	call := func(method, who, key, body string, status int) string {
		t.Helper()
		h := httpapi.Handler{
			Service: f.service,
			Authenticate: func(*http.Request) (r.Principal, error) {
				return r.Principal{Subject: who}, nil
			},
		}.Routes()
		resp := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		h.ServeHTTP(resp, req)
		if resp.Code != status {
			t.Fatalf("%s %s status = %d, want %d: %s", method, who, resp.Code, status, resp.Body)
		}
		return resp.Body.String()
	}
	var defaults struct {
		MinimumSamples int   `json:"minimum_samples"`
		Revision       int64 `json:"revision"`
	}
	if err := json.Unmarshal([]byte(call("GET", "global-admin", "", "", 200)), &defaults); err != nil || defaults.MinimumSamples != 1 || defaults.Revision != 0 {
		t.Fatalf("unexpected deployment defaults %+v, %v", defaults, err)
	}
	call("GET", "admin", "", "", 403)
	call("PUT", "global-admin", "missing-revision", `{"minimum_samples":2,"average_at":2.5,"recommended_at":3.5,"strongly_recommended_at":4.5}`, 400)
	call("PUT", "global-admin", "bad-thresholds", `{"revision":0,"minimum_samples":2,"average_at":4,"recommended_at":3.5,"strongly_recommended_at":4.5}`, 400)
	request := `{"revision":0,"minimum_samples":2,"average_at":2.5,"recommended_at":3.5,"strongly_recommended_at":4.5}`
	call("PUT", "admin", "publish", request, 403)
	first := call("PUT", "global-admin", "publish", request, 200)
	checkSummary(2, "unrated")
	call("PUT", "global-admin", "stale", request, 409)
	call("PUT", "global-admin", "publish", strings.Replace(request, `"minimum_samples":2`, `"minimum_samples":3`, 1), 409)

	// Site-wide text edits use the same revision but leave recommendation thresholds intact.
	if _, err := f.service.SavePresentation(ctx, r.Principal{Subject: "global-admin"}, "text-change", r.Presentation{SchoolID: "*", Revision: 1, RatingTexts: r.DefaultRatingTexts()}); err != nil {
		t.Fatal(err)
	}
	checkSummary(2, "unrated")
	if got := call("PUT", "global-admin", "publish", request, 200); got != first {
		t.Fatalf("replay changed: %s vs %s", got, first)
	}
	if _, err := repo.DB.ExecContext(ctx, `UPDATE reviews.presentation_history SET revision=20 WHERE revision=1`); err == nil {
		t.Fatal("runtime role could rewrite presentation history")
	}
	var eventCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reviews.audit WHERE reason='recommendation_policy_updated'`).Scan(&eventCount); err != nil || eventCount != 1 {
		t.Fatalf("audit count = %d, %v", eventCount, err)
	}
}
