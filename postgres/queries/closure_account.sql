-- name: CheckRuntime :one
SELECT (
  rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls
  OR has_schema_privilege(current_user, 'reviews', 'CREATE')
  OR has_database_privilege(current_user, current_database(), 'CREATE')
  OR pg_has_role(current_user, 'pg_read_all_data', 'MEMBER')
  OR pg_has_role(current_user, 'pg_write_all_data', 'MEMBER')
  OR EXISTS(SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = 'reviews' AND nspowner = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user))
  OR EXISTS (
    SELECT 1 FROM (VALUES ('reviews.audit'), ('reviews.discovery_history'), ('reviews.activity_history'), ('reviews.entry_public_ids'), ('reviews.presentation_history')) AS protected(relation)
    WHERE has_table_privilege(current_user, relation, 'DELETE,TRUNCATE')
       OR has_any_column_privilege(current_user, relation, 'UPDATE')
  )
  OR (to_regclass('reviews.goose_db_version') IS NOT NULL AND has_table_privilege(current_user, 'reviews.goose_db_version', 'INSERT,UPDATE,DELETE,TRUNCATE'))
  OR (to_regclass('reviews.schema_migration_checksums') IS NOT NULL AND has_table_privilege(current_user, 'reviews.schema_migration_checksums', 'INSERT,UPDATE,DELETE,TRUNCATE'))
  OR EXISTS (
    SELECT 1 FROM (VALUES ('reviews.presentations', 'SELECT'), ('reviews.presentations', 'INSERT'),
      ('reviews.presentations', 'UPDATE'), ('reviews.presentation_history', 'SELECT'), ('reviews.presentation_history', 'INSERT')) AS required(relation, privilege)
    CROSS JOIN (VALUES ('heat_weights'), ('heat_window_days')) AS policy(column_name)
    WHERE NOT has_column_privilege(current_user, relation, column_name, privilege)
  )
  OR NOT has_table_privilege(current_user, 'reviews.entry_public_ids', 'SELECT')
  OR NOT has_table_privilege(current_user, 'reviews.list_cursor_key', 'SELECT')
  OR has_table_privilege(current_user, 'reviews.list_cursor_key', 'DELETE,TRUNCATE')
  OR has_any_column_privilege(current_user, 'reviews.list_cursor_key', 'INSERT,UPDATE')
  OR EXISTS (
    SELECT 1 FROM (VALUES ('SELECT'), ('INSERT'), ('UPDATE'), ('DELETE')) AS required(privilege)
    WHERE NOT has_table_privilege(current_user, 'reviews.teacher_notes', privilege)
  )
  OR has_any_column_privilege(current_user, 'reviews.entry_public_ids', 'INSERT')
  OR EXISTS(SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname NOT IN ('reviews', 'public', 'information_schema') AND nspname NOT LIKE 'pg_%' AND has_schema_privilege(current_user, oid, 'USAGE'))
  OR NOT EXISTS (SELECT 1 FROM reviews.activity_retention WHERE singleton AND time_zone = $1::text)
)::boolean AS unsafe
FROM pg_catalog.pg_roles
WHERE rolname = current_user;

