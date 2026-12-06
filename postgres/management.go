package postgres

import r "github.com/StuHelper/stuhelper-reviews"

type persistedPresentation struct {
	r.Presentation
	RecommendationThresholds *r.RecommendationPolicy `json:"recommendation_policy,omitempty"`
	HeatWeights              *r.HeatWeights          `json:"heat_weights,omitempty"`
	HeatWindowDays           *int                    `json:"heat_window_days,omitempty"`
}

func (t *transaction) Presentation(school string) (r.Presentation, error) {
	row, err := read[persistedPresentation](t, `SELECT data || jsonb_build_object('heat_weights',heat_weights,'heat_window_days',heat_window_days)
		FROM reviews.presentations WHERE school_id=$1`, school)
	row.Presentation.RecommendationThresholds = row.RecommendationThresholds
	row.Presentation.HeatWeights = row.HeatWeights
	row.Presentation.HeatWindowDays = row.HeatWindowDays
	return row.Presentation, err
}
func (t *transaction) SavePresentation(v r.Presentation) error {
	row := persistedPresentation{Presentation: v, RecommendationThresholds: v.RecommendationThresholds, HeatWeights: v.HeatWeights}
	if err := t.save(`INSERT INTO reviews.presentation_history(school_id,revision,data,heat_weights,heat_window_days)
		VALUES($1,$2,$4::jsonb-'heat_weights',$4::jsonb->'heat_weights',$3)`, row, v.SchoolID, v.Revision, v.HeatWindowDays); err != nil {
		return err
	}
	return t.save(`INSERT INTO reviews.presentations(school_id,data,heat_weights,heat_window_days)
		VALUES($1,$3::jsonb-'heat_weights',$3::jsonb->'heat_weights',$2)
		ON CONFLICT(school_id) DO UPDATE SET data=excluded.data,heat_weights=excluded.heat_weights,heat_window_days=excluded.heat_window_days`,
		row, v.SchoolID, v.HeatWindowDays)
}

func (t *transaction) History(id string, before int64, limit int) ([]r.Entry, error) {
	return list[r.Entry](t, `SELECT data FROM reviews.history WHERE id=$1 AND ($2=0 OR revision<$2) ORDER BY revision DESC LIMIT $3`, id, before, limit)
}
