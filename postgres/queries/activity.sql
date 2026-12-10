-- name: ListRootActivityContributions :many
SELECT id, kind, target_id, school_id, day, reviews, interactions
FROM reviews.activity_contributions
WHERE root_id = $1
ORDER BY id
LIMIT 10001;

-- name: ListRootActivityFacts :many
SELECT
  (occurred_at AT TIME ZONE $3::text)::date AS day,
  sum(reviews)::bigint AS reviews,
  sum(interactions)::bigint AS interactions
FROM reviews.activity_facts($1::text, $2::timestamptz)
GROUP BY day
ORDER BY day
LIMIT 10001;

-- name: DeleteActivityContribution :exec
DELETE FROM reviews.activity_contributions WHERE root_id = $1 AND id = $2;

-- name: UpsertActivityContribution :exec
INSERT INTO reviews.activity_contributions(root_id, id, kind, target_id, school_id, day, reviews, interactions)
VALUES($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT(root_id, id) DO UPDATE SET
  reviews = EXCLUDED.reviews,
  interactions = EXCLUDED.interactions;

-- name: ListActivityDisclosureEntries :many
SELECT e.id
FROM reviews.entries e
JOIN reviews.entries root ON root.id = e.root_id
WHERE e.state = 'published'
  AND root.state = 'published'
  AND COALESCE((e.data->>'teacher_reply')::boolean, false)
  AND (
    (root.kind = 'course' AND (($1::text = 'course' AND root.data->>'activity_target_id' = $2::text) OR ($1::text = 'teacher' AND root.data->'teacher_ids' ? $2::text)))
    OR (root.kind = 'mentor' AND $1::text = 'teacher' AND root.data->>'activity_target_id' = $2::text)
  )
  AND (
    (e.first_published_at >= $3::timestamptz AND e.first_published_at < $4::timestamptz)
    OR EXISTS(SELECT 1 FROM reviews.votes v WHERE v.id = e.id AND v.created_at >= $3::timestamptz AND v.created_at < $4::timestamptz)
  )
ORDER BY e.id
LIMIT $5;

-- name: ListActivityDisclosureCandidates :many
SELECT e.data
FROM reviews.entries e
WHERE e.id = ANY($1::text[])
  AND e.state = 'published'
  AND NOT EXISTS (SELECT 1 FROM reviews.closed_owners c WHERE c.owner = e.owner);

-- name: HasSetActivityTimezone :one
SELECT (to_regprocedure('reviews.set_activity_timezone(text)') IS NOT NULL)::boolean AS exists;

-- name: SetActivityTimezoneUTC :exec
SELECT reviews.set_activity_timezone('UTC');

-- name: GetActivityBucket :one
SELECT data FROM reviews.activity_buckets WHERE id = $1;

-- name: GetActivityRetentionEpoch :one
SELECT revision FROM reviews.activity_retention WHERE singleton;

-- name: ListActivitySnapshot :many
SELECT data FROM (
  SELECT DISTINCT ON(id COLLATE "C") id, data
  FROM reviews.activity_history
  WHERE day >= $1::date
    AND day < $2::date
    AND id COLLATE "C" > $3::text COLLATE "C"
    AND pg_visible_in_snapshot(recorded_xid, $4::text::pg_snapshot)
  ORDER BY id COLLATE "C", revision DESC
) latest
ORDER BY id COLLATE "C"
LIMIT $5;

-- name: PruneActivityHistory :execrows
DELETE FROM reviews.activity_history
WHERE (id, revision) IN (
  SELECT h.id, h.revision
  FROM reviews.activity_history h
  JOIN reviews.activity_buckets b USING(id)
  WHERE h.day < $1::date AND h.revision < b.revision
  ORDER BY h.day, h.id, h.revision
  LIMIT $2
);

-- name: UpsertActivityBucketDelta :one
INSERT INTO reviews.activity_buckets(id, kind, target_id, school_id, day, first_count, second_count, revision, visible)
VALUES($1, $2, $3, $4, $5, $6, $7, 1, false)
ON CONFLICT(id) DO UPDATE SET
  first_count = reviews.activity_buckets.first_count + EXCLUDED.first_count,
  second_count = reviews.activity_buckets.second_count + EXCLUDED.second_count,
  revision = reviews.activity_buckets.revision + 1
RETURNING first_count, second_count, revision;

-- name: UpdateActivityBucketData :exec
UPDATE reviews.activity_buckets SET visible = $2, data = $3 WHERE id = $1;

-- name: InsertActivityHistory :exec
INSERT INTO reviews.activity_history(id, revision, day, data) VALUES($1, $2, $3, $4);
