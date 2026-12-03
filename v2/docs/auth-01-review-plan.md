# AUTH-01 review plan — contract-only handoff

AUTH-01 is IN_PROGRESS; DB-02 and SEC-03 are DONE according to TODO. This is a
bounded design review of `auth-01-db-design-proposal.md`, not implementation
authorization. No migration, DB execution/access, identity-provider setup, or
authentication-success claim is authorized.

## Required DB-owner decisions

Resolve each proposal question with a written decision and evidence before
implementation:

- Confirm candidate migration `0010` is next in sequence; verify immutable
  `0001`–`0009`, current ledger filename/version/SHA-256 checksum rules,
  contiguous-version fail-closed behavior, fresh install and `0009` upgrade,
  application compatibility, backup/restore, lock impact, and rollback/recovery.
- Confirm exact identity uniqueness is `(issuer, subject)`; neither subject nor email alone identifies principal. Same identity may have memberships in multiple tenants; sessions remain tenant-bound. Reusing one session across tenants is denied; moving tenant-A session to B is forbidden, while distinct internal sessions in A and B may share external `(issuer, subject, sid)`. Provider contract must decide `sid` scope; never assume provider-global SID uniqueness. Candidate external uniqueness is `(tenant_id, issuer, subject, sid)`.
- Require ZalGPS-generated internal session UUID, immutable tenant binding, nonempty issuer/subject/sid, expiry after creation, identity/tenant membership FK, one permission (`device.read`) per identity/tenant as deliberate v1 ceiling, and active membership. Require DB-owner decision on membership revoke/delete lifecycle; RESTRICT is safe candidate for session FK, not approved decision. Do not invent provider length or canonicalization rules.
- Current V2 `Authorizer` verifies JWT before DB stores and passes issuer,
  subject, and sid to session interface; DB adapters do not exist. Require
  exact verified tuple-to-persisted-session binding plus tenant match. Session
  UUID alone is never authority. Require exact device lookup by
  `(tenant_id, device_id)` and `devices.revoked=false`.
- Confirm revocation is one-way (`revoked_at`: NULL→timestamp only), with no resurrection. Revoke exact `(tenant_id, session_uuid)` under shared session-row lock protocol. Issuance and capability consumption lock same session row and recheck revocation/expiry after lock; expiry while waiting denies. Capability binds internal UUID plus tenant and rechecks session state on every use. Revocation cannot retract disclosure completed before revocation.
- Require fixed session-then-membership row lock order for scoped mutations; after both locks use `clock_timestamp()` and recheck expiry/revocation, membership status, and permission. Expired session denies with no mutation and no success audit. Address concurrent revocation, membership changes, and deadlock behavior.
- OIDC logout event identified by `sid` must not guess tenant or fan out across matching sessions. Require provider contract evidence for `sid` scope and logout-event routing before live OIDC; absent contract, do not act on `sid` alone.
- Confirm mutation and success-audit event commit atomically or roll back
  together; audit failure must prevent mutation commit. Define minimal safe
  audit fields, with no bearer token, credential, GPS, or sensitive payload.
 - Review existing effective DB-02 grants, not hypothetical least privilege: `0002` grants `USAGE, CREATE` on schema to `zalgps_functions`, table privileges, and broad RLS policies; `0004`/`0005` add broad grants/policies. DBA must choose existing owner or new dedicated function-owner role and review effective grants/membership before any least-privilege claim. Preserve all `0001`–`0009` behavior; migration cannot weaken it. Management LOGIN gets schema USAGE and only reviewed function EXECUTE, never direct app-table rights; revoke PUBLIC execution for new function. Do not copy broad policies.
- Require function `VOLATILE`, `clock_timestamp()` expiry check, and one
  generic deny result without reason/existence leakage.
- Resolve trusted-context threat before any RLS safety claim. Caller GUC or
  passed claims are forgeable by arbitrary SQL under same app role. DB owner
  must choose among DB-validated signed context (key/lifecycle cost),
  per-tenant credentials (operational cost), or explicit app-server trust
  (no arbitrary-SQL-compromise guarantee). Until chosen, RLS remains blocked.
- Approve only `device.read` permission. Caller tenant headers/claims/UI state
  alone never grant scope.
- **MFA: HOLD.** Product/security policy owner must decide action coverage,
  evidence, freshness, and recovery; do not invent policy.
- **Audit retention/access: HOLD.** Policy owner must decide retention,
  deletion, query/export permissions, and tenant/operator boundaries; do not
  invent duration or access roles.

## Gate 1: pre-implementation design PASS

