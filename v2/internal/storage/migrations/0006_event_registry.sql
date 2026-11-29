-- DB-06: stable event identity registry, authoritative across positions and all inbox statuses.
-- Reserves atomically in accept_position_inbox and enqueue_pending_position_inbox.
-- Drain uses existing reservation and materializes position on expected existing registry row.
-- Seeds registry from union positions + every device_inbox status (pending/completed/quarantined).
-- Fail closed on inconsistent identity/duplicate conflict. Bounded pilot ceiling.
-- Lock ordering: global advisory lock 902314771 first, then table locks, matching writer functions.
-- No data deletion. Position FK/outbox FK to positions retained; registry FK documented as future partition cutover seam.
-- Latest-state trigger, device sequence, durable ACK, backlog, auth/revocation, worker ACL retained.
-- Registry RLS ENABLE/FORCE, narrow grants to zalgps_functions, no runtime/worker direct access.
-- Migration ownership policy, definer role boundaries. Schema gates updated preserving ALL preexisting effective ACL.
DO $$
BEGIN
 IF current_user <> 'zalgps_migrator' THEN
  RAISE EXCEPTION 'DB-06 requires the dedicated migrator role';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions' AND NOT rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls) THEN
  RAISE EXCEPTION 'DB-06 requires unprivileged NOLOGIN role zalgps_functions';
 END IF;
 IF NOT pg_catalog.pg_has_role(current_user,'zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-06 requires migrator membership in zalgps_functions';
 END IF;
 IF pg_catalog.pg_has_role('zalgps_runtime','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_provisioner','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_worker','zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-06 application roles must not be members of zalgps_functions';
 END IF;
END;
$$;

-- Bounded pilot ceiling: count every row in positions plus every device_inbox status.
-- Ceiling 200000 is arbitrary conservative engineering limit, not a benchmark.
-- Lock order: global admission lock, inbox table, positions table, matching writers/worker.
DO $$
DECLARE
 v_count bigint;
BEGIN
 PERFORM pg_catalog.set_config('lock_timeout','5s',true);
 PERFORM pg_catalog.pg_advisory_xact_lock(902314771);
 LOCK TABLE zalgps_v2.device_inbox IN SHARE ROW EXCLUSIVE MODE;
 LOCK TABLE zalgps_v2.positions IN SHARE ROW EXCLUSIVE MODE;
 SELECT count(*) INTO v_count FROM (
  SELECT 1 FROM (SELECT 1 FROM zalgps_v2.positions UNION ALL SELECT 1 FROM zalgps_v2.device_inbox) candidates LIMIT 200001
 ) bounded_union;
 IF v_count > 200000 THEN
  RAISE EXCEPTION 'DB-06 backfill aborted: union of positions and device_inbox exceeds pilot ceiling of 200000 rows; use compatible binary or restore';
 END IF;
END;
$$;

-- Event registry: authoritative identity across positions and ALL inbox statuses.
-- Key: (tenant_id, device_id, fingerprint). One row per unique event identity.
-- Columns track earliest fix_time, accepted_seq, source reservation/materialization,
-- and inbox status. Source permits all inbox states for future-safe seed compatibility.
-- Position FK retained; registry FK is a later partition cutover seam.
CREATE TABLE zalgps_v2.event_registry(
 tenant_id text NOT NULL,
 device_id text NOT NULL,
 fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32),
 first_seen timestamptz NOT NULL,
 accepted_seq bigint NOT NULL DEFAULT 0,
 source text NOT NULL DEFAULT 'reserved' CHECK(source IN ('reserved','materialized','both')),
 inbox_status text NOT NULL DEFAULT 'none' CHECK(inbox_status IN ('pending','completed','quarantined','none')),
 PRIMARY KEY(tenant_id, device_id, fingerprint),
 FOREIGN KEY(tenant_id, device_id) REFERENCES zalgps_v2.devices(tenant_id, device_id)
);
COMMENT ON TABLE zalgps_v2.event_registry IS 'Stable event identity registry. Authoritative across positions and all device_inbox statuses. Position FK retained for now; future partition cutover will reference registry.';

-- Seed registry from UNION of positions + all device_inbox rows (pending/completed/quarantined).
-- Deduplicate on (tenant_id, device_id, fingerprint). Take earliest fix_time as first_seen.
-- accepted_seq from completed inbox rows (max per identity); source/inbox_status derived.
-- Fail closed on inconsistent scoped identity: same (tenant,device,fingerprint) with
-- incompatible payload/coordinates/fix_time across positions and inbox.
DO $$
DECLARE
 v_conflicts bigint;
BEGIN
 -- Detect scoped identity conflicts: same tenant/device/fingerprint with different
 -- position payload (fix_time/received_at/lat/lon/speed). Compare positions rows
 -- against inbox payloads by joining on scoped key.
 SELECT count(*) INTO v_conflicts FROM (
  SELECT p.tenant_id,p.device_id,p.fingerprint
  FROM zalgps_v2.positions p
  JOIN zalgps_v2.device_inbox i ON i.tenant_id=p.tenant_id AND i.device_id=p.device_id AND i.event_key=p.fingerprint
  WHERE p.fix_time IS DISTINCT FROM (i.payload->>'fix_time')::timestamptz
     OR p.received_at IS DISTINCT FROM (i.payload->>'received_at')::timestamptz
     OR p.latitude IS DISTINCT FROM (i.payload->>'latitude')::double precision
     OR p.longitude IS DISTINCT FROM (i.payload->>'longitude')::double precision
     OR (p.speed_kph IS NULL AND i.payload->>'speed_kph' IS NOT NULL)
     OR (p.speed_kph IS NOT NULL AND i.payload->>'speed_kph' IS NULL)
     OR (p.speed_kph IS NOT NULL AND i.payload->>'speed_kph' IS NOT NULL AND p.speed_kph <> (i.payload->>'speed_kph')::double precision)
 ) scoped_conflicts;
 IF v_conflicts > 0 THEN
  RAISE EXCEPTION 'DB-06 seed aborted: inconsistent position/inbox payload for same scoped identity';
 END IF;
END;
$$;
-- Ensure zalgps_functions has CREATE on schema before trigger function ownership
GRANT USAGE, CREATE ON SCHEMA zalgps_v2 TO zalgps_functions;
-- Direct DBA synthetic fixture compatibility: positions inserts after migration must
-- register identity so the registry stays authoritative. Trigger is tightly constrained
-- and idempotent; SECURITY DEFINER keeps definer role boundaries; no synthetic fixture
-- breakage.
CREATE FUNCTION zalgps_v2.register_position_identity()
RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
BEGIN
 IF EXISTS(
  SELECT 1 FROM zalgps_v2.event_registry e
  JOIN zalgps_v2.device_inbox i ON i.tenant_id=e.tenant_id AND i.device_id=e.device_id AND i.event_key=e.fingerprint
  WHERE e.tenant_id=NEW.tenant_id AND e.device_id=NEW.device_id AND e.fingerprint=NEW.fingerprint
    AND i.payload ?& ARRAY['fix_time','received_at','latitude','longitude']
    AND ((i.payload->>'fix_time')::timestamptz IS DISTINCT FROM NEW.fix_time
      OR (i.payload->>'received_at')::timestamptz IS DISTINCT FROM NEW.received_at
      OR (i.payload->>'latitude')::double precision IS DISTINCT FROM NEW.latitude
      OR (i.payload->>'longitude')::double precision IS DISTINCT FROM NEW.longitude
      OR CASE WHEN i.payload ? 'speed_kph' THEN (i.payload->>'speed_kph')::double precision IS DISTINCT FROM NEW.speed_kph ELSE NEW.speed_kph IS NOT NULL END)
 ) THEN
  RAISE EXCEPTION 'position identity conflict with existing inbox payload';
 END IF;
 INSERT INTO zalgps_v2.event_registry(tenant_id,device_id,fingerprint,first_seen,accepted_seq,source,inbox_status)
 VALUES(NEW.tenant_id,NEW.device_id,NEW.fingerprint,NEW.fix_time,0,'materialized','none')
 ON CONFLICT(tenant_id,device_id,fingerprint) DO UPDATE SET source=CASE WHEN event_registry.inbox_status IN ('pending','completed','quarantined') THEN 'both' ELSE 'materialized' END;
 RETURN NEW;
END;
$$;
ALTER FUNCTION zalgps_v2.register_position_identity() OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.register_position_identity() FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
CREATE TRIGGER positions_register_identity AFTER INSERT ON zalgps_v2.positions FOR EACH ROW EXECUTE FUNCTION zalgps_v2.register_position_identity();

CREATE FUNCTION zalgps_v2.register_inbox_identity()
RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
BEGIN
 IF NEW.status IS NULL OR NEW.status NOT IN ('pending','completed','quarantined') THEN RAISE EXCEPTION 'invalid inbox status for event registry'; END IF;
 -- Missing or JSON-null fix_time falls back to received_at; malformed timestamp fails closed.
 INSERT INTO zalgps_v2.event_registry(tenant_id,device_id,fingerprint,first_seen,accepted_seq,source,inbox_status)
 VALUES(NEW.tenant_id,NEW.device_id,NEW.event_key,
        CASE WHEN pg_catalog.jsonb_typeof(NEW.payload->'fix_time')='string' THEN (NEW.payload->>'fix_time')::timestamptz ELSE NEW.received_at END,
        NEW.accepted_seq,
        CASE WHEN EXISTS(SELECT 1 FROM zalgps_v2.positions p WHERE p.tenant_id=NEW.tenant_id AND p.device_id=NEW.device_id AND p.fingerprint=NEW.event_key) THEN 'both' ELSE 'reserved' END,
        NEW.status)
 ON CONFLICT(tenant_id,device_id,fingerprint) DO UPDATE
 SET inbox_status=EXCLUDED.inbox_status,accepted_seq=EXCLUDED.accepted_seq,first_seen=LEAST(event_registry.first_seen,EXCLUDED.first_seen),
     source=CASE WHEN event_registry.source IN ('materialized','both') OR EXCLUDED.source='both' THEN 'both' ELSE 'reserved' END;
 RETURN NEW;
END;
$$;
ALTER FUNCTION zalgps_v2.register_inbox_identity() OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.register_inbox_identity() FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
CREATE TRIGGER device_inbox_register_identity AFTER INSERT ON zalgps_v2.device_inbox FOR EACH ROW EXECUTE FUNCTION zalgps_v2.register_inbox_identity();

CREATE TRIGGER device_inbox_sync_identity AFTER UPDATE OF status, accepted_seq, payload ON zalgps_v2.device_inbox FOR EACH ROW EXECUTE FUNCTION zalgps_v2.register_inbox_identity();

 -- Insert seeded registry
 INSERT INTO zalgps_v2.event_registry(tenant_id, device_id, fingerprint, first_seen, accepted_seq, source, inbox_status)
 SELECT
  e.tenant_id,
  e.device_id,
  e.fingerprint,
  min(e.fix_time) AS first_seen,
  COALESCE(max(CASE WHEN e.from_inbox THEN e.accepted_seq END), 0) AS accepted_seq,
  CASE WHEN bool_or(e.from_positions) AND bool_or(e.from_inbox) THEN 'both'
       WHEN bool_or(e.from_positions) THEN 'materialized'
       ELSE 'reserved' END AS source,
  CASE
   WHEN bool_or(e.inbox_status = 'quarantined') THEN 'quarantined'
   WHEN bool_or(e.inbox_status = 'completed') THEN 'completed'
   WHEN bool_or(e.inbox_status = 'pending') THEN 'pending'
   ELSE 'none'
  END AS inbox_status
 FROM (
  SELECT tenant_id, device_id, fingerprint, fix_time, 0::bigint AS accepted_seq, 'none'::text AS inbox_status,
         true AS from_positions, false AS from_inbox
  FROM zalgps_v2.positions
  UNION ALL
  SELECT tenant_id, device_id, event_key AS fingerprint,
         COALESCE((payload->>'fix_time')::timestamptz, received_at) AS fix_time,
         accepted_seq,
         status AS inbox_status,
         false AS from_positions, true AS from_inbox
  FROM zalgps_v2.device_inbox
 ) e
 GROUP BY e.tenant_id, e.device_id, e.fingerprint;

-- RLS on registry
REVOKE ALL PRIVILEGES ON TABLE zalgps_v2.event_registry FROM PUBLIC, zalgps_runtime, zalgps_worker, zalgps_provisioner;
GRANT USAGE, CREATE ON SCHEMA zalgps_v2 TO zalgps_functions;
GRANT SELECT, INSERT, UPDATE ON zalgps_v2.event_registry TO zalgps_functions;
ALTER TABLE zalgps_v2.event_registry ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.event_registry FORCE ROW LEVEL SECURITY;
CREATE POLICY event_registry_functions_all ON zalgps_v2.event_registry FOR ALL TO zalgps_functions USING (true) WITH CHECK (true);
CREATE POLICY event_registry_migrator_all ON zalgps_v2.event_registry FOR ALL TO zalgps_migrator USING (true) WITH CHECK (true);

-- The primary key already indexes scoped identity; no redundant index.

-- Resolve and drain acquire inbox row locks before registry access. resolve additionally
-- takes admission lock first to serialize recovery with accept/enqueue and other resolvers.
CREATE OR REPLACE FUNCTION zalgps_v2.accept_position_inbox(
 p_token_hash bytea,
 p_fix_time timestamptz,
 p_received_at timestamptz,
 p_fingerprint bytea,
 p_latitude double precision,
 p_longitude double precision,
 p_speed_kph double precision,
 p_backlog_cap integer
) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
DECLARE
 v_tenant text;
 v_device text;
 v_seq bigint;
 v_payload jsonb;
 v_count bigint;
 v_inserted boolean;
 v_registry_exists boolean;
BEGIN
 IF p_token_hash IS NULL OR octet_length(p_token_hash) <> 32 OR p_fix_time IS NULL OR p_fix_time = 'infinity'::timestamptz OR p_fix_time = '-infinity'::timestamptz OR p_received_at IS NULL OR p_received_at = 'infinity'::timestamptz OR p_received_at = '-infinity'::timestamptz OR p_fingerprint IS NULL OR octet_length(p_fingerprint) <> 32 OR p_latitude IS NULL OR p_longitude IS NULL OR p_speed_kph IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8) OR p_latitude IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8) OR p_longitude IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8) THEN
  RAISE EXCEPTION 'invalid position input';
 END IF;
 IF p_backlog_cap IS NULL OR p_backlog_cap < 1 OR p_backlog_cap > 1000 THEN RAISE EXCEPTION 'p_backlog_cap must be 1..1000'; END IF;
 IF p_latitude < -90 OR p_latitude > 90 OR p_longitude < -180 OR p_longitude > 180 OR (p_speed_kph IS NOT NULL AND (p_speed_kph < 0 OR p_speed_kph > 1000)) THEN RAISE EXCEPTION 'coordinate or speed out of range'; END IF;
 PERFORM pg_catalog.pg_advisory_xact_lock(902314771);
 SELECT d.tenant_id, d.device_id INTO v_tenant, v_device FROM zalgps_v2.devices d WHERE d.token_hash=p_token_hash AND NOT d.revoked FOR UPDATE;
 IF NOT FOUND THEN RAISE EXCEPTION 'device authentication failed'; END IF;
 SET LOCAL synchronous_commit = on;
 -- Check registry for existing identity
 SELECT EXISTS(SELECT 1 FROM zalgps_v2.event_registry WHERE tenant_id=v_tenant AND device_id=v_device AND fingerprint=p_fingerprint) INTO v_registry_exists;
 IF v_registry_exists THEN RETURN 'duplicate'; END IF;
 -- Check inbox for pending/quarantined (still needed for backpressure)
 IF EXISTS (SELECT 1 FROM zalgps_v2.device_inbox i WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND i.status IN ('pending','quarantined')) THEN RETURN 'backpressure'; END IF;
 SELECT count(*) INTO v_count FROM ((SELECT i.tenant_id,i.device_id,i.event_key FROM zalgps_v2.device_inbox i LEFT JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND (i.status IN ('pending','quarantined') OR o.status IN ('pending','processing','quarantined'))) UNION (SELECT o.tenant_id,o.device_id,o.inbox_event_id FROM zalgps_v2.position_outbox o WHERE o.tenant_id=v_tenant AND o.device_id=v_device AND o.status IN ('pending','processing','quarantined'))) AS outstanding;
 IF v_count >= p_backlog_cap OR (SELECT count(*) FROM ((SELECT i.tenant_id,i.device_id,i.event_key FROM zalgps_v2.device_inbox i LEFT JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE i.status IN ('pending','quarantined') OR o.status IN ('pending','processing','quarantined')) UNION (SELECT o.tenant_id,o.device_id,o.inbox_event_id FROM zalgps_v2.position_outbox o WHERE o.status IN ('pending','processing','quarantined'))) AS outstanding) >= 100000 THEN RETURN 'backpressure'; END IF;
 UPDATE zalgps_v2.devices SET accepted_seq=accepted_seq+1 WHERE tenant_id=v_tenant AND device_id=v_device RETURNING accepted_seq INTO v_seq;
 v_payload:=jsonb_build_object('fix_time',p_fix_time,'received_at',p_received_at,'latitude',p_latitude,'longitude',p_longitude,'speed_kph',p_speed_kph);
 -- Registry is authoritative; reject inconsistent legacy position data for identity.
 IF EXISTS(SELECT 1 FROM zalgps_v2.positions p WHERE p.tenant_id=v_tenant AND p.device_id=v_device AND p.fingerprint=p_fingerprint AND (p.fix_time<>p_fix_time OR p.received_at<>p_received_at OR p.latitude<>p_latitude OR p.longitude<>p_longitude OR p.speed_kph IS DISTINCT FROM p_speed_kph)) THEN RAISE EXCEPTION 'position identity conflict with existing data'; END IF;
 INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES(v_tenant,v_device,p_fingerprint,v_seq,v_payload,'completed',pg_catalog.clock_timestamp(),pg_catalog.clock_timestamp());
 INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude,speed_kph) VALUES(v_tenant,v_device,p_fingerprint,p_fix_time,p_received_at,p_latitude,p_longitude,p_speed_kph) ON CONFLICT DO NOTHING RETURNING true INTO v_inserted;
 IF NOT COALESCE(v_inserted,false) AND NOT EXISTS(SELECT 1 FROM zalgps_v2.positions p WHERE p.tenant_id=v_tenant AND p.device_id=v_device AND p.fingerprint=p_fingerprint) THEN RAISE EXCEPTION 'position insert conflicted without matching position'; END IF;
 -- Insert outbox pending
 INSERT INTO zalgps_v2.position_outbox(tenant_id,device_id,inbox_event_id,accepted_seq,position_id,status,next_retry_at) VALUES(v_tenant,v_device,p_fingerprint,v_seq,p_fingerprint,'pending',pg_catalog.clock_timestamp());
 RETURN 'accepted';
