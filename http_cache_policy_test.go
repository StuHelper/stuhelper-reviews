package reviews_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/StuHelper/stuhelper-platform/transport"
	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

func TestReviewNotesConditionalReadsRecheckDisclosure(t *testing.T) {
	f, _ := uiReviewFixture(t)
	teacher := factsFor(f, true)
	f.service.Disclosures = courseNoteFacts{"teacher": teacher}
	if _, err := f.service.PutTeacherNote(t.Context(), r.Principal{Subject: "teacher"}, "course", "first", r.TeacherNoteInput{TeacherNoteText: r.TeacherNoteText{Assessment: "Two exams"}}); err != nil {
		t.Fatal(err)
	}
	f.service.Access = globalPresentationAccess{f.access}
	actor := student
	h := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) { return actor, nil }}.Routes()
	read := func(path, tag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/reviews"+path, nil)
		if tag != "" {
			req.Header.Set("If-None-Match", tag)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	const notes = "/courses/course/teacher-notes"
	for _, tc := range []struct{ path, subject string }{
		{notes, student.Subject},
		{"?kind=course&has_teacher_reply=false", student.Subject},
		{"/presentation?school_id=school", student.Subject},
		{"/admin/presentation?school_id=school", "admin"},
		{"/admin/heat-weights?include_window=true", "global-admin"},
		{"/admin/recommendation-policy", "global-admin"},
	} {
		path := tc.path
		t.Run(path, func(t *testing.T) {
			actor = r.Principal{Subject: tc.subject}
			first := read(path, "")
			tag := first.Header().Get("ETag")
			if first.Code != 200 || !strings.HasPrefix(tag, `"`) || first.Header().Get("Cache-Control") != "private, no-cache" {
				t.Fatalf("initial: %d %v", first.Code, first.Header())
			}
			if hit := read(path, tag); hit.Code != 304 || hit.Body.Len() != 0 || hit.Header().Get("ETag") != tag {
				t.Fatalf("hit: %d %v %s", hit.Code, hit.Header(), hit.Body)
			}
			actor = r.Principal{}
			if denied := read(path, tag); denied.Code != 401 || denied.Header().Get("ETag") != "" || denied.Header().Get("Cache-Control") != "no-store" || denied.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("denied: %d %v", denied.Code, denied.Header())
			}
			if path != notes {
				return
			}
			actor = student
			if !strings.Contains(first.Body.String(), "Two exams") {
				t.Fatal("missing initial note")
			}
			name := teacher.facts.Attributes["real_name"]
			name.MayDisclose = false
			teacher.facts.Attributes["real_name"] = name
			updated := read(path, tag)
			if next := updated.Header().Get("ETag"); updated.Code != 200 || next == "" || next == tag || strings.Contains(updated.Body.String(), "Two exams") {
				t.Fatalf("after disclosure revocation: %d %v %s", updated.Code, updated.Header(), updated.Body)
			}
		})
	}
}

func TestReviewHTTPProblemsRetainDetails(t *testing.T) {
	revision := int64(9007199254740993)
	retry := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	h := httpapi.Handler{Service: &r.Service{}, Authenticate: func(*http.Request) (r.Principal, error) {
		return r.Principal{}, r.ErrorDetail{Base: r.ErrConflict, Subcode: "revision_conflict", Field: "revision", CurrentRevision: &revision, RetryAt: &retry}
	}}.Routes()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/reviews", nil)
	req.Header.Set("If-None-Match", "*")
	req.Header.Set(reviewTextHeader, "v1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var problem struct {
		transport.ProblemDetails
		CurrentRevision int64     `json:"current_revision"`
		Field           string    `json:"field"`
		RetryAt         time.Time `json:"retry_at"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil ||
		w.Code != 409 || problem.Status != 409 || problem.Type == "" || problem.Title == "" ||
		problem.Code != "conflict" || problem.Subcode != "revision_conflict" || problem.Field != "revision" ||
		problem.CurrentRevision != revision || !problem.RetryAt.Equal(retry) ||
		problem.RequestID == "" || problem.RequestID != w.Header().Get("X-Request-ID") ||
		w.Header().Get("Content-Type") != "application/problem+json" ||
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("ETag") != "" {
		t.Fatalf("problem: %v %d %v %s", err, w.Code, w.Header(), w.Body)
	}
	for _, tc := range []struct {
		path, code string
		status     int
	}{
		{"/api/v1/reviews/me/no-such-endpoint", "not_found", 404},
		{"/api/v1/reviews/example/actions", "method_not_allowed", 405},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if tc.status == 405 && w.Header().Get("Allow") != http.MethodPost {
			t.Errorf("Allow: %q", w.Header().Get("Allow"))
		}
		var p transport.ProblemDetails
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || w.Code != tc.status || p.Status != tc.status ||
			p.Code != tc.code || p.RequestID == "" || p.RequestID != w.Header().Get("X-Request-ID") ||
			w.Header().Get("Content-Type") != "application/problem+json" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %v %d %v %s", tc.path, err, w.Code, w.Header(), w.Body)
		}
	}
}
