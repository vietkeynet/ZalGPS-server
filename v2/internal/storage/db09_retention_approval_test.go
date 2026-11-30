// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestDB09MigrationContract(t *testing.T) {
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) < 9 || ms[8].name != "0009_retention_approval_verifier.sql" {
		t.Fatalf("expected migration 0009, found %d migrations", len(ms))
	}
	sql := strings.ToLower(ms[8].sql)
	for _, required := range []string{
		`approved_by text check(approved_by is null or (approved_by<>'' and length(approved_by)<=256))`,
		`returns boolean language sql security definer set search_path=pg_catalog, zalgps_v2, pg_temp`,
		`with binding as materialized`, `join zalgps_v2.retention_dry_run d`, `join zalgps_v2.retention_state s`,
		`p.enabled and p.revision=a.policy_revision`, `a.approved_by=p_actor and a.approved_by is not null`,
		`a.status='approved' and a.expires_at>pg_catalog.clock_timestamp()`,
		`s.policy_revision=a.policy_revision and s.hold_revision=a.hold_revision`, `raw_window as materialized`,
		`order by p.fix_time,p.device_id,p.fingerprint limit 10001`, `count(*) from raw_window)<=10000`,
		`not exists(select 1 from zalgps_v2.legal_hold`, `not exists(select 1 from zalgps_v2.device_inbox`,
		`not exists(select 1 from zalgps_v2.position_outbox`, `pg_catalog.sha256(coalesce(pg_catalog.string_agg(`,
		`alter function zalgps_v2.retention_approval_is_eligible(uuid,text,text) owner to zalgps_functions`,
		`revoke all on function zalgps_v2.retention_approval_is_eligible(uuid,text,text) from public,zalgps_runtime,zalgps_worker,zalgps_provisioner`,
		`grant execute on function zalgps_v2.retention_approval_is_eligible(uuid,text,text) to zalgps_functions`,
	} {
		if !strings.Contains(sql, required) {
			t.Errorf("missing required pattern: %s", required)
		}
	}
	if !strings.Contains(sql, "approved_by is null or (approved_by<>'' and length(approved_by)<=256)") {
		t.Error("approved_by check must permit legacy NULL while verifier rejects it")
	}
	bodyStart := strings.Index(sql, "create function zalgps_v2.retention_approval_is_eligible")
	if bodyStart < 0 {
		t.Fatal("verifier function body not found")
	}
	bodyEnd := strings.Index(sql[bodyStart:], "$$;")
	if bodyEnd < 0 {
		t.Fatal("verifier function body terminator not found")
	}
	body := sql[bodyStart : bodyStart+bodyEnd]
	for _, forbidden := range []string{"update ", "insert ", "delete ", "truncate "} {
		if strings.Contains(body, forbidden) {
			t.Errorf("verifier function contains forbidden write: %s", forbidden)
		}
	}
}