END;
$$;

-- Update enqueue_pending_position_inbox: reserve in registry atomically
CREATE OR REPLACE FUNCTION zalgps_v2.enqueue_pending_position_inbox(
 p_token_hash bytea, p_fix_time timestamptz, p_received_at timestamptz, p_fingerprint bytea,
 p_latitude double precision, p_longitude double precision, p_speed_kph double precision, p_backlog_cap integer
) RETURNS text LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, zalgps_v2, pg_temp AS $$
DECLARE v_tenant text; v_device text; v_seq bigint; v_payload jsonb; v_count bigint; v_registry_exists boolean;
BEGIN
 IF p_token_hash IS NULL OR octet_length(p_token_hash)<>32 OR p_fix_time IS NULL OR p_fix_time = 'infinity'::timestamptz OR p_fix_time = '-infinity'::timestamptz OR p_received_at IS NULL OR p_received_at = 'infinity'::timestamptz OR p_received_at = '-infinity'::timestamptz OR p_fingerprint IS NULL OR octet_length(p_fingerprint)<>32 OR p_latitude IS NULL OR p_longitude IS NULL OR p_speed_kph IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8) OR p_latitude IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8) OR p_longitude IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8) OR p_backlog_cap IS NULL OR p_backlog_cap<1 OR p_backlog_cap>1000 THEN RAISE EXCEPTION 'invalid pending position input'; END IF;
 PERFORM pg_catalog.pg_advisory_xact_lock(902314771);
 SELECT d.tenant_id,d.device_id INTO v_tenant,v_device FROM zalgps_v2.devices d WHERE d.token_hash=p_token_hash AND NOT d.revoked FOR UPDATE;
 IF NOT FOUND THEN RAISE EXCEPTION 'device authentication failed'; END IF;
 SET LOCAL synchronous_commit = on;
 IF p_latitude < -90 OR p_latitude > 90 OR p_longitude < -180 OR p_longitude > 180 OR (p_speed_kph IS NOT NULL AND (p_speed_kph < 0 OR p_speed_kph > 1000)) THEN RAISE EXCEPTION 'coordinate or speed out of range'; END IF;
 -- Check registry for existing identity
 SELECT EXISTS(SELECT 1 FROM zalgps_v2.event_registry WHERE tenant_id=v_tenant AND device_id=v_device AND fingerprint=p_fingerprint) INTO v_registry_exists;
 IF v_registry_exists THEN RETURN 'duplicate'; END IF;
 IF EXISTS (SELECT 1 FROM zalgps_v2.device_inbox i WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND i.status IN ('pending','quarantined')) THEN RETURN 'backpressure'; END IF;
 SELECT count(*) INTO v_count FROM ((SELECT i.tenant_id,i.device_id,i.event_key FROM zalgps_v2.device_inbox i LEFT JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND (i.status IN ('pending','quarantined') OR o.status IN ('pending','processing','quarantined'))) UNION (SELECT o.tenant_id,o.device_id,o.inbox_event_id FROM zalgps_v2.position_outbox o WHERE o.tenant_id=v_tenant AND o.device_id=v_device AND o.status IN ('pending','processing','quarantined'))) AS outstanding;
 IF v_count>=p_backlog_cap OR (SELECT count(*) FROM ((SELECT i.tenant_id,i.device_id,i.event_key FROM zalgps_v2.device_inbox i LEFT JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE i.status IN ('pending','quarantined') OR o.status IN ('pending','processing','quarantined')) UNION (SELECT o.tenant_id,o.device_id,o.inbox_event_id FROM zalgps_v2.position_outbox o WHERE o.status IN ('pending','processing','quarantined'))) AS outstanding)>=100000 THEN RETURN 'backpressure'; END IF;
 UPDATE zalgps_v2.devices SET accepted_seq=accepted_seq+1 WHERE tenant_id=v_tenant AND device_id=v_device RETURNING accepted_seq INTO v_seq;
 v_payload:=jsonb_build_object('fix_time',p_fix_time,'received_at',p_received_at,'latitude',p_latitude,'longitude',p_longitude,'speed_kph',p_speed_kph);
 IF octet_length(v_payload::text)>1024 THEN RAISE EXCEPTION 'pending position payload exceeds limit'; END IF;
 -- Insert registry entry with pending inbox status
 INSERT INTO zalgps_v2.event_registry(tenant_id, device_id, fingerprint, first_seen, accepted_seq, source, inbox_status)
 VALUES(v_tenant, v_device, p_fingerprint, p_fix_time, v_seq, 'reserved', 'pending');
 -- Insert inbox pending
 INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES(v_tenant,v_device,p_fingerprint,v_seq,v_payload,'pending',pg_catalog.clock_timestamp(),pg_catalog.clock_timestamp());
 RETURN 'accepted';
