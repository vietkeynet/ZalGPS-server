-- DB-07: bounded transactional partition cutover for positions (PostgreSQL 16).
-- Partitions positions by RANGE(fix_time) monthly UTC. PK (tenant_id,device_id,fix_time,fingerprint).
-- FK positions(tenant_id,device_id,fingerprint,fix_time) -> event_registry(tenant_id,device_id,fingerprint,canonical_fix_time).
-- OUTBOX FK drops old ref to positions; adds FK to event_registry(tenant_id,device_id,fingerprint) with position_id=fingerprint.
-- Canonical compare/set: BEFORE INSERT trigger on partitioned parent (PG>=14). Atomic upsert sets canonical_fix_time=NEW.fix_time.
-- If registry row exists with different canonical_fix_time -> exception (immutable canonical).
-- If canonical_fix_time equals NEW.fix_time -> dedup OK. Insert proceeds, FK validates canonical match.
-- Single trigger replaces register_position_identity entirely. Atomic upsert handles fixture + drain + accept paths.
-- Reserved identity (enqueue): registry row with canonical_fix_time=p_fix_time. Drain materializes same fix_time; FK validates.
-- Accept: registry check exists -> reject duplicate. Else insert inbox+positions+outbox; positions insert triggers canonical set.
-- Default partition for outside observed range. Ceiling: 200k combined rows + 120 months observed range (fail closed).
-- Lock timeout 5s. Advisory lock 902314771. LOCK device_inbox SHARE ROW EXCLUSIVE, then positions, then position_outbox SHARE ROW EXCLUSIVE.
-- Advisory lock semantics: pg_advisory_xact_lock inside the DO block is transaction-scoped and persists until the
-- enclosing Migrate() transaction commits, NOT until the DO block ends (transaction-level advisory locks are held to
-- transaction end per PostgreSQL docs). Migrate() wraps the whole migration in one outer transaction
-- (migrate.go: p.pool.BeginTx ... tx.Commit), so the advisory lock and all table locks acquired here span every
-- later statement in this file (copy, reconciliation, rename, gates). Writers using the same 902314771 lock
-- (accept/enqueue/resolve) therefore cannot interleave between our statements.
-- Quiescence: lock_timeout 5s + advisory 902314771 + LOCK device_inbox, positions, position_outbox SHARE ROW EXCLUSIVE at top, before any DDL.
-- Rename: drop old identity trigger and legacy latest-state trigger, drop old outbox FK, rename old indexes, old->positions_legacy, new->positions, recreate grants/RLS on parent AND default partition. Empty DB creates current + 12 future UTC months plus DEFAULT.

