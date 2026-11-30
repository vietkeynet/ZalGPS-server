// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Fresh disposable DB per test: migrations 1..7 by hand, then 0008 via engine.
// No consume_retention_approval: intentionally removed from the product.

func applyThroughSeven(t *testing.T, ctx context.Context, p *Postgres) []migration {
	t.Helper()
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) < 8 {
		t.Fatalf("expected at least 8 migrations, got %d", len(ms))
	}
	if _, err = p.pool.Exec(ctx, "CREATE SCHEMA zalgps_v2"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, ledgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms[:7] {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}
	return ms
}

func seedTenantDevice(t *testing.T, ctx context.Context, p *Postgres, tenant, device string) {
	t.Helper()
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES($1) ON CONFLICT DO NOTHING`, tenant); err != nil {
		t.Fatal(err)
	}
	token := sha256.Sum256([]byte(tenant + "\x00" + device))
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, tenant, device, token[:]); err != nil {
		t.Fatal(err)
	}
	var exists bool
	if err := p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM zalgps_v2.devices WHERE tenant_id=$1 AND device_id=$2)`, tenant, device).Scan(&exists); err != nil || !exists {
		t.Fatalf("scoped device row missing for tenant=%q device=%q: %v", tenant, device, err)
	}
}

func insertPosition(t *testing.T, ctx context.Context, p *Postgres, tenant, device, fingerprintHex string, fixTime time.Time) {
	t.Helper()
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES($1,$2,decode($3,'hex'),$4,$4,1,2)`, tenant, device, fingerprintHex, fixTime); err != nil {
		t.Fatal(err)
	}
}

func enablePolicy(t *testing.T, ctx context.Context, p *Postgres, tenant string, age string) {
	t.Helper()
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.set_retention_policy($1,true,$2::interval,'actor')`, tenant, age); err != nil {
		t.Fatal(err)
	}
}

func runDryRun(t *testing.T, ctx context.Context, p *Postgres, tenant string, bound int) (id string, count int64, digest []byte, err error) {
	t.Helper()
	err = p.pool.QueryRow(ctx, `SELECT * FROM zalgps_v2.run_retention_dry_run($1,$2,'actor')`, tenant, bound).Scan(&id, &count, &digest)
	return
}

func expectDryRunError(t *testing.T, ctx context.Context, p *Postgres, tenant string, bound int, want string) {
	t.Helper()
	_, _, _, err := runDryRun(t, ctx, p, tenant, bound)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected error containing %q, got: %v", want, err)
	}
}

