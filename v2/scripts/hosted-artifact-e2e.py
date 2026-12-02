#!/usr/bin/env python3
"""Disposable GitHub-hosted CI binary smoke; never run against real data."""
import datetime
import json
import os
from pathlib import Path
import secrets
import re
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request


RESTORE_STDERR_LIMIT = 16384


def restore_error_category(stderr):
    error = stderr[:RESTORE_STDERR_LIMIT].decode("utf-8", errors="replace")
    categories = {
        "ERROR: role \"zalgps_migrator\" does not exist": "MISSING_ROLE",
        "pg_restore: error: could not execute query: ERROR: role \"zalgps_migrator\" does not exist": "MISSING_ROLE",
        "ERROR: database \"zalgps_ci_restore\" does not exist": "MISSING_DATABASE",
        "pg_restore: error: could not execute query: ERROR: database \"zalgps_ci_restore\" does not exist": "MISSING_DATABASE",
        "ERROR: permission denied for schema public": "PERMISSION_DENIED",
        "pg_restore: error: could not execute query: ERROR: permission denied for schema public": "PERMISSION_DENIED",
        "ERROR: permission denied for database zalgps_ci_restore": "PERMISSION_DENIED",
        "pg_restore: error: could not execute query: ERROR: permission denied for database zalgps_ci_restore": "PERMISSION_DENIED",
        "ERROR: extension \"postgis\" is not available": "EXTENSION_ERROR",
        "pg_restore: error: could not execute query: ERROR: extension \"postgis\" is not available": "EXTENSION_ERROR",
        "ERROR: extension \"postgis\" already exists": "DUPLICATE_OBJECT",
        "pg_restore: error: could not execute query: ERROR: extension \"postgis\" already exists": "DUPLICATE_OBJECT",
        "ERROR: must be owner of extension postgis": "OWNERSHIP_ERROR",
        "pg_restore: error: could not execute query: ERROR: must be owner of extension postgis": "OWNERSHIP_ERROR",
        "ERROR: must be owner of schema public": "OWNERSHIP_ERROR",
        "pg_restore: error: could not execute query: ERROR: must be owner of schema public": "OWNERSHIP_ERROR",
        "ERROR: role \"zalgps_migrator\" already exists": "DUPLICATE_OBJECT",
        "pg_restore: error: could not execute query: ERROR: role \"zalgps_migrator\" already exists": "DUPLICATE_OBJECT",
    }
    return next((category for line in error.splitlines()
                 if (category := categories.get(line.strip())) is not None), "UNKNOWN")


def check_restore_error_category():
    cases = ((b"ERROR: role \"zalgps_migrator\" does not exist", "MISSING_ROLE"),
             (b"pg_restore: error: could not execute query: ERROR: role \"zalgps_migrator\" does not exist", "MISSING_ROLE"),
             (b"ERROR: database \"zalgps_ci_restore\" does not exist", "MISSING_DATABASE"),
             (b"ERROR: permission denied for schema public", "PERMISSION_DENIED"),
             (b"pg_restore: error: could not execute query: ERROR: permission denied for schema public", "PERMISSION_DENIED"),
             (b"prefix ERROR: permission denied for schema public", "UNKNOWN"),
             (b"pg_restore: error: could not execute query: ERROR: role \"sensitive-name\" does not exist", "UNKNOWN"),
             (b"x" * RESTORE_STDERR_LIMIT + b"ERROR: role \"zalgps_migrator\" does not exist", "UNKNOWN"))
    for diagnostic, expected in cases:
        if restore_error_category(diagnostic[:RESTORE_STDERR_LIMIT]) != expected:
            raise RuntimeError("restore error classifier self-check failed")


check_restore_error_category()


def require(condition, message):
    if not condition:
        raise SystemExit(message)


require(os.environ.get("GITHUB_ACTIONS") == "true" and
        os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted" and
        os.environ.get("ZALGPS_REQUIRE_ROLE_TESTS") == "1", "hosted CI only")
require(os.geteuid() != 0, "non-root runner required")
require(len(sys.argv) == 2, "expected verified binary path")
binary = Path(sys.argv[1]).resolve(strict=True)
require(binary.name == "zalgpsd" and binary.parent.parent == Path(os.environ["RUNNER_TEMP"]).resolve(), "unexpected candidate path")
roles = {}
ports = set()
for role in ("migrator", "runtime", "provisioner"):
    name = f"ZALGPS_{role.upper()}_DATABASE_URL"
    value = os.environ.get(name, "")
    parsed = urllib.parse.urlsplit(value)
    require(parsed.scheme == "postgres" and parsed.hostname == "127.0.0.1" and
            parsed.path == "/zalgps_ci" and parsed.username == f"zalgps_{role}" and
            parsed.port is not None and bool(parsed.password) and
            parsed.query == "sslmode=disable", "unexpected disposable role configuration")
    roles[role] = {name: value}
    ports.add(parsed.port)
require(len(ports) == 1, "roles must share disposable database")

base_env = {"PATH": os.environ["PATH"], "TZ": "UTC"}


