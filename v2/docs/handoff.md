# Coordinator handoff

## Current checkpoint — 2026-12-02

Latest accepted binary baseline: `1b679203a1f86743e1e560d94d977c19c7e73a72`, [CI 46874748160 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46874748160), 366 PASS lines incl subtests/fuzz seeds, zero FAIL/SKIP. Native device ingestion, disposable PostGIS migration, synthetic tenant isolation, restart/revoke and container smoke PASS. Latest observed failed recovery candidate: `cc6cf3c6b9a840a7d5abd79a27d5af5370439733`, [CI 46879187459 FAIL](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46879187459): backup generated; pg_restore failed. Do not deploy this candidate as recovery-verified.

Active queue: P0 OPS recovery correction first, with independent review, ownership/ACL/RLS and extension preservation; then actual DB-outage/recovery and authorized isolated container staging. AUTH-01 design-only 0010 remains non-approved; resolve exact bearer/session binding, tenant RLS context, role bootstrap, tenant/device identity and revocation semantics, function error/type/volatility and constraints before implementation. MFA/audit policy remains HOLD. API-01 assets contract accepted, no live API. PROTO-04 needs validated wire framing source; no hardware claims. WEB-01 may use mock contracts only until required runtime gates pass. SEC and release gates remain tracked in TODO. No automatic production deployment; legacy remains intact.

Coordinator owns integration, task states and file assignments. Read TODO, ROADMAP and AGENTS; verify current HEAD and exact CI before acting. Private infrastructure and security evidence stay in authorized coordination channels, never public Git. Avoid heavy workload on shared development and deployment hosts. No extra PRs or overlapping writes.

## Agent dispatch template
Task ID and objective; required reading; baseline SHA; allowed files; dependencies; explicit acceptance gates; resource budget and isolated environment; no secret/real data publication; expected commit and evidence; rollback; stop conditions. Return result in AGENTS.md format. Coordinator validates before marking DONE. No extra PRs, no force-push, no merge or deploy without approval.

## Handoff maintenance
Update this summary only when milestone or active queue changes. TODO remains source of truth. Public handoff contains generic status only. Each agent checks current HEAD/CI before starting; never blindly reuse stale SHA.

## Approved cross-project direction (2026-11-28)
Read [client-control-plane ADR](client-control-plane.md) and CTRL-01–CTRL-05 in TODO before taking management work. Contract-only CTRL-01 remains a scoped independent stream; DB-backed control-plane and client parity gates remain open; no production changes or duplicate dashboard authorized. Coordinate with the Client development PR and use exact SHAs, not stale handoff status.
