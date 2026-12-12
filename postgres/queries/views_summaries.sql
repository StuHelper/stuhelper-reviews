-- name: GetOwnReviewOverview :one
SELECT jsonb_build_object(
  'review_count', (SELECT count(*) FROM reviews.entries e1 WHERE e1.owner = $1 AND e1.id = e1.root_id AND e1.kind IN ('course', 'mentor') AND e1.state = 'published' AND (e1.expires_at IS NULL OR e1.expires_at > $2)),
  'draft_count', (SELECT count(*) FROM reviews.drafts d WHERE d.owner = $1) + (SELECT count(*) FROM reviews.entries e2 WHERE e2.owner = $1 AND e2.state = 'withdrawn' AND e2.expires_at > $2)
)::jsonb AS data;

-- name: GetPendingReviewCourses :one
WITH normalized AS (
  SELECT
    COALESCE($3::jsonb->>(v->>'course_id'), v->>'course_id') AS course_id,
    v->>'course_name' AS course_name,
    COALESCE($4::jsonb->>(v->>'term_id'), v->>'term_id') AS term_id,
    v->>'term_name' AS term_name,
    ($3::jsonb->>(v->>'course_id') IS NULL AND $4::jsonb->>(v->>'term_id') IS NULL) AS canonical_name
  FROM jsonb_array_elements($2::jsonb) AS v
), candidates AS (
  SELECT DISTINCT ON (course_id, term_id) course_id, course_name, term_id, term_name
  FROM normalized
  ORDER BY course_id, term_id, canonical_name DESC, course_name, term_name
), pending AS MATERIALIZED (
  SELECT c.*
  FROM candidates c
  WHERE NOT EXISTS(
    SELECT 1 FROM reviews.entries e
    WHERE e.owner = $1 AND e.kind = 'course' AND e.id = e.root_id
      AND e.state <> 'deleted' AND (e.expires_at IS NULL OR e.expires_at > $5)
      AND COALESCE($3::jsonb->>e.target_id, e.target_id) = c.course_id
      AND COALESCE($4::jsonb->>e.term_id, e.term_id) = c.term_id
  )
), page_items AS (
  SELECT
    v.course_id, v.course_name, v.term_id, v.term_name,
    (
      SELECT d.id FROM reviews.drafts d
      WHERE d.owner = $1 AND d.data->'input'->>'kind' = 'course'
        AND COALESCE($3::jsonb->>(d.data->'input'->>'target_id'), d.data->'input'->>'target_id') = v.course_id
        AND (COALESCE(d.data->'input'->>'term_id', '') = '' OR COALESCE($4::jsonb->>(d.data->'input'->>'term_id'), d.data->'input'->>'term_id') = v.term_id)
      ORDER BY (COALESCE($4::jsonb->>(d.data->'input'->>'term_id'), d.data->'input'->>'term_id') = v.term_id) DESC,
        (d.data->>'updated_at')::timestamptz DESC, d.id ASC
      LIMIT 1
    ) AS draft_id
  FROM (SELECT * FROM pending ORDER BY term_id DESC, course_id LIMIT 20) v
)
SELECT jsonb_build_object(
  'state', 'available',
  'reason', '',
  'count', (SELECT count(*) FROM pending),
  'items', COALESCE((SELECT jsonb_agg(jsonb_strip_nulls(to_jsonb(p)) ORDER BY p.term_id DESC, p.course_id) FROM page_items p), '[]'::jsonb)
)::jsonb AS data;

-- name: GetDraftCount :one
SELECT count(*)::bigint FROM reviews.drafts WHERE owner = $1;

-- name: ListParentSummaries :many
SELECT
  p.data AS entry_data,
  COALESCE(i.data->>'Handle', '')::text AS handle,
  (c.owner IS NOT NULL)::boolean AS closed
FROM reviews.entries p
LEFT JOIN reviews.identities i ON i.root_id = p.root_id AND i.subject = p.owner
LEFT JOIN reviews.closed_owners c ON c.owner = p.owner
WHERE p.id = ANY($1::text[]);

