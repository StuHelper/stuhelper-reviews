package reviews_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/auditquery"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
)

func TestAdminBatchApprovalKeepsAutomaticAuditWithoutReason(t *testing.T) {
	f := fixture(t)
	f.moderation.outcome = "pending"
	entry := create(t, f, "no-manual-reason", input("course", "autumn", 4))
	ids, err := f.service.PublicIDs(t.Context(), []string{entry.ID})
	if err != nil {
		t.Fatal(err)
	}
	actor := r.Principal{Subject: "admin"}
	h := httpapi.Handler{Service: f.service, Authenticate: func(*http.Request) (r.Principal, error) { return actor, nil }}.Routes()
	post := func(body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/reviews/admin/entries/batch-approve", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "approve-no-reason")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("batch returned %d, want %d: %s", res.Code, status, res.Body.String())
		}
		return res
	}
	body := fmt.Sprintf(`{"school_id":"school","items":[{"object_id":%q,"revision":%d}]}`, ids[entry.ID], entry.Revision)
	post(strings.TrimSuffix(body, "}")+`,"reason":"obsolete"}`, http.StatusBadRequest)
	res := post(body, http.StatusOK)
	var out r.AdminBatchApproveResponse
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || len(out.Items) != 1 || out.Items[0].Status != "approved" {
		t.Fatalf("batch was not applied: %+v %v", out, err)
	}
	if replay := post(body, http.StatusOK); replay.Body.String() != res.Body.String() {
		t.Fatalf("batch replay changed receipt: %s", replay.Body.String())
	}
	query := auditquery.Request{
		Scopes: []auditquery.Scope{{School: "school", Group: "*", Module: "reviews"}}, Actor: actor.Subject,
		Target: "entry/" + entry.ID, Action: "reviews.moderated.v1", Until: f.now.Add(time.Minute), Limit: 10,
	}
	audit, err := f.service.Repo.(auditquery.Reader).ReadAudit(t.Context(), query)
	if err != nil || len(audit.Records) != 1 {
		t.Fatalf("missing approval audit: %+v %v", audit, err)
	}
	if got := audit.Records[0]; got.Actor != actor.Subject || got.Action != query.Action || got.Target != query.Target || got.CreatedAt.IsZero() {
		t.Fatalf("unexpected approval audit: %+v", got)
	}
}
