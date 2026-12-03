# ZalGPS V2 — durable Go pilot

Experimental Go V2 pilot, loopback by default; an explicit container bind mode is available for isolated reviewed networks. Legacy Java remains untouched. See [architecture](docs/architecture.md) and [security policy](SECURITY.md).

Native JSON ingest stores fixes in PostgreSQL with device/tenant scope, hashed credentials, transaction commit before HTTP 202, idempotent duplicates (HTTP 200) and late fixes preserved without regressing latest fix time. Strict authenticated position-only `/v2/telemetry` and `/v2/osmand` pilots are also implemented; full legacy/mobile sender compatibility is not established. GT06 short-frame decoding is a synthetic pilot, not a live hardware gateway. `/healthz` is liveness; `/readyz` checks the runtime database schema and role with a bounded context.

Use a disposable dedicated PostgreSQL database. Set the separate migrator, provisioner and runtime DSNs privately according to [DB-02 role bootstrap](internal/storage/DB-02_BOOTSTRAP.md), plus ZALGPS_TENANT_ID, ZALGPS_DEVICE_ID and ZALGPS_DEVICE_TOKEN. Generate each device token using a CSPRNG (32 bytes, lowercase hex). Do not expose tokens or real customer data.

```sh
go build -o bin/zalgpsd ./cmd/zalgpsd
./bin/zalgpsd migrate
./bin/zalgpsd enroll
./bin/zalgpsd serve
```

POST /v2/positions with Bearer token and application/json: fixTime RFC3339, latitude/longitude WGS84 and optional speedKph. GET /v2/positions/latest reads only the authenticated device. Use rotate or revoke with private environment variables; no HTTP admin enrollment endpoint.

Run go test -race ./... and go vet ./... . Set ZALGPS_TEST_DATABASE_URL only to a disposable database to run integration tests. Durability assumes normal PostgreSQL fsync and durable storage. Versioned migrations are implemented; see [database migrations](docs/migrations.md) for upgrade and checksum rules. Integration migration tests require a disposable PostgreSQL cluster and CREATEDB privilege. PostGIS is required starting with migration 0003; see [DB-03 bootstrap](internal/storage/DB-03_POSTGIS.md). History partitioning, event identity registry and retention approval checks are implemented as scoped DB pilots. Human JWT verification with static trusted keys is tested; DB-backed user sessions, membership/RBAC, MFA and audit remain open. Role-separated PostgreSQL integration tests require the disposable bootstrap described above. Use a supported patched Go toolchain.

For an automated isolated PostgreSQL integration run, see [local test profile](docs/local-test.md).

## Current validation checkpoint — 2026-12-03

- [Container/PostGIS E2E 46925524133](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46925524133) at `758d98a90`: disposable isolated integration PASS.
- [Teltonika CI 47060442860](https://github.com/vietkeynet/ZalGPS-server/actions/runs/47060442860) at `933b29ff3`: synthetic Codec 8 position projection PASS.
- [Go CI 47119624640](https://github.com/vietkeynet/ZalGPS-server/actions/runs/47119624640) and [web CI 47119624463](https://github.com/vietkeynet/ZalGPS-server/actions/runs/47119624463) at `3aef057ba`: PASS; mock-first web only.
- [Repository identity and CI transition](docs/repository-ci-migration.md): no rename, visibility or deployment cutover in this checkpoint.

### Prior validation — 2026-12-02

- [Exact binary E2E CI 46874748160](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46874748160), SHA `1b679203a1f86743e1e560d94d977c19c7e73a72`: 366 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP; disposable PostGIS migration, device ingest/isolation, restart/revoke and restricted container smoke succeeded.
- [Backup/restore CI 46896426692](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46896426692), SHA `0a94b04c66a380726b52b1c7b6e92aa5bcf0489a`: backup, separate database restore, migration/readiness, revoked credentials and active-tenant data/dedup PASS with PostgreSQL 16 client tools. Supersedes failed run 46879187459. Synthetic recovery only; operational recovery and deployment remain open.
- [DB stall/resume CI 46904539929](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46904539929), SHA `ec00263ebfa0f83973d12dcf6d86a9fdc5e0e410`: 366 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP; exact binary liveness 200, readiness and ingest 503 while the disposable PostgreSQL container is paused, same-process recovery and dedup after resume, backup/restore and container smoke PASS. Not actual deployment or crash/network partition certification.
- Management `GET /v2/assets` is an OpenAPI/fixture contract only. No live management endpoint or tenant authorization claim.
- Prefer immutable artifact-based isolated container staging after all scoped gates; see [deployment plan](docs/deployment.md). No production traffic, no deployment approval, no published database port.

## Pre-commit secret guard

Run the staged secret scan before committing:

```sh
./scripts/check-staged.sh
```

This runs `gitleaks git --staged --redact=100` (gitleaks 8.30.1). Behavior is fail-closed:
missing tool, scan error, or any finding -> non-zero exit. No secret values or finding details are printed.
Review findings privately; the script does not scan history. It is a manual gate, not an installed hook.

## Agent coordination

Start with [AGENTS.md](AGENTS.md), [master roadmap](ROADMAP.md), [execution TODO](TODO.md), [deployment plan](docs/deployment.md), [acceptance gates](docs/acceptance.md), [protocol matrix](docs/protocol-matrix.md) and [handoff](docs/handoff.md), [threat model](docs/security-threat-model.md). Public repository: do not commit private deployment details or real device data. Production is NOT READY.
