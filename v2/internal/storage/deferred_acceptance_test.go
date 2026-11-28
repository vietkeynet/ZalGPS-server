package storage

import (
	"errors"
	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
	"testing"
	"time"
)

func TestDeferredReceiptRecoveryAndRevocation(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	token, event, invalid := randomKey(t), randomKey(t), randomKey(t)
	if err := dbs.provisioner.Enroll(ctx, "deferred-test", "device", token); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	const enqueue = "SELECT zalgps_v2.enqueue_pending_position_inbox($1,$2,$3,$4,$5,$6,$7,$8)"
	var status string
	if err := dbs.runtime.pool.QueryRow(ctx, enqueue, invalid[:], now, now, event[:], 12.0, 104.0, nil, inboxBacklogCap).Scan(&status); !errors.Is(authenticationError(err), ingest.ErrUnauthorized) {
		t.Fatalf("unknown token not rejected: %v", err)
	}
	if err := dbs.runtime.pool.QueryRow(ctx, enqueue, token[:], now, now, event[:], 12.0, 104.0, nil, inboxBacklogCap).Scan(&status); err != nil || status != "accepted" {
		t.Fatalf("enqueue: %s %v", status, err)
	}
	if err := dbs.runtime.pool.QueryRow(ctx, enqueue, token[:], now, now, event[:], 12.0, 104.0, nil, inboxBacklogCap).Scan(&status); err != nil || status != "duplicate" {
		t.Fatalf("enqueue retry: %s %v", status, err)
	}
	if _, err := dbs.runtime.Latest(ctx, token); !errors.Is(err, ingest.ErrNotFound) {
		t.Fatalf("deferred receipt prematurely visible: %v", err)
	}
	lat, lon := 13.0, 105.0
	if ok, err := dbs.runtime.Accept(ctx, token, ingest.Position{FixTime: now.Add(time.Second), Latitude: &lat, Longitude: &lon}, now); err == nil || ok {
		t.Fatal("sync event overtook pending receipt")
	}
	if err := dbs.provisioner.Revoke(ctx, "deferred-test", "device"); err != nil {
		t.Fatal(err)
	}
	if err := dbs.runtime.pool.QueryRow(ctx, enqueue, token[:], now, now, event[:], 12.0, 104.0, nil, inboxBacklogCap).Scan(&status); !errors.Is(authenticationError(err), ingest.ErrUnauthorized) {
		t.Fatal("revoked token accepted")
	}
	results, err := dbs.worker.DrainInbox(ctx, 10, 3, 0)
	if err != nil || len(results) != 1 || results[0].EventID != event || results[0].Outcome != "completed" {
		t.Fatalf("accepted-before-revoke recovery: %v %v", results, err)
	}
	var count int
	if err = dbs.migrator.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id='deferred-test' AND device_id='device' AND fingerprint=$1 AND latitude=12 AND longitude=104", event[:]).Scan(&count); err != nil || count != 1 {
		t.Fatal("position recovery mismatch")
	}
	if err = dbs.migrator.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id='deferred-test' AND inbox_event_id=$1", event[:]).Scan(&count); err != nil || count != 1 {
		t.Fatal("outbox recovery mismatch")
	}
}

func TestOutboxQuarantineIndependentRecovery(t *testing.T) {
	dbs := roleTestDB(t)
	ctx := dbs.ctx
	token := randomKey(t)
	if err := dbs.provisioner.Enroll(ctx, "quarantine-test", "device", token); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	lat, lon := 12.0, 104.0
	if ok, err := dbs.runtime.Accept(ctx, token, ingest.Position{FixTime: now, Latitude: &lat, Longitude: &lon}, now); err != nil || !ok {
		t.Fatalf("accept: %v %v", ok, err)
	}
	events, err := dbs.worker.ClaimOutbox(ctx, "test-worker", 1, 1, time.Minute)
	if err != nil || len(events) != 1 {
		t.Fatalf("one attempt permitted: %v %v", events, err)
	}
	event := events[0]
	if ok, err := dbs.worker.RetryOutbox(ctx, event.TenantID, event.DeviceID, event.EventID, "test-worker", event.Generation, 0); err != nil || !ok {
		t.Fatalf("retry: %v %v", ok, err)
	}
	events, err = dbs.worker.ClaimOutbox(ctx, "test-worker", 1, 1, time.Minute)
	if err != nil || len(events) != 0 {
		t.Fatalf("exhausted event returned as claimed: %v %v", events, err)
	}
	var inbox, outbox string
	if err = dbs.migrator.pool.QueryRow(ctx, "SELECT i.status,o.status FROM zalgps_v2.device_inbox i JOIN zalgps_v2.position_outbox o ON o.tenant_id=i.tenant_id AND o.device_id=i.device_id AND o.inbox_event_id=i.event_key WHERE i.tenant_id='quarantine-test'").Scan(&inbox, &outbox); err != nil || inbox != "completed" || outbox != "quarantined" {
		t.Fatalf("status: %s %s %v", inbox, outbox, err)
	}
	var resolved bool
	if err = dbs.migrator.pool.QueryRow(ctx, "SELECT zalgps_v2.resolve_quarantined($1,$2,$3,'quarantined','pending',NULL)", event.TenantID, event.DeviceID, event.EventID[:]).Scan(&resolved); err != nil || !resolved {
		t.Fatalf("outbox-only resolution: %v %v", resolved, err)
	}
	events, err = dbs.worker.ClaimOutbox(ctx, "test-worker", 1, 1, time.Minute)
	if err != nil || len(events) != 1 || events[0].Generation <= event.Generation {
		t.Fatalf("resolved claim: %v %v", events, err)
	}
}
