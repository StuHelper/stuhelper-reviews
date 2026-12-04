CREATE SCHEMA IF NOT EXISTS reviews;
CREATE TABLE IF NOT EXISTS reviews.entries (
 id text PRIMARY KEY, root_id text NOT NULL, owner text NOT NULL, school_id text NOT NULL,
 kind text NOT NULL CHECK(kind IN ('course','mentor','reply')), target_id text NOT NULL,
 term_id text NOT NULL, state text NOT NULL CHECK(state IN ('published','pending','withdrawn','hidden','deleted')),
 upvotes integer NOT NULL DEFAULT 0 CHECK(upvotes>=0),
 created_at timestamptz NOT NULL, expires_at timestamptz, first_published_at timestamptz, data jsonb NOT NULL
);
DO $$ BEGIN
 IF NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='reviews.entries'::regclass AND attname='upvotes' AND NOT attisdropped) THEN
  ALTER TABLE reviews.entries ADD COLUMN upvotes integer NOT NULL DEFAULT 0 CHECK(upvotes>=0);
  UPDATE reviews.entries e SET upvotes=v.total FROM
   (SELECT id,count(*) AS total FROM reviews.votes WHERE value=1 GROUP BY id) v WHERE e.id=v.id;
 END IF;
END $$;
CREATE INDEX IF NOT EXISTS reviews_chronological ON reviews.entries(kind,target_id,created_at,id);
CREATE INDEX IF NOT EXISTS reviews_owner_chronological ON reviews.entries(owner,created_at,id);
CREATE INDEX IF NOT EXISTS reviews_admin_scope ON reviews.entries(school_id,state,kind,id);
CREATE INDEX IF NOT EXISTS reviews_admin_chronological ON reviews.entries(school_id,created_at DESC,id DESC) WHERE state<>'withdrawn';
CREATE INDEX IF NOT EXISTS reviews_admin_review_requested ON reviews.entries(school_id,created_at DESC,id DESC) WHERE state IN ('pending','published') AND COALESCE((data->>'review_requested')::boolean,false);
CREATE INDEX IF NOT EXISTS reviews_listing ON reviews.entries(kind,target_id,term_id,id) WHERE state='published';
CREATE INDEX IF NOT EXISTS reviews_upvotes_school ON reviews.entries(school_id,upvotes DESC,created_at DESC,id DESC) WHERE state='published';
CREATE INDEX IF NOT EXISTS reviews_upvotes_target ON reviews.entries(kind,target_id,upvotes DESC,created_at DESC,id DESC) WHERE state='published';
CREATE INDEX IF NOT EXISTS reviews_roots ON reviews.entries(root_id,id);
CREATE INDEX IF NOT EXISTS reviews_owner ON reviews.entries(owner,id);
CREATE INDEX IF NOT EXISTS reviews_expiry ON reviews.entries(expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS reviews_teachers ON reviews.entries USING gin((data->'teacher_ids')) WHERE kind='course';
CREATE INDEX IF NOT EXISTS reviews_teacher_replies ON reviews.entries(root_id,id) WHERE COALESCE((data->>'teacher_reply')::boolean,false);
CREATE TABLE IF NOT EXISTS reviews.history(id text NOT NULL REFERENCES reviews.entries(id) ON DELETE CASCADE, revision bigint NOT NULL, data jsonb NOT NULL, PRIMARY KEY(id,revision));
CREATE TABLE IF NOT EXISTS reviews.identities(root_id text NOT NULL REFERENCES reviews.entries(id) ON DELETE CASCADE, subject text NOT NULL, data jsonb NOT NULL, PRIMARY KEY(root_id,subject));
CREATE TABLE IF NOT EXISTS reviews.votes(id text NOT NULL REFERENCES reviews.entries(id) ON DELETE CASCADE, subject text NOT NULL, value integer NOT NULL CHECK(value IN(-1,1)), created_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(id,subject));
CREATE INDEX IF NOT EXISTS reviews_votes_owner ON reviews.votes(subject,id);
CREATE OR REPLACE FUNCTION reviews.sync_entry_upvotes() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE delta integer := 0; target text;
BEGIN
 IF TG_OP = 'INSERT' THEN
  target := NEW.id;
  IF NEW.value = 1 THEN delta := 1; END IF;
 ELSIF TG_OP = 'DELETE' THEN
  target := OLD.id;
  IF OLD.value = 1 THEN delta := -1; END IF;
 ELSE
  target := NEW.id;
  IF OLD.value = 1 AND NEW.value <> 1 THEN delta := -1;
  ELSIF OLD.value <> 1 AND NEW.value = 1 THEN delta := 1;
  END IF;
 END IF;
 IF delta <> 0 THEN
  UPDATE reviews.entries SET upvotes = GREATEST(0, upvotes + delta) WHERE id = target;
 END IF;
 RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER sync_entry_upvotes AFTER INSERT OR UPDATE OR DELETE ON reviews.votes FOR EACH ROW EXECUTE FUNCTION reviews.sync_entry_upvotes();
CREATE TABLE IF NOT EXISTS reviews.drafts(id text PRIMARY KEY, owner text NOT NULL, data jsonb NOT NULL);
CREATE TABLE IF NOT EXISTS reviews.teacher_notes (
 school_id text NOT NULL, course_id text NOT NULL, owner text NOT NULL, teacher_id text NOT NULL,
 revision bigint NOT NULL CHECK(revision>0), assessment text NOT NULL, references_text text NOT NULL,
 office_hours text NOT NULL, updated_at timestamptz NOT NULL, deleted boolean NOT NULL,
 PRIMARY KEY(school_id,course_id,owner),
 CHECK(deleted=(assessment='' AND references_text='' AND office_hours=''))
);
CREATE INDEX IF NOT EXISTS teacher_notes_by_owner ON reviews.teacher_notes(owner);
CREATE INDEX IF NOT EXISTS reviews_drafts_owner ON reviews.drafts(owner,id);
CREATE TABLE IF NOT EXISTS reviews.replays(key text PRIMARY KEY, object_id text NOT NULL, owner text NOT NULL DEFAULT '', expires_at timestamptz, data jsonb NOT NULL);
ALTER TABLE reviews.replays ADD COLUMN IF NOT EXISTS owner text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS reviews_replays_owner ON reviews.replays(owner) WHERE owner<>'';
DO $$ BEGIN
 IF NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='reviews.replays'::regclass AND attname='expires_at' AND NOT attisdropped) THEN
  ALTER TABLE reviews.replays ADD COLUMN expires_at timestamptz;
  UPDATE reviews.replays SET expires_at=(data->>'Until')::timestamptz
   WHERE data->>'Until' IS NOT NULL AND data->>'Until'<>'0001-01-01T00:00:00Z';
 END IF;
