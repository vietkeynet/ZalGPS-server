# Protocol compatibility roadmap

Source of reference: Traccar legacy commit 83d7f889c2aec641d94fc6a40c8398995481f4fb; 269 protocol registration classes and 268 decoder test classes from source inventory, not verified device counts. See [device list](https://www.traccar.org/devices/) and [protocol documentation](https://www.traccar.org/protocols/). Verify license and attribution before porting fixtures/code.

| Protocol family | Target transport | Priority | V2 state | Acceptance focus |
|---|---|---|---|---|
| Native ZalGPS JSON | HTTP; HTTPS at deployment | P0 | TESTED (pilot only) | authenticated scoped ingest, durable commit, duplicate, late |
| OsmAnd | HTTP | P1 | TESTED (strict position-only pilot) | query/form subset; auth limits, timestamp and unit parity; Client sender compatibility NOT VERIFIED |
| GT06 | TCP, per variant | P1 | CANDIDATE (standard short `0x12` codec and heartbeat `0x13`) | GPS position subset; heartbeat field validation; login, wire ACK, variants and long frames deferred |
| Teltonika 8/8E | TCP/UDP | P1 | SYNTHETIC_PILOT | Codec 8 TCP framing/CRC CI accepted; AVL structural decoder CI accepted; position projection CI accepted; IMEI/session, normalization, batch ACK, 8E/UDP and hardware pending |
| GPS103/TK103 | per variant | P1 | LEGACY_REFERENCE | text framing, time, status |
| H02 | per variant | P1 | LEGACY_REFERENCE | framing, ID, GPS, status |
| JT/T 808 | per variant | P1 | LEGACY_REFERENCE | message framing/escape, checksum, segmentation |
| Queclink | per variant | P1 | LEGACY_REFERENCE | model-specific text/binary, ACK |
| MQTT | TLS preferred | P1 | PLANNED | topic/device authorization and QoS |
| Meitrack, Ruptela, Suntech | per variant | P2 | LEGACY_REFERENCE | inventory-driven migration |
| Vendor API/Wialon IPS | per contract | P2 | PLANNED | scopes, rate limits, normalized telemetry |
| JT/T 1078/video | separate service | P2 | OUT_OF_MVP | media isolation and authorized access |

LEGACY_REFERENCE = Java source exists (not a verified running deployment); PORTED = Go code exists; TESTED = automated checks for specified scope; HARDWARE_VERIFIED = physical model+firmware+transport tested; CERTIFIED = applicable documented approval. A protocol family is not a hardware certification. No real IMEI/SIM/packet traces in public matrix. Maintain private serial/model test inventory and sanitized synthetic fixtures. Commands deny by default; no remote vehicle immobilization in MVP.

## PROTO-02 OsmAnd HTTP position-only pilot
The tested pilot accepts GET/POST query parameters or POST
`application/x-www-form-urlencoded` bodies, with one source per request. The
versioned path is `/v2/osmand`; a lower-case 64-hex bearer device token is
required. Each query/body is limited to 4096 bytes and at most 16 pairs;
values are limited to 128 bytes and duplicate keys rejected. Supported
fields are `lat`/`lon` or `location=lat,lon`, required `timestamp`, and optional
`speed` in knots. Numeric timestamps follow the legacy seconds/milliseconds
discriminator; textual timestamps require RFC3339 with an explicit timezone.
JSON bodies, legacy wire IDs, unknown fields and metadata are unsupported and
rejected; device identity comes only from the bearer token. Client sender
compatibility is NOT VERIFIED. Success returns empty HTTP 200 for both new and
duplicate durable fixes; storage failures return non-success. No commands in
responses. Query strings contain sensitive locations: deployment must disable
or redact URI/query access logging for this endpoint and require TLS. Prefer
POST form for new clients. Hardware, full legacy compatibility and production
acceptance remain unverified.

## PROTO-01 bounded profile and transport seams
The Go SDK has immutable-by-copy profiles keyed by explicit ID/version, transport
kind, maximum total wire-frame bytes, read/accept deadline, per-profile connection
cap, durable-accept ACK policy and metadata capability bits. Unknown, duplicate,
invalid or disabled profiles fail closed. No binary auto-detection, mutable profile
reload, listener or model/firmware matching is implemented. The current ingest
contract accepts normalized position only. Nonzero metadata capability bits are
rejected; quality, sensors, device time and other metadata must not be claimed or
discarded.

The transport seam serves only caller-supplied connections, applies read/write
deadlines, bounds per-frame reads and ACK size, caps registry/profile/global
connection counts, closes active connections on cancellation or Close, and releases
capacity on exit. Existing synthetic `net.Pipe` and in-memory tests are a candidate
fixture harness only, not a public simulator or protocol compatibility claim. No
live ports, device codec or hardware validation are included.

OsmAnd exact hosted CI 46628967596 passed on 7dbdb0dc0c466ca6d936b6b9d8e17dae425a890e, including role-separated PostgreSQL parity. This does not certify arbitrary senders.

## PROTO-03 GT06 short-frame and heartbeat candidate
The parser accepts short `0x7878` frames with one-byte length, CRC-ITU and
`0D0A` tail; maximum total frame size is 260 bytes. Unsupported, oversized,
truncated and malformed frames fail. The requested limit must be at least 10
bytes. Long `0x7979` frames are rejected before body allocation.

`DecodeStatus` accepts only a valid short `0x13` heartbeat with declared length
`0x0A`. It preserves raw terminal information and exposes its status bits;
voltage level, GSM signal level, alarm and language fields must be in Concox's
documented ranges. It does not return position, time, GPS, speed or course.
Concox v1.8.1 §5.4.3 prints example packet length `0x08`, inconsistent with its
listed fields, §4.2 and actual byte count. The decoder uses `0x0A`; test vector is
synthetic with corrected length and recomputed CRC, not a verbatim capture.

Short-frame CRC covers bytes from the length field through the information
serial number (inclusive); stored CRC is big-endian. Algorithm uses initial
`0xffff`, reflected polynomial `0x8408` (CRC-ITU table equivalent to `0x1189`),
and final complement. Definition follows Concox *GPS Tracker Communication
Protocol (GT06), v1.8.1*, sections 4.2, 4.6, 4.7, 5.4.1, 5.4.3, and Appendix A:
https://www.traccar.org/protocol/5023-gt06/GT06_GPS_Tracker_Communication_Protocol_v1.8.1.pdf
`Codec` decodes the standard short `0x12` GPS frame to `ingest.Position` and
rejects no-fix positions. It maps timestamps to UTC using legacy `2000 + yy`
years. `Session.Accept` requires a trusted caller-supplied key and returns an
internal accepted/duplicate outcome only after `Store.Accept` succeeds. This is
not a wire ACK; there is no login resolver or `Transport`/live listener. Fake
store tests establish acceptance plumbing only, not PostgreSQL durability.
No hardware or variant compatibility is claimed.

### Teltonika Codec 8 checkpoint — 2026-12-03

Framing/CRC [CI 46955147039](https://github.com/vietkeynet/ZalGPS-server/actions/runs/46955147039) PASS on b0cd06cee68f0b32aa6144b7698dd7394594afa4. Pilot cap 512 wire bytes, not a universal device limit. Vendor TCP framing source: https://wiki.teltonika-gps.com/view/Teltonika_Data_Sending_Protocols. AVL structural decode candidate preserves raw GPS and IO fields, rejects malformed record/group counts, over-limit payload and trailing bytes. Local focused structural decode test and exact integrated CI 46994635394 passed (395 PASS lines, zero FAIL/SKIP). No claim of valid fixes, coordinate normalization, login/ACK, device authorization, 8E/UDP or hardware compatibility.

Position-only projection candidate uses the vendor [Codec documentation](https://wiki.teltonika-gps.com/view/Codec) and legacy `TeltonikaProtocolDecoder` units/validity reference. Zero satellites denies fresh position, including nonzero last-known coordinates. Nonzero satellites is a limited pilot heuristic, not device-specific fix certification. Signed degrees /1e7, km/h and canonical ingest validation; raw metadata remains on the decoded record, no silent full-fidelity persistence claim. Local focused test timed out; exact hosted CI 47060442860 later passed with 408 PASS lines including subtests/fuzz seeds, zero FAIL/SKIP.
