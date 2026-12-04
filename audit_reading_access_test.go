package reviews_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/httpapi"
	"github.com/StuHelper/stuhelper-reviews/postgres"
)

func TestOwnReadingAppealReceiptSurvivesExpiryAndResolution(t *testing.T) {
	f := fixture(t)
	repo := f.service.Repo.(*postgres.Repository)
	service, err := r.NewReadingAccess(repo, r.ReadingAccessSettings{})
	if err != nil {
		t.Fatal(err)
	}
	owner := student
	h := httpapi.Handler{Service: f.service, ReadingAccess: service, Authenticate: func(*http.Request) (r.Principal, error) {
		return owner, nil
	}}.Routes()
	execReading(t, repo.DB, `INSERT INTO reviews.reading_cases(id,owner,revision,state,until_at,created_at,updated_at)
 VALUES ('active','student',1,'temporary',now()-interval '1 hour',now()-interval '25 hours',now()),
 ('foreign','another',1,'permanent',NULL,now(),now())`)
	read := func() map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/reviews/me/reading-restriction", nil)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		var out map[string]any
		if err := json.Unmarshal(res.Body.Bytes(), &out); res.Code != http.StatusOK || err != nil {
			t.Fatalf("own status HTTP %d: %s (%v)", res.Code, res.Body.String(), err)
		}
		return out
	}
	if before := read(); before["state"] != "clear" || before["case_id"] != "active" ||
		before["case_stage"] != "awaiting_review" || before["appeal_path"] == nil {
		t.Errorf("expired case was not available to the owner: %+v", before)
	}
	const message = "Private explanation"
	receipt, err := service.Appeal(t.Context(), owner, "active", "original-key", message)
	if err != nil {
		t.Fatal(err)
	}
	assertReceipt := func(stage string) {
		t.Helper()
		got := read()
		appeal, ok := got["appeal"].(map[string]any)
		if got["case_id"] != "active" || got["case_stage"] != stage || got["appeal_path"] != nil ||
			!ok || len(appeal) != 2 || appeal["appeal_id"] != receipt.ID || appeal["submitted_at"] == nil {
			t.Errorf("unexpected own receipt after %s: %+v", stage, got)
		}
		raw, _ := json.Marshal(got)
		if strings.Contains(string(raw), message) || strings.Contains(string(raw), "foreign") {
			t.Errorf("private details disclosed: %s", raw)
		}
	}
	assertReceipt("appealed")
	if _, err := repo.MakeReadingDecision(t.Context(), "admin", "active", "resolve", r.ReadingDecision{
		Action: "lift", ExpectedRevision: 2, Reason: "Reviewed private evidence",
	}); err != nil {
		t.Fatal(err)
	}
	assertReceipt("resolved")
	owner = r.Principal{Subject: "unrelated"}
	got := read()
	if len(got) != 1 || got["state"] != "clear" {
		t.Fatalf("other actor read private case: %+v", got)
	}
}

func TestReadingEvidenceMigrationErasesUnusedNetworkField(t *testing.T) {
	repo, migration := database(t)
	execReading(t, migration, `ALTER TABLE reviews.reading_evidence ADD COLUMN IF NOT EXISTS network_digest text NOT NULL DEFAULT 'synthetic'`)
	execReading(t, migration, `INSERT INTO reviews.reading_evidence(owner,window_start,recorded_at,coverage,key_version,network_digest)
 VALUES ('reader',now(),now(),60,'unit','synthetic')`)
	execReading(t, migration, postgres.Schema)
	assertReadingCount(t, migration, `SELECT count(*) FROM information_schema.columns
 WHERE table_schema='reviews' AND table_name='reading_evidence' AND column_name='network_digest'`, 0)
	assertReadingCount(t, repo.DB, `SELECT count(*) FROM reviews.reading_evidence WHERE owner='reader' AND coverage=60`, 1)
}
