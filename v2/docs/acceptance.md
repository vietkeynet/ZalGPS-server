# Acceptance and evidence gates

| Gate | Minimum evidence |
|---|---|
| G0 source | clean worktree baseline, scoped diff, license/notice, review, exact SHA, public-safe secret scan |
| G1 CI | gofmt, go mod verify, go test -race -count=1 ./..., go vet, build; integration must execute, no skip-as-pass |
| G2 security | threat model; invalid/missing/revoked tokens, spoofing, tenant A/B isolation through SQL/API/websocket/cache/jobs, DB least privilege, no raw secrets/locations in logs; dependency scan |
| G3 durability | commit-before-ACK (where protocol allows), duplicate/late/replay, concurrency, crash between receive/commit/ACK/worker, DB outage, bounded retry, recovery counts |
| G4 migrations | fresh/upgrade from pilot/parallel migrator, migration checksums, backup/restore rehearsal, schema/binary compatibility |
| G5 protocol | exact model/firmware/transport, golden Java comparison, frame split/merge, max size, invalid CRC, fuzz, heartbeat, ACK and unsupported commands; physical test only for HARDWARE VERIFIED |
| G6 UI/API | OpenAPI contract, E2E tenant isolation, map coordinate accuracy, realtime reconnect, pagination/exports, accessibility, mobile consent/offline |
| G7 performance | same resource profile Java vs Go; 1k devices at 15s, 5x short bursts, reconnect storm, DB fail/restart; RSS, CPU, p95/p99, queue, disk, loss accounting; no unbounded production stress |
| G8 operations | staging-only TLS and firewall, least privilege, separate backup destination, readiness/metrics, alerts, signed artifact/SBOM, rollback rehearsal and approvals |
| G9 release | private security/compliance review, documented physical hardware, support plan, owner acceptance; no critical unresolved finding |

DB-04 synchronous acceptance persists position and pending outbox atomically, then marks inbox event completed before ACK. Distinct accepts from one device must continue while earlier outbox events remain pending; pending/quarantined inbox recovery work still enforces per-device ordering/backpressure. Validate with `TestPostgresMultipleSyncAcceptsWithPendingOutbox`, drain/replay tests, and outbox worker claim fencing.

CORE-01 position-only HTTP pilot: `/v2/telemetry` strictly validates versioned envelopes and rejects any non-null `deviceTime`, `quality`, or `sensors` with 422; no metadata is silently dropped. Both telemetry and legacy `/v2/positions` use bearer-token auth and the same durable `Store.Accept`; 202 follows commit and duplicate normalized positions return 200. Unit and role-separated synthetic PostgreSQL tests cover handler parity, token/device scoping, absent versus zero optional speed, negative-zero canonicalization, rejected metadata without DB rows, and replay through the existing worker fixture path. Typed metadata persistence and protocol-specific metadata capability contracts remain deferred; no migration/schema churn.

Pilot proposed targets (not measured): <=256 MiB core RSS at 1k/15s, <=500 ms p95 ingest-to-durable; measure protocol ACK deadline independently. No acknowledged durable loss under specified crash tests. Explicitly count received/accepted/duplicate/rejected/retried/persisted. Define RPO/RTO with owner; do not claim zero-loss outside tested durability assumptions. Current exact-SHA CI evidence establishes only scoped pilot acceptance, not all gates.

## Latest evidence and open gates — 2026-12-02

| Scope | Evidence | Result / limit |
|---|---|---|
| G1/G3 native binary | [46874748160](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46874748160), `1b679203a1f86743e1e560d94d977c19c7e73a72` | PASS: 366 PASS lines incl subtests/fuzz seeds, zero FAIL/SKIP; migration, synthetic tenant ingest, dedup, graceful restart, device credential revoke. No crash injection or actual DB outage certification. |
| G2 human JWT | [46829578737](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46829578737), `f053d4713dc55c64113f516bd0d3b4f0d08eb934`; [46864494630](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46864494630), `65fe9835c60f53c14f5134dc65718d835b269ae9` | PASS restricted verifier and synthetic issuer/subject separation only; DB-backed authorization and live IdP NOT VERIFIED. |
| G3 DB stall/resume | [46904539929](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46904539929), `ec00263ebfa0f83973d12dcf6d86a9fdc5e0e410` | PASS scoped hosted container pause/resume: liveness 200; readiness and ingest 503 during stall; same-process recovery, duplicate replay 200. No fresh-write loss assertion, network partition or power-loss certification. |
| G4 logical recovery | [46896426692](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46896426692), `0a94b04c66a380726b52b1c7b6e92aa5bcf0489a` | PASS scoped disposable logical recovery: pg_dump/pg_restore 16.16, backup 0.164s, restore including database creation 0.629s, application verification 0.275s. Separate DB, migration/readiness, revoked token denial, active tenant latest/dedup. Supersedes failure 46879187459; no production RPO/RTO or full disaster recovery proof. |
| G5 protocol | TODO protocol checkpoints | Synthetic/strict position subsets only; no physical GT06/Teltonika or full legacy compatibility claim. |
| G6 assets API | [46870715561](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46870715561), `7f983479b0787f15aafba4ac5cf98a3d59881054` | PASS contract fixtures only; no runtime route, management authorization or UI E2E. |
| G7 performance | No accepted benchmark | NOT VERIFIED; do not infer capacity from CI timings. |
| G8 container | [46864494630](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46864494630) | PASS non-root scratch image/no-network probe smoke; actual isolated staging, TLS, crash/network outage and operational recovery remain NOT VERIFIED. |
| G9 release | No release approval | HOLD, no production cutover. |

Recovery acceptance requires a separate disposable restore database, matching supported PostgreSQL/PostGIS versions, preservation of object ownership and role grants, migration ledger validation, startup/readiness, revoked credential denial, second-tenant data and deduplication. Do not omit ACLs/owners to make CI green. Tiny synthetic timing is not an operational RPO/RTO. Use exact successful CI and separately verify artifact checksums before any staged transfer.

## Test record template
Task ID, commit SHA, environment label and resource budget, fixture origin (synthetic/public licensed only), command, expected/actual, PASS/FAIL/SKIP, CI link or private evidence ID, reviewer, remaining blocker and next task. Never attach packet dumps or secret scan output publicly. Failed acceptance cannot be waived silently.