-- name: ReadAccount :many
WITH records AS (
  SELECT
    ('reviews:' || p.public_id)::text AS id,
    e.school_id AS school,
    '*'::text AS grp,
    COALESCE((e.data->>'updated_at')::timestamptz, e.created_at) AS changed,
    true AS current,
    jsonb_build_object('kind', e.kind, 'state', e.state, 'target_id', e.target_id, 'title', e.data->'input'->>'title', 'body', e.data->'input'->>'body') AS fields,
    CASE WHEN (i.data->>'Signed' = 'true' AND NOT EXISTS (SELECT 1 FROM reviews.closed_owners c WHERE c.owner = e.owner)) THEN '' ELSE 'associated' END::text AS sensitive
  FROM reviews.entries e
  JOIN reviews.identities i ON i.root_id = e.root_id AND i.subject = e.owner
  JOIN reviews.entry_public_ids p ON p.entry_id = e.id
  WHERE e.owner = $1::text
    AND e.kind IN ('course', 'mentor')
    AND e.state IN ('published', 'pending', 'hidden')
    AND (e.expires_at IS NULL OR e.expires_at > now())
    AND (
      (i.data->>'Signed' = 'true' AND NOT EXISTS (SELECT 1 FROM reviews.closed_owners c WHERE c.owner = e.owner))
      OR EXISTS (SELECT 1 FROM jsonb_array_elements($6::jsonb) s WHERE (s->>'school' = '*' OR s->>'school' = e.school_id) AND s->>'group' = '*')
    )
)
SELECT id, school, grp, changed, current, fields, sensitive
FROM records
WHERE id COLLATE "C" > $2::text COLLATE "C"
  AND EXISTS (SELECT 1 FROM jsonb_array_elements($3::jsonb) s WHERE (s->>'school' = '*' OR s->>'school' = school) AND (s->>'group' = '*' OR s->>'group' = grp))
  AND $4::text = 'reviews'
  AND $1::text <> ''
  AND $6::jsonb IS NOT NULL
ORDER BY id COLLATE "C"
LIMIT $5;

-- name: ListClosedOwners :many
SELECT owner FROM reviews.closed_owners WHERE owner = ANY($1::text[]);

-- name: InsertClosedOwner :exec
INSERT INTO reviews.closed_owners(owner, closure_id) VALUES($1, $2) ON CONFLICT(owner) DO NOTHING;

-- name: GetClosedOwnerClosureID :one
SELECT closure_id FROM reviews.closed_owners WHERE owner = $1;

-- name: AnonymizeOwnerVotes :exec
UPDATE reviews.votes SET subject = 'anonymous:' || gen_random_uuid()::text WHERE subject = $1;

-- name: DeleteOwnerReplays :exec
DELETE FROM reviews.replays WHERE owner = $1;

-- name: DeleteOwnerDrafts :exec
DELETE FROM reviews.drafts WHERE owner = $1;

-- name: DeleteOwnerTeacherNotes :exec
DELETE FROM reviews.teacher_notes WHERE owner = $1;

-- name: ListOwnerWithdrawnEntries :many
SELECT e.data FROM reviews.entries e
WHERE e.owner = $1 AND e.state = 'withdrawn'
  AND NOT EXISTS (
    SELECT 1 FROM reviews.entries root
    WHERE root.id = e.root_id
      AND root.id <> e.id
      AND root.owner = $1
      AND root.state = 'withdrawn'
  )
ORDER BY e.id;

-- name: ListOwnerTeacherReplies :many
SELECT data FROM reviews.entries
WHERE owner = $1
  AND kind = 'reply'
  AND state IN ('pending', 'published')
  AND data->>'teacher_reply' = 'true'
ORDER BY id;

-- name: ClearOwnerIdentitySigned :exec
UPDATE reviews.identities
SET data = jsonb_set(data, '{Signed}', 'false')
WHERE subject = $1 AND COALESCE((data->>'Signed')::boolean, false);

-- name: ClearOwnerEntryDisclosures :exec
UPDATE reviews.entries
SET data = (jsonb_set(data, '{input,signed}', 'false') #- '{input,disclosures}') ||
 CASE WHEN data #>> '{input,signed}' = 'true' OR data #> '{input,disclosures}' ? 'real_name'
      THEN jsonb_build_object('closed_nickname', sqlc.arg(closed_nickname)::text)
      ELSE '{}'::jsonb END
WHERE owner = sqlc.arg(owner);

-- name: MarkClosureCompleted :exec
SELECT reviews.mark_closure_completed($1::text, $2::text, $3::timestamptz);

-- name: PruneClosureMarkers :one
SELECT reviews.prune_closure_markers($1::integer)::bigint AS pruned;
