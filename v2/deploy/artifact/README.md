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

The packaging is an unverified candidate until image build, container runtime,
DB isolation, backup/restore, readiness/outage and resource gates pass. Keep
legacy service intact and deploy only approved immutable artifacts.

Hosted CI now includes a scratch image build and restricted no-network probe
smoke before artifact upload. It verifies configured non-root user, entrypoint,
healthcheck and expected exit 1 without a listener. This is not a running
API/PostGIS integration or image-registry publication test. Exact CI required.
