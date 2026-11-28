package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

func randomKey(t *testing.T) [32]byte {
	t.Helper()
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		t.Fatal(e)
	}
	k, e := ingest.HashToken(hex.EncodeToString(b[:]))
	if e != nil {
		t.Fatal(e)
	}
	return k
}
func TestPostgresIntegration(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrator, e := Open(ctx, migratorDSN)
	if e != nil {
		t.Fatal(e)
	}
	if e = migrator.Migrate(ctx); e != nil {
		migrator.Close()
		t.Fatal(e)
	}
	defer migrator.Close()
	runtime, e := Open(ctx, runtimeDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	provisioner, e := Open(ctx, provisionerDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer provisioner.Close()
	if e = runtime.CheckRuntimeSchema(ctx); e != nil {
		t.Fatal(e)
	}
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	a, b := "test-a-"+hex.EncodeToString(suffix[:]), "test-b-"+hex.EncodeToString(suffix[:])
	ka, kb, kc := randomKey(t), randomKey(t), randomKey(t)
	for _, x := range []struct {
		tenant string
		k      [32]byte
	}{{a, ka}, {b, kb}} {
		if e = provisioner.Enroll(ctx, x.tenant, "same-device", x.k); e != nil {
			t.Fatal(e)
		}
	}
	if e = provisioner.Enroll(ctx, b, "other-device", ka); e == nil {
		t.Fatal("duplicate token allowed")
	}
	lat, lon := -45.25, 12.5
	now := time.Now().UTC().Truncate(time.Microsecond)
	pos := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	if ok, e := runtime.Accept(ctx, ka, pos, now); e != nil || !ok {
		t.Fatalf("insert: %v %v", ok, e)
	}
	var x, y float64
	var srid int
	if e = migrator.pool.QueryRow(ctx, `SELECT public.ST_X(location::public.geometry), public.ST_Y(location::public.geometry), public.ST_SRID(location::public.geometry) FROM zalgps_v2.positions WHERE tenant_id=$1 AND device_id='same-device'`, a).Scan(&x, &y, &srid); e != nil || x != lon || y != lat || srid != 4326 {
		t.Fatalf("ingest spatial projection mismatch: %v", e)
	}
	if ok, e := runtime.Accept(ctx, ka, pos, now); e != nil || ok {
		t.Fatalf("duplicate: %v %v", ok, e)
	}
	late := pos
	late.FixTime = now.Add(-time.Hour)
	if ok, e := runtime.Accept(ctx, ka, late, now); e != nil || !ok {
		t.Fatalf("late: %v %v", ok, e)
	}
	if _, e = runtime.Latest(ctx, kb); !errors.Is(e, ingest.ErrNotFound) {
		t.Fatalf("cross tenant read: %v", e)
	}
	if ok, e := runtime.Accept(ctx, kb, pos, now); e != nil || !ok {
		t.Fatalf("tenant scoped dedup: %v %v", ok, e)
	}
	r, e := runtime.Latest(ctx, ka)
	if e != nil || r.TenantID != a || !r.FixTime.Equal(now) {
		t.Fatalf("latest: %v", e)
	}
	if e = provisioner.Rotate(ctx, a, "same-device", kc); e != nil {
		t.Fatal(e)
	}
	if _, e = runtime.Latest(ctx, ka); !errors.Is(e, ingest.ErrUnauthorized) {
		t.Fatal("old token still active")
	}
	if _, e = runtime.Latest(ctx, kc); e != nil {
		t.Fatal(e)
	}
	if e = provisioner.Revoke(ctx, a, "same-device"); e != nil {
		t.Fatal(e)
	}
	if _, e = runtime.Accept(ctx, kc, pos, now); !errors.Is(e, ingest.ErrUnauthorized) {
		t.Fatal("revoked token accepted")
	}
	if _, e = runtime.Latest(ctx, kb); e != nil {
		t.Fatal("other tenant affected")
	}
}

func TestPostgresRoleBoundaries(t *testing.T) {
	dsn := map[string]string{
		"runtime":     os.Getenv("ZALGPS_RUNTIME_DATABASE_URL"),
		"provisioner": os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL"),
	}
	if dsn["runtime"] == "" || dsn["provisioner"] == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for role, url := range dsn {
		pool, err := pgxpool.New(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		checks := []string{"SELECT * FROM zalgps_v2.devices", "SELECT token_hash FROM zalgps_v2.devices", "INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES ('x','y',decode('00','hex'))", "UPDATE zalgps_v2.devices SET revoked=true", "CREATE TABLE zalgps_v2.forbidden(id int)"}
		if role == "runtime" {
			checks = append(checks, "SELECT * FROM zalgps_v2.positions", "SELECT zalgps_v2.enroll_device('x','y',decode('00','hex'))")
		} else {
			checks = append(checks, "SELECT zalgps_v2.accept_position(decode('00','hex'),now(),now(),decode('00','hex'),0,0,NULL)", "SELECT zalgps_v2.latest_position(decode('00','hex'))")
		}
		for _, query := range checks {
			if _, err = pool.Exec(ctx, query); err == nil {
				pool.Close()
				t.Fatalf("%s unexpectedly allowed unauthorized SQL", role)
			} else {
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
					pool.Close()
					t.Fatalf("%s unauthorized SQL returned unexpected error class", role)
				}
			}
		}
		pool.Close()
	}
}

func TestPostgresDirectFunctionDeny(t *testing.T) {
	dsn := map[string]string{
		"runtime":     os.Getenv("ZALGPS_RUNTIME_DATABASE_URL"),
		"provisioner": os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL"),
	}
	if dsn["runtime"] == "" || dsn["provisioner"] == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for role, url := range dsn {
		pool, err := pgxpool.New(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		// authenticate_device must be denied to both runtime and provisioner
		if _, err = pool.Exec(ctx, "SELECT zalgps_v2.authenticate_device(decode('00','hex'))"); err == nil {
			pool.Close()
			t.Fatalf("%s unexpectedly allowed authenticate_device", role)
		} else {
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
				pool.Close()
				t.Fatalf("%s authenticate_device returned unexpected error class", role)
			}
		}
		if _, err = pool.Exec(ctx, "SELECT location FROM zalgps_v2.positions LIMIT 1"); err == nil {
			pool.Close()
			t.Fatalf("%s unexpectedly read positions.location", role)
		} else {
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
				pool.Close()
				t.Fatalf("%s location read returned unexpected error class", role)
			}
		}
		pool.Close()
	}
}

func TestPostgresTenantIsolation(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrator, e := Open(ctx, migratorDSN)
	if e != nil {
		t.Fatal(e)
	}
	if e = migrator.Migrate(ctx); e != nil {
		migrator.Close()
		t.Fatal(e)
	}
	migrator.Close()
	runtime, e := Open(ctx, runtimeDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	provisioner, e := Open(ctx, provisionerDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer provisioner.Close()
	// Provision two tenants with same device ID
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	tenantA := "tenant-a-" + hex.EncodeToString(suffix[:])
	tenantB := "tenant-b-" + hex.EncodeToString(suffix[:])
	deviceID := "same-device"
	keyA, keyB := randomKey(t), randomKey(t)
	if e = provisioner.Enroll(ctx, tenantA, deviceID, keyA); e != nil {
		t.Fatal(e)
	}
	if e = provisioner.Enroll(ctx, tenantB, deviceID, keyB); e != nil {
		t.Fatal(e)
	}
	// Runtime should only see its own tenant data
	lat, lon := 0.0, 0.0
	now := time.Now().UTC().Truncate(time.Microsecond)
	pos := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	if ok, e := runtime.Accept(ctx, keyA, pos, now); e != nil || !ok {
		t.Fatalf("tenant A accept: %v %v", ok, e)
	}
	if _, e = runtime.Latest(ctx, keyB); !errors.Is(e, ingest.ErrNotFound) {
		t.Fatalf("tenant B sees A: %v", e)
	}
	if ok, e := runtime.Accept(ctx, keyB, pos, now); e != nil || !ok {
		t.Fatalf("tenant B accept: %v %v", ok, e)
	}
	if r, e := runtime.Latest(ctx, keyA); e != nil || r.TenantID != tenantA {
		t.Fatalf("tenant A isolation: %v", e)
	}
	if r, e := runtime.Latest(ctx, keyB); e != nil || r.TenantID != tenantB {
		t.Fatalf("tenant B isolation: %v", e)
	}
}

func TestPostgresRuntimeSchemaRejectsInheritedCreate(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, migratorDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	runtime, err := Open(ctx, runtimeDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	provisioner, err := pgxpool.New(ctx, provisionerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer provisioner.Close()
	if err = runtime.CheckRuntimeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var publicCreate, runtimeCreate, provisionerCreate bool
	err = runtime.pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM pg_catalog.pg_namespace n CROSS JOIN LATERAL pg_catalog.aclexplode(n.nspacl) a WHERE n.nspname='zalgps_v2' AND a.grantee=0 AND a.privilege_type='CREATE'),
		pg_catalog.has_schema_privilege('zalgps_runtime','zalgps_v2','CREATE'),
		pg_catalog.has_schema_privilege('zalgps_provisioner','zalgps_v2','CREATE')`).Scan(&publicCreate, &runtimeCreate, &provisionerCreate)
	if err != nil || publicCreate || runtimeCreate || provisionerCreate {
		t.Fatalf("unexpected schema CREATE privileges: %v", err)
	}
	var roleMember bool
	err = runtime.pool.QueryRow(ctx, `SELECT pg_catalog.pg_has_role('zalgps_runtime','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_provisioner','zalgps_functions','MEMBER') OR pg_catalog.pg_has_role('zalgps_runtime','zalgps_migrator','MEMBER') OR pg_catalog.pg_has_role('zalgps_provisioner','zalgps_migrator','MEMBER')`).Scan(&roleMember)
	if err != nil || roleMember {
		t.Fatalf("application role inherits privileged role: %v", err)
	}
	for _, role := range []struct {
		name string
		pool *pgxpool.Pool
	}{{"runtime", runtime.pool}, {"provisioner", provisioner}} {
		var tableAccess, privateFunction bool
		err = role.pool.QueryRow(ctx, `SELECT
			pg_catalog.has_table_privilege(current_user,'zalgps_v2.devices','SELECT') OR pg_catalog.has_table_privilege(current_user,'zalgps_v2.devices','INSERT') OR pg_catalog.has_table_privilege(current_user,'zalgps_v2.devices','UPDATE') OR pg_catalog.has_table_privilege(current_user,'zalgps_v2.devices','DELETE'),
			pg_catalog.has_function_privilege(current_user,'zalgps_v2.authenticate_device(bytea)','EXECUTE')`).Scan(&tableAccess, &privateFunction)
		if err != nil || tableAccess || privateFunction {
			t.Fatalf("%s has direct table access or private function EXECUTE: %v", role.name, err)
		}
	}
	const group = "zalgps_test_schema_create"
	// The disposable cluster bootstrap pre-creates this unprivileged group
	// and grants membership to runtime. Migrator needs no CREATEROLE.
	defer func() {
		if _, err := admin.Exec(context.Background(), "REVOKE CREATE ON SCHEMA zalgps_v2 FROM "+group); err != nil {
			t.Errorf("revoke test schema grant: %v", err)
		}
	}()
	if _, err = admin.Exec(ctx, "GRANT CREATE ON SCHEMA zalgps_v2 TO "+group); err != nil {
		t.Fatal(err)
	}
	if err = runtime.CheckRuntimeSchema(ctx); err == nil {
		t.Fatal("runtime schema accepted inherited CREATE privilege")
	}
}

// Transaction rollback check. This is not a process-crash/lost-ACK simulation.
func TestPostgresInboxOutboxTransactionRollback(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrator, e := Open(ctx, migratorDSN)
	if e != nil {
		t.Fatal(e)
	}
	if e = migrator.Migrate(ctx); e != nil {
		migrator.Close()
		t.Fatal(e)
	}
	defer migrator.Close()
	runtime, e := Open(ctx, runtimeDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	provisioner, e := Open(ctx, provisionerDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer provisioner.Close()
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	tenant := "test-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if e = provisioner.Enroll(ctx, tenant, "device", key); e != nil {
		t.Fatal(e)
	}
	lat, lon := 1.0, 2.0
	now := time.Now().UTC().Truncate(time.Microsecond)
	pos := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	fingerprintBytes, e := json.Marshal(pos)
	if e != nil {
		t.Fatal(e)
	}
	fingerprint := sha256.Sum256(fingerprintBytes)
	// Explicit tx exercises same triad writes, then rollback proves transaction atomicity.
	tx, e := migrator.pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	_, e = tx.Exec(ctx, `SELECT zalgps_v2.accept_position_inbox($1,$2,$3,$4,$5,$6,$7,$8)`, key[:], pos.FixTime, now, fingerprint[:], *pos.Latitude, *pos.Longitude, pos.SpeedKPH, 1000)
	if e != nil {
		tx.Rollback(context.Background())
		t.Fatal(e)
	}
	if e = tx.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	var total int
	if e = migrator.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id=$1)+(SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id=$1)+(SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id=$1)`, tenant).Scan(&total); e != nil || total != 0 {
		t.Fatalf("rollback left rows: %d %v", total, e)
	}
	// Normal accept writes the full triad.
	ok, e := runtime.Accept(ctx, key, pos, now)
	if e != nil || !ok {
		t.Fatalf("accept: %v %v", ok, e)
	}
	var inboxCount, outboxCount, positionCount int
	if e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&inboxCount); e != nil || inboxCount != 1 {
		t.Fatalf("inbox: %v %v", inboxCount, e)
	}
	if e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&outboxCount); e != nil || outboxCount != 1 {
		t.Fatalf("outbox: %v %v", outboxCount, e)
	}
	if e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&positionCount); e != nil || positionCount != 1 {
		t.Fatalf("positions: %v %v", positionCount, e)
	}
}