END $$;
CREATE INDEX IF NOT EXISTS reviews_replays_expiry ON reviews.replays(expires_at,key) WHERE expires_at IS NOT NULL;
CREATE TABLE IF NOT EXISTS reviews.audit(id text PRIMARY KEY, data jsonb NOT NULL, reason text NOT NULL DEFAULT '', result text NOT NULL DEFAULT 'unknown' CHECK(result IN ('success','denied','failed','unknown')), recorded_xid xid8 NOT NULL DEFAULT pg_current_xact_id(), audit_actor text NOT NULL DEFAULT 'unknown', audit_target text NOT NULL DEFAULT 'unknown', audit_action text NOT NULL DEFAULT 'unknown', audit_school text NOT NULL DEFAULT '*', audit_group text NOT NULL DEFAULT '*', audit_time timestamptz NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS reviews.outbox(id text PRIMARY KEY, data jsonb NOT NULL, seq bigint GENERATED ALWAYS AS IDENTITY UNIQUE, sent_at timestamptz);
CREATE INDEX IF NOT EXISTS reviews_outbox_pending ON reviews.outbox((data->>'source') COLLATE "C",(data->>'subject') COLLATE "C",seq) WHERE sent_at IS NULL;
CREATE INDEX IF NOT EXISTS reviews_outbox_sent ON reviews.outbox(sent_at,id) WHERE sent_at IS NOT NULL;
REVOKE ALL ON SCHEMA reviews FROM PUBLIC;
REVOKE ALL ON ALL TABLES IN SCHEMA reviews FROM PUBLIC;

CREATE TABLE IF NOT EXISTS reviews.presentations(school_id text PRIMARY KEY,data jsonb NOT NULL);
CREATE TABLE IF NOT EXISTS reviews.presentation_history(school_id text NOT NULL,revision bigint NOT NULL,data jsonb NOT NULL,PRIMARY KEY(school_id,revision));
REVOKE ALL ON TABLE reviews.presentations,reviews.presentation_history FROM PUBLIC;


CREATE TABLE IF NOT EXISTS reviews.closed_owners(owner text PRIMARY KEY,closure_id text NOT NULL,created_at timestamptz NOT NULL DEFAULT now());



CREATE TABLE IF NOT EXISTS reviews.audit_retention(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton), revision bigint NOT NULL DEFAULT 0);
INSERT INTO reviews.audit_retention(singleton) VALUES(true) ON CONFLICT DO NOTHING;
CREATE OR REPLACE FUNCTION reviews.audit_project() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.audit_actor=COALESCE(NULLIF(NEW.data->>'Actor',''),'unknown'); NEW.audit_target=COALESCE(NULLIF(NEW.data->>'Subject',''),'unknown'); NEW.audit_action=NEW.data->>'Type'; NEW.audit_school=COALESCE(NULLIF(NEW.data->>'SchoolID',''),'*'); NEW.audit_time=(NEW.data->>'At')::timestamptz; RETURN NEW; END $$;
CREATE OR REPLACE TRIGGER audit_project BEFORE INSERT OR UPDATE ON reviews.audit FOR EACH ROW EXECUTE FUNCTION reviews.audit_project();
CREATE OR REPLACE FUNCTION reviews.audit_invalidate() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN UPDATE reviews.audit_retention SET revision=revision+1 WHERE singleton; RETURN NULL; END $$;
REVOKE ALL ON FUNCTION reviews.audit_invalidate() FROM PUBLIC;
DROP TRIGGER IF EXISTS audit_invalidate ON reviews.audit;
CREATE TRIGGER audit_invalidate AFTER UPDATE OR DELETE ON reviews.audit FOR EACH ROW EXECUTE FUNCTION reviews.audit_invalidate();
CREATE OR REPLACE TRIGGER truncate_audit AFTER TRUNCATE ON reviews.audit FOR EACH STATEMENT EXECUTE FUNCTION reviews.audit_invalidate();
CREATE INDEX IF NOT EXISTS audit_query_order ON reviews.audit(audit_time DESC,(id::text) COLLATE "C" DESC);
CREATE INDEX IF NOT EXISTS audit_actor_order ON reviews.audit(audit_actor,audit_time DESC,(id::text) COLLATE "C" DESC);
CREATE INDEX IF NOT EXISTS audit_target_order ON reviews.audit(audit_target,audit_time DESC,(id::text) COLLATE "C" DESC);
CREATE INDEX IF NOT EXISTS audit_actor_type ON reviews.audit((data->>'Actor'),(data->>'Type')) WHERE (data->>'Actor') IS NOT NULL AND (data->>'Actor')<>'';

-- Immutable source versions outlive business deletion, so rebuilds include tombstones.
CREATE TABLE IF NOT EXISTS reviews.discovery_history(id text NOT NULL, revision bigint NOT NULL CHECK(revision>0), data jsonb NOT NULL, recorded_xid xid8 NOT NULL DEFAULT pg_current_xact_id(), PRIMARY KEY(id,revision));
CREATE INDEX IF NOT EXISTS reviews_discovery_page ON reviews.discovery_history(id COLLATE "C",revision DESC);
CREATE TABLE IF NOT EXISTS reviews.discovery_retention(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton), revision bigint NOT NULL DEFAULT 0);
INSERT INTO reviews.discovery_retention(singleton) VALUES(true) ON CONFLICT DO NOTHING;
CREATE OR REPLACE FUNCTION reviews.invalidate_discovery() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN UPDATE reviews.discovery_retention SET revision=revision+1 WHERE singleton; RETURN NULL; END $$;
REVOKE ALL ON FUNCTION reviews.invalidate_discovery() FROM PUBLIC;
DROP TRIGGER IF EXISTS invalidate_discovery ON reviews.discovery_history;
CREATE TRIGGER invalidate_discovery AFTER UPDATE OR DELETE ON reviews.discovery_history FOR EACH ROW EXECUTE FUNCTION reviews.invalidate_discovery();
CREATE OR REPLACE TRIGGER truncate_discovery AFTER TRUNCATE ON reviews.discovery_history FOR EACH STATEMENT EXECUTE FUNCTION reviews.invalidate_discovery();
REVOKE ALL ON TABLE reviews.discovery_history,reviews.discovery_retention FROM PUBLIC;