def command(command_name, role, extra=None):
    result = subprocess.run([str(binary), command_name], env={**base_env, **roles[role], **(extra or {})},
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=25, check=False)
    require(result.returncode == 0, f"binary {command_name} failed")


opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
base = "http://127.0.0.1:18082"


def request(path, token=None, body=None):
    headers = {} if token is None else {"Authorization": "Bearer " + token}
    if body is not None:
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(base + path, headers=headers,
                                 data=None if body is None else json.dumps(body).encode())
    try:
        with opener.open(req, timeout=4) as response:
            return response.status, json.loads(response.read(16384))
    except urllib.error.HTTPError as err:
        with err:
            return err.code, None


def start():
    process = subprocess.Popen([str(binary), "serve"], env={**base_env, **roles["runtime"]},
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            require(process.poll() is None, "server exited before ready")
            try:
                if request("/healthz")[0] == 200 and request("/readyz")[0] == 200:
                    return process
            except (OSError, urllib.error.URLError):
                pass
            time.sleep(0.25)
        raise SystemExit("binary readiness timed out")
    except BaseException:
        stop(process)
        raise


def stop(process):
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=8)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=4)
            raise SystemExit("server failed graceful shutdown")
    require(process.returncode == 0, "server shutdown failed")


command("migrate", "migrator")
command("migrate", "migrator")
print("BINARY_MIGRATE_PASS", flush=True)
identities = []
for suffix in ("a", "b"):
    token = secrets.token_hex(32)
    tenant = "ci-artifact-" + suffix
    device = "synthetic-device"
    identity = {"ZALGPS_TENANT_ID": tenant, "ZALGPS_DEVICE_ID": device, "ZALGPS_DEVICE_TOKEN": token}
    command("enroll", "provisioner", identity)
    identities.append((token, tenant, device))
fix = datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")
position = {"fixTime": fix, "latitude": 1.25, "longitude": 2.5, "speedKph": 0}
first, second = identities
server = start()
try:
    require(request("/v2/positions", first[0], position)[0] == 202, "durable acceptance failed")
    require(request("/v2/positions", first[0], position)[0] == 200, "duplicate acceptance failed")
    require(request("/v2/positions/latest", second[0])[0] == 404, "tenant isolation failed")
    require(request("/v2/positions/latest")[0] == 401, "unauthenticated access accepted")
    status, record = request("/v2/positions/latest", first[0])
    require(status == 200 and record.get("tenantId") == first[1] and record.get("deviceId") == first[2] and
            record.get("latitude") == position["latitude"] and record.get("longitude") == position["longitude"] and
            record.get("speedKph") == 0, "latest position mismatch")
    other_position = {**position, "latitude": 3.75}
    require(request("/v2/positions", second[0], other_position)[0] == 202, "second tenant acceptance failed")
    print("BINARY_INGEST_ISOLATION_PASS", flush=True)
    # Exercise a stalled disposable PostgreSQL service while the same API
    # process stays alive. Never target an arbitrary container or real cluster.
    db_container = os.environ.get("ZALGPS_CI_POSTGRES_CONTAINER", "")
    require(re.fullmatch(r"[0-9a-f]{64}", db_container) is not None, "invalid CI service container")
    def docker_ci(*args):
        result = subprocess.run(["docker", *args], env=base_env, capture_output=True, text=True, timeout=15)
        require(result.returncode == 0, "disposable service control failed")
        return result.stdout.strip()
    require(docker_ci("inspect", "--format", "{{.Config.Image}}", db_container) ==
            "postgis/postgis:16-3.5@sha256:94146ac37bc61e2322f88016056c5920729cb8c64c8542ed590af8fc2abdac07",
            "unexpected CI service image")
    port_lines = docker_ci("port", db_container, "5432/tcp").splitlines()
    require(bool(port_lines) and all(line.rsplit(":", 1)[-1] == str(next(iter(ports))) for line in port_lines),
            "unexpected CI service port")
    try:
        docker_ci("pause", db_container)
        require(request("/healthz")[0] == 200, "liveness depends on DB")
        require(request("/readyz")[0] == 503, "readiness accepted stalled DB")
        # Retry a previously committed fix, not a new write: timeout never
        # promises that a write did not commit on the database side.
        require(request("/v2/positions", first[0], position)[0] == 503, "stalled DB acknowledged ingest")
        print("BINARY_DB_STALL_PASS", flush=True)
    finally:
        if docker_ci("inspect", "--format", "{{.State.Paused}}", db_container) == "true":
            docker_ci("unpause", db_container)
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        require(server.poll() is None, "server exited during DB stall")
        if request("/readyz")[0] == 200:
            break
        time.sleep(0.5)
    else:
        raise SystemExit("database readiness recovery timed out")
    require(request("/v2/positions", first[0], position)[0] == 200, "recovered database dedup failed")
    require(request("/healthz")[0] == 200, "recovered liveness failed")
    print("BINARY_DB_RESUME_PASS", flush=True)
finally:
    stop(server)