END;
$$;

-- Update drain_positions: use existing registry reservation, materialize position on expected registry row
CREATE OR REPLACE FUNCTION zalgps_v2.drain_positions(
 p_limit integer,
 p_max_attempts integer,
 p_retry_delay interval
) RETURNS TABLE(
 out_tenant text,
 out_device text,
 out_event bytea,
 outcome text
)
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
DECLARE
 v_limit integer;
 v_max_attempts integer;
 v_delay interval;
 r record;
 v_outcome text;
 v_inserted boolean;
BEGIN
 -- Inbox row locks precede registry access; SKIP LOCKED allows parallel worker batches.
 IF p_limit IS NULL OR p_limit < 1 OR p_max_attempts IS NULL OR p_max_attempts < 1 OR p_retry_delay IS NULL THEN RAISE EXCEPTION 'invalid drain arguments'; END IF;
 v_limit:=LEAST(p_limit,512);
 v_max_attempts:=LEAST(p_max_attempts,64);
 v_delay:=LEAST(GREATEST(p_retry_delay,'0'::interval),'1 hour'::interval);
 FOR r IN
  SELECT i.tenant_id, i.device_id, i.event_key, i.accepted_seq, i.payload, i.attempts
  FROM zalgps_v2.device_inbox i
  WHERE i.status = 'pending'
    AND i.next_retry_at <= pg_catalog.clock_timestamp()
    AND NOT EXISTS (
     SELECT 1 FROM zalgps_v2.device_inbox i2
     WHERE i2.tenant_id = i.tenant_id AND i2.device_id = i.device_id
       AND i2.status <> 'completed' AND i2.accepted_seq < i.accepted_seq
    )
  ORDER BY i.received_at, i.tenant_id, i.device_id, i.accepted_seq
  FOR UPDATE OF i SKIP LOCKED
  LIMIT v_limit
 LOOP
  BEGIN
   -- Verify registry entry exists and matches expected identity (tenant/device/fingerprint)
   IF NOT EXISTS (SELECT 1 FROM zalgps_v2.event_registry WHERE tenant_id=r.tenant_id AND device_id=r.device_id AND fingerprint=r.event_key) THEN
    RAISE EXCEPTION 'drain: registry entry missing for identity';
   END IF;
   INSERT INTO zalgps_v2.positions(tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph)
   VALUES(r.tenant_id, r.device_id, r.event_key,
     (r.payload->>'fix_time')::timestamptz,
     (r.payload->>'received_at')::timestamptz,
     (r.payload->>'latitude')::double precision,
     (r.payload->>'longitude')::double precision,
     (r.payload->>'speed_kph')::double precision)
   ON CONFLICT DO NOTHING
   RETURNING true INTO v_inserted;
   IF NOT COALESCE(v_inserted, false) AND NOT EXISTS (
    SELECT 1 FROM zalgps_v2.positions p
    WHERE p.tenant_id = r.tenant_id AND p.device_id = r.device_id AND p.fingerprint = r.event_key
   ) THEN
    RAISE EXCEPTION 'position insert conflicted without matching position';
   END IF;
   INSERT INTO zalgps_v2.position_outbox(tenant_id, device_id, inbox_event_id, accepted_seq, position_id, status, next_retry_at)
   VALUES(r.tenant_id, r.device_id, r.event_key, r.accepted_seq, r.event_key, 'pending', pg_catalog.clock_timestamp())
   ON CONFLICT (tenant_id, device_id, inbox_event_id) DO NOTHING;
   UPDATE zalgps_v2.device_inbox
   SET status = 'completed', processed_at = pg_catalog.clock_timestamp()
   WHERE tenant_id = r.tenant_id AND device_id = r.device_id AND event_key = r.event_key;
   -- Update registry: inbox_status to completed, source to both, accepted_seq already set
   UPDATE zalgps_v2.event_registry
   SET inbox_status = 'completed', source = 'both'
   WHERE tenant_id = r.tenant_id AND device_id = r.device_id AND fingerprint = r.event_key;
   v_outcome := 'completed';
  EXCEPTION WHEN OTHERS THEN
  IF r.attempts + 1 >= v_max_attempts THEN
    UPDATE zalgps_v2.device_inbox
    SET status = 'quarantined', attempts = r.attempts + 1, next_retry_at = pg_catalog.clock_timestamp() + v_delay
    WHERE tenant_id = r.tenant_id AND device_id = r.device_id AND event_key = r.event_key;
    UPDATE zalgps_v2.event_registry
    SET inbox_status = 'quarantined'
    WHERE tenant_id = r.tenant_id AND device_id = r.device_id AND fingerprint = r.event_key;
    v_outcome := 'quarantined';
   ELSE
    UPDATE zalgps_v2.device_inbox
    SET status = 'pending', attempts = r.attempts + 1, next_retry_at = pg_catalog.clock_timestamp() + v_delay
    WHERE tenant_id = r.tenant_id AND device_id = r.device_id AND event_key = r.event_key;
    -- registry inbox_status stays 'pending' on retry
    v_outcome := 'retry';
   END IF;
  END;
  out_tenant := r.tenant_id; out_device := r.device_id; out_event := r.event_key; outcome := v_outcome;
  RETURN NEXT;
 END LOOP;