-- name: GetOwnReplyDraft :one
SELECT id FROM (
  SELECT d.id, (d.data->>'updated_at')::timestamptz AS updated_at
  FROM reviews.drafts d
  WHERE d.owner = $1 AND d.data->'input'->>'kind' = 'reply' AND d.data->'input'->>'parent_id' = $2::text
  UNION ALL
  SELECT e.id, (e.data->>'updated_at')::timestamptz AS updated_at
  FROM reviews.entries e
  WHERE e.owner = $1 AND e.kind = 'reply' AND e.state = 'withdrawn' AND e.expires_at > $3 AND e.data->>'parent_id' = $2::text
) candidates
ORDER BY updated_at DESC, id ASC
LIMIT 1;

-- name: GetOwnRootDraft :one
SELECT id FROM (
  SELECT
    d.id,
    (d.data->>'updated_at')::timestamptz AS updated_at,
    CASE WHEN cardinality($4::text[]) > 0 AND (d.data->'input'->>'term_id') = ANY($4::text[]) THEN 2 ELSE 1 END AS term_match
  FROM reviews.drafts d
  WHERE d.owner = $1 AND d.data->'input'->>'kind' = $2::text AND (d.data->'input'->>'target_id') = ANY($3::text[])
    AND (cardinality($4::text[]) = 0 OR COALESCE(d.data->'input'->>'term_id', '') = '' OR (d.data->'input'->>'term_id') = ANY($4::text[]))
  UNION ALL
  SELECT
    e.id,
    (e.data->>'updated_at')::timestamptz AS updated_at,
    CASE WHEN cardinality($4::text[]) > 0 AND e.term_id = ANY($4::text[]) THEN 2 ELSE 1 END AS term_match
  FROM reviews.entries e
  WHERE e.owner = $1 AND e.kind = $2::text AND e.state = 'withdrawn' AND e.expires_at > $5 AND e.target_id = ANY($3::text[])
    AND (cardinality($4::text[]) = 0 OR e.term_id = ANY($4::text[]))
) candidates
ORDER BY term_match DESC, updated_at DESC, id ASC
LIMIT 1;

-- name: ListOwnReplyEntries :many
SELECT e.id
FROM reviews.entries e
WHERE e.owner = $1 AND e.kind = 'reply' AND e.data->>'parent_id' = $2::text
  AND e.state IN ('published', 'pending', 'hidden')
  AND (e.expires_at IS NULL OR e.expires_at > $3)
ORDER BY e.created_at DESC, e.id DESC
LIMIT 20;

-- name: ListOwnRootEntries :many
SELECT e.id
FROM reviews.entries e
WHERE e.owner = $1 AND e.kind = $2::text AND e.id = e.root_id AND e.target_id = ANY($3::text[])
  AND (cardinality($4::text[]) = 0 OR e.term_id = ANY($4::text[]))
  AND e.state IN ('published', 'pending', 'hidden')
  AND (e.expires_at IS NULL OR e.expires_at > $5)
ORDER BY e.created_at DESC, e.id DESC
LIMIT 20;

-- name: ListOwnedReferences :many
SELECT requested.id::text AS id
FROM unnest($2::text[]) requested(id)
WHERE EXISTS(
    SELECT 1 FROM reviews.entries e
    WHERE e.owner = $1 AND (e.expires_at IS NULL OR e.expires_at > $3)
      AND (requested.id IN (e.target_id, e.term_id, e.school_id) OR COALESCE(e.data->'teacher_ids', '[]'::jsonb) ? requested.id)
  )
  OR EXISTS(
    SELECT 1 FROM reviews.entries e
    JOIN reviews.votes v ON v.id = e.id
    JOIN reviews.entries root ON root.id = e.root_id
    WHERE v.subject = $1 AND e.state = 'published' AND root.state = 'published'
      AND (e.expires_at IS NULL OR e.expires_at > $3)
      AND (root.expires_at IS NULL OR root.expires_at > $3)
      AND requested.id IN (e.target_id, e.term_id, e.school_id)
  )
  OR EXISTS(
    SELECT 1 FROM reviews.drafts d
    WHERE d.owner = $1 AND COALESCE(d.data->'trusted_reference_ids', '[]'::jsonb) ? requested.id
  )
