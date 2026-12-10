package postgres

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	m "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/internal/activityday"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

// The advisory lock also serializes a bucket's first insert, when no row exists
// yet. ON CONFLICT(id) alone can race with the separate (kind,target_id,day)
// unique constraint. Callers acquire bucket locks in ID order.
func (t *transaction) changeActivity(kind, target, school string, day time.Time, firstDelta, secondDelta int64, forcedVisibility *bool, at time.Time) error {
	day = activityday.Date(day)
	id := m.ActivityID(kind, target, day)
	if _, _, e := m.ParseActivityID(id); e != nil {
		return e
	}
	if e := t.Lock("activity-bucket:" + id); e != nil {
		return e
	}
	row, e := t.q.UpsertActivityBucketDelta(t.ctx, db.UpsertActivityBucketDeltaParams{
		ID:          id,
		Kind:        kind,
		TargetID:    target,
		SchoolID:    school,
		Day:         pgDate(day),
		FirstCount:  firstDelta,
		SecondCount: secondDelta,
	})
	if e != nil {
		return safe(e)
	}
	first, second, revision := row.FirstCount, row.SecondCount, row.Revision
	if first < 0 {
		return m.ErrUnavailable
	}
	if first > 1000000000 || second < 0 || second > 1000000000 {
		return m.ErrUnavailable
	}
	d := m.Activity{
		Source:   "reviews",
		ID:       id,
		Target:   m.ActivityTarget{Source: "catalog", Kind: kind, ID: target},
		Day:      day.Format(time.DateOnly),
		Revision: revision,
		Visible:  first > 0 || second > 0,
		Metrics:  map[string]int64{"reviews": first, "interactions": second},
	}
	if forcedVisibility != nil {
		d.Visible = *forcedVisibility && d.Visible
	}
	data, e := json.Marshal(d)
	if e != nil {
		return m.ErrUnavailable
	}
	if e = t.q.UpdateActivityBucketData(t.ctx, db.UpdateActivityBucketDataParams{
		ID:      id,
		Visible: d.Visible,
		Data:    data,
	}); e != nil {
		return safe(e)
	}
	if e = t.q.InsertActivityHistory(t.ctx, db.InsertActivityHistoryParams{
		ID:       id,
		Revision: revision,
		Day:      pgDate(day),
		Data:     data,
	}); e != nil {
		return safe(e)
	}
	eventID := fmt.Sprintf("activity:%x:%d", sha256.Sum256([]byte(id)), revision)
	return t.saveEnvelope(m.Envelope{
		SpecVersion: "1.0",
		ID:          eventID,
		Source:      "reviews",
		Type:        m.ActivityEventType,
		Subject:     id,
		Time:        at,
		Data:        data,
	})
}
