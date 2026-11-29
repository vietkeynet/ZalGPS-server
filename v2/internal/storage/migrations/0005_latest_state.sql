-- DB-05: compact latest-per-device state, deterministic monotonic (fix_time,fingerprint)
-- Backfill bounded by exact pilot engineering ceiling; fail closed above threshold.
-- No partition cutover, identity registry, retention or legal-hold migration.
DO $$
BEGIN
 IF current_user <> 'zalgps_migrator' THEN
  RAISE EXCEPTION 'DB-05 requires the dedicated migrator role';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions' AND NOT rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls) THEN
  RAISE EXCEPTION 'DB-05 requires unprivileged NOLOGIN role zalgps_functions';
 END IF;
 IF NOT pg_catalog.pg_has_role(current_user,'zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-05 requires migrator membership in zalgps_functions';
 END IF;
 IF pg_catalog.pg_has_role('zalgps_runtime','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_provisioner','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_worker','zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-05 application roles must not be members of zalgps_functions';
 END IF;
END;
$$;
-- This is an arbitrary conservative limit to bound lock time, WAL growth, and migration duration.
-- NOT a measured benchmark. If positions exceed this, operator must use a reviewed compatible binary
-- or the rehearsed restore plan; migration fails closed before any data mutation.
DO $$
DECLARE
 v_count bigint;
BEGIN
 PERFORM pg_catalog.set_config('lock_timeout','5s',true);
 EXECUTE 'LOCK TABLE zalgps_v2.positions IN SHARE ROW EXCLUSIVE MODE';
 SELECT count(*) INTO v_count FROM (SELECT 1 FROM zalgps_v2.positions LIMIT 100001) bounded_positions;
 IF v_count > 100000 THEN
  RAISE EXCEPTION 'DB-05 backfill aborted: positions table exceeds pilot ceiling of 100000 rows; use compatible binary or restore';
 END IF;
END;
$$;

CREATE TABLE zalgps_v2.latest_state(
 tenant_id text NOT NULL,
 device_id text NOT NULL,
 fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32),
 fix_time timestamptz NOT NULL,
 received_at timestamptz NOT NULL,
 latitude double precision NOT NULL CHECK(latitude BETWEEN -90 AND 90),
 longitude double precision NOT NULL CHECK(longitude BETWEEN -180 AND 180),
 speed_kph double precision CHECK(speed_kph BETWEEN 0 AND 1000),
 updated_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
 PRIMARY KEY(tenant_id, device_id),
 FOREIGN KEY(tenant_id, device_id) REFERENCES zalgps_v2.devices(tenant_id, device_id)
);

REVOKE ALL PRIVILEGES ON TABLE zalgps_v2.latest_state FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
GRANT USAGE, CREATE ON SCHEMA zalgps_v2 TO zalgps_functions;
GRANT SELECT, INSERT, UPDATE ON zalgps_v2.latest_state TO zalgps_functions;
ALTER TABLE zalgps_v2.latest_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.latest_state FORCE ROW LEVEL SECURITY;
CREATE POLICY latest_state_functions_all ON zalgps_v2.latest_state FOR ALL TO zalgps_functions USING (true) WITH CHECK (true);
CREATE POLICY latest_state_migrator_all ON zalgps_v2.latest_state FOR ALL TO zalgps_migrator USING (true) WITH CHECK (true);
-- Deterministic backfill: greatest (fix_time, fingerprint), with fingerprint breaking ties.
INSERT INTO zalgps_v2.latest_state(tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph, updated_at)
SELECT DISTINCT ON (p.tenant_id, p.device_id) p.tenant_id, p.device_id, p.fingerprint, p.fix_time, p.received_at, p.latitude, p.longitude, p.speed_kph, pg_catalog.clock_timestamp()
FROM zalgps_v2.positions p
ORDER BY p.tenant_id, p.device_id, p.fix_time DESC, p.fingerprint DESC;

CREATE FUNCTION zalgps_v2.update_latest_state_trigger()
RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, zalgps_v2, pg_temp
AS $$
BEGIN
 INSERT INTO zalgps_v2.latest_state(tenant_id, device_id, fingerprint, fix_time, received_at, latitude, longitude, speed_kph, updated_at)
 VALUES(NEW.tenant_id, NEW.device_id, NEW.fingerprint, NEW.fix_time, NEW.received_at, NEW.latitude, NEW.longitude, NEW.speed_kph, pg_catalog.clock_timestamp())
 ON CONFLICT (tenant_id, device_id) DO UPDATE SET fingerprint=EXCLUDED.fingerprint, fix_time=EXCLUDED.fix_time, received_at=EXCLUDED.received_at, latitude=EXCLUDED.latitude, longitude=EXCLUDED.longitude, speed_kph=EXCLUDED.speed_kph, updated_at=EXCLUDED.updated_at
 WHERE zalgps_v2.latest_state.fix_time < EXCLUDED.fix_time OR (zalgps_v2.latest_state.fix_time=EXCLUDED.fix_time AND zalgps_v2.latest_state.fingerprint<EXCLUDED.fingerprint);
 RETURN NEW;
END;
$$;
CREATE TRIGGER positions_latest_state_update AFTER INSERT ON zalgps_v2.positions FOR EACH ROW EXECUTE FUNCTION zalgps_v2.update_latest_state_trigger();
ALTER FUNCTION zalgps_v2.update_latest_state_trigger() OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.update_latest_state_trigger() FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;

CREATE OR REPLACE FUNCTION zalgps_v2.latest_position(p_token_hash bytea)
RETURNS TABLE(fix_time timestamptz,received_at timestamptz,latitude double precision,longitude double precision,speed_kph double precision,tenant_id text,device_id text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, zalgps_v2, pg_temp AS $$
DECLARE v_tenant text; v_device text;
BEGIN
 SELECT a.tenant_id,a.device_id INTO v_tenant,v_device FROM zalgps_v2.authenticate_device(p_token_hash) a;
 RETURN QUERY SELECT p.fix_time,p.received_at,p.latitude,p.longitude,p.speed_kph,p.tenant_id,p.device_id FROM zalgps_v2.latest_state p WHERE p.tenant_id=v_tenant AND p.device_id=v_device;
END;
$$;
ALTER FUNCTION zalgps_v2.latest_position(bytea) OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.latest_position(bytea) FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
GRANT EXECUTE ON FUNCTION zalgps_v2.latest_position(bytea) TO zalgps_runtime;
REVOKE CREATE ON SCHEMA zalgps_v2 FROM zalgps_functions;