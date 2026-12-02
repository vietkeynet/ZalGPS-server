# ZalGPS V2 — master product and engineering roadmap

Planning baseline: 2026-11-27. Go modular monolith, native binary and PostgreSQL/PostGIS. Java remains the reference and fallback until protocol/API parity and migration gates pass. Rust is optional only with measured need. The TODO is the execution queue; milestones below define the product boundary and exit gates. No calendar estimates or capacity promises until measured.

## Product strategy
One platform, separate Device, Asset, time-bound Assignment, Tenant, User/Membership, Dealer, SIM and Subscription. Shared data and authorization; separate user surfaces. Initial customers: owners of vehicles/assets and small fleets, then logistics, construction, cold chain, organizations and device resellers. Self-host/community, SaaS personal/fleet, white-label and enterprise on-prem/API. OEM provisioning and recurring service are separate from tracking credentials. Commercial implementations, real customer records and private infrastructure remain private. Review Apache-2.0 notices and any third-party app/codec licenses; no relicense assumptions.

| Milestone | Scope | Exit gate | Status |
|---|---|---|---|
| M0 | Legacy audit, Go pilot, planning and public repo safety | baseline CI, threat model, security controls verified | IN_PROGRESS |
| M1 | Production-grade data foundation: versioned migrations, DB roles/RLS, PostGIS, durable inbox/outbox, retention, backup | isolation, crash/retry/restore and migrations proven | IN_PROGRESS |
| M2 | Protocol SDK and simulator; native HTTP, OsmAnd, GT06, Teltonika | differential fixtures, ACK/framing/fuzz and real hardware pilot | IN_PROGRESS |
| M3 | Management API and identity | OpenAPI, OIDC, RBAC, tenant/asset/device assignment, audit | IN_PROGRESS |
| M4 | Fleet web MVP | realtime map, history, geofence, alerts, reports, accessibility, E2E | TODO |
| M5 | Mobile and desktop | Manager, consent-based Client, offline sync, PWA; desktop agent only if needed | TODO |
| M6 | Hardware lifecycle and dealer portal | inventory, one-time claim, SIM/APN, bench test, warranty, white-label | TODO |
| M7 | Fleet/enterprise operations | drivers, jobs, trips, fuel, maintenance, ERP/TMS/WMS integrations, tenancy | TODO |
| M8 | Migration, pilot operations and release | shadow comparison, rollback, signed releases, SLO, restore, approvals | IN_PROGRESS |
| M9 | Scale and extension | profile-driven split gateway/worker/API, optional messaging, SDK marketplace, video separate | TODO |

## Product acceptance by surface
| Surface | MVP | Later |
|---|---|---|
| Core | authenticated ingest, latest/history, events, geofence, audit | scalable workers, optional message bus |
| Fleet | map, vehicle list, trips/stops, reports, alert rules | dispatch, route/ETA, driver score, fuel, maintenance |
| Assets | device assignment, battery/last seen, geofence | sensor rules, container and cold chain |
| Manager | authorized map, alerts, history | fleet actions, reports, delegated roles |
| Client | explicit opt-in location, visible tracking, stop/pause, encrypted local queue | battery profiles, remote config with consent |
| Desktop | PWA management | opt-in agent, GNSS source/accuracy |
| Partner | dealer/customer hierarchy, stock, activation, entitlement | white-label, billing, RMA and renewals |
| Configurator | verified model profiles, USB/vendor API where authorized, QR claim | batch provisioning and signed updates |
| Enterprise | on-prem deployment and API | OIDC/SSO, ERP/TMS/WMS, SLA and custom policies |
| Vision | out of MVP | separate media pipeline, consent, signed URLs, retention |

## Unified client management
Product-owner-approved direction: extend the existing V2 Go management API and Next.js dashboard with provisioning/link, configuration profiles and revisions, signed APK release catalog and opt-in diagnostics. The mobile Client retains local consent, validation, queue, tracking and OS installation confirmation. See [Client control-plane ADR](docs/client-control-plane.md) and CTRL tasks. No duplicate dashboard, no separate long-lived Python API, no production cutover before existing gates. Contract and mock work may run independently while DB-04 is active.

## Priorities and dependencies
M0 security gates -> M1 DB/identity/durability -> M2 codecs and simulator; M3 management API may overlap only after shared schema/identity contracts freeze. Web/mobile consume the versioned API, not tables. Dealer/billing depends on authorization and device lifecycle; no feature flag may grant cross-tenant data. M8 begins with synthetic staging after M1 and expands to real pilot only after M2–M4 gates. Production requires explicit approval. M9 scales only after profiling. Market/legal requirements are validated for actual device and jurisdiction before sale; compatibility is not certification.

## Current execution checkpoint — 2026-12-02

M1: DB-01–05 pilot scopes accepted, migrations 0001–0009 immutable; native binary E2E succeeded on disposable PostgreSQL. Synthetic logical backup/restore now passes with PostgreSQL 16 client tools; operational recovery and staging remain open. M2: protocol SDK, native telemetry and strict OsmAnd subset accepted; GT06 synthetic decoder only, Teltonika source/framing validation pending. M3: bounded RS256 JWT verifier and issuer+subject contract tested; migration 0010 proposal is not approved, independent DB design review has unresolved findings, MFA and audit policy remain HOLD. Assets OpenAPI contract is tested, runtime Management API remains gated. M4: contract/mock UI work may proceed without a live API, but no live user access before AUTH/API acceptance. M8: hosted artifact and restricted container smoke verified; synthetic backup/restore accepted; hosted DB-stall/resume test accepted, actual network outage/crash, resource isolation, staging TLS/network, operational recovery and release gates remain open. Prefer artifact-based container staging on existing approved infrastructure, not source builds on a shared host. No capacity guarantee or production cutover.

Current exact evidence: [binary E2E success 46874748160](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46874748160), [restore success 46896426692](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46896426692), [DB stall/resume success 46904539929](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46904539929). TODO is authoritative for task status; [acceptance](docs/acceptance.md) and [handoff](docs/handoff.md) summarize the remaining gates.

## Non-goals for MVP
No all-model compatibility claim, no remote immobilization, no surveillance without consent, no video ingest in core, no Kubernetes requirement, no AI in critical ACK path, no production cutover or private topology in public repo.
