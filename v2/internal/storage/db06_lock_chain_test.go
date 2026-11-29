package storage

import (
	"context"
	"sync"
	"testing"
	"time"
)

// Hold a materializing worker transaction open while the resolver waits for its
// inbox row and a new admission waits behind the resolver's advisory lock.
// This exercises a specific observed wait chain, not every possible deadlock.
func TestDB06DrainResolverAdmissionLockChain(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, cancel := context.WithTimeout(dbs.ctx, 15*time.Second)
	defer cancel()
	token, first, second := randomKey(t), randomKey(t), randomKey(t)
	if err := dbs.provisioner.Enroll(ctx, "lock-chain", "device", token); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	var status string
	if err := dbs.runtime.pool.QueryRow(ctx, "SELECT zalgps_v2.enqueue_pending_position_inbox($1,$2,$2,$3,1::float8,2::float8,NULL,1000)", token[:], now, first[:]).Scan(&status); err != nil || status != "accepted" {
		t.Fatalf("enqueue: %s %v", status, err)
	}
	worker, err := dbs.worker.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Release()
	resolver, err := dbs.migrator.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer resolver.Release()
	admission, err := dbs.runtime.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	tx, err := worker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var outcome string
	if err = tx.QueryRow(ctx, "SELECT outcome FROM zalgps_v2.drain_positions(1,3,interval '0 seconds')").Scan(&outcome); err != nil || outcome != "completed" {
		t.Fatalf("uncommitted drain: %s %v", outcome, err)
	}
	type resolution struct {
		ok  bool
		err error
	}
	type accepted struct {
		status string
		err    error
	}
	resolved := make(chan resolution, 1)
	admitted := make(chan accepted, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		var ok bool
		err := resolver.QueryRow(ctx, "SELECT zalgps_v2.resolve_quarantined('lock-chain','device',$1,'pending','pending',NULL)", first[:]).Scan(&ok)
		resolved <- resolution{ok, err}
	}()
	waitBlocked := func(waiter, blocker uint32) {
		t.Helper()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			var blocked bool
			if err := dbs.migrator.pool.QueryRow(ctx, "SELECT $2::integer=ANY(pg_catalog.pg_blocking_pids($1::integer))", int32(waiter), int32(blocker)).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if blocked {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("expected database blocking relationship not observed")
			case <-tick.C:
			}
		}
	}
	waitBlocked(resolver.Conn().PgConn().PID(), worker.Conn().PgConn().PID())
	wg.Add(1)
	go func() {
		defer wg.Done()
		var s string
		err := admission.QueryRow(ctx, "SELECT zalgps_v2.accept_position_inbox($1,$2,$2,$3,3::float8,4::float8,NULL,1000)", token[:], now.Add(time.Second), second[:]).Scan(&s)
		admitted <- accepted{s, err}
	}()
	waitBlocked(admission.Conn().PgConn().PID(), resolver.Conn().PgConn().PID())
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-resolved:
		if r.err != nil || r.ok {
			t.Fatalf("resolver should not reset completed inbox: %v %v", r.ok, r.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case r := <-admitted:
		if r.err != nil || r.status != "accepted" {
			t.Fatalf("admission after drain: %s %v", r.status, r.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var count int
	if err = dbs.migrator.pool.QueryRow(ctx, "SELECT count(*) FROM zalgps_v2.event_registry WHERE tenant_id='lock-chain' AND device_id='device' AND source='both' AND inbox_status='completed'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("registry after wait chain: %d %v", count, err)
	}
}