func dryRunRowCount(t *testing.T, ctx context.Context, p *Postgres, tenant string) int64 {
	var n int64
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.retention_dry_run WHERE tenant_id=$1`, tenant).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDB08FreshAllMigrations(t *testing.T) {
	ctx, p := migrationDB(t)
	ms := applyThroughSeven(t, ctx, p)
	if err := p.Migrate(ctx); err != nil {
		t.Fatalf("fresh migration to 0008: %v", err)
	}
	if err := p.CheckSchema(ctx); err != nil {
		t.Fatalf("CheckSchema after 0008: %v", err)
	}
	var n int
	if err := p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.schema_migrations").Scan(&n); err != nil || n != len(ms) {
		t.Fatalf("ledger count=%d err=%v", n, err)
	}
}

func TestDB08UpgradeFromV7(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "upg-tenant", "dev1")
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('upg-tenant','dev1',decode(repeat('aa',32),'hex'),'2020-01-01','2020-01-01',1,2)`); err != nil {
		t.Fatal(err)
	}
	if err := p.Migrate(ctx); err != nil {
		t.Fatalf("upgrade from v7: %v", err)
	}
	if err := p.CheckSchema(ctx); err != nil {
		t.Fatalf("CheckSchema after upgrade: %v", err)
	}
	var n int
	err := p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id='upg-tenant'`).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("seeded positions after upgrade count=%d err=%v", n, err)
	}
}

func TestDB08PolicyValidationRejectsBadInputs(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	for _, input := range []struct {
		age   any
		actor any
		want  string
	}{
		{"4000 days", "actor", "retention age must be positive and at most 10 years"},
		{nil, "actor", "retention age must be positive and at most 10 years"},
		{"-1 day", "actor", "retention age must be positive and at most 10 years"},
		{"1 day", "", "invalid actor"},
		{"1 day", strings.Repeat("a", 257), "invalid actor"},
	} {
		var revision int64
		err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.set_retention_policy('tenant1',true,$1::interval,$2)`, input.age, input.actor).Scan(&revision)
		if err == nil || !strings.Contains(err.Error(), input.want) {
			t.Fatalf("expected error containing %q, got: %v", input.want, err)
		}
	}
	var stateCount, policyCount int
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.retention_state WHERE tenant_id='tenant1'`).Scan(&stateCount); err != nil {
		t.Fatal(err)
	}
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.retention_policy WHERE tenant_id='tenant1'`).Scan(&policyCount); err != nil {
		t.Fatal(err)
	}
	if stateCount != 0 || policyCount != 0 {
		t.Fatalf("failed policy calls changed state: state_count=%d policy_count=%d", stateCount, policyCount)
	}
	enablePolicy(t, ctx, p, "tenant1", "1 day")
	var revision int64
	var enabled bool
	if err := p.pool.QueryRow(ctx, `SELECT s.policy_revision,p.enabled FROM zalgps_v2.retention_state s JOIN zalgps_v2.retention_policy p USING(tenant_id) WHERE s.tenant_id='tenant1'`).Scan(&revision, &enabled); err != nil {
		t.Fatal(err)
	}
	if revision != 1 || !enabled {
		t.Fatalf("lazy policy initialization: revision=%d enabled=%v", revision, enabled)
	}
}

func TestDB08RetentionDisabledRejectsDryRun(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// No retention_state row: dry run must fail closed.
	expectDryRunError(t, ctx, p, "tenant1", 10, "retention state not found")
	// retention_dry_run row must not exist for tenant1
	if n := dryRunRowCount(t, ctx, p, "tenant1"); n != 0 {
		t.Fatalf("expected no dry_run rows for unknown tenant, got %d", n)
	}

	// retention_state exists but no policy row -> disabled.
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.retention_state(tenant_id) VALUES('tenant1')`); err != nil {
		t.Fatal(err)
	}
	expectDryRunError(t, ctx, p, "tenant1", 10, "retention disabled")

	// Policy exists but disabled -> disabled.
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.retention_policy(tenant_id,enabled,retention_age,revision) VALUES('tenant1',false,'365 days',1)`); err != nil {
		t.Fatal(err)
	}
	expectDryRunError(t, ctx, p, "tenant1", 10, "retention disabled")
	if n := dryRunRowCount(t, ctx, p, "tenant1"); n != 0 {
		t.Fatalf("expected no dry_run rows while disabled, got %d", n)
	}
}

func TestDB08TenantScopedCandidateCount(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	seedTenantDevice(t, ctx, p, "tenant2", "dev2")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	enablePolicy(t, ctx, p, "tenant1", "365 days")
	enablePolicy(t, ctx, p, "tenant2", "365 days")

	old := time.Date(2020, 1, 15, 12, 0, 0, 0, time.UTC)
	insertPosition(t, ctx, p, "tenant1", "dev1", strings.Repeat("aa", 32), old)
	insertPosition(t, ctx, p, "tenant2", "dev2", strings.Repeat("bb", 32), old)

	// tenant1 dry run must only see tenant1's candidate.
	id, count, digest, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("tenant1 candidate_count=%d, want 1", count)
	}
	// Digest must encode tenant1 identity, not tenant2's.
	want := canonicalDigest(t, [][3]string{{"tenant1", "dev1", strings.Repeat("aa", 32)}})
	if string(digest) != string(want) {
		t.Fatalf("digest mismatch: got %x want %x", digest, want)
	}
	// Evidence row exists and is bound to tenant1.

	var tenant string
	if err := p.pool.QueryRow(ctx, `SELECT tenant_id FROM zalgps_v2.retention_dry_run WHERE id=$1`, id).Scan(&tenant); err != nil || tenant != "tenant1" {
		t.Fatalf("dry_run tenant=%q err=%v", tenant, err)
	}
}