DB owner must resolve proposal questions first with written decisions and
specific evidence. An independent Core DB reviewer then records PASS against
those decisions and the static proposal/evidence. This is a read-only design
review; it does not require PostgreSQL tests that depend on migration `0010`,
which is not implemented. Gate 1 authorizes only proceeding to separately
approved implementation planning. It does not authorize migration
implementation or execution, DB access, or an auth-success claim.

MFA remains HOLD. Audit retention/access remains HOLD; neither may be inferred
from this review or treated as approved.

## Gate 2: post-authorization implementation acceptance

Only after explicit implementation authorization, validate the implemented
migration and behavior with isolated synthetic PostgreSQL tests using actual
separated roles. Acceptance must cover migration and rollback, ledger integrity,
RLS and grants, lock-expiry rechecks, and atomic mutation/audit behavior. Use
the negative cases below as implementation acceptance criteria; they are not
preconditions for Gate 1. No implementation or test authorization is granted
by this plan.

## Gate 2 negative acceptance checklist

These cases apply only after explicit implementation authorization; none are
Gate 1 preconditions. Use synthetic identities and tenants in isolated
disposable PostgreSQL. Each case must deny/fail closed without cross-tenant
disclosure or unintended state change:

| Case | Required outcome |
| --- | --- |
| Migration number conflict; missing, unknown, noncontiguous, or checksum-mismatched ledger entry | Reject; no repair or ledger edit |
 | Same subject/email with distinct issuers, or same issuer/subject across tenants | Resolve only exact identity pair; identity can have tenant memberships; sessions remain tenant scoped |
 | Nonempty issuer/subject/sid, expiry-after-creation, wrong identity/tenant membership FK, tenant-bound uniqueness violations | Reject invalid rows |
 | Duplicate `(tenant_id, issuer, subject, sid)` session tuple | Reject duplicate within tenant |
 | Same `(issuer, subject, sid)` across different tenants | Provider-contract decision; do not assume global sid uniqueness; distinct session allowed only with explicit active membership and product approval |
 | Valid JWT with mismatched persisted issuer, subject, sid, or tenant; UUID-only session match; reuse of one session tuple across tenants | Deny |
| Inactive membership or permission other than `device.read` | Deny |
| Wrong composite `(tenant_id, device_id)`, missing device, or `devices.revoked=true` | Deny generically |
| Any session, membership, device, or context denial variant | Same generic denial; no reason or existence leakage |
| Missing, caller-forged GUC/passed claims, or membership-mismatched tenant scope | Deny; arbitrary SQL under app login must not be claimed protected until context design resolves |
| Function volatility not `VOLATILE`, or expiry not checked with `clock_timestamp()` | Acceptance fails |
| Cross-tenant direct SQL under actual application roles, pooled-context reuse | Test only against selected trust model; RLS is not approved safe while caller context is forgeable |
| Installation credential used as human/session credential, or telemetry credential used for admin | Deny |
| Revoked installation credential or withdrawn consent during concurrent operations | Deny and serialize against concurrent operations |
| Recovery activation after enrollment response loss/full snapshot | Approved recovery only; do not revive old credential; replay is idempotent |
| Reused cache/pool context across tenant or stale authorization | Reset tenant/context; isolate stale authorization |
| Websocket subscribe/reconnect/replay after scope change or revoke | Deny/close; no cross-tenant events |
| Cross-tenant export/query, including audit export | No leakage; audit export remains HOLD pending policy |

## Dependencies

Schema-only tests do not establish authentication success. API-01 depends on
AUTH-01 and CORE-01; CTRL-02 also requires CTRL-01. Respect existing ownership
and do not start a second identity system.

## Source-only transaction boundary candidate (2026-12-03)

Independent handoff review requires an isolated adapter role/process, not direct consume access for management or telemetry runtime. Buffer the complete result and release it only after commit success; discard on failure or ambiguous commit. Rollback retry is not equivalent to retracting disclosed data. The Go `ReadCapability` contract and fake tests are a narrow source candidate only. They do not implement issuance, real consume SQL, RLS, session/device scope or replay guarantees. The exact grants, locks, expiry/revocation, digest and resource/cleanup policy require independent DB design review before migration. No production API wiring. Local focused test timed out; hosted CI pending.

Exact source boundary CI 47103758959 at 9839137fd passed with 417 PASS lines (zero FAIL/SKIP). Review follow-up candidate defensively rolls back a nonnil transaction returned together with a begin error; no data is returned. This is not a real adapter transaction/replay proof. Independent DB design requires isolated issuer and adapter roles, no direct consume privilege for management/runtime, exact lock order session -> membership -> capability -> device and post-lock expiry/revocation recheck. Candidate TTL <=30s and <=session expiry. Still design only; no migration approved.
