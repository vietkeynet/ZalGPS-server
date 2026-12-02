# Artifact-only container packaging (candidate)

Prepare a private build context with only the reviewed Dockerfile and `zalgpsd`
from an exact successful canonical CI artifact. Verify SHA256SUMS, source SHA,
embedded VCS revision and architecture first. Do not build a floating branch or
unreviewed PR on a shared deployment host. Build/publish to a trusted registry
and record the resulting immutable image digest; no automatic release.

Default HTTP bind is loopback. For a reviewed isolated container network only,
set `ZALGPS_HTTP_BIND=container`; never publish the port directly to the host or
public network. `EXPOSE` is metadata, not a host port mapping. The built-in
`probe-ready` command uses loopback without curl, shell or database credentials.
Run read-only filesystem, non-root UID 65532, drop all capabilities, no new
privileges, bounded CPU/memory/PIDs. This scratch image has no CA bundle: mount a
reviewed CA file read-only and configure PostgreSQL TLS verify-full before any
remote DB use. Do not disable verification for real data. Use private, dedicated
PostGIS storage/network and separate bootstrap/migrator/provisioner/runtime/
worker roles; never pass migration/admin credentials to the serving container.
Run bootstrap and migration as reviewed one-off jobs before the API starts.
No DB ports, public domains or automatic migrations in this packaging recipe.

Hosted CI [46904539929](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46904539929) accepts restricted image smoke, native binary DB-stall/resume and synthetic logical restore. Hosted disposable API container-to-DB integration passed in CI 46925524133 and 46955147039. Actual staging networking, TLS, production resource behavior and isolation are not yet verified. Keep
legacy service intact and deploy only approved immutable artifacts.

Hosted CI now includes a scratch image build and restricted no-network probe
smoke before artifact upload. It verifies configured non-root user, entrypoint,
healthcheck and expected exit 1 without a listener. This is not a running
API/PostGIS integration or image-registry publication test. Exact CI required.

## Staging operator checklist

Use an authorized deployment interface to create a dedicated project and environment. Confirm persistent storage, memory and I/O headroom, private registry access and an immutable image digest. Keep the DB and bootstrap/migration jobs separate from the API service; configure role-specific secrets through the deployment secret manager, never in compose or build context. Do not reuse an existing application's DB or credentials. Verify the isolated network and CA/TLS before starting. Record image digest, source SHA, schema ledger, resource envelope and rollback reference privately. Test container health, two synthetic tenants, durable ingest, replay, revoke, restart and restore before enabling any restricted ingress. Do not publish DB ports. If deployment-interface access or resource headroom is missing, report BLOCKED rather than substituting unmanaged production changes.

Hosted container-to-DB integration (scoped CI PASS): CI uses only the exact scratch image and existing disposable job PostGIS bridge, with verified service image/port/network, runtime DSN only, non-root/read-only/cap-drop and resource limits, and ephemeral loopback-only port for runner probes. Synthetic enrollment, readiness, durable ingest, dedup and latest are checked; no production DB, real data or public ingress. TLS is intentionally disabled only inside the disposable CI test; real staging still requires CA/TLS and authorized deployment. Exact CI 46925524133 and 46955147039 passed this scope; real deployment remains gated.
