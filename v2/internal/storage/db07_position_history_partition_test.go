package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestDB07PartitionMigrationFreshAndSeed(t *testing.T) {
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
	for _, m := range ms[:6] {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	// Seed: tenant, device, positions across months, inbox rows
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('part-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('part-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	fp1 := strings.Repeat("aa", 32)
	fp2 := strings.Repeat("bb", 32)
	fp3 := strings.Repeat("cc", 32)
	base := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

	// Positions in different months
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('part-test','device',decode($1,'hex'),$2,$3,1,2)`, fp1, base, base); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('part-test','device',decode($1,'hex'),$2,$3,3,4)`, fp2, base.AddDate(0, 1, 0), base.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('part-test','device',decode($1,'hex'),$2,$3,5,6)`, fp3, base.AddDate(0, 2, 0), base.AddDate(0, 2, 0)); err != nil {
		t.Fatal(err)
	}

	// Inbox rows
	for i, status := range []string{"pending", "completed", "quarantined"} {
		fp := strings.Repeat(strings.ToLower(string(rune('3'+i))), 64)
		if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status) VALUES('part-test','device',decode($1,'hex'),$2,jsonb_build_object('fix_time',now(),'received_at',now(),'latitude',1,'longitude',2),$3)`, fp, i+1, status); err != nil {
			t.Fatal(err)
		}
	}

	// Run migration 0007
	if err = p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify positions table is now partitioned
	var isPartitioned bool
	err = p.pool.QueryRow(ctx, `SELECT relkind = 'p' FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions'::regclass`).Scan(&isPartitioned)
	if err != nil || !isPartitioned {
		t.Fatalf("positions not partitioned: %v", err)
	}

	// Verify partitions exist
	var partitionCount int
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_inherits WHERE inhparent='zalgps_v2.positions'::regclass`).Scan(&partitionCount)
	if err != nil || partitionCount < 4 { // 3 monthly + default
		t.Fatalf("expected >=4 partitions, got %d: %v", partitionCount, err)
	}

	// Verify row count matches
	var n int
	err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions").Scan(&n)
	if err != nil || n != 3 {
		t.Fatalf("positions count=%d err=%v", n, err)
	}

	// Verify event_registry has canonical_fix_time
	var hasCanonical bool
	err = p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_attribute WHERE attrelid='zalgps_v2.event_registry'::regclass AND attname='canonical_fix_time')`).Scan(&hasCanonical)
	if err != nil || !hasCanonical {
		t.Fatalf("canonical_fix_time missing: %v", err)
	}

	// Verify positions_legacy exists and is read-only
	var legacyCount int
	err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions_legacy").Scan(&legacyCount)
	if err != nil || legacyCount != 3 {
		t.Fatalf("legacy count=%d err=%v", legacyCount, err)
	}

	// Verify RLS FORCE on parent and default partition
	var rls, force bool
	err = p.pool.QueryRow(ctx, `SELECT relrowsecurity,relforcerowsecurity FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions'::regclass`).Scan(&rls, &force)
	if err != nil || !rls || !force {
		t.Fatalf("parent RLS: enabled=%v forced=%v err=%v", rls, force, err)
	}
	err = p.pool.QueryRow(ctx, `SELECT relrowsecurity,relforcerowsecurity FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions_default'::regclass`).Scan(&rls, &force)
	if err != nil || !rls || !force {
		t.Fatalf("default partition RLS: enabled=%v forced=%v err=%v", rls, force, err)
	}

	// Verify outbox FK points to event_registry
	var fkCount int
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_constraint WHERE conrelid='zalgps_v2.position_outbox'::regclass AND contype='f' AND conname='position_outbox_registry_fkey'`).Scan(&fkCount)
	if err != nil || fkCount != 1 {
		t.Fatalf("outbox FK to registry missing: %v", err)
	}

	// Verify old outbox FK to positions dropped
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_constraint WHERE conrelid='zalgps_v2.position_outbox'::regclass AND contype='f' AND conname='position_outbox_tenant_id_device_id_position_id_fkey'`).Scan(&fkCount)
	if err != nil || fkCount != 0 {
		t.Fatalf("old outbox FK still exists: %v", err)
	}

	// Verify canonical_fix_time populated for materialized rows
	var canonicalNull int
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.event_registry WHERE source IN ('materialized','both') AND canonical_fix_time IS NULL`).Scan(&canonicalNull)
	if err != nil || canonicalNull != 0 {
		t.Fatalf("materialized rows have NULL canonical_fix_time: count=%d err=%v", canonicalNull, err)
	}
}

func TestDB07UpgradeFromV6WithSeededData(t *testing.T) {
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
	for _, m := range ms[:6] {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	// Seed data via functions to simulate real state after DB-06
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('upgrade-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('upgrade-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	// Accept some positions (creates inbox completed + positions + outbox + registry)
	for i := 0; i < 5; i++ {
		fp := fmt.Sprintf("%064x", i+100)
		_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 1.0, 2.0, 10.0, 100)`,
			time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC).Add(time.Hour*time.Duration(i)),
			time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC).Add(time.Hour*time.Duration(i)),
			fp)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Each deferred receipt must drain before the next admission on this device.
	for i := 0; i < 3; i++ {
		fp := fmt.Sprintf("%064x", i+200)
		fix := time.Date(2026, 2, 15, 12, 0, 0, 0, time.UTC).Add(time.Hour * time.Duration(i))
		var status string
		if err = p.pool.QueryRow(ctx, `SELECT zalgps_v2.enqueue_pending_position_inbox(decode(repeat('01',32),'hex'),$1,$1,decode($2,'hex'),3.0,4.0,20.0,100)`, fix, fp).Scan(&status); err != nil || status != "accepted" {
			t.Fatalf("deferred admission %d: %s %v", i, status, err)
		}
		var outcome string
		if err = p.pool.QueryRow(ctx, `SELECT outcome FROM zalgps_v2.drain_positions(10,3,interval '1 minute')`).Scan(&outcome); err != nil || outcome != "completed" {
			t.Fatalf("deferred drain %d: %s %v", i, outcome, err)
		}
	}

	// Now run DB-07 migration
	if err = p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify all positions copied
	var totalPositions int
	err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions").Scan(&totalPositions)
	if err != nil || totalPositions != 8 { // 5 accepted + 3 drained
		t.Fatalf("positions count=%d err=%v", totalPositions, err)
	}

	// Verify all materialized/both registry rows have canonical_fix_time
	var hasCanonical int
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.event_registry WHERE source IN ('materialized','both') AND canonical_fix_time IS NOT NULL`).Scan(&hasCanonical)
	if err != nil || hasCanonical != 8 {
		t.Fatalf("canonical_fix_time count=%d err=%v", hasCanonical, err)
	}
	var nullCanonical int
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.event_registry WHERE source IN ('materialized','both') AND canonical_fix_time IS NULL`).Scan(&nullCanonical)
	if err != nil || nullCanonical != 0 {
		t.Fatalf("materialized rows with NULL canonical_fix_time: count=%d err=%v", nullCanonical, err)
	}

	// Verify latest_state matches partitioned positions
	var latestCount int
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.latest_state`).Scan(&latestCount)
	if err != nil || latestCount != 1 {
		t.Fatalf("latest_state count=%d err=%v", latestCount, err)
	}

	// Verify legacy table exists with same data
	var legacyCount int
	err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions_legacy").Scan(&legacyCount)
	if err != nil || legacyCount != 8 {
		t.Fatalf("legacy count=%d err=%v", legacyCount, err)
	}
}

func TestDB07CrossPartitionSameFingerprintDifferentFixTimeRejected(t *testing.T) {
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
	for _, m := range ms {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('reject-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('reject-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	fp := strings.Repeat("ff", 32)
	// Insert first position in January
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 1.0, 2.0, 10.0, 100)`,
		time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC),
		fp)
	if err != nil {
		t.Fatal(err)
	}

	// Public ingest rejects a repeated scoped identity with the duplicate status.
	var status string
	err = p.pool.QueryRow(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'),$1,$1,decode($2,'hex'),1.0,2.0,10.0,100)`, time.Date(2026, 2, 15, 12, 0, 0, 0, time.UTC), fp).Scan(&status)
	if err != nil || status != "duplicate" {
		t.Fatalf("expected duplicate, got %q %v", status, err)
	}
	// Direct history writes must also fail on the inconsistent identity.
	_, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude,speed_kph) VALUES('reject-test','device',decode($1,'hex'),$2,$2,1,2,10)`, fp, time.Date(2026, 2, 15, 12, 0, 0, 0, time.UTC))
	if err == nil || (!strings.Contains(err.Error(), "immutable canonical_fix_time violation") && !strings.Contains(err.Error(), "position identity conflict")) {
		t.Fatalf("expected direct scoped identity conflict, got %v", err)
	}

	// Verify only one position exists
	var count int
	err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions WHERE fingerprint=decode($1,'hex')", fp).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("positions count=%d err=%v", count, err)
	}
}

func TestDB07SameIdentitySameFixTimeDeduped(t *testing.T) {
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
	for _, m := range ms {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('dedup-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('dedup-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	fp := strings.Repeat("ee", 32)
	fixTime := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

	// Insert first position
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 1.0, 2.0, 10.0, 100)`,
		fixTime, fixTime, fp)
	if err != nil {
		t.Fatal(err)
	}

	// Insert same identity with SAME fix_time - should dedup (duplicate)
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 1.0, 2.0, 10.0, 100)`,
		fixTime, fixTime, fp)
	if err != nil {
		t.Fatal(err)
	}

	// Should return 'duplicate'
	var ret string
	err = p.pool.QueryRow(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 1.0, 2.0, 10.0, 100)`,
		fixTime, fixTime, fp).Scan(&ret)
	if err != nil || ret != "duplicate" {
		t.Fatalf("expected duplicate, got %q err=%v", ret, err)
	}

	// Verify only one position exists
	var count int
	err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions WHERE fingerprint=decode($1,'hex')", fp).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("positions count=%d err=%v", count, err)
	}
}