END;
$$;

-- Update resolve_quarantined to sync registry inbox_status
CREATE OR REPLACE FUNCTION zalgps_v2.resolve_quarantined(
 p_tenant text,
 p_device text,
 p_event bytea,
 p_new_inbox_status text,
 p_new_outbox_status text,
 p_new_next_retry_at timestamptz DEFAULT NULL
) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
DECLARE
 v_next_retry_at timestamptz;
 v_inbox_status text;
 v_outbox_status text;
 v_inbox_exists boolean;
 v_outbox_exists boolean;
BEGIN
 IF p_new_inbox_status IS NULL OR p_new_inbox_status NOT IN ('pending','quarantined') THEN RAISE EXCEPTION 'p_new_inbox_status must be pending or quarantined'; END IF;
 IF p_new_outbox_status IS NULL OR p_new_outbox_status NOT IN ('pending','quarantined') THEN RAISE EXCEPTION 'p_new_outbox_status must be pending or quarantined'; END IF;
 PERFORM pg_catalog.pg_advisory_xact_lock(902314771);
 v_next_retry_at := LEAST(GREATEST(COALESCE(p_new_next_retry_at, pg_catalog.clock_timestamp()), pg_catalog.clock_timestamp()), pg_catalog.clock_timestamp() + '1 hour'::interval);
 SELECT EXISTS(SELECT 1 FROM zalgps_v2.device_inbox WHERE tenant_id=p_tenant AND device_id=p_device AND event_key=p_event) INTO v_inbox_exists;
 SELECT EXISTS(SELECT 1 FROM zalgps_v2.position_outbox WHERE tenant_id=p_tenant AND device_id=p_device AND inbox_event_id=p_event) INTO v_outbox_exists;
 IF NOT v_inbox_exists AND NOT v_outbox_exists THEN RETURN false; END IF;
 IF v_inbox_exists THEN
  SELECT status INTO v_inbox_status FROM zalgps_v2.device_inbox WHERE tenant_id=p_tenant AND device_id=p_device AND event_key=p_event FOR UPDATE;
 END IF;
 IF v_outbox_exists THEN
  SELECT status INTO v_outbox_status FROM zalgps_v2.position_outbox WHERE tenant_id=p_tenant AND device_id=p_device AND inbox_event_id=p_event FOR UPDATE;
 END IF;
 IF v_inbox_status IS DISTINCT FROM 'quarantined' AND v_outbox_status IS DISTINCT FROM 'quarantined' THEN RETURN false; END IF;
 IF v_inbox_status='quarantined' AND p_new_inbox_status='pending' THEN
  UPDATE zalgps_v2.device_inbox SET status='pending', attempts=0, next_retry_at=v_next_retry_at, processed_at=NULL
  WHERE tenant_id=p_tenant AND device_id=p_device AND event_key=p_event AND status='quarantined';
  UPDATE zalgps_v2.event_registry SET inbox_status='pending' WHERE tenant_id=p_tenant AND device_id=p_device AND fingerprint=p_event;
 END IF;
 IF v_outbox_status='quarantined' AND p_new_outbox_status='pending' THEN
  UPDATE zalgps_v2.position_outbox SET status='pending', attempts=0, next_retry_at=v_next_retry_at, lease_until=NULL, lease_owner=NULL, claimed_at=NULL
  WHERE tenant_id=p_tenant AND device_id=p_device AND inbox_event_id=p_event AND status='quarantined';
 END IF;
 RETURN true;
