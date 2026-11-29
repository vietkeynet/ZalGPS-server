# Client control-plane contract v1 — review draft

CTRL-01, contract-only. This directory is not a running API, migration, or deployment. Align with API-01 and AUTH-01 before implementing. Owner: Go V2. Consumer: Flutter Client and existing Next.js dashboard. [ADR](../../../docs/client-control-plane.md).

## Configuration revision

The draft JSON Schema and synthetic cases align with the Client's Python and Dart validators at the referenced development branch. Integers must be exact JSON integers (no bool or floating-point representation). Revision is scoped to an authorized installation, strictly increases and is bounded by JavaScript safe integer. A patch must be nonempty and may only change the nine listed settings. Units: interval/heartbeat/batch interval/heartbeat max age seconds, distance metres, batch size count. The bounds are initial policy, not validated device performance promises.

| Proposed operation | Semantics |
| --- | --- |
| GET /v2/client/config?afterRevision=N | Device credential only; next ordered patch, HTTP 200, or 204 no change. Never skip pending partial patches. No caller-supplied tenant/device ID. |
| POST /v2/client/config/ack | Device credential only; idempotent status for a delivered revision, applied/rejected/deferred; no raw settings, secrets or GPS in errors. |
| POST /v2/management/config-revisions | Authorized operator only; tenant and installation assignment validated by server. Requires expected revision for conflict handling. |
| GET /v2/management/config-status | Authorized operator only; scoped desired/applied status, timestamp, stale/unknown shown distinctly. |

Proposed paths are not frozen. Credential, enrollment, authorization, acknowledgement, release and diagnostics contracts remain subject to review. The review draft now includes OpenAPI JSON, enrollment, ACK, diagnostics, release and operator payloads with synthetic fixtures. These are proposed contracts, not implemented endpoints. Local consent and Stop always win. Rollback is a new forward revision; retain last-known-good config and do not silently restart tracking. No automatic apply until the client can prove atomicity and preservation of identity/queue. The API must impose request size/rate limits and no-store caching. Use synthetic data only.

Run locally from v2 with Python 3 and jsonschema already installed: python3 contracts/client-control/v1/verify.py . The checker verifies schema plus revision monotonicity and exact integer representation. It is not authorization, integration, or security acceptance.

## Review checkpoint

The OpenAPI 3.1 draft defines nine operations with distinct operator/installation authentication, and a one-time-code enrollment operation. Semantic gates remain: verify activation and tenant scope atomically; compare exact APK URL version and asset digest against the published release; enforce ACK state/revision and consent at runtime; cap request bodies/rates and diagnostic retention. Schema cannot prove these rules. The local checker validates payload schemas, references, auth declarations and synthetic fixtures; it is not a full OpenAPI specification validator. Independent API/security review and Dart parity remain required.

## Semantic review decisions (reference only)

- Enrollment retry: the server must not persist a plaintext installation credential, derive it from a public device ID, or return a prior credential merely from knowledge of installation ID. The initial draft's retry semantics require an explicit design review (e.g. client-generated high-entropy proof/credential with a hash-only atomic claim, or authenticated rotation after response loss). Until approved, a lost successful response is a recovery condition, not permission to disclose credentials. Activation code remains short-lived, single-use, scoped and hashed; consent withdrawal/revocation is checked before every management operation.
- ACK: allow only the next actually delivered revision for the authenticated installation. Applied advances the applied cursor only after the local commit. Deferred may retry; rejected remains unapplied and blocks the ordered stream until explicit reviewed recovery. Identical retries are idempotent but still require valid scope and consent. Never skip a rejected partial patch. Rollback/recovery snapshot protocol must be specified before production.
- Release: match the exact version in tag, filename and URL, published non-draft asset digest/size and newer Android build. A schema pattern alone cannot guarantee equality. Validate the full payload schema and signing identity separately; Android independently verifies the archive and requires user confirmation.
- Diagnostics: consent scope and retention are separate from GPS. Unknown/stale status is not healthy. No location or raw logs in diagnostic payloads.

Run `python3 -m unittest -v test_semantics` in this directory. The reference transition tests are not runtime authentication, database transaction or installation tests. CTRL-01 stays in progress pending independent review, enrollment recovery and rejected-patch recovery design.

