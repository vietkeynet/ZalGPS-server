# AUTH-01 review plan — contract-only handoff

DB-02 and SEC-03 are DONE according to TODO. AUTH-01 remains TODO until
coordinator assigns ownership. Existing DB-05 work continues without overlap.
This plan does not authorize a migration, live identity provider configuration,
credential issuance or deployment.

## Boundaries

Human operator identity uses reviewed OIDC issuer/audience and signature
validation; authorization resolves current tenant membership and permission on
each scoped operation. Distinguish human sessions, installation management
credentials and telemetry credentials. No privilege from device identifiers,
client tenant headers, UI role display or token claims alone. Deny by default.
Use existing least-privilege DB roles and RLS; never rely solely on the UI.
Review session expiry/revocation, MFA for privileged operations, membership
change, explicit tenant selection and audit. Separate dealer/customer
delegation from tenant ownership; no cross-tenant access by default.

## Negative test matrix

| Case | Required outcome |
| --- | --- |
| Missing, expired, wrong issuer/audience or invalid-signature identity | Deny |
| Disabled membership, removed role or revoked session | Deny despite cached state |
| Caller-supplied tenant or installation ID outside scope | Deny without existence disclosure |
| Read-only operator attempting activation/config/revoke | Deny |
| Installation credential on operator API or telemetry token on management API | Deny |
| Revoked or consent-withdrawn installation fetch/ACK/retry | Deny |
| Cross-tenant direct SQL, pooled-context reuse, cache and websocket/export | No leakage |
| Concurrent membership change during mutation | Fail closed with transactional scope check |
| Audit event | Scoped actor/action/outcome, no raw token or GPS |
| Recovery activation | Exact approved installation and device; no duplicate or secret re-disclosure |

Use isolated synthetic fixtures and real scoped database roles; no customer
data or private topology in Git. No authentication success claim from a schema
test. Review exact-SHA CI, integration tests and rollback before marking DONE.

## Dependency and ownership

Coordinator assigns AUTH-01 separately from DB-05. Review migration numbers
with DB owner before writing schema. API-01 depends on AUTH-01 and CORE-01;
CTRL-02 also requires CTRL-01. WEB-01/CTRL-03 use the same authorization
contract. Do not start a second identity system or separate dashboard.
