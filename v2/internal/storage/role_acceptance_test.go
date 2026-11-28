package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

func TestPostgresPoolAndRevocationBoundary(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	migrator, runtime, provisioner := dbs.migrator, dbs.runtime, dbs.provisioner
	var err error
	if err = migrator.CheckRuntimeSchema(ctx); err == nil {
		t.Fatal("migrator accepted as runtime")
	}
	if err = runtime.CheckRuntimeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err = provisioner.CheckRuntimeSchema(ctx); err == nil {
		t.Fatal("provisioner accepted as runtime")
	}
	runtime.pool.Config().MaxConns = 1

	var suffix [8]byte
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	a, b := "pool-a-"+hex.EncodeToString(suffix[:]), "pool-b-"+hex.EncodeToString(suffix[:])
	ka, kb, unknown := randomKey(t), randomKey(t), randomKey(t)
	if err = provisioner.Enroll(ctx, a, "same", ka); err != nil {
		t.Fatal(err)
	}
	if err = provisioner.Enroll(ctx, b, "same", kb); err != nil {
		t.Fatal(err)
	}

	var pidBefore, pidAfter int
	if err = runtime.pool.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pidBefore); err != nil {
		t.Fatal(err)
	}
	// Deliberately leave caller-controlled session state in the only connection.
	if _, err = runtime.pool.Exec(ctx, "SELECT set_config('zalgps.tenant_id',$1,false), set_config('zalgps.device_id','same',false)", b); err != nil {
		t.Fatal(err)
	}
	lat, lon := 12.0, 104.0
	now := time.Now().UTC().Truncate(time.Microsecond)
	pos := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	if inserted, e := runtime.Accept(ctx, ka, pos, now); e != nil || !inserted {
		t.Fatalf("tenant A insert: %v %v", inserted, e)
	}
	if _, e := runtime.Latest(ctx, kb); !errors.Is(e, ingest.ErrNotFound) {
		t.Fatalf("caller context leaked tenant A: %v", e)
	}
	if _, e := runtime.Latest(ctx, unknown); !errors.Is(e, ingest.ErrUnauthorized) {
		t.Fatalf("unknown token: %v", e)
	}
	if inserted, e := runtime.Accept(ctx, kb, pos, now); e != nil || !inserted {
		t.Fatalf("tenant B insert: %v %v", inserted, e)
	}
	for _, x := range []struct {
		key    [32]byte
		tenant string
	}{{ka, a}, {kb, b}, {ka, a}} {
		r, e := runtime.Latest(ctx, x.key)
		if e != nil || r.TenantID != x.tenant {
			t.Fatalf("reused connection tenant mismatch: %v", e)
		}
	}
	if err = runtime.pool.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pidAfter); err != nil || pidBefore != pidAfter {
		t.Fatal("pool reuse not demonstrated")
	}

	for _, query := range []string{
		"SELECT * FROM zalgps_v2.tenants",
		"SELECT * FROM zalgps_v2.positions",
		"UPDATE zalgps_v2.schema_migrations SET checksum=repeat('0',64)",
		"SET ROLE zalgps_functions",
		"SET ROLE zalgps_migrator",
	} {
		// Always roll back, including when a security regression unexpectedly allows SQL.
		tx, e := runtime.pool.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		_, e = tx.Exec(ctx, query)
		_ = tx.Rollback(ctx)
		var pe *pgconn.PgError
		if !errors.As(e, &pe) || pe.Code != "42501" {
			t.Fatal("runtime permission boundary did not return insufficient privilege")
		}
	}

	// Hold the token's row lock in an uncommitted ingest. Revocation must
	// not pass that lock; lock_timeout makes the assertion deterministic.
	tx, err := runtime.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	fp := randomKey(t)
	var inserted string
	err = tx.QueryRow(ctx, "SELECT zalgps_v2.accept_position_inbox($1,$2,$3,$4,$5,$6,$7,$8)", ka[:], now.Add(time.Second), now, fp[:], lat, lon, nil, inboxBacklogCap).Scan(&inserted)
	if err != nil || inserted != "accepted" {
		t.Fatalf("locked ingest: %v %v", inserted, err)
	}
	ptx, err := provisioner.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ptx.Rollback(context.Background())
	if _, err = ptx.Exec(ctx, "SET LOCAL lock_timeout='150ms'"); err != nil {
		t.Fatal(err)
	}
	_, err = ptx.Exec(ctx, "SELECT zalgps_v2.revoke_device($1,$2)", a, "same")
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "55P03" {
		t.Fatal("revocation did not serialize with ingest lock")
	}
	if err = ptx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = provisioner.Revoke(ctx, a, "same"); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Accept(ctx, ka, pos, now); !errors.Is(err, ingest.ErrUnauthorized) {
		t.Fatal("revoked token accepted after commit")
	}
	if r, e := runtime.Latest(ctx, kb); e != nil || r.TenantID != b {
		t.Fatal("other tenant affected by revocation")
	}
}