Recovery proposal: [RECOVERY.md](RECOVERY.md) describes fail-closed explicit
re-activation after lost enrollment response and approved full-snapshot recovery
after rejected patches. Four synthetic snapshot precondition tests pass.
Independent review and OpenAPI envelope finalization remain pending.

Go reference fixture tests: `go test ./contracts/client-control/v1` from v2. The test-only implementation uses json.Number and validates exact integer representation, bounds, revision and shared policy fixtures. This is parity evidence, not a production validator or authorization implementation.

Draft.2: the review-only RecoverySnapshot schema requires all nine settings
and both expected revision cursors. No route is added until the recovery
transaction and client-approval semantics are approved. ACK schema now enforces
consistent status/reason. Cross-field revision ordering, authorization,
transactional state and approval remain runtime gates, not schema guarantees.

## Client preference compatibility review

Reviewed Flutter Preferences and enhanced bridge in Client at caf63fd. All
nine contract keys map to local settings; distance is metres, interval,
heartbeat, sync_batch_interval and heartbeat_max_age seconds; batch size count.
The local app also supports highest accuracy and disabled heartbeat (0), which
are intentionally excluded from the draft remote allowlist. Never coerce these
existing values merely on enrollment, fetch or preview. A full recovery
snapshot involving out-of-policy local values needs explicit user review.
A partial patch must not touch any omitted field. A read-only preview is not
consent or an applied ACK. Implement conflict recheck and atomic persistence
before exposing apply, and preserve identity, ingestion URL, queue, permissions
and explicit Stop. This is a source compatibility review, not physical-device
validation. Do not expand the allowlist without shared policy review.


## Confirmation preconditions and CI

Client review implementation at [2ff1ea4](https://github.com/minhtuancn/traccar-client/commit/2ff1ea4)
is pure, in-memory and read-only. Its one-use review captures the base revision,
an application-local scope generation and all requested preference values,
including fields initially unchanged. On confirmation, a decline, withdrawn
consent, changed scope/revision or conflicting requested local value invalidates
the review. The preview cannot be reused. The scope generation must change on
identity, assignment and consent lifecycle changes; it is not an authentication
credential. Review success is not an applied ACK. Future persistence must repeat
preconditions transactionally and ACK only after durable local commit.
Unrelated local preferences and tracking state remain untouched.
The hosted V2 workflow now runs the 12 standard-library Python semantic/recovery
reference tests in addition to Go tests. Full JSON Schema validation remains a
separate local check requiring jsonschema; no new runtime dependency is added.
Independent review, actual authorization and storage integration remain pending.

## Delivery sequencing checkpoint

Client 2ff1ea4 passed exact-SHA Android Build and Analyze. Client reference
transaction tests at 91d9a4e demonstrate synthetic SQLite atomic snapshot and
receipt, rollback, reopen, stale review rejection, revocation and replay
protection. A local snapshot receipt is not an applied ACK; actual Android
persistence and SDK application remain unimplemented. Do not treat these
reference tests as end-to-end acceptance.

Recommended coordinator sequence: continue DB-05 partitioned history work with
its existing owner; prepare AUTH-01 identity/RBAC threat model and negative
test plan in a separate contract-only worktree if assigned, without overlapping
migration numbers or modifying the active DB task. CORE-01 and AUTH-01 are
required before API-01; CTRL-02 remains gated by CTRL-01, AUTH-01 and API-01.
CTRL-03 extends WEB-01 with synthetic mock screens only when its dependencies
are satisfied. No separate dashboard or duplicate backend. Profile presets,
health status, release channels and dealer features are product proposals,
not accepted implementations. Preserve explicit device-user control, and
validate performance and battery measurements before recommending defaults.

Client readback checkpoint: 3c5aab2 reads nine configured base settings
from the pinned SDK through a read-only bridge. It does not apply configuration
or prove actual GPS cadence. The Client [apply gate](https://github.com/minhtuancn/traccar-client/blob/feat/parallel-p1-p3/docs/CONFIG_APPLY_GATE.md)
defines future single-writer intent, local approval, conflict checks, verified
SDK state and recovery-required outcomes. No applied ACK until durable verified
success; actual Android persistence and recovery remain unimplemented.
