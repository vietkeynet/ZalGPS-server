# ZalGPS V2 — authoritative execution backlog

Baseline 2026-11-27: implementation commit 8c245ce2b47e05cf427e7c6e73de2277282766e1; [CI #1 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/45943717066). Status reflects scoped evidence, not production approval. Private security/deployment evidence is recorded separately. Dependencies are hard gates unless coordinator records an approved change. One active task per agent, one owner per file; coordinator updates statuses. No speculative issues/PRs.

| ID | Priority | Status | Depends on | Owner role | Deliverable / acceptance |
|---|---|---|---|---|---|
| BASE-01 | P0 | DONE | — | Core | Java inventory + Go HTTP pilot; legacy remains intact |
| BASE-02 | P0 | DONE | BASE-01 | Core/QA | PostgreSQL native ingest, hashed tokens, scoped dedup, late fixes, revoke/rotate; CI #1 |
| SEC-01 | P0 | IN_PROGRESS | BASE-02 | Security | Private full-ref history scan triage; false positives vs real credentials; revoke/rotate real keys before any history decision; no public sensitive details |
| SEC-02 | P0 | READY | BASE-02 | Maintainer | Verify/enable supported secret scanning/push protection, private reporting, dependency alerts and suitable branch rules; record approval and safe negative test; no force push |
| SEC-03 | P0 | DONE | BASE-02 | Security/CI | Threat model, CI least privilege, dependency/vulnerability checks, staged secret guard, review legacy workflows and action pins; no private runner |
| DB-01 | P0 | DONE | BASE-02 | Core | Versioned immutable migrations with checksums, upgrade from pilot schema, fresh DB and migration concurrency tests; no destructive migration |
| DB-02 | P0 | DONE | DB-01, SEC-03 | Core/Security | Separate migrator/provisioner/runtime DB roles, RLS and constrained device auth; prove no cross-tenant direct SQL, cache or query leakage; connection pool context reset; no owner/BYPASSRLS runtime |
| DB-03 | P0 | DONE | DB-01, DB-02 | Core | PostGIS WGS84 and spatial index, verify coordinate order and units; dedicated extension test DB |
| DB-04 | P0 | DONE | DB-01, DB-02 | Core | Durable inbox + transactional outbox; atomic inbox/position/outbox commit before HTTP 202, duplicate HTTP 200, immediate latest compatibility; bounded per-device acceptance-order worker drain/replay; LOGIN worker with NOLOGIN SECURITY DEFINER owner; revoke blocks new accepts but preserves backlog; backpressure at bounded backlog. Pilot acceptance recorded below. |
| DB-05 | P0 | DONE | DB-04 | Core/QA | Pilot scope accepted: migrations 0005–0009, latest-state, event identity, partition history, non-destructive retention/legal hold and read-only approval verifier; production gates remain OPS-02/PERF-01/REL-01 |
| OPS-01 | P0 | IN_PROGRESS | BASE-02 | Ops | Isolated dev/test environment recipe, resource quota and generic deployment profile; no private config in public repo |
| OPS-02 | P0 | TODO | DB-02, DB-04, OPS-01 | Ops/QA | Dedicated staging, non-root runtime, least privilege, TLS, no public DB, readiness/metrics; backup + restore, DB outage and restart; verify RPO/RTO |
| CORE-01 | P0 | DONE | DB-02, DB-04 | Position-only pilot accepted: versioned envelope, normalized GPS, shared durable authenticated ingest and replay; typed metadata persistence deferred explicitly |
| PROTO-01 | P1 | DONE | CORE-01 | Protocol | SDK pilot: bounded framing, session/ACK, registry/transport, command denial and synthetic in-process simulator; no live listener or hardware claim |
| PROTO-02 | P1 | IN_PROGRESS | PROTO-01 | Protocol/QA | Strict authenticated position-only HTTP pilot accepted; full legacy/mobile sender parity remains NOT VERIFIED |
| PROTO-03 | P1 | IN_PROGRESS | PROTO-01 | Protocol/QA | GT06 frame/CRC/login/heartbeat/GPS/ACK and variants; fuzz, fragmentation and hardware test |
| PROTO-04 | P1 | TODO | PROTO-01 | Protocol/QA | Teltonika Codec 8/8E TCP/UDP handshake/AVL/IO/ACK; differential tests and hardware |
| PROTO-05 | P1 | TODO | PROTO-02, PROTO-03, PROTO-04 | Protocol | GPS103/TK103, H02, JT/T 808, Queclink, MQTT then inventory-driven backlog; registry statuses per model/firmware |
| AUTH-01 | P1 | IN_PROGRESS | DB-02, SEC-03 | Security/Core | User identity/OIDC, MFA policy, membership, tenant/role scopes, audit, session revoke; negative API tests |
| API-01 | P1 | TODO | AUTH-01, CORE-01 | Core | OpenAPI v2, asset/device/assignment lifecycle, latest/history, filter/pagination, versioning; contract and isolation tests |
| API-02 | P1 | TODO | API-01, DB-04 | Core | Realtime websocket and signed webhook delivery; scoped subscribe, backpressure, replay, audit |
| FLEET-01 | P1 | TODO | API-01, DB-03 | Core | Geofence, trips/stops, ignition/motion and alert rules; deterministic synthetic route tests |
| WEB-01 | P1 | TODO | API-01, API-02 | Web | Next.js/TypeScript map dashboard, vehicle list, history, tenant switching; API mock first, E2E and accessibility |
| WEB-02 | P1 | TODO | WEB-01, FLEET-01 | Web | Geofence editor, alerts/reports/export, localization, responsive access control |
| MOB-01 | P1 | TODO | API-01, API-02 | Mobile | Flutter Manager: authorized map/history/alerts, session revocation; Android/iOS tests |
| MOB-02 | P1 | TODO | CORE-01, PROTO-02 | Mobile | Flutter/native Client: opt-in permissions, visible background tracking, stop/pause, encrypted offline queue, retries and battery tests |
| CTRL-01 | P1 | IN_PROGRESS | DB-02, SEC-03 | Coordinator/Core/Mobile | Review shared versioned OpenAPI/JSON Schema, synthetic contract fixtures and ownership with Client repo; contract-only in separate worktree, no production or schema changes; [ADR](docs/client-control-plane.md) |
| CTRL-02 | P1 | TODO | CTRL-01, AUTH-01, API-01 | Core/Security | Go/PostgreSQL scoped provisioning/link, opt-in installation credential, config revision/ack, release catalog and bounded diagnostics; RLS, revoke, audit, fail-closed authorization tests |
| CTRL-03 | P1 | TODO | CTRL-01, WEB-01 | Web/QA | Extend existing Next.js dashboard with management pages, mock first; bind live APIs only after CTRL-02; tenant RBAC and accessibility/E2E |
| CTRL-04 | P1 | TODO | CTRL-02, MOB-02 | Mobile/QA | Integrate existing Client repo with versioned API; consent, replay/rollback, offline queue and identity preservation, signed APK check, explicit Stop/installer tests |
| CTRL-05 | P1 | TODO | CTRL-02, CTRL-03, CTRL-04, MIG-01, OPS-02 | Coordinator/Ops/QA | Staging parity, backup/restore, device migration and rollback, one config authority; explicit approval before any production cutover |
| DESK-01 | P2 | TODO | WEB-01 | Web/Mobile | PWA management first; only opt-in desktop location with accuracy, if product requires |
| HW-01 | P2 | TODO | PROTO-03, PROTO-04, API-01 | Hardware | Physical-device lab matrix, model/firmware, SIM/APN, QR one-time claim, bench test and provisioning profile; private evidence |
| DEAL-01 | P2 | TODO | AUTH-01, API-01, HW-01 | Product/Core | Dealer hierarchy, inventory, orders, device activation, warranty/RMA; delegated access only |
| BILL-01 | P2 | TODO | DEAL-01 | Product/Core | Entitlement/subscription lifecycle, idempotent payment integration, white-label branding; no card data storage |
| ENT-01 | P2 | TODO | FLEET-01, WEB-02 | Product/Core | Driver, dispatch, fuel/OBD, maintenance, cold chain, ERP/TMS integration; calibrated sensors and audit |
| COMP-01 | P2 | TODO | AUTH-01, HW-01 | Product/Security | Applicable privacy, transport and device standards review, retention and consent, evidence before certification claims |
| MIG-01 | P1 | TODO | DB-05, API-01, PROTO-02 | Core/QA | Java forwarding and compatibility facade, shadow replay/backfill, count/checksum/latest reconciliation, single ACK/command authority |
| PERF-01 | P1 | TODO | DB-05, PROTO-01, OPS-02 | QA/Ops | Baseline vs Java on same hardware, 1k/15s, burst/reconnect/outage, latency/RSS/disk metrics and loss accounting |
| REL-01 | P0 | TODO | SEC-01, SEC-02, SEC-03, OPS-02, PROTO-03, PROTO-04, WEB-02, MIG-01, PERF-01, COMP-01 | Coordinator/Ops | Release approval, signed artifacts/SBOM, restore, rollback, pilot acceptance and no open critical findings; no automatic production cutover |
| SCALE-01 | P2 | TODO | PERF-01, REL-01 | Core/Ops | Profile-guided gateway/worker/API split, HA and optional Redis/NATS; 10k/100k goals only after benchmarks |
| VISION-01 | P2 | TODO | REL-01 | Product/Core | Separate media service and compliant video lifecycle; signed access and retention |
| SDK-01 | P2 | TODO | API-01, PROTO-01 | Core/Product | Public SDK/docs and integration examples, license and security review |

## Next execution order
1. SEC-01 (private triage) and SEC-02 (maintainer approval/settings) first; SEC-03 may run in parallel without touching infrastructure.
2. DB-01 and OPS-01 may be developed in independent worktrees; coordinate schema and deployment contract.
3. DB-02 then DB-04; DB-03 after migration contract. QA independently verifies database privileges, durable acceptance, restart and restore.
4. Only then advance CORE-01 and PROTO-01. No hardware compatibility marketing until verified.
5. CTRL-01 contract-only work can proceed in an independent worktree alongside DB-04; implementation and production gates remain as listed. Do not interrupt the active DB task.

## Evidence policy
Record task ID, SHA, CI URL, test command/result, risk, and rollback. Do not mark DONE because code exists. Security scans are not proof of absence of vulnerabilities. Keep internal findings, hardware identifiers, network addresses and real data outside Git. Update TODO rather than creating duplicate issues.

## Coordination checkpoint
DB-01 DONE: integrated implementation 69090e0b0; exact-SHA [hosted CI #3 PASS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/45992057716) at 5a9bc6f01, plus local PostgreSQL 16 race/integration, vet/build and scoped secret scan. DB-03 is now READY. SEC-03 threat model drafted and reviewed; current advisory checks and repeatable staged guard remain outstanding. SEC-01 private triage remains open; do not disclose individual findings.

OPS-01 local test recipe verified and hosted CI 45993986791 passed. Resource limits are soft; hard quota and generic deployment profile remain open. SEC-03 DONE for V2 scope: dependency remediation and staged guard integrated in 777318f98; [hosted CI PASS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/45996265302). Independent guard checks: clean input, synthetic finding, missing scanner, scanner failure. Legacy workflows reviewed; full legacy dependency scan and release hardening remain release gates. SEC-01 and SEC-02 remain open. DB-02 is READY.

OPS-01: generic resource profile and fail-closed quota wrapper implemented. RAM-backed local PostgreSQL integration passed; strict wrapper refuses to run without a delegated user manager. Strict quota success path and staging remain unverified. DB-02 is assigned independently; no production deployment.

DB-02 accepted on ce98c9102: [hosted CI 46089418188](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46089418188) passed role-separated PostgreSQL integration, denied direct SQL/functions/role escalation, tenant isolation, single physical connection reuse with hostile caller context, revocation lock serialization, and version-one ledger upgrade. No observed SKIP. Scope: pilot database device ingestion and token-authenticated reads, not general user API authorization or production certification. DB-03 is next; DB-04 is dependency-ready but held until spatial migration review to avoid overlapping migration numbers.

DB-03 accepted on a71198713: [hosted CI 46108658966](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46108658966) passed PostGIS version/bootstrap, fresh ingest spatial projection, version-two ledger upgrade/backfill, SRID/coordinate order, metre distances, valid GiST index, missing-extension atomic rollback and existing role boundaries. No observed SKIP. Scope is disposable pilot database integration; production extension hardening, measured rewrite/WAL cost and recovery remain deployment gates. DB-04 is next; preserve migrations 0001–0003.

CTRL-01 first increment: draft config schema, proposed operations and shared synthetic fixtures in [contracts/client-control/v1](contracts/client-control/v1/README.md). Local schema and Client Python reference parity passed 16/16. OpenAPI review, Dart parity and remaining enrollment/ack/diagnostics/release contracts are pending; do not mark DONE or start production implementation.

CTRL-01 second increment: OpenAPI 3.1 review draft with nine operations and 16 additional synthetic API payload fixtures; schema/fixture/security-declaration/ref checks pass locally. Independent full-spec review, authorization semantics, and cross-repo Dart CI still required. No endpoint, migrations or deployment added.

DB-04 accepted on ef1d10648: [hosted CI 46160996854](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46160996854) passed migration-v3 replay without duplicate outbox, durable receipt and transaction rollback, concurrent dedup, deferred recovery after revocation, inbox retry/quarantine, expired lease and stale-generation fencing, worker ACL/ordering and concurrent global admission at 100,000 synthetic outstanding receipts; no observed SKIP. Scope: disposable pilot database and internal worker contract, not external delivery, actual server-crash/restore or measured production capacity. DB-05 begins with a reviewed schema transition; preserve 0001–0004 and independent CTRL-01 contract work.

CTRL-01 semantic review: exact-SHA Client PR #7 at 7bbab75 passed Android Build/Analyze and shared fixture tests. Added reference ACK and release metadata semantic tests (8/8); enrollment response-loss and rejected-patch recovery remain explicit design blockers. No production endpoint or migration.

CTRL-01 recovery increment: [recovery proposal](contracts/client-control/v1/RECOVERY.md), 4/4 synthetic snapshot precondition checks and 12/12 combined semantic checks passed locally. Explicit re-activation after lost enrollment response and approved full-snapshot forward recovery after rejected patch are review proposals. Independent review, OpenAPI envelope finalization and actual authorization/transaction/local apply tests pending. No live endpoints, migrations or deployment.

DB-05 first slice (0005) accepted on 8a184d220: [hosted CI 46211938461](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46211938461) passed nine latest-state tests covering late/tied/concurrent fixes, rollback, deferred drain, fresh and upgrade backfill, rejection above the 100,000-row pilot ceiling, worker direct-access denial and trigger/effective-privilege drift. Existing DB-04 and migration tests passed, no observed SKIP. DB-05 remains IN_PROGRESS. Next stage: stable event identity authority across history and all inbox states, then reviewed partition cutover and explicit retention/legal-hold policy. No automatic data deletion or production cutover; preserve migrations 0001–0005.

CTRL-01 Go parity increment: test-only Go validation exercises shared config fixtures and integer/revision edges. Local targeted test passed; exact-SHA hosted Go CI and independent contract/recovery review remain required. No endpoint, migration or production change.

CTRL-01 draft.2: complete RecoverySnapshot envelope and ACK status/reason consistency defined, eight extra payload cases (24/24 total) and 12/12 semantic/recovery checks passed. No recovery route added; independent review and authorized transactional/device acceptance remain pending.

CTRL-01 preference compatibility review: nine draft keys correspond to current
Client preferences. Local highest accuracy and disabled heartbeat remain outside
remote policy; preserve existing values and require explicit review for recovery.
Go fixture and draft.2 hosted CI passed. Read-only Client preview work is
separate from live apply. CTRL-01 remains IN_PROGRESS; AUTH-01/API-01 and
independent contract review gates unchanged.


CTRL-01 confirmation checkpoint: Client 2ff1ea4 adds read-only single-use review
with consent/scope/revision/local-field conflict checks, pending exact-SHA CI.
V2 CI now includes the 12 Python reference semantic/recovery tests; local checks
passed. Full schema validation and independent review are still separate gates.
No applied ACK, live API, migrations or deployment authorized.

DB-05 second slice (0006) accepted on 7f02a6e11: [hosted CI 46251178387](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46251178387) passed all ten registry tests including v5 seed, scoped identity consistency, cross-tenant isolation, deferred reservation/materialization, registry-only replay, trigger/ACL drift and observed drain-resolver-admission blocking chain. Earlier CI 46246114705 passed initial nine registry tests. No observed SKIP; the targeted lock-chain test is not proof of deadlock freedom. DB-05 remains IN_PROGRESS. Next 0007: bounded pilot transactional cutover to UTC fix-time partitions, stable registry FK and a single writable history authority. Preserve 0001–0006. No production migration, automatic retention deletion or unreviewed destructive changes.
DB-05 0007 remediation: CI 46325810969 at f8b45ad11 failed compilation (unused result, undeclared geomExists/outcome). Corrected those fixtures, synthetic token length, deferred admission/drain order, duplicate status and direct conflict checks, dynamic UTC pruning and internal FK trigger filter. Static formatting and diff checks pass; integration remains unverified. For this public repository, retain existing GitHub-hosted CI under the explicit public-repo rule in v2/AGENTS.md; do not move untrusted workloads to internal runners. Legacy RLS policy cleanup remains a review item. DB-05 stays IN_PROGRESS.

CTRL-01 checkpoint: exact-SHA Client 2ff1ea4 CI PASS; reference-only local
snapshot/receipt transaction and six fault/replay tests added in Client
91d9a4e. Applied ACK remains blocked on Android persistence and SDK verification.
Continue existing DB-05 work. Coordinator should plan AUTH-01 threat model
and negative tests in a non-overlapping worktree; respect existing task
dependencies and migration ownership. CTRL-01 remains IN_PROGRESS pending
independent review, no production change.

AUTH-01 preparation: [review plan and negative test matrix](docs/auth-01-review-plan.md)
is available for the assigned Security/Core agent. AUTH-01 remains TODO until
coordinator assignment. No schema change or identity-provider setup.
CTRL-01 Client 3c5aab2 adds read-only native configured settings verification;
actual Android atomic storage, SDK application and durable ACK remain pending.
Configured GPS values are not effective cadence. No production change.

CTRL-01 native journal checkpoint: Client a0a1ae8 adds isolated Android
SQLite pending-intent storage. Exact DDL tests passed 3/3 locally (19/19
total tool tests). Kotlin/Android runtime, local writer serialization,
actual recovery and durable applied ACK remain unverified; no live API.
DB-05 CI checkpoint at fdccb1f5c (run 46325439682): DB07 test compilation
failed on unused result and undeclared geomExists/outcome. Existing DB-05
owner should fix and re-run exact-SHA tests; check current branch/CI for
subsequent fixes before acting. Do not mark migration 0007 DONE yet or
modify production. AUTH-01 preparation remains contract-only.

DB-05 0007 CI checkpoint: exact SHA 3c742d457, hosted run 46341809463, 107 PASS lines, one FAIL (TestDB07LegacyNoAppRightsNoTriggers), zero test SKIP; DB07 13/14, runtime/worker schema and rollback regressions now pass. Go vet/build were skipped after test failure. Sole observed test blocker: positions_legacy retains three original RLS policies and adds a fourth; intended contract is one migrator-only SELECT policy. Owner supplied the source correction in 0007: remove all three inherited policies on positions_legacy and install one migrator-only SELECT policy. Static diff reviewed; fresh full CI required before acceptance. Do not relax the test, alter migrations 0001–0006, execute a production migration, or start 0008. DB-05 remains IN_PROGRESS.
DB-05 0007 remediation CI: [hosted run 46354828699](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46354828699) completed successfully at exact SHA ea0098649d15fedfb2713d66580d45389c955ac8: 108 pass, 0 fail, 0 skip; go vet and go build passed; all DB07 tests passed, including TestDB07LegacyNoAppRightsNoTriggers. Legacy RLS policy patch drops three inherited policies and creates one SELECT-only migrator policy; test expects policy count=1. Coordinator accepts migration 0007 for pilot at this exact SHA. DB-05 remains IN_PROGRESS; production restore/replay rehearsal and throughput are not verified. Next 0008: non-destructive retention policy, hold precedence, bounded dry-run and approval contract; no automatic deletion or production cutover.

 DB-05 0008 checkpoint: retention/legal-hold draft, NOT accepted. Implemented: lazy `retention_state` initialization for place/release/policy; dry-run excludes pending/quarantined inbox and pending/processing/quarantined outbox identities; deterministic distinct `seedTenantDevice` SHA-256; output column `dry_run_id`; release lock order state then hold; retention age must be positive and is capped at 3650 days (10 years) for the pilot; actor validation (NULL/empty/>256) for all four functions and reason validation (NULL/empty/>256) for place/release; `TestDB08PolicyValidationRejectsBadInputs` covers over-cap, NULL, -1 day, empty actor, 257-char actor, failure leaves policy row absent and revision unchanged, then valid policy succeeds; runtime/worker startup gates cover six RLS table…


DB-05 0008 scan-budget increment: fixed 10,000 raw-position pilot ceiling, ordered tenant/cutoff preflight with at most 10,001 rows, and bounded anti-joins; overflow fails before evidence. Added static SQL contract and 10,001-row integration fixture. Approval remains schema-only / NOT VERIFIED; no verifier, consume function, deletion, or production-scale claim. DB-05 acceptance and database execution remain outstanding.

Coordinator review: single-snapshot bounded dry-run, UTC cutoff, pending outbox fixture FK corrected, SECDEF startup checks strengthened. Candidate only; approval validation remains schema-only, no execution path. Hosted CI required.

DB-05 0008 CI remediation: exact d8fac3a6d run 46409488248 failed with SQLSTATE 42601 in the migration ACL check and a stale static assertion (46 PASS / 80 FAIL lines, no test SKIP). Corrected ACL expression, absent-state/lazy-init and hold fixture ordering, PUBLIC function ACL catalog check, and static predicate assertion. Full hosted retest required; approval eligibility remains schema-only, no execution/deletion. DB-05 remains IN_PROGRESS.

DB-05 0008 accepted for non-destructive pilot at exact SHA 0c3a548a04eb0f9202e0f8fd85c47f067007fb6b: [hosted CI run 46421151828 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46421151828), 126 PASS, 0 FAIL, 0 SKIP, DB08 18/18; formatting, module, CTRL01, vet and build checks successful. Approval eligibility remains a separate DB-09 gate; DB-05 stays IN_PROGRESS pending exact-SHA DB-09 CI/review. No execution or deletion authorization.

DB-05 DB-09 verifier candidate: migration 0009, read-only eligibility verifier, runtime startup gates, and contract/integration tests are implemented for coordinator review. NOT VERIFIED; exact-SHA hosted CI and coordinator review pending. No Go tests or database execution run here. No execution authorization, approval consumption, or deletion path. DB-05 remains IN_PROGRESS.

DB-05 pilot DONE: coordinator accepts exact c7fc47a406b89f1a2ced72b320afd24a6c52f567, [hosted CI 46435983728 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46435983728), 132 PASS lines, zero FAIL/SKIP, DB09 6/6, Go race tests, vet/build and CTRL01 checks successful. All migrations 0001–0009 are now immutable. Read-only eligibility is a point-in-time signal, not authorization or an execution path. No actual retention deletion, approved writer/API, production restore/replay rehearsal, throughput or hardware compatibility claimed; these remain future scoped gates. CORE-01 IN_PROGRESS: versioned normalized envelope, authenticated scoped identity, durable ACK and replay compatibility, synthetic validation fixtures; preserve accepted storage and historical inbox contracts.

CORE-01 adapter-only increment (historical): standalone versioned envelope in `internal/ingest` initially returned a normalized contract without HTTP, persistence, or replay integration. Adapter rejects wire identity, missing/null coordinates, unknown/non-exact fields, duplicate keys, unsupported versions and oversized payloads; identity arguments are caller-supplied and not authenticated by adapter. This increment made no storage or schema changes. The authenticated `/v2/telemetry` handler integration is tracked separately below.

CORE-01 adapter CI (historical; superseded by accepted position-only pilot below): exact 2b161263488ea0f9b69a58bb2e919648e1a2a3f8 [hosted CI 46455613100 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46455613100), 147 PASS lines, zero FAIL/SKIP; vet/build and CTRL01 checks successful. Coordinator selected explicit position-only pilot integration using existing durable token-scoped Store.Accept; no metadata silently dropped. Device time, quality and sensor persistence require later approved schema/identity/replay design.
CORE-01 endpoint increment (historical; execution and CI pending at that checkpoint): `/v2/telemetry` reuses authenticated `Handler` → `Store.Accept`; non-null metadata receives 422, accepted positions receive 202 after durable commit, and retries receive 200. Typed metadata persistence and protocol-specific metadata capabilities remain deferred; no schema churn. Synthetic HTTP/store and role-separated PostgreSQL integration coverage added.

CORE-01 endpoint coordinator review: role-separated synthetic tests assert scoped durable triad counts, exact fixture rewind and replay identity; HTTP compatibility and metadata rejection retained. Candidate for hosted CI, not final acceptance. Staging readiness must be established separately under OPS-02.

CORE-01 position-only pilot DONE: exact 48b621883d4e8cb0f17aec4f8cf2a5b4a80fed39 [hosted CI 46469941028 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46469941028), 149 PASS lines, zero FAIL/SKIP; handler parity and role-separated PostgreSQL acceptance/replay tests PASS; vet/build and CTRL01 checks PASS. No metadata persistence claim: unsupported non-null metadata rejected, typed persistence remains separate scope. PROTO-01 IN_PROGRESS: initial bounded frame primitive and tests, not a live listener or protocol codec; hosted CI required, no hardware acceptance.

PROTO-01 bounded SDK increment: introduced codec and session seams, synthetic-only
24-byte position envelope, `Store.Accept`-gated accepted/duplicate ACK results,
default-deny commands, and deterministic fragmented/coalesced, checksum, truncation,
and failed-accept fixtures. This is not a device protocol, listener, registry,
simulator, hardware validation, or completion of PROTO-01. Gofmt and `git diff --check`
passed; Go tests/build were not run under task constraints.

PROTO-01 coordinator checkpoint: exact d1d1f7ad228240096df52a6974eea615c4b935f6 [hosted CI 46478769730 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46478769730), 155 PASS lines including fuzz seeds, zero FAIL/SKIP. Reviewed next session candidate, corrected missing imports, reused canonical ingest normalization, kept synthetic codec test-only and added cancellation/immutable signed-zero fixture. Next candidate requires exact hosted CI; transport deadlines/listeners/registry/simulator remain pending.

PROTO-01 session checkpoint accepted for SDK unit scope: exact 0e49a6834e3c9e15dbb6e211d86faebe3bb519a4 [hosted CI 46540868923 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46540868923), 168 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP, vet/build and CTRL01 checks PASS. Session fixture tests establish accepted/duplicate ACK only after successful Store.Accept, invalid frame and command denial, canonical position and cancellation. No hardware or live transport acceptance. Next registry/profile allowlist, bounded transport seam and fixture simulator; PROTO-01 remains IN_PROGRESS.

PROTO-01 profile/transport increment: added value-copy profile registry with
explicit allowlist, bounded frames/deadlines/connections, durable-accept-only ACK
policy, position-only metadata capability validation, and caller-owned connection
serving with cancellation close/release. Synthetic `net.Pipe` and in-memory fixtures
cover profile fail-closed lookup, fragmentation/ACK, connection limit/cleanup and
short writes. No listeners, live protocols, model matching or hardware claims.
`gofmt` and `git diff --check` passed; Go tests/build/vet were not run by request.

PROTO-01 coordinator review: enforced profile total wire-frame read budget and ACK size in transport, bounded registry size/ID and total connection count, supplied per-frame context timeout to Store.Accept, normalized canceled write errors and added negative fixtures. CI pending. Codec is trusted to consume exactly one complete frame; no live network listener or protocol implementation.

PROTO-01 profile/transport checkpoint: exact b41fd0feb8e5147ad4b8ec484e348c4b0ea8e0bb [hosted CI 46549707903 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46549707903), 178 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP; registry and transport bounds/cancellation fixtures PASS. Final synthetic end-to-end harness candidate exercises Registry, Transport, Session, SyntheticCodec and scripted fake Store on net.Pipe, sends fragmented/concatenated frames including identical retry, verifies accepted/duplicate ACK and no success ACK on storage error. This verifies SDK ACK plumbing, not real database dedup or device compatibility. Coordinator corrected retry fixture and bounded final wait; exact hosted CI pending before PROTO-01 acceptance. No production listeners or hardware claims.

PROTO-01 SDK pilot DONE: exact 1bdb3a31015d1b148009ee2661704567b1565e17 [hosted CI 46557771277 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46557771277), 179 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP, vet/build and CTRL01 checks PASS. Synthetic in-process fixture exercises full SDK and scripted ACK outcomes, not live protocol, database or hardware certification. PROTO-02 IN_PROGRESS: explicit authenticated OsmAnd query/form position-only subset, separate versioned path, no silent loss or wire identity trust. Full legacy/Client compatibility, real DB parity and hosted CI remain gates.

PROTO-02 coordinator checkpoint: authenticated position-only OsmAnd candidate implemented, unit and role-separated PostgreSQL tests added for native-to-OsmAnd and reverse speed/fingerprint parity, durable counts, latest projection, token revocation, tenant isolation and closed disposable runtime pool (not commit fault injection). Fixed empty-value status fixture. HTTP 200 empty only after Store.Accept success; no full legacy/Client compatibility claim. Query logging redaction and TLS deployment gates documented. Exact hosted CI pending.

PROTO-02 strict authenticated position-only pilot ACCEPTED: exact 7dbdb0dc0c466ca6d936b6b9d8e17dae425a890e [hosted CI 46628967596 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46628967596), 195 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP; OsmAnd unit and role-separated PostgreSQL durable parity/isolation test PASS, vet/build/CTRL01 PASS. Keep full PROTO-02 IN_PROGRESS until mobile/legacy sender scope is reviewed; no claim of full compatibility or hardware verification. PROTO-03 independently unblocked by PROTO-01; initial GT06 bounded codec/CRC fixture only, no live listener, login authorization, metadata persistence or hardware claim. OPS01/02 staging remains a separate gate.

PROTO-03 IN_PROGRESS: exact commit `ce10550ef9b457be6c626eadec0b1a225ef8f317`; [hosted CI 46768842951 PASS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46768842951). Bounded short 0x7878 framing with CRC16/X25 and end marker; synthetic fixed vector, independent CRC check, invalid/truncated/oversized/fragmented/coalesced tests and fuzz seeds. Fail-closed rejection of unverified long 0x7979 before body allocation; max short total 260 bytes. Short-frame GPS 0x12 Codec decodes to ingest.Position and rejects no-fix. Session.Accept trusts caller-provided key; internal accepted/duplicate result occurs only after Store.Accept. Gregorian timestamp validation rejects yy>99 and invalid dates in 2000–2099. Remaining gates: login resolution/authorization, wire ACK, other packet variants, listener and hardware verification. No claim of end-to-end device compatibility.
AUTH-01 schema-independent authorization contract/scaffold: exact commit `4ab7910179fa5aa864aa45c56253c207dba86e45`; [hosted CI 46807073430 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46807073430) (282 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP; race tests, integration, vet and build PASS). Exact issuer/audience/expiry checks are conditional on injected `TokenVerifier`; current session revocation, membership, permission and credential class fail closed. No cryptographic OIDC verifier, key/JWKS policy, IdP config, migrations, schema adapter, real DB isolation or transactional membership tests. AUTH-01 remains IN_PROGRESS. Next gates: approve verifier dependency/provider/key/algorithm policy and implement/test concrete crypto verifier; coordinate DB owner before schema, real adapter/RLS/transactions; MFA, audit and negative API matrix.

OPS-01/02 artifact checkpoint: hosted V2 workflow now builds an explicit Linux amd64 CGO-disabled candidate after test/race/vet, verifies source revision and SHA256, uploads only the three allowlisted files on canonical feature-branch pushes using pinned upload-artifact v7.0.2, retention seven days. PR/fork artifacts not uploaded. This is a staging candidate, not release provenance/signature, deployment authorization or successful artifact evidence until exact CI and download verification. No private runner, secrets, infrastructure changes or live deployment. Readiness/restore and actual environment remain gates.

OPS artifact CI accepted: exact 815ea2c386446a611792844e0644a67aa043c7cb [46808058853 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46808058853), 282 PASS lines incl subtests/fuzz seeds, zero FAIL/SKIP; Linux amd64 artifact upload succeeded. Artifact id 15570320993; download/checksum evidence maintained separately. Added separate /readyz candidate, fresh bounded runtime schema/role check, one concurrent probe, generic 503 on error/cancellation/saturation, independent /healthz; unit fixtures for outage/recovery and concurrent cancellation. Exact hosted CI pending; live DB outage and staging restore remain NOT VERIFIED.

AUTH-01 cryptographic verifier candidate: pinned go-jose/v4 v4.1.9, restricted compact RS256 at+jwt profile, static trusted RSA key set only, exact issuer/audience and case-sensitive required claims, duplicate/header/type rejection, bounded NumericDate parsing, session ID and expiration/not-before/issued-at ordering. Coordinator adds RSA/key-count/identity/audience/date limits and negative fixtures. Reviewed upstream public advisory ranges (v4 fixes through v4.1.7); not a comprehensive vulnerability audit. No IdP discovery, live API, key rotation service, membership DB adapter, MFA or audit yet. Exact hosted CI pending. AUTH-01 remains IN_PROGRESS.

AUTH-01 JWT checkpoint: exact f053d4713dc55c64113f516bd0d3b4f0d08eb934 [hosted CI 46829578737 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46829578737), 358 PASS lines incl subtests/fuzz seeds, 74 JWT-related PASS lines, zero FAIL/SKIP; verifier scope accepted with synthetic keys only. DB adapter, MFA/audit, provider and API integration remain IN_PROGRESS. OPS packaging candidate: artifact-only scratch/non-root Dockerfile, explicit container network bind (default loopback unchanged), local readiness command and tests; no live image build, ingress, DB or deployment yet. Exact hosted CI pending.

OPS container-command checkpoint: exact d8193850a32d64eecafa6bd282a74654323bbd03 [hosted CI 46830207023 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46830207023), 360 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP. Added hosted-only artifact scratch image smoke (no network, DB, ports or deployment), verifies configured non-root UID, entrypoint, healthcheck, expected exit 1 without listener. New exact CI pending. Full staging remains unverified.
AUTH-01 schema-independent issuer+subject propagation checkpoint: baseline `a9026194851ecb611fe335854012c97e5a1da47`; [container CI run 46831726455 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46831726455) at exact baseline. Interfaces and `Principal` pass verified issuer+subject to session and membership; synthetic same-subject/different-issuer isolation test passes. DB-backed authorization remains gated; proposal is non-approved. MFA/audit remain HOLD. No staging or deployment claim. AUTH-01 remains IN_PROGRESS.
API-01 contract-only candidate: synthetic `GET /v2/assets` OpenAPI/fixtures; schema denies extra fields and empty `id`/`status`; recursive duplicate JSON-key checks. Focused test and independent review pass. No live routes/runtime/auth/schema/isolation proof. API-01 remains TODO; AUTH-01 dependency remains IN_PROGRESS.

API-01 contract checkpoint exact 7f983479b0787f15aafba4ac5cf98a3d59881054 [hosted CI 46870715561 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46870715561), 366 PASS lines incl subtests/fuzz seeds, zero FAIL/SKIP, actual container smoke PASS. Contract-only GET /v2/assets, no runtime API/auth/DB proof. AUTH DB schema remains pending owner review. OPS hosted artifact E2E candidate runs exact binary as non-root against disposable CI PostGIS with distinct migrator/provisioner/runtime environments, migration repeat, two synthetic tenants, durable ingest, duplicate/latest, restart persistence and revocation; no internal deployment or real data. Exact hosted CI pending; backup/restore and DB outage still open.

OPS binary E2E checkpoint: exact 1b679203a1f86743e1e560d94d977c19c7e73a72 [hosted CI 46874748160 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46874748160), 366 PASS lines incl subtests/fuzz seeds, zero FAIL/SKIP. Actual binary migration, durable ingest/isolation, restart/revoke and container smoke PASS. Added hosted-only logical backup/restore candidate using separate disposable DB, role/ledger/readiness and second-tenant data/dedup plus revoked credential preservation; no uploaded dump, no real data. Exact new CI pending; production recovery capacity and actual staging remain NOT VERIFIED.

OPS recovery checkpoint: exact 0a94b04c66a380726b52b1c7b6e92aa5bcf0489a [hosted CI 46896426692 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46896426692), 366 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP, binary E2E, container smoke and isolated logical backup/restore PASS. pg_dump/pg_restore 16.16; elapsed backup 0.164s, DB creation/restore 0.629s, application verification 0.275s, synthetic only. Supersedes failure 46879187459. New hosted-only DB-stall/resume candidate guards exact service container ID/image/port, pauses only disposable service, liveness 200/readiness and duplicate ingest 503, resumes and checks same process/duplicate recovery. Exact CI pending. No real staging, crash/network outage or production RPO/RTO claim.

OPS stall/resume acceptance: exact ec00263ebfa0f83973d12dcf6d86a9fdc5e0e410 [hosted CI 46904539929 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46904539929), 366 PASS lines incl subtests/fuzz seeds, zero FAIL/SKIP. BINARY_DB_STALL_PASS, BINARY_DB_RESUME_PASS, HOSTED_ARTIFACT_BACKUP_RESTORE_PASS and actual container smoke PASS. Backup 0.164s, restore + DB creation 0.648s, app verification 0.279s synthetic. Verified artifact 15617136734; private checksum evidence recorded. Scope is disposable PG pause/resume with already committed duplicate; no crash/new-write loss guarantee, production RPO/RTO or real container-to-DB deployment. OPS-01/02 remain open; next P0 authorized isolated staging and operational gates. AUTH-01 remains under independent design review; no migration 0010 or live management API yet.

OPS container runtime candidate: static AUTH design docs independently reviewed (not migration approval). Hosted-only CI now exercises exact scratch API image on the disposable job PostGIS bridge, non-root/read-only/cap-drop/no-new-privileges/resource limits, ephemeral loopback-only test port, runtime role only, readiness command, synthetic enrollment/durable ingest/dedup/latest and unauthenticated denial. No production connection or real staging; TLS disabled only for existing disposable CI DB. Exact hosted CI pending. AUTH trust boundary remains gated; DB-validated signed context design review next, no schema edits.
