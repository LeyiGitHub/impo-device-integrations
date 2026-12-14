import json
from pathlib import Path
import tempfile
import unittest

from impo_devices.authorize import save_private
from impo_devices.xiaoling_pairing import PairingError, pair


class XiaolingPairingTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        save_private(self.directory / "identity.json", {"physical_device_id": "a" * 16})
        save_private(self.directory / "native-identity.json",
                     {"device_id": "a" * 16, "product_id": "native-product"})
        self.original = {p.name: p.read_bytes() for p in self.directory.iterdir()}
        self.calls = []

    def exchange(self, origin, body):
        self.calls.append((origin, body))
        return {"data": {"device_id": "a" * 16, "product_id": "native-product",
                         "binding_id": "binding", "connector_id": "connector", "api_token": "private-token"}}

    def test_only_the_matching_device_is_saved_without_changing_native_identity(self):
        result = pair(self.directory, "production", "test-code", exchange=self.exchange)
        self.assertTrue(result["paired"])
        self.assertFalse(result["tools_activated"])
        self.assertNotIn("api_token", result)
        for name, content in self.original.items():
            self.assertEqual((self.directory / name).read_bytes(), content)
        saved = self.directory / "xiaoling-connector.json"
        self.assertEqual(saved.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.calls[0][0], "https://api.listenai.com")
        self.assertNotIn("test-code", (self.directory / "xiaoling-exchange-intent.json").read_text())
        with self.assertRaises(PairingError):
            pair(self.directory, "production", "test-code", exchange=self.exchange)
        self.assertEqual(len(self.calls), 1)

    def test_uncertain_exchange_never_reissues_or_replaces_the_instance(self):
        def fail(origin, body):
            self.calls.append((origin, body))
            raise TimeoutError()
        with self.assertRaises(TimeoutError):
            pair(self.directory, "production", "test-code", exchange=fail)
        before = (self.directory / "xiaoling-exchange-intent.json").read_bytes()
        with self.assertRaises(PairingError):
            pair(self.directory, "production", "another-code", exchange=self.exchange)
        self.assertEqual(before, (self.directory / "xiaoling-exchange-intent.json").read_bytes())
        self.assertEqual(len(self.calls), 1)

    def test_wrong_device_is_quarantined_and_cannot_activate_tools(self):
        def wrong(origin, body):
            result = self.exchange(origin, body)
            result["data"]["device_id"] = "b" * 16
            return result
        with self.assertRaisesRegex(PairingError, "paired_device_mismatch_no_activation"):
            pair(self.directory, "staging", "test-code", exchange=wrong)
        self.assertFalse((self.directory / "xiaoling-connector.json").exists())
        self.assertTrue((self.directory / "xiaoling-exchange-quarantine.json").exists())

    def test_invalid_environment_and_mismatched_local_identity_cannot_transmit_code(self):
        with self.assertRaises(PairingError):
            pair(self.directory, "https://unrelated.invalid", "test-code", exchange=self.exchange)
        save_private(self.directory / "native-identity.json",
                     {"device_id": "b" * 16, "product_id": "native-product"})
        with self.assertRaises(PairingError):
            pair(self.directory, "production", "test-code", exchange=self.exchange)
        self.assertFalse(self.calls)


if __name__ == "__main__":
    unittest.main()
