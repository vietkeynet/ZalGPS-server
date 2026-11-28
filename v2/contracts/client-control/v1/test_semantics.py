import unittest

from semantics import acknowledge, validate_release


class AckTests(unittest.TestCase):
    def setUp(self):
        self.state = {"applied": 1, "delivered": 3, "lastAck": None}
        self.ack = {"revision": 3, "status": "applied", "reason": "none"}

    def call(self, state=None, ack=None, **kwargs):
        return acknowledge(self.state if state is None else state,
                           self.ack if ack is None else ack,
                           **({"authorized": True, "consent": True} | kwargs))

    def test_applied_and_idempotent_retry(self):
        result = self.call()
        self.assertEqual(result["applied"], 3)
        self.assertEqual(self.call(result), result)
        self.assertEqual(self.state["applied"], 1)

    def test_deferred_then_applied(self):
        deferred = {**self.ack, "status": "deferred", "reason": "temporarily_unavailable"}
        result = self.call(ack=deferred)
        self.assertEqual(result["applied"], 1)
        self.assertEqual(self.call(result, deferred), result)
        self.assertEqual(self.call(result)["applied"], 3)

    def test_rejection_does_not_advance(self):
        rejected = {**self.ack, "status": "rejected", "reason": "validation_failed"}
        result = self.call(ack=rejected)
        self.assertEqual(result["applied"], 1)
        with self.assertRaises(ValueError):
            self.call(result)

    def test_stale_future_and_inconsistent_ack(self):
        for ack in ({**self.ack, "revision": 1}, {**self.ack, "revision": 4},
                    {**self.ack, "revision": True}, {**self.ack, "reason": "local_conflict"},
                    {**self.ack, "status": "deferred"}):
            with self.subTest(ack=ack), self.assertRaises(ValueError):
                self.call(ack=ack)

    def test_scope_and_consent_even_on_retry(self):
        result = self.call()
        for kwargs in ({"authorized": False}, {"consent": False}):
            with self.assertRaises(PermissionError):
                self.call(result, **kwargs)


class ReleaseTests(unittest.TestCase):
    def setUp(self):
        version = "10.2.0-beta.6"
        url = f"https://github.com/minhtuancn/traccar-client/releases/download/v{version}/zalgps-{version}.apk"
        self.artifact = {"version": version, "versionCode": 164, "apkUrl": url,
                         "size": 70000000, "sha256": "a" * 64}
        self.published = {"tag": "v" + version, "url": url, "draft": False, "prerelease": True,
                          "digest": "sha256:" + "a" * 64, "size": 70000000}

    def test_exact_published_asset(self):
        self.assertTrue(validate_release(self.artifact, self.published, 163))

    def test_reject_version_url_mismatch_and_downgrade(self):
        for artifact, installed in (
            ({**self.artifact, "apkUrl": self.artifact["apkUrl"].replace("beta.6", "beta.5")}, 163),
            (self.artifact, 164), (self.artifact, 165),
        ):
            with self.assertRaises(ValueError):
                validate_release(artifact, self.published, installed)

    def test_reject_draft_or_mismatching_asset(self):
        for change in ({"draft": True}, {"prerelease": False}, {"digest": "sha256:" + "b" * 64},
                       {"size": 1}, {"tag": "v10.2.0-beta.5"}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                validate_release(self.artifact, {**self.published, **change}, 163)