-- Provider-owned daily aggregates and immutable versions used by rebuild cursors.
CREATE TABLE IF NOT EXISTS reviews.activity_buckets(id text PRIMARY KEY,kind text NOT NULL CHECK(kind IN('course','teacher')),target_id text NOT NULL,school_id text NOT NULL,day date NOT NULL,first_count bigint NOT NULL,second_count bigint NOT NULL,revision bigint NOT NULL CHECK(revision>0),visible boolean NOT NULL,data jsonb NOT NULL DEFAULT '{}',UNIQUE(kind,target_id,day));
CREATE INDEX IF NOT EXISTS reviews_activity_target ON reviews.activity_buckets(kind,target_id,day);
CREATE TABLE IF NOT EXISTS reviews.activity_history(id text NOT NULL,revision bigint NOT NULL,day date NOT NULL,data jsonb NOT NULL,recorded_xid xid8 NOT NULL DEFAULT pg_current_xact_id(),PRIMARY KEY(id,revision));
CREATE INDEX IF NOT EXISTS reviews_activity_history_page ON reviews.activity_history(id COLLATE "C",revision DESC);
CREATE INDEX IF NOT EXISTS reviews_activity_history_day ON reviews.activity_history(day,id,revision);
CREATE TABLE IF NOT EXISTS reviews.activity_retention(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),revision bigint NOT NULL DEFAULT 0);
INSERT INTO reviews.activity_retention(singleton) VALUES(true) ON CONFLICT DO NOTHING;
CREATE OR REPLACE FUNCTION reviews.invalidate_activity() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN UPDATE reviews.activity_retention SET revision=revision+1 WHERE singleton;RETURN NULL;END $$;
REVOKE ALL ON FUNCTION reviews.invalidate_activity() FROM PUBLIC;
CREATE OR REPLACE TRIGGER invalidate_activity AFTER UPDATE OR DELETE ON reviews.activity_history FOR EACH ROW EXECUTE FUNCTION reviews.invalidate_activity();
CREATE OR REPLACE TRIGGER truncate_activity AFTER TRUNCATE ON reviews.activity_history FOR EACH STATEMENT EXECUTE FUNCTION reviews.invalidate_activity();
REVOKE ALL ON TABLE reviews.activity_buckets,reviews.activity_history,reviews.activity_retention FROM PUBLIC;

CREATE TABLE IF NOT EXISTS reviews.activity_contributions(root_id text NOT NULL,id text NOT NULL,kind text NOT NULL,target_id text NOT NULL,school_id text NOT NULL,day date NOT NULL,reviews bigint NOT NULL,interactions bigint NOT NULL,PRIMARY KEY(root_id,id));
REVOKE ALL ON reviews.activity_contributions FROM PUBLIC;

CREATE INDEX IF NOT EXISTS reviews_vote_activity_day ON reviews.votes(id,created_at);

-- Attribute legacy receipts before removing their only audit-to-account link.
UPDATE reviews.replays r SET owner=a.data->>'Actor'
 FROM reviews.audit a WHERE a.id=r.key AND r.owner='' AND COALESCE(a.data->>'Actor','') NOT IN ('','anonymous');
UPDATE reviews.replays r SET owner=d.owner FROM reviews.drafts d WHERE r.owner='' AND r.object_id=d.id;
DELETE FROM reviews.replays r USING reviews.closed_owners c WHERE r.owner=c.owner;
UPDATE reviews.audit SET data=jsonb_set(data,'{Actor}','"anonymous"')
 WHERE audit_action IN ('reviews.created.v1','reviews.replied.v1','reviews.republished.v1','reviews.withdraw.v1',
 'reviews.delete.v1','reviews.draft_saved.v1','reviews.voted.v1') AND audit_actor<>'anonymous';

-- Old closures may already be complete at the host. Their private drafts
-- and already-withdrawn discussions no longer contribute to public activity.
DELETE FROM reviews.drafts d USING reviews.closed_owners c WHERE d.owner=c.owner;
DELETE FROM reviews.entries e USING reviews.entries w,reviews.closed_owners c
 WHERE w.owner=c.owner AND w.state='withdrawn' AND (e.id=w.id OR (w.id=w.root_id AND e.root_id=w.id));
UPDATE reviews.identities i SET data=jsonb_set(i.data,'{Signed}','false') FROM reviews.closed_owners c
 WHERE i.subject=c.owner AND (i.data->>'Signed')::boolean;
