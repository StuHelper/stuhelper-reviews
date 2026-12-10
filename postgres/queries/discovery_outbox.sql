-- name: InsertDiscoveryHistory :exec
INSERT INTO reviews.discovery_history(id, revision, data) VALUES($1, $2, $3);

-- name: ListDiscoveryCurrent :many
SELECT h.data
FROM reviews.entries e
JOIN reviews.discovery_history h ON h.id = e.id AND h.revision = (e.data->>'revision')::bigint
WHERE e.id = ANY($1::text[])
  AND e.school_id = $2
  AND e.kind = 'course'
  AND e.id = e.root_id
  AND e.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $3)
  AND (h.data->>'visible')::boolean
ORDER BY e.id COLLATE "C";

-- name: ListDiscoveryVotes :many
SELECT v.id, v.value
FROM reviews.votes v
JOIN reviews.entries e ON e.id = v.id
WHERE v.subject = $1
  AND e.school_id = $2
  AND v.id > $3
  AND e.kind = 'course'
  AND e.id = e.root_id
  AND e.state = 'published'
  AND (e.expires_at IS NULL OR e.expires_at > $4)
ORDER BY v.id
LIMIT $5;

-- name: MaintainDiscoveryHistory :exec
SELECT reviews.maintain_discovery_history($1::integer);

-- name: ClaimDiscoveryRetirements :many
SELECT object_id::text, object_revision::bigint, already_sealed::boolean FROM reviews.claim_discovery_retirements($1::integer);

-- name: SealDiscoveryRetirement :one
SELECT reviews.seal_discovery_retirement($1::text, $2::bigint)::boolean AS sealed;

-- name: AcknowledgeDiscoveryRetirement :exec
SELECT reviews.ack_discovery_retirement($1::text, $2::bigint);

-- name: GetCurrentDiscoveryRevision :one
SELECT revision FROM reviews.discovery_history WHERE id = $1 ORDER BY revision DESC LIMIT 1;

-- name: GetDiscoveryRetentionEpoch :one
SELECT revision FROM reviews.discovery_retention WHERE singleton;

-- name: GetAuditRetentionEpoch :one
SELECT revision FROM reviews.audit_retention WHERE singleton;

-- name: GetCurrentSnapshot :one
SELECT pg_current_snapshot()::text AS snapshot;

-- name: ListDiscoverySnapshot :many
SELECT data FROM (
  SELECT DISTINCT ON (id COLLATE "C") id, data
  FROM reviews.discovery_history
  WHERE id COLLATE "C" > $2::text COLLATE "C"
    AND pg_visible_in_snapshot(recorded_xid, $1::text::pg_snapshot)
  ORDER BY id COLLATE "C", revision DESC
) latest
ORDER BY id COLLATE "C"
LIMIT $3;

-- name: PruneOutbox :one
SELECT reviews.prune_delivered_outbox($1::timestamptz, $2::integer)::bigint AS deleted;