ORDER BY requested.id;

-- name: ListReplyDisclosureCandidates :many
SELECT DISTINCT ON(e.root_id, e.owner)
  jsonb_build_object(
    'root_id', e.root_id,
    'owner', e.owner,
    'school_id', e.school_id,
    'teacher_reply', true,
    'disclosure_course', e.data->'disclosure_course',
    'disclosure_term', e.data->'disclosure_term',
    'input', jsonb_build_object('kind', 'reply', 'disclosures', e.data->'input'->'disclosures', 'ratings', e.data->'input'->'ratings')
  )::jsonb AS data
FROM reviews.entries e
JOIN reviews.entries root ON root.id = e.root_id
WHERE e.root_id = ANY($1::text[])
  AND e.kind = 'reply'
  AND e.state = 'published'
  AND root.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $3)
  AND (root.expires_at IS NULL OR root.expires_at > $3)
  AND COALESCE((e.data->>'teacher_reply')::boolean, false)
  AND e.owner <> $2
  AND NOT EXISTS(SELECT 1 FROM reviews.closed_owners c WHERE c.owner = e.owner)
ORDER BY e.root_id, e.owner, e.id
LIMIT 1001;

-- name: SetTxRepeatableReadOnly :exec
SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY;

-- name: CountReplyPreviews :many
SELECT e.root_id, count(*)::bigint AS count
FROM reviews.entries e
JOIN reviews.entries root ON root.id = e.root_id
WHERE e.root_id = ANY($1::text[])
  AND e.kind = 'reply'
  AND e.state = 'published'
  AND root.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $3)
  AND (root.expires_at IS NULL OR root.expires_at > $3)
  AND ($2::text IS NOT NULL)
  AND (
    NOT COALESCE((e.data->>'teacher_reply')::boolean, false)
    OR e.owner = $2
    OR EXISTS(SELECT 1 FROM jsonb_array_elements($4::jsonb) allowed WHERE allowed->>'RootID' = e.root_id AND allowed->>'Owner' = e.owner)
  )
GROUP BY e.root_id;

-- name: ListReplyPreviewEntries :many
WITH ranked AS (
  SELECT e.id, row_number() OVER(PARTITION BY e.root_id ORDER BY e.created_at, e.id) AS pos
  FROM reviews.entries e
  JOIN reviews.entries root ON root.id = e.root_id
  WHERE e.root_id = ANY($1::text[])
    AND e.kind = 'reply'
    AND e.state = 'published'
    AND root.state = 'published'
    AND (e.expires_at IS NULL OR e.expires_at > $3)
    AND (root.expires_at IS NULL OR root.expires_at > $3)
    AND ($2::text IS NOT NULL)
    AND (
      NOT COALESCE((e.data->>'teacher_reply')::boolean, false)
      OR e.owner = $2
      OR EXISTS(SELECT 1 FROM jsonb_array_elements($4::jsonb) allowed WHERE allowed->>'RootID' = e.root_id AND allowed->>'Owner' = e.owner)
    )
)
SELECT
  e.data AS entry_data,
  i.data AS identity_data,
  (SELECT count(*) FROM reviews.votes v WHERE v.id = e.id AND v.value = 1)::bigint AS upvotes,
  (SELECT count(*) FROM reviews.votes v WHERE v.id = e.id AND v.value = -1)::bigint AS downvotes,
  COALESCE((SELECT value FROM reviews.votes v WHERE v.id = e.id AND v.subject = $2), 0)::integer AS my_vote
