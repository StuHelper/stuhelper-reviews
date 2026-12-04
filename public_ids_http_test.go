package reviews_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

func publicEntryID(t *testing.T, service *r.Service, internal string) string {
	t.Helper()
	ids, err := service.PublicIDs(t.Context(), []string{internal})
	if err != nil || !r.ValidPublicID(ids[internal]) {
		t.Fatalf("entry has no public ID: %v", err)
	}
	return ids[internal]
}

func TestReviewHTTPPublicIDs(t *testing.T) {
	f := fixture(t)
	actor := student
	handler := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) {
		return actor, nil
	}}.Routes()
	request := func(method, path, key string, body, response any, status int) {
		t.Helper()
		var reader *bytes.Reader
		if body == nil {
			reader = bytes.NewReader(nil)
		} else {
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(data)
		}
		req := httptest.NewRequest(method, "/api/v1/reviews"+path, reader)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s gave %d, want %d: %s", method, path, rec.Code, status, rec.Body)
		}
		if response != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), response); err != nil {
				t.Fatal(err)
			}
		}
	}
	var root, replayed, second, reply, nested, vote r.Result
	in := input("course", "autumn", 4)
	request("POST", "", "short-create", in, &root, 200)
	request("POST", "", "short-create", in, &replayed, 200)
	request("POST", "", "short-create-second", in, &second, 200)
	if !r.ValidPublicID(root.ID) || root != replayed || !r.ValidPublicID(second.ID) || root.ID == second.ID {
		t.Fatal(root, replayed, second)
	}
	request("POST", "/"+root.ID+"/replies", "short-reply", r.Input{Kind: "reply", TargetID: "course", Body: "Reply", ParentID: root.ID}, &reply, 200)
	request("POST", "/"+reply.ID+"/replies", "short-nested", r.Input{Kind: "reply", TargetID: "course", Body: "Nested", ParentID: reply.ID}, &nested, 200)
	var view r.View
	request("GET", "/"+nested.ID, "", nil, &view, 200)
	if !r.ValidPublicID(reply.ID) || !r.ValidPublicID(nested.ID) || view.ID != nested.ID || view.RootID != root.ID || view.ParentID != reply.ID {
		t.Fatal(view)
	}
	var replies r.Page
	request("GET", "?kind=reply&root_id="+root.ID, "", nil, &replies, 200)
	if len(replies.Items) != 2 {
		t.Fatal(replies)
	}
	internalRoot, err := f.service.ResolvePublicID(t.Context(), root.ID)
	if err != nil || len(internalRoot) != 64 {
		t.Fatal("unexpected internal ID shape", err)
	}
	request("GET", "/"+internalRoot, "", nil, nil, 404)
	request("GET", "?kind=reply&root_id="+internalRoot, "", nil, nil, 404)
	request("POST", "/"+root.ID+"/replies", "legacy-parent", r.Input{Kind: "reply", TargetID: "course", Body: "Legacy", ParentID: internalRoot}, nil, 404)
	for _, sort := range []string{"id", "newest", "recommended"} {
		var first, next r.Page
		query := "?kind=course&limit=1&sort=" + sort
		request("GET", query, "", nil, &first, 200)
		if len(first.Items) != 1 || first.Next == "" {
			t.Fatal(sort, first)
		}
		data, err := base64.RawURLEncoding.DecodeString(first.Next)
		if err != nil || first.Next == first.Items[0].ID || bytes.Contains(data, []byte(internalRoot)) || json.Valid(data) {
			t.Fatal("expected opaque continuation with no entry ID", sort, err)
		}
		for _, invalid := range []string{first.Items[0].ID, first.Next + "x"} {
			request("GET", query+"&after="+url.QueryEscape(invalid), "", nil, nil, 400)
		}
		request("GET", query+"&after="+url.QueryEscape(first.Next)+"&teacher_id=other", "", nil, nil, 400)
		actor = r.Principal{Subject: "other-reader"}
		request("GET", query+"&after="+url.QueryEscape(first.Next), "", nil, nil, 400)
		actor = student
		request("GET", query+"&after="+url.QueryEscape(first.Next), "", nil, &next, 200)
		if len(next.Items) != 1 || next.Items[0].ID == first.Items[0].ID {
			t.Fatal(sort, first, next)
		}
	}
	actor = r.Principal{Subject: "reader"}
	request("POST", "/"+nested.ID+"/actions", "short-vote", r.Action{Action: "vote", Vote: 1}, &vote, 200)
	var votes []r.OwnVote
	request("GET", "/me/votes", "", nil, &votes, 200)
	if vote.ID != nested.ID || len(votes) != 1 || votes[0].ID != nested.ID || votes[0].RootID != root.ID {
		t.Fatal(vote, votes)
	}
	request("GET", "/me/votes?after="+nested.ID, "", nil, &votes, 200)
	if len(votes) != 0 {
		t.Fatal(votes)
	}
	actor = r.Principal{Subject: "member"}
	for _, id := range []string{root.ID, strings.Repeat("Z", 12), internalRoot} {
		request("GET", "/"+id, "", nil, nil, 403)
	}
}

func TestGuardReviewListStopsAfterOneHundredPages(t *testing.T) {
	f := fixture(t)
	ctx := t.Context()
	for i := range 101 {
		if _, err := f.service.Create(ctx, student, fmt.Sprintf("limit-%d", i), input("course", "autumn", 4)); err != nil {
			t.Fatal(err)
		}
	}
	handler := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) {
		return student, nil
	}}.Routes()
	cursor := ""
	seen := map[string]bool{}
	for i := range 100 {
		recorder := httptest.NewRecorder()
		query := "/api/v1/reviews?kind=course&limit=1&after=" + url.QueryEscape(cursor)
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, query, nil))
		var page r.Page
		if err := json.Unmarshal(recorder.Body.Bytes(), &page); recorder.Code != 200 || err != nil || len(page.Items) != 1 {
			t.Fatalf("page %d returned %d: %s", i+1, recorder.Code, recorder.Body)
		}
		if seen[page.Items[0].ID] || i < 99 && page.Next == "" {
			t.Fatalf("unexpected terminal or duplicate on page %d", i+1)
		}
		seen[page.Items[0].ID] = true
		cursor = page.Next
	}
	if cursor != "" {
		t.Fatal("page 100 still allows continuing the traversal")
	}
}
