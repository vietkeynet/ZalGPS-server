"""Reference-only snapshot precondition tests; no runtime API or credentials."""
import unittest
from semantics import acknowledge, revision

KEYS = frozenset(("interval", "distance", "heartbeat", "accuracy",
                  "adaptive_tracking", "sync_mode", "sync_batch_size",
                  "sync_batch_interval", "heartbeat_max_age"))


def eligible(state, request, *, authorized, consent, approved, schema_valid):
    if not all(flag is True for flag in (authorized, consent, approved, schema_valid)):
        return False
    if (state.get("lastAck") or {}).get("status") != "rejected":
        return False
    try:
        applied = revision(request["expectedApplied"])
        rejected = revision(request["expectedRejected"])
        new = revision(request["revision"])
        highest = revision(state["highestIssued"])
        return (applied == state["applied"] and rejected == state["delivered"]
                and rejected == state["lastAck"]["revision"]
                and applied < rejected <= highest < new
                and set(request["settings"]) == KEYS)
    except (KeyError, ValueError, TypeError):
        return False


class RecoveryTests(unittest.TestCase):
    def setUp(self):
        self.state = acknowledge({"applied": 1, "delivered": 2, "highestIssued": 4,
                                  "lastAck": None},
                                 {"revision": 2, "status": "rejected", "reason": "validation_failed"},
                                 authorized=True, consent=True)
        self.request = {"expectedApplied": 1, "expectedRejected": 2, "revision": 5,
                        "settings": {"interval": 30, "distance": 25, "heartbeat": 300,
                                     "accuracy": "high", "adaptive_tracking": True,
                                     "sync_mode": "instant", "sync_batch_size": 25,
                                     "sync_batch_interval": 60, "heartbeat_max_age": 300}}

    def check(self, request=None, **flags):
        return eligible(self.state, self.request if request is None else request,
                        **({"authorized": True, "consent": True, "approved": True,
                            "schema_valid": True} | flags))

    def test_fresh_complete_snapshot(self):
        self.assertTrue(self.check())

    def test_scope_consent_approval_and_schema(self):
        for flag in ("authorized", "consent", "approved", "schema_valid"):
            self.assertFalse(self.check(**{flag: False}))

    def test_stale_preconditions_and_revision(self):
        for patch in ({"expectedApplied": 0}, {"expectedRejected": 3}, {"revision": 4},
                      {"revision": True}):
            self.assertFalse(self.check({**self.request, **patch}))

    def test_partial_or_forbidden_snapshot(self):
        for settings in ({"interval": 30}, {**self.request["settings"], "tracking": True}):
            self.assertFalse(self.check({**self.request, "settings": settings}))