FROM ranked r
JOIN reviews.entries e ON e.id = r.id
JOIN reviews.identities i ON i.root_id = e.root_id AND i.subject = e.owner
WHERE r.pos <= $5::bigint
ORDER BY e.root_id, e.created_at, e.id;

-- name: ListTeacherNotes :many
SELECT owner, teacher_id, revision, assessment, references_text, office_hours, updated_at, deleted
FROM (
  SELECT DISTINCT ON(owner) owner, teacher_id, revision, assessment, references_text, office_hours, updated_at, deleted
  FROM reviews.teacher_notes n
  WHERE n.school_id = $1 AND n.course_id = ANY($2::text[])
  ORDER BY owner, revision DESC, updated_at DESC, course_id
) notes
WHERE NOT deleted
  AND (
    $4::text = ''
    OR (owner = $3::text) < ($4::text = $3::text)
    OR ((owner = $3::text) = ($4::text = $3::text) AND (updated_at < $5 OR (updated_at = $5 AND owner COLLATE "C" > $4::text COLLATE "C")))
  )
ORDER BY (owner = $3::text) DESC, updated_at DESC, owner COLLATE "C"
LIMIT $6;

-- name: GetOwnTeacherNote :one
SELECT owner, teacher_id, revision, assessment, references_text, office_hours, updated_at, deleted
FROM reviews.teacher_notes
WHERE school_id = $1 AND course_id = ANY($2::text[]) AND owner = $3
ORDER BY revision DESC, updated_at DESC, course_id
LIMIT 1;

-- name: DeleteAliasTeacherNotes :exec
DELETE FROM reviews.teacher_notes
WHERE school_id = $1 AND course_id = ANY($2::text[]) AND course_id <> $3 AND owner = $4;

-- name: UpsertTeacherNote :exec
INSERT INTO reviews.teacher_notes
  (school_id, course_id, owner, teacher_id, revision, assessment, references_text, office_hours, updated_at, deleted)
