package reviews_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	reviews "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

func TestHTTPAdminAndDraftsUseReviewPublicIDs(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	root := create(t, f, "public-admin-root", input("course", "autumn", 4))
	replyInput := reviews.Input{Kind: "reply", TargetID: "course", ParentID: root.ID, Body: "A reply in the discussion"}
	reply, err := f.service.Reply(ctx, student, root.ID, "public-admin-reply", replyInput)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := f.service.PublicIDs(ctx, []string{root.ID, reply.ID})
	if err != nil {
		t.Fatal(err)
	}
	rootID, replyID := ids[root.ID], ids[reply.ID]
	if !reviews.ValidPublicID(rootID) || !reviews.ValidPublicID(replyID) || rootID == replyID {
		t.Fatalf("invalid distinct public IDs %q and %q", rootID, replyID)
	}

	actor := reviews.Principal{Subject: "admin"}
	h := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (reviews.Principal, error) { return actor, nil }}.Routes()
	const adminPath = "/api/v1/reviews/admin/entries/"
	const draftsPath = "/api/v1/reviews/me/drafts"
	call := func(method, path, key, body string, status int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		h.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, rec.Code, status, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), root.ID) || strings.Contains(rec.Body.String(), reply.ID) {
			t.Fatalf("internal ID exposed in %s: %s", path, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	checkAdmin := func(view reviews.AdminEntry) {
		t.Helper()
		if view.ID != replyID || view.RootID != rootID || view.ParentID != rootID || view.Input.ParentID != rootID {
			t.Fatalf("admin entry identifier mismatch: %+v", view)
		}
	}
	var detail reviews.AdminEntry
	if err := json.Unmarshal(call(http.MethodGet, adminPath+replyID+"?include_moderation_details=true", "", "", http.StatusOK), &detail); err != nil {
		t.Fatal(err)
	}
	checkAdmin(detail)
	var history []reviews.AdminEntry
	if err := json.Unmarshal(call(http.MethodGet, adminPath+replyID+"/history?include_moderation_details=true", "", "", http.StatusOK), &history); err != nil || len(history) == 0 {
		t.Fatalf("admin history missing: %+v %v", history, err)
	}
	checkAdmin(history[0])
	call(http.MethodGet, adminPath+reply.ID, "", "", http.StatusNotFound)

	actor = student
	for _, field := range []string{"root_id", "after"} {
		for _, id := range []string{rootID, "UnknownEntry"} {
			call(http.MethodGet, strings.TrimSuffix(adminPath, "/")+"?school_id=school&"+field+"="+id, "", "", http.StatusForbidden)
		}
	}
	actor = reviews.Principal{Subject: "member"}
	const composePath = "/api/v1/reviews/compose?kind=reply&target_id=course&include_own_context=true&parent_id="
	call(http.MethodGet, composePath+rootID, "", "", http.StatusForbidden)
	call(http.MethodGet, composePath+"UnknownEntry", "", "", http.StatusForbidden)

	actor = student
	draft, err := f.service.SaveDraft(ctx, student, "ordinary-notes", "shortid-ordinary-draft", replyInput, 0)
	if err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "/api/v1/reviews/"+replyID+"/actions", "shortid-withdraw", `{"action":"withdraw","revision":1}`, http.StatusOK)
	checkDraft := func(view reviews.DraftView, wantID string, withdrawn bool) {
		t.Helper()
		if view.ID != wantID || view.Withdrawn != withdrawn || view.RootID != rootID || view.ParentID != rootID || view.Input.ParentID != rootID {
			t.Fatalf("draft identifier mismatch: %+v", view)
		}
	}
	for _, test := range []struct {
		id        string
		withdrawn bool
	}{{draft.ID, false}, {replyID, true}} {
		var view reviews.DraftView
		if err := json.Unmarshal(call(http.MethodGet, draftsPath+"/"+test.id, "", "", http.StatusOK), &view); err != nil {
			t.Fatal(err)
		}
		checkDraft(view, test.id, test.withdrawn)
	}
	call(http.MethodGet, draftsPath+"/"+reply.ID, "", "", http.StatusNotFound)
	call(http.MethodGet, draftsPath+"?after="+reply.ID, "", "", http.StatusBadRequest)

	var page []reviews.DraftView
	if err := json.Unmarshal(call(http.MethodGet, draftsPath+"?limit=1", "", "", http.StatusOK), &page); err != nil || len(page) != 1 {
		t.Fatalf("first draft page: %+v %v", page, err)
	}
	checkDraft(page[0], replyID, true)
	if err := json.Unmarshal(call(http.MethodGet, draftsPath+"?limit=1&after="+replyID, "", "", http.StatusOK), &page); err != nil || len(page) != 1 {
		t.Fatalf("second draft page: %+v %v", page, err)
	}
	checkDraft(page[0], draft.ID, false)

	var composer reviews.Composer
	if err := json.Unmarshal(call(http.MethodGet, composePath+rootID, "", "", http.StatusOK), &composer); err != nil || composer.OwnDraftID != replyID {
		t.Fatalf("composer did not expose withdrawn draft's public ID: %+v %v", composer, err)
	}
	call(http.MethodGet, composePath+root.ID, "", "", http.StatusNotFound)

	// Existing ordinary drafts with 12-character keys stay ordinary drafts.
	const legacyDraftID = "LegacyDraft1"
	wireInput := replyInput
	wireInput.ParentID = rootID
	writeBody := func(revision int64) string {
		raw, err := json.Marshal(map[string]any{"id": legacyDraftID, "revision": revision, "input": wireInput})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	call(http.MethodPost, draftsPath, "reserved-draft-id", writeBody(0), http.StatusBadRequest)
	call(http.MethodGet, draftsPath+"/"+legacyDraftID, "", "", http.StatusNotFound)
	if err := f.service.Repo.Transaction(ctx, func(tx reviews.Transaction) error {
		return tx.SaveDraft(reviews.Draft{
			ID: legacyDraftID, Revision: 1, RootID: root.ID,
			Owner: student.Subject, Input: replyInput, UpdatedAt: f.now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	var legacyDraft reviews.DraftView
	if err := json.Unmarshal(call(http.MethodGet, draftsPath+"/"+legacyDraftID, "", "", http.StatusOK), &legacyDraft); err != nil {
		t.Fatal(err)
	}
	checkDraft(legacyDraft, legacyDraftID, false)
	var saved reviews.Result
	if err := json.Unmarshal(call(http.MethodPost, draftsPath, "legacy-draft-edit", writeBody(1), http.StatusOK), &saved); err != nil || saved.ID != legacyDraftID || saved.Revision != 2 {
		t.Fatalf("legacy ordinary draft update did not retain its key: %+v %v", saved, err)
	}
}

func TestHTTPAdminBatchKeepsPreCutoverReceipt(t *testing.T) {
	f := fixture(t)
	ctx := context.Background()
	admin := reviews.Principal{Subject: "admin"}
	f.moderation.outcome = "pending"
	entry := create(t, f, "legacy-batch-entry", input("course", "autumn", 4))
	legacyRequest := reviews.AdminBatchApproveRequest{
		SchoolID: "school",
		Reason:   "Approved after review",
		Items:    []reviews.AdminBatchItem{{ObjectID: entry.ID, Revision: entry.Revision}},
	}
	const key = "pre-cutover-receipt"
	previous, err := f.service.BatchApprove(ctx, admin, key, legacyRequest)
	if err != nil || len(previous.Items) != 1 || previous.Items[0].Status != "approved" {
		t.Fatalf("legacy batch did not approve the entry: %+v %v", previous, err)
	}
	ids, err := f.service.PublicIDs(ctx, []string{entry.ID})
	if err != nil {
		t.Fatal(err)
	}
	short := ids[entry.ID]
	h := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (reviews.Principal, error) { return admin, nil }}.Routes()
	call := func(in reviews.AdminBatchApproveRequest, want int) []byte {
		t.Helper()
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/reviews/admin/entries/batch-approve", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("batch returned %d, want %d: %s", rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	call(legacyRequest, http.StatusBadRequest)
	legacyRequest.Items[0].ObjectID = short
	var current reviews.AdminBatchApproveResponse
	if err := json.Unmarshal(call(legacyRequest, http.StatusOK), &current); err != nil || len(current.Items) != 1 || current.Items[0].ObjectID != short || current.Items[0].Status != "approved" {
		t.Fatalf("failed to replay pre-cutover result with public ID: %+v %v", current, err)
	}
	v, err := f.service.AdminGet(ctx, admin, entry.ID)
	if err != nil || v.Revision != entry.Revision+1 || v.State != "published" {
		t.Fatalf("batch replay changed the entry: %+v %v", v, err)
	}
}
