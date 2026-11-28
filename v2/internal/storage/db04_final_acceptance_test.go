package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

func TestDB04UpgradeReplayFromVersionThree(t *testing.T) {
	ctx, migrator := migrationDB(t)
	ms, err := migrations()
	if err != nil || len(ms) < 4 {
		t.Fatalf("migration list: %v", err)
	}
	tx, err := migrator.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, "CREATE SCHEMA zalgps_v2"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, ledgerSQL); err != nil {
		t.Fatal(err)
	}
	for _, m := range ms[:3] {
		if _, err = tx.Exec(ctx, m.sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.schema_migrations(version,name,checksum) VALUES($1,$2,$3)", m.version, m.name, m.checksum); err != nil {
			t.Fatal(err)
		}
	}
	token := randomKey(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	lat, lon := 12.5, 104.5
	pos := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	payload, err := json.Marshal(pos)
	if err != nil {
		t.Fatal(err)
	}
	fp := sha256.Sum256(payload)
	if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.tenants(id) VALUES('upgrade-v3')"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash) VALUES('upgrade-v3','device',$1)", token[:]); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "INSERT INTO zalgps_v2.positions(tenant_id,device_id,fingerprint,fix_time,received_at,latitude,longitude) VALUES('upgrade-v3','device',$1,$2,$2,$3,$4)", fp[:], now, lat, lon); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = migrator.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(os.Getenv("ZALGPS_RUNTIME_DATABASE_URL"))
	if err != nil {
		t.Fatal("runtime DSN required")
	}
	cfg.ConnConfig.Database = migrator.pool.Config().ConnConfig.Database
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &Postgres{pool}
	t.Cleanup(runtime.Close)
	if err = runtime.CheckRuntimeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, err := runtime.Accept(ctx, token, pos, now.Add(time.Minute)); err != nil || ok {
		t.Fatalf("historical duplicate: %v %v", ok, err)
	}
	var npos, nin, nout int
	counts := "SELECT (SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id='upgrade-v3'),(SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id='upgrade-v3'),(SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id='upgrade-v3')"
	if err = migrator.pool.QueryRow(ctx, counts).Scan(&npos, &nin, &nout); err != nil || npos != 1 || nin != 0 || nout != 0 {
		t.Fatalf("historical replay changed counts: %d %d %d %v", npos, nin, nout, err)
	}
	pos.FixTime = now.Add(time.Second)
	if ok, err := runtime.Accept(ctx, token, pos, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("new event: %v %v", ok, err)
	}
	if err = migrator.pool.QueryRow(ctx, counts).Scan(&npos, &nin, &nout); err != nil || npos != 2 || nin != 1 || nout != 1 {
		t.Fatalf("new event counts: %d %d %d %v", npos, nin, nout, err)
	}
	var dseq, iseq, oseq int
	if err = migrator.pool.QueryRow(ctx, "SELECT d.accepted_seq,i.accepted_seq,o.accepted_seq FROM zalgps_v2.devices d JOIN zalgps_v2.device_inbox i USING(tenant_id,device_id) JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE d.tenant_id='upgrade-v3'").Scan(&dseq, &iseq, &oseq); err != nil || dseq != 1 || iseq != 1 || oseq != 1 {
		t.Fatalf("sequence mismatch: %d %d %d %v", dseq, iseq, oseq, err)
	}
}

func TestDB04ExpiredLeaseRecovery(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	token := randomKey(t)
	if err := dbs.provisioner.Enroll(ctx, "lease-recovery", "device", token); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	lat, lon := 1.0, 2.0
	if ok, err := dbs.runtime.Accept(ctx, token, ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}, now); err != nil || !ok {
		t.Fatalf("accept: %v %v", ok, err)
	}
	events, err := dbs.worker.ClaimOutbox(ctx, "lost-worker", 1, 3, time.Minute)
	if err != nil || len(events) != 1 {
		t.Fatalf("claim: %v %v", events, err)
	}
	old := events[0]
	// Simulate clock expiry, not an actual process crash.
	if _, err = dbs.migrator.pool.Exec(ctx, "UPDATE zalgps_v2.position_outbox SET lease_until=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND device_id=$2 AND inbox_event_id=$3", old.TenantID, old.DeviceID, old.EventID[:]); err != nil {
		t.Fatal(err)
	}
	if ok, err := dbs.worker.CompleteOutbox(ctx, old.TenantID, old.DeviceID, old.EventID, "lost-worker", old.Generation); err != nil || ok {
		t.Fatalf("expired completion: %v %v", ok, err)
	}
	events, err = dbs.worker.ClaimOutbox(ctx, "replacement-worker", 1, 3, time.Minute)
	if err != nil || len(events) != 1 || events[0].EventID != old.EventID || events[0].Generation != old.Generation+1 {
		t.Fatalf("reclaim: %v %v", events, err)
	}
	if ok, err := dbs.worker.RetryOutbox(ctx, old.TenantID, old.DeviceID, old.EventID, "lost-worker", old.Generation, 0); err != nil || ok {
		t.Fatalf("stale retry: %v %v", ok, err)
	}
	if ok, err := dbs.worker.CompleteOutbox(ctx, old.TenantID, old.DeviceID, old.EventID, "replacement-worker", events[0].Generation); err != nil || !ok {
		t.Fatalf("new completion: %v %v", ok, err)
	}
}

