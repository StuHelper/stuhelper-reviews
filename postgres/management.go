package postgres

import (
	"encoding/json"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

type persistedPresentation struct {
	r.Presentation
	RecommendationThresholds *r.RecommendationPolicy `json:"recommendation_policy,omitempty"`
	HeatWeights              *r.HeatWeights          `json:"heat_weights,omitempty"`
	HeatWindowDays           *int                    `json:"heat_window_days,omitempty"`
}

func (t *transaction) Presentation(school string) (r.Presentation, error) {
	start := time.Now()
	raw, err := t.q.GetPresentation(t.ctx, school)
	row, err := decodeOne[persistedPresentation](t, "read", start, raw, err)
	row.Presentation.RecommendationThresholds = row.RecommendationThresholds
	row.Presentation.HeatWeights = row.HeatWeights
	row.Presentation.HeatWindowDays = row.HeatWindowDays
	return row.Presentation, err
}

func (t *transaction) SavePresentation(v r.Presentation) error {
	row := persistedPresentation{Presentation: v, RecommendationThresholds: v.RecommendationThresholds, HeatWeights: v.HeatWeights}
	raw, err := json.Marshal(row)
	if err != nil {
		return r.ErrInput
	}
	var windowDays *int32
	if v.HeatWindowDays != nil {
		d := int32(*v.HeatWindowDays)
		windowDays = &d
	}
	start := time.Now()
	if err := t.q.InsertPresentationHistory(t.ctx, db.InsertPresentationHistoryParams{
		SchoolID:       v.SchoolID,
		Revision:       v.Revision,
		HeatWindowDays: windowDays,
		Column4:        raw,
	}); err != nil {
		return t.repo.safeOp(t.ctx, "save", start, err)
	}
	return t.repo.safeOp(t.ctx, "save", start, t.q.UpsertPresentation(t.ctx, db.UpsertPresentationParams{
		SchoolID:       v.SchoolID,
		HeatWindowDays: windowDays,
		Column3:        raw,
	}))
}

func (t *transaction) History(id string, before int64, limit int) ([]r.Entry, error) {
	start := time.Now()
	rows, err := t.q.ListEntryHistory(t.ctx, db.ListEntryHistoryParams{
		ID:      id,
		Column2: before,
		Limit:   int32(limit),
	})
	return decodeMany[r.Entry](t, "list", start, rows, err)
}
