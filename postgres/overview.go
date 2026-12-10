package postgres

import (
	"encoding/json"
	"time"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (t *transaction) OwnReviewOverview(owner string, now time.Time) (r.OwnOverview, error) {
	start := time.Now()
	raw, err := t.q.GetOwnReviewOverview(t.ctx, db.GetOwnReviewOverviewParams{
		Owner:     owner,
		ExpiresAt: ts(now),
	})
	return decodeOne[r.OwnOverview](t, "read", start, raw, err)
}

func (t *transaction) PendingReviewCourses(owner string, candidates []r.PendingCourse, courses, terms map[string]string, now time.Time) (r.PendingCourses, error) {
	input, err := json.Marshal(candidates)
	if err != nil {
		return r.PendingCourses{}, r.ErrInput
	}
	courseAliases, err := json.Marshal(courses)
	if err != nil {
		return r.PendingCourses{}, r.ErrInput
	}
	termAliases, err := json.Marshal(terms)
	if err != nil {
		return r.PendingCourses{}, r.ErrInput
	}
	start := time.Now()
	raw, err := t.q.GetPendingReviewCourses(t.ctx, db.GetPendingReviewCoursesParams{
		Owner:     owner,
		Column2:   input,
		Column3:   courseAliases,
		Column4:   termAliases,
		ExpiresAt: ts(now),
	})
	return decodeOne[r.PendingCourses](t, "read", start, raw, err)
}
