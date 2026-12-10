-- +goose Up
SET LOCAL TRANSACTION ISOLATION LEVEL READ COMMITTED;
LOCK TABLE reviews.outbox IN ACCESS EXCLUSIVE MODE;

CREATE TABLE IF NOT EXISTS reviews.outbox_events (
 seq bigint GENERATED ALWAYS AS IDENTITY UNIQUE NOT NULL,
 id uuid PRIMARY KEY DEFAULT pg_catalog.uuidv7(),
 topic text NOT NULL,
 aggregate_id text NOT NULL,
 revision bigint NOT NULL CHECK (revision > 0),
 payload jsonb NOT NULL,
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','delivering','delivered','dead_letter')),
 attempts integer NOT NULL DEFAULT 0,
 first_failed_at timestamptz,
 next_attempt_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 lease_owner text,
 lease_until timestamptz,
 sent_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX IF NOT EXISTS outbox_ready ON reviews.outbox_events (next_attempt_at, seq) WHERE status IN ('pending','delivering');
CREATE INDEX IF NOT EXISTS outbox_aggregate_order ON reviews.outbox_events (aggregate_id, seq) WHERE status IN ('pending','delivering','dead_letter');
CREATE INDEX IF NOT EXISTS reviews_outbox_events_pending ON reviews.outbox_events ((payload->>'source') COLLATE "C", (payload->>'subject') COLLATE "C", seq) WHERE sent_at IS NULL;
CREATE INDEX IF NOT EXISTS reviews_outbox_events_envelope_id ON reviews.outbox_events ((payload->>'id'));
CREATE INDEX IF NOT EXISTS reviews_outbox_events_sent ON reviews.outbox_events (sent_at, seq) WHERE sent_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS discovery_outbox_events_proof ON reviews.outbox_events (aggregate_id, revision, sent_at) WHERE topic = 'reviews.discovery.v1';

CREATE TABLE IF NOT EXISTS reviews.inbox_receipts (
 event_id uuid PRIMARY KEY,
 aggregate_key text NOT NULL,
 revision bigint NOT NULL CHECK (revision > 0),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS reviews.inbox_revisions (
 aggregate_key text PRIMARY KEY,
 revision bigint NOT NULL CHECK (revision > 0)
);

REVOKE ALL ON TABLE reviews.outbox_events, reviews.inbox_receipts, reviews.inbox_revisions FROM PUBLIC;

DROP TRIGGER IF EXISTS guard_activity_calendar ON reviews.outbox;
DROP TRIGGER IF EXISTS capture_discovery_delivery ON reviews.outbox;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION reviews.guard_activity_calendar()
RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE expected_type text;
BEGIN
 SELECT CASE time_zone WHEN 'UTC' THEN 'discovery.activity.v1' ELSE 'discovery.activity.v2' END
 INTO STRICT expected_type FROM reviews.activity_retention WHERE singleton;
 IF NEW.topic <> expected_type THEN
  RAISE EXCEPTION 'reviews activity event calendar does not match storage';
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION reviews.rebuild_activity(target_zone text, force_rebuild boolean)
RETURNS void LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
 migration_time timestamptz := transaction_timestamp();
 event_type text;
BEGIN
 IF target_zone IS NULL OR target_zone NOT IN ('UTC','Asia/Shanghai') THEN
  RAISE EXCEPTION 'unsupported reviews activity calendar';
 END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('reviews:activity-calendar',0));
 IF NOT force_rebuild AND EXISTS (SELECT 1 FROM reviews.activity_retention WHERE singleton AND time_zone = target_zone) THEN
  RETURN;
 END IF;

 LOCK TABLE reviews.entries,reviews.votes,reviews.activity_contributions,reviews.activity_buckets,
   reviews.activity_history,reviews.activity_retention,reviews.outbox_events IN SHARE ROW EXCLUSIVE MODE NOWAIT;
 event_type := CASE target_zone WHEN 'UTC' THEN 'discovery.activity.v1' ELSE 'discovery.activity.v2' END;
 UPDATE reviews.activity_retention SET time_zone = target_zone, revision = revision + 1 WHERE singleton;

 DELETE FROM reviews.activity_contributions;
 WITH active_roots AS (
  SELECT e.id,e.school_id,e.kind,e.data FROM reviews.entries e
  WHERE e.id = e.root_id AND e.state = 'published' AND (e.expires_at IS NULL OR e.expires_at > migration_time)
 ), targets AS (
  SELECT r.id AS root_id,r.school_id,CASE r.kind WHEN 'course' THEN 'course' ELSE 'teacher' END AS kind,
         r.data->>'activity_target_id' AS target_id
  FROM active_roots r WHERE r.kind IN ('course','mentor')
  UNION
  SELECT r.id,r.school_id,'teacher',t.id
  FROM active_roots r
  CROSS JOIN LATERAL jsonb_array_elements_text(
   CASE WHEN jsonb_typeof(r.data->'teacher_ids') = 'array' THEN r.data->'teacher_ids' ELSE '[]'::jsonb END
  ) AS t(id)
  WHERE r.kind = 'course'
 ), root_counts AS (
  SELECT f.root_id,(f.occurred_at AT TIME ZONE target_zone)::date AS day,
         sum(f.reviews) AS reviews,sum(f.interactions) AS interactions
  FROM reviews.activity_facts(NULL,migration_time) f
  GROUP BY f.root_id,day
 )
 INSERT INTO reviews.activity_contributions(root_id,id,kind,target_id,school_id,day,reviews,interactions)
 SELECT t.root_id,t.kind||'/'||translate(encode(convert_to(t.target_id,'UTF8'),'base64'),'+/='||chr(10),'-_')
            ||'/'||to_char(c.day,'YYYY-MM-DD'),
        t.kind,t.target_id,t.school_id,c.day,c.reviews,c.interactions
 FROM targets t JOIN root_counts c USING(root_id)
 WHERE octet_length(t.target_id) BETWEEN 1 AND 200;

 UPDATE reviews.outbox_events
 SET status = 'delivered', sent_at = migration_time, lease_owner = NULL, lease_until = NULL
 WHERE sent_at IS NULL AND status IN ('pending','delivering')
   AND topic IN ('discovery.activity.v1','discovery.activity.v2')
   AND topic <> event_type;

 WITH totals AS (
  SELECT id,kind,target_id,school_id,day,sum(reviews)::bigint AS reviews,sum(interactions)::bigint AS interactions
  FROM reviews.activity_contributions GROUP BY id,kind,target_id,school_id,day
 ), next AS (
  SELECT coalesce(t.id,b.id) AS id,coalesce(t.kind,b.kind) AS kind,coalesce(t.target_id,b.target_id) AS target_id,
         coalesce(t.school_id,b.school_id) AS school_id,coalesce(t.day,b.day) AS day,
         coalesce(t.reviews,0) AS reviews,coalesce(t.interactions,0) AS interactions,
         coalesce(b.revision,0)+1 AS revision,t.id IS NOT NULL AS visible
  FROM totals t FULL JOIN reviews.activity_buckets b USING(id)
 ), updated AS (
  INSERT INTO reviews.activity_buckets(id,kind,target_id,school_id,day,first_count,second_count,revision,visible,data)
  SELECT id,kind,target_id,school_id,day,reviews,interactions,revision,visible,
         jsonb_build_object('source','reviews','id',id,'day',to_char(day,'YYYY-MM-DD'),
          'target',jsonb_build_object('source','catalog','kind',kind,'id',target_id),
          'metrics',jsonb_build_object('reviews',reviews,'interactions',interactions),
          'revision',revision,'visible',visible)
  FROM next
  ON CONFLICT(id) DO UPDATE SET first_count=excluded.first_count,second_count=excluded.second_count,
    revision=excluded.revision,visible=excluded.visible,data=excluded.data,school_id=excluded.school_id
  RETURNING id,revision,day,data
 ), history AS (
  INSERT INTO reviews.activity_history(id,revision,day,data)
  SELECT id,revision,day,data FROM updated RETURNING id,revision,data
 ), events AS (
  SELECT 'activity:'||encode(sha256(convert_to(id,'UTF8')),'hex')||':'||revision AS event_id,id,revision,data
  FROM history
 )
 INSERT INTO reviews.outbox_events(topic,aggregate_id,revision,payload,status,next_attempt_at,created_at)
 SELECT event_type,id,GREATEST(revision,1),
   jsonb_build_object('specversion','1.0','id',event_id,'source','reviews','type',event_type,
    'subject',id,'time',migration_time,'data',data),
   'pending',migration_time,migration_time
 FROM events;

 IF EXISTS (
  SELECT 1 FROM reviews.activity_buckets
  WHERE first_count NOT BETWEEN 0 AND 1000000000 OR second_count NOT BETWEEN 0 AND 1000000000
 ) THEN
  RAISE EXCEPTION 'reviews activity count exceeds snapshot contract';
 END IF;

 PERFORM pg_notify('reviews_outbox','');
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION reviews.capture_discovery_delivery() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
 IF NEW.topic = 'reviews.discovery.v1' AND NEW.sent_at IS NOT NULL AND NEW.payload#>>'{data,visible}' = 'false' THEN
   INSERT INTO reviews.discovery_delivery_evidence(id, revision, delivered_at)
   VALUES (NEW.aggregate_id, NEW.revision, NEW.sent_at) ON CONFLICT DO NOTHING;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION reviews.maintain_discovery_history(p_limit integer) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE pos reviews.discovery_scan; item record; successor record; observed timestamptz; observed_basis text; committed timestamptz; n integer := 0;
BEGIN
 IF p_limit IS NULL OR p_limit NOT BETWEEN 1 AND 100 THEN RAISE EXCEPTION 'invalid limit' USING ERRCODE='22023'; END IF;
 SELECT * INTO pos FROM reviews.discovery_scan WHERE singleton FOR UPDATE SKIP LOCKED;
 IF NOT FOUND THEN RETURN; END IF;
 FOR item IN SELECT id, revision, recorded_xid, retention_at, retention_basis, data->>'visible' AS visible
   FROM reviews.discovery_history WHERE (id COLLATE "C", revision) > (pos.after_id, pos.after_revision)
   ORDER BY id COLLATE "C", revision LIMIT p_limit FOR UPDATE
 LOOP
  n := n + 1; pos.after_id := item.id; pos.after_revision := item.revision;
  IF item.retention_basis = 'first_observed' AND current_setting('track_commit_timestamp') = 'on'
    AND pg_current_xact_id()::text::numeric - item.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed := pg_xact_commit_timestamp(item.recorded_xid::xid);
    IF committed IS NOT NULL AND committed <= item.retention_at THEN
      UPDATE reviews.discovery_history SET retention_at = committed, retention_basis = 'history_commit' WHERE id = item.id AND revision = item.revision;
    END IF;
  END IF;
  IF item.visible = 'false' THEN
    INSERT INTO reviews.discovery_delivery_evidence(id, revision, delivered_at)
     SELECT item.id, item.revision, e.sent_at FROM reviews.outbox_events e
     WHERE e.topic = 'reviews.discovery.v1' AND e.aggregate_id = item.id
       AND e.revision = item.revision AND e.payload#>>'{data,visible}' = 'false' AND e.sent_at IS NOT NULL
     LIMIT 1 ON CONFLICT DO NOTHING;
    CONTINUE;
  END IF;
  SELECT recorded_xid, retention_at, retention_basis INTO successor FROM reviews.discovery_history
   WHERE id = item.id AND revision > item.revision ORDER BY revision LIMIT 1;
  IF NOT FOUND THEN CONTINUE; END IF;
  observed := successor.retention_at; observed_basis := successor.retention_basis;
  IF observed_basis = 'first_observed' AND current_setting('track_commit_timestamp') = 'on'
    AND pg_current_xact_id()::text::numeric - successor.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed := pg_xact_commit_timestamp(successor.recorded_xid::xid);
    IF committed IS NOT NULL THEN observed := committed; END IF;
  END IF;
  IF observed + interval '90 days' > statement_timestamp() OR EXISTS(
    SELECT 1 FROM reviews.discovery_holds WHERE id = item.id AND revision = item.revision AND until_at > statement_timestamp()) THEN CONTINUE; END IF;
  DELETE FROM reviews.discovery_history WHERE id = item.id AND revision = item.revision;
  DELETE FROM reviews.discovery_delivery_evidence WHERE id = item.id AND revision = item.revision AND NOT sealed;
 END LOOP;
 UPDATE reviews.discovery_scan SET after_id = CASE WHEN n < p_limit THEN '' ELSE pos.after_id END,
  after_revision = CASE WHEN n < p_limit THEN 0 ELSE pos.after_revision END WHERE singleton;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION reviews.seal_discovery_retirement(p_id text, p_revision bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE h reviews.discovery_history; observed timestamptz; committed timestamptz;
BEGIN
 SELECT * INTO h FROM reviews.discovery_history WHERE id = p_id AND revision = p_revision FOR UPDATE;
 IF NOT FOUND THEN RETURN EXISTS(SELECT 1 FROM reviews.discovery_delivery_evidence WHERE id = p_id AND revision = p_revision AND sealed); END IF;
 observed := h.retention_at;
 IF h.retention_basis = 'first_observed' AND current_setting('track_commit_timestamp') = 'on'
   AND pg_current_xact_id()::text::numeric - h.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
   committed := pg_xact_commit_timestamp(h.recorded_xid::xid);
   observed := COALESCE(committed, observed);
 END IF;
 IF h.data->>'visible' IS DISTINCT FROM 'false' OR observed + interval '90 days' > statement_timestamp()
  OR NOT EXISTS(SELECT 1 FROM reviews.discovery_delivery_evidence WHERE id = p_id AND revision = p_revision)
  OR EXISTS(SELECT 1 FROM reviews.discovery_history WHERE id = p_id AND revision < p_revision)
  OR EXISTS(SELECT 1 FROM reviews.outbox_events WHERE topic = 'reviews.discovery.v1' AND aggregate_id = p_id AND sent_at IS NULL)
  OR EXISTS(SELECT 1 FROM reviews.discovery_holds WHERE id = p_id AND revision = p_revision AND until_at > statement_timestamp())
  THEN RETURN false; END IF;
 UPDATE reviews.discovery_delivery_evidence SET sealed = true WHERE id = p_id AND revision = p_revision;
 DELETE FROM reviews.discovery_history WHERE id = p_id AND revision = p_revision;
 RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION reviews.guard_activity_calendar(), reviews.rebuild_activity(text, boolean), reviews.capture_discovery_delivery(), reviews.maintain_discovery_history(integer), reviews.seal_discovery_retirement(text, bigint) FROM PUBLIC;

-- +goose StatementBegin
DO $$
DECLARE
 collision_count bigint;
BEGIN
 SELECT count(*) INTO collision_count
 FROM reviews.outbox o
 JOIN reviews.outbox_events e ON e.id = (
  CASE
   WHEN o.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN o.id::uuid
   ELSE (
    substr(md5('reviews.outbox:' || o.id), 1, 8) || '-' ||
    substr(md5('reviews.outbox:' || o.id), 9, 4) || '-5' ||
    substr(md5('reviews.outbox:' || o.id), 14, 3) || '-8' ||
    substr(md5('reviews.outbox:' || o.id), 18, 3) || '-' ||
    substr(md5('reviews.outbox:' || o.id), 21, 12)
   )::uuid
  END
 )
 WHERE e.topic IS DISTINCT FROM COALESCE(NULLIF(o.data->>'type', ''), 'reviews.legacy.v1')
    OR e.aggregate_id IS DISTINCT FROM COALESCE(NULLIF(o.data->>'subject', ''), o.id)
    OR e.revision IS DISTINCT FROM (
     CASE
      WHEN COALESCE(o.data#>>'{data,revision}', '') ~ '^[0-9]+$' AND (o.data#>>'{data,revision}')::bigint > 0
      THEN (o.data#>>'{data,revision}')::bigint
      ELSE 1
     END
    )
    OR e.payload IS DISTINCT FROM (CASE WHEN o.data ? 'id' THEN o.data ELSE o.data || jsonb_build_object('id', o.id) END);
 IF collision_count > 0 THEN
  RAISE EXCEPTION 'reviews.outbox migration UUID collision detected (% rows)', collision_count;
 END IF;
END $$;
-- +goose StatementEnd

INSERT INTO reviews.outbox_events (id, topic, aggregate_id, revision, payload, status, sent_at, created_at)
SELECT
 CASE
  WHEN o.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN o.id::uuid
  ELSE (
   substr(md5('reviews.outbox:' || o.id), 1, 8) || '-' ||
   substr(md5('reviews.outbox:' || o.id), 9, 4) || '-5' ||
   substr(md5('reviews.outbox:' || o.id), 14, 3) || '-8' ||
   substr(md5('reviews.outbox:' || o.id), 18, 3) || '-' ||
   substr(md5('reviews.outbox:' || o.id), 21, 12)
  )::uuid
 END,
 COALESCE(NULLIF(o.data->>'type', ''), 'reviews.legacy.v1'),
 COALESCE(NULLIF(o.data->>'subject', ''), o.id),
 CASE
  WHEN COALESCE(o.data#>>'{data,revision}', '') ~ '^[0-9]+$' AND (o.data#>>'{data,revision}')::bigint > 0
  THEN (o.data#>>'{data,revision}')::bigint
  ELSE 1
 END,
 CASE WHEN o.data ? 'id' THEN o.data ELSE o.data || jsonb_build_object('id', o.id) END,
 CASE WHEN o.sent_at IS NOT NULL THEN 'delivered' ELSE 'pending' END,
 o.sent_at,
 COALESCE(NULLIF(o.data->>'time', '')::timestamptz, clock_timestamp())
FROM reviews.outbox o
ORDER BY o.seq ASC
ON CONFLICT (id) DO NOTHING;

-- +goose StatementBegin
DO $$
DECLARE
 missing_count bigint;
BEGIN
 SELECT count(*) INTO missing_count
 FROM reviews.outbox o
 WHERE NOT EXISTS (
  SELECT 1 FROM reviews.outbox_events e
  WHERE e.id = (
   CASE
    WHEN o.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN o.id::uuid
    ELSE (
     substr(md5('reviews.outbox:' || o.id), 1, 8) || '-' ||
     substr(md5('reviews.outbox:' || o.id), 9, 4) || '-5' ||
     substr(md5('reviews.outbox:' || o.id), 14, 3) || '-8' ||
     substr(md5('reviews.outbox:' || o.id), 18, 3) || '-' ||
     substr(md5('reviews.outbox:' || o.id), 21, 12)
    )::uuid
   END
  )
 );
 IF missing_count > 0 THEN
  RAISE EXCEPTION 'reviews.outbox migration left % rows unmigrated', missing_count;
 END IF;
END $$;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS guard_activity_calendar ON reviews.outbox_events;
CREATE TRIGGER guard_activity_calendar AFTER INSERT ON reviews.outbox_events FOR EACH ROW
 WHEN (NEW.topic IN ('discovery.activity.v1','discovery.activity.v2'))
 EXECUTE FUNCTION reviews.guard_activity_calendar();

DROP TRIGGER IF EXISTS capture_discovery_delivery ON reviews.outbox_events;
CREATE TRIGGER capture_discovery_delivery AFTER UPDATE OF sent_at ON reviews.outbox_events FOR EACH ROW
 WHEN (OLD.sent_at IS NULL AND NEW.sent_at IS NOT NULL)
 EXECUTE FUNCTION reviews.capture_discovery_delivery();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION reviews.prune_delivered_outbox(p_before timestamptz, p_limit integer)
RETURNS bigint LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog AS $$
 WITH due AS (
  SELECT id FROM reviews.outbox_events
  WHERE status = 'delivered' AND sent_at IS NOT NULL AND sent_at < p_before
  ORDER BY sent_at, seq
  LIMIT least(greatest(p_limit, 0), 1000)
  FOR UPDATE SKIP LOCKED
 ),
 removed AS (
  DELETE FROM reviews.outbox_events t USING due WHERE t.id = due.id RETURNING 1
 )
 SELECT count(*) FROM removed
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION reviews.prune_delivered_outbox(timestamptz, integer) FROM PUBLIC;

DROP TABLE reviews.outbox;
