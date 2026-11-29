package storage

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

func TestDB06EventRegistryMigrationFreshAndSeed(t *testing.T) {
	ctx, p := migrationDB(t)
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, "CREATE SCHEMA zalgps_v2"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, ledgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms[:5] {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('registry-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('registry-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('registry-test','device',decode(repeat('02',32),'hex'),now(),now(),1,2)`); err != nil {
		t.Fatal(err)
	}
	for i, status := range []string{"pending", "completed", "quarantined"} {
		fp := strings.Repeat(strings.ToLower(string(rune('3'+i))), 64)
		if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status) VALUES('registry-test','device',decode($1,'hex'),$2,jsonb_build_object('fix_time',now(),'received_at',now(),'latitude',1,'longitude',2),$3)`, fp, i+1, status); err != nil {
			t.Fatal(err)
		}

	}
	if err = p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.event_registry").Scan(&n); err != nil || n != 4 {
		t.Fatalf("seeded registry rows=%d err=%v", n, err)
	}
	var rls, force bool
	if err = p.pool.QueryRow(ctx, `SELECT relrowsecurity,relforcerowsecurity FROM pg_catalog.pg_class WHERE oid='zalgps_v2.event_registry'::regclass`).Scan(&rls, &force); err != nil || !rls || !force {
		t.Fatalf("registry RLS: enabled=%v forced=%v err=%v", rls, force, err)
	}
}

