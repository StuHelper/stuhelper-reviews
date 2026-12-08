package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	r "github.com/StuHelper/stuhelper-reviews"
)

// SummaryAggregatesWithStamp computes both the MVCC-exact stamp and summary
// aggregates inside a single REPEATABLE READ read-only transaction so the L3
// cache can never associate rows from a newer snapshot with a stale stamp key.
func (repo *Repository) SummaryAggregatesWithStamp(ctx context.Context, q r.SummaryQuery) ([]r.SummaryAggregate, r.SummaryStamp, error) {
	tx, err := repo.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, r.SummaryStamp{}, safe(err)
	}
	defer tx.Rollback()
	t := &transaction{tx: tx, ctx: ctx}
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
	predicate, args := summaryScope(q)
	var stamp r.SummaryStamp
	err := t.tx.QueryRowContext(t.ctx, `SELECT count(*), COALESCE(sum(COALESCE((e.data->>'revision')::bigint,0)),0), COALESCE(bit_xor(hashtextextended(e.id || ':' || COALESCE(e.data->>'revision','0'), 0)),0) FROM reviews.entries e`+predicate, args...).Scan(&stamp.Count, &stamp.RevisionSum, &stamp.Digest)
	return stamp, safe(err)
}

// SummaryReferenceIDs returns only distinct identifiers. The service resolves
// them with Catalog before SQL chooses one sample per canonical attribution.
func (t *transaction) SummaryReferenceIDs(q r.SummaryQuery) ([]r.SummaryReferenceIDs, error) {
	course, term := "''::text", "''::text"
	if q.Kind == "teacher" {
		course = "e.target_id"
	}
	if q.Charts {
		term = "e.term_id"
	}
	predicate, args := summaryScope(q)
	rows, err := t.tx.QueryContext(t.ctx, "SELECT DISTINCT "+course+","+term+" FROM reviews.entries e"+predicate+" LIMIT 10001", args...)
	if err != nil {
		return nil, safe(err)
	}
	defer rows.Close()
	out := []r.SummaryReferenceIDs{}
	for rows.Next() {
		var refs r.SummaryReferenceIDs
		if err = rows.Scan(&refs.Course, &refs.Term); err != nil {
			return nil, safe(err)
		}
		if len(out) == 10000 {
			return nil, r.ErrUnavailable
		}
		out = append(out, refs)
	}
	return out, safe(rows.Err())
}

func summaryScope(q r.SummaryQuery) (string, []any) {
	target := `e.target_id=ANY($2::text[])`
	if q.Kind == "teacher" {
		target = `e.data->'teacher_ids' ?| $2::text[]`
	}
	return ` WHERE e.school_id=$1 AND e.kind='course' AND e.id=e.root_id AND e.state='published'
 AND (e.expires_at IS NULL OR e.expires_at>$3)
 AND ($4::timestamptz IS NULL OR e.first_published_at >= $4)
 AND ($5::timestamptz IS NULL OR e.first_published_at < $5)
 AND ($2::text[] IS NULL OR ` + target + `)`, []any{q.SchoolID, q.ExpandedTargets, q.Now, q.From, q.Until}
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
	columns := []string{"target", "course", "term", "count(*)", "COALESCE(max(latest_at),TIMESTAMPTZ '2023-09-01 00:00:00Z')"}
	for dimension := range 5 {
		v := fmt.Sprintf("(ratings->>%d)::integer", dimension)
		columns = append(columns, "COALESCE(sum("+v+") FILTER(WHERE sample=1),0)", "count(*) FILTER(WHERE sample=1 AND "+v+">0)")
		if q.Charts {
			for level := 1; level <= 5; level++ {
				columns = append(columns, fmt.Sprintf("count(*) FILTER(WHERE sample=1 AND %s=%d)", v, level))
			}
		}
	}
	predicate, args := summaryScope(q)
	args = append(args, string(courseAliases), string(targetAliases), string(termAliases), q.Targets, q.Charts)
	for _, method := range q.AssessmentMethods {
		args = append(args, method)
		columns = append(columns, fmt.Sprintf("count(*) FILTER(WHERE term='' AND assessment_method=$%d)", len(args)))
	}
	attribution := `SELECT source.course AS target`
	if q.Kind == "teacher" {
		// Equivalent teacher IDs in an old row describe a single attribution.
		attribution = `SELECT DISTINCT COALESCE(refs.teacher->>id,id) AS target
 FROM jsonb_array_elements_text(source.teacher_ids) AS ids(id)`
	}
	query := `WITH refs AS (SELECT $6::jsonb AS course,$7::jsonb AS teacher,$8::jsonb AS term), source AS (
 SELECT e.id,e.owner,e.first_published_at,e.created_at,GREATEST(COALESCE(e.first_published_at,e.created_at),e.created_at) AS latest_at,e.data->'teacher_ids' AS teacher_ids,
 COALESCE(refs.course->>e.target_id, NULLIF(e.data->>'activity_target_id',''), e.target_id) AS course,
 COALESCE(refs.term->>e.term_id,e.term_id) AS term, e.data->'input'->'ratings' AS ratings,
 e.data->'input'->>'assessment_method' AS assessment_method
 FROM reviews.entries e CROSS JOIN refs` + predicate + `
 ), ranked AS (
 SELECT attribution.target,source.course,period.term,source.latest_at,source.ratings,source.assessment_method,
 row_number() OVER (PARTITION BY attribution.target,source.course,period.term,source.owner
 ORDER BY source.first_published_at DESC NULLS LAST,source.created_at DESC,source.id COLLATE "C" DESC) AS sample
 FROM source CROSS JOIN refs CROSS JOIN LATERAL (` + attribution + `) attribution
 CROSS JOIN LATERAL (SELECT ''::text AS term UNION ALL SELECT source.term WHERE $10::boolean AND source.term<>'') period
 WHERE $9::text[] IS NULL OR attribution.target=ANY($9)
 ) SELECT ` + strings.Join(columns, ",") + ` FROM ranked GROUP BY target,course,term ORDER BY target,course,term LIMIT 100001`
	rows, err := t.tx.QueryContext(t.ctx, query, args...)
	if err != nil {
		return nil, safe(err)
	}
	defer rows.Close()
	out := []r.SummaryAggregate{}
	var value r.SummaryAggregate
	fields := make([]any, 0, 41)
	fields = append(fields, &value.TargetID, &value.CourseID, &value.TermID, &value.ReviewCount, &value.LatestAt)
	for dimension := range 5 {
		fields = append(fields, &value.Sums[dimension], &value.Counts[dimension])
		if q.Charts {
			for level := range 5 {
				fields = append(fields, &value.Histogram[dimension][level])
			}
		}
	}
	for i := range q.AssessmentMethods {
		fields = append(fields, &value.Assessments[i])
	}
	for rows.Next() {
		if err = rows.Scan(fields...); err != nil {
			return nil, safe(err)
		}
		out = append(out, value)
		if len(out) > 100000 {
			return nil, r.ErrUnavailable
		}
	}
	return out, safe(rows.Err())
}
