-- DB-08: non-destructive retention policy, legal holds, dry-run evidence, and approval contract.
-- Dry-run is non-destructive; no background work, deletion, or pruning.
-- Candidate digest: SHA-256 over records sorted by fix_time,device_id,fingerprint; each field is UTF-8-byte-length-prefixed
-- with 4-byte big-endian lengths and no separators: tenant|device|lowercase fingerprint hex|UTC ISO-8601 time (fixed microsecond precision).
-- Active holds and pending/quarantined inbox or pending/processing/quarantined outbox exclude dry-run candidates.
-- Policy/hold revisions are monotonic tenant counters; state changes and audit events commit atomically.
-- Approval remains schema-only: no read-only eligibility verifier or execution/consume function.
-- Pilot ceiling: 10000 raw positions per tenant/cutoff, not a production-scale claim.
-- Preflight the ordered raw window before anti-joins; LIMIT alone does not bound their work.

CREATE INDEX positions_retention_scan_idx ON zalgps_v2.positions(tenant_id,fix_time,device_id,fingerprint);

DO $$
BEGIN
 IF current_user <> 'zalgps_migrator' THEN
  RAISE EXCEPTION 'DB-08 requires the dedicated migrator role';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions' AND NOT rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls) THEN
  RAISE EXCEPTION 'DB-08 requires unprivileged NOLOGIN role zalgps_functions';
 END IF;
 IF NOT pg_catalog.pg_has_role(current_user,'zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-08 requires migrator membership in zalgps_functions';
 END IF;
 IF pg_catalog.pg_has_role('zalgps_runtime','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_provisioner','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_worker','zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-08 application roles must not be members of zalgps_functions';
 END IF;
END;
$$;

CREATE TABLE zalgps_v2.retention_state(
 tenant_id text PRIMARY KEY REFERENCES zalgps_v2.tenants(id),
 policy_revision bigint NOT NULL DEFAULT 0 CHECK(policy_revision >= 0),
 hold_revision bigint NOT NULL DEFAULT 0 CHECK(hold_revision >= 0)
);
COMMENT ON TABLE zalgps_v2.retention_state IS 'Monotonic per-tenant policy and hold revisions. Increment transactionally with every corresponding change; never derive from ledger rows.';

CREATE TABLE zalgps_v2.retention_policy(
 tenant_id text PRIMARY KEY REFERENCES zalgps_v2.retention_state(tenant_id),
 enabled boolean NOT NULL DEFAULT false,
 retention_age interval NOT NULL DEFAULT '365 days' CHECK(retention_age > interval '0'),
 revision bigint NOT NULL CHECK(revision > 0),
 updated_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
 updated_by text NOT NULL DEFAULT 'system',
 UNIQUE(tenant_id,revision)
);
COMMENT ON TABLE zalgps_v2.retention_policy IS 'Tenant policy; disabled until explicitly enabled. Revision must equal retention_state.policy_revision.';

-- Active hold state table. Append-only audit below. NULL fingerprint = whole device.
CREATE TABLE zalgps_v2.legal_hold(
 hold_id uuid NOT NULL,
 tenant_id text NOT NULL,
 device_id text NOT NULL,
 fingerprint bytea CHECK(fingerprint IS NULL OR octet_length(fingerprint)=32),
 reason text NOT NULL,
 placed_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
 placed_by text NOT NULL,
 released_at timestamptz,
 released_by text,
 hold_revision bigint NOT NULL CHECK(hold_revision > 0),
 UNIQUE(hold_id,hold_revision),
 UNIQUE(tenant_id,device_id,hold_id),
 FOREIGN KEY(tenant_id,device_id) REFERENCES zalgps_v2.devices(tenant_id,device_id)
);
COMMENT ON TABLE zalgps_v2.legal_hold IS 'Active holds and their release. Active row = released_at IS NULL. Monotonic hold_revision per hold; tenant-wide counter lives in retention_state.hold_revision.';
CREATE INDEX legal_hold_active_idx ON zalgps_v2.legal_hold(tenant_id,device_id) WHERE released_at IS NULL;
CREATE UNIQUE INDEX legal_hold_one_active_device_idx
 ON zalgps_v2.legal_hold(tenant_id,device_id)
 WHERE fingerprint IS NULL AND released_at IS NULL;
CREATE UNIQUE INDEX legal_hold_one_active_fingerprint_idx
 ON zalgps_v2.legal_hold(tenant_id,device_id,fingerprint)
 WHERE fingerprint IS NOT NULL AND released_at IS NULL;

-- Append-only audit ledger for place/release actions.
CREATE TABLE zalgps_v2.legal_hold_event(
 event_id bigserial PRIMARY KEY,
 tenant_id text NOT NULL,
 device_id text NOT NULL,
 fingerprint bytea CHECK(fingerprint IS NULL OR octet_length(fingerprint)=32),
 action text NOT NULL CHECK(action IN ('place','release')),
 hold_id uuid NOT NULL,
 revision bigint NOT NULL CHECK(revision > 0),
 reason text NOT NULL,
 actor text NOT NULL,
 occurred_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
 FOREIGN KEY(tenant_id,device_id) REFERENCES zalgps_v2.devices(tenant_id,device_id),
 FOREIGN KEY(tenant_id,device_id,hold_id) REFERENCES zalgps_v2.legal_hold(tenant_id,device_id,hold_id),
 UNIQUE(tenant_id,revision),
 CHECK(action <> 'release' OR hold_id IS NOT NULL)
);
COMMENT ON TABLE zalgps_v2.legal_hold_event IS 'Append-only legal hold audit. NULL fingerprint scopes whole device. Release event references hold_id; revision matches monotonic retention_state.hold_revision.';

-- Immutable dry-run snapshot binds scope/cutoff, bounded candidate evidence and both monotonic revisions.
CREATE TABLE zalgps_v2.retention_dry_run(
 id uuid PRIMARY KEY,
 tenant_id text NOT NULL REFERENCES zalgps_v2.retention_state(tenant_id),
 policy_revision bigint NOT NULL CHECK(policy_revision > 0),
 hold_revision bigint NOT NULL CHECK(hold_revision >= 0),
 cutoff timestamptz NOT NULL,
 scope text NOT NULL CHECK(scope = 'positions'),
 candidate_count bigint NOT NULL CHECK(candidate_count >= 0),
 candidate_digest bytea NOT NULL CHECK(octet_length(candidate_digest)=32),
 truncated boolean NOT NULL DEFAULT false CHECK(NOT truncated),
 created_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
 created_by text NOT NULL,
 UNIQUE(id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest)
);
COMMENT ON TABLE zalgps_v2.retention_dry_run IS 'Synthetic-safe evidence only: count and SHA-256 digest over canonical length-prefixed scoped identities; no coordinates or candidate rows.';
CREATE INDEX retention_dry_run_tenant_created_idx ON zalgps_v2.retention_dry_run(tenant_id,created_at DESC);

-- Approval copies exact snapshot values; constraint prevents altered binding. State/revisions and expiry rechecked at use.
CREATE TABLE zalgps_v2.retention_approval(
 id uuid PRIMARY KEY,
 dry_run_id uuid NOT NULL UNIQUE REFERENCES zalgps_v2.retention_dry_run(id),
 tenant_id text NOT NULL REFERENCES zalgps_v2.retention_state(tenant_id),
 policy_revision bigint NOT NULL,
 hold_revision bigint NOT NULL,
 cutoff timestamptz NOT NULL,
 scope text NOT NULL CHECK(scope = 'positions'),
 candidate_count bigint NOT NULL CHECK(candidate_count >= 0),
 candidate_digest bytea NOT NULL CHECK(octet_length(candidate_digest)=32),
 approved_at timestamptz NOT NULL DEFAULT pg_catalog.clock_timestamp(),
 expires_at timestamptz NOT NULL,
 status text NOT NULL DEFAULT 'approved' CHECK(status IN ('approved','expired','rejected','consumed')),
 CHECK(expires_at > approved_at),
 UNIQUE(id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest),
 FOREIGN KEY(dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest)
  REFERENCES zalgps_v2.retention_dry_run(id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest)
);
COMMENT ON TABLE zalgps_v2.retention_approval IS 'Exact dry-run binding. Consumers reject expired, non-approved, stale policy/hold revisions.';
CREATE INDEX retention_approval_current_idx ON zalgps_v2.retention_approval(tenant_id,expires_at) WHERE status='approved';

-- Legal hold functions
CREATE FUNCTION zalgps_v2.place_legal_hold(p_tenant text,p_device text,p_fingerprint bytea,p_reason text,p_actor text)
RETURNS uuid LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,zalgps_v2,pg_temp AS $$
DECLARE v_id uuid:=pg_catalog.gen_random_uuid(); v_revision bigint;
BEGIN
 IF p_reason IS NULL OR p_reason='' OR length(p_reason)>256 THEN RAISE EXCEPTION 'invalid reason'; END IF;
 IF p_actor IS NULL OR p_actor='' OR length(p_actor)>256 THEN RAISE EXCEPTION 'invalid actor'; END IF;
 IF p_fingerprint IS NOT NULL AND octet_length(p_fingerprint)<>32 THEN RAISE EXCEPTION 'fingerprint must be 32 bytes'; END IF;
 INSERT INTO zalgps_v2.retention_state(tenant_id) VALUES(p_tenant) ON CONFLICT DO NOTHING;
 UPDATE zalgps_v2.retention_state SET hold_revision=hold_revision+1 WHERE tenant_id=p_tenant RETURNING hold_revision INTO v_revision;
 IF NOT FOUND THEN RAISE EXCEPTION 'retention state not found'; END IF;
 INSERT INTO zalgps_v2.legal_hold(hold_id,tenant_id,device_id,fingerprint,reason,placed_by,hold_revision) VALUES(v_id,p_tenant,p_device,p_fingerprint,p_reason,p_actor,v_revision);
 INSERT INTO zalgps_v2.legal_hold_event(tenant_id,device_id,fingerprint,action,hold_id,revision,reason,actor) VALUES(p_tenant,p_device,p_fingerprint,'place',v_id,v_revision,p_reason,p_actor);
 RETURN v_id;
END $$;

CREATE FUNCTION zalgps_v2.release_legal_hold(p_tenant text,p_hold_id uuid,p_reason text,p_actor text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,zalgps_v2,pg_temp AS $$
DECLARE v_hold zalgps_v2.legal_hold%ROWTYPE; v_revision bigint;
BEGIN
 IF p_reason IS NULL OR p_reason='' OR length(p_reason)>256 THEN RAISE EXCEPTION 'invalid reason'; END IF;
 IF p_actor IS NULL OR p_actor='' OR length(p_actor)>256 THEN RAISE EXCEPTION 'invalid actor'; END IF;
 -- Lock order: state first, then hold.
 INSERT INTO zalgps_v2.retention_state(tenant_id) VALUES(p_tenant) ON CONFLICT DO NOTHING;
 UPDATE zalgps_v2.retention_state SET hold_revision=hold_revision+1 WHERE tenant_id=p_tenant RETURNING hold_revision INTO v_revision;
 IF NOT FOUND THEN RAISE EXCEPTION 'retention state not found'; END IF;
 SELECT * INTO v_hold FROM zalgps_v2.legal_hold WHERE tenant_id=p_tenant AND hold_id=p_hold_id AND released_at IS NULL FOR UPDATE;
 IF NOT FOUND THEN RAISE EXCEPTION 'active hold not found'; END IF;
 UPDATE zalgps_v2.legal_hold SET released_at=pg_catalog.clock_timestamp(),released_by=p_actor WHERE tenant_id=p_tenant AND hold_id=p_hold_id;
 INSERT INTO zalgps_v2.legal_hold_event(tenant_id,device_id,fingerprint,action,hold_id,revision,reason,actor) VALUES(p_tenant,v_hold.device_id,v_hold.fingerprint,'release',p_hold_id,v_revision,p_reason,p_actor);
END $$;

-- Retention policy and dry-run functions
CREATE FUNCTION zalgps_v2.set_retention_policy(p_tenant text,p_enabled boolean,p_retention_age interval,p_actor text)
RETURNS bigint LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,zalgps_v2,pg_temp AS $$
DECLARE v_revision bigint;
BEGIN
 IF p_retention_age IS NULL OR p_retention_age<=interval '0' OR p_retention_age>interval '3650 days' THEN RAISE EXCEPTION 'retention age must be positive and at most 10 years'; END IF;
 IF p_actor IS NULL OR p_actor='' OR length(p_actor)>256 THEN RAISE EXCEPTION 'invalid actor'; END IF;
 INSERT INTO zalgps_v2.retention_state(tenant_id) VALUES(p_tenant) ON CONFLICT DO NOTHING;
 UPDATE zalgps_v2.retention_state SET policy_revision=policy_revision+1 WHERE tenant_id=p_tenant RETURNING policy_revision INTO v_revision;
 IF NOT FOUND THEN RAISE EXCEPTION 'retention state not found'; END IF;
 INSERT INTO zalgps_v2.retention_policy(tenant_id,enabled,retention_age,revision,updated_by)
 VALUES(p_tenant,p_enabled,p_retention_age,v_revision,p_actor)
 ON CONFLICT(tenant_id) DO UPDATE SET enabled=EXCLUDED.enabled,retention_age=EXCLUDED.retention_age,revision=EXCLUDED.revision,updated_at=pg_catalog.clock_timestamp(),updated_by=EXCLUDED.updated_by;
 RETURN v_revision;
END $$;

CREATE FUNCTION zalgps_v2.run_retention_dry_run(p_tenant text,p_bound integer,p_actor text)
RETURNS TABLE(dry_run_id uuid,candidate_count bigint,candidate_digest bytea) LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,zalgps_v2,pg_temp AS $$
DECLARE v_state zalgps_v2.retention_state%ROWTYPE; v_policy zalgps_v2.retention_policy%ROWTYPE; v_cutoff timestamptz; v_count bigint; v_digest bytea; v_id uuid; v_scan_budget constant integer:=10000; v_raw_count bigint;
BEGIN
 IF p_bound IS NULL OR p_bound<1 OR p_bound>100000 THEN RAISE EXCEPTION 'invalid candidate bound'; END IF;
 IF p_actor IS NULL OR p_actor='' OR length(p_actor)>256 THEN RAISE EXCEPTION 'invalid actor'; END IF;
 SELECT * INTO v_state FROM zalgps_v2.retention_state WHERE tenant_id=p_tenant FOR UPDATE;
 IF NOT FOUND THEN RAISE EXCEPTION 'retention state not found'; END IF;
 SELECT * INTO v_policy FROM zalgps_v2.retention_policy WHERE tenant_id=p_tenant FOR UPDATE;
 IF NOT FOUND OR NOT v_policy.enabled THEN RAISE EXCEPTION 'retention disabled'; END IF;
 IF v_policy.revision<>v_state.policy_revision THEN RAISE EXCEPTION 'policy revision mismatch'; END IF;
 v_cutoff:=((pg_catalog.clock_timestamp() AT TIME ZONE 'UTC')-v_policy.retention_age) AT TIME ZONE 'UTC';
 -- One statement snapshot: cap the raw window at budget + 1 and reject overflow.
 WITH raw_window AS MATERIALIZED (
  SELECT p.tenant_id,p.device_id,p.fingerprint,p.fix_time FROM zalgps_v2.positions p
  WHERE p.tenant_id=p_tenant AND p.fix_time<v_cutoff
  ORDER BY p.fix_time,p.device_id,p.fingerprint LIMIT v_scan_budget+1
  ), candidates AS (
  SELECT p.tenant_id,p.device_id,p.fingerprint,p.fix_time FROM raw_window p
  WHERE (SELECT pg_catalog.count(*) FROM raw_window)<=v_scan_budget
   AND NOT EXISTS(SELECT 1 FROM zalgps_v2.legal_hold h WHERE h.released_at IS NULL AND h.tenant_id=p.tenant_id AND h.device_id=p.device_id AND (h.fingerprint IS NULL OR h.fingerprint=p.fingerprint))
   AND NOT EXISTS(SELECT 1 FROM zalgps_v2.device_inbox i WHERE i.tenant_id=p.tenant_id AND i.device_id=p.device_id AND i.event_key=p.fingerprint AND i.status IN ('pending','quarantined'))
   AND NOT EXISTS(SELECT 1 FROM zalgps_v2.position_outbox o WHERE o.tenant_id=p.tenant_id AND o.device_id=p.device_id AND o.position_id=p.fingerprint AND o.status IN ('pending','processing','quarantined'))
  ORDER BY p.fix_time,p.device_id,p.fingerprint LIMIT p_bound+1
), encoded AS (
  SELECT fix_time,device_id,fingerprint,
   pg_catalog.int4send(pg_catalog.octet_length(pg_catalog.convert_to(tenant_id,'UTF8')))||pg_catalog.convert_to(tenant_id,'UTF8')||
   pg_catalog.int4send(pg_catalog.octet_length(pg_catalog.convert_to(device_id,'UTF8')))||pg_catalog.convert_to(device_id,'UTF8')||
   pg_catalog.int4send(64)||pg_catalog.convert_to(pg_catalog.encode(fingerprint,'hex'),'UTF8')||
   pg_catalog.int4send(pg_catalog.octet_length(pg_catalog.convert_to(pg_catalog.to_char(fix_time AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),'UTF8')))||pg_catalog.convert_to(pg_catalog.to_char(fix_time AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),'UTF8') AS record
  FROM candidates
 ) SELECT (SELECT pg_catalog.count(*) FROM raw_window),pg_catalog.count(*),pg_catalog.sha256(COALESCE(pg_catalog.string_agg(record,''::bytea ORDER BY fix_time,device_id,fingerprint),''::bytea)) INTO v_raw_count,v_count,v_digest FROM encoded;
 IF v_raw_count>v_scan_budget THEN RAISE EXCEPTION 'scan budget exceeded'; END IF;
 IF v_count>p_bound THEN RAISE EXCEPTION 'candidate bound exceeded'; END IF;
 v_id:=pg_catalog.gen_random_uuid();
 INSERT INTO zalgps_v2.retention_dry_run(id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,truncated,created_by)
 VALUES(v_id,p_tenant,v_state.policy_revision,v_state.hold_revision,v_cutoff,'positions',v_count,v_digest,false,p_actor);
 RETURN QUERY SELECT v_id,v_count,v_digest;
END $$;


-- Temporary schema CREATE for function ownership changes, matching 0007.
GRANT CREATE ON SCHEMA zalgps_v2 TO zalgps_functions;
ALTER FUNCTION zalgps_v2.place_legal_hold(text,text,bytea,text,text) OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.place_legal_hold(text,text,bytea,text,text) FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
ALTER FUNCTION zalgps_v2.release_legal_hold(text,uuid,text,text) OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.release_legal_hold(text,uuid,text,text) FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
ALTER FUNCTION zalgps_v2.set_retention_policy(text,boolean,interval,text) OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.set_retention_policy(text,boolean,interval,text) FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
ALTER FUNCTION zalgps_v2.run_retention_dry_run(text,integer,text) OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.run_retention_dry_run(text,integer,text) FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
GRANT EXECUTE ON FUNCTION zalgps_v2.place_legal_hold(text,text,bytea,text,text),zalgps_v2.release_legal_hold(text,uuid,text,text),zalgps_v2.set_retention_policy(text,boolean,interval,text),zalgps_v2.run_retention_dry_run(text,integer,text) TO zalgps_functions;
REVOKE CREATE ON SCHEMA zalgps_v2 FROM zalgps_functions;

-- Least privilege and RLS: no direct runtime/worker/provisioner table access.
REVOKE ALL PRIVILEGES ON TABLE zalgps_v2.retention_state,zalgps_v2.retention_policy,zalgps_v2.legal_hold,zalgps_v2.legal_hold_event,zalgps_v2.retention_dry_run,zalgps_v2.retention_approval FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
GRANT SELECT,INSERT,UPDATE ON zalgps_v2.retention_state,zalgps_v2.retention_policy,zalgps_v2.legal_hold TO zalgps_functions;
GRANT SELECT,INSERT ON zalgps_v2.legal_hold_event,zalgps_v2.retention_dry_run TO zalgps_functions;
GRANT SELECT,INSERT,UPDATE ON zalgps_v2.retention_approval TO zalgps_functions;
GRANT USAGE,SELECT ON SEQUENCE zalgps_v2.legal_hold_event_event_id_seq TO zalgps_functions;
GRANT SELECT,INSERT,UPDATE ON zalgps_v2.retention_state,zalgps_v2.retention_policy,zalgps_v2.legal_hold,zalgps_v2.legal_hold_event,zalgps_v2.retention_dry_run,zalgps_v2.retention_approval TO zalgps_migrator;
GRANT USAGE,SELECT ON SEQUENCE zalgps_v2.legal_hold_event_event_id_seq TO zalgps_migrator;

ALTER TABLE zalgps_v2.retention_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.retention_state FORCE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.retention_policy ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.retention_policy FORCE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.legal_hold ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.legal_hold FORCE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.legal_hold_event ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.legal_hold_event FORCE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.retention_dry_run ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.retention_dry_run FORCE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.retention_approval ENABLE ROW LEVEL SECURITY;
ALTER TABLE zalgps_v2.retention_approval FORCE ROW LEVEL SECURITY;

CREATE POLICY retention_state_functions_all ON zalgps_v2.retention_state FOR ALL TO zalgps_functions USING(true) WITH CHECK(true);
CREATE POLICY retention_state_migrator_all ON zalgps_v2.retention_state FOR ALL TO zalgps_migrator USING(true) WITH CHECK(true);
CREATE POLICY retention_policy_functions_all ON zalgps_v2.retention_policy FOR ALL TO zalgps_functions USING(true) WITH CHECK(true);
CREATE POLICY retention_policy_migrator_all ON zalgps_v2.retention_policy FOR ALL TO zalgps_migrator USING(true) WITH CHECK(true);
CREATE POLICY legal_hold_functions_all ON zalgps_v2.legal_hold FOR ALL TO zalgps_functions USING(true) WITH CHECK(true);
CREATE POLICY legal_hold_migrator_all ON zalgps_v2.legal_hold FOR ALL TO zalgps_migrator USING(true) WITH CHECK(true);
CREATE POLICY legal_hold_event_functions_all ON zalgps_v2.legal_hold_event FOR ALL TO zalgps_functions USING(true) WITH CHECK(true);
CREATE POLICY legal_hold_event_migrator_all ON zalgps_v2.legal_hold_event FOR ALL TO zalgps_migrator USING(true) WITH CHECK(true);
CREATE POLICY retention_dry_run_functions_all ON zalgps_v2.retention_dry_run FOR ALL TO zalgps_functions USING(true) WITH CHECK(true);
CREATE POLICY retention_dry_run_migrator_all ON zalgps_v2.retention_dry_run FOR ALL TO zalgps_migrator USING(true) WITH CHECK(true);
CREATE POLICY retention_approval_functions_all ON zalgps_v2.retention_approval FOR ALL TO zalgps_functions USING(true) WITH CHECK(true);
CREATE POLICY retention_approval_migrator_all ON zalgps_v2.retention_approval FOR ALL TO zalgps_migrator USING(true) WITH CHECK(true);

-- Effective-privilege and RLS gates.
DO $$
DECLARE v_table text; v_rls boolean; v_force boolean;
BEGIN
 IF pg_catalog.has_schema_privilege('zalgps_functions','zalgps_v2','CREATE') THEN
  RAISE EXCEPTION 'DB-08 gate failed: zalgps_functions retains schema CREATE';
 END IF;
 FOREACH v_table IN ARRAY ARRAY['retention_state','retention_policy','legal_hold','legal_hold_event','retention_dry_run','retention_approval'] LOOP
  SELECT relrowsecurity,relforcerowsecurity INTO v_rls,v_force FROM pg_catalog.pg_class WHERE oid=pg_catalog.to_regclass('zalgps_v2.'||v_table);
  IF NOT v_rls OR NOT v_force THEN RAISE EXCEPTION 'DB-08 gate failed: % RLS not ENABLE/FORCE',v_table; END IF;
  IF pg_catalog.has_table_privilege('zalgps_runtime','zalgps_v2.'||v_table,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
     OR pg_catalog.has_table_privilege('zalgps_worker','zalgps_v2.'||v_table,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
     OR pg_catalog.has_table_privilege('zalgps_provisioner','zalgps_v2.'||v_table,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') THEN
   RAISE EXCEPTION 'DB-08 gate failed: application role has privileges on %',v_table;
  END IF;
  IF EXISTS(SELECT 1 FROM pg_catalog.aclexplode(COALESCE((SELECT relacl FROM pg_catalog.pg_class WHERE oid=pg_catalog.to_regclass('zalgps_v2.'||v_table)),pg_catalog.acldefault('r',(SELECT relowner FROM pg_catalog.pg_class WHERE oid=pg_catalog.to_regclass('zalgps_v2.'||v_table)))) a WHERE a.grantee=0) THEN
   RAISE EXCEPTION 'DB-08 gate failed: PUBLIC has privileges on %',v_table;
  END IF;
 END LOOP;
 IF pg_catalog.has_function_privilege('zalgps_runtime','zalgps_v2.place_legal_hold(text,text,bytea,text,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_worker','zalgps_v2.place_legal_hold(text,text,bytea,text,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_provisioner','zalgps_v2.place_legal_hold(text,text,bytea,text,text)','EXECUTE')
    OR pg_catalog.has_function_privilege('zalgps_runtime','zalgps_v2.release_legal_hold(text,uuid,text,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_worker','zalgps_v2.release_legal_hold(text,uuid,text,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_provisioner','zalgps_v2.release_legal_hold(text,uuid,text,text)','EXECUTE')
    OR pg_catalog.has_function_privilege('zalgps_runtime','zalgps_v2.set_retention_policy(text,boolean,interval,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_worker','zalgps_v2.set_retention_policy(text,boolean,interval,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_provisioner','zalgps_v2.set_retention_policy(text,boolean,interval,text)','EXECUTE')
    OR pg_catalog.has_function_privilege('zalgps_runtime','zalgps_v2.run_retention_dry_run(text,integer,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_worker','zalgps_v2.run_retention_dry_run(text,integer,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_provisioner','zalgps_v2.run_retention_dry_run(text,integer,text)','EXECUTE') THEN
  RAISE EXCEPTION 'DB-08 gate failed: application role has EXECUTE on retention function';
 END IF;
 IF pg_catalog.has_sequence_privilege('zalgps_runtime','zalgps_v2.legal_hold_event_event_id_seq','USAGE') OR pg_catalog.has_sequence_privilege('zalgps_runtime','zalgps_v2.legal_hold_event_event_id_seq','SELECT')
    OR pg_catalog.has_sequence_privilege('zalgps_worker','zalgps_v2.legal_hold_event_event_id_seq','USAGE') OR pg_catalog.has_sequence_privilege('zalgps_worker','zalgps_v2.legal_hold_event_event_id_seq','SELECT')
    OR pg_catalog.has_sequence_privilege('zalgps_provisioner','zalgps_v2.legal_hold_event_event_id_seq','USAGE') OR pg_catalog.has_sequence_privilege('zalgps_provisioner','zalgps_v2.legal_hold_event_event_id_seq','SELECT') THEN
  RAISE EXCEPTION 'DB-08 gate failed: application role has sequence privilege on legal_hold_event_event_id_seq';
 END IF;
END;
$$;
