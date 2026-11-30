-- DB-09: read-only eligibility verification; approval is not consumed or executed.

DO $$
BEGIN
 IF current_user <> 'zalgps_migrator' THEN
  RAISE EXCEPTION 'DB-09 requires the dedicated migrator role';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions' AND NOT rolcanlogin AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolreplication AND NOT rolbypassrls) THEN
  RAISE EXCEPTION 'DB-09 requires unprivileged NOLOGIN role zalgps_functions';
 END IF;
 IF NOT pg_catalog.pg_has_role(current_user,'zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-09 requires migrator membership in zalgps_functions';
 END IF;
 IF pg_catalog.pg_has_role('zalgps_runtime','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_provisioner','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_worker','zalgps_functions','MEMBER') THEN
  RAISE EXCEPTION 'DB-09 application roles must not be members of zalgps_functions';
 END IF;
 IF current_user <> (SELECT r.rolname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_roles r ON r.oid=c.relowner WHERE c.oid=pg_catalog.to_regclass('zalgps_v2.retention_approval')) THEN
  RAISE EXCEPTION 'DB-09 migrator must own retention_approval';
 END IF;
END;
$$;

ALTER TABLE zalgps_v2.retention_approval
 ADD COLUMN approved_by text CHECK(approved_by IS NULL OR (approved_by<>'' AND length(approved_by)<=256));
COMMENT ON COLUMN zalgps_v2.retention_approval.approved_by IS 'Exact actor binding supplied by the authorized approval writer.';

CREATE FUNCTION zalgps_v2.retention_approval_is_eligible(p_approval_id uuid,p_tenant text,p_actor text)
RETURNS boolean LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog, zalgps_v2, pg_temp AS $$
 WITH binding AS MATERIALIZED (
  SELECT a.*, d.id AS bound_dry_run_id
  FROM zalgps_v2.retention_approval a
  JOIN zalgps_v2.retention_dry_run d
   ON d.id=a.dry_run_id AND d.tenant_id=a.tenant_id
   AND d.policy_revision=a.policy_revision AND d.hold_revision=a.hold_revision
   AND d.cutoff=a.cutoff AND d.scope=a.scope
   AND d.candidate_count=a.candidate_count AND d.candidate_digest=a.candidate_digest
  JOIN zalgps_v2.retention_state s ON s.tenant_id=a.tenant_id
  JOIN zalgps_v2.retention_policy p ON p.tenant_id=a.tenant_id
   AND p.enabled AND p.revision=a.policy_revision
  WHERE a.id=p_approval_id AND a.tenant_id=p_tenant AND a.approved_by=p_actor AND a.approved_by IS NOT NULL
   AND p_tenant IS NOT NULL AND p_actor IS NOT NULL AND p_actor<>'' AND length(p_actor)<=256
   AND a.status='approved' AND a.expires_at>pg_catalog.clock_timestamp()
   AND s.policy_revision=a.policy_revision AND s.hold_revision=a.hold_revision
   AND a.scope='positions'
 ), raw_window AS MATERIALIZED (
  SELECT p.tenant_id,p.device_id,p.fingerprint,p.fix_time
  FROM zalgps_v2.positions p CROSS JOIN binding b
  WHERE p.tenant_id=b.tenant_id AND p.fix_time<b.cutoff
  ORDER BY p.fix_time,p.device_id,p.fingerprint LIMIT 10001
 ), candidates AS MATERIALIZED (
  SELECT r.tenant_id,r.device_id,r.fingerprint,r.fix_time
  FROM raw_window r
  WHERE (SELECT pg_catalog.count(*) FROM raw_window)<=10000
   AND NOT EXISTS(SELECT 1 FROM zalgps_v2.legal_hold h WHERE h.released_at IS NULL AND h.tenant_id=r.tenant_id AND h.device_id=r.device_id AND (h.fingerprint IS NULL OR h.fingerprint=r.fingerprint))
   AND NOT EXISTS(SELECT 1 FROM zalgps_v2.device_inbox i WHERE i.tenant_id=r.tenant_id AND i.device_id=r.device_id AND i.event_key=r.fingerprint AND i.status IN ('pending','quarantined'))
   AND NOT EXISTS(SELECT 1 FROM zalgps_v2.position_outbox o WHERE o.tenant_id=r.tenant_id AND o.device_id=r.device_id AND o.position_id=r.fingerprint AND o.status IN ('pending','processing','quarantined'))
  ORDER BY r.fix_time,r.device_id,r.fingerprint
 ), evidence AS (
  SELECT pg_catalog.count(*) AS candidate_count,
   pg_catalog.sha256(COALESCE(pg_catalog.string_agg(
    pg_catalog.int4send(pg_catalog.octet_length(pg_catalog.convert_to(c.tenant_id,'UTF8')))||pg_catalog.convert_to(c.tenant_id,'UTF8')||
    pg_catalog.int4send(pg_catalog.octet_length(pg_catalog.convert_to(c.device_id,'UTF8')))||pg_catalog.convert_to(c.device_id,'UTF8')||
    pg_catalog.int4send(64)||pg_catalog.convert_to(pg_catalog.encode(c.fingerprint,'hex'),'UTF8')||
    pg_catalog.int4send(pg_catalog.octet_length(pg_catalog.convert_to(pg_catalog.to_char(c.fix_time AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),'UTF8')))||pg_catalog.convert_to(pg_catalog.to_char(c.fix_time AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),'UTF8'),
    ''::bytea ORDER BY c.fix_time,c.device_id,c.fingerprint),''::bytea)) AS candidate_digest
  FROM candidates c
 )
 SELECT COALESCE((SELECT e.candidate_count=b.candidate_count AND e.candidate_digest=b.candidate_digest AND (SELECT pg_catalog.count(*) FROM raw_window)<=10000 FROM binding b CROSS JOIN evidence e),FALSE)
$$;

GRANT CREATE ON SCHEMA zalgps_v2 TO zalgps_functions;
ALTER FUNCTION zalgps_v2.retention_approval_is_eligible(uuid,text,text) OWNER TO zalgps_functions;
REVOKE ALL ON FUNCTION zalgps_v2.retention_approval_is_eligible(uuid,text,text) FROM PUBLIC,zalgps_runtime,zalgps_worker,zalgps_provisioner;
GRANT EXECUTE ON FUNCTION zalgps_v2.retention_approval_is_eligible(uuid,text,text) TO zalgps_functions;
REVOKE CREATE ON SCHEMA zalgps_v2 FROM zalgps_functions;

-- Effective-privilege gates.
DO $$
DECLARE v_rls boolean; v_force boolean;
BEGIN
 IF pg_catalog.has_schema_privilege('zalgps_functions','zalgps_v2','CREATE') THEN
  RAISE EXCEPTION 'DB-09 gate failed: zalgps_functions retains schema CREATE';
 END IF;
 SELECT relrowsecurity,relforcerowsecurity INTO v_rls,v_force FROM pg_catalog.pg_class WHERE oid=pg_catalog.to_regclass('zalgps_v2.retention_approval');
 IF NOT v_rls OR NOT v_force THEN RAISE EXCEPTION 'DB-09 gate failed: retention_approval RLS not ENABLE/FORCE'; END IF;
 IF pg_catalog.has_table_privilege('zalgps_runtime','zalgps_v2.retention_approval','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_table_privilege('zalgps_worker','zalgps_v2.retention_approval','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
    OR pg_catalog.has_table_privilege('zalgps_provisioner','zalgps_v2.retention_approval','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') THEN
  RAISE EXCEPTION 'DB-09 gate failed: application role has privileges on retention_approval';
 END IF;
 IF EXISTS(SELECT 1 FROM pg_catalog.pg_class c CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE c.oid=pg_catalog.to_regclass('zalgps_v2.retention_approval') AND a.grantee=0) THEN
  RAISE EXCEPTION 'DB-09 gate failed: PUBLIC has privileges on retention_approval';
 END IF;
 IF pg_catalog.has_function_privilege('zalgps_runtime','zalgps_v2.retention_approval_is_eligible(uuid,text,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_worker','zalgps_v2.retention_approval_is_eligible(uuid,text,text)','EXECUTE') OR pg_catalog.has_function_privilege('zalgps_provisioner','zalgps_v2.retention_approval_is_eligible(uuid,text,text)','EXECUTE') THEN
  RAISE EXCEPTION 'DB-09 gate failed: application role has EXECUTE on retention_approval_is_eligible';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_proc f WHERE f.oid='zalgps_v2.retention_approval_is_eligible(uuid,text,text)'::pg_catalog.regprocedure AND f.proargtypes::text='2950 25 25' AND f.prorettype='pg_catalog.bool'::pg_catalog.regtype AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND f.proacl IS NOT NULL AND pg_catalog.has_function_privilege('zalgps_functions',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_worker',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS(SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE')) THEN
  RAISE EXCEPTION 'DB-09 gate failed: verifier signature, return type, owner, SECURITY DEFINER, search_path, or ACL mismatch';
 END IF;
END;
$$;