func TestDB09ApprovalVerifier(t *testing.T) {
	ctx, p := migrationDB(t)
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, device := "tenant-"+randHex(8), "dev-"+randHex(8)
	seedTenantDevice(t, ctx, p, tenant, device)
	now := time.Now().UTC()
	for i := range 5 {
		insertPosition(t, ctx, p, tenant, device, fmt.Sprintf("%064x", i+1), now.Add(-time.Duration(i+1)*24*time.Hour))
	}
	enablePolicy(t, ctx, p, tenant, "1 day")
	actor := "approver-" + randHex(8) // Distinct from dry_run.created_by, which is "actor".
	insertApproval := func(status string, approvedAt, expiresAt time.Time, approvedBy *string) string {
		t.Helper()
		dryID, _, _, err := runDryRun(t, ctx, p, tenant, 1000)
		if err != nil {
			t.Fatal(err)
		}
		var id string
		err = p.pool.QueryRow(ctx, `INSERT INTO zalgps_v2.retention_approval
			(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,approved_at,expires_at,status,approved_by)
			SELECT gen_random_uuid(),id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,$3,$4,$5,$6
			FROM zalgps_v2.retention_dry_run WHERE id=$1 AND tenant_id=$2 RETURNING id`, dryID, tenant, approvedAt, expiresAt, status, approvedBy).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	call := func(id, requestedTenant, requestedActor string) bool {
		t.Helper()
		var eligible bool
		if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.retention_approval_is_eligible($1,$2,$3)`, id, requestedTenant, requestedActor).Scan(&eligible); err != nil {
			t.Fatal(err)
		}
		return eligible
	}
	approvedAt := time.Now().UTC()
	approval := insertApproval("approved", approvedAt, approvedAt.Add(24*time.Hour), &actor)
	if !call(approval, tenant, actor) {
		t.Fatal("valid approval rejected")
	}
	for _, tc := range []struct {
		name, status           string
		approvedAt, expiresAt  time.Time
		actor                  *string
		tenant, requestedActor string
	}{
		{"rejected", "rejected", approvedAt, approvedAt.Add(time.Hour), &actor, tenant, actor},
		{"wrong tenant", "approved", approvedAt, approvedAt.Add(time.Hour), &actor, "other-tenant", actor},
		{"wrong actor", "approved", approvedAt, approvedAt.Add(time.Hour), &actor, tenant, "other-actor"},
		{"expired", "approved", approvedAt.Add(-2 * time.Hour), approvedAt.Add(-time.Hour), &actor, tenant, actor},
		{"null actor", "approved", approvedAt, approvedAt.Add(time.Hour), nil, tenant, actor},
	} {
		id := insertApproval(tc.status, tc.approvedAt, tc.expiresAt, tc.actor)
		if call(id, tc.tenant, tc.requestedActor) {
			t.Errorf("%s approval accepted", tc.name)
		}
	}
	if call(approval, tenant, "") || call(approval, tenant, "not-the-actor") {
		t.Fatal("invalid actor accepted")
	}
	if call("00000000-0000-0000-0000-000000000000", tenant, actor) || call(approval, "", actor) {
		t.Fatal("empty approval or tenant input accepted")
	}
	var nullEligible *bool
	if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.retention_approval_is_eligible(NULL,NULL,NULL)`).Scan(&nullEligible); err != nil {
		t.Fatal(err)
	}
	if nullEligible == nil || *nullEligible {
		t.Fatalf("NULL arguments result=%v", nullEligible)
	}
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.set_retention_policy($1,false,'1 day','admin')`, tenant); err != nil {
		t.Fatal(err)
	}
	if call(approval, tenant, actor) {
		t.Fatal("disabled policy accepted")
	}
	// Candidate mutation after approval makes recorded count/digest stale.
	insertPosition(t, ctx, p, tenant, device, fmt.Sprintf("%064x", 99), now.Add(-100*24*time.Hour))
	if call(approval, tenant, actor) {
		t.Fatal("candidate drift accepted")
	}

	var before, after int64
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.retention_approval`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	_ = call(approval, tenant, actor)
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.retention_approval`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("eligibility check changed approval rows")
	}
}

func TestDB09VerifierRejectsStaleRevisions(t *testing.T) {
	ctx, p := migrationDB(t)
	defer p.Close()
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, device := "tenant-"+randHex(8), "dev-"+randHex(8)
	seedTenantDevice(t, ctx, p, tenant, device)
	enablePolicy(t, ctx, p, tenant, "365 days")
	dryID, _, _, err := runDryRun(t, ctx, p, tenant, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	actor := "actor-" + randHex(8)
	if err := p.pool.QueryRow(ctx, `INSERT INTO zalgps_v2.retention_approval
		(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,expires_at,status,approved_by)
		SELECT gen_random_uuid(),id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,clock_timestamp()+interval '1 day','approved',$2
		FROM zalgps_v2.retention_dry_run WHERE id=$1 RETURNING id`, dryID, actor).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.set_retention_policy($1,true,'730 days','actor')`, tenant); err != nil {
		t.Fatal(err)
	}
	var eligible bool
	if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.retention_approval_is_eligible($1,$2,$3)`, id, tenant, actor).Scan(&eligible); err != nil {
		t.Fatal(err)
	}
	if eligible {
		t.Fatal("stale policy revision accepted")
	}
	dryID, _, _, err = runDryRun(t, ctx, p, tenant, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.pool.QueryRow(ctx, `INSERT INTO zalgps_v2.retention_approval(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,expires_at,status,approved_by) SELECT gen_random_uuid(),id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,clock_timestamp()+interval '1 day','approved',$2 FROM zalgps_v2.retention_dry_run WHERE id=$1 RETURNING id`, dryID, actor).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.retention_approval_is_eligible($1,$2,$3)`, id, tenant, actor).Scan(&eligible); err != nil || !eligible {
		t.Fatalf("fresh approval before hold=%v err=%v", eligible, err)
	}
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.place_legal_hold($1,$2,NULL,'reason','actor')`, tenant, device); err != nil {
		t.Fatal(err)
	}
	if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.retention_approval_is_eligible($1,$2,$3)`, id, tenant, actor).Scan(&eligible); err != nil {
		t.Fatal(err)
	}
	if eligible {
		t.Fatal("stale hold revision accepted")
	}
}