func TestWorkerClaimFencing(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, provisioner, worker := dbs.ctx, dbs.migrator, dbs.provisioner, dbs.worker
	var suffix [8]byte
	var err error
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	tenant := "worker-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if err = provisioner.Enroll(ctx, tenant, "device", key); err != nil {
		t.Fatal(err)
	}
	lat, lon := 1.0, 2.0
	now := time.Now().UTC().Truncate(time.Microsecond)
	pos := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	if ok, err := (&Postgres{worker.pool}).Accept(ctx, key, pos, now); err == nil || ok {
		t.Fatal("worker accepted ingest")
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES($1,'device',$2,1,jsonb_build_object('fix_time',$3::timestamptz,'received_at',$3::timestamptz,'latitude',1.0,'longitude',2.0,'speed_kph',NULL),'completed',$3,$3)`, tenant, key[:], now); err != nil {
		t.Fatal(err)
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES($1,'device',$2,$3,$3,1,2)`, tenant, key[:], now); err != nil {
		t.Fatal(err)
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.position_outbox(tenant_id,device_id,inbox_event_id,accepted_seq,position_id,status,next_retry_at) VALUES($1,'device',$2,1,$2,'pending',$3)`, tenant, key[:], now); err != nil {
		t.Fatal(err)
	}
	claimed, err := worker.ClaimOutbox(ctx, "worker-a", 1, 5, time.Second)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %d %v", len(claimed), err)
	}
	e := claimed[0]
	if ok, err := worker.CompleteOutbox(ctx, tenant, "device", key, "worker-b", e.Generation); err != nil || ok {
		t.Fatalf("wrong owner completed event: %v %v", ok, err)
	}
	if ok, err := worker.RetryOutbox(ctx, tenant, "device", key, "worker-a", e.Generation, 0); err != nil || !ok {
		t.Fatalf("retry: %v %v", ok, err)
	}
	claimed, err = worker.ClaimOutbox(ctx, "worker-a", 1, 5, time.Second)
	if err != nil || len(claimed) != 1 || claimed[0].Generation != e.Generation+1 {
		t.Fatalf("reclaim generation: %v %v", claimed, err)
	}
	if ok, err := worker.CompleteOutbox(ctx, tenant, "device", key, "worker-a", e.Generation); err != nil || ok {
		t.Fatalf("stale generation completed event: %v %v", ok, err)
	}
	if ok, err := worker.CompleteOutbox(ctx, tenant, "device", key, "worker-a", claimed[0].Generation); err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
}

func TestWorkerConcurrentClaim(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, provisioner, worker := dbs.ctx, dbs.migrator, dbs.provisioner, dbs.worker
	var suffix [8]byte
	var err error
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	tenant := "concurrent-" + hex.EncodeToString(suffix[:])
	now := time.Now().UTC().Truncate(time.Microsecond)
	expectedIDs := make(map[[32]byte]bool, 10)
	for i := range 10 {
		device := fmt.Sprintf("device-%d", i)
		key := randomKey(t)
		if err = provisioner.Enroll(ctx, tenant, device, key); err != nil {
			t.Fatal(err)
		}
		var eventID [32]byte
		if _, err = rand.Read(eventID[:]); err != nil {
			t.Fatal(err)
		}
		expectedIDs[eventID] = true
		if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES($1,$2,$3,1,jsonb_build_object('fix_time',$4::timestamptz,'received_at',$4::timestamptz,'latitude',0,'longitude',0,'speed_kph',NULL),'completed',$4,$4)`, tenant, device, eventID[:], now); err != nil {
			t.Fatal(err)
		}
		if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES($1,$2,$3,$4,$4,0,0)`, tenant, device, eventID[:], now); err != nil {
			t.Fatal(err)
		}
		if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.position_outbox(tenant_id,device_id,inbox_event_id,accepted_seq,position_id,status,next_retry_at) VALUES($1,$2,$3,1,$3,'pending',$4)`, tenant, device, eventID[:], now); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	results := make(chan struct {
		claimed []OutboxEvent
		worker  string
	}, 2)
	for _, w := range []string{"worker-1", "worker-2"} {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			claimed, err := worker.ClaimOutbox(ctx, name, 5, 5, time.Second)
			if err != nil {
				t.Logf("%s claim error: %v", name, err)
				return
			}
			results <- struct {
				claimed []OutboxEvent
				worker  string
			}{claimed, name}
		}(w)
	}
	wg.Wait()
	close(results)
	total := 0
	claimedIDs := make(map[[32]byte]bool, 10)
	for r := range results {
		total += len(r.claimed)
		for _, event := range r.claimed {
			if !expectedIDs[event.EventID] || claimedIDs[event.EventID] {
				t.Fatalf("unexpected or duplicate claimed event ID %x", event.EventID)
			}
			claimedIDs[event.EventID] = true
		}
	}
	if total != 10 || len(claimedIDs) != len(expectedIDs) {
		t.Fatalf("concurrent claims: total=%d unique=%d expected=%d", total, len(claimedIDs), len(expectedIDs))
	}
}