UPDATE reviews.entries e SET data=jsonb_set(e.data,'{input,signed}','false') #- '{input,disclosures}'
 FROM reviews.closed_owners c WHERE e.owner=c.owner AND ((e.data#>>'{input,signed}')::boolean OR e.data#>'{input,disclosures}' IS NOT NULL);

-- Repair retained moderator decisions made before deletion cleared the withdrawal deadline.
UPDATE reviews.entries SET expires_at=NULL, data=jsonb_set(data,'{expires_at}','null')
 WHERE state IN ('deleted','hidden') AND expires_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS reviews_published_teacher_replies ON reviews.entries(root_id,id)
 WHERE state='published' AND COALESCE((data->>'teacher_reply')::boolean,false);
CREATE INDEX IF NOT EXISTS reviews_activity_roots ON reviews.entries(kind,(data->>'activity_target_id'),id)
 WHERE state='published';

-- Occurrence instants and review visibility are shared by live writes and
-- calendar rebuilds. The caller checks or joins the discussion's root.
CREATE OR REPLACE FUNCTION reviews.activity_facts(root_filter text, as_of timestamptz)
RETURNS TABLE(root_id text, occurred_at timestamptz, reviews integer, interactions integer)
LANGUAGE sql STABLE AS $$
 SELECT e.root_id,e.first_published_at,CASE WHEN e.kind='course' THEN 1 ELSE 0 END,CASE WHEN e.kind='reply' THEN 1 ELSE 0 END
 FROM reviews.entries e
 WHERE (root_filter IS NULL OR e.root_id=root_filter)
   AND e.state='published' AND (e.expires_at IS NULL OR e.expires_at>as_of)
   AND e.first_published_at IS NOT NULL AND ((e.id=e.root_id AND e.kind='course') OR e.kind='reply')
 UNION ALL
 SELECT e.root_id,v.created_at,0,1
 FROM reviews.votes v JOIN reviews.entries e ON e.id=v.id
 WHERE (root_filter IS NULL OR e.root_id=root_filter)
   AND e.state='published' AND (e.expires_at IS NULL OR e.expires_at>as_of)
$$;

ALTER TABLE reviews.activity_retention ADD COLUMN IF NOT EXISTS time_zone text NOT NULL DEFAULT 'UTC'
 CHECK (time_zone IN ('UTC','Asia/Shanghai'));

-- Keep an old process or an early rollback restart from mixing calendars.
CREATE OR REPLACE FUNCTION reviews.guard_activity_calendar()
RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE expected_type text;
BEGIN
 SELECT CASE time_zone WHEN 'UTC' THEN 'discovery.activity.v1' ELSE 'discovery.activity.v2' END
 INTO STRICT expected_type FROM reviews.activity_retention WHERE singleton;
 IF NEW.data->>'type'<>expected_type THEN
  RAISE EXCEPTION 'reviews activity event calendar does not match storage';
 END IF;
 RETURN NULL;
END
$$;
REVOKE ALL ON FUNCTION reviews.guard_activity_calendar() FROM PUBLIC;
CREATE OR REPLACE TRIGGER guard_activity_calendar AFTER INSERT ON reviews.outbox FOR EACH ROW
WHEN ((NEW.data->>'type') IN ('discovery.activity.v1','discovery.activity.v2'))
EXECUTE FUNCTION reviews.guard_activity_calendar();

CREATE OR REPLACE FUNCTION reviews.rebuild_activity(target_zone text, force_rebuild boolean)
RETURNS void LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE
 migration_time timestamptz := transaction_timestamp();
 event_type text;
BEGIN
 IF target_zone IS NULL OR target_zone NOT IN ('UTC','Asia/Shanghai') THEN
  RAISE EXCEPTION 'unsupported reviews activity calendar';
 END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('reviews:activity-calendar',0));
 IF NOT force_rebuild AND EXISTS (SELECT 1 FROM reviews.activity_retention WHERE singleton AND time_zone=target_zone) THEN
  RETURN;
 END IF;

 -- Run while the application and relay are stopped. Concurrent writers cause
 -- the migration to fail rather than waiting while holding other table locks.
 LOCK TABLE reviews.entries,reviews.votes,reviews.activity_contributions,reviews.activity_buckets,
   reviews.activity_history,reviews.activity_retention,reviews.outbox IN SHARE ROW EXCLUSIVE MODE NOWAIT;
 event_type := CASE target_zone WHEN 'UTC' THEN 'discovery.activity.v1' ELSE 'discovery.activity.v2' END;
 UPDATE reviews.activity_retention SET time_zone=target_zone,revision=revision+1 WHERE singleton;

 DELETE FROM reviews.activity_contributions;
 WITH active_roots AS (
  SELECT e.id,e.school_id,e.kind,e.data FROM reviews.entries e
  WHERE e.id=e.root_id AND e.state='published' AND (e.expires_at IS NULL OR e.expires_at>migration_time)
 ), targets AS (
  SELECT r.id AS root_id,r.school_id,CASE r.kind WHEN 'course' THEN 'course' ELSE 'teacher' END AS kind,
         r.data->>'activity_target_id' AS target_id
  FROM active_roots r WHERE r.kind IN ('course','mentor')
  UNION
  SELECT r.id,r.school_id,'teacher',t.id
  FROM active_roots r
  CROSS JOIN LATERAL jsonb_array_elements_text(
   CASE WHEN jsonb_typeof(r.data->'teacher_ids')='array' THEN r.data->'teacher_ids' ELSE '[]'::jsonb END
  ) AS t(id)
  WHERE r.kind='course'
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

 -- Complete snapshots supersede previously queued snapshots under the other
 -- calendar. Keep the outbox rows and leave unrelated content events pending.
 UPDATE reviews.outbox SET sent_at=migration_time
 WHERE sent_at IS NULL AND data->>'type' IN ('discovery.activity.v1','discovery.activity.v2')
   AND data->>'type'<>event_type;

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
  SELECT 'activity:'||encode(sha256(convert_to(id,'UTF8')),'hex')||':'||revision AS event_id,id,data
  FROM history
 )
 INSERT INTO reviews.outbox(id,data)
 SELECT event_id,jsonb_build_object('specversion','1.0','id',event_id,'source','reviews','type',event_type,
    'subject',id,'time',migration_time,'data',data)
 FROM events;

 IF EXISTS (
  SELECT 1 FROM reviews.activity_buckets
  WHERE first_count NOT BETWEEN 0 AND 1000000000 OR second_count NOT BETWEEN 0 AND 1000000000
 ) THEN
  RAISE EXCEPTION 'reviews activity count exceeds snapshot contract';
 END IF;

 PERFORM pg_notify('reviews_outbox','');
END
$$;
CREATE OR REPLACE FUNCTION reviews.set_activity_timezone(target_zone text)
RETURNS void LANGUAGE sql AS $$
 SELECT reviews.rebuild_activity(target_zone,false)
$$;
REVOKE ALL ON FUNCTION reviews.rebuild_activity(text,boolean), reviews.set_activity_timezone(text) FROM PUBLIC;

-- Closed accounts previously lost their disclosures while retaining public
-- reply state. Missing mandatory selections also identify pruned closures.
DO $$
DECLARE hidden_count bigint;
BEGIN
 WITH hidden AS (
  UPDATE reviews.entries
  SET state='hidden',data=data || jsonb_build_object('state','hidden','updated_at',statement_timestamp(),
   'change_origin','closure','change_reason','','review_requested',false,'revision',(data->>'revision')::bigint+1)
  WHERE kind='reply' AND state IN ('pending','published') AND data->>'teacher_reply'='true'
    AND NOT COALESCE((data->'input'->'disclosures') ?& ARRAY['real_name','teacher'],false)
  RETURNING id,data
 )
 INSERT INTO reviews.history(id,revision,data) SELECT id,(data->>'revision')::bigint,data FROM hidden;
 GET DIAGNOSTICS hidden_count=ROW_COUNT;
 IF hidden_count>0 THEN
  PERFORM reviews.rebuild_activity('Asia/Shanghai',true);
 END IF;
END $$;

SELECT reviews.set_activity_timezone('Asia/Shanghai');

-- Final completion can occur later than this module's own closure step.
ALTER TABLE reviews.closed_owners ADD COLUMN IF NOT EXISTS closure_completed_at timestamptz;
CREATE INDEX IF NOT EXISTS reviews_closure_marker_expiry ON reviews.closed_owners(closure_completed_at,owner) WHERE closure_completed_at IS NOT NULL;
CREATE OR REPLACE FUNCTION reviews.mark_closure_completed(p_owner text,p_id text,p_at timestamptz)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF p_at IS NULL OR NOT isfinite(p_at) OR p_at>statement_timestamp()+interval '5 minutes' THEN
    RAISE EXCEPTION 'invalid closure completion' USING ERRCODE='22023';
 END IF;
 UPDATE reviews.closed_owners SET closure_completed_at=p_at WHERE owner=p_owner AND closure_id=p_id AND closure_completed_at IS NULL;
 IF EXISTS (SELECT 1 FROM reviews.closed_owners WHERE owner=p_owner AND (closure_id IS DISTINCT FROM p_id OR closure_completed_at IS DISTINCT FROM p_at)) THEN
    RAISE EXCEPTION 'inconsistent closure completion' USING ERRCODE='22023';
 END IF;
END;
$$;
CREATE OR REPLACE FUNCTION reviews.prune_closure_markers(p_limit integer) RETURNS bigint
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog SET TimeZone='Asia/Shanghai' AS $$
 WITH due AS (SELECT owner FROM reviews.closed_owners WHERE closure_completed_at + interval '12 months' <= statement_timestamp()
   ORDER BY closure_completed_at,owner LIMIT least(greatest(p_limit,0),1000) FOR UPDATE SKIP LOCKED),
 removed AS (DELETE FROM reviews.closed_owners t USING due WHERE t.owner=due.owner RETURNING 1)
 SELECT count(*) FROM removed
$$;
REVOKE ALL ON FUNCTION reviews.mark_closure_completed(text,text,timestamptz),reviews.prune_closure_markers(integer) FROM PUBLIC;

-- Existing rows first became observable to this retention policy at migration.
-- PostgreSQL stores the stable column default without rewriting the table.
ALTER TABLE reviews.discovery_history ADD COLUMN IF NOT EXISTS retention_at timestamptz NOT NULL DEFAULT statement_timestamp();
ALTER TABLE reviews.discovery_history ADD COLUMN IF NOT EXISTS retention_basis text NOT NULL DEFAULT 'first_observed';
ALTER TABLE reviews.discovery_history ALTER COLUMN retention_basis SET DEFAULT 'recorded_write';
CREATE TABLE IF NOT EXISTS reviews.discovery_scan (
 singleton boolean PRIMARY KEY CHECK(singleton), after_id text COLLATE "C" NOT NULL DEFAULT '', after_revision bigint NOT NULL DEFAULT 0
);
INSERT INTO reviews.discovery_scan(singleton) VALUES(true) ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS reviews.discovery_holds (
 id text NOT NULL, revision bigint NOT NULL, case_ref text NOT NULL, basis text NOT NULL, purpose text NOT NULL, end_condition text NOT NULL,
 review_at timestamptz NOT NULL, until_at timestamptz NOT NULL CHECK(isfinite(until_at) AND review_at<=until_at),
 PRIMARY KEY(id,revision,case_ref), FOREIGN KEY(id,revision) REFERENCES reviews.discovery_history(id,revision) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS reviews.discovery_delivery_evidence(
 id text NOT NULL, revision bigint NOT NULL, delivered_at timestamptz NOT NULL, sealed boolean NOT NULL DEFAULT false,
 next_check timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(id,revision)
);
CREATE INDEX IF NOT EXISTS discovery_proof_retry ON reviews.discovery_delivery_evidence(next_check,id,revision);
CREATE INDEX IF NOT EXISTS discovery_history_scan ON reviews.discovery_history(id COLLATE "C",revision);
CREATE INDEX IF NOT EXISTS discovery_outbox_proof ON reviews.outbox((data->>'subject'),((data#>>'{data,revision}')::bigint),sent_at)
 WHERE data->>'type'='reviews.discovery.v1';
CREATE OR REPLACE FUNCTION reviews.capture_discovery_delivery() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF NEW.data->>'type'='reviews.discovery.v1' AND NEW.sent_at IS NOT NULL AND NEW.data#>>'{data,visible}'='false' THEN
   INSERT INTO reviews.discovery_delivery_evidence(id,revision,delivered_at)
   VALUES(NEW.data->>'subject',(NEW.data#>>'{data,revision}')::bigint,NEW.sent_at) ON CONFLICT DO NOTHING;
 END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS capture_discovery_delivery ON reviews.outbox;
CREATE TRIGGER capture_discovery_delivery AFTER UPDATE OF sent_at ON reviews.outbox FOR EACH ROW
 WHEN (OLD.sent_at IS NULL AND NEW.sent_at IS NOT NULL) EXECUTE FUNCTION reviews.capture_discovery_delivery();

CREATE OR REPLACE FUNCTION reviews.maintain_discovery_history(p_limit integer) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE pos reviews.discovery_scan; item record; successor record; observed timestamptz; observed_basis text; committed timestamptz; n integer:=0;
BEGIN
 IF p_limit IS NULL OR p_limit NOT BETWEEN 1 AND 100 THEN RAISE EXCEPTION 'invalid limit' USING ERRCODE='22023'; END IF;
 SELECT * INTO pos FROM reviews.discovery_scan WHERE singleton FOR UPDATE SKIP LOCKED;
 IF NOT FOUND THEN RETURN; END IF;
 FOR item IN SELECT id,revision,recorded_xid,retention_at,retention_basis,data->>'visible' AS visible
   FROM reviews.discovery_history WHERE (id COLLATE "C",revision)>(pos.after_id,pos.after_revision)
   ORDER BY id COLLATE "C",revision LIMIT p_limit FOR UPDATE
 LOOP
  n:=n+1; pos.after_id:=item.id; pos.after_revision:=item.revision;
  -- Persist available transaction evidence before the server discards old XIDs.
  IF item.retention_basis='first_observed' AND current_setting('track_commit_timestamp')='on'
    AND pg_current_xact_id()::text::numeric-item.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed:=pg_xact_commit_timestamp(item.recorded_xid::xid);
    IF committed IS NOT NULL AND committed<=item.retention_at THEN
      UPDATE reviews.discovery_history SET retention_at=committed,retention_basis='history_commit' WHERE id=item.id AND revision=item.revision;
    END IF;
  END IF;
   IF item.visible='false' THEN
     -- Recover positive delivery evidence still present before this migration.
     INSERT INTO reviews.discovery_delivery_evidence(id,revision,delivered_at)
      SELECT item.id,item.revision,e.sent_at FROM reviews.outbox e WHERE e.data->>'type'='reviews.discovery.v1' AND e.data->>'subject'=item.id
       AND (e.data#>>'{data,revision}')::bigint=item.revision AND e.data#>>'{data,visible}'='false' AND e.sent_at IS NOT NULL
       LIMIT 1 ON CONFLICT DO NOTHING;
   CONTINUE;
   END IF;
  SELECT recorded_xid,retention_at,retention_basis INTO successor FROM reviews.discovery_history
   WHERE id=item.id AND revision>item.revision ORDER BY revision LIMIT 1;
  IF NOT FOUND THEN CONTINUE; END IF;
  observed:=successor.retention_at; observed_basis:=successor.retention_basis;
  IF observed_basis='first_observed' AND current_setting('track_commit_timestamp')='on'
    AND pg_current_xact_id()::text::numeric-successor.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed:=pg_xact_commit_timestamp(successor.recorded_xid::xid);
    IF committed IS NOT NULL THEN observed:=committed; END IF;
  END IF;
  IF observed + interval '90 days' > statement_timestamp() OR EXISTS(
    SELECT 1 FROM reviews.discovery_holds WHERE id=item.id AND revision=item.revision AND until_at>statement_timestamp()) THEN CONTINUE; END IF;
  DELETE FROM reviews.discovery_history WHERE id=item.id AND revision=item.revision;
  DELETE FROM reviews.discovery_delivery_evidence WHERE id=item.id AND revision=item.revision AND NOT sealed;
 END LOOP;
 UPDATE reviews.discovery_scan SET after_id=CASE WHEN n<p_limit THEN '' ELSE pos.after_id END,
  after_revision=CASE WHEN n<p_limit THEN 0 ELSE pos.after_revision END WHERE singleton;
END $$;

-- A terminal revision can be retired only after all prior history and pending
-- deliveries are gone. A positive relay receipt and the Search acknowledgment
-- are separate; absence from the outbox alone cannot authorize a deletion.
CREATE OR REPLACE FUNCTION reviews.seal_discovery_retirement(p_id text,p_revision bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE h reviews.discovery_history; observed timestamptz; committed timestamptz;
BEGIN
 SELECT * INTO h FROM reviews.discovery_history WHERE id=p_id AND revision=p_revision FOR UPDATE;
 IF NOT FOUND THEN RETURN EXISTS(SELECT 1 FROM reviews.discovery_delivery_evidence WHERE id=p_id AND revision=p_revision AND sealed); END IF;
 observed:=h.retention_at;
 IF h.retention_basis='first_observed' AND current_setting('track_commit_timestamp')='on'
   AND pg_current_xact_id()::text::numeric-h.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
   committed:=pg_xact_commit_timestamp(h.recorded_xid::xid);
   observed:=COALESCE(committed,observed);
 END IF;
 IF h.data->>'visible' IS DISTINCT FROM 'false' OR observed+interval '90 days'>statement_timestamp()
  OR NOT EXISTS(SELECT 1 FROM reviews.discovery_delivery_evidence WHERE id=p_id AND revision=p_revision)
  OR EXISTS(SELECT 1 FROM reviews.discovery_history WHERE id=p_id AND revision<p_revision)
  OR EXISTS(SELECT 1 FROM reviews.outbox WHERE data->>'type'='reviews.discovery.v1' AND data->>'subject'=p_id AND sent_at IS NULL)
  OR EXISTS(SELECT 1 FROM reviews.discovery_holds WHERE id=p_id AND revision=p_revision AND until_at>statement_timestamp())
  THEN RETURN false; END IF;
 UPDATE reviews.discovery_delivery_evidence SET sealed=true WHERE id=p_id AND revision=p_revision;
 DELETE FROM reviews.discovery_history WHERE id=p_id AND revision=p_revision;
 RETURN true;
END $$;
REVOKE ALL ON FUNCTION reviews.capture_discovery_delivery(), reviews.maintain_discovery_history(integer),reviews.seal_discovery_retirement(text,bigint) FROM PUBLIC;

CREATE OR REPLACE FUNCTION reviews.claim_discovery_retirements(p_limit integer)
RETURNS TABLE(object_id text,object_revision bigint,already_sealed boolean)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH due AS (SELECT id,revision FROM reviews.discovery_delivery_evidence e WHERE next_check<=statement_timestamp() AND NOT EXISTS(SELECT 1 FROM reviews.discovery_delivery_evidence older WHERE older.id=e.id AND older.revision<e.revision)
 ORDER BY next_check,id,revision LIMIT least(greatest(p_limit,0),100) FOR UPDATE SKIP LOCKED)
 UPDATE reviews.discovery_delivery_evidence p SET next_check=statement_timestamp()+interval '1 hour' FROM due
 WHERE (p.id,p.revision)=(due.id,due.revision) RETURNING p.id,p.revision,p.sealed
$$;
CREATE OR REPLACE FUNCTION reviews.ack_discovery_retirement(p_id text,p_revision bigint)
RETURNS void LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 DELETE FROM reviews.discovery_delivery_evidence WHERE id=p_id AND revision=p_revision AND sealed
$$;
REVOKE ALL ON FUNCTION reviews.claim_discovery_retirements(integer),reviews.ack_discovery_retirement(text,bigint) FROM PUBLIC;

-- Count only entries first migrated by this transaction. A repeated rollout
-- also catches reviews written by the previous slot before traffic moved.
CREATE TABLE IF NOT EXISTS reviews.school_data_migration(
 singleton boolean PRIMARY KEY CHECK(singleton),
 migrated_course_reviews bigint NOT NULL CHECK(migrated_course_reviews>=0)
);
REVOKE ALL ON reviews.school_data_migration FROM PUBLIC;
WITH migrated AS (
 UPDATE reviews.entries SET data=jsonb_set(data,'{enrollment_status}','"unknown"'::jsonb)
 WHERE kind='course' AND NOT (data ? 'enrollment_status') RETURNING 1
)
INSERT INTO reviews.school_data_migration AS receipt(singleton,migrated_course_reviews)
 SELECT true,count(*) FROM migrated
 ON CONFLICT(singleton) DO UPDATE SET migrated_course_reviews=receipt.migrated_course_reviews+excluded.migrated_course_reviews
 WHERE excluded.migrated_course_reviews>0;

UPDATE reviews.history SET data=jsonb_set(data,'{enrollment_status}','"unknown"'::jsonb)
 WHERE data#>>'{input,kind}'='course' AND NOT (data ? 'enrollment_status');

-- Authors can no longer select enrollment as an identity disclosure. Remove
-- just that retired option from saved inputs returned by draft and admin APIs.
UPDATE reviews.entries SET data=jsonb_set(data,'{input,disclosures}',(data#>'{input,disclosures}')-'enrollment')
 WHERE data#>'{input,disclosures}' ? 'enrollment';
UPDATE reviews.history SET data=jsonb_set(data,'{input,disclosures}',(data#>'{input,disclosures}')-'enrollment')
 WHERE data#>'{input,disclosures}' ? 'enrollment';
UPDATE reviews.drafts SET data=jsonb_set(data,'{input,disclosures}',(data#>'{input,disclosures}')-'enrollment')
 WHERE data#>'{input,disclosures}' ? 'enrollment';

CREATE TABLE IF NOT EXISTS reviews.teacher_selection_migration(
 singleton boolean PRIMARY KEY CHECK(singleton),
 migrated_entries bigint NOT NULL CHECK(migrated_entries>=0),
 migrated_history bigint NOT NULL CHECK(migrated_history>=0),
 migrated_drafts bigint NOT NULL CHECK(migrated_drafts>=0)
);
ALTER TABLE reviews.teacher_selection_migration ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON reviews.teacher_selection_migration FROM PUBLIC;

-- Keep the statistical attribution at data.teacher_ids intact. Only the
-- explicit selection in the author's input changes format.
CREATE OR REPLACE FUNCTION reviews.migrate_teacher_selection(data jsonb)
RETURNS jsonb LANGUAGE sql IMMUTABLE SET search_path=pg_catalog AS $$
 SELECT jsonb_set(data #- '{input,teacher_id}', '{input,teacher_ids}',
  COALESCE(data#>'{input,teacher_ids}',
   CASE WHEN NULLIF(data#>>'{input,teacher_id}','') IS NULL THEN '[]'::jsonb
        ELSE jsonb_build_array(data#>>'{input,teacher_id}') END))
$$;
REVOKE ALL ON FUNCTION reviews.migrate_teacher_selection(jsonb) FROM PUBLIC;
WITH entries AS (
 UPDATE reviews.entries SET data=reviews.migrate_teacher_selection(data) WHERE data->'input' ? 'teacher_id' RETURNING 1
), history AS (
 UPDATE reviews.history SET data=reviews.migrate_teacher_selection(data) WHERE data->'input' ? 'teacher_id' RETURNING 1
), drafts AS (
 UPDATE reviews.drafts SET data=reviews.migrate_teacher_selection(data) WHERE data->'input' ? 'teacher_id' RETURNING 1
)
INSERT INTO reviews.teacher_selection_migration AS receipt(singleton,migrated_entries,migrated_history,migrated_drafts)
 SELECT true,(SELECT count(*) FROM entries),(SELECT count(*) FROM history),(SELECT count(*) FROM drafts)
 ON CONFLICT(singleton) DO UPDATE SET
 migrated_entries=receipt.migrated_entries+excluded.migrated_entries,
 migrated_history=receipt.migrated_history+excluded.migrated_history,
 migrated_drafts=receipt.migrated_drafts+excluded.migrated_drafts
 WHERE (excluded.migrated_entries,excluded.migrated_history,excluded.migrated_drafts)<>(0,0,0);

CREATE TABLE IF NOT EXISTS reviews.reading_quota (
 owner text PRIMARY KEY,
 until_at timestamptz NOT NULL,
 used integer NOT NULL CHECK(used BETWEEN 1 AND 240)
);
CREATE INDEX IF NOT EXISTS reading_quota_until ON reviews.reading_quota(until_at,owner);

-- A blocked request does not write a new row version. The conflict path checks
-- database time after acquiring the account row lock.
CREATE OR REPLACE FUNCTION reviews.take_reading_quota(account_key text, capacity integer)
RETURNS integer LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE deadline timestamptz; consumed integer; tick timestamptz;
BEGIN
 SELECT until_at,used INTO deadline,consumed FROM reviews.reading_quota WHERE owner=account_key;
 tick := clock_timestamp();
 IF FOUND AND consumed>=capacity AND deadline>tick THEN
  RETURN GREATEST(1,ceil(extract(epoch FROM deadline-tick))::integer);
 END IF;
 LOOP
  INSERT INTO reviews.reading_quota(owner,until_at,used)
   VALUES (account_key,clock_timestamp()+interval '60 seconds',1)
   ON CONFLICT (owner) DO NOTHING;
  IF FOUND THEN RETURN 0; END IF;
  SELECT until_at,used INTO deadline,consumed FROM reviews.reading_quota WHERE owner=account_key FOR UPDATE;
  EXIT WHEN FOUND;
 END LOOP;
 tick := clock_timestamp();
 IF deadline<=tick THEN
  UPDATE reviews.reading_quota SET until_at=tick+interval '60 seconds',used=1 WHERE owner=account_key;
 ELSIF consumed<capacity THEN
  UPDATE reviews.reading_quota SET used=used+1 WHERE owner=account_key;
 ELSE
  RETURN GREATEST(1,ceil(extract(epoch FROM deadline-tick))::integer);
 END IF;
 RETURN 0;
END $$;

CREATE TABLE IF NOT EXISTS reviews.reading_cases (
 id text PRIMARY KEY,
 owner text NOT NULL,
 revision bigint NOT NULL CHECK(revision>0),
 state text NOT NULL CHECK(state IN ('clear','temporary','permanent')),
 until_at timestamptz,
 created_at timestamptz NOT NULL,
 updated_at timestamptz NOT NULL,
 resolved_at timestamptz,
 CHECK((state='temporary')=(until_at IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS reading_cases_by_owner ON reviews.reading_cases(owner,created_at DESC,id DESC) WHERE state<>'clear';
CREATE INDEX IF NOT EXISTS reading_cases_recent_by_owner ON reviews.reading_cases(owner,created_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS reading_cases_pending ON reviews.reading_cases(id COLLATE "C") WHERE resolved_at IS NULL;
CREATE INDEX IF NOT EXISTS reading_cases_retention ON reviews.reading_cases(resolved_at,id) WHERE resolved_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS reviews.reading_coverage (
 owner text NOT NULL,
 window_start timestamptz NOT NULL,
 object_digest text NOT NULL,
 key_version text NOT NULL,
 PRIMARY KEY(owner,window_start,key_version,object_digest)
);
CREATE INDEX IF NOT EXISTS reading_coverage_retention ON reviews.reading_coverage(window_start);

CREATE TABLE IF NOT EXISTS reviews.reading_evidence (
 owner text NOT NULL,
 window_start timestamptz NOT NULL,
 recorded_at timestamptz NOT NULL,
 coverage integer NOT NULL CHECK(coverage BETWEEN 60 AND 2400),
 key_version text NOT NULL,
 rule_version text NOT NULL DEFAULT 'reading-access-v1',
 case_id text REFERENCES reviews.reading_cases(id) ON DELETE CASCADE,
 retired boolean NOT NULL DEFAULT false,
 PRIMARY KEY(owner,window_start)
);
ALTER TABLE reviews.reading_evidence DROP COLUMN IF EXISTS network_digest;
CREATE INDEX IF NOT EXISTS reading_evidence_case ON reviews.reading_evidence(case_id);
CREATE INDEX IF NOT EXISTS reading_evidence_retention ON reviews.reading_evidence(recorded_at);

CREATE TABLE IF NOT EXISTS reviews.reading_appeals (
 id text PRIMARY KEY,
 case_id text NOT NULL REFERENCES reviews.reading_cases(id) ON DELETE CASCADE,
 request_key text NOT NULL,
 message text NOT NULL,
 submitted_at timestamptz NOT NULL,
 UNIQUE(case_id,request_key)
);
CREATE INDEX IF NOT EXISTS reading_appeals_case ON reviews.reading_appeals(case_id,submitted_at DESC,id DESC);

CREATE TABLE IF NOT EXISTS reviews.reading_case_audit (
 id text PRIMARY KEY,
 case_id text REFERENCES reviews.reading_cases(id) ON DELETE CASCADE,
 actor text NOT NULL,
 action text NOT NULL,
 reason text NOT NULL,
 recorded_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS reading_audit_case ON reviews.reading_case_audit(case_id,recorded_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS reading_audit_retention ON reviews.reading_case_audit(recorded_at) WHERE case_id IS NULL;

CREATE TABLE IF NOT EXISTS reviews.reading_decisions (
 case_id text NOT NULL REFERENCES reviews.reading_cases(id) ON DELETE CASCADE,
 actor text NOT NULL,
 request_key text NOT NULL,
 request_digest text NOT NULL,
 result jsonb NOT NULL,
 PRIMARY KEY(case_id,actor,request_key)
);
REVOKE ALL ON FUNCTION reviews.take_reading_quota(text,integer) FROM PUBLIC;
REVOKE ALL ON ALL TABLES IN SCHEMA reviews FROM PUBLIC;

CREATE OR REPLACE FUNCTION reviews.prune_reading_access(batch_limit integer)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF batch_limit NOT BETWEEN 1 AND 1000 THEN RAISE EXCEPTION 'invalid reading cleanup limit'; END IF;
 DELETE FROM reviews.reading_quota WHERE owner IN (
 SELECT owner FROM reviews.reading_quota WHERE until_at<now()-interval '1 minute'
 ORDER BY until_at,owner LIMIT batch_limit FOR UPDATE SKIP LOCKED);
 DELETE FROM reviews.reading_coverage WHERE (owner,window_start,key_version,object_digest) IN (
 SELECT owner,window_start,key_version,object_digest FROM reviews.reading_coverage WHERE window_start<now()-interval '10 minutes'
 ORDER BY window_start LIMIT batch_limit FOR UPDATE SKIP LOCKED);
 DELETE FROM reviews.reading_evidence WHERE (owner,window_start) IN (
 SELECT e.owner,e.window_start FROM reviews.reading_evidence e
 WHERE e.recorded_at<now()-interval '30 days' AND NOT EXISTS (
  SELECT 1 FROM reviews.reading_cases c WHERE c.id=e.case_id AND c.resolved_at IS NULL
  AND EXISTS (SELECT 1 FROM reviews.reading_appeals a WHERE a.case_id=c.id))
 ORDER BY e.recorded_at LIMIT batch_limit FOR UPDATE SKIP LOCKED);
 DELETE FROM reviews.reading_case_audit WHERE id IN (
 SELECT id FROM reviews.reading_case_audit WHERE case_id IS NULL AND recorded_at<now()-interval '180 days'
 ORDER BY recorded_at LIMIT batch_limit FOR UPDATE SKIP LOCKED);
 DELETE FROM reviews.reading_cases WHERE id IN (
 SELECT id FROM reviews.reading_cases WHERE resolved_at<now()-interval '180 days' AND state<>'permanent'
 ORDER BY resolved_at,id LIMIT batch_limit FOR UPDATE SKIP LOCKED);
 WITH expired AS (
 SELECT id FROM reviews.reading_cases WHERE resolved_at<now()-interval '180 days' AND state='permanent'
 AND EXISTS (SELECT 1 FROM reviews.reading_case_audit WHERE case_id=reading_cases.id AND recorded_at<now()-interval '180 days')
 ORDER BY resolved_at,id LIMIT batch_limit FOR UPDATE SKIP LOCKED
 ), appeals AS (DELETE FROM reviews.reading_appeals WHERE case_id IN (SELECT id FROM expired)),
 decisions AS (DELETE FROM reviews.reading_decisions WHERE case_id IN (SELECT id FROM expired))
 DELETE FROM reviews.reading_case_audit WHERE case_id IN (SELECT id FROM expired) AND recorded_at<now()-interval '180 days';
END $$;
REVOKE ALL ON FUNCTION reviews.prune_reading_access(integer) FROM PUBLIC;

-- The mapping reserves issued IDs after content deletion. It contains only the
-- internal and public identifiers so cursors and retained references stay valid.
CREATE TABLE IF NOT EXISTS reviews.entry_public_ids (
 entry_id text PRIMARY KEY CHECK(entry_id<>''),
 public_id text COLLATE "C" NOT NULL UNIQUE CHECK(public_id ~ '^[0-9A-Za-z]{12}$')
);
REVOKE ALL ON TABLE reviews.entry_public_ids FROM PUBLIC;
DO $$ BEGIN
 IF NOT EXISTS (SELECT FROM pg_constraint
  WHERE conrelid='reviews.entry_public_ids'::regclass AND conname='entry_public_ids_reserved_route') THEN
  ALTER TABLE reviews.entry_public_ids ADD CONSTRAINT entry_public_ids_reserved_route CHECK(public_id<>'presentation');
 END IF;
END $$;

CREATE OR REPLACE FUNCTION reviews.random_entry_public_id()
RETURNS text LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE
 alphabet constant text := '0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz';
 random_bytes bytea;
 byte_value integer;
 candidate text := '';
BEGIN
 LOOP
  random_bytes := uuid_send(gen_random_uuid());
  FOR i IN 0..15 LOOP
   -- The version and variant bytes contain fixed bits. Reject the tail of
   -- each remaining byte's range to sample the alphabet without modulo bias.
   IF i IN (6,8) THEN CONTINUE; END IF;
   byte_value := get_byte(random_bytes,i);
   IF byte_value>=248 THEN CONTINUE; END IF;
   candidate := candidate || substr(alphabet,byte_value%62+1,1);
   IF length(candidate)=12 THEN RETURN candidate; END IF;
  END LOOP;
 END LOOP;
END $$;

CREATE OR REPLACE FUNCTION reviews.assign_entry_public_id(entry_key text)
RETURNS void LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE candidate text;
BEGIN
 IF EXISTS(SELECT 1 FROM reviews.entry_public_ids WHERE entry_id=entry_key) THEN RETURN; END IF;
 FOR attempt IN 1..16 LOOP
  candidate := reviews.random_entry_public_id();
  -- The management route /api/v1/reviews/presentation shadows this detail path.
  IF candidate='presentation' THEN CONTINUE; END IF;
  -- An ordinary draft can carry a client-assigned legacy ID. Keep that
  -- address distinct from withdrawn entries on the shared drafts endpoint.
  IF EXISTS(SELECT 1 FROM reviews.drafts WHERE id=candidate) THEN CONTINUE; END IF;
  INSERT INTO reviews.entry_public_ids(entry_id,public_id)
  VALUES(entry_key,candidate) ON CONFLICT DO NOTHING;
  IF FOUND OR EXISTS(SELECT 1 FROM reviews.entry_public_ids WHERE entry_id=entry_key) THEN RETURN; END IF;
 END LOOP;
 RAISE EXCEPTION 'review public ID allocation exhausted' USING ERRCODE='P0001';
END $$;

CREATE OR REPLACE FUNCTION reviews.assign_new_entry_public_id()
RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 PERFORM reviews.assign_entry_public_id(NEW.id);
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION reviews.random_entry_public_id(),reviews.assign_entry_public_id(text),reviews.assign_new_entry_public_id() FROM PUBLIC;
CREATE OR REPLACE TRIGGER assign_entry_public_id AFTER INSERT ON reviews.entries
 FOR EACH ROW EXECUTE FUNCTION reviews.assign_new_entry_public_id();

DO $$
DECLARE missing_key text;
BEGIN
 FOR missing_key IN
  WITH retained_keys AS (
   SELECT key FROM reviews.entries e CROSS JOIN LATERAL
    (VALUES(e.id),(e.root_id),(e.data->>'parent_id'),(e.data#>>'{input,parent_id}')) AS refs(key)
   UNION
   SELECT key FROM reviews.history h CROSS JOIN LATERAL
    (VALUES(h.data->>'root_id'),(h.data->>'parent_id'),(h.data#>>'{input,parent_id}')) AS refs(key)
   UNION
   SELECT key FROM reviews.drafts d CROSS JOIN LATERAL
    (VALUES(d.data->>'root_id'),(d.data#>>'{input,parent_id}')) AS refs(key)
   WHERE key COLLATE "C" ~ '^[0-9a-f]{64}$'
   UNION
   SELECT id FROM reviews.discovery_history
   UNION
   SELECT substr(target,7) FROM reviews.audit a CROSS JOIN LATERAL
    (VALUES(a.audit_target),(a.data->>'Subject')) AS subjects(target) WHERE target COLLATE "C" ~ '^entry/[0-9a-f]{64}$'
   UNION
   SELECT substr(data->>'subject',7) FROM reviews.outbox WHERE (data->>'subject') COLLATE "C" ~ '^entry/[0-9a-f]{64}$'
  )
  SELECT key FROM retained_keys WHERE key<>'' AND NOT EXISTS (
   SELECT 1 FROM reviews.entry_public_ids WHERE entry_id=key
  ) ORDER BY key COLLATE "C"
 LOOP
  PERFORM reviews.assign_entry_public_id(missing_key);
 END LOOP;
END $$;