func TestDB08PendingInboxAndOutboxExcluded(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	enablePolicy(t, ctx, p, "tenant1", "365 days")
	var stateCount int
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.retention_state WHERE tenant_id='tenant1'`).Scan(&stateCount); err != nil || stateCount != 1 {
		t.Fatalf("retention state count=%d err=%v", stateCount, err)
	}
	old := time.Date(2020, 1, 15, 12, 0, 0, 0, time.UTC)
	fpPending := strings.Repeat("aa", 32)
	fpOutbox := strings.Repeat("bb", 32)
	fpCompleted := strings.Repeat("cc", 32)
	for _, fp := range []string{fpPending, fpOutbox, fpCompleted} {
		insertPosition(t, ctx, p, "tenant1", "dev1", fp, old)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status) VALUES
		('tenant1','dev1',decode($1,'hex'),1,'{}','pending'),
		('tenant1','dev1',decode($2,'hex'),2,'{}','completed'),
		('tenant1','dev1',decode($3,'hex'),3,'{}','completed')`, fpPending, fpCompleted, fpOutbox); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.position_outbox(tenant_id,device_id,inbox_event_id,accepted_seq,position_id,status) VALUES
		('tenant1','dev1',decode($1,'hex'),2,decode($1,'hex'),'completed'),
		('tenant1','dev1',decode($2,'hex'),3,decode($2,'hex'),'pending')`, fpCompleted, fpOutbox); err != nil {
		t.Fatal(err)
	}
	_, count, digest, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("candidate_count=%d, want only completed identity", count)
	}
	want := canonicalDigest(t, [][3]string{{"tenant1", "dev1", fpCompleted}})
	if string(digest) != string(want) {
		t.Fatalf("digest mismatch: got %x want %x", digest, want)
	}
}

func TestDB08HoldPrecedenceInDryRun(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	seedTenantDevice(t, ctx, p, "tenant1", "dev2")
	enablePolicy(t, ctx, p, "tenant1", "365 days")

	old := time.Date(2020, 1, 15, 12, 0, 0, 0, time.UTC)
	fpA := strings.Repeat("aa", 32)
	fpB := strings.Repeat("bb", 32)
	fpC := strings.Repeat("cc", 32)
	insertPosition(t, ctx, p, "tenant1", "dev1", fpA, old)
	insertPosition(t, ctx, p, "tenant1", "dev2", fpB, old)
	insertPosition(t, ctx, p, "tenant1", "dev2", fpC, old)

	// Whole-device hold on dev1.
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.place_legal_hold('tenant1','dev1',NULL,'whole device','actor')`); err != nil {
		t.Fatal(err)
	}
	// Fingerprint hold on fpB.
	fpBytes, err := hex.DecodeString(fpB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.place_legal_hold('tenant1','dev2',$1,'fingerprint hold','actor')`, fpBytes); err != nil {
		t.Fatal(err)
	}

	// Unheld candidate: fpC only.
	_, count, digest, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("held candidates must be excluded: candidate_count=%d, want 1", count)
	}
	want := canonicalDigest(t, [][3]string{{"tenant1", "dev2", fpC}})
	if string(digest) != string(want) {
		t.Fatalf("digest mismatch: got %x want %x", digest, want)
	}

	// Hold revisions recorded on the dry run: hold_revision should be 2.
	var holdRevision int64
	if err := p.pool.QueryRow(ctx, `SELECT hold_revision FROM zalgps_v2.retention_dry_run ORDER BY created_at DESC LIMIT 1`).Scan(&holdRevision); err != nil || holdRevision != 2 {
		t.Fatalf("hold_revision=%d err=%v", holdRevision, err)
	}
}

func TestDB08BoundCap(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	enablePolicy(t, ctx, p, "tenant1", "365 days")

	old := time.Date(2020, 1, 15, 12, 0, 0, 0, time.UTC)
	for i := range 2 {
		insertPosition(t, ctx, p, "tenant1", "dev1", fmt.Sprintf("%064x", i+1), old)
	}

	// Exactly at bound succeeds.
	_, count, _, err := runDryRun(t, ctx, p, "tenant1", 2)
	if err != nil {
		t.Fatalf("bound=2 with 2 candidates: %v", err)
	}
	if count != 2 {
		t.Fatalf("candidate_count=%d, want 2", count)
	}
	var truncated bool
	if err := p.pool.QueryRow(ctx, `SELECT truncated FROM zalgps_v2.retention_dry_run WHERE candidate_count=2`).Scan(&truncated); err != nil || truncated {
		t.Fatalf("truncated=%v err=%v", truncated, err)
	}

	// NULL and oversized bounds fail validation before inserting dry-run evidence.
	var nullBoundErr error
	var nullID string
	var nullCount int64
	var nullDigest []byte
	nullBoundErr = p.pool.QueryRow(ctx, `SELECT * FROM zalgps_v2.run_retention_dry_run('tenant1',NULL,'actor')`).Scan(&nullID, &nullCount, &nullDigest)
	if nullBoundErr == nil || !strings.Contains(nullBoundErr.Error(), "invalid candidate bound") {
		t.Fatalf("expected error containing %q, got: %v", "invalid candidate bound", nullBoundErr)
	}
	if n := dryRunRowCount(t, ctx, p, "tenant1"); n != 1 {
		t.Fatalf("expected exactly 1 dry_run row after NULL bound failure, got %d", n)
	}
	expectDryRunError(t, ctx, p, "tenant1", 100001, "invalid candidate bound")
	if n := dryRunRowCount(t, ctx, p, "tenant1"); n != 1 {
		t.Fatalf("expected exactly 1 dry_run row after oversized bound failure, got %d", n)
	}

	expectDryRunError(t, ctx, p, "tenant1", 1, "candidate bound exceeded")
	if n := dryRunRowCount(t, ctx, p, "tenant1"); n != 1 {
		t.Fatalf("expected exactly 1 dry_run row (from bound=2), got %d", n)
	}
	var digestAtBound1 []byte
	err = p.pool.QueryRow(ctx, `SELECT candidate_digest FROM zalgps_v2.retention_dry_run WHERE candidate_count=1`).Scan(&digestAtBound1)
	if err == pgx.ErrNoRows {
		// ok: no evidence row from the failed run
	} else if err != nil {
		t.Fatal(err)
	} else {
		t.Fatal("failed dry run left evidence row")
	}
}

func TestDB08RawScanBudgetFailsBeforeEvidence(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	enablePolicy(t, ctx, p, "tenant1", "365 days")
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude)
		SELECT 'tenant1','dev1',pg_catalog.sha256(pg_catalog.int4send(i)),'2020-01-15','2020-01-15',1,2 FROM generate_series(1,10001) i`); err != nil {
		t.Fatal(err)
	}
	expectDryRunError(t, ctx, p, "tenant1", 100000, "scan budget exceeded")
	if n := dryRunRowCount(t, ctx, p, "tenant1"); n != 0 {
		t.Fatalf("scan-budget failure left evidence rows: %d", n)
	}
}