func TestDB07DefaultPartitionCatch(t *testing.T) {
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
	for _, m := range ms {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('default-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('default-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	// Insert position with fix_time far outside observed range (year 2030)
	fp := strings.Repeat("dd", 32)
	futureTime := time.Date(2030, 1, 15, 12, 0, 0, 0, time.UTC)
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 1.0, 2.0, 10.0, 100)`,
		futureTime, futureTime, fp)
	if err != nil {
		t.Fatal(err)
	}

	// Verify it went to default partition
	var partitionName string
	err = p.pool.QueryRow(ctx, `
		SELECT c.relname FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_inherits i ON i.inhrelid = c.oid
		WHERE i.inhparent = 'zalgps_v2.positions'::regclass
		AND c.relname = 'positions_default'
	`).Scan(&partitionName)
	if err != nil || partitionName != "positions_default" {
		t.Fatalf("default partition not found: %v", err)
	}

	// Verify row exists in default partition
	var count int
	err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions_default WHERE fingerprint=decode($1,'hex')", fp).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("default partition count=%d err=%v", count, err)
	}

	// Verify parent count includes it
	err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions WHERE fingerprint=decode($1,'hex')", fp).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("parent count=%d err=%v", count, err)
	}
}

func TestDB07ExplainPruning(t *testing.T) {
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
	for _, m := range ms {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('prune-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('prune-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	// Choose two adjacent months within migration's current-plus-12-month horizon.
	monthStart := time.Now().UTC()
	monthStart = time.Date(monthStart.Year(), monthStart.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)
	for i, start := range []time.Time{monthStart, nextMonth} {
		fp := fmt.Sprintf("%064x", i+1000)
		fixTime := start.AddDate(0, 0, 14).Add(12 * time.Hour)
		_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 1.0, 2.0, 10.0, 100)`, fixTime, fixTime, fp)
		if err != nil {
			t.Fatal(err)
		}
	}

	firstPartition := fmt.Sprintf("positions_%04d_%02d", monthStart.Year(), monthStart.Month())
	secondPartition := fmt.Sprintf("positions_%04d_%02d", nextMonth.Year(), nextMonth.Month())
	// EXPLAIN query for first month only - must prune every other partition, fail closed otherwise.
	rows, err := p.pool.Query(ctx, `EXPLAIN (FORMAT TEXT) SELECT * FROM zalgps_v2.positions WHERE tenant_id='prune-test' AND fix_time >= $1 AND fix_time < $2`, monthStart, nextMonth)
	if err != nil {
		t.Fatal(err)
	}
	var planLines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		planLines = append(planLines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	explainOutput := strings.Join(planLines, "\n")
	if !strings.Contains(explainOutput, firstPartition) {
		t.Fatalf("expected partition scan %s, EXPLAIN: %s", firstPartition, explainOutput)
	}
	if strings.Contains(explainOutput, secondPartition) {
		t.Fatalf("partition %s not pruned, EXPLAIN: %s", secondPartition, explainOutput)
	}
	if strings.Contains(explainOutput, "positions_default") {
		t.Fatalf("default partition not pruned, EXPLAIN: %s", explainOutput)
	}

	rows.Close()
}