DO $$
BEGIN
 IF current_user <> 'zalgps_migrator' THEN
  RAISE EXCEPTION 'DB-07 requires the dedicated migrator role';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions' AND NOT rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls) THEN
  RAISE EXCEPTION 'DB-07 requires unprivileged NOLOGIN role zalgps_functions';
 END IF;
 IF NOT pg_catalog.pg_has_role(current_user,'zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-07 requires migrator membership in zalgps_functions';
 END IF;
 IF pg_catalog.pg_has_role('zalgps_runtime','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_provisioner','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_worker','zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-07 application roles must not be members of zalgps_functions';
 END IF;
END;
$$;

-- Acquire quiescence before any schema or registry mutation. Transaction locks remain held through Migrate() commit.
DO $$
BEGIN
 PERFORM pg_catalog.set_config('lock_timeout','5s',true);
 PERFORM pg_catalog.pg_advisory_xact_lock(902314771);
 LOCK TABLE zalgps_v2.device_inbox IN SHARE ROW EXCLUSIVE MODE;
 LOCK TABLE zalgps_v2.positions IN SHARE ROW EXCLUSIVE MODE;
 LOCK TABLE zalgps_v2.position_outbox IN SHARE ROW EXCLUSIVE MODE;
END;
$$;

-- Bounded preflight BEFORE any ALTER or data mutation: combined positions + device_inbox
-- + event_registry row ceiling and observed fix_time range ceiling. Arbitrary conservative
-- limits, not benchmarks; fail closed so operators use a compatible binary or restore.
DO $$
DECLARE
 v_count bigint;
 v_min timestamptz;
 v_max timestamptz;
BEGIN
 SELECT count(*) INTO v_count FROM (
  SELECT 1 FROM (SELECT 1 FROM zalgps_v2.positions UNION ALL SELECT 1 FROM zalgps_v2.device_inbox UNION ALL SELECT 1 FROM zalgps_v2.event_registry) candidates LIMIT 200001
 ) bounded_union;
 IF v_count > 200000 THEN
  RAISE EXCEPTION 'DB-07 partition cutover aborted: combined positions + device_inbox + event_registry exceeds ceiling of 200000 rows; use compatible binary or restore';
 END IF;
 SELECT min(fix_time), max(fix_time) INTO v_min, v_max FROM zalgps_v2.positions;
 IF v_min IS NOT NULL AND v_max - v_min > interval '120 months' THEN
  RAISE EXCEPTION 'DB-07 partition cutover aborted: observed fix_time range exceeds 120 months ceiling; use compatible binary or restore';
 END IF;
END;
$$;

-- V6 has no canonical_fix_time column yet. Validate the existing identity/payload
-- seam before DDL; scoped PKs already prevent multiple position or inbox rows.
DO $$
BEGIN
 IF EXISTS (
  SELECT 1 FROM zalgps_v2.positions p
  LEFT JOIN zalgps_v2.event_registry e ON e.tenant_id=p.tenant_id AND e.device_id=p.device_id AND e.fingerprint=p.fingerprint
  WHERE e.fingerprint IS NULL
 ) OR EXISTS (
  SELECT 1 FROM zalgps_v2.device_inbox i
  LEFT JOIN zalgps_v2.event_registry e ON e.tenant_id=i.tenant_id AND e.device_id=i.device_id AND e.fingerprint=i.event_key
  WHERE e.fingerprint IS NULL
 ) THEN
  RAISE EXCEPTION 'DB-07 canonical reservation aborted: missing existing identity';
 END IF;
 IF EXISTS (
  SELECT 1 FROM zalgps_v2.positions p
  JOIN zalgps_v2.device_inbox i ON i.tenant_id=p.tenant_id AND i.device_id=p.device_id AND i.event_key=p.fingerprint
  WHERE p.fix_time IS DISTINCT FROM (i.payload->>'fix_time')::timestamptz
     OR p.received_at IS DISTINCT FROM (i.payload->>'received_at')::timestamptz
     OR p.latitude IS DISTINCT FROM (i.payload->>'latitude')::double precision
     OR p.longitude IS DISTINCT FROM (i.payload->>'longitude')::double precision
     OR p.speed_kph IS DISTINCT FROM (i.payload->>'speed_kph')::double precision
 ) THEN
  RAISE EXCEPTION 'DB-07 canonical reservation aborted: inconsistent position/inbox payload';
 END IF;
END;
$$;

-- Add canonical_fix_time to event_registry (NULL for reserved, set once at materialization)
ALTER TABLE zalgps_v2.event_registry
 ADD COLUMN canonical_fix_time timestamptz;

-- Add UNIQUE constraint for canonical_fix_time matching FK from positions
-- The existing scoped primary key permits exactly one registry row per identity.
-- The extra unique index supplies the composite foreign-key target.
CREATE UNIQUE INDEX event_registry_canonical_fix_time_idx
 ON zalgps_v2.event_registry(tenant_id, device_id, fingerprint, canonical_fix_time);

-- Backfill deterministic earliest fix_time for every identity that has positions
-- (any registry source); canonical currently NULL after the preflight above.
UPDATE zalgps_v2.event_registry er
 SET canonical_fix_time = p.fix_time
 FROM (
  SELECT DISTINCT ON (tenant_id, device_id, fingerprint) tenant_id, device_id, fingerprint, fix_time
  FROM zalgps_v2.positions ORDER BY tenant_id, device_id, fingerprint, fix_time
 ) p
 WHERE er.tenant_id = p.tenant_id AND er.device_id = p.device_id AND er.fingerprint = p.fingerprint
   AND er.canonical_fix_time IS NULL;

-- Reserve canonical_fix_time for identities that exist only as inbox rows (any status,
-- including pending/quarantined) with a valid string payload fix_time, so later
-- materialization validates against the reserved value. Fail closed if inbox rows for
-- one identity carry differing valid fix_time values (ambiguous reservation).
UPDATE zalgps_v2.event_registry er
SET canonical_fix_time = iv.fix_time
FROM (
 SELECT DISTINCT ON (tenant_id, device_id, event_key)
   tenant_id, device_id, event_key, (payload->>'fix_time')::timestamptz AS fix_time
 FROM zalgps_v2.device_inbox
 WHERE pg_catalog.jsonb_typeof(payload->'fix_time')='string'
 ORDER BY tenant_id, device_id, event_key, (payload->>'fix_time')::timestamptz
) iv
WHERE er.tenant_id = iv.tenant_id AND er.device_id = iv.device_id AND er.fingerprint = iv.event_key
  AND er.canonical_fix_time IS NULL;

-- For reserved-only rows with no valid inbox payload, canonical_fix_time remains NULL

-- Create partitioned positions table (parent)
CREATE TABLE zalgps_v2.positions_partitioned(
 tenant_id text NOT NULL,
 device_id text NOT NULL,
 fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32),
 fix_time timestamptz NOT NULL,
 received_at timestamptz NOT NULL,
 latitude double precision NOT NULL CHECK(latitude BETWEEN -90 AND 90),
 longitude double precision NOT NULL CHECK(longitude BETWEEN -180 AND 180),
 speed_kph double precision CHECK(speed_kph BETWEEN 0 AND 1000),
 PRIMARY KEY(tenant_id, device_id, fix_time, fingerprint),
 FOREIGN KEY(tenant_id, device_id) REFERENCES zalgps_v2.devices(tenant_id, device_id),
 FOREIGN KEY(tenant_id, device_id, fingerprint, fix_time)
  REFERENCES zalgps_v2.event_registry(tenant_id, device_id, fingerprint, canonical_fix_time)
) PARTITION BY RANGE(fix_time);

-- Geography point and GiST index on parent (children inherit) -- column must stay 'location' for API compatibility (0003).
ALTER TABLE zalgps_v2.positions_partitioned
 ADD COLUMN location public.geography(Point,4326)
  GENERATED ALWAYS AS (
   public.ST_SetSRID(public.ST_MakePoint(longitude, latitude), 4326)::public.geography
 ) STORED;
CREATE INDEX positions_partitioned_location_gist ON zalgps_v2.positions_partitioned USING gist(location);
-- Latest-state index on parent (children inherit)
CREATE INDEX positions_partitioned_latest_idx
 ON zalgps_v2.positions_partitioned(tenant_id, device_id, fix_time DESC, fingerprint DESC);

-- BEFORE INSERT trigger on partitioned parent (PG>=14 supports BEFORE on parent; PG 16 target)
-- Replaces register_position_identity entirely. Atomic upsert handles fixture + drain + accept paths.
CREATE FUNCTION zalgps_v2.positions_canonical_fix_time_trigger()
RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
DECLARE
 v_canonical timestamptz;
BEGIN
 -- Payload consistency (carried over from DB-06 register_position_identity): reject a
 -- position insert conflicting with an existing inbox payload for the same scoped
 -- identity, including speed_kph presence semantics. Fail closed before the upsert.
 IF EXISTS(
  SELECT 1 FROM zalgps_v2.device_inbox i
  WHERE i.tenant_id=NEW.tenant_id AND i.device_id=NEW.device_id AND i.event_key=NEW.fingerprint
    AND i.payload ?& ARRAY['fix_time','received_at','latitude','longitude']
    AND ((i.payload->>'fix_time')::timestamptz IS DISTINCT FROM NEW.fix_time
      OR (i.payload->>'received_at')::timestamptz IS DISTINCT FROM NEW.received_at
      OR (i.payload->>'latitude')::double precision IS DISTINCT FROM NEW.latitude
      OR (i.payload->>'longitude')::double precision IS DISTINCT FROM NEW.longitude
      OR CASE WHEN i.payload ? 'speed_kph' THEN (i.payload->>'speed_kph')::double precision IS DISTINCT FROM NEW.speed_kph ELSE NEW.speed_kph IS NOT NULL END)
 ) THEN
  RAISE EXCEPTION 'position identity conflict with existing inbox payload';
 END IF;
 -- Upsert registry row atomically setting canonical_fix_time = NEW.fix_time for this fingerprint
 -- If registry row exists with different canonical_fix_time -> exception (immutable canonical)
 -- If canonical_fix_time equals NEW.fix_time -> dedup OK
 -- Insert proceeds, FK validates canonical match
 INSERT INTO zalgps_v2.event_registry(tenant_id, device_id, fingerprint, first_seen, canonical_fix_time, accepted_seq, source, inbox_status)
 VALUES(NEW.tenant_id, NEW.device_id, NEW.fingerprint, NEW.fix_time, NEW.fix_time, 0, 'materialized', 'none')
 ON CONFLICT(tenant_id, device_id, fingerprint) DO UPDATE SET
  canonical_fix_time = COALESCE(event_registry.canonical_fix_time, EXCLUDED.canonical_fix_time),
  source = CASE WHEN event_registry.inbox_status IN ('pending','completed','quarantined') THEN 'both' ELSE 'materialized' END
 WHERE event_registry.canonical_fix_time IS NULL OR event_registry.canonical_fix_time = EXCLUDED.canonical_fix_time
 RETURNING canonical_fix_time INTO v_canonical;

 IF v_canonical IS NULL THEN
  RAISE EXCEPTION 'immutable canonical_fix_time violation: fingerprint already materialized at different fix_time';
 END IF;

 RETURN NEW;
END;
$$;
GRANT CREATE ON SCHEMA zalgps_v2 TO zalgps_functions;
ALTER FUNCTION zalgps_v2.positions_canonical_fix_time_trigger() OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.positions_canonical_fix_time_trigger() FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;

-- Create BEFORE INSERT trigger on partitioned parent table
CREATE TRIGGER positions_canonical_fix_time_trigger
 BEFORE INSERT ON zalgps_v2.positions_partitioned
 FOR EACH ROW EXECUTE FUNCTION zalgps_v2.positions_canonical_fix_time_trigger();


-- Now create monthly partitions.
-- Ceilings (combined 200k rows, observed range 120 months) are enforced in the top
-- preflight before any ALTER/UPDATE; the bounded loop guard below is defense in depth.
DO $$
DECLARE
 v_min timestamptz;
 v_max timestamptz;
 v_month_start timestamptz;
 v_month_end timestamptz;
 v_count bigint;
 v_partition_name text;
BEGIN
 DROP TRIGGER IF EXISTS positions_register_identity ON zalgps_v2.positions;
 DROP TRIGGER IF EXISTS device_inbox_register_identity ON zalgps_v2.device_inbox;
 DROP TRIGGER IF EXISTS device_inbox_sync_identity ON zalgps_v2.device_inbox;
 DROP FUNCTION IF EXISTS zalgps_v2.register_position_identity();

 -- Determine observed fix_time range from legacy positions (ceiling preflighted at top).
 SELECT min(fix_time), max(fix_time) INTO v_min, v_max FROM zalgps_v2.positions;

 -- Empty DB: current + next 12 UTC monthly partitions (13 bounded) so writers do not all
 -- land in DEFAULT. Non-empty DB: observed min..max monthly partitions.
 IF v_min IS NULL THEN
  v_month_start := date_trunc('month', pg_catalog.now(), 'UTC');
 ELSE
  v_month_start := date_trunc('month', v_min, 'UTC');
 END IF;
 v_count := 0;
 WHILE (v_min IS NULL AND v_count < 13) OR (v_min IS NOT NULL AND v_month_start <= v_max) LOOP
  v_count := v_count + 1;
  IF v_count > 120 THEN RAISE EXCEPTION 'DB-07 observed range exceeds 120 monthly partitions'; END IF;
  v_month_end := ((v_month_start AT TIME ZONE 'UTC') + interval '1 month') AT TIME ZONE 'UTC';
  v_partition_name := 'positions_' || to_char(v_month_start AT TIME ZONE 'UTC', 'YYYY_MM');
  EXECUTE format('CREATE TABLE zalgps_v2.%I PARTITION OF zalgps_v2.positions_partitioned FOR VALUES FROM (%L) TO (%L)', v_partition_name, v_month_start, v_month_end);
  -- RLS/policies/grants on each child partition (explicit, though inherited from parent)
  EXECUTE format('ALTER TABLE zalgps_v2.%I ENABLE ROW LEVEL SECURITY', v_partition_name);
  EXECUTE format('ALTER TABLE zalgps_v2.%I FORCE ROW LEVEL SECURITY', v_partition_name);
  EXECUTE format('CREATE POLICY %I ON zalgps_v2.%I FOR ALL TO zalgps_functions USING (true) WITH CHECK (true)', v_partition_name || '_functions_all', v_partition_name);
  EXECUTE format('CREATE POLICY %I ON zalgps_v2.%I FOR ALL TO zalgps_migrator USING (true) WITH CHECK (true)', v_partition_name || '_migrator_all', v_partition_name);
  EXECUTE format('GRANT SELECT, INSERT ON zalgps_v2.%I TO zalgps_functions', v_partition_name);
  EXECUTE format('REVOKE ALL ON zalgps_v2.%I FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner', v_partition_name);
  v_month_start := v_month_end;
 END LOOP;

 -- Default partition for outside observed range
 CREATE TABLE zalgps_v2.positions_default PARTITION OF zalgps_v2.positions_partitioned DEFAULT;
 ALTER TABLE zalgps_v2.positions_default ENABLE ROW LEVEL SECURITY;
 ALTER TABLE zalgps_v2.positions_default FORCE ROW LEVEL SECURITY;
 CREATE POLICY positions_default_functions_all ON zalgps_v2.positions_default FOR ALL TO zalgps_functions USING (true) WITH CHECK (true);
 CREATE POLICY positions_default_migrator_all ON zalgps_v2.positions_default FOR ALL TO zalgps_migrator USING (true) WITH CHECK (true);
 GRANT SELECT, INSERT ON zalgps_v2.positions_default TO zalgps_functions;
 REVOKE ALL ON zalgps_v2.positions_default FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
END;
$$;

-- Copy data from legacy positions to partitioned table (INSERT ... SELECT, no ON CONFLICT)
INSERT INTO zalgps_v2.positions_partitioned(tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph)
SELECT tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph
FROM zalgps_v2.positions;

-- Reconciliation: set-based full row set comparison between legacy and partitioned
-- tables (symmetric EXCEPT ALL over the identity/payload columns). Fail closed with
-- counts only; no row values leaked into error messages.
DO $$
DECLARE
 v_legacy_only bigint;
 v_new_only bigint;
BEGIN
 SELECT count(*) INTO v_legacy_only FROM (
  SELECT tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph FROM zalgps_v2.positions
  EXCEPT ALL
  SELECT tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph FROM zalgps_v2.positions_partitioned
 ) legacy_only;
 SELECT count(*) INTO v_new_only FROM (
  SELECT tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph FROM zalgps_v2.positions_partitioned
  EXCEPT ALL
  SELECT tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph FROM zalgps_v2.positions
 ) new_only;
 IF v_legacy_only > 0 OR v_new_only > 0 THEN
  RAISE EXCEPTION 'DB-07 reconciliation failed: row set mismatch (legacy_only=%, new_only=%)', v_legacy_only, v_new_only;
 END IF;
END;
$$;

-- Reconcile latest_state as a set against the independently computed latest partitioned
-- row for every device: symmetric EXCEPT ALL over full row sets; orphan detection via
-- explicit EXISTS below. Fail closed with counts only; no row values leaked.
DO $$
DECLARE
 v_missing bigint;
 v_unexpected bigint;
BEGIN
 SELECT count(*) INTO v_missing FROM (
  SELECT tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph FROM (
   SELECT DISTINCT ON (tenant_id, device_id) tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph
   FROM zalgps_v2.positions_partitioned
   ORDER BY tenant_id, device_id, fix_time DESC, fingerprint DESC
  ) expected
  EXCEPT ALL
  SELECT tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph FROM zalgps_v2.latest_state
 ) missing;
 SELECT count(*) INTO v_unexpected FROM (
  SELECT tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph FROM zalgps_v2.latest_state
  EXCEPT ALL
  SELECT tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph FROM (
   SELECT DISTINCT ON (tenant_id, device_id) tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph
   FROM zalgps_v2.positions_partitioned
   ORDER BY tenant_id, device_id, fix_time DESC, fingerprint DESC
  ) expected
 ) unexpected;
 IF v_missing > 0 OR v_unexpected > 0 THEN
  RAISE EXCEPTION 'DB-07 latest_state reconciliation failed: missing=%, unexpected=% rows', v_missing, v_unexpected;
 END IF;
 -- Detect any unexpected latest_state rows not belonging to a device.
 IF EXISTS(SELECT 1 FROM zalgps_v2.latest_state ls LEFT JOIN zalgps_v2.devices d USING (tenant_id,device_id) WHERE d.tenant_id IS NULL) THEN
  RAISE EXCEPTION 'DB-07 latest_state contains row without matching device';
 END IF;
END;
$$;

-- Drop old triggers on legacy positions
DROP TRIGGER IF EXISTS positions_register_identity ON zalgps_v2.positions;
DROP TRIGGER IF EXISTS positions_latest_state_update ON zalgps_v2.positions;

-- Drop old outbox FK to positions (illegal FK-to-partitioned pre-PG18).
-- Constraint name verified against 0004: three-column FK defaults to this name.
ALTER TABLE zalgps_v2.position_outbox
 DROP CONSTRAINT IF EXISTS position_outbox_tenant_id_device_id_position_id_fkey;

-- Fail closed if any outbox foreign key still targets positions before it is renamed.
DO $$
DECLARE v_fk_count bigint;
BEGIN
 SELECT count(*) INTO v_fk_count
 FROM pg_catalog.pg_constraint c
 JOIN pg_catalog.pg_class src ON src.oid = c.conrelid
 JOIN pg_catalog.pg_class tgt ON tgt.oid = c.confrelid
 JOIN pg_catalog.pg_namespace sn ON sn.oid = src.relnamespace
 JOIN pg_catalog.pg_namespace tn ON tn.oid = tgt.relnamespace
 WHERE c.contype='f' AND sn.nspname='zalgps_v2' AND src.relname='position_outbox'
   AND tn.nspname='zalgps_v2' AND tgt.relname='positions';
 IF v_fk_count > 0 THEN
  RAISE EXCEPTION 'DB-07 gate failed: position_outbox still has FK referencing positions before rename';
 END IF;
END;
$$;

-- Rename old indexes
ALTER INDEX IF EXISTS zalgps_v2.positions_latest_idx RENAME TO positions_legacy_latest_idx;

-- Rename tables: old -> positions_legacy, new -> positions
ALTER TABLE zalgps_v2.positions RENAME TO positions_legacy;
ALTER TABLE zalgps_v2.positions_partitioned RENAME TO positions;

-- Recreate RLS, policies, grants on NEW parent table (positions)
ALTER TABLE zalgps_v2.positions ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.positions FORCE ROW LEVEL SECURITY;
CREATE POLICY positions_functions_all ON zalgps_v2.positions FOR ALL TO zalgps_functions USING (true) WITH CHECK (true);
CREATE POLICY positions_migrator_all ON zalgps_v2.positions FOR ALL TO zalgps_migrator USING (true) WITH CHECK (true);
GRANT SELECT, INSERT ON zalgps_v2.positions TO zalgps_functions;
REVOKE ALL ON zalgps_v2.positions FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;

-- Install the projection trigger after reconciling copied rows, before admitting writers.
CREATE TRIGGER positions_latest_state_update AFTER INSERT ON zalgps_v2.positions
 FOR EACH ROW EXECUTE FUNCTION zalgps_v2.update_latest_state_trigger();

-- Verify RLS FORCE on parent and default partition (children inherit, but explicit for children if needed)
DO $$
DECLARE
 v_child text;
BEGIN
 FOR v_child IN
  SELECT tablename FROM pg_catalog.pg_tables
  WHERE schemaname = 'zalgps_v2' AND tablename LIKE 'positions_%'
 LOOP
  EXECUTE format('ALTER TABLE zalgps_v2.%I ENABLE ROW LEVEL SECURITY', v_child);
  EXECUTE format('ALTER TABLE zalgps_v2.%I FORCE ROW LEVEL SECURITY', v_child);
 END LOOP;
END;
$$;

-- Legacy positions_legacy: REVOKE all from PUBLIC/runtime/worker/provisioner
REVOKE ALL ON TABLE zalgps_v2.positions_legacy FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner,zalgps_functions;
GRANT SELECT ON TABLE zalgps_v2.positions_legacy TO zalgps_migrator;
ALTER TABLE zalgps_v2.positions_legacy ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.positions_legacy FORCE ROW LEVEL SECURITY;
DROP POLICY positions_functions_select ON zalgps_v2.positions_legacy;
DROP POLICY positions_functions_insert ON zalgps_v2.positions_legacy;
DROP POLICY positions_migrator_all ON zalgps_v2.positions_legacy;

CREATE POLICY positions_legacy_migrator_select
ON zalgps_v2.positions_legacy
FOR SELECT TO zalgps_migrator
USING (true);

-- No triggers on legacy

-- Add new OUTBOX FK: (tenant_id,device_id,position_id) -> event_registry(tenant_id,device_id,fingerprint)
-- position_id = fingerprint, registry PK is (tenant_id,device_id,fingerprint)
ALTER TABLE zalgps_v2.position_outbox
 ADD CONSTRAINT position_outbox_registry_fkey
 FOREIGN KEY(tenant_id, device_id, position_id)
 REFERENCES zalgps_v2.event_registry(tenant_id, device_id, fingerprint);

-- Update accept_position_inbox: registry check exists -> reject duplicate
-- Note: The function already checks registry in DB-06; we keep the logic but ensure it works with canonical_fix_time
-- The existing accept_position_inbox checks: SELECT EXISTS(SELECT 1 FROM zalgps_v2.event_registry WHERE tenant_id=v_tenant AND device_id=v_device AND fingerprint=p_fingerprint)
-- This is correct - it rejects if ANY registry row exists for this identity (regardless of canonical_fix_time)
-- The positions insert will then trigger canonical_fix_time upsert and FK validation

-- Update enqueue_pending_position_inbox: reserve in registry with canonical_fix_time = p_fix_time
-- The existing function already inserts into event_registry with source='reserved', inbox_status='pending'
-- We need to also set canonical_fix_time = p_fix_time for the reserved row
-- This is handled by the function update below

-- Update drain_positions: uses existing registry reservation, materializes position on expected registry row
-- The existing function verifies registry entry exists and inserts position
-- The positions BEFORE INSERT trigger will upsert canonical_fix_time = NEW.fix_time
-- Since the reserved row has canonical_fix_time = p_fix_time (from enqueue), and drain uses same fix_time from payload,
-- the upsert will find matching canonical_fix_time and succeed (dedup OK)

-- Update resolve_quarantined: already syncs registry inbox_status

-- Update functions to handle canonical_fix_time in registry inserts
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
 -- Insert registry entry with pending inbox status AND canonical_fix_time = p_fix_time (reserved identity)
 INSERT INTO zalgps_v2.event_registry(tenant_id, device_id, fingerprint, first_seen, canonical_fix_time, accepted_seq, source, inbox_status)
 VALUES(v_tenant, v_device, p_fingerprint, p_fix_time, p_fix_time, v_seq, 'reserved', 'pending');
 -- Insert inbox pending
 INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES(v_tenant,v_device,p_fingerprint,v_seq,v_payload,'pending',pg_catalog.clock_timestamp(),pg_catalog.clock_timestamp());
 RETURN 'accepted';
END;
$$;

-- Register_inbox_identity trigger function also needs update to set canonical_fix_time on reserved insert
CREATE OR REPLACE FUNCTION zalgps_v2.register_inbox_identity()
RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
BEGIN
 IF NEW.status IS NULL OR NEW.status NOT IN ('pending','completed','quarantined') THEN RAISE EXCEPTION 'invalid inbox status for event registry'; END IF;
 -- Missing or JSON-null fix_time falls back to received_at; malformed timestamp fails closed.
 INSERT INTO zalgps_v2.event_registry(tenant_id, device_id, fingerprint, first_seen, canonical_fix_time, accepted_seq, source, inbox_status)
 VALUES(NEW.tenant_id, NEW.device_id, NEW.event_key,
        CASE WHEN pg_catalog.jsonb_typeof(NEW.payload->'fix_time')='string' THEN (NEW.payload->>'fix_time')::timestamptz ELSE NEW.received_at END,
        CASE WHEN pg_catalog.jsonb_typeof(NEW.payload->'fix_time')='string' THEN (NEW.payload->>'fix_time')::timestamptz ELSE NULL END,
        NEW.accepted_seq,
        CASE WHEN EXISTS(SELECT 1 FROM zalgps_v2.positions p WHERE p.tenant_id=NEW.tenant_id AND p.device_id=NEW.device_id AND p.fingerprint=NEW.event_key) THEN 'both' ELSE 'reserved' END,
        NEW.status)
 ON CONFLICT(tenant_id,device_id,fingerprint) DO UPDATE
 SET inbox_status=EXCLUDED.inbox_status,accepted_seq=EXCLUDED.accepted_seq,first_seen=LEAST(event_registry.first_seen,EXCLUDED.first_seen),
     canonical_fix_time=COALESCE(event_registry.canonical_fix_time, EXCLUDED.canonical_fix_time),
     source=CASE WHEN event_registry.source IN ('materialized','both') OR EXCLUDED.source='both' THEN 'both' ELSE 'reserved' END
 WHERE event_registry.canonical_fix_time IS NULL OR EXCLUDED.canonical_fix_time IS NULL OR event_registry.canonical_fix_time = EXCLUDED.canonical_fix_time;
 IF NOT FOUND THEN
  RAISE EXCEPTION 'canonical fix_time conflict for reserved identity';
 END IF;
 RETURN NEW;
END;
$$;
ALTER FUNCTION zalgps_v2.register_inbox_identity() OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.register_inbox_identity() FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
CREATE TRIGGER device_inbox_register_identity AFTER INSERT ON zalgps_v2.device_inbox FOR EACH ROW EXECUTE FUNCTION zalgps_v2.register_inbox_identity();
CREATE TRIGGER device_inbox_sync_identity AFTER UPDATE OF status, accepted_seq, payload ON zalgps_v2.device_inbox FOR EACH ROW EXECUTE FUNCTION zalgps_v2.register_inbox_identity();

-- Function ownership and privileges
ALTER FUNCTION zalgps_v2.enqueue_pending_position_inbox(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision,integer) OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.enqueue_pending_position_inbox(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision,integer) FROM PUBLIC,zalgps_runtime,zalgps_provisioner,zalgps_worker;
GRANT EXECUTE ON FUNCTION zalgps_v2.enqueue_pending_position_inbox(bytea,timestamptz,timestamptz,bytea,double precision,double precision,double precision,integer) TO zalgps_runtime;

-- Recreate grants for positions_canonical_fix_time_trigger
GRANT EXECUTE ON FUNCTION zalgps_v2.positions_canonical_fix_time_trigger() TO zalgps_functions;
REVOKE CREATE ON SCHEMA zalgps_v2 FROM zalgps_functions;

-- Final verification gates: ACL/trigger checks
DO $$
DECLARE
 v_rls_parent boolean;
 v_force_parent boolean;
 v_rls_default boolean;
 v_force_default boolean;
 v_child oid;
 v_trigger_exists boolean;
BEGIN
 -- Parent RLS
 SELECT relrowsecurity, relforcerowsecurity INTO v_rls_parent, v_force_parent
 FROM pg_catalog.pg_class WHERE oid = 'zalgps_v2.positions'::regclass;
 IF NOT v_rls_parent OR NOT v_force_parent THEN
  RAISE EXCEPTION 'DB-07 gate failed: parent positions RLS not ENABLE/FORCE';
 END IF;

 -- Default partition RLS
 SELECT relrowsecurity, relforcerowsecurity INTO v_rls_default, v_force_default
 FROM pg_catalog.pg_class WHERE oid = 'zalgps_v2.positions_default'::regclass;
 IF NOT v_rls_default OR NOT v_force_default THEN
  RAISE EXCEPTION 'DB-07 gate failed: default partition positions_default RLS not ENABLE/FORCE';
 END IF;

 -- Trigger exists on parent
 SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger t
   JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
   WHERE c.oid = 'zalgps_v2.positions'::regclass
     AND t.tgname = 'positions_canonical_fix_time_trigger') INTO v_trigger_exists;
 IF NOT v_trigger_exists THEN
  RAISE EXCEPTION 'DB-07 gate failed: positions_canonical_fix_time_trigger not on parent';
 END IF;

 -- Legacy positions_legacy has no triggers
 IF EXISTS(SELECT 1 FROM pg_catalog.pg_trigger t
   JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
   WHERE c.oid = 'zalgps_v2.positions_legacy'::regclass AND NOT t.tgisinternal) THEN
  RAISE EXCEPTION 'DB-07 gate failed: legacy positions_legacy has triggers';
 END IF;

 -- Legacy positions_legacy RLS ENABLE/FORCE
 SELECT relrowsecurity, relforcerowsecurity INTO v_rls_parent, v_force_parent
 FROM pg_catalog.pg_class WHERE oid = 'zalgps_v2.positions_legacy'::regclass;
 IF NOT v_rls_parent OR NOT v_force_parent THEN
  RAISE EXCEPTION 'DB-07 gate failed: legacy positions_legacy RLS not ENABLE/FORCE';
 END IF;

 -- Latest-state trigger on parent
 SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger t
   JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
   WHERE c.oid = 'zalgps_v2.positions'::regclass
     AND t.tgname = 'positions_latest_state_update') INTO v_trigger_exists;
 IF NOT v_trigger_exists THEN
  RAISE EXCEPTION 'DB-07 gate failed: positions_latest_state_update not on parent';
 END IF;

 -- PostGIS geography location + GiST on parent
 IF NOT EXISTS(SELECT 1 FROM pg_catalog.pg_attribute a WHERE a.attrelid='zalgps_v2.positions'::regclass AND a.attname='location') THEN
  RAISE EXCEPTION 'DB-07 gate failed: location column not on parent';
 END IF;
 IF NOT EXISTS(SELECT 1 FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class c ON c.oid=i.indexrelid
   WHERE i.indrelid='zalgps_v2.positions'::regclass AND i.indisvalid AND c.relname='positions_partitioned_location_gist') THEN
  RAISE EXCEPTION 'DB-07 gate failed: GiST index on location not on parent';
 END IF;

 -- Outbox FK points to event_registry
 IF NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint
   WHERE conrelid = 'zalgps_v2.position_outbox'::regclass
     AND contype = 'f'
     AND conname = 'position_outbox_registry_fkey') THEN
  RAISE EXCEPTION 'DB-07 gate failed: position_outbox_registry_fkey not on outbox';
 END IF;

 -- Old outbox FK to positions dropped
 IF EXISTS(SELECT 1 FROM pg_catalog.pg_constraint
   WHERE conrelid = 'zalgps_v2.position_outbox'::regclass
     AND contype = 'f'
     AND conname = 'position_outbox_tenant_id_device_id_position_id_fkey') THEN
  RAISE EXCEPTION 'DB-07 gate failed: old outbox FK to positions still exists';
 END IF;

 -- Event registry has canonical_fix_time column
 IF NOT EXISTS(SELECT 1 FROM pg_catalog.pg_attribute
   WHERE attrelid = 'zalgps_v2.event_registry'::regclass AND attname = 'canonical_fix_time') THEN
  RAISE EXCEPTION 'DB-07 gate failed: canonical_fix_time not on event_registry';
 END IF;

 -- Event registry unique index on canonical_fix_time
 IF NOT EXISTS(SELECT 1 FROM pg_catalog.pg_index i
   JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid
   WHERE c.relname = 'event_registry_canonical_fix_time_idx') THEN
  RAISE EXCEPTION 'DB-07 gate failed: event_registry_canonical_fix_time_idx not exists';
 END IF;

 -- materialized/both must have non-null canonical_fix_time after cutover; reserved may stay NULL by design
 IF EXISTS(SELECT 1 FROM zalgps_v2.event_registry WHERE source IN ('materialized','both') AND canonical_fix_time IS NULL) THEN
  RAISE EXCEPTION 'DB-07 gate failed: materialized/both registry rows with NULL canonical_fix_time';
 END IF;

 -- Composite positions->event_registry FK exists
 IF NOT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint c
  WHERE c.conrelid='zalgps_v2.positions'::regclass AND c.contype='f'
    AND c.confrelid='zalgps_v2.event_registry'::regclass
    AND pg_catalog.pg_get_constraintdef(c.oid) LIKE '%(tenant_id, device_id, fingerprint, fix_time)%') THEN
  RAISE EXCEPTION 'DB-07 gate failed: composite positions->event_registry FK missing';
 END IF;

 -- Runtime/worker have no effective table or column access to positions/children.
 IF pg_catalog.has_table_privilege('zalgps_runtime', 'zalgps_v2.positions', 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_any_column_privilege('zalgps_runtime', 'zalgps_v2.positions', 'SELECT,INSERT,UPDATE,REFERENCES')
    OR pg_catalog.has_table_privilege('zalgps_worker', 'zalgps_v2.positions', 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_any_column_privilege('zalgps_worker', 'zalgps_v2.positions', 'SELECT,INSERT,UPDATE,REFERENCES') THEN
  RAISE EXCEPTION 'DB-07 gate failed: runtime/worker has privileges on positions';
 END IF;

 -- zalgps_functions has SELECT/INSERT only on positions
 IF NOT pg_catalog.has_table_privilege('zalgps_functions', 'zalgps_v2.positions', 'SELECT,INSERT') THEN
  RAISE EXCEPTION 'DB-07 gate failed: zalgps_functions lacks SELECT/INSERT on positions';
 END IF;
 IF pg_catalog.has_table_privilege('zalgps_functions', 'zalgps_v2.positions', 'UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') THEN
  RAISE EXCEPTION 'DB-07 gate failed: zalgps_functions has unexpected positions privileges';
 END IF;

 -- zalgps_functions has INSERT/UPDATE on event_registry
 IF NOT pg_catalog.has_table_privilege('zalgps_functions', 'zalgps_v2.event_registry', 'INSERT') THEN
  RAISE EXCEPTION 'DB-07 gate failed: zalgps_functions lacks INSERT on event_registry';
 END IF;
 IF NOT pg_catalog.has_table_privilege('zalgps_functions', 'zalgps_v2.event_registry', 'UPDATE') THEN
  RAISE EXCEPTION 'DB-07 gate failed: zalgps_functions lacks UPDATE on event_registry';
 END IF;
-- Least privilege: PUBLIC and provisioner have no rights on parent, default, children, or legacy; functions have expected parent privileges only.
 IF EXISTS(SELECT 1 FROM pg_catalog.aclexplode(COALESCE((SELECT relacl FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions'::regclass),pg_catalog.acldefault('r',(SELECT relowner FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions'::regclass)))) a WHERE a.grantee=0)
    OR pg_catalog.has_table_privilege('zalgps_provisioner', 'zalgps_v2.positions', 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_any_column_privilege('zalgps_provisioner', 'zalgps_v2.positions', 'SELECT,INSERT,UPDATE,REFERENCES') THEN
  RAISE EXCEPTION 'DB-07 gate failed: PUBLIC/provisioner has privileges on positions';
 END IF;
 IF pg_catalog.has_table_privilege('zalgps_functions', 'zalgps_v2.positions', 'UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') THEN
  RAISE EXCEPTION 'DB-07 gate failed: zalgps_functions has unexpected privileges on positions';
 END IF;
 FOR v_child IN SELECT c.oid FROM pg_catalog.pg_class c JOIN pg_catalog.pg_inherits i ON i.inhrelid=c.oid WHERE i.inhparent='zalgps_v2.positions'::regclass LOOP
  IF EXISTS(SELECT 1 FROM pg_catalog.aclexplode(COALESCE((SELECT relacl FROM pg_catalog.pg_class WHERE oid=v_child),pg_catalog.acldefault('r',(SELECT relowner FROM pg_catalog.pg_class WHERE oid=v_child)))) a WHERE a.grantee=0)
     OR pg_catalog.has_table_privilege('zalgps_provisioner', v_child, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
     OR pg_catalog.has_any_column_privilege('zalgps_provisioner', v_child, 'SELECT,INSERT,UPDATE,REFERENCES') THEN
   RAISE EXCEPTION 'DB-07 gate failed: PUBLIC/provisioner has privileges on child';
  END IF;
  IF pg_catalog.has_table_privilege('zalgps_runtime', v_child, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
     OR pg_catalog.has_any_column_privilege('zalgps_runtime', v_child, 'SELECT,INSERT,UPDATE,REFERENCES')
     OR pg_catalog.has_table_privilege('zalgps_worker', v_child, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
     OR pg_catalog.has_any_column_privilege('zalgps_worker', v_child, 'SELECT,INSERT,UPDATE,REFERENCES') THEN
   RAISE EXCEPTION 'DB-07 gate failed: runtime/worker has privileges on child';
  END IF;
 END LOOP;
 IF EXISTS(SELECT 1 FROM pg_catalog.aclexplode(COALESCE((SELECT relacl FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions_legacy'::regclass),pg_catalog.acldefault('r',(SELECT relowner FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions_legacy'::regclass)))) a WHERE a.grantee=0)
    OR pg_catalog.has_table_privilege('zalgps_runtime', 'zalgps_v2.positions_legacy', 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_table_privilege('zalgps_worker', 'zalgps_v2.positions_legacy', 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_table_privilege('zalgps_provisioner', 'zalgps_v2.positions_legacy', 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_any_column_privilege('zalgps_runtime', 'zalgps_v2.positions_legacy', 'SELECT,INSERT,UPDATE,REFERENCES')
    OR pg_catalog.has_any_column_privilege('zalgps_worker', 'zalgps_v2.positions_legacy', 'SELECT,INSERT,UPDATE,REFERENCES')
    OR pg_catalog.has_any_column_privilege('zalgps_provisioner', 'zalgps_v2.positions_legacy', 'SELECT,INSERT,UPDATE,REFERENCES') THEN
  RAISE EXCEPTION 'DB-07 gate failed: application role has privileges on positions_legacy';
 END IF;
 IF pg_catalog.has_table_privilege('zalgps_functions', 'zalgps_v2.positions_legacy', 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_any_column_privilege('zalgps_functions', 'zalgps_v2.positions_legacy', 'SELECT,INSERT,UPDATE,REFERENCES') THEN
  RAISE EXCEPTION 'DB-07 gate failed: zalgps_functions has unexpected privileges on positions_legacy';
 END IF;
 END;
 $$;

-- Migration complete
