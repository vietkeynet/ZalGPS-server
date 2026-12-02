#!/usr/bin/env python3
"""Disposable GitHub-hosted CI binary smoke; never run against real data."""
import datetime
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request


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
    print("BINARY_INGEST_ISOLATION_PASS", flush=True)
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
    require(request("/v2/positions/latest", second[0])[0] == 404, "other tenant affected by revoke")
    print("BINARY_RESTART_REVOKE_PASS", flush=True)
finally:
    stop(server)
print("HOSTED_ARTIFACT_E2E_PASS", flush=True)
