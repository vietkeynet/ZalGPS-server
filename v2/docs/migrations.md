# Database migrations (DB-01)

The Go pilot uses immutable SQL files under internal/storage/migrations/ embedded into the binary. Name the next file 0002_description.sql, then 0003, etc. Never alter a previously applied migration. Every entry stores version, filename, SHA-256 checksum and applied time. Migrations execute inside a READ COMMITTED transaction, serialized by a transaction-scoped advisory lock. Only a dedicated migrator should execute them. Do not perform concurrent manual DDL.

Fresh databases are initialized by migration 0001. Existing pre-ledger pilot schemas are adopted only if their catalog structure matches the immutable 0001 reference (relations, columns, defaults, constraints, indexes, trigger/policy presence). Validation constructs a reference schema in a savepoint and rolls it back; the migrator needs permission to create that schema. Mismatch, missing relations, noncontiguous/unknown versions, empty existing ledger or changed checksum fail closed. No automatic repair or destructive downgrade. Migration 0002 establishes DB-02 ownership, grants and RLS; see role bootstrap below. No ongoing schema-drift monitoring is performed. At startup the server verifies the complete ledger and existence of required core relations, not a full live-schema comparison.

Before an upgrade: back up, verify restore on a separate database, stop unmanaged DDL, review the exact migration and application compatibility, and run migrate using the authorized migrator. Verify startup and acceptance tests. If a migration fails the transaction rolls back; after a successful migration use only a schema-compatible binary or the reviewed recovery plan. Never edit the ledger manually to bypass a checksum.

## Role bootstrap (DB-02)

Migration 0002 requires the cluster-wide `zalgps_functions` role, provisioned once by an authorized DBA as NOLOGIN with NOBYPASSRLS and membership granted to `zalgps_migrator` with authority to transfer function ownership. It defines SECURITY DEFINER functions for data access, enables and forces row-level security on `tenants`, `devices` and `positions`, and grants schema USAGE plus function EXECUTE to application login roles.

Prerequisites (enforced by DBA before migration):
* `zalgps_functions` exists at cluster scope with `NOLOGIN` and `NOBYPASSRLS`. DBA grants membership to `zalgps_migrator`; migration preflight verifies membership. Do not create this role per database or inside 0002.
* `zalgps_migrator` LOGIN role exists, owns schema `zalgps_v2` and all its tables, and has DDL privileges. CREATEROLE is not required; role creation and membership are DBA bootstrap operations.
* `zalgps_provisioner` and `zalgps_runtime` LOGIN roles exist with private passwords (never in repo); 0002 grants them schema usage and function EXECUTE.
* Schema `zalgps_v2` must have no PUBLIC CREATE privilege and must not be writable by runtime/provisioner or other untrusted roles, because SECURITY DEFINER functions use it in `search_path`.
* For fresh DBs: run 0001 as `zalgps_migrator` to establish ownership. For pre-ledger pilot adoption: structural validation does not change ownership; ensure `zalgps_migrator` owns existing schema/tables or have DBA transfer ownership before migration.

See `v2/internal/storage/DB-02_BOOTSTRAP.md` for the complete bootstrap recipe and verification queries.
Integration tests create randomly named disposable databases on the configured test cluster (requires CREATEDB); they drop only the databases they create. Never point ZALGPS_TEST_DATABASE_URL at production or shared customer infrastructure. Tests cover fresh/repeated/concurrent migration, pre-ledger adoption preserving a synthetic row, drift rejection with no ledger left behind, changed checksum, missing core relation, empty existing ledger and native ingest. PostgreSQL 16 is the verified test target. Future nontransactional DDL needs a separately reviewed runner design.

## PostGIS (DB-03)

PostGIS is DBA-provisioned per database in schema `public`; migrations never install or own the extension. The DBA bootstrap must install PostGIS in `template1` so disposable databases created by tests inherit it, and in each existing target database before upgrade (for example, `CREATE EXTENSION postgis WITH SCHEMA public`). Migration 0003 fails closed unless extension exists in `public`, its `extversion` parses as three numeric components with optional `+` build metadata only (prerelease suffixes rejected), and stable numeric version is `>= 3.5.2` and `< 4.0.0`; `public` must deny CREATE to PUBLIC, `zalgps_runtime`, and `zalgps_provisioner`. Test candidate: PostgreSQL 16.9 / PostGIS 3.5.2; local smoke-tested image `postgis/postgis:16-3.5`, digest `sha256:94146ac37bc61e2322f88016056c5920729cb8c64c8542ed590af8fc2abdac07`.

Tests must create the extension in `template1` before creating randomized databases. Migration remains transactional; do not add concurrent or nontransactional index DDL.

Migration 0003 adds a stored geography point from existing longitude/latitude and a GiST index. This backfills the full positions table and can cause a table rewrite, WAL growth, and locks; pilot assumes bounded table size. Back up and verify restore before applying. Do not roll back to a binary that embeds only migrations 0001/0002 after 0003 is applied: it rejects the newer ledger. Recover by restoring the backup or using a reviewed compatible binary.

## Durable inbox and outbox (DB-04)