func TestPostgresMultipleSyncAcceptsWithPendingOutbox(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrator, err := Open(ctx, migratorDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer migrator.Close()
	if err = migrator.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	runtime, err := Open(ctx, runtimeDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	provisioner, err := Open(ctx, provisionerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer provisioner.Close()
	var suffix [8]byte
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	tenant := "sync-pending-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if err = provisioner.Enroll(ctx, tenant, "device", key); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	lat, lon := 1.0, 2.0
	for i := range 3 {
		pos := ingest.Position{FixTime: now.Add(time.Duration(i) * time.Second), Latitude: &lat, Longitude: &lon}
		accepted, err := runtime.Accept(ctx, key, pos, now.Add(time.Duration(i)*time.Second))
		if err != nil || !accepted {
			t.Fatalf("accept %d: %v %v", i, accepted, err)
		}
	}
	var inboxCompleted, outboxPending int
	if err = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id=$1 AND device_id='device' AND status='completed'`, tenant).Scan(&inboxCompleted); err != nil || inboxCompleted != 3 {
		t.Fatalf("completed inbox events: %d %v", inboxCompleted, err)
	}
	if err = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id=$1 AND device_id='device' AND status='pending'`, tenant).Scan(&outboxPending); err != nil || outboxPending != 3 {
		t.Fatalf("pending outbox events: %d %v", outboxPending, err)
	}
}

func TestPostgresInboxDrainReplayIdempotence(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, runtime, worker, provisioner := dbs.ctx, dbs.migrator, dbs.runtime, dbs.worker, dbs.provisioner
	var e error
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	tenant := "test-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if e = provisioner.Enroll(ctx, tenant, "device", key); e != nil {
		t.Fatal(e)
	}
	lat, lon := 3.0, 4.0
	now := time.Now().UTC().Truncate(time.Microsecond)
	pos := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	if ok, e := runtime.Accept(ctx, key, pos, now); e != nil || !ok {
		t.Fatalf("accept: %v %v", ok, e)
	}
	// Simulate commit success followed by lost ACK: retry identical request; durable key returns duplicate.
	if ok, e := runtime.Accept(ctx, key, pos, now); e != nil || ok {
		t.Fatalf("lost-ACK retry: %v %v", ok, e)
	}
	var inboxCount, outboxCount, positionCount int
	if e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&inboxCount); e != nil {
		t.Fatal(e)
	}
	if e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&outboxCount); e != nil {
		t.Fatal(e)
	}
	if e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&positionCount); e != nil {
		t.Fatal(e)
	}
	if inboxCount != 1 || outboxCount != 1 || positionCount != 1 {
		t.Fatalf("retry duplicated triad: inbox=%d outbox=%d positions=%d", inboxCount, outboxCount, positionCount)
	}
	// Existing completed receipt is terminal. Rewind only in isolated fixture to exercise replay path.
	_, e = migrator.pool.Exec(ctx, `UPDATE zalgps_v2.device_inbox SET status='completed',processed_at=clock_timestamp() WHERE tenant_id=$1 AND device_id='device'`, tenant)
	if e != nil {
		t.Fatal(e)
	}
	results, e := worker.DrainInbox(ctx, 10, 3, 100*time.Millisecond)
	if e != nil || len(results) != 0 {
		t.Fatalf("completed event replayed: %v %v", results, e)
	}
	_, e = migrator.pool.Exec(ctx, `UPDATE zalgps_v2.device_inbox SET status='pending',attempts=0,next_retry_at=clock_timestamp() WHERE tenant_id=$1 AND device_id='device'`, tenant)
	if e != nil {
		t.Fatal(e)
	}
	results, e = worker.DrainInbox(ctx, 10, 3, 100*time.Millisecond)
	if e != nil || len(results) != 1 || results[0].Outcome != "completed" {
		t.Fatalf("replay: %v %v", results, e)
	}
	results, e = worker.DrainInbox(ctx, 10, 3, 100*time.Millisecond)
	if e != nil || len(results) != 0 {
		t.Fatalf("second drain: %v %v", results, e)
	}
	if e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&outboxCount); e != nil || outboxCount != 1 {
		t.Fatalf("replay duplicated outbox: %v %v", outboxCount, e)
	}
}

