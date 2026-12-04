package reviews_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

type courseNoteFacts map[string]r.DisclosureProvider

func (f courseNoteFacts) Facts(ctx context.Context, actor r.Principal, school, course, term string) (r.DisclosureFacts, error) {
	if provider := f[actor.Subject]; provider != nil {
		return provider.Facts(ctx, actor, school, course, term)
	}
	return ordinaryDisclosures{}.Facts(ctx, actor, school, course, term)
}

func TestCourseTeacherNoteRequiresTeachingAndCurrentDisclosure(t *testing.T) {
	f, _ := uiReviewFixture(t)
	f.catalog.schools = map[string]string{"foreign-course": "other-school"}
	teacher := factsFor(f, true)
	teacher.facts.TeacherIDs = []string{"another-id", "teacher-a"}
	other := factsFor(f, true)
	other.facts.TeacherIDs = []string{"unrelated-teacher"}
	f.service.Disclosures = courseNoteFacts{"teacher": teacher, "other-teacher": other}
	h := httpapi.Handler{Service: f.service, Authenticate: func(req *http.Request) (r.Principal, error) {
		return r.Principal{Subject: req.Header.Get("X-Teacher-Note-Fixture")}, nil
	}}.Routes()
	request := func(method, account, course, key, body string, code int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/reviews/courses/"+course+"/teacher-notes", strings.NewReader(body))
		req.Header.Set("X-Teacher-Note-Fixture", account)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("%s as %s: HTTP %d, want %d (%s)", method, account, w.Code, code, w.Body.String())
		}
		return w.Body.String()
	}
	const newNote = `{"revision":0,"assessment":"Two exams","references":"Book","office_hours":""}`
	const emptyNote = `{"revision":0,"assessment":" ","references":"","office_hours":""}`
	request("GET", "", "course", "", "", 401)
	request("PUT", student.Subject, "course", "student", newNote, 403)
	request("PUT", "other-teacher", "course", "other", newNote, 403)
	request("PUT", "teacher", "foreign-course", "foreign", newNote, 403)
	request("PUT", "teacher", "course", "empty", emptyNote, 400)
	before := request("GET", "teacher", "course", "", "", 200)
	if !strings.Contains(before, `"can_edit":true`) {
		t.Fatalf("teaching eligibility missing: %s", before)
	}
	saved := request("PUT", "teacher", "course", "first", newNote, 200)
	replay := request("PUT", "teacher", "course", "first", newNote, 200)
	if saved != replay || !strings.Contains(saved, `"teacher_id":"teacher-a"`) {
		t.Errorf("saved and replayed note mismatch or unrelated teacher identity: %s %s", saved, replay)
	}
	const revisionOne = `{"revision":1,"assessment":"Updated","references":"","office_hours":""}`
	request("PUT", "teacher", "course", "first", revisionOne, 409)
	request("PUT", "teacher", "course", "duplicate", newNote, 409)
	published := request("GET", student.Subject, "course", "", "", 200)
	if !strings.Contains(published, `"assessment":"Two exams"`) || !strings.Contains(published, `"teacher_name":"Synthetic Name"`) ||
		!strings.Contains(published, `"can_edit":false`) || strings.Contains(published, `"mine":true`) {
		t.Errorf("unexpected public note: %s", published)
	}
	if summaries, err := f.service.ReadSummaries(t.Context(), student, "course", []string{"course"}, false); err != nil || summaries.Items[0].ReviewCount != 0 {
		t.Errorf("teacher note entered student ratings: %+v, %v", summaries, err)
	}

	name := teacher.facts.Attributes["real_name"]
	revoked := name
	revoked.MayDisclose = false
	teacher.facts.Attributes["real_name"] = revoked
	request("PUT", "teacher", "course", "update", revisionOne, 403)
	if after := request("GET", student.Subject, "course", "", "", 200); strings.Contains(after, "Two exams") {
		t.Errorf("revoked teacher note remained visible: %s", after)
	}
	teacher.facts.Attributes["real_name"] = name
	request("DELETE", "teacher", "course", "delete", `{"revision":1}`, 204)
	request("DELETE", "teacher", "course", "delete", `{"revision":1}`, 204)
	createdAgain := request("PUT", "teacher", "course", "new", newNote, 200)
	var result struct{ Revision int64 }
	if json.Unmarshal([]byte(createdAgain), &result) != nil || result.Revision <= 1 {
		t.Errorf("recreated note reused a stale revision: %s", createdAgain)
	}
	request("PUT", "teacher", "course", "stale", revisionOne, 409)
	if err := f.service.AnonymizeOwner(t.Context(), "teacher", "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatal(err)
	}
	if after := request("GET", student.Subject, "course", "", "", 200); strings.Contains(after, "Two exams") {
		t.Errorf("closed account retained a public teacher note: %s", after)
	}
}