func TestWorkerIndependentDeviceProgress(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, provisioner, worker := dbs.ctx, dbs.migrator, dbs.provisioner, dbs.worker
	var suffix [8]byte
	var err error
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	tenant := "indep-" + hex.EncodeToString(suffix[:])
	key1, key2 := randomKey(t), randomKey(t)
	if err = provisioner.Enroll(ctx, tenant, "device-a", key1); err != nil {
		t.Fatal(err)
	}
	if err = provisioner.Enroll(ctx, tenant, "device-b", key2); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES($1,'device-a',$2,1,jsonb_build_object('fix_time',$3::timestamptz,'received_at',$3::timestamptz,'latitude',0,'longitude',0,'speed_kph',NULL),'completed',$3,$3)`, tenant, key1[:], now); err != nil {
		t.Fatal(err)
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES($1,'device-b',$2,1,jsonb_build_object('fix_time',$3::timestamptz,'received_at',$3::timestamptz,'latitude',0,'longitude',0,'speed_kph',NULL),'completed',$3,$3)`, tenant, key2[:], now); err != nil {
		t.Fatal(err)
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES($1,'device-a',$2,$3,$3,0,0)`, tenant, key1[:], now); err != nil {
		t.Fatal(err)
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES($1,'device-b',$2,$3,$3,0,0)`, tenant, key2[:], now); err != nil {
		t.Fatal(err)
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.position_outbox(tenant_id,device_id,inbox_event_id,accepted_seq,position_id,status,next_retry_at) VALUES($1,'device-a',$2,1,$2,'pending',$3)`, tenant, key1[:], now); err != nil {
		t.Fatal(err)
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.position_outbox(tenant_id,device_id,inbox_event_id,accepted_seq,position_id,status,next_retry_at) VALUES($1,'device-b',$2,1,$2,'pending',$3)`, tenant, key2[:], now); err != nil {
		t.Fatal(err)
	}
	claimed, err := worker.ClaimOutbox(ctx, "worker", 5, 5, time.Second)
	if err != nil || len(claimed) != 2 {
		t.Fatalf("claim both devices: %v %v", claimed, err)
	}
	seen := make(map[string]bool, 2)
	for _, event := range claimed {
		seen[event.DeviceID] = true
		key := key1
		if event.DeviceID == "device-b" {
			key = key2
		}
		if ok, err := worker.CompleteOutbox(ctx, tenant, event.DeviceID, key, "worker", event.Generation); err != nil || !ok {
			t.Fatalf("complete %s: %v %v", event.DeviceID, ok, err)
		}
	}
	if !seen["device-a"] || !seen["device-b"] {
		t.Fatalf("claimed device IDs: %v", seen)
	}
}