func TestDB07RLSForceParentAndChildren(t *testing.T) {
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
	for _, m := range ms {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('rls-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('rls-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	// Verify parent RLS FORCE
	var rls, force bool
	err = p.pool.QueryRow(ctx, `SELECT relrowsecurity,relforcerowsecurity FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions'::regclass`).Scan(&rls, &force)
	if err != nil || !rls || !force {
		t.Fatalf("parent RLS: enabled=%v forced=%v err=%v", rls, force, err)
	}

	// Verify all child partitions have RLS FORCE
	rows, err := p.pool.Query(ctx, `
		SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_inherits i ON i.inhrelid = c.oid
		WHERE i.inhparent = 'zalgps_v2.positions'::regclass
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	childCount := 0
	for rows.Next() {
		var name string
		var cRls, cForce bool
		if err = rows.Scan(&name, &cRls, &cForce); err != nil {
			t.Fatal(err)
		}
		if !cRls || !cForce {
			t.Fatalf("child %s RLS: enabled=%v forced=%v", name, cRls, cForce)
		}
		childCount++
	}
	if childCount < 4 { // at least 3 monthly + default
		t.Fatalf("expected >=4 child partitions, got %d", childCount)
	}

	// Verify legacy also has RLS FORCE
	err = p.pool.QueryRow(ctx, `SELECT relrowsecurity,relforcerowsecurity FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions_legacy'::regclass`).Scan(&rls, &force)
	if err != nil || !rls || !force {
		t.Fatalf("legacy RLS: enabled=%v forced=%v err=%v", rls, force, err)
	}
}

func TestDB07ACLTriggerGatesPass(t *testing.T) {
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
	for _, m := range ms {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('gate-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('gate-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	// Runtime should NOT have SELECT on positions
	var hasPriv bool
	err = p.pool.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege('zalgps_runtime', 'zalgps_v2.positions', 'SELECT')`).Scan(&hasPriv)
	if err != nil || hasPriv {
		t.Fatalf("zalgps_runtime has SELECT on positions: %v", hasPriv)
	}

	// Worker should NOT have SELECT on positions
	err = p.pool.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege('zalgps_worker', 'zalgps_v2.positions', 'SELECT')`).Scan(&hasPriv)
	if err != nil || hasPriv {
		t.Fatalf("zalgps_worker has SELECT on positions: %v", hasPriv)
	}

	// zalgps_functions has SELECT/INSERT only on positions
	var hasSelect, hasInsert, hasUpdate bool
	err = p.pool.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege('zalgps_functions','zalgps_v2.positions','SELECT'), pg_catalog.has_table_privilege('zalgps_functions','zalgps_v2.positions','INSERT'), pg_catalog.has_table_privilege('zalgps_functions','zalgps_v2.positions','UPDATE')`).Scan(&hasSelect, &hasInsert, &hasUpdate)
	if err != nil || !hasSelect || !hasInsert || hasUpdate {
		t.Fatalf("positions privileges: SELECT=%v INSERT=%v UPDATE=%v err=%v", hasSelect, hasInsert, hasUpdate, err)
	}

	// Trigger exists on parent
	var triggerExists bool
	err = p.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger t
			JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
			WHERE c.oid = 'zalgps_v2.positions'::regclass
			AND t.tgname = 'positions_canonical_fix_time_trigger')
	`).Scan(&triggerExists)
	if err != nil || !triggerExists {
		t.Fatalf("positions_canonical_fix_time_trigger missing: %v", err)
	}

	// Latest-state trigger exists on parent
	err = p.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_trigger t
			JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
			WHERE c.oid = 'zalgps_v2.positions'::regclass
			AND t.tgname = 'positions_latest_state_update')
	`).Scan(&triggerExists)
	if err != nil || !triggerExists {
		t.Fatalf("positions_latest_state_update missing: %v", err)
	}

	// Legacy has no user triggers; internal FK triggers may exist.
	var legacyTriggers int
	err = p.pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_catalog.pg_trigger t
		JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
		WHERE c.oid = 'zalgps_v2.positions_legacy'::regclass AND NOT t.tgisinternal
	`).Scan(&legacyTriggers)
	if err != nil || legacyTriggers != 0 {
		t.Fatalf("legacy has %d triggers: %v", legacyTriggers, err)
	}

	// PostGIS location column + GiST on parent
	var locExists, gistExists, geomExists bool
	err = p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_attribute WHERE attrelid='zalgps_v2.positions'::regclass AND attname='location')`).Scan(&locExists)
	if err != nil || !locExists {
		t.Fatalf("location column missing: %v", err)
	}
	err = p.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_index i
			JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid
			WHERE i.indrelid = 'zalgps_v2.positions'::regclass
			AND i.indisvalid
			AND c.relname='positions_partitioned_location_gist')
	`).Scan(&gistExists)
	if err != nil || !gistExists {
		t.Fatalf("GiST index on location missing: %v", err)
	}

	// Event registry has canonical_fix_time column
	err = p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_attribute WHERE attrelid='zalgps_v2.event_registry'::regclass AND attname='canonical_fix_time')`).Scan(&geomExists)
	if err != nil || !geomExists {
		t.Fatalf("canonical_fix_time column missing: %v", err)
	}

	// Event registry unique index on canonical_fix_time
	err = p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relname='event_registry_canonical_fix_time_idx')`).Scan(&geomExists)
	if err != nil || !geomExists {
		t.Fatalf("event_registry_canonical_fix_time_idx missing: %v", err)
	}

	// Outbox FK to registry exists
	err = p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_constraint WHERE conrelid='zalgps_v2.position_outbox'::regclass AND conname='position_outbox_registry_fkey')`).Scan(&geomExists)
	if err != nil || !geomExists {
		t.Fatalf("outbox FK to registry missing: %v", err)
	}
}

func TestDB07LatestStateTriggerFiresOnPartitionInserts(t *testing.T) {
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
	for _, m := range ms {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('latest-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('latest-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	// Insert position via accept (which inserts into partitioned positions)
	fp1 := strings.Repeat("11", 32)
	fixTime1 := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 1.0, 2.0, 10.0, 100)`,
		fixTime1, fixTime1, fp1)
	if err != nil {
		t.Fatal(err)
	}

	// Verify latest_state updated
	var latestFp string
	err = p.pool.QueryRow(ctx, `SELECT encode(fingerprint,'hex') FROM zalgps_v2.latest_state WHERE tenant_id='latest-test'`).Scan(&latestFp)
	if err != nil || latestFp != fp1 {
		t.Fatalf("latest_state fingerprint=%s err=%v", latestFp, err)
	}

	// Insert newer position (later fix_time) in different month
	fp2 := strings.Repeat("22", 32)
	fixTime2 := time.Date(2026, 2, 15, 12, 0, 0, 0, time.UTC)
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 3.0, 4.0, 20.0, 100)`,
		fixTime2, fixTime2, fp2)
	if err != nil {
		t.Fatal(err)
	}

	// Verify latest_state updated to newer
	err = p.pool.QueryRow(ctx, `SELECT encode(fingerprint,'hex') FROM zalgps_v2.latest_state WHERE tenant_id='latest-test'`).Scan(&latestFp)
	if err != nil || latestFp != fp2 {
		t.Fatalf("latest_state fingerprint=%s expected=%s err=%v", latestFp, fp2, err)
	}

	// Insert older fix_time (should NOT update latest_state)
	fp3 := strings.Repeat("33", 32)
	fixTime3 := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 5.0, 6.0, 30.0, 100)`,
		fixTime3, fixTime3, fp3)
	if err != nil {
		t.Fatal(err)
	}

	// latest_state should still be fp2 (newer)
	err = p.pool.QueryRow(ctx, `SELECT encode(fingerprint,'hex') FROM zalgps_v2.latest_state WHERE tenant_id='latest-test'`).Scan(&latestFp)
	if err != nil || latestFp != fp2 {
		t.Fatalf("latest_state fingerprint=%s expected=%s err=%v", latestFp, fp2, err)
	}
}