END;
$$;

-- Function ownership and privileges
ALTER FUNCTION zalgps_v2.accept_position_inbox(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision,integer) OWNER TO zalgps_functions;
ALTER FUNCTION zalgps_v2.enqueue_pending_position_inbox(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision,integer) OWNER TO zalgps_functions;
ALTER FUNCTION zalgps_v2.drain_positions(integer,integer,interval) OWNER TO zalgps_functions;
ALTER FUNCTION zalgps_v2.claim_outbox_batch(text,integer,interval,integer) OWNER TO zalgps_functions;
ALTER FUNCTION zalgps_v2.complete_outbox_event(text,text,bytea,text,bigint) OWNER TO zalgps_functions;
ALTER FUNCTION zalgps_v2.retry_outbox_event(text,text,bytea,text,bigint,interval) OWNER TO zalgps_functions;
ALTER FUNCTION zalgps_v2.resolve_quarantined(text,text,bytea,text,text,timestamptz) OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.accept_position_inbox(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision,integer) FROM PUBLIC,zalgps_runtime,zalgps_provisioner,zalgps_worker;
REVOKE ALL ON FUNCTION zalgps_v2.enqueue_pending_position_inbox(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision,integer) FROM PUBLIC,zalgps_runtime,zalgps_provisioner,zalgps_worker;
REVOKE ALL ON FUNCTION zalgps_v2.drain_positions(integer,integer,interval) FROM PUBLIC,zalgps_runtime,zalgps_provisioner,zalgps_worker;
REVOKE ALL ON FUNCTION zalgps_v2.claim_outbox_batch(text,integer,interval,integer) FROM PUBLIC,zalgps_runtime,zalgps_provisioner,zalgps_worker;
REVOKE ALL ON FUNCTION zalgps_v2.complete_outbox_event(text,text,bytea,text,bigint) FROM PUBLIC,zalgps_runtime,zalgps_provisioner,zalgps_worker;
REVOKE ALL ON FUNCTION zalgps_v2.retry_outbox_event(text,text,bytea,text,bigint,interval) FROM PUBLIC,zalgps_runtime,zalgps_provisioner,zalgps_worker;
REVOKE ALL ON FUNCTION zalgps_v2.resolve_quarantined(text,text,bytea,text,text,timestamptz) FROM PUBLIC,zalgps_runtime,zalgps_provisioner,zalgps_worker;
REVOKE EXECUTE ON FUNCTION zalgps_v2.accept_position(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision) FROM zalgps_runtime;
GRANT EXECUTE ON FUNCTION zalgps_v2.accept_position_inbox(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision,integer),zalgps_v2.enqueue_pending_position_inbox(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision,integer) TO zalgps_runtime;
GRANT EXECUTE ON FUNCTION zalgps_v2.drain_positions(integer,integer,interval),zalgps_v2.claim_outbox_batch(text,integer,interval,integer),zalgps_v2.complete_outbox_event(text,text,bytea,text,bigint),zalgps_v2.retry_outbox_event(text,text,bytea,text,bigint,interval) TO zalgps_worker;
GRANT EXECUTE ON FUNCTION zalgps_v2.resolve_quarantined(text,text,bytea,text,text,timestamptz) TO zalgps_migrator;
REVOKE ALL ON TABLE zalgps_v2.event_registry FROM PUBLIC,zalgps_worker,zalgps_runtime,zalgps_provisioner;
REVOKE CREATE ON SCHEMA zalgps_v2 FROM zalgps_functions,zalgps_worker;