func TestDB08StableDigest(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	enablePolicy(t, ctx, p, "tenant1", "365 days")

	old := time.Date(2020, 1, 15, 12, 0, 0, 0, time.UTC)
	fp1 := strings.Repeat("aa", 32)
	fp2 := strings.Repeat("bb", 32)
	insertPosition(t, ctx, p, "tenant1", "dev1", fp1, old)
	insertPosition(t, ctx, p, "tenant1", "dev1", fp2, old)

	id1, count1, digest1, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if count1 != 2 {
		t.Fatalf("candidate_count=%d, want 2", count1)
	}
	want := canonicalDigest(t, [][3]string{{"tenant1", "dev1", fp1}, {"tenant1", "dev1", fp2}})
	if string(digest1) != string(want) {
		t.Fatalf("digest mismatch: got %x want %x", digest1, want)
	}

	// Repeat run over unchanged state: same digest, same count.
	_, count2, digest2, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if count1 != count2 || string(digest1) != string(digest2) {
		t.Fatalf("digest not stable: (%d,%x) vs (%d,%x)", count1, digest1, count2, digest2)
	}

	// Both runs recorded with same digest value; ids differ.
	var n int
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.retention_dry_run WHERE candidate_digest=$1`, digest1).Scan(&n); err != nil || n != 2 {
		t.Fatalf("expected 2 dry_run rows with same digest, got %d err=%v", n, err)
	}
	if id1 == "" {
		t.Fatal("expected non-empty dry-run id")
	}
}

func TestDB08PolicyRevisionStaleBinding(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	rev1 := enablePolicyGetRevision(t, ctx, p, "tenant1", "365 days")
	if rev1 != 1 {
		t.Fatalf("first policy revision=%d, want 1", rev1)
	}

	// Update policy: revision must bump.
	rev2 := enablePolicyGetRevision(t, ctx, p, "tenant1", "730 days")
	if rev2 != 2 {
		t.Fatalf("second policy revision=%d, want 2", rev2)
	}
	var storedRev int64
	if err := p.pool.QueryRow(ctx, `SELECT revision FROM zalgps_v2.retention_policy WHERE tenant_id='tenant1'`).Scan(&storedRev); err != nil || storedRev != 2 {
		t.Fatalf("retention_policy.revision=%d err=%v", storedRev, err)
	}

	// Dry run binds the revision at run time.
	id, _, _, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil {
		t.Fatal(err)
	}
	var boundRev int64
	if err := p.pool.QueryRow(ctx, `SELECT policy_revision FROM zalgps_v2.retention_dry_run WHERE id=$1`, id).Scan(&boundRev); err != nil || boundRev != 2 {
		t.Fatalf("dry run bound policy_revision=%d err=%v", boundRev, err)
	}

	// Bump policy again: any evidence bound to old revision is stale by construction.
	enablePolicyGetRevision(t, ctx, p, "tenant1", "1095 days")
	var currentRev int64
	if err := p.pool.QueryRow(ctx, `SELECT policy_revision FROM zalgps_v2.retention_state WHERE tenant_id='tenant1'`).Scan(&currentRev); err != nil || currentRev != 3 {
		t.Fatalf("retention_state.policy_revision=%d err=%v", currentRev, err)
	}
	var boundAfter int64
	if err := p.pool.QueryRow(ctx, `SELECT policy_revision FROM zalgps_v2.retention_dry_run WHERE id=$1`, id).Scan(&boundAfter); err != nil || boundAfter != 2 {
		t.Fatalf("old dry run binding must stay at revision 2, got %d err=%v", boundAfter, err)
	}

	// Disabled rejects further dry runs; revision is not bumped by a failed run.
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.set_retention_policy('tenant1',false,'1095 days','actor')`); err != nil {
		t.Fatal(err)
	}
	var stateRev int64
	if err := p.pool.QueryRow(ctx, `SELECT policy_revision FROM zalgps_v2.retention_state WHERE tenant_id='tenant1'`).Scan(&stateRev); err != nil || stateRev != 4 {
		t.Fatalf("after disable policy_revision=%d err=%v", stateRev, err)
	}
	expectDryRunError(t, ctx, p, "tenant1", 10, "retention disabled")
	var boundAfterDisable int64
	if err := p.pool.QueryRow(ctx, `SELECT policy_revision FROM zalgps_v2.retention_dry_run WHERE id=$1`, id).Scan(&boundAfterDisable); err != nil || boundAfterDisable != 2 {
		t.Fatalf("failed run must not create evidence: binding still at %d err=%v", boundAfterDisable, err)
	}
	if n := dryRunRowCount(t, ctx, p, "tenant1"); n != 1 {
		t.Fatalf("failed run must not add evidence: rows=%d", n)
	}
}

