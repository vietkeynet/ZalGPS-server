package storage

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

func TestDB05LatestMonotonicAndTiedTimestamp(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	token := randomKey(t)
	if err := dbs.provisioner.Enroll(ctx, "latest-test", "device", token); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Microsecond)
	lat, lon := 1.0, 2.0
	if ok, err := dbs.runtime.Accept(ctx, token, ingest.Position{FixTime: base.Add(time.Second), Latitude: &lat, Longitude: &lon}, base); err != nil || !ok {
		t.Fatalf("new fix: %v %v", ok, err)
	}
	if ok, err := dbs.runtime.Accept(ctx, token, ingest.Position{FixTime: base, Latitude: &lat, Longitude: &lon}, base); err != nil || !ok {
		t.Fatalf("late fix: %v %v", ok, err)
	}
	latest, err := dbs.runtime.Latest(ctx, token)
	if err != nil || !latest.FixTime.Equal(base.Add(time.Second)) {
		t.Fatalf("late fix moved latest backward: %+v %v", latest, err)
	}
	fpLow, fpHigh := make([]byte, 32), make([]byte, 32)
	fpLow[31], fpHigh[31] = 1, 2
	for _, fp := range [][]byte{fpHigh, fpLow} {
		if _, err = dbs.migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('latest-test','device',$1,$2,$2,3,4)`, fp, base.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	var got []byte
	if err = dbs.migrator.pool.QueryRow(ctx, "SELECT fingerprint FROM zalgps_v2.latest_state WHERE tenant_id='latest-test' AND device_id='device'").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(fpHigh) {
		t.Fatalf("tie-break fingerprint = %x, want %x", got, fpHigh)
	}
	if _, err = dbs.runtime.pool.Exec(ctx, "SELECT * FROM zalgps_v2.latest_state"); err == nil {
		t.Fatal("runtime has direct latest_state access")
	}
}
func TestDB05ConcurrentLatestWriters(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	token := randomKey(t)
	if err := dbs.provisioner.Enroll(ctx, "concurrent-latest", "device", token); err != nil {
		t.Fatal(err)
	}
	tenant, device := "concurrent-latest", "device"
	base := time.Now().UTC().Truncate(time.Microsecond)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := byte(1); i <= 8; i++ {
		wg.Add(1)
		go func(i byte) {
			defer wg.Done()
			fp := make([]byte, 32)
			fp[31] = i
			fix := base.Add(time.Duration(i%3) * time.Second)
			_, err := dbs.migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES($1,$2,$3,$4,$4,3,4)`, tenant, device, fp, fix)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var gotTime time.Time
	var gotFP []byte
	if err := dbs.migrator.pool.QueryRow(ctx, "SELECT fix_time,fingerprint FROM zalgps_v2.latest_state WHERE tenant_id=$1 AND device_id=$2", tenant, device).Scan(&gotTime, &gotFP); err != nil {
		t.Fatal(err)
	}
	if !gotTime.Equal(base.Add(2*time.Second)) || len(gotFP) != 32 || gotFP[31] != 8 {
		t.Fatalf("latest tuple = (%v,%x), want (%v,%x)", gotTime, gotFP, base.Add(2*time.Second), byte(8))
	}
}

func TestDB05RollbackDoesNotChangeLatest(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	token := randomKey(t)
	if err := dbs.provisioner.Enroll(ctx, "rollback-latest", "device", token); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Microsecond)
	lat, lon := 5.0, 6.0
	if ok, err := dbs.runtime.Accept(ctx, token, ingest.Position{FixTime: base, Latitude: &lat, Longitude: &lon}, base); err != nil || !ok {
		t.Fatalf("initial fix: %v %v", ok, err)
	}
	tenant, device := "rollback-latest", "device"
	tx, err := dbs.migrator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fp := make([]byte, 32)
	fp[31] = 255
	if _, err = tx.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES($1,$2,$3,$4,$4,7,8)`, tenant, device, fp, base.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	latest, err := dbs.runtime.Latest(ctx, token)
	if err != nil || !latest.FixTime.Equal(base) || latest.Latitude == nil || *latest.Latitude != 5 {
		t.Fatalf("rolled-back fix changed latest: %+v %v", latest, err)
	}
}

func TestDB05DeferredDrainUpdatesLatestAtomically(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	token, event := randomKey(t), randomKey(t)
	if err := dbs.provisioner.Enroll(ctx, "latest-drain", "device", token); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	var status string
	const enqueue = "SELECT zalgps_v2.enqueue_pending_position_inbox($1,$2,$3,$4,$5,$6,$7,$8)"
	if err := dbs.runtime.pool.QueryRow(ctx, enqueue, token[:], now, now, event[:], 12.0, 104.0, nil, inboxBacklogCap).Scan(&status); err != nil || status != "accepted" {
		t.Fatalf("enqueue: %s %v", status, err)
	}
	if _, err := dbs.runtime.Latest(ctx, token); !errors.Is(err, ingest.ErrNotFound) {
		t.Fatalf("pending fix visible before drain: %v", err)
	}
	results, err := dbs.worker.DrainInbox(ctx, 10, 3, 0)
	if err != nil || len(results) != 1 || results[0].Outcome != "completed" {
		t.Fatalf("drain: %v %v", results, err)
	}
	latest, err := dbs.runtime.Latest(ctx, token)
	if err != nil || latest.Latitude == nil || latest.Longitude == nil || *latest.Latitude != 12 || *latest.Longitude != 104 || !latest.FixTime.Equal(now) {
		t.Fatalf("drained latest: %+v %v", latest, err)
	}
}

func TestDB05MigrationBackfill(t *testing.T) {
	ctx, p := migrationDB(t)
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "CREATE SCHEMA zalgps_v2"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, ledgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms[:4] {
		if _, err = tx.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.tenants(id) VALUES('backfill-test')"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('backfill-test','device',decode(repeat('01',32),'hex'))"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES ('backfill-test','device',decode(repeat('02',32),'hex'),clock_timestamp(),clock_timestamp(),1,2),('backfill-test','device',decode(repeat('03',32),'hex'),clock_timestamp()+interval '1 second',clock_timestamp(),3,4)`); err != nil {
		t.Fatal(err)
	}
	if err = p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.latest_state").Scan(&count); err != nil || count != 1 {
		t.Fatalf("backfilled rows: %d %v", count, err)
	}
	var fp []byte
	if err = p.pool.QueryRow(ctx, "SELECT fingerprint FROM zalgps_v2.latest_state WHERE tenant_id='backfill-test' AND device_id='device'").Scan(&fp); err != nil || len(fp) != 32 || fp[31] != 3 {
		t.Fatalf("backfill chose wrong fix: %x %v", fp, err)
	}
}

