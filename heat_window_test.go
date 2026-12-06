package reviews_test

import (
	"context"
	"errors"
	"testing"

	r "github.com/StuHelper/stuhelper-reviews"
)

func TestHeatWindowPersistsOnlyWithinVerifiedRange(t *testing.T) {
	fixture, _ := uiReviewFixture(t)
	fixture.service.Access = globalPresentationAccess{&access{}}
	repo, db := database(t)
	fixture.service.Repo = repo
	fixture.service.Config.HeatWindowDays = 30
	verifiedDays := 0
	var coverageErr error
	fixture.service.VerifiedHeatWindowDays = func(context.Context) (int, error) { return verifiedDays, coverageErr }
	other := *fixture.service
	ctx := t.Context()
	admin := r.Principal{Subject: "global-admin"}
	days := 7
	request := r.HeatWeightSettings{Weights: r.DefaultHeatWeights(), WindowDays: &days}
	check := func(revision int64, days, verified int) {
		t.Helper()
		got, err := other.AdminHeatWeightsWithWindow(ctx, admin)
		covered := 0
		if got.VerifiedWindowDays != nil {
			covered = *got.VerifiedWindowDays
		}
		if err != nil || got.Revision != revision || got.WindowDays == nil || *got.WindowDays != days || covered != verified {
			t.Fatalf("settings = %+v, want revision %d, days %d, verified range %d: %v", got, revision, days, verified, err)
		}
	}
	check(0, 30, 0)
	first, err := fixture.service.SaveHeatWeights(ctx, admin, "shorten", request)
	if err != nil || first.Revision != 1 {
		t.Fatalf("shorten: %+v %v", first, err)
	}
	check(1, 7, 0)
	restore := 30
	request.Revision, request.WindowDays = 1, &restore
	if _, err := fixture.service.SaveHeatWeights(ctx, admin, "restore", request); !errors.Is(err, r.ErrConflict) {
		t.Fatalf("unverified expansion: %v", err)
	}
	check(1, 7, 0)
	coverageErr = errors.New("coverage unavailable")
	if _, err := fixture.service.SaveHeatWeights(ctx, admin, "restore", request); !errors.Is(err, r.ErrUnavailable) {
		t.Fatalf("coverage dependency failure: %v", err)
	}
	verifiedDays, coverageErr = 30, nil
	check(1, 7, 30)
	more := 31
	beyond := request
	beyond.WindowDays = &more
	if _, err := fixture.service.SaveHeatWeights(ctx, admin, "beyond", beyond); !errors.Is(err, r.ErrInput) {
		t.Fatalf("expansion beyond deployment limit: %v", err)
	}
	result, err := fixture.service.SaveHeatWeights(ctx, admin, "restore", request)
	if err != nil || result.Revision != 2 || result.WindowDays == nil || *result.WindowDays != 30 {
		t.Fatalf("restoration: %+v %v", result, err)
	}
	verifiedDays = 0
	replay, err := fixture.service.SaveHeatWeights(ctx, admin, "restore", request)
	if err != nil || replay.Revision != 2 || replay.WindowDays == nil || *replay.WindowDays != 30 {
		t.Fatalf("stable replay after coverage changes: %+v, %v", replay, err)
	}
	if _, err := fixture.service.SaveHeatWeights(ctx, admin, "old-admin", r.HeatWeightSettings{Revision: 2, Weights: r.DefaultHeatWeights()}); err != nil {
		t.Fatalf("old Admin weight-only request: %v", err)
	}
	check(3, 30, 0)
	legacy, err := other.AdminHeatWeights(ctx, admin)
	if err != nil || legacy.WindowDays != nil || legacy.VerifiedWindowDays != nil {
		t.Fatalf("legacy read: %+v, %v", legacy, err)
	}
	fixture.service.Config.HeatWindowDays = 7
	if result, err := fixture.service.SaveHeatWeights(ctx, admin, "restore", request); err != nil || result.Revision != 2 {
		t.Fatalf("stable replay after a deployment limit changes: %+v, %v", result, err)
	}
	if _, err := repo.DB.ExecContext(ctx, `UPDATE reviews.presentations SET data=jsonb_set(data, '{revision}', '4') WHERE school_id='*'`); err != nil {
		t.Fatal(err)
	}
	check(4, 30, 0)
	var historicalDays, auditCount int
	if err := db.QueryRowContext(ctx, `SELECT heat_window_days,
		(SELECT count(*) FROM reviews.audit WHERE reason='heat_window_updated')
		FROM reviews.presentation_history WHERE school_id='*' AND revision=1`).Scan(&historicalDays, &auditCount); err != nil || historicalDays != 7 || auditCount != 2 {
		t.Fatalf("immutable revision and audits: %d %d %v", historicalDays, auditCount, err)
	}
	if _, err := repo.DB.ExecContext(ctx, "UPDATE reviews.presentation_history SET heat_window_days=5 WHERE revision=1"); err == nil {
		t.Fatal("runtime role could rewrite history")
	}
}
