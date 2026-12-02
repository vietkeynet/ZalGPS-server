#!/usr/bin/env python3
"""Run only the reviewed CI image against the job's disposable PostGIS service."""
import datetime
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request


def require(ok, message):
    if not ok:
        raise SystemExit(message)


require(os.environ.get('GITHUB_ACTIONS') == 'true' and
        os.environ.get('RUNNER_ENVIRONMENT') == 'github-hosted' and
        os.environ.get('ZALGPS_REQUIRE_ROLE_TESTS') == '1', 'hosted disposable CI only')
require(os.geteuid() != 0 and len(sys.argv) == 2, 'non-root CI and candidate binary required')
sha = os.environ.get('GITHUB_SHA', '')
require(re.fullmatch('[0-9a-f]{40}', sha), 'invalid source revision')
binary = Path(sys.argv[1]).resolve(strict=True)
require(binary == Path(os.environ['RUNNER_TEMP']).resolve() / 'zalgps-v2-candidate/zalgpsd', 'unexpected binary path')
service = os.environ.get('ZALGPS_CI_POSTGRES_CONTAINER', '')
require(re.fullmatch('[0-9a-f]{64}', service), 'invalid service identity')
base_env = {'PATH': os.environ['PATH'], 'TZ': 'UTC'}


def docker(*args, extra=None):
    p = subprocess.run(['docker', *args], env={**base_env, **(extra or {})},
                       capture_output=True, text=True, timeout=30)
    require(p.returncode == 0, 'hosted container operation failed: ' + args[0])
    return p.stdout.strip()


require(docker('inspect', '--format', '{{.Config.Image}}', service) ==
        'postgis/postgis:16-3.5@sha256:94146ac37bc61e2322f88016056c5920729cb8c64c8542ed590af8fc2abdac07',
        'unexpected database service image')
networks = json.loads(docker('inspect', '--format', '{{json .NetworkSettings.Networks}}', service))
require(isinstance(networks, dict) and len(networks) == 1, 'unexpected DB service network')
network, metadata = next(iter(networks.items()))
require(re.fullmatch(r'github_network_[0-9a-f]+', network) and
        docker('network', 'inspect', '--format', '{{.Driver}}', network) == 'bridge', 'not a hosted CI network')
address = ipaddress.ip_address(metadata['IPAddress'])
require(address.version == 4 and address.is_private and not address.is_loopback, 'unexpected service address')
role_env = {}
ports = set()
for role in ('provisioner', 'runtime'):
    key = 'ZALGPS_' + role.upper() + '_DATABASE_URL'
    value = os.environ.get(key, '')
    parsed = urllib.parse.urlsplit(value)
    require(parsed.scheme == 'postgres' and parsed.hostname == '127.0.0.1' and
            parsed.path == '/zalgps_ci' and parsed.username == 'zalgps_' + role and
            parsed.port is not None and bool(parsed.password) and parsed.query == 'sslmode=disable',
            'unexpected CI role DSN')
    ports.add(parsed.port)
    if role == 'runtime':
        role_env[key] = parsed._replace(netloc=parsed.netloc.rsplit('@', 1)[0] + '@' + str(address) + ':5432').geturl()
    else:
        provisioner = {key: value}
require(len(ports) == 1 and all(line.rsplit(':', 1)[-1] == str(next(iter(ports)))
        for line in docker('port', service, '5432/tcp').splitlines()), 'unexpected CI DB port')
# The data and credentials are synthetic, unique to the disposable CI cluster.
token = secrets.token_hex(32)
identity = {'ZALGPS_TENANT_ID': 'ci-container-e2e', 'ZALGPS_DEVICE_ID': 'synthetic-device', 'ZALGPS_DEVICE_TOKEN': token}
p = subprocess.run([str(binary), 'enroll'], env={**base_env, **provisioner, **identity},
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=25)
require(p.returncode == 0, 'synthetic enrollment failed')
image = 'zalgps-v2-smoke:' + sha
require(docker('image', 'inspect', '--format', '{{.Config.User}}', image) == '65532:65532', 'unexpected image user')
name = 'zalgps-ci-e2e-' + sha[:12] + '-' + secrets.token_hex(4)
container = None
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
try:
    container = docker('run', '--detach', '--pull=never', '--name', name,
                       '--network', network, '--read-only', '--cap-drop=ALL', '--security-opt=no-new-privileges',
                       '--cpus=0.5', '--memory=256m', '--memory-swap=256m', '--pids-limit=64',
                       '--env', 'ZALGPS_RUNTIME_DATABASE_URL', '--env', 'ZALGPS_HTTP_BIND=container',
                       '--publish', '127.0.0.1::18082', image, extra=role_env)
    require(re.fullmatch('[0-9a-f]{64}', container), 'unexpected container id')
    mapping = docker('port', container, '18082/tcp')
    require(re.fullmatch(r'127\.0\.0\.1:[0-9]{1,5}', mapping), 'non-loopback CI mapping')
    base = 'http://' + mapping
    def request(path, body=None, authenticated=True):
        headers = {'Authorization': 'Bearer ' + token} if authenticated else {}
        if body is not None:
            headers['Content-Type'] = 'application/json'
        req = urllib.request.Request(base + path, headers=headers,
                                     data=None if body is None else json.dumps(body).encode())
        try:
            with opener.open(req, timeout=4) as response:
                return response.status, json.loads(response.read(16384))
        except urllib.error.HTTPError as err:
            with err:
                return err.code, None
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        require(docker('inspect', '--format', '{{.State.Running}}', container) == 'true', 'CI API exited')
        try:
            if request('/readyz', authenticated=False)[0] == 200:
                break
        except OSError:
            pass
        time.sleep(.5)
    else:
        raise SystemExit('container readiness timed out')
    docker('exec', container, '/zalgpsd', 'probe-ready')
    require(request('/healthz', authenticated=False)[0] == 200, 'container liveness failed')
    fix = datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0).isoformat().replace('+00:00', 'Z')
    position = {'fixTime': fix, 'latitude': 4.25, 'longitude': 5.5, 'speedKph': 0}
    require(request('/v2/positions', position, False)[0] == 401, 'unauthenticated ingest accepted')
    require(request('/v2/positions', position)[0] == 202, 'container durable accept failed')
    require(request('/v2/positions', position)[0] == 200, 'container dedup failed')
    status, record = request('/v2/positions/latest')
    require(status == 200 and record.get('tenantId') == identity['ZALGPS_TENANT_ID'] and
            record.get('deviceId') == identity['ZALGPS_DEVICE_ID'] and record.get('latitude') == 4.25 and
            record.get('longitude') == 5.5 and record.get('speedKph') == 0, 'container latest mismatch')
    print('HOSTED_CONTAINER_DATABASE_E2E_PASS', flush=True)
finally:
    if container and re.fullmatch('[0-9a-f]{64}', container):
        docker('rm', '-f', container)
