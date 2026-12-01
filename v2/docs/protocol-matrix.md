# Protocol compatibility roadmap

Source of reference: Traccar legacy commit 83d7f889c2aec641d94fc6a40c8398995481f4fb; 269 protocol registration classes and 268 decoder test classes from source inventory, not verified device counts. See [device list](https://www.traccar.org/devices/) and [protocol documentation](https://www.traccar.org/protocols/). Verify license and attribution before porting fixtures/code.

| Protocol family | Target transport | Priority | V2 state | Acceptance focus |
|---|---|---|---|---|
| Native ZalGPS JSON | HTTP; HTTPS at deployment | P0 | TESTED (pilot only) | authenticated scoped ingest, durable commit, duplicate, late |
| OsmAnd | HTTP | P1 | TESTED (strict position-only pilot) | query/form subset; auth limits, timestamp and unit parity; Client sender compatibility NOT VERIFIED |
| GT06 | TCP, per variant | P1 | CANDIDATE (short-frame CRC/framing only) | bounded length/end marker; message decoding, login handling, GPS, ACK and variants deferred |
| Teltonika 8/8E | TCP/UDP | P1 | LEGACY_REFERENCE | IMEI/session, AVL/IO, batch ACK |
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

## PROTO-03 GT06 parser-only candidate
The parser accepts short `0x7878` frames with one-byte length, CRC-ITU and
`0D0A` tail; maximum total frame size is 260 bytes. Truncated, unsupported,
oversized and malformed frames are rejected. The requested limit must be at
least 10 bytes, the minimum valid short frame. Long `0x7979` frames are rejected
before body allocation until their CRC/variant contract is validated.
Short-frame CRC covers bytes from the length field through the information
serial number (inclusive); stored CRC is big-endian. Algorithm uses initial
`0xffff`, reflected polynomial `0x8408` (CRC-ITU table equivalent to `0x1189`),
and final complement. Long-frame CRC remains unvalidated and unsupported.

CRC definition and synthetic login vector follow Concox *GPS Tracker Communication
Protocol (GT06), v1.8.1*, sections 4.2, 4.6, 4.7, 5.1.1, Appendix B, and Appendix A:
https://www.traccar.org/protocol/5023-gt06/GT06_GPS_Tracker_Communication_Protocol_v1.8.1.pdf
This is framing/CRC only: no message decoding, login processing, IMEI handling,
authentication, metadata, ACK, storage, listener, or hardware support is included.
No GT06 variant compatibility is claimed.
