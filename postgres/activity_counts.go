package postgres

import (
	"errors"
	"sort"
	"time"

	m "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/internal/activityday"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
)

type rootActivity struct {
	ID, Kind, Target, School string
	Day                      time.Time
	Reviews, Interactions    int64
}

// refreshActivity derives effective contributions solely from this discussion's
// rows. First publication and first cast dates survive edits and vote flips.
// Root visibility gates all child replies and votes. Changed buckets are applied
// as deltas, so other discussions sharing a course/teacher are never overwritten.
func (t *transaction) refreshActivity(rootID string, at time.Time) error {
	changes, err := t.rootActivityChanges(rootID, at)
	if err != nil {
		return err
	}
	return t.applyActivityChanges(changes)
}

type activityChange struct {
	rootID                  string
	bucket, after           rootActivity
	firstDelta, secondDelta int64
	at                      time.Time
}

func (t *transaction) rootActivityChanges(rootID string, at time.Time) ([]activityChange, error) {
	if e := t.Lock("activity-root:" + rootID); e != nil {
		return nil, e
	}
	old := map[string]rootActivity{}
	oldRows, e := t.q.ListRootActivityContributions(t.ctx, rootID)
	if e != nil {
		return nil, safe(e)
	}
	for _, row := range oldRows {
		old[row.ID] = rootActivity{
			ID:           row.ID,
			Kind:         row.Kind,
			Target:       row.TargetID,
			School:       row.SchoolID,
			Day:          row.Day.Time.UTC(),
			Reviews:      row.Reviews,
			Interactions: row.Interactions,
		}
	}
	if len(old) > 10000 {
		return nil, m.ErrUnavailable
	}
	next := map[string]rootActivity{}
	root, e := t.Entry(rootID)
	if e != nil && !errors.Is(e, m.ErrNotFound) {
		return nil, e
	}
	if e == nil && root.State == "published" && (root.ExpiresAt == nil || at.Before(*root.ExpiresAt)) {
		targets := map[string]string{}
		if root.Input.Kind == "course" {
			targets["course:"+root.ActivityTargetID] = root.ActivityTargetID
			for _, id := range root.TeacherIDs {
				targets["teacher:"+id] = id
			}
		}
		if root.Input.Kind == "mentor" {
			targets["teacher:"+root.ActivityTargetID] = root.ActivityTargetID
		}
		factRows, e := t.q.ListRootActivityFacts(t.ctx, db.ListRootActivityFactsParams{
			Column1: rootID,
			Column2: ts(at),
			Column3: activityday.Zone,
		})
		if e != nil {
			return nil, safe(e)
		}
		for _, fact := range factRows {
			if fact.Reviews == 0 && fact.Interactions == 0 {
				continue
			}
			day := fact.Day.Time.UTC()
			for key, target := range targets {
				kind := "course"
				if key[:7] == "teacher" {
					kind = "teacher"
				}
				id := m.ActivityID(kind, target, day)
				next[id] = rootActivity{id, kind, target, root.SchoolID, day, fact.Reviews, fact.Interactions}
			}
			if len(next) > 10000 {
				return nil, m.ErrUnavailable
			}
		}
	}
	keys := map[string]bool{}
	for key := range old {
		keys[key] = true
	}
	for key := range next {
		keys[key] = true
	}
	var changes []activityChange
	for id := range keys {
		before, after := old[id], next[id]
		dr, di := after.Reviews-before.Reviews, after.Interactions-before.Interactions
		if dr == 0 && di == 0 {
			continue
		}
		bucket := after
		if bucket.ID == "" {
			bucket = before
		}
		changes = append(changes, activityChange{rootID, bucket, after, dr, di, at})
	}
	return changes, nil
}

func (t *transaction) applyActivityChanges(changes []activityChange) error {
	// Stable sorting also preserves the order of roots for a shared bucket.
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].bucket.ID < changes[j].bucket.ID })
	for _, change := range changes {
		rootID, bucket, after := change.rootID, change.bucket, change.after
		id := bucket.ID
		var e error
		if e = t.changeActivity(bucket.Kind, bucket.Target, bucket.School, bucket.Day, change.firstDelta, change.secondDelta, nil, change.at); e != nil {
			return e
		}
		if after.ID == "" {
			e = t.q.DeleteActivityContribution(t.ctx, db.DeleteActivityContributionParams{RootID: rootID, ID: id})
		} else {
			e = t.q.UpsertActivityContribution(t.ctx, db.UpsertActivityContributionParams{
				RootID:       rootID,
				ID:           id,
				Kind:         after.Kind,
				TargetID:     after.Target,
				SchoolID:     after.School,
				Day:          pgDate(after.Day),
				Reviews:      after.Reviews,
				Interactions: after.Interactions,
			})
		}
		if e != nil {
			return safe(e)
		}
	}
	return nil
}
