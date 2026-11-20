import json
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import patch

from impo_devices.core import DeviceError, Registry
from impo_devices.usb_acceptance import execute, validate_plan


class AcceptanceTests(unittest.TestCase):
    def setUp(self):
        self.device = {"id": "arcs-mini", "physical_device_id": "test-chip", "owner_ref": "owner", "enabled": True,
                       "route": "ls26_usb", "commands": ["device.health", "speaker.set_volume"], "service": {}}
        self.plan = {"version": 1, "device": "arcs-mini", "physical_device_id": "test-chip", "config_sha256": "test-digest",
                     "expected_volume": 80, "target_volume": 75, "request_id": "usb-accept-test", "expires_at_epoch": time.time()+100}

    def test_mapping_change_expiry_and_increases_cannot_dispatch(self):
        for change in [{"config_sha256": "different"}, {"physical_device_id": "wrong"}, {"expires_at_epoch": 1},
                       {"target_volume": 80}, {"target_volume": 85}, {"target_volume": 9}, {"target_volume": 70}]:
            with self.assertRaises(DeviceError):
                validate_plan(dict(self.plan, **change), self.device, "test-digest", time.time())

    def test_duplicate_after_restart_never_writes_and_readback_uses_new_provider(self):
        calls, providers = [], []
        class Provider:
            commands = {"device.health", "speaker.set_volume"}
            value = 80
            def __init__(self, *args, **kwargs):
                self.number = len(providers)
                providers.append(self)
            def execute(self, command, params, **kwargs):
                calls.append((self.number, command))
                if command == "speaker.set_volume":
                    Provider.value = params["volume"]
                    return "device_received", {"device_received": True, "execution_completed": None}
                return "completed", {"volume": Provider.value, "execution_completed": True}
        with tempfile.TemporaryDirectory() as tmp:
            state = Path(tmp)
            path = state/"acceptance/ls26-volume-once.json"
            path.parent.mkdir()
            path.write_text(json.dumps(self.plan))
            with patch("impo_devices.usb_acceptance.context", return_value=(Registry([self.device]), state, self.device, "test-digest")), \
                 patch("impo_devices.usb_acceptance.LS26USBProvider", Provider):
                one = execute()
                self.assertEqual(one["status"], "device_setting_and_readback_verified")
                self.assertEqual(one["physical_effect"], "awaiting_user_observation")
                two = execute()
                self.assertEqual(two["status"], "existing_result_not_redispatched")
        self.assertEqual(calls, [(0, "speaker.set_volume"), (1, "device.health")])


if __name__ == "__main__":
    unittest.main()