func TestDB06SeedBothSourceWhenPositionsAndInboxExist(t *testing.T) {
	ctx, p := migrationDB(t)
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, "CREATE SCHEMA zalgps_v2"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, ledgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms[:5] {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('both-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('both-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}
	fp := strings.Repeat("aa", 32)
	if _, err = p.pool.Exec(ctx, `WITH ts AS MATERIALIZED (SELECT clock_timestamp() AS t),
 position_row AS (
  INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude)
  SELECT 'both-test','device',decode($1,'hex'),t,t,1,2 FROM ts RETURNING fix_time,received_at
 )
 INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status)
 SELECT 'both-test','device',decode($1,'hex'),1,jsonb_build_object('fix_time',fix_time,'received_at',received_at,'latitude',1,'longitude',2),'pending' FROM position_row`, fp); err != nil {
		t.Fatal(err)
	}
	if err = p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var src string
	if err := p.pool.QueryRow(ctx, "SELECT source FROM zalgps_v2.event_registry WHERE tenant_id='both-test'").Scan(&src); err != nil || src != "both" {
		t.Fatalf("expected source='both' when positions and inbox both exist, got %s %v", src, err)
	}
}

func TestDB06SeedAllowsSameFingerprintAcrossTenants(t *testing.T) {
	ctx, p := migrationDB(t)
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, "CREATE SCHEMA zalgps_v2"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, ledgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms[:5] {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('seed-a'),('seed-b'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('seed-a','device',decode(repeat('01',32),'hex')),('seed-b','device',decode(repeat('02',32),'hex'))`); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('seed-a','device',decode(repeat('09',32),'hex'),now(),now(),1,2),('seed-b','device',decode(repeat('09',32),'hex'),now(),now(),3,4)`); err != nil {
		t.Fatal(err)
	}
	if err = p.Migrate(ctx); err != nil {
		t.Fatalf("migration must allow scoped duplicate fingerprint: %v", err)
	}
	var n int
	if err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.event_registry WHERE fingerprint=decode(repeat('09',32),'hex')").Scan(&n); err != nil || n != 2 {
		t.Fatalf("expected two scoped registry rows, got %d %v", n, err)
	}
}
func TestDB06RuntimeAndWorkerHaveNoRegistryAccess(t *testing.T) {
	dbs := roleTestDB(t)
	if err := dbs.runtime.CheckRuntimeSchema(dbs.ctx); err != nil {
		t.Fatal(err)
	}
	if err := dbs.worker.CheckWorkerSchema(dbs.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := dbs.runtime.pool.Exec(dbs.ctx, "SELECT * FROM zalgps_v2.event_registry"); err == nil {
		t.Fatal("runtime has direct event_registry access")
	}
	if _, err := dbs.worker.pool.Exec(dbs.ctx, "SELECT * FROM zalgps_v2.event_registry"); err == nil {
		t.Fatal("worker has direct event_registry access")
	}
}
func TestDB06InconsistentScopedKeyRejected(t *testing.T) {
	ctx, p := migrationDB(t)
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, "CREATE SCHEMA zalgps_v2"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, ledgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms[:5] {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('inconsistent-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('inconsistent-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}
	fp := strings.Repeat("cd", 32)
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('inconsistent-test','device',decode($1,'hex'),now(),now(),1,2)`, fp); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status) VALUES('inconsistent-test','device',decode($1,'hex'),1,jsonb_build_object('fix_time',now()+interval '1 hour','received_at',now(),'latitude',5,'longitude',6),'pending')`, fp); err != nil {
		t.Fatal(err)
	}
	if err = p.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "inconsistent position/inbox payload for same scoped identity") {
		t.Fatalf("expected scoped identity rejection: %v", err)
	}
	var exists bool
	if err = p.pool.QueryRow(ctx, "SELECT to_regclass('zalgps_v2.event_registry') IS NOT NULL").Scan(&exists); err != nil || exists {
		t.Fatalf("failed migration left registry: %v %v", exists, err)
	}
}

func TestDB06DirectPositionInsertRegistersIdentity(t *testing.T) {
	ctx, p := migrationDB(t)
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('fixture-trig'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('fixture-trig','device',decode(repeat('11',32),'hex'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('fixture-trig','device',decode(repeat('0f',32),'hex'),now(),now(),1,2)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.event_registry WHERE tenant_id='fixture-trig'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("direct position insert should register identity, got %d %v", n, err)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('fixture-trig','device',decode(repeat('0f',32),'hex'),now(),now(),1,2)`); err == nil {
		t.Fatal("conflicting direct position insert for same identity should raise")
	}
}

func TestDB06InboxInsertSyncsRegistryStatus(t *testing.T) {
	ctx, p := migrationDB(t)
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('fixture-inbox'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('fixture-inbox','device',decode(repeat('12',32),'hex'))`); err != nil {
		t.Fatal(err)
	}
	fp := strings.Repeat("ee", 32)
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status) VALUES('fixture-inbox','device',decode($1,'hex'),1,'{}','pending')`, fp); err != nil {
		t.Fatal(err)
	}
	var regStatus string
	if err := p.pool.QueryRow(ctx, "SELECT inbox_status FROM zalgps_v2.event_registry WHERE tenant_id='fixture-inbox'").Scan(&regStatus); err != nil || regStatus != "pending" {
		t.Fatalf("expected pending registry status, got %s %v", regStatus, err)
	}
	if _, err := p.pool.Exec(ctx, `UPDATE zalgps_v2.device_inbox SET status='completed' WHERE tenant_id='fixture-inbox' AND device_id='device' AND event_key=decode($1,'hex')`, fp); err != nil {
		t.Fatal(err)
	}
	if err := p.pool.QueryRow(ctx, "SELECT inbox_status FROM zalgps_v2.event_registry WHERE tenant_id='fixture-inbox'").Scan(&regStatus); err != nil || regStatus != "completed" {
		t.Fatalf("expected completed registry status, got %s %v", regStatus, err)
	}
	var source string
	if err := p.pool.QueryRow(ctx, "SELECT source FROM zalgps_v2.event_registry WHERE tenant_id='fixture-inbox'").Scan(&source); err != nil || source != "reserved" {
		t.Fatalf("expected reserved source, got %s %v", source, err)
	}
}

func TestDB06IngressRegistryAndDeferredMaterialization(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	tokenA, tokenB, event := randomKey(t), randomKey(t), randomKey(t)
	for i, token := range [][32]byte{tokenA, tokenB} {
		tenant := []string{"registry-a", "registry-b"}[i]
		if err := dbs.provisioner.Enroll(ctx, tenant, "device", token); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	const enqueue = "SELECT zalgps_v2.enqueue_pending_position_inbox($1,$2,$3,$4,$5,$6,$7,$8)"
	for i, token := range [][32]byte{tokenA, tokenB} {
		var status string
		for _, want := range []string{"accepted", "duplicate"} {
			if err := dbs.runtime.pool.QueryRow(ctx, enqueue, token[:], now, now, event[:], 1.0, 2.0, nil, inboxBacklogCap).Scan(&status); err != nil || status != want {
				t.Fatalf("tenant %d enqueue: %s %v", i, status, err)
			}
		}
	}
	var reserved int
	if err := dbs.migrator.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.event_registry WHERE fingerprint=$1 AND source='reserved' AND inbox_status='pending'", event[:]).Scan(&reserved); err != nil || reserved != 2 {
		t.Fatalf("scoped reservations: %d %v", reserved, err)
	}
	results, err := dbs.worker.DrainInbox(ctx, 10, 3, 0)
	if err != nil || len(results) != 2 {
		t.Fatalf("drain: %v %v", results, err)
	}
	for _, r := range results {
		if r.EventID != event || r.Outcome != "completed" {
			t.Fatalf("unexpected drain: %v", r)
		}
	}
	var count int
	if err = dbs.migrator.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.event_registry WHERE fingerprint=$1 AND source='both' AND inbox_status='completed'", event[:]).Scan(&count); err != nil || count != 2 {
		t.Fatalf("materialized registry: %d %v", count, err)
	}
	for _, token := range [][32]byte{tokenA, tokenB} {
		var status string
		if err = dbs.runtime.pool.QueryRow(ctx, enqueue, token[:], now, now, event[:], 1.0, 2.0, nil, inboxBacklogCap).Scan(&status); err != nil || status != "duplicate" {
			t.Fatalf("replay after drain: %s %v", status, err)
		}
	}
	// A synthetic historical identity with no current history or inbox models a future
	// retention seam. No row is deleted; the registry alone must reject a duplicate.
	lat, lon := 3.0, 4.0
	pos := ingest.Position{FixTime: now.Add(time.Second), Latitude: &lat, Longitude: &lon}
	payload, err := json.Marshal(pos)
	if err != nil {
		t.Fatal(err)
	}
	fp := sha256.Sum256(payload)
	if _, err = dbs.migrator.pool.Exec(ctx, "INSERT INTO zalgps_v2.event_registry(tenant_id,device_id,fingerprint,first_seen,source) VALUES('registry-a','device',$1,$2,'materialized')", fp[:], pos.FixTime); err != nil {
		t.Fatal(err)
	}
	if ok, err := dbs.runtime.Accept(ctx, tokenA, pos, now); err != nil || ok {
		t.Fatalf("registry-only replay: %v %v", ok, err)
	}
	if ok, err := dbs.runtime.Accept(ctx, tokenB, pos, now); err != nil || !ok {
		t.Fatalf("other tenant sync accept: %v %v", ok, err)
	}
	if err = dbs.migrator.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.event_registry WHERE tenant_id='registry-b' AND fingerprint=$1 AND source='both' AND inbox_status='completed'", fp[:]).Scan(&count); err != nil || count != 1 {
		t.Fatalf("sync registry: %d %v", count, err)
	}
}

func TestDB06RegistryGateRejectsTriggerAndInheritedPrivileges(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	for _, trigger := range []struct{ table, name string }{{"positions", "positions_canonical_fix_time_trigger"}, {"positions", "positions_latest_state_update"}, {"device_inbox", "device_inbox_register_identity"}, {"device_inbox", "device_inbox_sync_identity"}} {
		table, name := pgx.Identifier{trigger.table}.Sanitize(), pgx.Identifier{trigger.name}.Sanitize()
		if _, err := dbs.migrator.pool.Exec(ctx, "ALTER TABLE zalgps_v2."+table+" DISABLE TRIGGER "+name); err != nil {
			t.Fatal(err)
		}
		if err := dbs.runtime.CheckRuntimeSchema(ctx); err == nil {
			t.Fatalf("runtime accepted disabled %s", name)
		}
		if err := dbs.worker.CheckWorkerSchema(ctx); err == nil {
			t.Fatalf("worker accepted disabled %s", name)
		}
		if _, err := dbs.migrator.pool.Exec(ctx, "ALTER TABLE zalgps_v2."+table+" ENABLE TRIGGER "+name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := dbs.migrator.pool.Exec(ctx, "GRANT SELECT ON zalgps_v2.event_registry TO zalgps_test_schema_create"); err != nil {
		t.Fatal(err)
	}
	if err := dbs.runtime.CheckRuntimeSchema(ctx); err == nil {
		t.Fatal("runtime accepted inherited registry access")
	}
	if _, err := dbs.migrator.pool.Exec(ctx, "REVOKE SELECT ON zalgps_v2.event_registry FROM zalgps_test_schema_create"); err != nil {
		t.Fatal(err)
	}
	if err := dbs.runtime.CheckRuntimeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := dbs.worker.CheckWorkerSchema(ctx); err != nil {
		t.Fatal(err)
	}
}