func TestDB08ExpiredApprovalSchemaConstraint(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	enablePolicy(t, ctx, p, "tenant1", "365 days")
	id, _, _, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil {
		t.Fatal(err)
	}

	// Read bound values.
	var policyRev, holdRev int64
	var cutoff time.Time
	var scope string
	var candCount int64
	var candDigest []byte
	if err := p.pool.QueryRow(ctx, `SELECT policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest FROM zalgps_v2.retention_dry_run WHERE id=$1`, id).Scan(&policyRev, &holdRev, &cutoff, &scope, &candCount, &candDigest); err != nil {
		t.Fatal(err)
	}

	// Approval with exact binding inserts fine.
	approvalID := "11111111-1111-1111-1111-111111111111"
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.retention_approval(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,expires_at)
		VALUES($1,$2,'tenant1',$3,$4,$5,$6,$7,$8,'2030-01-01')`, approvalID, id, policyRev, holdRev, cutoff, scope, candCount, candDigest); err != nil {
		t.Fatal(err)
	}

	// Duplicate approval for the same dry run: dry_run_id UNIQUE must reject.
	approvalID2 := "22222222-2222-2222-2222-222222222222"
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.retention_approval(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,expires_at)
		VALUES($1,$2,'tenant1',$3,$4,$5,$6,$7,$8,'2030-01-01')`, approvalID2, id, policyRev, holdRev, cutoff, scope, candCount, candDigest); err == nil {
		t.Fatal("duplicate approval for same dry run accepted")
	}

	// Altered binding: any exact-bound FK mismatch must reject.
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.retention_approval(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,expires_at)
		VALUES($1,$2,'tenant1',$3,$4,$5,$6,$7,$8,'2030-01-01')`, "33333333-3333-3333-3333-333333333333", id, policyRev+1, holdRev, cutoff, scope, candCount, candDigest); err == nil {
		t.Fatal("approval with altered policy_revision accepted")
	}

	// expires_at must be after approved_at.
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.retention_approval(id,dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest,expires_at)
		VALUES($1,$2,'tenant1',$3,$4,$5,$6,$7,$8,'2020-01-01')`, "44444444-4444-4444-4444-444444444444", id, policyRev, holdRev, cutoff, scope, candCount, candDigest); err == nil {
		t.Fatal("approval with expires_at before approved_at accepted")
	}
}