func TestDB07DrainAcceptResolveOnPartitionedPositions(t *testing.T) {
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
	for _, m := range ms {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('drain-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('drain-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	// Enqueue pending (reserved in registry with canonical_fix_time)
	fp := strings.Repeat("44", 32)
	fixTime := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.enqueue_pending_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 1.0, 2.0, 10.0, 100)`,
		fixTime, fixTime, fp)
	if err != nil {
		t.Fatal(err)
	}

	// Verify registry has reserved entry with canonical_fix_time
	var canon time.Time
	err = p.pool.QueryRow(ctx, `SELECT canonical_fix_time FROM zalgps_v2.event_registry WHERE tenant_id='drain-test' AND fingerprint=decode($1,'hex')`, fp).Scan(&canon)
	if err != nil || !canon.Equal(fixTime) {
		t.Fatalf("registry canonical_fix_time=%v expected=%v err=%v", canon, fixTime, err)
	}

	// Drain - materializes position in partitioned table
	rows, err := p.pool.Query(ctx, `SELECT * FROM zalgps_v2.drain_positions(10, 3, '1 minute')`)
	if err != nil {
		t.Fatal(err)
	}
	var outTenant, outDevice, outcome string
	var outEvent []byte
	for rows.Next() {
		if err = rows.Scan(&outTenant, &outDevice, &outEvent, &outcome); err != nil {
			t.Fatal(err)
		}
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if outcome != "completed" {
		t.Fatalf("drain outcome=%s", outcome)
	}

	// Verify position exists in partitioned table
	var count int
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id='drain-test' AND fingerprint=decode($1,'hex')`, fp).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("drained position count=%d err=%v", count, err)
	}

	// Verify registry source updated to 'both'
	var source string
	err = p.pool.QueryRow(ctx, `SELECT source FROM zalgps_v2.event_registry WHERE tenant_id='drain-test' AND fingerprint=decode($1,'hex')`, fp).Scan(&source)
	if err != nil || source != "both" {
		t.Fatalf("registry source=%s err=%v", source, err)
	}

	// Accept new position (should work on partitioned table)
	fp2 := strings.Repeat("55", 32)
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 3.0, 4.0, 20.0, 100)`,
		fixTime, fixTime, fp2)
	if err != nil {
		t.Fatal(err)
	}

	// Verify position in partitioned table
	err = p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id='drain-test' AND fingerprint=decode($1,'hex')`, fp2).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("accepted position count=%d err=%v", count, err)
	}

	// Resolve quarantined (need to quarantine first)
	fp3 := strings.Repeat("66", 32)
	_, err = p.pool.Exec(ctx, `SELECT zalgps_v2.enqueue_pending_position_inbox(decode(repeat('01',32),'hex'), $1, $2, decode($3,'hex'), 5.0, 6.0, 30.0, 100)`,
		fixTime, fixTime, fp3)
	if err != nil {
		t.Fatal(err)
	}

	// Manually set inbox to quarantined to test resolve
	_, err = p.pool.Exec(ctx, `UPDATE zalgps_v2.device_inbox SET status='quarantined', attempts=3 WHERE tenant_id='drain-test' AND event_key=decode($1,'hex')`, fp3)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.pool.Exec(ctx, `UPDATE zalgps_v2.event_registry SET inbox_status='quarantined' WHERE tenant_id='drain-test' AND fingerprint=decode($1,'hex')`, fp3)
	if err != nil {
		t.Fatal(err)
	}

	// Resolve
	var resolved bool
	err = p.pool.QueryRow(ctx, `SELECT zalgps_v2.resolve_quarantined('drain-test', 'device', decode($1,'hex'), 'pending', 'pending')`, fp3).Scan(&resolved)
	if err != nil || !resolved {
		t.Fatalf("resolve failed: %v", err)
	}

	// Verify inbox status back to pending
	var status string
	err = p.pool.QueryRow(ctx, `SELECT status FROM zalgps_v2.device_inbox WHERE tenant_id='drain-test' AND event_key=decode($1,'hex')`, fp3).Scan(&status)
	if err != nil || status != "pending" {
		t.Fatalf("inbox status=%s err=%v", status, err)
	}
}

