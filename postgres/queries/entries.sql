-- name: AdvisoryLock :exec
SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0));

-- name: GetEntry :one
SELECT data FROM reviews.entries WHERE id = $1;

-- name: EntryExists :one
SELECT EXISTS(SELECT 1 FROM reviews.entries WHERE id = $1);

-- name: UpsertEntry :exec
INSERT INTO reviews.entries(id, root_id, owner, school_id, kind, target_id, term_id, state, expires_at, first_published_at, created_at, data)
VALUES($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT(id) DO UPDATE SET
  state = excluded.state,
  expires_at = excluded.expires_at,
  first_published_at = excluded.first_published_at,
  data = excluded.data;

-- name: InsertHistory :exec
INSERT INTO reviews.history(id, revision, data) VALUES($1, $2, $3);

-- name: DeleteEntryByID :exec
DELETE FROM reviews.entries WHERE id = $1;

-- name: DeleteEntriesByRootID :exec
DELETE FROM reviews.entries WHERE root_id = $1;

-- name: ListExpiredEntries :many
SELECT data FROM reviews.entries
WHERE state IN ('withdrawn', 'pending') AND expires_at <= $1
ORDER BY expires_at, id
LIMIT $2;

-- name: GetIdentity :one
SELECT data FROM reviews.identities WHERE root_id = $1 AND subject = $2;

-- name: IdentityExists :one
SELECT EXISTS(SELECT 1 FROM reviews.identities WHERE root_id = $1 AND subject = $2);

-- name: UpsertIdentity :exec
INSERT INTO reviews.identities(root_id, subject, data)
VALUES($1, $2, $3)
ON CONFLICT(root_id, subject) DO UPDATE SET data = excluded.data;

-- name: ListIdentityByHandle :many
SELECT data FROM reviews.identities
WHERE root_id = $1 AND data->>'Handle' = $2::text
LIMIT 2;

-- name: GetVote :one
SELECT value FROM reviews.votes WHERE id = $1 AND subject = $2;

-- name: DeleteVote :one
DELETE FROM reviews.votes WHERE id = $1 AND subject = $2 RETURNING value;

-- name: UpsertVote :exec
INSERT INTO reviews.votes(id, subject, value, created_at)
VALUES($1, $2, $3, $4)
ON CONFLICT(id, subject) DO UPDATE SET value = excluded.value;

-- name: GetVoteCounts :one
SELECT
  count(*) FILTER(WHERE value = 1)::bigint AS upvotes,
  count(*) FILTER(WHERE value = -1)::bigint AS downvotes
FROM reviews.votes
WHERE id = $1;

-- name: ListVotedEntries :many
SELECT
  e.data AS entry_data,
  i.data AS identity_data,
  (SELECT count(*) FROM reviews.votes v WHERE v.id = e.id AND v.value = 1)::bigint AS upvotes,
  (SELECT count(*) FROM reviews.votes v WHERE v.id = e.id AND v.value = -1)::bigint AS downvotes,
  mine.value::integer AS my_vote
FROM reviews.entries e
JOIN reviews.votes mine ON mine.id = e.id AND mine.subject = $1
JOIN reviews.entries root ON root.id = e.root_id
JOIN reviews.identities i ON i.root_id = e.root_id AND i.subject = e.owner
WHERE e.id > $2
  AND e.state = 'published'
  AND root.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $4)
  AND (root.expires_at IS NULL OR root.expires_at > $4)
ORDER BY e.id
LIMIT $3;

-- name: GetDraft :one
SELECT data FROM reviews.drafts WHERE id = $1;

-- name: UpsertDraft :exec
INSERT INTO reviews.drafts(id, owner, data)
VALUES($1, $2, $3)
ON CONFLICT(id) DO UPDATE SET data = excluded.data;

-- name: DeleteDraft :exec
DELETE FROM reviews.drafts WHERE id = $1;

-- name: ListDrafts :many
SELECT data FROM reviews.drafts
WHERE owner = $1 AND id > $2
ORDER BY id
LIMIT $3;

-- name: ListWithdrawals :many
SELECT e.data AS entry_data, i.data AS identity_data
FROM reviews.entries e
JOIN reviews.identities i ON i.root_id = e.root_id AND i.subject = e.owner
WHERE e.owner = $1 AND e.id > $2 AND e.state = 'withdrawn' AND e.expires_at > $4
ORDER BY e.id
LIMIT $3;

-- name: GetReplay :one
SELECT data FROM reviews.replays WHERE key = $1;

-- name: UpsertReplay :exec
INSERT INTO reviews.replays(key, object_id, owner, expires_at, data)
VALUES($1, $2, $3, $4, $5)
ON CONFLICT(key) DO UPDATE SET
  owner = excluded.owner,
  expires_at = excluded.expires_at,
  data = excluded.data;

-- name: PruneReplays :execrows
DELETE FROM reviews.replays
WHERE key IN (
  SELECT r.key FROM reviews.replays r
  WHERE r.expires_at IS NOT NULL AND r.expires_at <= $1
  ORDER BY r.expires_at, r.key
  LIMIT $2
  FOR UPDATE SKIP LOCKED
);

-- name: InsertAudit :exec
INSERT INTO reviews.audit(id, reason, result, data) VALUES($1, $2, 'success', $3);

-- name: GetEntryKeyByPublicID :one
SELECT entry_id FROM reviews.entry_public_ids WHERE public_id = $1;

-- name: ListEntryPublicIDs :many
SELECT entry_id, public_id FROM reviews.entry_public_ids WHERE entry_id = ANY($1::text[]);

-- name: ListEntryKeysByPublicIDs :many
SELECT public_id, entry_id FROM reviews.entry_public_ids WHERE public_id = ANY($1::text[]);

-- name: GetCommunityCursorKey :one
SELECT key FROM reviews.list_cursor_key WHERE singleton;

-- name: GetPresentation :one
SELECT (data || jsonb_build_object('heat_weights', heat_weights, 'heat_window_days', heat_window_days))::jsonb AS data
FROM reviews.presentations
WHERE school_id = $1;

-- name: InsertPresentationHistory :exec
INSERT INTO reviews.presentation_history(school_id, revision, data, heat_weights, heat_window_days)
VALUES($1, $2, $4::jsonb - 'heat_weights', $4::jsonb->'heat_weights', $3);

-- name: UpsertPresentation :exec
INSERT INTO reviews.presentations(school_id, data, heat_weights, heat_window_days)
VALUES($1, $3::jsonb - 'heat_weights', $3::jsonb->'heat_weights', $2)
ON CONFLICT(school_id) DO UPDATE SET
  data = excluded.data,
  heat_weights = excluded.heat_weights,
  heat_window_days = excluded.heat_window_days;

-- name: ListEntryHistory :many
SELECT data FROM reviews.history
WHERE id = $1 AND ($2::bigint = 0 OR revision < $2::bigint)
ORDER BY revision DESC
LIMIT $3;

-- name: ListNotificationCandidates :many
SELECT jsonb_build_object('Entry', e.data - 'evidence' - 'projection', 'Root', root.data - 'evidence' - 'projection')::jsonb AS data
FROM reviews.entries e
JOIN reviews.entries root ON root.id = e.root_id
WHERE e.id = ANY($1::text[])
  AND e.school_id = $2
  AND root.school_id = $2
  AND e.state = 'published'
  AND root.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $3)
  AND (root.expires_at IS NULL OR root.expires_at > $3)
ORDER BY e.id;