func TestDB08TelemetryTablesUnchanged(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	enablePolicy(t, ctx, p, "tenant1", "365 days")

	old := time.Date(2020, 1, 15, 12, 0, 0, 0, time.UTC)
	fp := strings.Repeat("aa", 32)
	insertPosition(t, ctx, p, "tenant1", "dev1", fp, old)

	before := telemetryCounts(t, ctx, p)

	// Full non-destructive surface: policy ops, holds, dry runs.
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.place_legal_hold('tenant1','dev1',NULL,'hold','actor')`); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := runDryRun(t, ctx, p, "tenant1", 10); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.set_retention_policy('tenant1',true,'730 days','actor')`); err != nil {
		t.Fatal(err)
	}

	after := telemetryCounts(t, ctx, p)

	// Telemetry tables must be byte-for-byte identical in count.
	for _, tbl := range []string{"positions", "positions_legacy", "event_registry", "device_inbox", "position_outbox", "latest_state"} {
		if before[tbl] != after[tbl] {
			t.Fatalf("%s count changed: before=%d after=%d", tbl, before[tbl], after[tbl])
		}
	}
}
func TestDB08EffectiveACLNegative(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	tables := []string{"retention_state", "retention_policy", "legal_hold", "legal_hold_event", "retention_dry_run", "retention_approval"}
	functions := []string{
		"zalgps_v2.place_legal_hold(text,text,bytea,text,text)",
		"zalgps_v2.release_legal_hold(text,uuid,text,text)",
		"zalgps_v2.set_retention_policy(text,boolean,interval,text)",
		"zalgps_v2.run_retention_dry_run(text,integer,text)",
	}
	for _, role := range []string{"zalgps_runtime", "zalgps_worker", "zalgps_provisioner"} {
		for _, function := range functions {
			var allowed bool
			if err := p.pool.QueryRow(ctx, `SELECT pg_catalog.has_function_privilege($1,$2,'EXECUTE')`, role, function).Scan(&allowed); err != nil || allowed {
				t.Fatalf("%s EXECUTE on %s=%v err=%v", role, function, allowed, err)
			}
		}
		for _, table := range tables {
			var allowed bool
			if err := p.pool.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege($1,'zalgps_v2.'||$2,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')`, role, table).Scan(&allowed); err != nil || allowed {
				t.Fatalf("%s privileges on %s=%v err=%v", role, table, allowed, err)
			}
		}
	}
	for _, function := range functions {
		var publicAllowed bool
		if err := p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a WHERE a.grantee=0) FROM pg_catalog.pg_proc p WHERE p.oid=pg_catalog.to_regprocedure($1)`, function).Scan(&publicAllowed); err != nil || publicAllowed {
			t.Fatalf("PUBLIC EXECUTE on %s=%v err=%v", function, publicAllowed, err)
		}
	}
	for _, table := range tables {
		var publicAllowed bool
		if err := p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0) FROM pg_catalog.pg_class c WHERE c.oid=pg_catalog.to_regclass('zalgps_v2.'||$1)`, table).Scan(&publicAllowed); err != nil || publicAllowed {
			t.Fatalf("PUBLIC privileges on %s=%v err=%v", table, publicAllowed, err)
		}
	}

	var canLogin, currentIsFunctions bool
	if err := p.pool.QueryRow(ctx, `SELECT rolcanlogin FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions'`).Scan(&canLogin); err != nil || canLogin {
		t.Fatalf("zalgps_functions rolcanlogin=%v err=%v", canLogin, err)
	}
	if err := p.pool.QueryRow(ctx, `SELECT current_user='zalgps_functions'`).Scan(&currentIsFunctions); err != nil || currentIsFunctions {
		t.Fatalf("test session unexpectedly runs as zalgps_functions: %v err=%v", currentIsFunctions, err)
	}
}

