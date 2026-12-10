package postgres

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	m "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

func (t *transaction) writeDiscovery(d m.DiscoveryDocument) error {
	if d.Revision < 1 || d.At.IsZero() {
		return m.ErrInput
	}
	if !d.Visible {
		d.Title = ""
		d.CourseID = ""
		d.TeacherIDs = nil
	}
	data, e := json.Marshal(d)
	if e != nil {
		return m.ErrInput
	}
	start := time.Now()
	if err := t.q.InsertDiscoveryHistory(t.ctx, db.InsertDiscoveryHistoryParams{
		ID:       d.Target.ID,
		Revision: d.Revision,
		Data:     data,
	}); err != nil {
		return t.repo.safeOp(t.ctx, "save", start, err)
	}
	return t.saveEnvelope(m.Envelope{
		SpecVersion: "1.0",
		ID:          fmt.Sprintf("discovery:%s:%d", d.Target.ID, d.Revision),
		Source:      "reviews",
		Type:        "reviews.discovery.v1",
		Subject:     d.Target.ID,
		Time:        d.At,
		Data:        data,
	})
}

// Search indexes course-review roots. Mentor comments and discussion replies
// are not course-review documents. Teacher IDs describe attribution; enrollment evidence and authors are excluded.
func (t *transaction) saveDiscovery(e m.Entry) error {
	if e.Input.Kind != "course" || e.RootID != e.ID {
		return nil
	}
	d := m.DiscoveryDocument{
		Target:   m.DiscoveryTarget{Source: "reviews", ID: e.ID, Kind: "review"},
		Revision: e.Revision,
		Title:    e.Input.Title,
		SchoolID: e.SchoolID,
		Visible:  e.State == "published",
		CourseID: e.Input.TargetID,
		At:       e.UpdatedAt,
	}
	d.TeacherIDs = append([]string{}, e.TeacherIDs...)
	slices.Sort(d.TeacherIDs)
	d.TeacherIDs = slices.Compact(d.TeacherIDs)
	if len(d.TeacherIDs) > 100 {
		return m.ErrInput
	}
	for _, id := range d.TeacherIDs {
		if id == "" || len(id) > 200 {
			return m.ErrInput
		}
	}
	return t.writeDiscovery(d)
}

func (t *transaction) DiscoveryCurrent(school string, ids []string, now time.Time) ([]m.DiscoveryDocument, error) {
	start := time.Now()
	rows, err := t.q.ListDiscoveryCurrent(t.ctx, db.ListDiscoveryCurrentParams{
		Column1:   ids,
		SchoolID:  school,
		ExpiresAt: ts(now),
	})
	return decodeMany[m.DiscoveryDocument](t, "list", start, rows, err)
}

func (t *transaction) DiscoveryVotes(subject, school, after string, limit int, now time.Time) ([]m.DiscoveryVote, error) {
	rows, err := t.q.ListDiscoveryVotes(t.ctx, db.ListDiscoveryVotesParams{
		Subject:   subject,
		SchoolID:  school,
		ID:        after,
		ExpiresAt: ts(now),
		Limit:     int32(limit),
	})
	if err != nil {
		return nil, safe(err)
	}
	out := make([]m.DiscoveryVote, 0, len(rows))
	for _, row := range rows {
		choice := "up"
		if row.Value < 0 {
			choice = "down"
		}
		out = append(out, m.DiscoveryVote{
			Target: m.DiscoveryTarget{Source: "reviews", Kind: "review", ID: row.ID},
			Choice: choice,
		})
	}
	return out, nil
}
