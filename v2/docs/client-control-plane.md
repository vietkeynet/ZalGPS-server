# ADR: unified ZalGPS client management and dashboard

Decision approved by the product owner on 2026-11-28. Scope: architecture and delivery plan, not production authorization. Implement within the existing Go V2 modular monolith and Next.js dashboard. No separate management product, duplicate long-lived API, or additional dashboard repository.

## Repository ownership

| Area | Authoritative owner |
| --- | --- |
| User/tenant identity, RBAC, device/asset/assignment registry, provisioning, configuration API and revisions, release catalog, diagnostics, management web UI | [ZalGPS-server](https://github.com/vietkeynet/ZalGPS-server), v2/ |
| Android/iOS tracking client, local configuration/consent, GPS queue, adaptive tracking, APK verification and normal installer | [traccar-client](https://github.com/minhtuancn/traccar-client) and its pinned SDK |
| Existing Java/Traccar tracking and current Python/SQLite provisioning | Compatibility/reference only; maintain existing service until migration acceptance |
| Manager/PWA/partner portal | Consume the same versioned V2 management API and tenant authorization |

The Client's P0/P1/P2/P3 labels describe its own field acceptance, APK updates, remote config and reliability work. They are not V2 server backlog priorities. Client PR #7 is a development reference, not a merged or production feature. The isolated Python policy/store and Dart policy are test references, not the authoritative production backend. Both repositories must agree on contract version and shared synthetic fixtures before integration. Track exact source SHAs and verification evidence.

## Product surface

Extend WEB-01/WEB-02, not a new dashboard: device and assignment inventory, one-time activation and existing-ID linking, configuration profiles and revision status, signed release catalog and rollout eligibility, diagnostics (app build, battery/profile, pending counts and last sync), access audit and scoped customer/dealer views. The existing fleet map, history, alerts and reports remain part of the same navigation. Start with mock API and accessible responsive UI; no real fleet data in development. Next.js is the presentation layer; no direct database access from the browser.

## Proposed contracts (not implemented)

First review draft: [configuration schema and shared fixtures](../contracts/client-control/v1/README.md). CTRL-01 remains in progress.

CTRL-01 owns a versioned OpenAPI/JSON Schema contract, error vocabulary, mock fixtures and compatibility matrix. Names below are proposed and must be reviewed against API-01 rather than implemented as a second API namespace.

- Operator endpoints under the V2 management API: issue one-time enrollment/link request, revoke installation credential, create versioned configuration, assign approved profile, inspect revision/ack, manage release metadata, read scoped diagnostics and audit. Authenticate through AUTH-01; enforce separate tenant/device permissions per operation. Public IDs and device model are never credentials.
- Client endpoints: consent-bound enrollment/link, configuration pull with current revision, idempotent acknowledgement, bounded diagnostics upload and read-only release metadata. Use independent per-installation credential (random, scoped, hashed server-side, secure local storage, revocable/rotatable); never reuse a telemetry credential or administrator session. Derive scope from authentication rather than client-supplied tenant/device ID. Only explicitly authorized installation can read its own config.
- Config payload: schema 1, positive monotonically increasing revision, allowlisted typed settings; compatible initial names are interval, distance, heartbeat, accuracy, adaptive_tracking, sync_mode, sync_batch_size, sync_batch_interval, heartbeat_max_age. Align exact units/ranges with reviewed Client policy; prohibit unbounded polling. Define ordered patch versus complete snapshot semantics explicitly, offline handling, atomic apply, last-known-good rollback as a newer revision, idempotent acknowledgements, conflict/replay handling, and visible user control. A rollback never silently lowers the revision.
- Never remotely change device identity, ingestion URL, credentials, tracking start/stop, permissions, notification visibility or OS safeguards. Consent withdrawal and explicit Stop remain authoritative on the device. Configuration is opt-in and must not cause tracking to restart. No hidden tracking, silent APK installs, automatic privilege grants or covert diagnostics.
- Release catalog: official published signed artifacts only; schema, version, Android versionCode, app ID, expected certificate fingerprint, exact SHA-256/size, approved source, channel and release notes. The client independently verifies downloaded bytes, package, signer, version and uses normal Android confirmation. No signing keys or credentials in the catalog. Draft or unverified candidate never offered as a public update. Preserve existing update compatibility and support offline/manual update.
- Diagnostics: bounded, opt-in operational metrics, timestamp and stale indicator, no raw GPS traces, identifiers beyond the authenticated scope, secrets or unnecessary personal data. Separate retention and consent from location data. Do not infer a healthy state from stale/missing records.

## Data ownership and migration

Use PostgreSQL and existing V2 migration ledger, RLS/least privilege and tenant/device/assignment boundaries. Proposed logical entities: ClientInstallation, Consent, ActivationRequest, ConfigProfile, ConfigRevision, ConfigAssignment, ConfigAck, ReleaseArtifact, DiagnosticSnapshot and Audit. Confirm schema with DB/API owners before assigning migration numbers. Keep configuration, release and diagnostic transactions off the GPS ACK critical path; tracking remains operational using last-known-good local settings when management is unavailable. No new microservice or external dependency without measured need.

1. Continue legacy operation unchanged. Python/SQLite prototype remains an isolated compatibility reference.
2. Review contracts and mock fixtures now in a dedicated worktree, without interrupting DB-04 or changing production.
3. Implement Go management APIs only after AUTH-01/API-01 and DB security prerequisites. Build dashboard mock-first, then bind authorized APIs. Test synthetic data in isolated staging.
4. Migrate explicitly approved installations using a compatibility adapter; preserve identifiers/history and avoid duplicate registrations. Validate parity, audit, backups, restore, revoke and rollback. Keep old routing until authorized cutover, with one configuration authority per installation. Do not run competing remote-config writers.
5. Release only after scoped CI, independent security review and real authorized device tests, then explicit deployment approval. No changes to existing production merely because this ADR is approved.

## Agent task ownership and acceptance

See TODO CTRL-01 through CTRL-05. Contract work can overlap current DB development in a separate worktree; do not bypass existing security/DB gates. Every task records baseline/result SHA, contract version, test evidence, risks and rollback in handoff. Security tests must include wrong tenant, wrong installation, revoked/expired credential, forbidden field, stale revision, malformed and oversized payload, unauthorized operator, and consent withdrawal. Client tests include network loss, interrupted/retried delivery, identity and queue preservation, explicit Stop, visible notifications and normal APK installation. No device compatibility or battery guarantees without physical evidence.

Public docs contain only generic architecture, synthetic fixtures and approved public repository links. Keep infrastructure addresses, deployment credentials, device identifiers and actual GPS/history in private authorized coordination channels.
