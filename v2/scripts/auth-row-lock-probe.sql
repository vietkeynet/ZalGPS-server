-- SPDX-License-Identifier: Apache-2.0
-- Disposable hosted CI only. NOT a migration or a production role definition.
-- All DDL and data below are synthetic and rolled back in this session.
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL statement_timeout = '8s';
SET LOCAL lock_timeout = '2s';
DO $$
BEGIN
  IF current_database() <> 'zalgps_ci' OR current_user <> 'ci'
     OR current_setting('server_version_num')::int NOT BETWEEN 160000 AND 169999 THEN
    RAISE EXCEPTION 'requires disposable PG16 CI database';
  END IF;
END $$;
CREATE ROLE zalgps_probe_lock_owner NOLOGIN NOINHERIT NOSUPERUSER NOBYPASSRLS;
CREATE SCHEMA auth_lock_probe;
REVOKE ALL ON SCHEMA auth_lock_probe FROM PUBLIC;
CREATE TABLE auth_lock_probe.devices (
  tenant_id text NOT NULL,
  device_id text NOT NULL,
  revoked boolean NOT NULL DEFAULT false,
  credential_digest bytea NOT NULL,
  auth_lock_marker smallint NOT NULL DEFAULT 0 CHECK (auth_lock_marker = 0),
  PRIMARY KEY (tenant_id, device_id)
);
INSERT INTO auth_lock_probe.devices (tenant_id,device_id,credential_digest)
VALUES ('synthetic-a','device-1',pg_catalog.sha256(pg_catalog.convert_to('synthetic-only','UTF8'))),
       ('synthetic-b','device-1',pg_catalog.sha256(pg_catalog.convert_to('synthetic-other','UTF8')));
ALTER TABLE auth_lock_probe.devices ENABLE ROW LEVEL SECURITY;
ALTER TABLE auth_lock_probe.devices FORCE ROW LEVEL SECURITY;
REVOKE ALL ON auth_lock_probe.devices FROM PUBLIC;
GRANT USAGE ON SCHEMA auth_lock_probe TO zalgps_probe_lock_owner;
GRANT SELECT (tenant_id,device_id,revoked) ON auth_lock_probe.devices TO zalgps_probe_lock_owner;
GRANT UPDATE (auth_lock_marker) ON auth_lock_probe.devices TO zalgps_probe_lock_owner;
-- Role-only policies are NOT tenant isolation. The future definer function
-- must independently derive exact scope from verified capability state.
CREATE POLICY probe_lock_read ON auth_lock_probe.devices FOR SELECT TO zalgps_probe_lock_owner USING (true);
CREATE POLICY probe_lock_update ON auth_lock_probe.devices FOR UPDATE TO zalgps_probe_lock_owner USING (true) WITH CHECK (false);
SET LOCAL ROLE zalgps_probe_lock_owner;
DO $$
DECLARE
  device_revoked boolean;
BEGIN
  SELECT revoked INTO STRICT device_revoked FROM auth_lock_probe.devices
   WHERE tenant_id='synthetic-a' AND device_id='device-1' FOR SHARE;
  IF device_revoked THEN RAISE EXCEPTION 'synthetic read unexpectedly revoked'; END IF;
  -- Check a physical write, even to the otherwise permitted marker, is denied.
  BEGIN
    UPDATE auth_lock_probe.devices SET auth_lock_marker=0 WHERE tenant_id='synthetic-a' AND device_id='device-1';
    RAISE EXCEPTION 'marker UPDATE unexpectedly allowed';
  EXCEPTION WHEN insufficient_privilege THEN NULL;
  END;
  BEGIN
    UPDATE auth_lock_probe.devices SET revoked=true WHERE tenant_id='synthetic-a' AND device_id='device-1';
    RAISE EXCEPTION 'revocation UPDATE unexpectedly allowed';
  EXCEPTION WHEN insufficient_privilege THEN NULL;
  END;
  BEGIN
    PERFORM credential_digest FROM auth_lock_probe.devices WHERE tenant_id='synthetic-a';
    RAISE EXCEPTION 'credential digest SELECT unexpectedly allowed';
  EXCEPTION WHEN insufficient_privilege THEN NULL;
  END;
  BEGIN
    DELETE FROM auth_lock_probe.devices WHERE tenant_id='synthetic-a';
    RAISE EXCEPTION 'DELETE unexpectedly allowed';
  EXCEPTION WHEN insufficient_privilege THEN NULL;
  END;
END $$;
RESET ROLE;
ROLLBACK;
\echo AUTH_MARKER_ACL_PROBE_PASS