func TestWorkerOutboxBackpressure(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, provisioner, worker, runtime := dbs.ctx, dbs.migrator, dbs.provisioner, dbs.worker, dbs.runtime
	var suffix [8]byte
	var err error
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	tenant := "backpressure-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if err = provisioner.Enroll(ctx, tenant, "device", key); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i := range inboxBacklogCap {
		var eventID [32]byte
		if _, err = rand.Read(eventID[:]); err != nil {
			t.Fatal(err)
		}
		seq := i + 1
		if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES($1,'device',$2,$3,'{}','completed',$4,$4)`, tenant, eventID[:], seq, now); err != nil {
			t.Fatal(err)
		}
		if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES($1,'device',$2,$3,$3,0,0)`, tenant, eventID[:], now); err != nil {
			t.Fatal(err)
		}
		if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.position_outbox(tenant_id,device_id,inbox_event_id,accepted_seq,position_id,status,next_retry_at) VALUES($1,'device',$2,$3,$2,'pending',$4)`, tenant, eventID[:], seq, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = migrator.pool.Exec(ctx, "UPDATE zalgps_v2.devices SET accepted_seq=$1 WHERE tenant_id=$2 AND device_id='device'", inboxBacklogCap, tenant); err != nil {
		t.Fatal(err)
	}
	lat, lon := 1.0, 2.0
	newPosition := ingest.Position{FixTime: now.Add(time.Second), Latitude: &lat, Longitude: &lon}
	if accepted, err := runtime.Accept(ctx, key, newPosition, now.Add(time.Second)); err == nil || accepted || err.Error() != "inbox backlog full" {
		t.Fatalf("outbox backlog should reject admission: accepted=%v err=%v", accepted, err)
	}
	claimed, err := worker.ClaimOutbox(ctx, "worker", 10, 5, time.Minute)
	if err != nil || len(claimed) != 1 || claimed[0].TenantID != tenant || claimed[0].DeviceID != "device" {
		t.Fatalf("single device head claim: %v %v", claimed, err)
	}
	e := claimed[0]
	if ok, err := worker.CompleteOutbox(ctx, tenant, "device", e.EventID, "worker", e.Generation); err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
	if ok, err := runtime.Accept(ctx, key, newPosition, now.Add(time.Second)); err != nil || !ok {
		t.Fatalf("admission did not reopen after delivery: %v %v", ok, err)
	}
}

func TestWorkerStaleGeneration(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, provisioner, worker := dbs.ctx, dbs.migrator, dbs.provisioner, dbs.worker
	var suffix [8]byte
	var err error
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	tenant := "stale-" + hex.EncodeToString(suffix[:])
	key := randomKey(t)
	if err = provisioner.Enroll(ctx, tenant, "device", key); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES($1,'device',$2,1,jsonb_build_object('fix_time',$3::timestamptz,'received_at',$3::timestamptz,'latitude',0,'longitude',0,'speed_kph',NULL),'completed',$3,$3)`, tenant, key[:], now); err != nil {
		t.Fatal(err)
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES($1,'device',$2,$3,$3,0,0)`, tenant, key[:], now); err != nil {
		t.Fatal(err)
	}
	if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.position_outbox(tenant_id,device_id,inbox_event_id,accepted_seq,position_id,status,next_retry_at) VALUES($1,'device',$2,1,$2,'pending',$3)`, tenant, key[:], now); err != nil {
		t.Fatal(err)
	}
	claimed, err := worker.ClaimOutbox(ctx, "worker", 1, 5, time.Second)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if ok, err := worker.CompleteOutbox(ctx, tenant, "device", key, "worker", 0); err != nil || ok {
		t.Fatalf("gen 0 reject: %v %v", ok, err)
	}
	if ok, err := worker.CompleteOutbox(ctx, tenant, "device", key, "worker", claimed[0].Generation+100); err != nil || ok {
		t.Fatalf("future gen reject: %v %v", ok, err)
	}
	if ok, err := worker.CompleteOutbox(ctx, tenant, "device", key, "worker", claimed[0].Generation); err != nil || !ok {
		t.Fatalf("valid gen complete: %v %v", ok, err)
	}
	claimed2, err := worker.ClaimOutbox(ctx, "worker", 1, 5, time.Second)
	if err != nil || len(claimed2) != 0 {
		t.Fatalf("no claim after complete: %v", claimed2)
	}
}