VALUES($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT(school_id, course_id, owner) DO UPDATE SET
  teacher_id = excluded.teacher_id,
  revision = excluded.revision,
  assessment = excluded.assessment,
  references_text = excluded.references_text,
  office_hours = excluded.office_hours,
  updated_at = excluded.updated_at,
  deleted = excluded.deleted;

-- name: GetCommunityListRevision :one
WITH matching AS MATERIALIZED (
  SELECT id, state, data, upvotes
FROM reviews.entries
WHERE school_id = $1::text
  AND (
    (
      ($2::text = '' OR kind = $2::text)
      AND (cardinality($3::text[]) = 0 OR target_id = ANY($3::text[]) OR root_id = ANY($3::text[]))
    )
    OR ($2::text = 'reply' AND cardinality($3::text[]) > 0 AND id = ANY($3::text[]))
    OR (
      $4::boolean
      AND kind = 'reply'
      AND (
        cardinality($3::text[]) = 0
        OR root_id IN (
          SELECT r.id FROM reviews.entries r
          WHERE r.school_id = $1::text
            AND ($2::text = '' OR r.kind = $2::text)
            AND (r.target_id = ANY($3::text[]) OR r.root_id = ANY($3::text[]))
        )
      )
    )
  )
), scoped_votes AS MATERIALIZED (
  SELECT v.id, v.subject, v.value
  FROM matching m JOIN reviews.votes v ON v.id = m.id
)
SELECT
  count(*)::bigint AS count,
  COALESCE(sum(COALESCE((data->>'revision')::bigint, 0)), 0)::bigint AS revision_sum,
  COALESCE(sum(upvotes), 0)::bigint AS upvote_sum,
  COALESCE((SELECT count(*) FROM scoped_votes), 0)::bigint AS vote_count,
  COALESCE((SELECT bit_xor(hashtextextended(v.id || ':' || v.subject || ':' || v.value::text, 0)) FROM scoped_votes v), 0)::bigint AS vote_digest,
  COALESCE(bit_xor(hashtextextended(id || ':' || state || ':' || COALESCE(data->>'revision', '0') || ':' || COALESCE(data->>'updated_at', '') || ':' || COALESCE((data->'appends')::text, '[]'), 0)), 0)::bigint AS digest
FROM matching;

-- name: GetEntryRevision :one
SELECT
  e.school_id,
  e.kind,
  COALESCE((e.data->>'revision')::bigint, 0)::bigint AS revision,
  e.state,
  e.upvotes,
  (SELECT count(*) FROM reviews.votes v WHERE v.id = e.id)::bigint AS vote_count,
  COALESCE((SELECT bit_xor(hashtextextended(v.id || ':' || v.subject || ':' || v.value::text, 0)) FROM reviews.votes v WHERE v.id = e.id), 0)::bigint AS vote_digest,
  COALESCE(e.data->>'updated_at', '')::text AS updated_at,
  COALESCE(hashtextextended(COALESCE(e.data->'appends', '[]'::jsonb)::text, 0), 0)::bigint AS appends_digest,
  COALESCE((SELECT r.state FROM reviews.entries r WHERE r.id = e.root_id), '')::text AS root_state,
  COALESCE((SELECT p.state || ':' || COALESCE(p.data->>'revision', '0') || ':' || COALESCE(p.data->>'updated_at', '') FROM reviews.entries p WHERE p.id = COALESCE(e.data->>'parent_id', '')), '')::text AS parent_stamp
FROM reviews.entries e
WHERE e.id = $1::text;

-- name: GetSummaryStampCourse :one
SELECT
  count(*)::bigint AS count,
  COALESCE(sum(COALESCE((e.data->>'revision')::bigint, 0)), 0)::bigint AS revision_sum,
  COALESCE(bit_xor(hashtextextended(e.id || ':' || COALESCE(e.data->>'revision', '0'), 0)), 0)::bigint AS digest
FROM reviews.entries e
WHERE e.school_id = $1
  AND e.kind = 'course'
  AND e.id = e.root_id
  AND e.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $3)
  AND ($4::timestamptz IS NULL OR e.first_published_at >= $4)
  AND ($5::timestamptz IS NULL OR e.first_published_at < $5)
  AND ($2::text[] IS NULL OR e.target_id = ANY($2::text[]));

-- name: GetSummaryStampTeacher :one
SELECT
  count(*)::bigint AS count,
  COALESCE(sum(COALESCE((e.data->>'revision')::bigint, 0)), 0)::bigint AS revision_sum,
  COALESCE(bit_xor(hashtextextended(e.id || ':' || COALESCE(e.data->>'revision', '0'), 0)), 0)::bigint AS digest
FROM reviews.entries e
WHERE e.school_id = $1
  AND e.kind = 'course'
  AND e.id = e.root_id
  AND e.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $3)
  AND ($4::timestamptz IS NULL OR e.first_published_at >= $4)
  AND ($5::timestamptz IS NULL OR e.first_published_at < $5)
  AND ($2::text[] IS NULL OR e.data->'teacher_ids' ?| $2::text[]);

-- name: ListSummaryReferenceIDsCourse :many
SELECT DISTINCT
  ''::text AS course,
  CASE WHEN $6::boolean THEN e.term_id ELSE ''::text END::text AS term
FROM reviews.entries e
WHERE e.school_id = $1
  AND e.kind = 'course'
  AND e.id = e.root_id
  AND e.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $3)
  AND ($4::timestamptz IS NULL OR e.first_published_at >= $4)
  AND ($5::timestamptz IS NULL OR e.first_published_at < $5)
  AND ($2::text[] IS NULL OR e.target_id = ANY($2::text[]))
LIMIT 10001;

-- name: ListSummaryReferenceIDsTeacher :many
SELECT DISTINCT
  e.target_id::text AS course,
  CASE WHEN $6::boolean THEN e.term_id ELSE ''::text END::text AS term
