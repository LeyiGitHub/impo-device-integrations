import unittest
from unittest.mock import Mock, patch

from impo_devices.ha_events import Bridge


class TuyaGatewayTests(unittest.TestCase):
    def setUp(self):
        self.bridge = Bridge.__new__(Bridge)
        self.bridge.camera = Mock()
        self.bridge.camera.capture.return_value = {"source": "xiaomi"}

    def test_existing_and_explicit_xiaomi_do_not_call_tuya(self):
        for params in ({}, {"camera": "xiaomi"}):
            self.assertEqual(self.bridge.command("camera.capture", params, 2000)["payload"]["source"], "xiaomi")
        self.assertEqual(self.bridge.camera.capture.call_count, 2)

    @patch("impo_devices.ha_tuya.command", return_value={"source": "tuya"})
    def test_tuya_capture_selects_only_tuya(self, command):
        self.assertEqual(self.bridge.command("camera.capture", {"camera": "tuya"}, 2000)["payload"]["source"], "tuya")
        command.assert_called_once_with("camera.capture", {"camera": "tuya"}, 2000)
        self.bridge.camera.capture.assert_not_called()

    @patch("impo_devices.ha_tuya.request")
    def test_reject_unknown_direction_and_caller_selected_camera(self, request):
        for name, params in [("tuya.move", {"direction": "cruise"}), ("camera.capture", {"camera": "other"}),
                             ("tuya.move", {"direction": "up", "seconds": 300})]:
            self.assertFalse(self.bridge.command(name, params, 2000)["ok"])
        request.assert_not_called()

    @patch("impo_devices.ha_tuya.request", return_value=b"[]")
    def test_stop_dispatch(self, request):
        result = self.bridge.command("tuya.move", {"direction": "stop"}, 4000)
        self.assertTrue(result["ok"])
        request.assert_called_once_with("services/impo_tuya/move", 3.5, {"direction": "stop"})