func TestDrainInboxIsolation(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, provisioner, worker := dbs.ctx, dbs.migrator, dbs.provisioner, dbs.worker
	var suffix [8]byte
	var err error
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	tenantA := "drain-a-" + hex.EncodeToString(suffix[:])
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	tenantB := "drain-b-" + hex.EncodeToString(suffix[:])
	for i := range 5 {
		deviceA, deviceB := fmt.Sprintf("device-a-%d", i), fmt.Sprintf("device-b-%d", i)
		if err = provisioner.Enroll(ctx, tenantA, deviceA, randomKey(t)); err != nil {
			t.Fatal(err)
		}
		if err = provisioner.Enroll(ctx, tenantB, deviceB, randomKey(t)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	expectedIDs := make(map[[32]byte]struct{ tenant, device string }, 10)
	for i := range 5 {
		for _, item := range []struct{ tenant, device string }{
			{tenantA, fmt.Sprintf("device-a-%d", i)},
			{tenantB, fmt.Sprintf("device-b-%d", i)},
		} {
			var eventID [32]byte
			if _, err = rand.Read(eventID[:]); err != nil {
				t.Fatal(err)
			}
			expectedIDs[eventID] = struct{ tenant, device string }{item.tenant, item.device}
			if _, err = migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status,received_at,next_retry_at) VALUES($1,$2,$3,1,jsonb_build_object('fix_time',$4::timestamptz,'received_at',$4::timestamptz,'latitude',0,'longitude',0,'speed_kph',NULL),'pending',$4,$4)`, item.tenant, item.device, eventID[:], now); err != nil {
				t.Fatal(err)
			}
		}
	}
	results, err := worker.DrainInbox(ctx, 3, 5, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 {
		t.Fatalf("drain limit: %d", len(results))
	}
	seenIDs := make(map[[32]byte]bool, 10)
	for _, r := range results {
		if seenIDs[r.EventID] {
			t.Fatalf("duplicate drained event ID %x", r.EventID)
		}
		seenIDs[r.EventID] = true
		want, ok := expectedIDs[r.EventID]
		if !ok || want.tenant != r.TenantID || want.device != r.DeviceID {
			t.Fatalf("unexpected drained event: tenant=%s device=%s id=%x", r.TenantID, r.DeviceID, r.EventID)
		}
		if r.Outcome != "completed" {
			t.Fatalf("outcome: %s", r.Outcome)
		}
	}
	results2, err := worker.DrainInbox(ctx, 3, 5, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(results2) != 3 {
		t.Fatalf("drain limit 2: %d", len(results2))
	}
	for _, r := range results2 {
		if seenIDs[r.EventID] {
			t.Fatalf("duplicate drained event ID %x", r.EventID)
		}
		seenIDs[r.EventID] = true
		want, ok := expectedIDs[r.EventID]
		if !ok || want.tenant != r.TenantID || want.device != r.DeviceID {
			t.Fatalf("unexpected drained event: tenant=%s device=%s id=%x", r.TenantID, r.DeviceID, r.EventID)
		}
	}
	results3, err := worker.DrainInbox(ctx, 10, 5, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(results3) != 4 {
		t.Fatalf("remaining: %d", len(results3))
	}
	for _, r := range results3 {
		if seenIDs[r.EventID] {
			t.Fatalf("duplicate drained event ID %x", r.EventID)
		}
		seenIDs[r.EventID] = true
		want, ok := expectedIDs[r.EventID]
		if !ok || want.tenant != r.TenantID || want.device != r.DeviceID {
			t.Fatalf("unexpected drained event: tenant=%s device=%s id=%x", r.TenantID, r.DeviceID, r.EventID)
		}
	}
	if len(seenIDs) != len(expectedIDs) {
		t.Fatalf("drained unique IDs=%d expected=%d", len(seenIDs), len(expectedIDs))
	}
}

func TestMigrationFromVersionOneLedger(t *testing.T) {
	ctx, p := migrationDB(t)
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) < 2 {
		t.Fatal("role migration missing")
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, ms[0].sql, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, ledgerSQL); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", ms[0].version, ms[0].name, ms[0].checksum); err != nil {
		t.Fatal(err)
	}
	key := randomKey(t)
	if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.tenants(id) VALUES('upgrade-test')"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('upgrade-test','device',$1)", key[:]); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('upgrade-test','device',$1,now(),now(),12,104)", key[:]); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = p.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err = p.CheckSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = p.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id='upgrade-test' AND device_id='device' AND latitude=12 AND longitude=104").Scan(&n); err != nil || n != 1 {
		t.Fatal("version-one position not preserved")
	}
	var checksum string
	if err = p.pool.QueryRow(ctx, "SELECT checksum FROM zalgps_v2.schema_migrations WHERE version=1").Scan(&checksum); err != nil || checksum != ms[0].checksum {
		t.Fatal("version-one ledger changed")
	}
}
