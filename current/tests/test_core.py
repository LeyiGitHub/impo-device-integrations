"""Simulation only: risk-focused routing, journal and restart verification."""
import concurrent.futures
import json
from pathlib import Path
import tempfile
import time
import unittest

from impo_devices.config import identity
from impo_devices.core import Controller, DeviceError, Journal, Registry


class Provider:
    commands = {"speaker.say", "speaker.set_volume", "device.health"}

    def __init__(self):
        self.calls = []
        self.fail = False

    def execute(self, command, params, **kwargs):
        self.calls.append((command, params))
        if self.fail:
            raise TimeoutError("potential secret intentionally not logged")
        return "submitted", {"service_accepted": True, "execution_completed": None}


class CoreTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.devices = [{"id": k, "owner_ref": "account-1", "physical_device_id": "physical-"+k,
                         "aliases": ["办公桌"], "enabled": True,
                         "commands": list(Provider.commands), "allowed_targets": ["b"]} for k in ["a", "b"]]
        self.provider = Provider()
        self.journal = Journal(Path(self.tmp.name)/"commands.sqlite3")
        self.registry = Registry(self.devices)
        self.controller = Controller(self.registry, self.journal, {"a": self.provider, "b": self.provider})

    def call(self, request="request-1", target="a", **kwargs):
        return self.controller.execute("a", target, "speaker.say", {"text": "连接成功"},
                                       request, kwargs.get("deadline", time.time()+10))

    def test_ambiguous_unknown_and_cross_account_never_dispatch(self):
        for name in ["办公桌", "missing"]:
            with self.assertRaises(DeviceError):
                self.call(target=name)
        self.devices[1]["owner_ref"] = "account-2"
        self.controller.registry = Registry(self.devices)
        with self.assertRaises(DeviceError):
            self.call(target="b")
        self.assertFalse(self.provider.calls)

    def test_cross_device_requires_allowlist(self):
        self.devices[0]["allowed_targets"] = []
        with self.assertRaises(DeviceError):
            self.call(target="b")
        self.assertFalse(self.provider.calls)

    def test_duplicate_survives_restart_and_concurrency(self):
        with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
            results = list(pool.map(lambda _: self.call(), range(12)))
        self.assertEqual(len(self.provider.calls), 1)
        self.assertTrue(any(r["duplicate"] for r in results))
        other = Controller(self.registry, Journal(self.journal.path), {"a": self.provider})
        result = other.execute("a", "a", "speaker.say", {"text": "连接成功"}, "request-1", time.time()+10)
        self.assertTrue(result["duplicate"])
        self.assertEqual(len(self.provider.calls), 1)
        with self.assertRaises(DeviceError):
            other.execute("a", "a", "speaker.say", {"text": "另一个动作"}, "request-1", time.time()+10)

    def test_expired_command_not_dispatched_after_reconnect(self):
        self.assertEqual(self.call(deadline=time.time()-1)["status"], "expired")
        self.assertEqual(self.call()["status"], "expired")
        self.assertFalse(self.provider.calls)

    def test_unknown_timeout_is_not_retried(self):
        self.provider.fail = True
        self.assertEqual(self.call()["status"], "unknown")
        self.assertEqual(self.call()["status"], "unknown")
        self.assertEqual(len(self.provider.calls), 1)

    def test_crash_after_intent_does_not_replay(self):
        self.journal.begin("a", "request-1", "a", "physical-a", "speaker.say", {"text": "连接成功"}, time.time()+10)
        self.assertEqual(self.call()["status"], "unknown")
        self.assertFalse(self.provider.calls)

    def test_service_success_is_not_physical_completion(self):
        result = self.call()
        self.assertEqual(result["status"], "submitted")
        self.assertIsNone(result["evidence"]["execution_completed"])
        with self.assertRaises(DeviceError):
            self.journal.finish("a", "request-1", "completed", {"http_status": 200})

    def test_invalid_and_unsupported_commands_do_not_dispatch(self):
        for cmd, params in [("system.run", {"command": "anything"}),
                            ("speaker.set_volume", {"volume": True}),
                            ("speaker.set_volume", {"volume": 101}),
                            ("speaker.say", {"text": "", "url": "bad"})]:
            with self.assertRaises(DeviceError):
                self.controller.execute("a", "a", cmd, params, "r", time.time()+5)
        self.assertFalse(self.provider.calls)

    def test_identity_reused_but_conflicting_mapping_is_rejected(self):
        first = identity(self.tmp.name, self.devices[0])
        self.assertEqual(first, identity(self.tmp.name, self.devices[0]))
        changed = dict(self.devices[0], physical_device_id="other-robot")
        with self.assertRaises(DeviceError):
            identity(self.tmp.name, changed)
        with self.assertRaises(DeviceError):
            identity(self.tmp.name, dict(self.devices[0], product_id="different-product"))

    def test_hidden_directory_device_id_cannot_reuse_reachy_state(self):
        with self.assertRaises(DeviceError):
            Registry([dict(self.devices[0], id=".bridge")])

    def test_corrupt_identity_does_not_silently_create_new_gadget(self):
        identity(self.tmp.name, self.devices[0])
        (Path(self.tmp.name)/"a"/"identity.json").write_text("broken")
        with self.assertRaises(json.JSONDecodeError):
            identity(self.tmp.name, self.devices[0])

    def test_phone_coordinates_and_custom_zone_only_returned_to_caller(self):
        class Phone:
            commands = {"phone.locate"}
            def execute(self, *args, **kwargs):
                return "completed", {"execution_completed": True, "coordinates": {"latitude": 12.34567, "longitude": 76.54321},
                                     "area_or_place": "private-exact-location", "sampling_at": None}
        self.devices[0]["commands"].append("phone.locate")
        self.controller.providers["a"] = Phone()
        result = self.controller.execute("a", "a", "phone.locate", {}, "locate-1", time.time()+10)
        self.assertEqual(result["evidence"]["area_or_place"], "private-exact-location")
        self.assertIsNone(self.journal.get("a", "locate-1")["evidence"]["area_or_place"])
        content = self.journal.path.read_bytes()
        for sensitive in [b"12.34567", b"76.54321", b"private-exact-location"]:
            self.assertNotIn(sensitive, content)

    def test_expiry_between_claim_and_provider_dispatch_remains_expired(self):
        class Expiring(Provider):
            def execute(self, *args, **kwargs):
                return "expired", {"not_dispatched": True, "reason": "deadline_expired"}
        self.controller.providers["a"] = Expiring()
        self.assertEqual(self.call()["status"], "expired")


if __name__ == "__main__":
    unittest.main()
