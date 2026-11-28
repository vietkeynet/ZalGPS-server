"""Reference-only semantics for CTRL-01; no DB, HTTP or production credentials.

Runtime must independently enforce these rules in scoped transactions.
"""
import re

MAX_REVISION = 9007199254740991


def revision(value):
    if type(value) is not int or not 0 <= value <= MAX_REVISION:
        raise ValueError("invalid revision")
    return value


def acknowledge(state, ack, *, authorized, consent):
    """Pure transition for one outstanding ordered patch.

    A delivery is scoped to the authenticated installation. An applied ACK
    advances the cursor; a deferred/rejected ACK never does. A repeated
    identical ACK is a no-op. No future/undelivered revision can be applied.
    """
    if authorized is not True or consent is not True:
        raise PermissionError("not authorized")
    applied = revision(state["applied"])
    delivered = revision(state["delivered"])
    incoming = revision(ack["revision"])
    status, reason = ack["status"], ack["reason"]
    if status not in ("applied", "rejected", "deferred") or reason not in (
        "none", "consent_required", "validation_failed", "local_conflict",
        "temporarily_unavailable",
    ):
        raise ValueError("invalid ACK")
    if (status == "applied") != (reason == "none"):
        raise ValueError("inconsistent ACK reason")
    if state.get("lastAck") == ack:
        return dict(state)
    if not applied < delivered or incoming != delivered:
        raise ValueError("undelivered or stale ACK")
    # Terminal rejection needs a separately reviewed resync/snapshot procedure;
    # do not implicitly skip it or advance the applied cursor.
    if (state.get("lastAck") or {}).get("status") == "rejected":
        raise ValueError("rejected patch requires explicit recovery")
    return {**state, "applied": incoming if status == "applied" else applied,
            "lastAck": dict(ack)}


def validate_release(artifact, published_asset, installed_build):
    """Catalog-side semantic equality beyond the payload schema."""
    version = artifact["version"]
    if not re.fullmatch(r"\d+\.\d+\.\d+-beta\.\d+", version):
        raise ValueError("invalid release")
    expected = ("https://github.com/minhtuancn/traccar-client/releases/download/"
                f"v{version}/zalgps-{version}.apk")
    if (artifact["apkUrl"] != expected or
            published_asset.get("draft") is not False or
            published_asset.get("prerelease") is not True or
            published_asset.get("tag") != f"v{version}" or
            published_asset.get("url") != expected or
            published_asset.get("digest") != "sha256:" + artifact["sha256"] or
            published_asset.get("size") != artifact["size"] or
            type(artifact["versionCode"]) is not int or
            artifact["versionCode"] <= installed_build):
        raise ValueError("release metadata mismatch")
    return True