func TestPostgresInboxDrainOrderNoOvertake(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, worker, provisioner := dbs.ctx, dbs.migrator, dbs.worker, dbs.provisioner
	var e error
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	tenant := "test-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if e = provisioner.Enroll(ctx, tenant, "device", key); e != nil {
		t.Fatal(e)
	}
	// Two recovery fixtures for one device. The worker may process only the
	// oldest outstanding event per device per claim.
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i := 1; i <= 2; i++ {
		var id [32]byte
		id[31] = byte(i)
		fix := now.Add(-time.Duration(i) * time.Hour)
		_, e = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at)
		VALUES($1,'device',$2,$3,jsonb_build_object('fix_time',$4::timestamptz,'received_at',$5::timestamptz,'latitude',5.0,'longitude',6.0,'speed_kph',0),'pending',$5,$5)`, tenant, id[:], i, fix, now)
		if e != nil {
			t.Fatal(e)
		}
	}
	// Older delayed retry must block newer events, even when newer event is due.
	_, e = migrator.pool.Exec(ctx, `UPDATE zalgps_v2.device_inbox SET next_retry_at=clock_timestamp()+interval '1 hour' WHERE tenant_id=$1 AND device_id='device' AND accepted_seq=1`, tenant)
	if e != nil {
		t.Fatal(e)
	}
	results, e := worker.DrainInbox(ctx, 10, 3, 100*time.Millisecond)
	if e != nil {
		t.Fatal(e)
	}
	if len(results) != 0 {
		t.Fatalf("new event overtook delayed older retry: %v", results)
	}
	// Quarantined older events also block later sequence until resolved.
	_, e = migrator.pool.Exec(ctx, `UPDATE zalgps_v2.device_inbox SET status='quarantined' WHERE tenant_id=$1 AND device_id='device' AND accepted_seq=1`, tenant)
	if e != nil {
		t.Fatal(e)
	}
	_, e = migrator.pool.Exec(ctx, `UPDATE zalgps_v2.device_inbox SET status='pending',next_retry_at=clock_timestamp() WHERE tenant_id=$1 AND device_id='device' AND accepted_seq=2`, tenant)
	if e != nil {
		t.Fatal(e)
	}
	results, e = worker.DrainInbox(ctx, 10, 3, 100*time.Millisecond)
	if e != nil {
		t.Fatal(e)
	}
	if len(results) != 0 {
		t.Fatalf("new event overtook quarantined older retry: %v", results)
	}
	_, e = migrator.pool.Exec(ctx, `UPDATE zalgps_v2.device_inbox SET status='pending',next_retry_at=clock_timestamp() WHERE tenant_id=$1 AND device_id='device' AND accepted_seq=1`, tenant)
	if e != nil {
		t.Fatal(e)
	}
	results, e = worker.DrainInbox(ctx, 10, 3, 100*time.Millisecond)
	if e != nil {
		t.Fatal(e)
	}
	if len(results) != 1 || results[0].EventID[31] != 1 || results[0].Outcome != "completed" {
		t.Fatalf("first ordered drain: %v", results)
	}
	results, e = worker.DrainInbox(ctx, 10, 3, 100*time.Millisecond)
	if e != nil || len(results) != 1 || results[0].EventID[31] != 2 || results[0].Outcome != "completed" {
		t.Fatalf("second ordered drain: %v %v", results, e)
	}

}

func TestPostgresWorkerFunctionACL(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrator, e := Open(ctx, migratorDSN)
	if e != nil {
		t.Fatal(e)
	}
	if e = migrator.Migrate(ctx); e != nil {
		migrator.Close()
		t.Fatal(e)
	}
	defer migrator.Close()
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	tenant := "test-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	_, e = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.tenants(id) VALUES($1) ON CONFLICT DO NOTHING`, tenant)
	if e != nil {
		t.Fatal(e)
	}
	_, e = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES($1,'device',$2) ON CONFLICT DO NOTHING`, tenant, key[:])
	if e != nil {
		t.Fatal(e)
	}
	_, e = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at)
		VALUES($1,'device',decode('0000000000000000000000000000000000000000000000000000000000000010','hex'),10,
		'{"fix_time":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","received_at":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","latitude":7.0,"longitude":8.0,"speed_kph":0}',
		'pending',`+time.Now().UTC().Format(time.RFC3339Nano)+`,`+time.Now().UTC().Format(time.RFC3339Nano)+`)`, tenant)
	if e != nil {
		t.Fatal(e)
	}
	runtime, e := Open(ctx, runtimeDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	_, e = runtime.ClaimOutbox(ctx, "worker1", 10, 3, time.Second)
	if e == nil {
		t.Fatal("runtime should not claim outbox")
	}
	var pgErr *pgconn.PgError
	if !errors.As(e, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("runtime deny class: %v", e)
	}
	_, e = runtime.DrainInbox(ctx, 10, 3, time.Second)
	if e == nil {
		t.Fatal("runtime should not drain")
	}
	if !errors.As(e, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("runtime deny drain: %v", e)
	}
	provisioner, e := Open(ctx, provisionerDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer provisioner.Close()
	_, e = provisioner.ClaimOutbox(ctx, "worker1", 10, 3, time.Second)
	if e == nil {
		t.Fatal("provisioner should not claim outbox")
	}
	if !errors.As(e, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("provisioner deny: %v", e)
	}
	_, e = provisioner.DrainInbox(ctx, 10, 3, time.Second)
	if e == nil {
		t.Fatal("provisioner should not drain")
	}
	if !errors.As(e, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("provisioner deny drain: %v", e)
	}
}

func TestPostgresRevokeSerialization(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrator, e := Open(ctx, migratorDSN)
	if e != nil {
		t.Fatal(e)
	}
	if e = migrator.Migrate(ctx); e != nil {
		migrator.Close()
		t.Fatal(e)
	}
	defer migrator.Close()
	runtime, e := Open(ctx, runtimeDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	provisioner, e := Open(ctx, provisionerDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer provisioner.Close()
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	tenant := "test-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if e = provisioner.Enroll(ctx, tenant, "device", key); e != nil {
		t.Fatal(e)
	}
	lat, lon := 9.0, 10.0
	now := time.Now().UTC().Truncate(time.Microsecond)
	pos := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	if ok, e := runtime.Accept(ctx, key, pos, now); e != nil || !ok {
		t.Fatalf("accept before revoke: %v %v", ok, e)
	}
	if e = provisioner.Revoke(ctx, tenant, "device"); e != nil {
		t.Fatal(e)
	}
	if _, e = runtime.Accept(ctx, key, pos, now); !errors.Is(e, ingest.ErrUnauthorized) {
		t.Fatal("accept after revoke should fail")
	}
	var inboxCount int
	e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&inboxCount)
	if e != nil || inboxCount != 1 {
		t.Fatalf("inbox preserved after revoke: %v %v", inboxCount, e)
	}
	var drainCount int
	e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&drainCount)
	if e != nil || drainCount != 1 {
		t.Fatalf("outbox preserved after revoke: %v %v", drainCount, e)
	}
}
func TestPostgresConcurrentDuplicate(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrator, e := Open(ctx, migratorDSN)
	if e != nil {
		t.Fatal(e)
	}
	if e = migrator.Migrate(ctx); e != nil {
		migrator.Close()
		t.Fatal(e)
	}
	defer migrator.Close()
	runtime, e := Open(ctx, runtimeDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	provisioner, e := Open(ctx, provisionerDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer provisioner.Close()
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	tenant := "test-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if e = provisioner.Enroll(ctx, tenant, "device", key); e != nil {
		t.Fatal(e)
	}
	lat, lon := 1.0, 2.0
	pos := ingest.Position{FixTime: time.Now().UTC().Truncate(time.Microsecond), Latitude: &lat, Longitude: &lon}
	const workers = 8
	results := make([]bool, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = runtime.Accept(ctx, key, pos, pos.FixTime)
		}(i)
	}
	wg.Wait()
	accepted := 0
	for i := range workers {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if results[i] {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("concurrent duplicates accepted %d times", accepted)
	}
	var count int
	if e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&count); e != nil || count != 1 {
		t.Fatalf("duplicate inbox count: %d %v", count, e)
	}
}

