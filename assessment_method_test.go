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

func TestAssessmentMethodUsesExplicitTagsOnVisibleCourseReviews(t *testing.T) {
	f, _ := uiReviewFixture(t)
	h := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) {
		return student, nil
	}}.Routes()
	post := func(key, fields string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/reviews", strings.NewReader(fields))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("%s: HTTP %d, want %d (%s)", key, w.Code, want, w.Body.String())
		}
	}
	const course = `{"kind":"course","target_id":"course","term_id":"spring","title":"Course","body":"Experience","ratings":[4,4,4,4,4],"signed":false`
	post("closed-one", course+`,"assessment_method":"closed_book"}`, http.StatusOK)
	post("closed-two", course+`,"assessment_method":"closed_book"}`, http.StatusOK)
	post("open", course+`,"assessment_method":"open_book"}`, http.StatusOK)
	post("none", course+`}`, http.StatusOK)
	post("unknown", course+`,"assessment_method":"unknown"}`, http.StatusBadRequest)
	post("invalid-null", course+`,"assessment_method":null}`, http.StatusBadRequest)
	post("invalid-mentor", `{"kind":"mentor","target_id":"teacher-a","title":"Mentor","body":"Experience","ratings":[0,0,0,0,0],"signed":false,"assessment_method":"closed_book"}`, http.StatusBadRequest)
	f.moderation.outcome = "pending"
	post("pending", course+`,"assessment_method":"presentation"}`, http.StatusOK)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/reviews/summaries?kind=course&ids=course&include_charts=true", nil))
	var result struct {
		Items []struct {
			ReviewCount int `json:"review_count"`
			Assessments []struct {
				Method string `json:"method"`
				Count  int    `json:"count"`
			} `json:"assessment_methods"`
		} `json:"items"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Items) != 1 {
		t.Fatalf("summary: HTTP %d %s", w.Code, w.Body.String())
	}
	item := result.Items[0]
	if item.ReviewCount != 4 || len(item.Assessments) != 2 ||
		item.Assessments[0].Method != "closed_book" || item.Assessments[0].Count != 2 ||
		item.Assessments[1].Method != "open_book" || item.Assessments[1].Count != 1 {
		t.Fatalf("invalid assessment distribution: %+v", item)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/reviews?kind=course&target_id=course", nil))
	if w.Code != http.StatusOK || strings.Count(w.Body.String(), `"assessment_method":`) != 3 {
		t.Errorf("visible list dropped tags or wrote a default: HTTP %d %s", w.Code, w.Body.String())
	}
}
