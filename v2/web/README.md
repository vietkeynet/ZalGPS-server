# ZalGPS Web Manager — mock-first candidate

One V2 dashboard under the existing Server repository. Next.js App Router + TypeScript, Vietnamese responsive shell, synthetic tenant switch, status filter and asset pagination. The synthetic adapter matches the API-01 fixture cases. It deliberately has no actual auth, GPS, map service, backend routes, database, credential storage or network fetches. Never wire real fleet data before AUTH/API review. Static export is a demo artifact, not production readiness.

Use Node 24, `npm ci --ignore-scripts`, `npm test`, `npm run typecheck`, `npm run build`. Dev binds loopback only; build output `out/`. Dependency versions pinned; lock required before acceptance. Build on hosted CI rather than resource-constrained LXC103. No external fonts, tile calls or production deployment.