func TestDB07LegacyNoAppRightsNoTriggers(t *testing.T) {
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
	for _, m := range ms {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('legacy-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('legacy-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}

	// Runtime should have NO privileges on positions_legacy
	var hasPriv bool
	err = p.pool.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege('zalgps_runtime', 'zalgps_v2.positions_legacy', 'SELECT')`).Scan(&hasPriv)
	if err != nil || hasPriv {
		t.Fatalf("zalgps_runtime has SELECT on legacy: %v", hasPriv)
	}

	// Worker should have NO privileges on positions_legacy
	err = p.pool.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege('zalgps_worker', 'zalgps_v2.positions_legacy', 'SELECT')`).Scan(&hasPriv)
	if err != nil || hasPriv {
		t.Fatalf("zalgps_worker has SELECT on legacy: %v", hasPriv)
	}

	// Provisioner should have NO privileges on positions_legacy
	err = p.pool.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege('zalgps_provisioner', 'zalgps_v2.positions_legacy', 'SELECT')`).Scan(&hasPriv)
	if err != nil || hasPriv {
		t.Fatalf("zalgps_provisioner has SELECT on legacy: %v", hasPriv)
	}

	// PUBLIC should have NO privileges on positions_legacy (grantee=0 in ACL)
	err = p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.aclexplode(COALESCE((SELECT relacl FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions_legacy'::regclass),pg_catalog.acldefault('r',(SELECT relowner FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions_legacy'::regclass)))) a WHERE a.grantee=0)`).Scan(&hasPriv)
	if err != nil || hasPriv {
		t.Fatalf("PUBLIC has privileges on legacy: %v", hasPriv)
	}

	// Migrator should have SELECT
	err = p.pool.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege('zalgps_migrator', 'zalgps_v2.positions_legacy', 'SELECT')`).Scan(&hasPriv)
	if err != nil || !hasPriv {
		t.Fatalf("zalgps_migrator lacks SELECT on legacy: %v", hasPriv)
	}
	// zalgps_functions should NOT have SELECT (revoked by migration 0007)
	err = p.pool.QueryRow(ctx, `SELECT pg_catalog.has_table_privilege('zalgps_functions', 'zalgps_v2.positions_legacy', 'SELECT')`).Scan(&hasPriv)
	if err != nil || hasPriv {
		t.Fatalf("zalgps_functions has SELECT on legacy: %v", hasPriv)
	}

	// Internal FK triggers are expected; application triggers are not.
	var triggerCount int
	err = p.pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_catalog.pg_trigger t
		WHERE t.tgrelid = 'zalgps_v2.positions_legacy'::regclass AND NOT t.tgisinternal
	`).Scan(&triggerCount)
	if err != nil || triggerCount != 0 {
		t.Fatalf("legacy has %d non-internal triggers: %v", triggerCount, err)
	}

	// Legacy has RLS FORCE
	var rls, force bool
	err = p.pool.QueryRow(ctx, `SELECT relrowsecurity,relforcerowsecurity FROM pg_catalog.pg_class WHERE oid='zalgps_v2.positions_legacy'::regclass`).Scan(&rls, &force)
	if err != nil || !rls || !force {
		t.Fatalf("legacy RLS: enabled=%v forced=%v err=%v", rls, force, err)
	}

	// Legacy has a migrator-only policy.
	var policyCount int
	err = p.pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_catalog.pg_policy
		WHERE polrelid = 'zalgps_v2.positions_legacy'::regclass
	`).Scan(&policyCount)
	if err != nil || policyCount != 1 {
		t.Fatalf("legacy policy count=%d: %v", policyCount, err)
	}
}

func TestDB07NonUTCMonthBoundaryUsesUTCPartition(t *testing.T) {
	ctx, p := migrationDB(t)
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('boundary-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('boundary-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}
	var table, expectedPartition string
	err := p.pool.QueryRow(ctx, `WITH boundary AS (
		SELECT date_trunc('month', now() AT TIME ZONE 'UTC') AS month_start
	)
	INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude)
	SELECT 'boundary-test','device',decode(repeat('ab',32),'hex'),
		(month_start - interval '1 day' + interval '15 hours 30 minutes') AT TIME ZONE 'Etc/GMT+9',
		(month_start - interval '1 day' + interval '15 hours 30 minutes') AT TIME ZONE 'Etc/GMT+9',1,2
	FROM boundary
	RETURNING tableoid::regclass::text`).Scan(&table)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.pool.QueryRow(ctx, `SELECT 'positions_' || to_char(date_trunc('month', now() AT TIME ZONE 'UTC'), 'YYYY_MM')`).Scan(&expectedPartition); err != nil || !strings.HasSuffix(table, expectedPartition) {
		t.Fatalf("boundary row partition=%q expected suffix=%q err=%v", table, expectedPartition, err)
	}
	var bounds string
	if err = p.pool.QueryRow(ctx, `SELECT pg_get_expr(c.relpartbound,c.oid) FROM pg_class c WHERE c.oid=$1::regclass`, table).Scan(&bounds); err != nil {
		t.Fatalf("partition bounds: %v", err)
	}
	var lowerBound, upperBound time.Time
	if err = p.pool.QueryRow(ctx, `SELECT date_trunc('month', now() AT TIME ZONE 'UTC'), date_trunc('month', now() AT TIME ZONE 'UTC') + interval '1 month'`).Scan(&lowerBound, &upperBound); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bounds, lowerBound.Format("2006-01-02")) || !strings.Contains(bounds, upperBound.Format("2006-01-02")) {
		t.Fatalf("UTC partition bounds=%q expected [%s,%s)", bounds, lowerBound.Format("2006-01-02"), upperBound.Format("2006-01-02"))
	}
}

func TestDB07CutoverFailureRollsBackFully(t *testing.T) {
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
	for _, m := range ms[:6] {
		if _, err = p.pool.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('rollback-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('rollback-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES
 ('rollback-test','device',decode(repeat('02',32),'hex'),'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',1,2),
 ('rollback-test','device',decode(repeat('03',32),'hex'),'2026-02-01T00:00:00Z','2026-02-01T00:00:00Z',3,4)`); err != nil {
		t.Fatal(err)
	}
	// V6 allows a privileged fixture to introduce a conflicting inbox after history.
	// V7 must refuse this drift without altering the existing rows or schema.
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status) VALUES
 ('rollback-test','device',decode(repeat('02',32),'hex'),1,jsonb_build_object('fix_time','2026-02-01T00:00:00Z','received_at','2026-02-01T00:00:00Z','latitude',1,'longitude',2),'pending')`); err != nil {
		t.Fatal(err)
	}

	var inboxCount int
	if err = p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id='rollback-test'`).Scan(&inboxCount); err != nil || inboxCount != 1 {
		t.Fatalf("precondition inbox rows=%d err=%v", inboxCount, err)
	}
	var inboxTriggers int
	if err = p.pool.QueryRow(ctx, `SELECT count(*) FROM pg_trigger WHERE tgrelid='zalgps_v2.device_inbox'::regclass AND NOT tgisinternal`).Scan(&inboxTriggers); err != nil || inboxTriggers == 0 {
		t.Fatalf("precondition inbox triggers=%d err=%v", inboxTriggers, err)
	}
	if err = p.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "DB-07 canonical reservation aborted") {
		t.Fatalf("expected ambiguous inbox reservation cutover failure, got %v", err)
	}
	var kind string
	if err = p.pool.QueryRow(ctx, `SELECT relkind::text FROM pg_class WHERE oid='zalgps_v2.positions'::regclass`).Scan(&kind); err != nil || kind != "r" {
		t.Fatalf("positions relkind=%q err=%v", kind, err)
	}
	var n int
	if err = p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id='rollback-test'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("positions rows=%d err=%v", n, err)
	}
	var hasCanonical bool
	if err = p.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid='zalgps_v2.event_registry'::regclass AND attname='canonical_fix_time' AND NOT attisdropped)`).Scan(&hasCanonical); err != nil || hasCanonical {
		t.Fatalf("canonical column remains=%v err=%v", hasCanonical, err)
	}
	var cutoverRelations int
	if err = p.pool.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('positions_legacy','positions_default')`).Scan(&cutoverRelations); err != nil || cutoverRelations != 0 {
		t.Fatalf("cutover relations=%d err=%v", cutoverRelations, err)
	}
	var afterInboxTriggers int
	if err = p.pool.QueryRow(ctx, `SELECT count(*) FROM pg_trigger WHERE tgrelid='zalgps_v2.device_inbox'::regclass AND NOT tgisinternal`).Scan(&afterInboxTriggers); err != nil || afterInboxTriggers != inboxTriggers {
		t.Fatalf("inbox triggers after rollback=%d before=%d err=%v", afterInboxTriggers, inboxTriggers, err)
	}
}