func TestDB09VerifierRejectsSameCutoffAndQueueDrift(t *testing.T) {
	ctx, p := migrationDB(t)
	defer p.Close()
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, device := "tenant-"+randHex(8), "dev-"+randHex(8)
	seedTenantDevice(t, ctx, p, tenant, device)
	enablePolicy(t, ctx, p, tenant, "1 day")
	insertPosition(t, ctx, p, tenant, device, fmt.Sprintf("%064x", 1), time.Now().UTC().Add(-48*time.Hour))
	dryID, _, _, err := runDryRun(t, ctx, p, tenant, 1000)
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor-" + randHex(8)
	var id string
	if err := p.pool.QueryRow(ctx, `INSERT INTO zalgps_v2.retention_approval
		(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,expires_at,status,approved_by)
		SELECT gen_random_uuid(),id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,clock_timestamp()+interval '1 day','approved',$2
		FROM zalgps_v2.retention_dry_run WHERE id=$1 RETURNING id`, dryID, actor).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var cutoff time.Time
	if err := p.pool.QueryRow(ctx, `SELECT cutoff FROM zalgps_v2.retention_dry_run WHERE id=$1`, dryID).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	insertPosition(t, ctx, p, tenant, device, fmt.Sprintf("%064x", 2), cutoff.Add(-time.Microsecond))
	var eligible bool
	if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.retention_approval_is_eligible($1,$2,$3)`, id, tenant, actor).Scan(&eligible); err != nil {
		t.Fatal(err)
	}
	if eligible {
		t.Fatal("same-cutoff late position accepted")
	}
	dryID, _, _, err = runDryRun(t, ctx, p, tenant, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.pool.QueryRow(ctx, `INSERT INTO zalgps_v2.retention_approval
		(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,expires_at,status,approved_by)
		SELECT gen_random_uuid(),id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,clock_timestamp()+interval '1 day','approved',$2
		FROM zalgps_v2.retention_dry_run WHERE id=$1 RETURNING id`, dryID, actor).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status) SELECT tenant_id,device_id,fingerprint,1,'{}'::jsonb,'pending' FROM zalgps_v2.positions WHERE tenant_id=$1 AND device_id=$2 ORDER BY fix_time LIMIT 1`, tenant, device); err != nil {
		t.Fatal(err)
	}
	if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.retention_approval_is_eligible($1,$2,$3)`, id, tenant, actor).Scan(&eligible); err != nil {
		t.Fatal(err)
	}
	if eligible {
		t.Fatal("pending inbox candidate accepted")
	}
}

func TestDB09VerifierRejectsScanBudgetOverflow(t *testing.T) {
	ctx, p := migrationDB(t)
	defer p.Close()
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, device := "tenant-"+randHex(8), "dev-"+randHex(8)
	seedTenantDevice(t, ctx, p, tenant, device)
	enablePolicy(t, ctx, p, tenant, "365 days")
	dryID, _, _, err := runDryRun(t, ctx, p, tenant, 1000)
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor-" + randHex(8)
	var id string
	if err := p.pool.QueryRow(ctx, `INSERT INTO zalgps_v2.retention_approval
		(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,expires_at,status,approved_by)
		SELECT gen_random_uuid(),id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,clock_timestamp()+interval '1 day','approved',$2
		FROM zalgps_v2.retention_dry_run WHERE id=$1 RETURNING id`, dryID, actor).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var cutoff time.Time
	if err := p.pool.QueryRow(ctx, `SELECT cutoff FROM zalgps_v2.retention_dry_run WHERE id=$1`, dryID).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) SELECT $1,$2,pg_catalog.sha256(pg_catalog.int4send(i)), $3::timestamptz - i * interval '1 microsecond', $3::timestamptz, 1, 2 FROM generate_series(1,10001) i`, tenant, device, cutoff); err != nil {
		t.Fatal(err)
	}
	var eligible bool
	if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.retention_approval_is_eligible($1,$2,$3)`, id, tenant, actor).Scan(&eligible); err != nil {
		t.Fatal(err)
	}
	if eligible {
		t.Fatal("scan budget overflow accepted")
	}
}

func TestDB09ApprovalVerifierACL(t *testing.T) {
	ctx, p := migrationDB(t)
	defer p.Close()
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"zalgps_runtime", "zalgps_worker", "zalgps_provisioner"} {
		var has bool
		if err := p.pool.QueryRow(ctx, `SELECT pg_catalog.has_function_privilege($1,'zalgps_v2.retention_approval_is_eligible(uuid,text,text)','EXECUTE')`, role).Scan(&has); err != nil {
			t.Fatal(err)
		}
		if has {
			t.Errorf("%s has verifier EXECUTE", role)
		}
	}
	var publicExec, functionExec, secdef bool
	if err := p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_proc f CROSS JOIN LATERAL pg_catalog.aclexplode(f.proacl) a WHERE f.oid='zalgps_v2.retention_approval_is_eligible(uuid,text,text)'::pg_catalog.regprocedure AND a.grantee=0 AND a.privilege_type='EXECUTE'), pg_catalog.has_function_privilege('zalgps_functions','zalgps_v2.retention_approval_is_eligible(uuid,text,text)','EXECUTE'), prosecdef FROM pg_catalog.pg_proc WHERE oid='zalgps_v2.retention_approval_is_eligible(uuid,text,text)'::pg_catalog.regprocedure`).Scan(&publicExec, &functionExec, &secdef); err != nil {
		t.Fatal(err)
	}
	if publicExec || !functionExec || !secdef {
		t.Fatalf("public=%v functions=%v security_definer=%v", publicExec, functionExec, secdef)
	}
	var config []string
	if err := p.pool.QueryRow(ctx, `SELECT proconfig FROM pg_catalog.pg_proc WHERE oid='zalgps_v2.retention_approval_is_eligible(uuid,text,text)'::pg_catalog.regprocedure`).Scan(&config); err != nil {
		t.Fatal(err)
	}
	if len(config) != 1 || config[0] != "search_path=pg_catalog, zalgps_v2, pg_temp" {
		t.Fatalf("search_path=%v", config)
	}
	var owner string
	if err := p.pool.QueryRow(ctx, `SELECT pg_catalog.pg_get_userbyid(proowner) FROM pg_catalog.pg_proc WHERE proname='retention_approval_is_eligible' AND pronamespace=pg_catalog.to_regnamespace('zalgps_v2')`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != "zalgps_functions" {
		t.Fatalf("owner=%s", owner)
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x", b)
}