func TestDB04InboxFailureQuarantineRecovery(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	token, event := randomKey(t), randomKey(t)
	if err := dbs.provisioner.Enroll(ctx, "inbox-recovery", "device", token); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	// Deliberately malformed DBA fixture forces a position constraint failure.
	if _, err := dbs.migrator.pool.Exec(ctx, "INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status) VALUES('inbox-recovery','device',$1,1,'{}','pending')", event[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := dbs.migrator.pool.Exec(ctx, "UPDATE zalgps_v2.devices SET accepted_seq=1 WHERE tenant_id='inbox-recovery'"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"retry", "quarantined"} {
		results, err := dbs.worker.DrainInbox(ctx, 1, 2, 0)
		if err != nil || len(results) != 1 || results[0].EventID != event || results[0].Outcome != want {
			t.Fatalf("expected %s: %v %v", want, results, err)
		}
	}
	lat, lon := 1.0, 2.0
	if ok, err := dbs.runtime.Accept(ctx, token, ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}, now); err == nil || ok {
		t.Fatal("quarantined event did not block newer event")
	}
	var count int
	if err := dbs.migrator.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.position_outbox").Scan(&count); err != nil || count != 0 {
		t.Fatal("failed inbox produced outbox")
	}
	if _, err := dbs.migrator.pool.Exec(ctx, "UPDATE zalgps_v2.device_inbox SET payload=jsonb_build_object('fix_time',$2::timestamptz,'received_at',$2::timestamptz,'latitude',1,'longitude',2,'speed_kph',NULL) WHERE event_key=$1", event[:], now); err != nil {
		t.Fatal(err)
	}
	var resolved bool
	if err := dbs.migrator.pool.QueryRow(ctx, "SELECT zalgps_v2.resolve_quarantined('inbox-recovery','device',$1,'pending','quarantined',NULL)", event[:]).Scan(&resolved); err != nil || !resolved {
		t.Fatalf("resolution: %v %v", resolved, err)
	}
	results, err := dbs.worker.DrainInbox(ctx, 1, 2, 0)
	if err != nil || len(results) != 1 || results[0].Outcome != "completed" || results[0].EventID != event {
		t.Fatalf("recover: %v %v", results, err)
	}
}

func TestDB04GlobalBackpressureRace(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	// Synthetic backlog only, on a fresh disposable hosted database. No production data.
	if _, err := dbs.migrator.pool.Exec(ctx, "INSERT INTO zalgps_v2.tenants(id) VALUES('global-cap')"); err != nil {
		t.Fatal(err)
	}
	if _, err := dbs.migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.devices(tenant_id,device_id,token_hash,accepted_seq)
 SELECT 'global-cap','seed-'||d,decode(md5('seed-'||d)||md5('other-'||d),'hex'),CASE WHEN d=100 THEN 999 ELSE 1000 END FROM generate_series(1,100) d`); err != nil {
		t.Fatal(err)
	}
	if _, err := dbs.migrator.pool.Exec(ctx, `INSERT INTO zalgps_v2.device_inbox(tenant_id,device_id,event_key,accepted_seq,payload,status)
 SELECT 'global-cap','seed-'||d,decode(md5('event-'||n)||md5('other-event-'||n),'hex'),n,'{}','pending'
 FROM generate_series(1,100) d CROSS JOIN generate_series(1,1000) n WHERE d<>100 OR n<>1000`); err != nil {
		t.Fatal(err)
	}
	tokens := [2][32]byte{randomKey(t), randomKey(t)}
	for i, device := range []string{"race-a", "race-b"} {
		if err := dbs.provisioner.Enroll(ctx, "global-cap", device, tokens[i]); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	lat, lon := 1.0, 2.0
	pos := ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}
	type result struct {
		ok  bool
		err error
	}
	ch := make(chan result, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, token := range tokens {
		wg.Add(1)
		go func(key [32]byte) {
			defer wg.Done()
			<-start
			ok, err := dbs.runtime.Accept(ctx, key, pos, now)
			ch <- result{ok, err}
		}(token)
	}
	close(start)
	wg.Wait()
	close(ch)
	accepted, blocked := 0, 0
	for r := range ch {
		if r.ok && r.err == nil {
			accepted++
		} else if !r.ok && r.err != nil && r.err.Error() == "inbox backlog full" {
			blocked++
		} else {
			t.Fatalf("unexpected admission: %v %v", r.ok, r.err)
		}
	}
	if accepted != 1 || blocked != 1 {
		t.Fatalf("admission accepted=%d blocked=%d", accepted, blocked)
	}
	var count int
	if err := dbs.migrator.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.device_inbox").Scan(&count); err != nil || count != 100000 {
		t.Fatalf("global cap count=%d %v", count, err)
	}
}
