"""Synthetic current-protocol pairing; no real account or credentials."""
import json
from pathlib import Path
import stat
import tempfile
import unittest

from impo_devices.account_pairing import pair_account
from impo_devices.authorize import AuthorizationError


class AccountPairingTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name) / "node"
        self.stable = {"node_id": "stable-original-node",
                       "product_id": "a6a6c96d-f18d-4ab8-9fd5-6e43ea6cfc43"}
        self.options = dict(key="impo_dev_SYNTHETIC_ONLY", name="USB box",
                            stable=self.stable, state_dir=self.directory)
        self.reply = {"pairing": {"token_type": "device", "access_token": "fake_access",
                                 "refresh_token": "fake_refresh", "api_url_v2": "https://gadgets.impo.ai",
                                 "noise_host": "noise.impo.ai"}}

    def test_persists_intent_preserves_node_and_refuses_existing_tokens(self):
        def call(api, path, key, body):
            saved = json.loads((self.directory / "account-pairing-request.json").read_text())
            self.assertEqual(saved["requestId"], body["requestId"])
            self.assertEqual(saved["status"], "issuance_unknown")
            self.assertEqual(path, "/pairings")
            return 201, self.reply, 10
        result = pair_account(**self.options, call=call)
        self.assertEqual(result["status"], "paired")
        path = self.directory / "pairing.json"
        original = path.read_bytes()
        self.assertEqual(json.loads(original)["node_id"], self.stable["node_id"])
        self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)
        with self.assertRaisesRegex(AuthorizationError, "preserved"):
            pair_account(**self.options, call=lambda *a: self.fail("Must not issue again"))
        self.assertEqual(path.read_bytes(), original)

    def test_unknown_response_resumes_same_uuid_and_rejects_changed_scope(self):
        bodies = []
        def unknown(api, path, key, body):
            bodies.append(body)
            return 503, {}, 10
        with self.assertRaises(AuthorizationError):
            pair_account(**self.options, call=unknown)
        changed = dict(self.options, name="another box")
        with self.assertRaises(AuthorizationError):
            pair_account(**changed, call=lambda *a: self.fail("Scope must be checked first"))
        def recovered(api, path, key, body):
            self.assertEqual(body, bodies[0])
            return 200, self.reply, 10
        pair_account(**self.options, call=recovered)
        intent = (self.directory / "account-pairing-request.json").read_text()
        self.assertNotIn(self.options["key"], intent)
        self.assertNotIn("fake_access", intent)

    def test_invalid_response_never_creates_pairing(self):
        with self.assertRaises(AuthorizationError):
            pair_account(**self.options, call=lambda *a: (200, {"pairing": {}}, 10))
        self.assertFalse((self.directory / "pairing.json").exists())