func TestDB08HoldAndCandidateEvidenceBindings(t *testing.T) {
	ctx, p := migrationDB(t)
	applyThroughSeven(t, ctx, p)
	seedTenantDevice(t, ctx, p, "tenant1", "dev1")
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	enablePolicy(t, ctx, p, "tenant1", "365 days")
	old := time.Date(2020, 1, 15, 12, 0, 0, 0, time.UTC)
	insertPosition(t, ctx, p, "tenant1", "dev1", strings.Repeat("aa", 32), old)

	firstID, firstCount, firstDigest, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil || firstCount != 1 {
		t.Fatalf("first dry run count=%d err=%v", firstCount, err)
	}
	var firstHoldRevision int64
	if err := p.pool.QueryRow(ctx, `SELECT hold_revision FROM zalgps_v2.retention_dry_run WHERE id=$1`, firstID).Scan(&firstHoldRevision); err != nil || firstHoldRevision != 0 {
		t.Fatalf("initial hold_revision=%d err=%v", firstHoldRevision, err)
	}
	var holdID string
	if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.place_legal_hold('tenant1','dev1',NULL,'hold','actor')`).Scan(&holdID); err != nil {
		t.Fatal(err)
	}
	var holdRevision int64
	if err := p.pool.QueryRow(ctx, `SELECT hold_revision FROM zalgps_v2.retention_state WHERE tenant_id='tenant1'`).Scan(&holdRevision); err != nil || holdRevision != 1 {
		t.Fatalf("hold_revision after place=%d err=%v", holdRevision, err)
	}
	secondID, _, _, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil {
		t.Fatal(err)
	}
	var secondHoldRevision int64
	if err := p.pool.QueryRow(ctx, `SELECT hold_revision FROM zalgps_v2.retention_dry_run WHERE id=$1`, secondID).Scan(&secondHoldRevision); err != nil || secondHoldRevision != 1 {
		t.Fatalf("second dry-run hold_revision=%d err=%v", secondHoldRevision, err)
	}
	if _, err := p.pool.Exec(ctx, `SELECT zalgps_v2.release_legal_hold('tenant1',$1::uuid,'release','actor')`, holdID); err != nil {
		t.Fatal(err)
	}
	var currentHoldRevision, staleBinding int64
	if err := p.pool.QueryRow(ctx, `SELECT hold_revision FROM zalgps_v2.retention_state WHERE tenant_id='tenant1'`).Scan(&currentHoldRevision); err != nil || currentHoldRevision != 2 {
		t.Fatalf("hold_revision after release=%d err=%v", currentHoldRevision, err)
	}
	if err := p.pool.QueryRow(ctx, `SELECT hold_revision FROM zalgps_v2.retention_dry_run WHERE id=$1`, secondID).Scan(&staleBinding); err != nil || staleBinding != 1 {
		t.Fatalf("old dry-run hold_revision changed to %d err=%v", staleBinding, err)
	}

	insertPosition(t, ctx, p, "tenant1", "dev1", strings.Repeat("bb", 32), old)
	thirdID, thirdCount, thirdDigest, err := runDryRun(t, ctx, p, "tenant1", 10)
	if err != nil || thirdCount != 2 {
		t.Fatalf("third dry run count=%d err=%v", thirdCount, err)
	}
	if string(thirdDigest) == string(firstDigest) {
		t.Fatal("candidate digest unchanged after inserting a candidate")
	}
	var boundCount int64
	var boundDigest []byte
	if err := p.pool.QueryRow(ctx, `SELECT hold_revision,candidate_count,candidate_digest FROM zalgps_v2.retention_dry_run WHERE id=$1`, thirdID).Scan(&staleBinding, &boundCount, &boundDigest); err != nil || staleBinding != 2 || boundCount != 2 || string(boundDigest) != string(thirdDigest) {
		t.Fatalf("third dry-run binding hold_revision=%d count=%d digest_match=%v err=%v", staleBinding, boundCount, string(boundDigest) == string(thirdDigest), err)
	}
}

func enablePolicyGetRevision(t *testing.T, ctx context.Context, p *Postgres, tenant string, age string) int64 {
	t.Helper()
	var rev int64
	if err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.set_retention_policy($1,true,$2::interval,'actor')`, tenant, age).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	return rev
}

func telemetryCounts(t *testing.T, ctx context.Context, p *Postgres) map[string]int64 {
	t.Helper()
	tables := []string{"positions", "positions_legacy", "event_registry", "device_inbox", "position_outbox", "latest_state"}
	out := make(map[string]int64, len(tables))
	for _, tbl := range tables {
		var n int64
		if err := p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2."+tbl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[tbl] = n
	}
	return out
}

// canonicalDigest mirrors the migration's SHA-256 encoding exactly:
// per record, 4-byte big-endian length-prefixed fields in order
// tenant|device|lowercase fingerprint hex|UTC ISO-8601 microsecond time.
func canonicalDigest(t *testing.T, records [][3]string) []byte {
	t.Helper()
	h := sha256.New()
	for _, r := range records {
		tenant, device, fpHex := r[0], r[1], r[2]
		fixISO := "2020-01-15T12:00:00.000000Z"
		for _, field := range []string{tenant, device, fpHex, fixISO} {
			var lenBuf [4]byte
			binary.BigEndian.PutUint32(lenBuf[:], uint32(len(field)))
			h.Write(lenBuf[:])
			h.Write([]byte(field))
		}
	}
	return h.Sum(nil)
}
