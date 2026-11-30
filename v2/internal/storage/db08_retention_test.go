// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"regexp"
	"strings"
	"testing"
)

func TestDB08RetentionMigrationContract(t *testing.T) {
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 8 || ms[7].name != "0008_retention_legal_hold.sql" {
		t.Fatalf("expected migration 0008, found %d migrations", len(ms))
	}
	sql := strings.ToLower(ms[7].sql)
	for _, required := range []string{
		`policy_revision bigint not null default 0`,
		`hold_revision bigint not null default 0`,
		`retention_age interval not null default '365 days' check\(retention_age > interval '0'\)`,
		`fingerprint bytea check\(fingerprint is null or octet_length\(fingerprint\)=32\)`,
		`action text not null check\(action in \('place','release'\)\)`,
		`candidate_digest bytea not null check\(octet_length\(candidate_digest\)=32\)`,
		`truncated boolean not null default false check\(not truncated\)`,
		`foreign key\(dry_run_id,tenant_id,policy_revision,hold_revision,cutoff,scope,candidate_count,candidate_digest\)`,
		`create unique index legal_hold_one_active_device_idx`,
		`create unique index legal_hold_one_active_fingerprint_idx`,
		`create policy legal_hold_functions_all on zalgps_v2.legal_hold for all to zalgps_functions using\(true\) with check\(true\)`,
		`create function zalgps_v2.place_legal_hold`,
		`create function zalgps_v2.release_legal_hold`,
		`create function zalgps_v2.set_retention_policy`,
		`create function zalgps_v2.run_retention_dry_run`,
		`update zalgps_v2.retention_state set hold_revision=hold_revision\+1`,
		`insert into zalgps_v2.legal_hold_event`,
		`retention disabled`,
		`candidate bound exceeded`,
		`sha-256 over records sorted by fix_time,device_id,fingerprint`,
		`tenant\|device\|lowercase fingerprint hex\|utc iso-8601 time \(fixed microsecond precision\)`,
		`pg_catalog\.sha256\(coalesce\(pg_catalog\.string_agg\(record,''::bytea order by fix_time,device_id,fingerprint\),''::bytea\)\)`,
		`pg_catalog\.int4send\(64\).*pg_catalog\.encode\(fingerprint,'hex'\)`,
		`and not exists\(select 1 from zalgps_v2\.legal_hold h where h\.released_at is null`,
		`status in \('pending','quarantined'\)`,
		`status in \('pending','processing','quarantined'\)`,
		`returns table\(dry_run_id uuid,candidate_count bigint,candidate_digest bytea\)`,
		`insert into zalgps_v2\.retention_state\(tenant_id\) values\(p_tenant\) on conflict do nothing`,
		`p_bound is null or p_bound<1 or p_bound>100000`,
		`invalid actor`,
		`retention age must be positive and at most 10 years`,
		`limit p_bound\+1`,
		`order by p\.fix_time,p\.device_id,p\.fingerprint`,
		`to_char\(fix_time at time zone 'utc','yyyy-mm-dd"t"hh24:mi:ss.us"z"'\)`,
		`if v_count>p_bound then raise exception 'candidate bound exceeded'`,
		`create index positions_retention_scan_idx on zalgps_v2.positions\(tenant_id,fix_time,device_id,fingerprint\)`,
		`v_scan_budget constant integer:=10000`,
		`limit v_scan_budget\+1`,
		`if v_raw_count>v_scan_budget then raise exception 'scan budget exceeded'`,
		`with raw_window as materialized`,
		`limit v_scan_budget\+1\s*\), candidates as`,
		`and not exists\(select 1 from zalgps_v2\.legal_hold`,
		`limit p_bound\+1`,
	} {
		matched, err := regexp.MatchString(required, sql)
		if err != nil || !matched {
			t.Errorf("migration missing DDL contract %q", required)
		}
	}
	if strings.Contains(sql, "grant usage, create on schema zalgps_v2 to zalgps_functions") {
		t.Error("migration grants schema CREATE to functions role")
	}
}

func TestDB08MigrationDoesNotDeleteOrTouchTelemetryTables(t *testing.T) {
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	sql := strings.ToLower(ms[7].sql)
	for _, forbidden := range []string{
		"delete from zalgps_v2.positions",
		"truncate zalgps_v2.positions",
		"drop table zalgps_v2.positions",
		"update zalgps_v2.positions",
		"delete from zalgps_v2.positions_legacy",
		"truncate zalgps_v2.positions_legacy",
		"update zalgps_v2.positions_legacy",
		"delete from zalgps_v2.event_registry",
		"update zalgps_v2.event_registry",
		"delete from zalgps_v2.device_inbox",
		"update zalgps_v2.device_inbox",
		"delete from zalgps_v2.position_outbox",
		"update zalgps_v2.position_outbox",
		"delete from zalgps_v2.latest_state",
		"update zalgps_v2.latest_state",
	} {
		if strings.Contains(sql, forbidden) {
			t.Errorf("migration contains forbidden mutation %q", forbidden)
		}
	}
}

func TestDB08HoldAndApprovalFunctionsContract(t *testing.T) {
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	sql := strings.ToLower(ms[7].sql)
	for _, required := range []string{
		`create function zalgps_v2\.place_legal_hold\(`,
		`create function zalgps_v2\.release_legal_hold\(`,
		`create function zalgps_v2\.set_retention_policy\(`,
		`create function zalgps_v2\.run_retention_dry_run\(`,
		`insert into zalgps_v2\.legal_hold_event\(`,
		`retention disabled`,
		`candidate bound exceeded`,
		`limit p_bound\+1`,
		`order by p\.fix_time,p\.device_id,p\.fingerprint`,
		`to_char\(fix_time at time zone 'utc','yyyy-mm-dd"t"hh24:mi:ss.us"z"'\)`,
		`if v_count>p_bound then raise exception 'candidate bound exceeded'`,
		`if not found or not v_policy\.enabled then raise exception 'retention disabled'`,
		`status in \('pending','quarantined'\)`,
		`status in \('pending','processing','quarantined'\)`,
		`returns table\(dry_run_id uuid,candidate_count bigint,candidate_digest bytea\)`,
		`insert into zalgps_v2\.retention_state\(tenant_id\) values\(p_tenant\) on conflict do nothing`,
		`p_bound is null or p_bound<1 or p_bound>100000`,
		`invalid actor`,
		`retention age must be positive and at most 10 years`,
	} {
		if !regexp.MustCompile(required).MatchString(sql) {
			t.Errorf("migration missing function contract %q", required)
		}
	}
}
