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

CORE-01 adapter increment (not acceptance): standalone `internal/ingest` envelope rejects unsupported versions, unknown/non-exact fields, duplicate object keys, missing/null coordinates, and payloads over 4096 bytes; rejects wire tenant/device and accepts identity context arguments (caller authentication is not performed by adapter). UTC fix/device/server receipt, WGS84 degrees, km/h, optional fields, and bounded typed quality/sensors are defined. Synthetic unit tests are present but were not run. Late fixes pass adapter validation; repeated input compares normalized `Position` JSON only. No adapter inbox replay assertion. Existing handler/storage/replay/fingerprint remain unchanged. Quality/sensor persistence and authenticated integration remain pending; no schema changes. CORE-01 remains IN_PROGRESS.

Pilot proposed targets (not measured): <=256 MiB core RSS at 1k/15s, <=500 ms p95 ingest-to-durable; measure protocol ACK deadline independently. No acknowledged durable loss under specified crash tests. Explicitly count received/accepted/duplicate/rejected/retried/persisted. Define RPO/RTO with owner; do not claim zero-loss outside tested durability assumptions. Current CI #1 establishes G1 for pilot only, not all gates.

## Test record template
Task ID, commit SHA, environment label and resource budget, fixture origin (synthetic/public licensed only), command, expected/actual, PASS/FAIL/SKIP, CI link or private evidence ID, reviewer, remaining blocker and next task. Never attach packet dumps or secret scan output publicly. Failed acceptance cannot be waived silently.