server = start()
try:
    status, record = request("/v2/positions/latest", first[0])
    require(status == 200 and record.get("tenantId") == first[1] and record.get("latitude") == position["latitude"], "restart persistence failed")
    require(request("/v2/positions", first[0], position)[0] == 200, "restart dedup failed")
    command("revoke", "provisioner", {"ZALGPS_TENANT_ID": first[1], "ZALGPS_DEVICE_ID": first[2]})
    require(request("/v2/positions", first[0], position)[0] == 401, "revoked credential accepted")
    require(request("/v2/positions/latest", first[0])[0] == 401, "revoked credential read accepted")
    status, record = request("/v2/positions/latest", second[0])
    require(status == 200 and record.get("tenantId") == second[1] and record.get("latitude") == 3.75,
            "other tenant affected by revoke")
    print("BINARY_RESTART_REVOKE_PASS", flush=True)
finally:
    stop(server)
print("HOSTED_ARTIFACT_E2E_PASS", flush=True)

# Backup/restore operates solely on the job's disposable cluster. The admin
# environment is never passed to the binary or application commands.
admin = {**base_env, "PGHOST": os.environ.get("PGHOST", ""),
         "PGPORT": os.environ.get("PGPORT", ""), "PGUSER": os.environ.get("PGUSER", ""),
         "PGPASSWORD": os.environ.get("PGPASSWORD", ""), "PGDATABASE": os.environ.get("PGDATABASE", "")}
require(admin["PGHOST"] == "127.0.0.1" and admin["PGPORT"] == str(next(iter(ports))) and
        admin["PGUSER"] == "ci" and bool(admin["PGPASSWORD"]) and admin["PGDATABASE"] == "zalgps_ci",
        "unexpected disposable backup admin configuration")


def db_tool(args, timeout=90):
    result = subprocess.run(args, env=admin, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                            timeout=timeout, check=False)
    require(result.returncode == 0, f"disposable {args[0]} failed")


restore_db = "zalgps_ci_restore"
with tempfile.TemporaryDirectory(prefix="zalgps-ci-backup-", dir=os.environ["RUNNER_TEMP"]) as directory:
    dump = Path(directory) / "synthetic.dump"
    for tool in ("pg_dump", "pg_restore"):
        version = subprocess.run([f"/usr/lib/postgresql/16/bin/{tool}", "--version"],
                                check=True, capture_output=True, text=True).stdout.strip()
        require(" 16." in version, f"PostgreSQL 16 {tool} required")
        print(f"{tool} client version: {version}", flush=True)
    begin = time.monotonic()
    db_tool(["/usr/lib/postgresql/16/bin/pg_dump", "--no-password", "--format=custom", "--file", str(dump)])
    require(dump.is_file() and dump.stat().st_size > 0, "empty disposable backup")
    print(f"BINARY_BACKUP_PASS elapsed_seconds={time.monotonic() - begin:.3f}", flush=True)
    begin = time.monotonic()
    db_tool(["psql", "-X", "--no-password", "-v", "ON_ERROR_STOP=1", "-c",
             "CREATE DATABASE zalgps_ci_restore OWNER zalgps_migrator TEMPLATE template0"])
    with tempfile.TemporaryFile() as restore_stderr:
        restore = subprocess.run(["/usr/lib/postgresql/16/bin/pg_restore", "--no-password", "--exit-on-error", "--single-transaction",
                                  "--dbname", restore_db, str(dump)], env=admin,
                                 stdout=subprocess.DEVNULL, stderr=restore_stderr, timeout=90, check=False)
        if restore.returncode != 0:
            restore_stderr.seek(0)
            category = restore_error_category(restore_stderr.read(RESTORE_STDERR_LIMIT))
            print(f"disposable pg_restore failed ({category})", file=sys.stderr, flush=True)
            raise SystemExit(1)
    print(f"BINARY_PG_RESTORE_PASS elapsed_seconds={time.monotonic() - begin:.3f}", flush=True)
    begin = time.monotonic()
    for role, values in roles.items():
        name, value = next(iter(values.items()))
        roles[role] = {name: urllib.parse.urlsplit(value)._replace(path="/" + restore_db).geturl()}
    command("migrate", "migrator")
    server = start()
    try:
        require(request("/v2/positions/latest", first[0])[0] == 401, "restored revoked credential accepted")
        require(request("/v2/positions", first[0], position)[0] == 401, "restored revoked write accepted")
        status, record = request("/v2/positions/latest", second[0])
        require(status == 200 and record.get("tenantId") == second[1] and record.get("deviceId") == second[2]
                and record.get("latitude") == 3.75 and record.get("longitude") == 2.5,
                "restored latest position mismatch")
        require(request("/v2/positions", second[0], other_position)[0] == 200, "restored dedup failed")
        print(f"BINARY_RESTORE_PASS elapsed_seconds={time.monotonic() - begin:.3f}", flush=True)
    finally:
        stop(server)
print("HOSTED_ARTIFACT_BACKUP_RESTORE_PASS", flush=True)
