# AUTH-01 database design proposal — DB-owner review

**NON-APPROVED — NOT FOR EXECUTION.** Design discussion only. No migration, schema, role, workflow, deployment, or authentication implementation is authorized by this document. Candidate migration number only: `0010`; DB owner must confirm numbering and scope before any implementation. No product policy is decided here.

## Compatibility and migration ledger

If approved and implemented, `0010` must be additive and transactional, preserve immutable migrations `0001`–`0009`, and use the existing migration ledger filename/version/SHA-256 checksum and contiguous-version validation. Existing databases must fail closed on missing, unknown, noncontiguous, or checksum-mismatched ledger entries; no manual ledger edits or automatic repair. Review fresh-install and `0009` upgrade behavior, application compatibility, backup/restore, lock impact, and exact rollback/recovery plan before execution. After successful application, rollback means a ledger-compatible binary or a rehearsed restore/recovery plan, not destructive downgrade.

## Identity and data model candidates

- Bind verified identity by the exact pair `(issuer, subject)`; neither subject nor email alone is globally unique. Treat issuer/subject as identity-provider identifiers, not authorization grants. Validate issuer, audience, signature, and validity at the application trust boundary; obtain no privilege from caller-supplied tenant, UI state, or unverified claims.
- Candidate tenant-scoped tables: human sessions (identity binding, expiry/revocation and minimal lifecycle metadata), tenant memberships (identity-to-tenant status and permission assignment), and append-only audit events (tenant, actor binding, action, outcome, timestamp, and minimal target reference). Use keys and foreign keys that preserve tenant scope. Do not persist bearer tokens or secrets; do not put GPS/location or raw credentials in audit events.
- Exact columns, uniqueness, session representation, permission vocabulary, audit payload, and deletion/retention behavior remain DB-owner and product/security decisions; this proposal does not choose them.

## Roles, grants, and RLS candidate

Use a dedicated management LOGIN role, separate from telemetry/runtime and existing provisioner/worker roles, with no superuser, role-creation, database-creation, replication, or `BYPASSRLS` privileges and no membership in privileged function-owner roles. Use a distinct NOLOGIN, NOBYPASSRLS function-owner role for narrowly scoped `SECURITY DEFINER` functions. Role creation/membership remains DBA bootstrap work, not migration-created role state.

Enable and `FORCE ROW LEVEL SECURITY` on every tenant-owned session, membership, and audit table. Revoke table access from PUBLIC and application LOGIN roles; grant only schema USAGE and EXECUTE on reviewed functions. Function owner receives only required table privileges and tenant-scoped RLS policies. Fix `search_path`, qualify objects, revoke default PUBLIC function execution, and explicitly grant each function. Management EXECUTE grants must be an explicit permission allowlist, not broad schema/table access; no runtime/worker grants. Verify effective privileges and role membership, including inherited grants, as acceptance gates.

## Mutation ordering and authorization

For each scoped mutation, resolve and lock the active session row first, then lock the corresponding membership row in the same transaction, in that fixed order. After acquiring both locks, evaluate time with `clock_timestamp()` (not transaction-start `now()`), then recheck session revocation/expiry and membership status/permission; lock waits must not extend validity. If the session has expired, deny the mutation: make no state change and write no success-audit event. Serialize concurrent revocation or membership change against the mutation. Require explicit tenant scope from a server-validated context and verify it against locked membership. Deny by default; authorize only actions present in the reviewed explicit permission allowlist. Every successful future mutation and its corresponding success-audit event MUST commit atomically in the same transaction or roll back together; audit failure MUST prevent the mutation from committing. Record no sensitive payloads.

## HOLD decisions before implementation

- **MFA: HOLD.** Product/security must define whether and which privileged actions require MFA, and how evidence is conveyed and freshness/recovery handled. No policy inferred here.
- **Audit retention/access: HOLD.** Owner must define retention/deletion and who may query/export audit records, including tenant and operator access boundaries. No duration or access role proposed.
- DB owner must review identity-provider compatibility, exact schemas/constraints, session lifecycle, permission allowlist, RLS policy predicates, role bootstrap, lock/deadlock behavior, audit atomicity, and operational impact before approval.

## Required test plan

Use disposable isolated PostgreSQL databases and synthetic identities/tenants only. Cover fresh migration and `0009` upgrade, repeat/concurrent migration, ledger checksum/version failures, transaction rollback, effective grants and role membership, forced RLS and cross-tenant direct SQL, session revocation/expiry, disabled or concurrently changed membership, concurrent scoped mutations and lock ordering, timestamp check after lock wait, permission allowlist denial, issuer+subject collision/isolation, audit scoping and absence of tokens/GPS, and restore/binary compatibility. Tests must exercise actual separated roles and must not treat schema-only tests as authentication success.

## Attribution

Minh Tuấn — WhatsApp: 0912537003 — Email: vietkeynet@gmail.com