Migration 0004 establishes durable device receipts and position outbox. The HTTP pilot calls `Postgres.Accept`, which invokes `accept_position_inbox` in an explicit transaction with `synchronous_commit=on`. That transaction commits inbox identity/payload (status `completed`), position, and pending outbox row atomically; the handler responds HTTP 202 (`accepted-durable`) only after successful commit. A duplicate identity maps to HTTP 200 (`duplicate`). The HTTP event key is SHA-256 of normalized Position JSON (UTC fix time, latitude/longitude, optional SpeedKPH); absent speed and explicit 0 are distinct because pointers preserve absent-vs-zero, and retries must repeat the same normalized fields to deduplicate. Outbox is an internal transactional handoff; external delivery is deferred.
`enqueue_pending_position_inbox` is also granted to `zalgps_runtime`, but the public HTTP handler does not call it. It records a pending inbox fixture without a position or outbox row, for later inbox drain; it is not synchronous acceptance and must not be reported as HTTP 202. Runtime execution is therefore broader than the public HTTP path; worker role allowlist remains separately defined below.


Admission uses one global transaction-scoped advisory lock, serializing admissions across devices. This is a pilot-only simplicity tradeoff: measure throughput and lock contention before scaling. Replace with partitioned locks or a counter only when measured evidence justifies it. Capacity combines pending/processing/quarantined inbox and outbox rows as deduplicated events: at most 1,000 per device and 100,000 globally.

The existing `zalgps_functions` NOLOGIN role owns SECURITY DEFINER functions; no `zalgps_worker_functions` role is used. `zalgps_worker` is LOGIN and gets direct EXECUTE on `drain_positions`, `claim_outbox_batch`, `complete_outbox_event`, and `retry_outbox_event` only, with no inbox/outbox table grants or membership in `zalgps_functions`. Runtime gets EXECUTE on `accept_position_inbox` and `latest_position`; legacy `accept_position` is revoked to prevent a write bypass. Migrator alone executes `resolve_quarantined`, which independently resets attempts and recovers either quarantined inbox or outbox row.

`worker-drain-once` drains inbox only. Outbox claim/complete/retry APIs support internal intent, but no external delivery is implemented; never mark an event delivered or completed as a substitute for delivery. Worker role EXECUTE allowlist is exactly the four functions above. Revocation blocks new accepts but preserves committed rows. DB-04 remains IN_PROGRESS until crash/retry, ordering, revocation, role-boundary, and bounded-drain acceptance tests pass.

## Latest-state projection (DB-05)

Migration 0005 adds one compact `latest_state` row per tenant/device. It performs a bounded preflight count of at most 100,001 rows and aborts above 100,000 before table creation or data mutation. The 100,000-row ceiling is an arbitrary conservative pilot engineering limit, not a measured benchmark or capacity claim. The transactional migration backfills deterministically by `(fix_time DESC, fingerprint DESC)`.

An `AFTER INSERT` trigger on `positions` maintains the projection in the same transaction for synchronous acceptance and deferred inbox drain. Its SECURITY DEFINER function uses an atomic `ON CONFLICT` update predicate on `(fix_time, fingerprint)`, so late fixes, ties and concurrent inserts cannot move latest backward. `latest_position(bytea)` retains its signature and authorization contract, but reads the projection.

Runtime and worker have no direct table privileges; functions role owns the required access under forced RLS. Migration 0005 keeps rollback limited to a binary compatible with its ledger or rehearsed restore; DB-04-only binaries reject the newer ledger. Partitioning, retention, legal hold and identity registry remain out of scope; propose them separately as staged 0006.

## Stable event identity registry (DB-05, slice 0006)

Migration 0006 adds `event_registry`, keyed by `(tenant_id, device_id, fingerprint)`, as authoritative duplicate identity across positions and every inbox status. `accept_position_inbox` and `enqueue_pending_position_inbox` reserve identity atomically; drain acquires inbox row locks via `FOR UPDATE SKIP LOCKED`, then updates registry — no global admission lock, enabling parallel worker batches. `resolve_quarantined` holds advisory lock before inbox/outbox/registry updates. Existing function signatures, position/outbox foreign keys, latest-state trigger, device sequencing, ACK, backlog, authorization, and worker ACL remain unchanged.

Backfill unions positions with all `device_inbox` statuses, preserving pending/completed/quarantined identities. Identity is scoped by `(tenant_id, device_id, fingerprint)`, so identical fingerprints across tenants/devices remain valid. Migration fails closed when a position and inbox row with the same scoped key disagree on fix time, received time, coordinates, or speed. Before counting/backfill it acquires advisory lock `902314771`, then locks `device_inbox` and `positions` in worker order with a five-second lock timeout to quiesce old writers and avoid holding positions while waiting for inbox row locks. The count stops at 200,001 input rows. The ceiling is 200,000 union rows, arbitrary conservative engineering limit, not benchmark; above it migration fails before mutation.

Registry has ENABLE/FORCE RLS and table grants only to `zalgps_functions`; runtime/worker have no direct access. Registry FK to devices exists. Position and outbox FKs still reference positions; registry-based history FK belongs to a later partition cutover. Direct DBA synthetic fixtures remain supported: `AFTER INSERT` triggers on `positions` and `device_inbox` register identity (positions validate payload match on conflict and promote source to `materialized`/`both`; inbox upserts `inbox_status` and `accepted_seq` while preserving earliest `first_seen` and promotes source to `both` when both reserved and materialized exist).

Migration 0006 is additive and does not delete history. Upgrade rollback requires a binary compatible with its ledger or rehearsed restore. Tests are authored for fresh/v5 upgrade, seed across statuses, conflict rejection, RLS and role access; full DB acceptance remains unrun here.

Registry source is normalized to reserved (inbox only), materialized (history only), or both; inbox status remains separate. The primary key is the lookup index. Runtime and worker startup verify enabled identity triggers, function owners, and effective privilege boundaries.
