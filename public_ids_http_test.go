package reviews_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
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
		if sort == "id" && first.Next != first.Items[0].ID {
			t.Fatal(sort, first)
		}
		if sort != "id" {
			data, err := base64.RawURLEncoding.DecodeString(first.Next)
			var cursor struct{ ID string }
			if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.ID != first.Items[0].ID || !r.ValidPublicID(cursor.ID) {
				t.Fatal("ranked cursor lacks a public ID", sort, err)
			}
		}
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
