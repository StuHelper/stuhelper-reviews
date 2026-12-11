package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	r "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

// CommunityListRevision returns a lightweight MVCC revision token for conditional HTTP 304 checks.
func (repo *Repository) CommunityListRevision(ctx context.Context, school, kind string, targets []string, includeReplies bool) (string, error) {
	if targets == nil {
		targets = []string{}
	}
	row, err := db.New(repo.Pool).GetCommunityListRevision(ctx, db.GetCommunityListRevisionParams{
		Column1: school,
		Column2: kind,
		Column3: targets,
		Column4: includeReplies,
	})
	if err != nil {
		return "", safe(err)
	}
	return fmt.Sprintf("cl:%d:%d:%d:%d:%d:%d", row.Count, row.RevisionSum, row.UpvoteSum, row.VoteCount, row.VoteDigest, row.Digest), nil
}

// EntryRevision returns a lightweight PK revision token for published review conditional 304 checks.
func (repo *Repository) EntryRevision(ctx context.Context, school, id string) (string, bool, error) {
	row, err := db.New(repo.Pool).GetEntryRevision(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, safe(err)
	}
	if row.State != "published" || row.SchoolID != school {
		return "", false, nil
	}
	if row.Kind == "reply" && row.RootState != "published" {
		return "", false, nil
	}
	return fmt.Sprintf("er:%d:%d:%d:%d:%s:%d:%s:%s", row.Revision, row.Upvotes, row.VoteCount, row.VoteDigest, row.UpdatedAt, row.AppendsDigest, row.RootState, row.ParentStamp), true, nil
}

