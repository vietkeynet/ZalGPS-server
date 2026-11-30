// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

const inboxBacklogCap = 1000

type Postgres struct{ pool *pgxpool.Pool }

type OutboxEvent struct {
	TenantID   string
	DeviceID   string
	EventID    [32]byte
	PositionID [32]byte
	Generation int64
}

type DrainResult struct {
	TenantID string
	DeviceID string
	EventID  [32]byte
	Outcome  string
}

var idPattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$")

func Open(ctx context.Context, dsn string) (*Postgres, error) {
	if dsn == "" {
		return nil, errors.New("database configuration required")
	}
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		return nil, errors.New("invalid database configuration")
	}
	cfg.MaxConns = 8
	cfg.ConnConfig.ConnectTimeout = 3 * time.Second
	p, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return nil, errors.New("database unavailable")
	}
	if e = p.Ping(ctx); e != nil {
		p.Close()
		return nil, errors.New("database unavailable")
	}
	return &Postgres{p}, nil
}
func (p *Postgres) Close() { p.pool.Close() }
func (p *Postgres) Enroll(ctx context.Context, tenant, device string, key [32]byte) error {
	if !idPattern.MatchString(tenant) || !idPattern.MatchString(device) {
		return errors.New("invalid identifier")
	}
	_, err := p.pool.Exec(ctx, "SELECT zalgps_v2.enroll_device($1, $2, $3)", tenant, device, key[:])
	return provisionerError(err)
}

func (p *Postgres) Rotate(ctx context.Context, tenant, device string, key [32]byte) error {
	if !idPattern.MatchString(tenant) || !idPattern.MatchString(device) {
		return errors.New("invalid identifier")
	}
	_, err := p.pool.Exec(ctx, "SELECT zalgps_v2.rotate_device($1, $2, $3)", tenant, device, key[:])
	return provisionerError(err)
}

func (p *Postgres) Revoke(ctx context.Context, tenant, device string) error {
	if !idPattern.MatchString(tenant) || !idPattern.MatchString(device) {
		return errors.New("invalid identifier")
	}
	_, err := p.pool.Exec(ctx, "SELECT zalgps_v2.revoke_device($1, $2)", tenant, device)
	return provisionerError(err)
}

func provisionerError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Message == "device not found" {
		return ingest.ErrNotFound
	}
	return err
}

func authenticationError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Message == "device authentication failed" {
		return ingest.ErrUnauthorized
	}
	return err
}

// Accept fingerprints the normalized Position JSON: absent optional pointers
// differ from explicit zero values, so nil SpeedKPH and SpeedKPH=0 are distinct events.
// Keep this representation stable across retries; changing it requires an identity migration.
func (p *Postgres) Accept(ctx context.Context, key [32]byte, pos ingest.Position, received time.Time) (bool, error) {
	if pos.Latitude == nil || pos.Longitude == nil {
		return false, errors.New("missing position")
	}
	pos.FixTime = pos.FixTime.UTC()
	b, err := json.Marshal(pos)
	if err != nil {
		return false, err
	}
	fingerprint := sha256.Sum256(b)
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, "SET LOCAL synchronous_commit = on"); err != nil {
		return false, err
	}
	var result string
	err = tx.QueryRow(ctx, `SELECT zalgps_v2.accept_position_inbox($1,$2,$3,$4,$5,$6,$7,$8)`,
		key[:], pos.FixTime, received, fingerprint[:], *pos.Latitude, *pos.Longitude, pos.SpeedKPH, inboxBacklogCap).Scan(&result)
	if err != nil {
		return false, authenticationError(err)
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	switch result {
	case "accepted":
		return true, nil
	case "duplicate":
		return false, nil
	case "backpressure":
		return false, errors.New("inbox backlog full")
	default:
		return false, fmt.Errorf("unexpected inbox acceptance result %q", result)
	}
}

// DrainInbox replays due pending inbox payloads into positions and outbox atomically.
func (p *Postgres) DrainInbox(ctx context.Context, limit, maxAttempts int, retryDelay time.Duration) ([]DrainResult, error) {
	rows, err := p.pool.Query(ctx, `SELECT out_tenant,out_device,out_event,outcome FROM zalgps_v2.drain_positions($1,$2,$3)`, limit, maxAttempts, retryDelay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results := make([]DrainResult, 0)
	for rows.Next() {
		var r DrainResult
		var eventID []byte
		if err = rows.Scan(&r.TenantID, &r.DeviceID, &eventID, &r.Outcome); err != nil {
			return nil, err
		}
		if len(eventID) != len(r.EventID) {
			return nil, errors.New("invalid inbox event identity length")
		}
		copy(r.EventID[:], eventID)
		results = append(results, r)
	}
	return results, rows.Err()
}

func (p *Postgres) ClaimOutbox(ctx context.Context, worker string, limit, maxAttempts int, lease time.Duration) ([]OutboxEvent, error) {
	rows, err := p.pool.Query(ctx, `SELECT out_tenant,out_device,out_event,out_position,out_generation FROM zalgps_v2.claim_outbox_batch($1,$2,$3,$4)`, worker, limit, lease, maxAttempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]OutboxEvent, 0)
	for rows.Next() {
		var e OutboxEvent
		var eventID, positionID []byte
		if err = rows.Scan(&e.TenantID, &e.DeviceID, &eventID, &positionID, &e.Generation); err != nil {
			return nil, err
		}
		if len(eventID) != len(e.EventID) || len(positionID) != len(e.PositionID) {
			return nil, errors.New("invalid outbox identity length")
		}
		copy(e.EventID[:], eventID)
		copy(e.PositionID[:], positionID)
		events = append(events, e)
	}
	return events, rows.Err()
}

