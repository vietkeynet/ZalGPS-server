# Coordinator handoff

## Current checkpoint — 2026-12-02

Latest accepted binary/recovery baseline: `ec00263ebfa0f83973d12dcf6d86a9fdc5e0e410`, [CI 46904539929 SUCCESS](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46904539929), 366 PASS lines incl subtests/fuzz seeds, zero FAIL/SKIP. Native E2E, container smoke, logical backup/restore into separate disposable DB, revoked credential denial, active tenant data/dedup and same-process DB stall/resume PASS; pg_dump/pg_restore 16.16. Supersedes restore failure 46879187459. Synthetic timings are not production recovery objectives.

Active queue: P0 authorized isolated staging preparation and operational recovery gates; hosted DB stall/resume accepted. Next runtime proof must use an isolated non-root API container with its own private DB network and separate role credentials, not another no-network smoke. AUTH-01 design-only 0010 remains non-approved; resolve exact bearer/session binding, tenant RLS context, role bootstrap, tenant/device identity and revocation semantics, function error/type/volatility and constraints before implementation. MFA/audit policy remains HOLD. API-01 assets contract accepted, no live API. PROTO-04 needs validated wire framing source; no hardware claims. WEB-01 may use mock contracts only until required runtime gates pass. SEC and release gates remain tracked in TODO. No automatic production deployment; legacy remains intact.

Coordinator owns integration, task states and file assignments. Read TODO, ROADMAP and AGENTS; verify current HEAD and exact CI before acting. Private infrastructure and security evidence stay in authorized coordination channels, never public Git. Avoid heavy workload on shared development and deployment hosts. No extra PRs or overlapping writes.

## Agent dispatch template
Task ID and objective; required reading; baseline SHA; allowed files; dependencies; explicit acceptance gates; resource budget and isolated environment; no secret/real data publication; expected commit and evidence; rollback; stop conditions. Return result in AGENTS.md format. Coordinator validates before marking DONE. No extra PRs, no force-push, no merge or deploy without approval.

## Handoff maintenance
Update this summary only when milestone or active queue changes. TODO remains source of truth. Public handoff contains generic status only. Each agent checks current HEAD/CI before starting; never blindly reuse stale SHA.

## Approved cross-project direction (2026-11-28)
Read [client-control-plane ADR](client-control-plane.md) and CTRL-01–CTRL-05 in TODO before taking management work. Contract-only CTRL-01 remains a scoped independent stream; DB-backed control-plane and client parity gates remain open; no production changes or duplicate dashboard authorized. Coordinate with the Client development PR and use exact SHAs, not stale handoff status.
