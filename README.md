# ZalGPS Server

Self-hosted GPS tracking and fleet management, derived from [Traccar](https://www.traccar.org).
This repository preserves the legacy Java server, original license and upstream attribution.
The next-generation Go/PostgreSQL/PostGIS server and fleet manager are developed in `v2/`.

## Development status — 2026-12-03

- Go telemetry, tenant/device isolation, deduplication, migration, backup/restore and restricted API container: verified in disposable CI.
- Teltonika Codec 8 framing, AVL decoder and position projection: synthetic tests passed; live sessions and hardware compatibility remain open.
- Fleet management web dashboard: mock-first, desktop/mobile and accessibility tests passed at `3aef057ba`; not connected to live management API.
- Human authentication, database-backed authorization, MFA, audit and operational staging gates remain open.

Start with [V2 README](v2/README.md), [roadmap](v2/ROADMAP.md), [TODO](v2/TODO.md), [acceptance](v2/docs/acceptance.md) and [deployment plan](v2/docs/deployment.md).
Related projects: [ZalGPS Client](https://github.com/minhtuancn/traccar-client) and [ZalGPS Client SDK](https://github.com/minhtuancn/traccar-client-sdk).
See [repository identity and CI transition](v2/docs/repository-ci-migration.md).
No production deployment approval.

---

# Upstream Traccar — legacy reference

## Overview

Traccar is a free, open source GPS tracking platform. This repository contains the Java-based back-end server, which supports more than 200 GPS protocols and 2000+ models of GPS tracking devices out of the box. Traccar works with any major SQL database and provides an easy to use [REST API](https://www.traccar.org/traccar-api/).

Traccar is built for anyone who needs to track vehicles, assets, or people: fleet operators, GPS tracking resellers running their own white-label platform, and individuals tracking their own devices. You can [self-host it for free](https://www.traccar.org/install-vps/), or use [official managed hosting](https://www.traccar.org/pricing/) if you'd rather not run a server yourself.

| Web Dashboard |
|---|
| ![Traccar web dashboard](.github/screenshot.png) |

Other parts of the Traccar platform:

- [Traccar web app](https://github.com/traccar/traccar-web) - the browser-based tracking dashboard
- [Traccar Manager app](https://github.com/traccar/traccar-manager) - mobile app for viewing your tracked devices

There is also a set of mobile apps for tracking mobile devices themselves:

- [Traccar Client app](https://github.com/traccar/traccar-client)

## Quick Start

Run Traccar with a production-grade MySQL database using Docker Compose:

```shell
curl -o compose.yaml https://raw.githubusercontent.com/traccar/traccar/master/docker/compose/traccar-mysql.yaml
docker compose up -d
```

Traccar will be available on port `8082`. See the [Docker documentation](https://www.traccar.org/docker/) for other configuration options, or [try the live demo](https://www.traccar.org/demo-server/) without installing anything.

## Features

Some of the available features include:

- Real-time GPS tracking
- Driver behaviour monitoring
- Detailed and summary reports
- Geofencing functionality
- Alarms and notifications
- Account and device management
- Email and SMS support

## Build

Please read the [build from source documentation](https://www.traccar.org/build/) on the official website.

## Community

- [Forums](https://www.traccar.org/forums/)
- [Documentation](https://www.traccar.org/documentation/)

## Team

- Anton Tananaev ([anton@traccar.org](mailto:anton@traccar.org))
- Andrey Kunitsyn ([andrey@traccar.org](mailto:andrey@traccar.org))

## License

Apache License, Version 2.0. See [LICENSE.txt](https://github.com/traccar/traccar/blob/master/LICENSE.txt) for details.