func (p *Postgres) CompleteOutbox(ctx context.Context, tenant, device string, event [32]byte, worker string, generation int64) (bool, error) {
	var completed bool
	err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.complete_outbox_event($1,$2,$3,$4,$5)`, tenant, device, event[:], worker, generation).Scan(&completed)
	return completed, err
}

func (p *Postgres) RetryOutbox(ctx context.Context, tenant, device string, event [32]byte, worker string, generation int64, delay time.Duration) (bool, error) {
	var retried bool
	err := p.pool.QueryRow(ctx, `SELECT zalgps_v2.retry_outbox_event($1,$2,$3,$4,$5,$6)`, tenant, device, event[:], worker, generation, delay).Scan(&retried)
	return retried, err
}

func (p *Postgres) Latest(ctx context.Context, key [32]byte) (ingest.Record, error) {
	var record ingest.Record
	err := p.pool.QueryRow(ctx, "SELECT fix_time,received_at,latitude,longitude,speed_kph,tenant_id,device_id FROM zalgps_v2.latest_position($1)", key[:]).Scan(&record.FixTime, &record.ReceivedAt, &record.Latitude, &record.Longitude, &record.SpeedKPH, &record.TenantID, &record.DeviceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return record, ingest.ErrNotFound
	}
	if err != nil {
		return record, authenticationError(err)
	}
	record.FixTime = record.FixTime.UTC()
	record.ReceivedAt = record.ReceivedAt.UTC()
	return record, nil
}

func (p *Postgres) CheckRuntimeSchema(ctx context.Context) error {
	if err := p.CheckSchema(ctx); err != nil {
		return err
	}
	var valid bool
	err := p.pool.QueryRow(ctx, `SELECT
 current_user='zalgps_runtime' AND session_user='zalgps_runtime'
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname=current_user AND NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication))
 AND (SELECT count(*) = 3 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace
  WHERE n.nspname='zalgps_v2' AND (f.proname,f.proargtypes::text) IN (
  ('accept_position_inbox','17 1184 1184 17 701 701 701 23'),('enqueue_pending_position_inbox','17 1184 1184 17 701 701 701 23'),('latest_position','17'))
  AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions'
  AND 'search_path=pg_catalog, zalgps_v2, pg_temp' = ANY(f.proconfig)
  AND pg_catalog.has_function_privilege(current_user, f.oid, 'EXECUTE')
  AND f.proacl IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND (SELECT count(*)=1 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='zalgps_v2' AND f.proname='update_latest_state_trigger' AND f.pronargs=0 AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND f.proacl IS NOT NULL AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_worker',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
	 AND (SELECT count(*)=1 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='zalgps_v2' AND f.proname='retention_approval_is_eligible' AND f.proargtypes::text='2950 25 25' AND f.prorettype='pg_catalog.bool'::pg_catalog.regtype AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND f.proacl IS NOT NULL AND pg_catalog.has_function_privilege('zalgps_functions',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_worker',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS(SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_trigger t JOIN pg_catalog.pg_class c ON c.oid=t.tgrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace JOIN pg_catalog.pg_proc f ON f.oid=t.tgfoid WHERE n.nspname='zalgps_v2' AND c.relname='positions' AND t.tgname='positions_latest_state_update' AND NOT t.tgisinternal AND t.tgenabled='O' AND t.tgtype=5 AND t.tgnargs=0 AND t.tgqual IS NULL AND f.oid='zalgps_v2.update_latest_state_trigger()'::pg_catalog.regprocedure AND f.proname='update_latest_state_trigger' AND f.pronargs=0)
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace
  WHERE n.nspname='zalgps_v2' AND pg_catalog.has_function_privilege(current_user,f.oid,'EXECUTE')
  AND (f.proname,f.proargtypes::text) NOT IN (('accept_position_inbox','17 1184 1184 17 701 701 701 23'),('enqueue_pending_position_inbox','17 1184 1184 17 701 701 701 23'),('latest_position','17')))
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_worker' AND rolcanlogin AND NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication))
 AND (SELECT count(*)=8 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('tenants','devices','positions','device_inbox','position_outbox','latest_state','event_registry','positions_legacy') AND c.relrowsecurity AND c.relforcerowsecurity)
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid='zalgps_v2.positions'::regclass AND c.relkind='p')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class c ON c.oid=i.inhrelid WHERE i.inhparent='zalgps_v2.positions'::regclass AND (NOT c.relrowsecurity OR NOT c.relforcerowsecurity))
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c WHERE c.conrelid='zalgps_v2.positions'::regclass AND c.contype='p' AND c.convalidated AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.conkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fix_time','fingerprint'])
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c WHERE c.conrelid='zalgps_v2.positions'::regclass AND c.contype='f' AND c.convalidated AND c.confrelid='zalgps_v2.event_registry'::regclass AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.conkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fingerprint','fix_time'] AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.confkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.confrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fingerprint','canonical_fix_time'])
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c WHERE c.conrelid='zalgps_v2.position_outbox'::regclass AND c.contype='f' AND c.convalidated AND c.confrelid='zalgps_v2.event_registry'::regclass AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.conkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','position_id'] AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.confkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.confrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fingerprint'])
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c WHERE c.conrelid='zalgps_v2.position_outbox'::regclass AND c.contype='f' AND c.confrelid='zalgps_v2.positions'::regclass)
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c WHERE c.conrelid='zalgps_v2.devices'::regclass AND c.contype='p' AND c.convalidated)
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class x ON x.oid=i.indexrelid JOIN pg_catalog.pg_class t ON t.oid=i.indrelid JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace WHERE n.nspname='zalgps_v2' AND t.relname='event_registry' AND x.relname='event_registry_canonical_fix_time_idx' AND i.indisunique AND i.indisvalid AND i.indisready AND i.indnatts=4 AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(i.indkey::smallint[]) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fingerprint','canonical_fix_time'] AND (SELECT amname FROM pg_catalog.pg_am WHERE oid=(SELECT relam FROM pg_catalog.pg_class WHERE oid=i.indexrelid))='btree')
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attname='location' JOIN pg_catalog.pg_index i ON i.indrelid=c.oid AND i.indisvalid AND i.indisready AND i.indnatts=1 AND i.indkey[0]=a.attnum JOIN pg_catalog.pg_class x ON x.oid=i.indexrelid JOIN pg_catalog.pg_am am ON am.oid=x.relam JOIN pg_catalog.pg_opclass o ON o.oid=i.indclass[0] WHERE c.oid='zalgps_v2.positions'::regclass AND am.amname='gist' AND o.opcname='gist_geography_ops')
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_trigger t WHERE t.tgrelid='zalgps_v2.positions'::regclass AND t.tgname='positions_canonical_fix_time_trigger' AND NOT t.tgisinternal AND t.tgenabled='O' AND t.tgtype=7 AND t.tgnargs=0 AND t.tgqual IS NULL AND t.tgfoid='zalgps_v2.positions_canonical_fix_time_trigger()'::pg_catalog.regprocedure)
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_trigger t WHERE t.tgrelid='zalgps_v2.positions'::regclass AND t.tgname='positions_latest_state_update' AND NOT t.tgisinternal AND t.tgenabled='O' AND t.tgtype=5 AND t.tgnargs=0 AND t.tgqual IS NULL AND t.tgfoid='zalgps_v2.update_latest_state_trigger()'::pg_catalog.regprocedure)
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_trigger p ON p.tgrelid=i.inhparent JOIN pg_catalog.pg_trigger t ON t.tgrelid=i.inhrelid AND t.tgparentid=p.oid WHERE i.inhparent='zalgps_v2.positions'::regclass AND ((p.tgname='positions_canonical_fix_time_trigger' AND (t.tgname<>p.tgname OR t.tgenabled<>'O' OR t.tgtype<>7 OR t.tgnargs<>0 OR t.tgqual IS NOT NULL OR t.tgfoid<>'zalgps_v2.positions_canonical_fix_time_trigger()'::pg_catalog.regprocedure)) OR (p.tgname='positions_latest_state_update' AND (t.tgname<>p.tgname OR t.tgenabled<>'O' OR t.tgtype<>5 OR t.tgnargs<>0 OR t.tgqual IS NOT NULL OR t.tgfoid<>'zalgps_v2.update_latest_state_trigger()'::pg_catalog.regprocedure))))
 AND (SELECT count(*)=4 FROM pg_catalog.pg_trigger t JOIN pg_catalog.pg_class c ON c.oid=t.tgrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND NOT t.tgisinternal AND t.tgenabled='O' AND t.tgnargs=0 AND t.tgqual IS NULL AND ((c.relname='positions' AND t.tgname='positions_canonical_fix_time_trigger' AND t.tgtype=7 AND t.tgfoid='zalgps_v2.positions_canonical_fix_time_trigger()'::pg_catalog.regprocedure) OR (c.relname='positions' AND t.tgname='positions_latest_state_update' AND t.tgtype=5 AND t.tgfoid='zalgps_v2.update_latest_state_trigger()'::pg_catalog.regprocedure) OR (c.relname='device_inbox' AND t.tgname='device_inbox_register_identity' AND t.tgtype=5 AND t.tgfoid='zalgps_v2.register_inbox_identity()'::pg_catalog.regprocedure) OR (c.relname='device_inbox' AND t.tgname='device_inbox_sync_identity' AND t.tgtype=17 AND t.tgfoid='zalgps_v2.register_inbox_identity()'::pg_catalog.regprocedure AND (SELECT array_agg(att.attname::text ORDER BY att.attname::text) FROM pg_catalog.pg_attribute att WHERE att.attrelid=c.oid AND att.attnum=ANY(t.tgattr))=ARRAY['accepted_seq','payload','status'])))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('positions','positions_default') AND EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0 AND a.privilege_type IN ('SELECT','INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER')))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class c ON c.oid=i.inhrelid CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE i.inhparent='zalgps_v2.positions'::regclass AND a.grantee=0 AND a.privilege_type IN ('SELECT','INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER'))
 AND NOT EXISTS (SELECT 1 FROM (VALUES ('zalgps_runtime'),('zalgps_worker'),('zalgps_provisioner')) r(role_name) WHERE pg_catalog.has_table_privilege(r.role_name,'zalgps_v2.positions','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege(r.role_name,'zalgps_v2.positions','SELECT,INSERT,UPDATE,REFERENCES'))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class c ON c.oid=i.inhrelid CROSS JOIN (VALUES ('zalgps_runtime'),('zalgps_worker'),('zalgps_provisioner')) r(role_name) WHERE i.inhparent='zalgps_v2.positions'::regclass AND (pg_catalog.has_table_privilege(r.role_name,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege(r.role_name,c.oid,'SELECT,INSERT,UPDATE,REFERENCES')))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid='zalgps_v2.positions_legacy'::regclass AND EXISTS (SELECT 1 FROM pg_catalog.pg_trigger t WHERE t.tgrelid=c.oid AND NOT t.tgisinternal))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid='zalgps_v2.positions_legacy'::regclass AND EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0 OR a.grantee IN (SELECT oid FROM pg_catalog.pg_roles WHERE rolname IN ('zalgps_runtime','zalgps_worker','zalgps_provisioner','zalgps_functions'))))
 AND NOT EXISTS (SELECT 1 FROM (VALUES ('zalgps_runtime'),('zalgps_worker'),('zalgps_provisioner'),('zalgps_functions')) r(role_name) WHERE pg_catalog.has_table_privilege(r.role_name,'zalgps_v2.positions_legacy','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege(r.role_name,'zalgps_v2.positions_legacy','SELECT,INSERT,UPDATE,REFERENCES'))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname='latest_state' AND (pg_catalog.pg_get_userbyid(c.relowner)<>'zalgps_migrator' OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0 OR a.grantee IN (SELECT oid FROM pg_catalog.pg_roles WHERE rolname IN ('zalgps_runtime','zalgps_worker','zalgps_provisioner')))))
 AND (SELECT count(*)=1 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='zalgps_v2' AND f.proname='update_latest_state_trigger' AND f.pronargs=0 AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND f.proacl IS NOT NULL AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_worker',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND (SELECT count(*)=2 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='zalgps_v2' AND f.proname IN ('positions_canonical_fix_time_trigger','register_inbox_identity') AND f.pronargs=0 AND f.prorettype='pg_catalog.trigger'::pg_catalog.regtype AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND f.proacl IS NOT NULL AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_worker',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname IN ('zalgps_migrator','zalgps_functions','zalgps_provisioner','zalgps_worker') AND pg_catalog.pg_has_role(current_user,r.oid,'MEMBER'))
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions' AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication))
 AND pg_catalog.has_table_privilege(current_user,'zalgps_v2.schema_migrations','SELECT') AND NOT pg_catalog.has_table_privilege(current_user,'zalgps_v2.schema_migrations','INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') AND NOT pg_catalog.has_any_column_privilege(current_user,'zalgps_v2.schema_migrations','INSERT,UPDATE,REFERENCES')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE n.nspname='zalgps_v2' AND c.relname='schema_migrations' AND a.grantee=0 AND a.privilege_type IN ('INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER'))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname='latest_state' AND (NOT pg_catalog.has_table_privilege('zalgps_functions',c.oid,'SELECT,INSERT,UPDATE') OR pg_catalog.has_table_privilege('zalgps_functions',c.oid,'DELETE,TRUNCATE,REFERENCES,TRIGGER') OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=(SELECT oid FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions') AND a.privilege_type NOT IN ('SELECT','INSERT','UPDATE'))))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname='event_registry' AND (pg_catalog.pg_get_userbyid(c.relowner)<>'zalgps_migrator' OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0 OR a.grantee IN (SELECT oid FROM pg_catalog.pg_roles WHERE rolname IN ('zalgps_runtime','zalgps_worker','zalgps_provisioner')))))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname='event_registry' AND (NOT pg_catalog.has_table_privilege('zalgps_functions',c.oid,'SELECT,INSERT,UPDATE') OR pg_catalog.has_table_privilege('zalgps_functions',c.oid,'DELETE,TRUNCATE,REFERENCES,TRIGGER') OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=(SELECT oid FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions') AND a.privilege_type NOT IN ('SELECT','INSERT','UPDATE'))))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('tenants','devices','positions','device_inbox','position_outbox','latest_state','event_registry') AND (pg_catalog.has_table_privilege(current_user,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege(current_user,c.oid,'SELECT,INSERT,UPDATE,REFERENCES')))
 AND (SELECT count(*)=6 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('retention_state','retention_policy','legal_hold','legal_hold_event','retention_dry_run','retention_approval') AND c.relrowsecurity AND c.relforcerowsecurity AND pg_catalog.pg_get_userbyid(c.relowner)='zalgps_migrator')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('retention_state','retention_policy','legal_hold','legal_hold_event','retention_dry_run','retention_approval') AND (pg_catalog.has_table_privilege('zalgps_runtime',c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_table_privilege('zalgps_worker',c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_table_privilege('zalgps_provisioner',c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege('zalgps_runtime',c.oid,'SELECT,INSERT,UPDATE,REFERENCES') OR pg_catalog.has_any_column_privilege('zalgps_worker',c.oid,'SELECT,INSERT,UPDATE,REFERENCES') OR pg_catalog.has_any_column_privilege('zalgps_provisioner',c.oid,'SELECT,INSERT,UPDATE,REFERENCES') OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0)))
 AND (SELECT count(*)=4 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='zalgps_v2' AND (f.proname,f.proargtypes::text) IN (('place_legal_hold','25 25 17 25 25'),('release_legal_hold','25 2950 25 25'),('set_retention_policy','25 16 1186 25'),('run_retention_dry_run','25 23 25')) AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_worker',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(f.proacl,pg_catalog.acldefault('f',f.proowner))) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND NOT pg_catalog.has_sequence_privilege('zalgps_runtime','zalgps_v2.legal_hold_event_event_id_seq','USAGE,SELECT,UPDATE') AND NOT pg_catalog.has_sequence_privilege('zalgps_worker','zalgps_v2.legal_hold_event_event_id_seq','USAGE,SELECT,UPDATE') AND NOT pg_catalog.has_sequence_privilege('zalgps_provisioner','zalgps_v2.legal_hold_event_event_id_seq','USAGE,SELECT,UPDATE')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('S',c.relowner))) a WHERE n.nspname='zalgps_v2' AND c.relname='legal_hold_event_event_id_seq' AND (a.grantee=0 OR a.grantee IN (SELECT oid FROM pg_catalog.pg_roles WHERE rolname IN ('zalgps_runtime','zalgps_worker','zalgps_provisioner'))))
 AND NOT pg_catalog.has_schema_privilege(current_user,'zalgps_v2','CREATE')`).Scan(&valid)
	if err != nil || !valid {
		return errors.New("database schema not ready")
	}
	return nil
}
func (p *Postgres) CheckWorkerSchema(ctx context.Context) error {
	if err := p.CheckSchema(ctx); err != nil {
		return err
	}
	var valid bool
	err := p.pool.QueryRow(ctx, `SELECT current_user='zalgps_worker' AND session_user='zalgps_worker'
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname=current_user AND NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication))
 AND (SELECT count(*)=4 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace
  WHERE n.nspname='zalgps_v2' AND (f.proname,f.proargtypes::text) IN
  (('drain_positions','23 23 1186'),('claim_outbox_batch','25 23 1186 23'),('complete_outbox_event','25 25 17 25 20'),('retry_outbox_event','25 25 17 25 20 1186'))
  AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions'
  AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND pg_catalog.has_function_privilege(current_user,f.oid,'EXECUTE')
      AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE')
      AND f.proacl IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND (SELECT count(*)=1 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='zalgps_v2' AND f.proname='update_latest_state_trigger' AND f.pronargs=0 AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND f.proacl IS NOT NULL AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege(current_user,f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_trigger t JOIN pg_catalog.pg_class c ON c.oid=t.tgrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace JOIN pg_catalog.pg_proc f ON f.oid=t.tgfoid WHERE n.nspname='zalgps_v2' AND c.relname='positions' AND t.tgname='positions_latest_state_update' AND NOT t.tgisinternal AND t.tgenabled='O' AND t.tgtype=5 AND t.tgnargs=0 AND t.tgqual IS NULL AND f.oid='zalgps_v2.update_latest_state_trigger()'::pg_catalog.regprocedure AND f.proname='update_latest_state_trigger' AND f.pronargs=0)
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_trigger t WHERE t.tgrelid='zalgps_v2.positions'::regclass AND t.tgname='positions_canonical_fix_time_trigger' AND NOT t.tgisinternal AND t.tgenabled='O' AND t.tgtype=7 AND t.tgnargs=0 AND t.tgqual IS NULL AND t.tgfoid='zalgps_v2.positions_canonical_fix_time_trigger()'::pg_catalog.regprocedure)
	 AND (SELECT count(*)=1 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='zalgps_v2' AND f.proname='retention_approval_is_eligible' AND f.proargtypes::text='2950 25 25' AND f.prorettype='pg_catalog.bool'::pg_catalog.regtype AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND f.proacl IS NOT NULL AND pg_catalog.has_function_privilege('zalgps_functions',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_worker',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS(SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace
  WHERE n.nspname='zalgps_v2' AND pg_catalog.has_function_privilege(current_user,f.oid,'EXECUTE')
  AND (f.proname,f.proargtypes::text) NOT IN (('drain_positions','23 23 1186'),('claim_outbox_batch','25 23 1186 23'),('complete_outbox_event','25 25 17 25 20'),('retry_outbox_event','25 25 17 25 20 1186')))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname IN ('zalgps_migrator','zalgps_functions','zalgps_provisioner','zalgps_runtime') AND pg_catalog.pg_has_role(current_user,r.oid,'MEMBER'))
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions' AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2'
  AND c.relname IN ('tenants','devices','positions','device_inbox','position_outbox','latest_state','event_registry','positions_legacy') AND (c.relrowsecurity IS NOT TRUE OR c.relforcerowsecurity IS NOT TRUE
  OR pg_catalog.has_table_privilege(current_user,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege(current_user,c.oid,'SELECT,INSERT,UPDATE,REFERENCES')))
 AND (SELECT count(*)=8 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('tenants','devices','positions','device_inbox','position_outbox','latest_state','event_registry','positions_legacy'))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class c ON c.oid=i.inhrelid WHERE i.inhparent='zalgps_v2.positions'::regclass AND (NOT c.relrowsecurity OR NOT c.relforcerowsecurity))
 AND (SELECT count(*)=2 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='zalgps_v2' AND f.proname IN ('positions_canonical_fix_time_trigger','register_inbox_identity') AND f.pronargs=0 AND f.prorettype='pg_catalog.trigger'::pg_catalog.regtype AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND f.proacl IS NOT NULL AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_worker',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(f.proacl) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND (SELECT count(*)=4 FROM pg_catalog.pg_trigger t JOIN pg_catalog.pg_class c ON c.oid=t.tgrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND NOT t.tgisinternal AND t.tgenabled='O' AND t.tgnargs=0 AND t.tgqual IS NULL AND ((c.relname='positions' AND t.tgname='positions_canonical_fix_time_trigger' AND t.tgtype=7 AND t.tgfoid='zalgps_v2.positions_canonical_fix_time_trigger()'::pg_catalog.regprocedure) OR (c.relname='positions' AND t.tgname='positions_latest_state_update' AND t.tgtype=5 AND t.tgfoid='zalgps_v2.update_latest_state_trigger()'::pg_catalog.regprocedure) OR (c.relname='device_inbox' AND t.tgname='device_inbox_register_identity' AND t.tgtype=5 AND t.tgfoid='zalgps_v2.register_inbox_identity()'::pg_catalog.regprocedure) OR (c.relname='device_inbox' AND t.tgname='device_inbox_sync_identity' AND t.tgtype=17 AND t.tgfoid='zalgps_v2.register_inbox_identity()'::pg_catalog.regprocedure AND (SELECT array_agg(att.attname::text ORDER BY att.attname::text) FROM pg_catalog.pg_attribute att WHERE att.attrelid=c.oid AND att.attnum=ANY(t.tgattr))=ARRAY['accepted_seq','payload','status'])))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid='zalgps_v2.positions_legacy'::regclass AND EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0 OR a.grantee IN (SELECT oid FROM pg_catalog.pg_roles WHERE rolname IN ('zalgps_runtime','zalgps_worker','zalgps_provisioner'))))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname='latest_state' AND (pg_catalog.pg_get_userbyid(c.relowner)<>'zalgps_migrator' OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0 OR a.grantee IN (SELECT oid FROM pg_catalog.pg_roles WHERE rolname IN ('zalgps_runtime','zalgps_worker','zalgps_provisioner')))))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname='latest_state' AND (NOT pg_catalog.has_table_privilege('zalgps_functions',c.oid,'SELECT,INSERT,UPDATE') OR pg_catalog.has_table_privilege('zalgps_functions',c.oid,'DELETE,TRUNCATE,REFERENCES,TRIGGER') OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=(SELECT oid FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions') AND a.privilege_type NOT IN ('SELECT','INSERT','UPDATE'))))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname='event_registry' AND (pg_catalog.pg_get_userbyid(c.relowner)<>'zalgps_migrator' OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0 OR a.grantee IN (SELECT oid FROM pg_catalog.pg_roles WHERE rolname IN ('zalgps_runtime','zalgps_worker','zalgps_provisioner')))))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname='event_registry' AND (NOT pg_catalog.has_table_privilege('zalgps_functions',c.oid,'SELECT,INSERT,UPDATE') OR pg_catalog.has_table_privilege('zalgps_functions',c.oid,'DELETE,TRUNCATE,REFERENCES,TRIGGER') OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=(SELECT oid FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions') AND a.privilege_type NOT IN ('SELECT','INSERT','UPDATE'))))
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid='zalgps_v2.positions'::regclass AND c.relkind='p')
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c WHERE c.conrelid='zalgps_v2.positions'::regclass AND c.contype='p' AND c.convalidated AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.conkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fix_time','fingerprint'])
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c WHERE c.conrelid='zalgps_v2.positions'::regclass AND c.contype='f' AND c.convalidated AND c.confrelid='zalgps_v2.event_registry'::regclass AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.conkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fingerprint','fix_time'] AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.confkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.confrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fingerprint','canonical_fix_time'])
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c WHERE c.conrelid='zalgps_v2.position_outbox'::regclass AND c.contype='f' AND c.convalidated AND c.confrelid='zalgps_v2.event_registry'::regclass AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.conkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','position_id'] AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(c.confkey) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=c.confrelid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fingerprint'])
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_constraint c WHERE c.conrelid='zalgps_v2.position_outbox'::regclass AND c.contype='f' AND c.confrelid='zalgps_v2.positions'::regclass)
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class x ON x.oid=i.indexrelid JOIN pg_catalog.pg_class t ON t.oid=i.indrelid JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace WHERE n.nspname='zalgps_v2' AND t.relname='event_registry' AND x.relname='event_registry_canonical_fix_time_idx' AND i.indisunique AND i.indisvalid AND i.indisready AND i.indnatts=4 AND (SELECT array_agg(a.attname::text ORDER BY k.ord) FROM unnest(i.indkey::smallint[]) WITH ORDINALITY k(attnum,ord) JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum=k.attnum)=ARRAY['tenant_id','device_id','fingerprint','canonical_fix_time'] AND (SELECT amname FROM pg_catalog.pg_am WHERE oid=(SELECT relam FROM pg_catalog.pg_class WHERE oid=i.indexrelid))='btree')
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attname='location' JOIN pg_catalog.pg_index i ON i.indrelid=c.oid AND i.indisvalid AND i.indisready AND i.indnatts=1 AND i.indkey[0]=a.attnum JOIN pg_catalog.pg_class x ON x.oid=i.indexrelid JOIN pg_catalog.pg_am am ON am.oid=x.relam JOIN pg_catalog.pg_opclass o ON o.oid=i.indclass[0] WHERE c.oid='zalgps_v2.positions'::regclass AND am.amname='gist' AND o.opcname='gist_geography_ops')
 AND NOT EXISTS (SELECT 1 FROM (VALUES ('zalgps_runtime'),('zalgps_worker'),('zalgps_provisioner')) r(role_name) WHERE pg_catalog.has_table_privilege(r.role_name,'zalgps_v2.positions','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege(r.role_name,'zalgps_v2.positions','SELECT,INSERT,UPDATE,REFERENCES'))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class c ON c.oid=i.inhrelid CROSS JOIN (VALUES ('zalgps_runtime'),('zalgps_worker'),('zalgps_provisioner')) r(role_name) WHERE i.inhparent='zalgps_v2.positions'::regclass AND (pg_catalog.has_table_privilege(r.role_name,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege(r.role_name,c.oid,'SELECT,INSERT,UPDATE,REFERENCES')))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname='positions_legacy' AND EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0 OR a.grantee IN (SELECT oid FROM pg_catalog.pg_roles WHERE rolname IN ('zalgps_runtime','zalgps_worker','zalgps_provisioner','zalgps_functions'))))
 AND NOT EXISTS (SELECT 1 FROM (VALUES ('zalgps_runtime'),('zalgps_worker'),('zalgps_provisioner'),('zalgps_functions')) r(role_name) WHERE pg_catalog.has_table_privilege(r.role_name,'zalgps_v2.positions_legacy','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege(r.role_name,'zalgps_v2.positions_legacy','SELECT,INSERT,UPDATE,REFERENCES'))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('positions','positions_default') AND EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0))
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_class c ON c.oid=i.inhrelid CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE i.inhparent='zalgps_v2.positions'::regclass AND a.grantee=0)
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i JOIN pg_catalog.pg_trigger p ON p.tgrelid=i.inhparent JOIN pg_catalog.pg_trigger t ON t.tgrelid=i.inhrelid AND t.tgparentid=p.oid WHERE i.inhparent='zalgps_v2.positions'::regclass AND ((p.tgname='positions_canonical_fix_time_trigger' AND (t.tgname<>p.tgname OR t.tgenabled<>'O' OR t.tgtype<>7 OR t.tgfoid<>'zalgps_v2.positions_canonical_fix_time_trigger()'::pg_catalog.regprocedure)) OR (p.tgname='positions_latest_state_update' AND (t.tgname<>p.tgname OR t.tgenabled<>'O' OR t.tgtype<>5 OR t.tgfoid<>'zalgps_v2.update_latest_state_trigger()'::pg_catalog.regprocedure))))
 AND EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname='zalgps_functions' AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication))
 AND pg_catalog.has_table_privilege(current_user,'zalgps_v2.schema_migrations','SELECT')
	 AND NOT pg_catalog.has_table_privilege(current_user,'zalgps_v2.schema_migrations','INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
	 AND NOT pg_catalog.has_any_column_privilege(current_user,'zalgps_v2.schema_migrations','INSERT,UPDATE,REFERENCES')
	 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
	  CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a
	  WHERE n.nspname='zalgps_v2' AND c.relname='schema_migrations' AND a.grantee=0
	  AND a.privilege_type IN ('INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER'))
 AND (SELECT count(*)=6 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('retention_state','retention_policy','legal_hold','legal_hold_event','retention_dry_run','retention_approval') AND c.relrowsecurity AND c.relforcerowsecurity AND pg_catalog.pg_get_userbyid(c.relowner)='zalgps_migrator')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='zalgps_v2' AND c.relname IN ('retention_state','retention_policy','legal_hold','legal_hold_event','retention_dry_run','retention_approval') AND (pg_catalog.has_table_privilege('zalgps_runtime',c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_table_privilege('zalgps_worker',c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_table_privilege('zalgps_provisioner',c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR pg_catalog.has_any_column_privilege('zalgps_runtime',c.oid,'SELECT,INSERT,UPDATE,REFERENCES') OR pg_catalog.has_any_column_privilege('zalgps_worker',c.oid,'SELECT,INSERT,UPDATE,REFERENCES') OR pg_catalog.has_any_column_privilege('zalgps_provisioner',c.oid,'SELECT,INSERT,UPDATE,REFERENCES') OR EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('r',c.relowner))) a WHERE a.grantee=0)))
 AND (SELECT count(*)=4 FROM pg_catalog.pg_proc f JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace WHERE n.nspname='zalgps_v2' AND (f.proname,f.proargtypes::text) IN (('place_legal_hold','25 25 17 25 25'),('release_legal_hold','25 2950 25 25'),('set_retention_policy','25 16 1186 25'),('run_retention_dry_run','25 23 25')) AND f.prosecdef AND pg_catalog.pg_get_userbyid(f.proowner)='zalgps_functions' AND 'search_path=pg_catalog, zalgps_v2, pg_temp'=ANY(f.proconfig) AND NOT pg_catalog.has_function_privilege('zalgps_runtime',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_worker',f.oid,'EXECUTE') AND NOT pg_catalog.has_function_privilege('zalgps_provisioner',f.oid,'EXECUTE') AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(COALESCE(f.proacl,pg_catalog.acldefault('f',f.proowner))) a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))
 AND NOT pg_catalog.has_sequence_privilege('zalgps_runtime','zalgps_v2.legal_hold_event_event_id_seq','USAGE,SELECT,UPDATE') AND NOT pg_catalog.has_sequence_privilege('zalgps_worker','zalgps_v2.legal_hold_event_event_id_seq','USAGE,SELECT,UPDATE') AND NOT pg_catalog.has_sequence_privilege('zalgps_provisioner','zalgps_v2.legal_hold_event_event_id_seq','USAGE,SELECT,UPDATE')
 AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace CROSS JOIN LATERAL pg_catalog.aclexplode(COALESCE(c.relacl,pg_catalog.acldefault('S',c.relowner))) a WHERE n.nspname='zalgps_v2' AND c.relname='legal_hold_event_event_id_seq' AND (a.grantee=0 OR a.grantee IN (SELECT oid FROM pg_catalog.pg_roles WHERE rolname IN ('zalgps_runtime','zalgps_worker','zalgps_provisioner'))))
 AND NOT pg_catalog.has_schema_privilege(current_user,'zalgps_v2','CREATE')`).Scan(&valid)
	if err != nil || !valid {
		return errors.New("database schema not ready")
	}
	return nil
}