func TestDB07ConcurrentCrossPartitionIdentityConflictRejected(t *testing.T) {
	ctx, p := migrationDB(t)
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES('race-test'); INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('race-test','device',decode(repeat('01',32),'hex'))`); err != nil {
		t.Fatal(err)
	}
	first, err := p.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	second, err := p.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	if _, err = first.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	defer first.Exec(context.Background(), "ROLLBACK")
	fp := strings.Repeat("cd", 32)
	month := time.Now().UTC()
	month = time.Date(month.Year(), month.Month(), 15, 0, 0, 0, 0, time.UTC)
	if _, err = first.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('race-test','device',decode($1,'hex'),$2,$2,1,2)`, fp, month); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(started)
		_, e := second.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('race-test','device',decode($1,'hex'),$2,$2,1,2)`, fp, month.AddDate(0, 1, 0))
		result <- e
	}()
	<-started
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked bool
		if err = p.pool.QueryRow(ctx, "SELECT $2::integer=ANY(pg_catalog.pg_blocking_pids($1::integer))", int32(second.Conn().PgConn().PID()), int32(first.Conn().PgConn().PID())).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("second insert never observed waiting on first")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
	if _, err = first.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err = <-result; err == nil || !strings.Contains(err.Error(), "immutable canonical_fix_time violation") {
		t.Fatalf("second insert error=%v", err)
	}
	var count int
	if err = p.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id='race-test' AND fingerprint=decode($1,'hex')`, fp).Scan(&count); err != nil || count != 1 {
		t.Fatalf("positions count=%d err=%v", count, err)
	}
}