func TestPostgresInboxBackpressureCap(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrator, e := Open(ctx, migratorDSN)
	if e != nil {
		t.Fatal(e)
	}
	if e = migrator.Migrate(ctx); e != nil {
		migrator.Close()
		t.Fatal(e)
	}
	defer migrator.Close()
	runtime, e := Open(ctx, runtimeDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	provisioner, e := Open(ctx, provisionerDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer provisioner.Close()
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	tenant := "test-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if e = provisioner.Enroll(ctx, tenant, "device", key); e != nil {
		t.Fatal(e)
	}
	// Pre-fill the caller-configured hard cap (short of global 100000) with unrelated device fixture rows.
	for i := range inboxBacklogCap {
		var id [32]byte
		id[0], id[1] = byte(i>>8), byte(i)
		if _, e = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES($1,'device',$2,$3,'{}','pending',clock_timestamp(),clock_timestamp())`, tenant, id[:], int64(i+100)); e != nil {
			t.Fatal(e)
		}
	}
	lat, lon := 3.0, 4.0
	pos := ingest.Position{FixTime: time.Now().UTC().Truncate(time.Microsecond), Latitude: &lat, Longitude: &lon}
	var eventKey [32]byte
	if _, e = rand.Read(eventKey[:]); e != nil {
		t.Fatal(e)
	}
	var result string
	e = runtime.pool.QueryRow(ctx, `SELECT zalgps_v2.accept_position_inbox($1,$2,$3,$4,$5,$6,$7,$8)`, key[:], pos.FixTime, pos.FixTime, eventKey[:], *pos.Latitude, *pos.Longitude, pos.SpeedKPH, inboxBacklogCap).Scan(&result)
	if e != nil || result != "backpressure" {
		t.Fatalf("backpressure result=%q err=%v", result, e)
	}
}
func TestPostgresOptionalSpeedIdentity(t *testing.T) {
	migratorDSN := os.Getenv("ZALGPS_MIGRATOR_DATABASE_URL")
	runtimeDSN := os.Getenv("ZALGPS_RUNTIME_DATABASE_URL")
	provisionerDSN := os.Getenv("ZALGPS_PROVISIONER_DATABASE_URL")
	if migratorDSN == "" || runtimeDSN == "" || provisionerDSN == "" {
		if os.Getenv("ZALGPS_REQUIRE_ROLE_TESTS") == "1" {
			t.Fatal("required role-separated integration database not configured")
		}
		t.Skip("disposable role-separated integration database not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	migrator, e := Open(ctx, migratorDSN)
	if e != nil {
		t.Fatal(e)
	}
	if e = migrator.Migrate(ctx); e != nil {
		migrator.Close()
		t.Fatal(e)
	}
	defer migrator.Close()
	runtime, e := Open(ctx, runtimeDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	provisioner, e := Open(ctx, provisionerDSN)
	if e != nil {
		t.Fatal(e)
	}
	defer provisioner.Close()
	var suffix [8]byte
	if _, e = rand.Read(suffix[:]); e != nil {
		t.Fatal(e)
	}
	tenant := "test-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if e = provisioner.Enroll(ctx, tenant, "device", key); e != nil {
		t.Fatal(e)
	}
	lat, lon := 1.0, 2.0
	now := time.Now().UTC().Truncate(time.Microsecond)
	absent := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	zero := 0.0
	explicitZero := absent
	explicitZero.SpeedKPH = &zero
	if ok, e := runtime.Accept(ctx, key, absent, now); e != nil || !ok {
		t.Fatalf("accept absent speed: %v %v", ok, e)
	}
	if ok, e := runtime.Accept(ctx, key, explicitZero, now); e != nil || !ok {
		t.Fatalf("explicit zero should be distinct event: %v %v", ok, e)
	}
	if ok, e := runtime.Accept(ctx, key, absent, now); e != nil || ok {
		t.Fatalf("identical absent-speed retry should duplicate: %v %v", ok, e)
	}
	var count int
	if e = migrator.pool.QueryRow(ctx, `SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id=$1 AND device_id='device'`, tenant).Scan(&count); e != nil || count != 2 {
		t.Fatalf("distinct optional-value identities: %d %v", count, e)
	}
}
