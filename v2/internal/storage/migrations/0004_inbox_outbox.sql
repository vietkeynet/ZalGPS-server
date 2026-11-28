-- DB-04: durable device receipts, monotonic per-device sequence, bounded replay.
DO $$
BEGIN
 IF current_user <> 'zalgps_migrator' THEN
  RAISE EXCEPTION 'DB-04 requires the dedicated migrator role';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_worker') THEN
  RAISE EXCEPTION 'DB-04 requires pre-provisioned role zalgps_worker';
 END IF;
 IF EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_worker' AND (NOT rolcanlogin OR rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)) THEN
  RAISE EXCEPTION 'DB-04 requires unprivileged LOGIN role zalgps_worker';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions' AND NOT rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls) THEN
  RAISE EXCEPTION 'DB-04 requires unprivileged NOLOGIN role zalgps_functions';
 END IF;
 IF NOT pg_catalog.pg_has_role(current_user,'zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-04 requires migrator membership in zalgps_functions';
 END IF;
 IF pg_catalog.pg_has_role('zalgps_runtime','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_provisioner','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_worker','zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-04 application roles must not be members of zalgps_functions';
 END IF;
END;
$$;
ALTER TABLE zalgps_v2.devices ADD COLUMN accepted_seq bigint NOT NULL DEFAULT 0;
CREATE TABLE zalgps_v2.device_inbox(
 tenant_id text NOT NULL,
 device_id text NOT NULL,
 event_key bytea NOT NULL CHECK(octet_length(event_key)=32),
 accepted_seq bigint NOT NULL,
 payload jsonb NOT NULL,
 status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','completed','quarantined')),
 received_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
 processed_at timestamptz,
 attempts integer NOT NULL DEFAULT 0 CHECK(attempts>=0),
 next_retry_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
 PRIMARY KEY(tenant_id,device_id,event_key),
 UNIQUE(tenant_id,device_id,accepted_seq),
 FOREIGN KEY(tenant_id,device_id) REFERENCES zalgps_v2.devices(tenant_id,device_id)
);
CREATE TABLE zalgps_v2.position_outbox(
 tenant_id text NOT NULL,
 device_id text NOT NULL,
 inbox_event_id bytea NOT NULL,
 accepted_seq bigint NOT NULL,
 position_id bytea NOT NULL CHECK(octet_length(position_id)=32),
 status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','processing','completed','quarantined')),
 claimed_at timestamptz,
 lease_owner text,
 lease_generation bigint NOT NULL DEFAULT 0 CHECK(lease_generation>=0),
 lease_until timestamptz,
 attempts integer NOT NULL DEFAULT 0 CHECK(attempts>=0),
 next_retry_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
 PRIMARY KEY(tenant_id,device_id,inbox_event_id),
 FOREIGN KEY(tenant_id,device_id,inbox_event_id) REFERENCES zalgps_v2.device_inbox(tenant_id,device_id,event_key),
 FOREIGN KEY(tenant_id,device_id,position_id) REFERENCES zalgps_v2.positions(tenant_id,device_id,fingerprint)
);
CREATE INDEX device_inbox_seq_idx ON zalgps_v2.device_inbox(tenant_id,device_id,accepted_seq);
CREATE INDEX device_inbox_drain_idx ON zalgps_v2.device_inbox(tenant_id,device_id,status,next_retry_at,accepted_seq) WHERE status='pending';
CREATE INDEX position_outbox_drain_idx ON zalgps_v2.position_outbox(tenant_id,device_id,status,next_retry_at,accepted_seq) WHERE status='pending';
CREATE INDEX position_outbox_lease_idx ON zalgps_v2.position_outbox(tenant_id,device_id,lease_until,status) WHERE status='processing';
GRANT USAGE, CREATE ON SCHEMA zalgps_v2 TO zalgps_functions;
GRANT SELECT, INSERT, UPDATE ON zalgps_v2.devices, zalgps_v2.device_inbox, zalgps_v2.position_outbox TO zalgps_functions;
GRANT SELECT, INSERT ON zalgps_v2.positions TO zalgps_functions;
ALTER TABLE zalgps_v2.device_inbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.device_inbox FORCE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.position_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.position_outbox FORCE ROW LEVEL SECURITY;
CREATE POLICY device_inbox_functions_all ON zalgps_v2.device_inbox FOR ALL TO zalgps_functions USING (true) WITH CHECK (true);
CREATE POLICY device_inbox_migrator_all ON zalgps_v2.device_inbox FOR ALL TO zalgps_migrator USING (true) WITH CHECK (true);
CREATE POLICY position_outbox_functions_all ON zalgps_v2.position_outbox FOR ALL TO zalgps_functions USING (true) WITH CHECK (true);
CREATE POLICY position_outbox_migrator_all ON zalgps_v2.position_outbox FOR ALL TO zalgps_migrator USING (true) WITH CHECK (true);
CREATE FUNCTION zalgps_v2.accept_position_inbox(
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
 IF EXISTS (SELECT 1 FROM zalgps_v2.positions p WHERE p.tenant_id=v_tenant AND p.device_id=v_device AND p.fingerprint=p_fingerprint) OR EXISTS (SELECT 1 FROM zalgps_v2.device_inbox i WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND i.event_key=p_fingerprint) THEN RETURN 'duplicate'; END IF;
 IF EXISTS (SELECT 1 FROM zalgps_v2.device_inbox i WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND i.status IN ('pending','quarantined')) THEN RETURN 'backpressure'; END IF;
 SELECT count(*) INTO v_count FROM ((SELECT i.tenant_id,i.device_id,i.event_key FROM zalgps_v2.device_inbox i LEFT JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND (i.status IN ('pending','quarantined') OR o.status IN ('pending','processing','quarantined'))) UNION (SELECT o.tenant_id,o.device_id,o.inbox_event_id FROM zalgps_v2.position_outbox o WHERE o.tenant_id=v_tenant AND o.device_id=v_device AND o.status IN ('pending','processing','quarantined'))) AS outstanding;
 IF v_count >= p_backlog_cap OR (SELECT count(*) FROM ((SELECT i.tenant_id,i.device_id,i.event_key FROM zalgps_v2.device_inbox i LEFT JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE i.status IN ('pending','quarantined') OR o.status IN ('pending','processing','quarantined')) UNION (SELECT o.tenant_id,o.device_id,o.inbox_event_id FROM zalgps_v2.position_outbox o WHERE o.status IN ('pending','processing','quarantined'))) AS outstanding) >= 100000 THEN RETURN 'backpressure'; END IF;
 UPDATE zalgps_v2.devices SET accepted_seq=accepted_seq+1 WHERE tenant_id=v_tenant AND device_id=v_device RETURNING accepted_seq INTO v_seq;
 v_payload:=jsonb_build_object('fix_time',p_fix_time,'received_at',p_received_at,'latitude',p_latitude,'longitude',p_longitude,'speed_kph',p_speed_kph);
 INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES(v_tenant,v_device,p_fingerprint,v_seq,v_payload,'pending',pg_catalog.clock_timestamp(),pg_catalog.clock_timestamp());
 INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude,speed_kph) VALUES(v_tenant,v_device,p_fingerprint,p_fix_time,p_received_at,p_latitude,p_longitude,p_speed_kph) ON CONFLICT DO NOTHING;
 INSERT INTO zalgps_v2.position_outbox(tenant_id,device_id,inbox_event_id,accepted_seq,position_id,status,next_retry_at) VALUES(v_tenant,v_device,p_fingerprint,v_seq,p_fingerprint,'pending',pg_catalog.clock_timestamp());
 UPDATE zalgps_v2.device_inbox SET status='completed',processed_at=pg_catalog.clock_timestamp() WHERE tenant_id=v_tenant AND device_id=v_device AND event_key=p_fingerprint;
 RETURN 'accepted';
END;
$$;
CREATE FUNCTION zalgps_v2.enqueue_pending_position_inbox(
 p_token_hash bytea, p_fix_time timestamptz, p_received_at timestamptz, p_fingerprint bytea,
 p_latitude double precision, p_longitude double precision, p_speed_kph double precision, p_backlog_cap integer
) RETURNS text LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, zalgps_v2, pg_temp AS $$
DECLARE v_tenant text; v_device text; v_seq bigint; v_payload jsonb; v_count bigint;
BEGIN
 IF p_token_hash IS NULL OR octet_length(p_token_hash)<>32 OR p_fix_time IS NULL OR p_fix_time = 'infinity'::timestamptz OR p_fix_time = '-infinity'::timestamptz OR p_received_at IS NULL OR p_received_at = 'infinity'::timestamptz OR p_received_at = '-infinity'::timestamptz OR p_fingerprint IS NULL OR octet_length(p_fingerprint)<>32 OR p_latitude IS NULL OR p_longitude IS NULL OR p_speed_kph IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8) OR p_latitude IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8) OR p_longitude IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8) OR p_backlog_cap IS NULL OR p_backlog_cap<1 OR p_backlog_cap>1000 THEN RAISE EXCEPTION 'invalid pending position input'; END IF;
 PERFORM pg_catalog.pg_advisory_xact_lock(902314771);
 SELECT d.tenant_id,d.device_id INTO v_tenant,v_device FROM zalgps_v2.devices d WHERE d.token_hash=p_token_hash AND NOT d.revoked FOR UPDATE;
 IF NOT FOUND THEN RAISE EXCEPTION 'device authentication failed'; END IF;
 SET LOCAL synchronous_commit = on;
 IF p_latitude < -90 OR p_latitude > 90 OR p_longitude < -180 OR p_longitude > 180 OR (p_speed_kph IS NOT NULL AND (p_speed_kph < 0 OR p_speed_kph > 1000)) THEN RAISE EXCEPTION 'coordinate or speed out of range'; END IF;
 IF EXISTS (SELECT 1 FROM zalgps_v2.positions p WHERE p.tenant_id=v_tenant AND p.device_id=v_device AND p.fingerprint=p_fingerprint) OR EXISTS (SELECT 1 FROM zalgps_v2.device_inbox i WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND i.event_key=p_fingerprint) THEN RETURN 'duplicate'; END IF;
 IF EXISTS (SELECT 1 FROM zalgps_v2.device_inbox i WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND i.status IN ('pending','quarantined')) THEN RETURN 'backpressure'; END IF;
 SELECT count(*) INTO v_count FROM ((SELECT i.tenant_id,i.device_id,i.event_key FROM zalgps_v2.device_inbox i LEFT JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE i.tenant_id=v_tenant AND i.device_id=v_device AND (i.status IN ('pending','quarantined') OR o.status IN ('pending','processing','quarantined'))) UNION (SELECT o.tenant_id,o.device_id,o.inbox_event_id FROM zalgps_v2.position_outbox o WHERE o.tenant_id=v_tenant AND o.device_id=v_device AND o.status IN ('pending','processing','quarantined'))) AS outstanding;
 IF v_count>=p_backlog_cap OR (SELECT count(*) FROM ((SELECT i.tenant_id,i.device_id,i.event_key FROM zalgps_v2.device_inbox i LEFT JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE i.status IN ('pending','quarantined') OR o.status IN ('pending','processing','quarantined')) UNION (SELECT o.tenant_id,o.device_id,o.inbox_event_id FROM zalgps_v2.position_outbox o WHERE o.status IN ('pending','processing','quarantined'))) AS outstanding)>=100000 THEN RETURN 'backpressure'; END IF;
 UPDATE zalgps_v2.devices SET accepted_seq=accepted_seq+1 WHERE tenant_id=v_tenant AND device_id=v_device RETURNING accepted_seq INTO v_seq;
 v_payload:=jsonb_build_object('fix_time',p_fix_time,'received_at',p_received_at,'latitude',p_latitude,'longitude',p_longitude,'speed_kph',p_speed_kph);
 IF octet_length(v_payload::text)>1024 THEN RAISE EXCEPTION 'pending position payload exceeds limit'; END IF;
 INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES(v_tenant,v_device,p_fingerprint,v_seq,v_payload,'pending',pg_catalog.clock_timestamp(),pg_catalog.clock_timestamp());
 RETURN 'accepted';
