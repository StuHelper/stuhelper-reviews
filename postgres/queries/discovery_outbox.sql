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

-- name: ListPendingOutbox :many
SELECT e.payload FROM reviews.outbox_events AS e
WHERE e.sent_at IS NULL
  AND (
    (e.status = 'pending' AND e.next_attempt_at <= clock_timestamp())
    OR (e.status = 'delivering' AND e.lease_until IS NOT NULL AND e.lease_until <= clock_timestamp())
  )
  AND NOT ((e.payload->>'subject') = ANY(COALESCE($2::text[], ARRAY[]::text[])))
  AND NOT EXISTS (
    SELECT 1
    FROM reviews.outbox_events AS prior
    WHERE prior.aggregate_id = e.aggregate_id
      AND prior.seq < e.seq
      AND prior.status IN ('pending', 'delivering', 'dead_letter')
      AND NOT (
        (prior.status = 'pending' AND prior.next_attempt_at <= clock_timestamp())
        OR (prior.status = 'delivering' AND prior.lease_until IS NOT NULL AND prior.lease_until <= clock_timestamp())
      )
  )
ORDER BY (e.payload->>'source') COLLATE "C", (e.payload->>'subject') COLLATE "C", e.seq
LIMIT $1;

-- name: ConfirmOutboxByEnvelopeID :execrows
UPDATE reviews.outbox_events
SET status = 'delivered',
    sent_at = COALESCE(sent_at, now()),
    lease_owner = NULL,
    lease_until = NULL
WHERE ((payload->>'id') = $1::text OR id::text = $1::text)
  AND (status <> 'delivering' OR lease_until IS NULL OR lease_until <= clock_timestamp());

-- name: PruneOutbox :one
SELECT reviews.prune_delivered_outbox($1::timestamptz, $2::integer)::bigint AS deleted;

-- name: GetOutboxMetrics :one
SELECT
  count(*)::bigint AS pending_count,
  min((payload->>'time')::timestamptz)::timestamptz AS oldest_pending_at
FROM reviews.outbox_events
WHERE sent_at IS NULL AND status IN ('pending', 'delivering');

-- name: NotifyChannel :exec
SELECT pg_notify($1::text, '');