FROM reviews.entries e
WHERE e.school_id = $1
  AND e.kind = 'course'
  AND e.id = e.root_id
  AND e.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $3)
  AND ($4::timestamptz IS NULL OR e.first_published_at >= $4)
  AND ($5::timestamptz IS NULL OR e.first_published_at < $5)
  AND ($2::text[] IS NULL OR e.data->'teacher_ids' ?| $2::text[])
LIMIT 10001;

-- name: ListSummaryAggregatesCourse :many
WITH refs AS (SELECT $6::jsonb AS course, $7::jsonb AS teacher, $8::jsonb AS term),
source AS (
  SELECT
    e.id, e.owner, e.first_published_at, e.created_at,
    GREATEST(COALESCE(e.first_published_at, e.created_at), e.created_at) AS latest_at,
    e.data->'teacher_ids' AS teacher_ids,
    COALESCE(refs.course->>e.target_id, NULLIF(e.data->>'activity_target_id', ''), e.target_id) AS course,
    COALESCE(refs.term->>e.term_id, e.term_id) AS term,
    e.data->'input'->'ratings' AS ratings,
    e.data->'input'->>'assessment_method' AS assessment_method
  FROM reviews.entries e
  CROSS JOIN refs
  WHERE e.school_id = $1
    AND e.kind = 'course'
    AND e.id = e.root_id
    AND e.state = 'published'
    AND (e.expires_at IS NULL OR e.expires_at > $3)
    AND ($4::timestamptz IS NULL OR e.first_published_at >= $4)
    AND ($5::timestamptz IS NULL OR e.first_published_at < $5)
    AND ($2::text[] IS NULL OR e.target_id = ANY($2::text[]))
),
ranked AS (
  SELECT
    source.course AS target, source.course, period.term, source.latest_at, source.ratings, source.assessment_method,
    row_number() OVER (
      PARTITION BY source.course, source.course, period.term, source.owner
      ORDER BY source.first_published_at DESC NULLS LAST, source.created_at DESC, source.id COLLATE "C" DESC
    ) AS sample
  FROM source
  CROSS JOIN LATERAL (SELECT ''::text AS term UNION ALL SELECT source.term WHERE $10::boolean AND source.term <> '') period
  WHERE $9::text[] IS NULL OR source.course = ANY($9::text[])
)
SELECT
  target::text AS target,
  course::text AS course,
  term::text AS term,
  count(*)::bigint AS review_count,
  COALESCE(max(latest_at), TIMESTAMPTZ '2023-09-01 00:00:00Z')::timestamptz AS latest_at,
  ARRAY[
    COALESCE(sum((ratings->>0)::integer) FILTER(WHERE sample = 1), 0)::bigint,
    COALESCE(sum((ratings->>1)::integer) FILTER(WHERE sample = 1), 0)::bigint,
    COALESCE(sum((ratings->>2)::integer) FILTER(WHERE sample = 1), 0)::bigint,
    COALESCE(sum((ratings->>3)::integer) FILTER(WHERE sample = 1), 0)::bigint,
    COALESCE(sum((ratings->>4)::integer) FILTER(WHERE sample = 1), 0)::bigint
  ]::bigint[] AS sums,
  ARRAY[
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer > 0)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer > 0)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer > 0)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer > 0)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer > 0)::bigint
  ]::bigint[] AS counts,
  CASE WHEN $10::boolean THEN ARRAY[
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 5)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 5)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 5)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 5)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 5)::bigint
  ]::bigint[] ELSE ARRAY[]::bigint[] END AS histogram,
  CASE WHEN $11::boolean THEN ARRAY[
    count(*) FILTER(WHERE term = '' AND assessment_method = 'closed_book')::bigint,
    count(*) FILTER(WHERE term = '' AND assessment_method = 'open_book')::bigint,
    count(*) FILTER(WHERE term = '' AND assessment_method = 'project_or_paper')::bigint,
    count(*) FILTER(WHERE term = '' AND assessment_method = 'presentation')::bigint,
    count(*) FILTER(WHERE term = '' AND assessment_method = 'mixed')::bigint
  ]::bigint[] ELSE ARRAY[]::bigint[] END AS assessments
