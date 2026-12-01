package reviews_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

func TestCourseReadingGatesAllPublicationPaths(t *testing.T) {
	f := fixture(t)
	ctx := t.Context()
	content := input("course", "autumn", 4)
	existing := create(t, f, "existing", content)
	existingID := publicEntryID(t, f.service, existing.ID)
	withdrawn, err := f.service.Action(ctx, student, existing.ID, "withdraw-for-faq",
		r.Action{Action: "withdraw", Revision: existing.Revision})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := f.service.SaveDraft(ctx, student, "", "faq-draft", content, 0)
	if err != nil {
		t.Fatal(err)
	}

	required := true
	f.service.CourseReading = func(_ context.Context, p r.Principal) (bool, error) {
		if p != student {
			t.Fatalf("reading policy called for the wrong owner: %v", p)
		}
		return required, nil
	}
	handler := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) {
		return student, nil
	}}.Routes()
	send := func(path, key string, body any, expected int) {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != expected {
			t.Fatalf("%s returned %d: %s", path, rec.Code, rec.Body.String())
		}
		if expected == http.StatusConflict {
			var problem httpErrorPayload
			if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil ||
				problem.Code != "conflict" || problem.Subcode != "review_faq_confirmation_required" {
				t.Fatalf("%s: unexpected error %+v (%v)", path, problem, err)
			}
		}
	}

	submit := func(expectCreate, expectUpdate int) {
		send("/api/v1/reviews", "faq-create", content, expectCreate)
		send("/api/v1/reviews/me/drafts/"+draft.ID+"/publish", "faq-publish",
			r.PublishDraft{Revision: draft.Revision, Input: content}, expectUpdate)
		send("/api/v1/reviews/"+existingID+"/actions", "faq-republish",
			r.Action{Action: "republish", Revision: withdrawn.Revision, Input: &content}, expectUpdate)
	}
	submit(http.StatusConflict, http.StatusConflict)
	if _, err := f.service.GetDraft(ctx, student, draft.ID); err != nil {
		t.Fatalf("blocked publication removed the draft: %v", err)
	}
	list, err := f.service.List(ctx, student, r.Filter{Kind: "course", TargetID: "course", Limit: 20})
	if err != nil || len(list.Items) != 0 {
		t.Fatalf("blocked publication produced visible reviews: %v, %v", list, err)
	}
	send("/api/v1/reviews", "faq-mentor", r.Input{
		Kind: "mentor", TargetID: "teacher-a", Title: "Guide", Body: "Mentor text",
	}, http.StatusOK)
	required = false
	submit(http.StatusOK, http.StatusOK)
	required = true
	submit(http.StatusOK, http.StatusOK)
}

func TestCommunityReadQuotaUsesTheAuthenticatedAccount(t *testing.T) {
	f := fixture(t)
	ctx := t.Context()
	entry := create(t, f, "quota-review", input("course", "autumn", 4))
	entryID := publicEntryID(t, f.service, entry.ID)
	remaining := map[string]int{student.Subject: 1, "reader": 1}
	handler := httpapi.Handler{
		Service: f.service,
		Authenticate: func(req *http.Request) (r.Principal, error) {
			return r.Principal{Subject: req.Header.Get("X-Test-Account")}, nil
		},
		AllowCommunityRead: func(principal r.Principal) bool {
			remaining[principal.Subject]--
			return remaining[principal.Subject] >= 0
		},
	}.Routes()
	send := func(account, path string, status int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Test-Account", account)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s returned %d: %s", path, response.Code, response.Body.String())
		}
		if status == http.StatusTooManyRequests && (response.Header().Get("Retry-After") != "60" ||
			!bytes.Contains(response.Body.Bytes(), []byte(`"code":"rate_limited"`))) {
			t.Fatalf("invalid retry response: %s", response.Body.String())
		}
	}
	send("", "/api/v1/reviews", http.StatusUnauthorized)
	send(student.Subject, "/api/v1/reviews/"+entryID, http.StatusOK)
	send(student.Subject, "/api/v1/reviews?limit=1", http.StatusTooManyRequests)
	send(student.Subject, "/api/v1/reviews/statistics", http.StatusTooManyRequests)
	send(student.Subject, "/api/v1/reviews/summaries", http.StatusTooManyRequests)
	send("reader", "/api/v1/reviews/"+entryID, http.StatusOK)
	if _, counted := remaining[""]; counted {
		t.Fatal("anonymous traffic consumed the account quota")
	}
	if _, err := f.service.Get(ctx, student, entry.ID); err != nil {
		t.Fatal("rate limit changed stored content", err)
	}
}
