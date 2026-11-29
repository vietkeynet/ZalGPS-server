# CTRL-01 recovery protocol — review proposal

Contract-only; no live routes, credentials, migrations, registration or deployment.

## Enrollment response lost after commit

Use fail-closed recovery, not bearer credential re-disclosure. Atomically reserve
the scoped tenant/device/installation, consume the expiring activation code and
store only a hash of the credential. The initial successful response returns
the credential once over TLS; the client stores it in protected platform
storage before treating enrollment as complete.

A consumed code cannot retrieve the original credential. If delivery fails,
show recovery-required locally; never create a duplicate device, accept a public
identifier as proof, or disclose registration details to an unauthenticated caller.
A separately authorized operator inspects the existing scoped registration and
issues an explicit replacement/link activation bound to that same installation
and device. Claim atomically revokes the old config credential and binds a fresh
one after explicit device-user consent. No rename/create of the GPS device,
change to ingestion credential, history, queue, assignment or tracking state.
A failed transaction leaves prior state intact. Reject expiry, wrong tenant,
wrong installation, missing consent, revoked operator and competing claims.
Audit operator, reason, scope and outcome without secrets or location data.
AUTH-01/API-01 must approve issuance, rate limits and transaction design.
No unauthenticated recovery endpoint.

## Rejected ordered configuration patch

Rejection blocks ordered delivery; do not advance applied revision or skip a
partial patch. Preserve last-known-good local settings and the user's right to
decline management. Recovery is an explicitly approved full snapshot with all
nine allowlisted settings and the same type/range constraints, not another
partial patch. Allocate a fresh revision greater than every issued revision.
Require expected applied revision and expected rejected revision, checked
transactionally against authenticated installation and current consent.
Retain immutable history; superseded pending patches cannot be applied after
recovery delivery. Never roll the revision counter back.

Device validates matching applied/rejected state, all settings and explicit
approval. Apply atomically or keep known-good config; do not alter identity,
URL, credentials, permissions, notification, queue or start/stop state.
ACK only after durable commit; identical retry is idempotent. Offline keeps
old settings until recovery can be approved/applied; if ACK delivery fails,
retry ACK without repeating the local apply. Reject stale/future snapshots,
unexpected revisions, forbidden fields and missing consent.

## Acceptance before live implementation

Review OpenAPI recovery envelopes with Go and Dart owners. Test real scoped DB
roles, lost response before/after commit, concurrent claims, revoke/read races,
rollback, stale snapshot preconditions, offline ACK retry, replay, consent
withdrawal, atomic apply and identity/queue/Stop preservation. Synthetic
precondition checks do not prove runtime authentication or recovery.