FROM ranked
GROUP BY target, course, term
ORDER BY target, course, term
LIMIT 100001;

-- name: ListSummaryAggregatesTeacher :many
WITH refs AS (SELECT $6::jsonb AS course, $7::jsonb AS teacher, $8::jsonb AS term),
source AS (
  SELECT
    e.id, e.owner, e.first_published_at, e.created_at,
    GREATEST(COALESCE(e.first_published_at, e.created_at), e.created_at) AS latest_at,
    e.data->'teacher_ids' AS teacher_ids,
    COALESCE(refs.course->>e.target_id, NULLIF(e.data->>'activity_target_id', ''), e.target_id) AS course,
    COALESCE(refs.term->>e.term_id, e.term_id) AS term,
    e.data->'input'->'ratings' AS ratings,
    e.data->'input'->>'assessment_method' AS assessment_method
  FROM reviews.entries e
  CROSS JOIN refs
  WHERE e.school_id = $1
    AND e.kind = 'course'
    AND e.id = e.root_id
    AND e.state = 'published'
    AND (e.expires_at IS NULL OR e.expires_at > $3)
    AND ($4::timestamptz IS NULL OR e.first_published_at >= $4)
    AND ($5::timestamptz IS NULL OR e.first_published_at < $5)
    AND ($2::text[] IS NULL OR e.data->'teacher_ids' ?| $2::text[])
),
ranked AS (
  SELECT
    attribution.target, source.course, period.term, source.latest_at, source.ratings, source.assessment_method,
    row_number() OVER (
      PARTITION BY attribution.target, source.course, period.term, source.owner
      ORDER BY source.first_published_at DESC NULLS LAST, source.created_at DESC, source.id COLLATE "C" DESC
    ) AS sample
  FROM source
  CROSS JOIN refs
  CROSS JOIN LATERAL (
    SELECT DISTINCT COALESCE(refs.teacher->>id, id) AS target
    FROM jsonb_array_elements_text(source.teacher_ids) AS ids(id)
  ) attribution
  CROSS JOIN LATERAL (SELECT ''::text AS term UNION ALL SELECT source.term WHERE $10::boolean AND source.term <> '') period
  WHERE $9::text[] IS NULL OR attribution.target = ANY($9::text[])
)
SELECT
  target::text AS target,
  course::text AS course,
  term::text AS term,
  count(*)::bigint AS review_count,
  COALESCE(max(latest_at), TIMESTAMPTZ '2023-09-01 00:00:00Z')::timestamptz AS latest_at,
  ARRAY[
    COALESCE(sum((ratings->>0)::integer) FILTER(WHERE sample = 1), 0)::bigint,
    COALESCE(sum((ratings->>1)::integer) FILTER(WHERE sample = 1), 0)::bigint,
    COALESCE(sum((ratings->>2)::integer) FILTER(WHERE sample = 1), 0)::bigint,
    COALESCE(sum((ratings->>3)::integer) FILTER(WHERE sample = 1), 0)::bigint,
    COALESCE(sum((ratings->>4)::integer) FILTER(WHERE sample = 1), 0)::bigint
  ]::bigint[] AS sums,
  ARRAY[
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer > 0)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer > 0)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer > 0)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer > 0)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer > 0)::bigint
  ]::bigint[] AS counts,
  CASE WHEN $10::boolean THEN ARRAY[
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>0)::integer = 5)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>1)::integer = 5)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>2)::integer = 5)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>3)::integer = 5)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 1)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 2)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 3)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 4)::bigint,
    count(*) FILTER(WHERE sample = 1 AND (ratings->>4)::integer = 5)::bigint
  ]::bigint[] ELSE ARRAY[]::bigint[] END AS histogram,
  ARRAY[]::bigint[] AS assessments
FROM ranked
GROUP BY target, course, term
ORDER BY target, course, term
LIMIT 100001;
