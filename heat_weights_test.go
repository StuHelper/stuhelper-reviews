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

func TestHeatWeightsPublishSharedRevisionAndKeepOlderWritersCompatible(t *testing.T) {
	f, _ := uiReviewFixture(t)
	f.access = &access{}
	f.service.Access = globalPresentationAccess{f.access}
	repo, db := database(t)
	f.service.Repo = repo
	ctx := t.Context()
	const path = "/api/v1/reviews/admin/heat-weights"
	call := func(method, who, key, body string, status int) string {
		t.Helper()
		handler := httpapi.Handler{
			Service: f.service,
			Authenticate: func(*http.Request) (r.Principal, error) {
				return r.Principal{Subject: who}, nil
			},
		}.Routes()
		response := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", key)
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s: %d, want %d: %s", method, who, response.Code, status, response.Body)
		}
		return response.Body.String()
	}
	read := func(wantRevision int64, wantView float64) {
		t.Helper()
		var current struct {
			Revision int64              `json:"revision"`
			Weights  map[string]float64 `json:"weights"`
		}
		if err := json.Unmarshal([]byte(call("GET", "global-admin", "", "", 200)), &current); err != nil || current.Revision != wantRevision || current.Weights["view_weight"] != wantView || len(current.Weights) != 4 {
			t.Fatalf("heat weights = %+v, %v", current, err)
		}
	}
	read(0, 1)
	call("GET", "admin", "", "", 403)
	const request = `{"revision":0,"weights":{"view_weight":7,"favorite_weight":0,"review_weight":0,"interaction_weight":5}}`
	call("PUT", "admin", "publish", request, 403)
	call("PUT", "global-admin", "invalid", strings.Replace(request, `"view_weight":7`, `"view_weight":0`, 1), 400)
	call("PUT", "global-admin", "missing", strings.Replace(request, `,"interaction_weight":5`, "", 1), 400)
	first := call("PUT", "global-admin", "publish", request, 200)
	read(1, 7)
	call("PUT", "global-admin", "stale", request, 409)
	call("PUT", "global-admin", "publish", strings.Replace(request, `"view_weight":7`, `"view_weight":9`, 1), 409)
	if got := call("PUT", "global-admin", "publish", request, 200); got != first {
		t.Fatalf("replay = %s, want %s", got, first)
	}
	if _, err := f.service.SaveRecommendationPolicy(ctx, r.Principal{Subject: "global-admin"}, "recommendation-next", r.RecommendationSettings{
		Revision: 1, MinimumSamples: 4, StronglyRecommendedAt: 4.5, RecommendedAt: 3.5, AverageAt: 2.5,
	}); err != nil {
		t.Fatal(err)
	}
	read(2, 7)
	// A prior backend can still write the preexisting JSON column after rollback.
	if _, err := repo.DB.ExecContext(ctx, `UPDATE reviews.presentations SET data=jsonb_set(data, '{revision}', '3') WHERE school_id='*'`); err != nil {
		t.Fatal(err)
	}
	read(3, 7)
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM reviews.audit WHERE reason='heat_weights_updated'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("heat policy audits = %d, %v", count, err)
	}
}