END;
$$;
CREATE FUNCTION zalgps_v2.drain_positions(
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
 IF p_limit IS NULL OR p_limit < 1 OR p_max_attempts IS NULL OR p_max_attempts < 1 OR p_retry_delay IS NULL THEN RAISE EXCEPTION 'invalid drain arguments'; END IF;
 v_limit:=LEAST(p_limit,512); v_max_attempts:=LEAST(p_max_attempts,64);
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
   v_outcome := 'completed';
  EXCEPTION WHEN OTHERS THEN
  IF r.attempts + 1 >= v_max_attempts THEN
    UPDATE zalgps_v2.device_inbox
    SET status = 'quarantined', attempts = r.attempts + 1, next_retry_at = pg_catalog.clock_timestamp() + v_delay
    WHERE tenant_id = r.tenant_id AND device_id = r.device_id AND event_key = r.event_key;
    v_outcome := 'quarantined';
   ELSE
    UPDATE zalgps_v2.device_inbox
    SET status = 'pending', attempts = r.attempts + 1, next_retry_at = pg_catalog.clock_timestamp() + v_delay
    WHERE tenant_id = r.tenant_id AND device_id = r.device_id AND event_key = r.event_key;
    v_outcome := 'retry';
   END IF;
  END;
  out_tenant := r.tenant_id; out_device := r.device_id; out_event := r.event_key; outcome := v_outcome;
  RETURN NEXT;
 END LOOP;
END;
$$;
CREATE FUNCTION zalgps_v2.claim_outbox_batch(
 p_worker text,
 p_limit integer,
 p_lease interval,
 p_max_attempts integer
) RETURNS TABLE(
 out_tenant text,
 out_device text,
 out_event bytea,
 out_position bytea,
 out_generation bigint
)
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
DECLARE
 v_limit integer;
 v_max_attempts integer;
 v_lease interval;
 v_now timestamptz;
 r record;
BEGIN
 IF p_worker IS NULL OR octet_length(p_worker)>128 OR btrim(p_worker)='' OR p_limit IS NULL OR p_limit<1 OR p_max_attempts IS NULL OR p_max_attempts<1 OR p_lease IS NULL OR p_lease < '1 second'::interval OR p_lease > '1 hour'::interval THEN RAISE EXCEPTION 'invalid claim arguments'; END IF;
 v_limit:=LEAST(p_limit,512); v_max_attempts:=LEAST(p_max_attempts,64);
 v_lease:=LEAST(GREATEST(p_lease,'1 second'::interval),'1 hour'::interval);
 FOR r IN
  SELECT o.tenant_id, o.device_id, o.inbox_event_id, o.position_id, o.accepted_seq, o.lease_generation, o.attempts
  FROM zalgps_v2.position_outbox o
  WHERE (
    (o.status = 'pending' AND o.next_retry_at <= pg_catalog.clock_timestamp()) OR
    (o.status = 'processing' AND o.lease_until <= pg_catalog.clock_timestamp())
  )
  AND NOT EXISTS (
   SELECT 1 FROM zalgps_v2.position_outbox o2
   WHERE o2.tenant_id = o.tenant_id AND o2.device_id = o.device_id
     AND o2.status <> 'completed' AND o2.accepted_seq < o.accepted_seq
  )
 AND NOT EXISTS (
  SELECT 1 FROM zalgps_v2.device_inbox i2
  WHERE i2.tenant_id=o.tenant_id AND i2.device_id=o.device_id
    AND i2.status <> 'completed' AND i2.accepted_seq < o.accepted_seq
 )
  ORDER BY o.next_retry_at, o.tenant_id, o.device_id, o.accepted_seq
  FOR UPDATE OF o SKIP LOCKED
  LIMIT v_limit
 LOOP
  v_now := pg_catalog.clock_timestamp();
  IF r.attempts >= v_max_attempts THEN
   UPDATE zalgps_v2.position_outbox
   SET status='quarantined', lease_until=NULL, lease_owner=NULL, claimed_at=NULL, next_retry_at=v_now+'1 hour'::interval
   WHERE tenant_id=r.tenant_id AND device_id=r.device_id AND inbox_event_id=r.inbox_event_id;
   CONTINUE;
  END IF;
  UPDATE zalgps_v2.position_outbox
  SET status='processing', claimed_at=v_now, lease_owner=p_worker, lease_generation=r.lease_generation+1, lease_until=v_now+v_lease, attempts=r.attempts+1
  WHERE tenant_id=r.tenant_id AND device_id=r.device_id AND inbox_event_id=r.inbox_event_id
    AND ((status='pending' AND next_retry_at<=v_now) OR (status='processing' AND lease_until<=v_now));
  IF FOUND THEN
   out_tenant:=r.tenant_id; out_device:=r.device_id; out_event:=r.inbox_event_id;
   out_position:=r.position_id; out_generation:=r.lease_generation+1;
   RETURN NEXT;
  END IF;
 END LOOP;
END;
$$;
CREATE FUNCTION zalgps_v2.complete_outbox_event(
 p_tenant text,
 p_device text,
 p_event bytea,
 p_worker text,
 p_generation bigint
) RETURNS boolean
LANGUAGE sql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
 WITH changed AS (UPDATE zalgps_v2.position_outbox
 SET status = 'completed', lease_until = NULL, lease_owner = NULL
 WHERE tenant_id = p_tenant
   AND device_id = p_device
   AND inbox_event_id = p_event
   AND status = 'processing'
   AND lease_owner = p_worker
   AND lease_generation = p_generation
   AND lease_until > pg_catalog.clock_timestamp()
 RETURNING 1) SELECT EXISTS(SELECT 1 FROM changed)
$$;
CREATE FUNCTION zalgps_v2.retry_outbox_event(
 p_tenant text,
 p_device text,
 p_event bytea,
 p_worker text,
 p_generation bigint,
 p_delay interval
) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
DECLARE
 v_delay interval;
 v_updated boolean;
BEGIN
 IF p_delay IS NULL THEN RAISE EXCEPTION 'p_delay is required'; END IF;
 v_delay:=LEAST(GREATEST(p_delay,'0'::interval),'1 hour'::interval);
 UPDATE zalgps_v2.position_outbox
 SET status = 'pending',
     lease_until = NULL,
     lease_owner = NULL,
     next_retry_at = pg_catalog.clock_timestamp() + v_delay
 WHERE tenant_id = p_tenant
   AND device_id = p_device
   AND inbox_event_id = p_event
   AND status = 'processing'
   AND lease_owner = p_worker
   AND lease_generation = p_generation
   AND lease_until > pg_catalog.clock_timestamp()
 RETURNING true INTO v_updated;
 RETURN COALESCE(v_updated, false);
END;
$$;
CREATE FUNCTION zalgps_v2.resolve_quarantined(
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
 END IF;
 IF v_outbox_status='quarantined' AND p_new_outbox_status='pending' THEN
  UPDATE zalgps_v2.position_outbox SET status='pending', attempts=0, next_retry_at=v_next_retry_at, lease_until=NULL, lease_owner=NULL, claimed_at=NULL
  WHERE tenant_id=p_tenant AND device_id=p_device AND inbox_event_id=p_event AND status='quarantined';
 END IF;
 RETURN true;
END;
$$;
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
REVOKE ALL ON TABLE zalgps_v2.device_inbox,zalgps_v2.position_outbox FROM PUBLIC,zalgps_worker,zalgps_runtime,zalgps_provisioner;
GRANT USAGE ON SCHEMA zalgps_v2 TO zalgps_worker;
REVOKE INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER ON TABLE zalgps_v2.schema_migrations FROM PUBLIC, zalgps_worker;
GRANT SELECT ON TABLE zalgps_v2.schema_migrations TO zalgps_worker;
REVOKE CREATE ON SCHEMA zalgps_v2 FROM zalgps_functions,zalgps_worker;