func TestDB05MigrationFreshDatabase(t *testing.T) {
	ctx, p := migrationDB(t)
	if err := p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.latest_state").Scan(&count); err != nil || count != 0 {
		t.Fatalf("fresh latest_state rows: %d %v", count, err)
	}
}
func TestDB05BackfillCeilingFailsBeforeMutation(t *testing.T) {
	ctx, p := migrationDB(t)
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "CREATE SCHEMA zalgps_v2"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, ledgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms[:4] {
		if _, err = tx.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.tenants(id) VALUES('ceiling-test')"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, "INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('ceiling-test','device',decode(repeat('01',32),'hex'))"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) SELECT 'ceiling-test','device',pg_catalog.sha256(pg_catalog.int8send(i::bigint)),clock_timestamp(),clock_timestamp(),1,2 FROM generate_series(1,100001) i`); err != nil {
		t.Fatal(err)
	}
	if err = p.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "positions table exceeds pilot ceiling") {
		t.Fatalf("expected explicit backfill ceiling rejection: %v", err)
	}
	var exists bool
	if err = p.pool.QueryRow(ctx, "SELECT to_regclass('zalgps_v2.latest_state') IS NOT NULL").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("failed migration left latest_state table")
	}
}

func TestDB05WorkerHasNoDirectLatestStateAccess(t *testing.T) {
	dbs := roleTestDB(t)
	if err := dbs.worker.CheckWorkerSchema(dbs.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := dbs.worker.pool.Exec(dbs.ctx, "SELECT * FROM zalgps_v2.latest_state"); err == nil {
		t.Fatal("worker has direct latest_state access")
	}
}

func TestDB05SchemaRejectsTriggerAndInheritedPrivilegeDrift(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	if err := dbs.runtime.CheckRuntimeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := dbs.worker.CheckWorkerSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := dbs.migrator.pool.Exec(ctx, "ALTER TABLE zalgps_v2.positions DISABLE TRIGGER positions_latest_state_update"); err != nil {
		t.Fatal(err)
	}
	if err := dbs.runtime.CheckRuntimeSchema(ctx); err == nil {
		t.Fatal("runtime accepted disabled projection trigger")
	}
	if err := dbs.worker.CheckWorkerSchema(ctx); err == nil {
		t.Fatal("worker accepted disabled projection trigger")
	}
	if _, err := dbs.migrator.pool.Exec(ctx, "ALTER TABLE zalgps_v2.positions ENABLE TRIGGER positions_latest_state_update"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"latest_state", "positions"} {
		if _, err := dbs.migrator.pool.Exec(ctx, "GRANT SELECT ON zalgps_v2."+pgx.Identifier{table}.Sanitize()+" TO zalgps_test_schema_create"); err != nil {
			t.Fatal(err)
		}
		if err := dbs.runtime.CheckRuntimeSchema(ctx); err == nil {
			t.Fatalf("runtime accepted inherited SELECT on %s", table)
		}
		if _, err := dbs.migrator.pool.Exec(ctx, "REVOKE SELECT ON zalgps_v2."+pgx.Identifier{table}.Sanitize()+" FROM zalgps_test_schema_create"); err != nil {
			t.Fatal(err)
		}
	}
	if err := dbs.runtime.CheckRuntimeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := dbs.worker.CheckWorkerSchema(ctx); err != nil {
		t.Fatal(err)
	}
}