// SummaryReferenceIDsWithStamp computes both the MVCC-exact stamp and distinct
// course/term reference IDs inside a single REPEATABLE READ read-only transaction
// so alias resolution and stamp comparison always observe the same review snapshot.
func (repo *Repository) SummaryReferenceIDsWithStamp(ctx context.Context, q r.SummaryQuery) ([]r.SummaryReferenceIDs, r.SummaryStamp, error) {
	tx, err := repo.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, r.SummaryStamp{}, safe(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	t := &transaction{tx: tx, q: db.New(tx), ctx: ctx, repo: repo}
	stamp, err := t.SummaryStamp(q)
	if err != nil {
		return nil, r.SummaryStamp{}, err
	}
	if q.Kind != "teacher" && !q.Charts {
		return nil, stamp, nil
	}
	refs, err := t.SummaryReferenceIDs(q)
	if err != nil {
		return nil, r.SummaryStamp{}, err
	}
	return refs, stamp, nil
}

// SummaryAggregatesWithStamp computes both the MVCC-exact stamp and summary
// aggregates inside a single REPEATABLE READ read-only transaction so the L3
// cache can never associate rows from a newer snapshot with a stale stamp key.
func (repo *Repository) SummaryAggregatesWithStamp(ctx context.Context, q r.SummaryQuery) ([]r.SummaryAggregate, r.SummaryStamp, error) {
	tx, err := repo.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, r.SummaryStamp{}, safe(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	t := &transaction{tx: tx, q: db.New(tx), ctx: ctx, repo: repo}
	stamp, err := t.SummaryStamp(q)
	if err != nil {
		return nil, r.SummaryStamp{}, err
	}
	rows, err := t.SummaryAggregates(q)
	if err != nil {
		return nil, r.SummaryStamp{}, err
	}
	return rows, stamp, nil
}

// SummaryStamp returns an MVCC-exact stamp over the published course reviews
// matching the prepared summary query, avoiding out-of-order commit staleness.
func (t *transaction) SummaryStamp(q r.SummaryQuery) (r.SummaryStamp, error) {
	if q.Kind == "teacher" {
		row, err := t.q.GetSummaryStampTeacher(t.ctx, db.GetSummaryStampTeacherParams{
			SchoolID:  q.SchoolID,
			Column2:   q.ExpandedTargets,
			ExpiresAt: ts(q.Now),
			Column4:   tsPtr(q.From),
			Column5:   tsPtr(q.Until),
		})
		return r.SummaryStamp{Count: row.Count, RevisionSum: row.RevisionSum, Digest: row.Digest}, safe(err)
	}
	row, err := t.q.GetSummaryStampCourse(t.ctx, db.GetSummaryStampCourseParams{
		SchoolID:  q.SchoolID,
		Column2:   q.ExpandedTargets,
		ExpiresAt: ts(q.Now),
		Column4:   tsPtr(q.From),
		Column5:   tsPtr(q.Until),
	})
	return r.SummaryStamp{Count: row.Count, RevisionSum: row.RevisionSum, Digest: row.Digest}, safe(err)
}

// SummaryReferenceIDs returns only distinct identifiers. The service resolves
// them with Catalog before SQL chooses one sample per canonical attribution.
func (t *transaction) SummaryReferenceIDs(q r.SummaryQuery) ([]r.SummaryReferenceIDs, error) {
	if q.Kind == "teacher" {
		rows, err := t.q.ListSummaryReferenceIDsTeacher(t.ctx, db.ListSummaryReferenceIDsTeacherParams{
			SchoolID:  q.SchoolID,
			Column2:   q.ExpandedTargets,
			ExpiresAt: ts(q.Now),
			Column4:   tsPtr(q.From),
			Column5:   tsPtr(q.Until),
			Column6:   q.Charts,
		})
		if err != nil {
			return nil, safe(err)
		}
		if len(rows) > 10000 {
			return nil, r.ErrUnavailable
		}
		out := make([]r.SummaryReferenceIDs, len(rows))
		for i, row := range rows {
			out[i] = r.SummaryReferenceIDs{Course: row.Course, Term: row.Term}
		}
		return out, nil
	}
	rows, err := t.q.ListSummaryReferenceIDsCourse(t.ctx, db.ListSummaryReferenceIDsCourseParams{
		SchoolID:  q.SchoolID,
		Column2:   q.ExpandedTargets,
		ExpiresAt: ts(q.Now),
		Column4:   tsPtr(q.From),
		Column5:   tsPtr(q.Until),
		Column6:   q.Charts,
	})
	if err != nil {
		return nil, safe(err)
	}
	if len(rows) > 10000 {
		return nil, r.ErrUnavailable
	}
	out := make([]r.SummaryReferenceIDs, len(rows))
	for i, row := range rows {
		out[i] = r.SummaryReferenceIDs{Course: row.Course, Term: row.Term}
	}
	return out, nil
}

func (t *transaction) SummaryAggregates(q r.SummaryQuery) ([]r.SummaryAggregate, error) {
	courseAliases, err := json.Marshal(q.CourseAliases)
	if err != nil {
		return nil, r.ErrInput
	}
	targetAliases, err := json.Marshal(q.TargetAliases)
	if err != nil {
		return nil, r.ErrInput
	}
	termAliases, err := json.Marshal(q.TermAliases)
	if err != nil {
		return nil, r.ErrInput
	}
	if q.Kind == "teacher" {
		rows, err := t.q.ListSummaryAggregatesTeacher(t.ctx, db.ListSummaryAggregatesTeacherParams{
			SchoolID:  q.SchoolID,
			Column2:   q.ExpandedTargets,
			ExpiresAt: ts(q.Now),
			Column4:   tsPtr(q.From),
			Column5:   tsPtr(q.Until),
			Column6:   courseAliases,
			Column7:   targetAliases,
			Column8:   termAliases,
			Column9:   q.Targets,
			Column10:  q.Charts,
		})
		if err != nil {
			return nil, safe(err)
		}
		if len(rows) > 100000 {
			return nil, r.ErrUnavailable
		}
		out := make([]r.SummaryAggregate, len(rows))
		for i, row := range rows {
			v := r.SummaryAggregate{
				TargetID:    row.Target,
				CourseID:    row.Course,
				TermID:      row.Term,
				ReviewCount: row.ReviewCount,
				LatestAt:    row.LatestAt.Time.UTC(),
			}
			for d := range 5 {
				if d < len(row.Sums) {
					v.Sums[d] = row.Sums[d]
				}
				if d < len(row.Counts) {
					v.Counts[d] = row.Counts[d]
				}
				if q.Charts && len(row.Histogram) >= 25 {
					for lvl := range 5 {
						v.Histogram[d][lvl] = row.Histogram[d*5+lvl]
					}
				}
			}
			out[i] = v
		}
		return out, nil
	}
	rows, err := t.q.ListSummaryAggregatesCourse(t.ctx, db.ListSummaryAggregatesCourseParams{
		SchoolID:  q.SchoolID,
		Column2:   q.ExpandedTargets,
		ExpiresAt: ts(q.Now),
		Column4:   tsPtr(q.From),
		Column5:   tsPtr(q.Until),
		Column6:   courseAliases,
		Column7:   targetAliases,
		Column8:   termAliases,
		Column9:   q.Targets,
		Column10:  q.Charts,
		Column11:  len(q.AssessmentMethods) > 0,
	})
	if err != nil {
		return nil, safe(err)
	}
	if len(rows) > 100000 {
		return nil, r.ErrUnavailable
	}
	out := make([]r.SummaryAggregate, len(rows))
	for i, row := range rows {
		v := r.SummaryAggregate{
			TargetID:    row.Target,
			CourseID:    row.Course,
			TermID:      row.Term,
			ReviewCount: row.ReviewCount,
			LatestAt:    row.LatestAt.Time.UTC(),
		}
		for d := range 5 {
			if d < len(row.Sums) {
				v.Sums[d] = row.Sums[d]
			}
			if d < len(row.Counts) {
				v.Counts[d] = row.Counts[d]
			}
			if q.Charts && len(row.Histogram) >= 25 {
				for lvl := range 5 {
					v.Histogram[d][lvl] = row.Histogram[d*5+lvl]
				}
			}
		}
		for idx := 0; idx < len(row.Assessments) && idx < len(v.Assessments); idx++ {
			v.Assessments[idx] = row.Assessments[idx]
		}
		out[i] = v
	}
	return out, nil
}
