import json
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

from test_tool import peripheral_suite as suite
from test_tool.mass_tool_support import AdbDevice, load_v2_bench_module


class PeripheralSuiteTest(unittest.TestCase):
    def setUp(self):
        self.device = AdbDevice("duplicate", "device", 1, "usb-1")
        self.peer = AdbDevice("duplicate", "device", 2, "usb-2")

    def test_bench_runtime_uses_new_tools_path_and_both_touch_inputs(self):
        module = load_v2_bench_module()
        self.assertEqual(Path(module.__file__).parent.name, "tools")
        self.assertIn("PA13", module.HTML)
        self.assertIn("v2hw touch all", module.FAST_ROTATION)

    def test_dynamic_modules_are_isolated_and_packaged_assets_exist(self):
        first = suite.load_tool("nfc_peer_dashboard")
        second = suite.load_tool("nfc_peer_dashboard")
        self.assertIsNot(first, second)
        first.PEER_READER_ID = "test"
        self.assertNotEqual(second.PEER_READER_ID, "test")
        for module in (first, second):
            sys.modules.pop(module.__name__, None)
        for name in ("tdoa_direction_dashboard", "nfc_board_pair_test",
                     "nfc_speed_test", "quadruped_motion_studio"):
            module = suite.load_tool(name)
            sys.modules.pop(module.__name__, None)
        self.assertTrue((suite.bundled_resource_root() / "tools/quadruped_studio_assets/studio.js").is_file())

    def test_existing_web_provisioning_controls_are_preserved(self):
        module = load_v2_bench_module()
        self.assertEqual(module.build_command("netcfg_portal_start", {}), ["v2hw", "netcfg", "start"])
        self.assertEqual(module.build_command("netcfg_portal_stop", {}), ["v2hw", "netcfg", "stop"])
        self.assertIn("netcfg_status", module.HTML)
        result = module.parse_netcfg_portal("netcfg portal=active ssid=ARCS-1234 ip=192.168.4.1 http=80 dns=53")
        self.assertTrue(result["portal_active"])
        self.assertEqual(result["ip"], "192.168.4.1")

    def test_pair_accepts_arbitrary_distinct_chipids_but_not_same_transport(self):
        ids = ("0011223344556677", "8899aabbccddeeff")
        suite.validate_pair(self.device, self.peer, ids)
        with self.assertRaises(ValueError):
            suite.validate_pair(self.device, self.device, ids)
        with self.assertRaises(ValueError):
            suite.validate_pair(self.device, self.peer, ids, product_peer=True)
        suite.validate_pair(self.device, self.peer,
                            (suite.PEER_READER, suite.PEER_TARGET), product_peer=True)

    def test_reports_never_auto_pass_or_export_cloud_secrets(self):
        report = suite.make_smoke_report("0011223344556677", self.device, {}, "", "bench",
                    {"running": True, "nfc": {"status": 0}, "cloud": {"key": "secret"},
                     "events": ["password"], "stale": True})
        self.assertEqual(report["overall"], "未完成")
        self.assertEqual(set(report["results"].values()), {"未测"})
        self.assertNotIn("secret", json.dumps(report))
        self.assertNotIn("password", json.dumps(report))
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "result.json"
            suite.export_smoke_report(path, report)
            with self.assertRaises(FileExistsError):
                suite.export_smoke_report(path, report)

    def test_production_motion_requires_new_power_and_bounded_lease(self):
        module = load_v2_bench_module()
        bench = module.TestBench("unused-adb", 1, 16000)
        bench.set_servo_armed(True)
        calls = []
        def exchange(command, budget):
            calls.append(command)
            if command == "v2hw power":
                return ["VBAT/servo pin2=3900mV level=80% battery=present", "ok"], False
            return ["ok"], False
        bench._exchange = exchange
        self.assertTrue(bench.run_command("servo_sweep_start", {"channel": 0})["ok"])
        self.assertEqual(calls[:2], ["v2hw power", "v2hw servo watchdog 5000"])
        bench.set_servo_armed(False)
        self.assertEqual(calls[-1], "v2hw servo all-off")
        bench.stop()

    def test_production_motion_rejects_low_power_and_unconfirmed_watchdog(self):
        module = load_v2_bench_module()
        for lines in (["VBAT/servo pin2=3200mV level=0% battery=present", "ok"], []):
            bench = module.TestBench("unused-adb", 1, 16000)
            bench.set_servo_armed(True)
            bench._exchange = Mock(return_value=(lines, False))
            self.assertFalse(bench.run_command("servo_sweep_start", {})["ok"])
            self.assertEqual(bench._exchange.call_count, 1)
        bench = module.TestBench("unused-adb", 1, 16000)
        bench.set_servo_armed(True)
        bench._exchange = Mock(side_effect=[
            (["VBAT/servo pin2=3900mV level=80% battery=present", "ok"], False),
            (["v2hw command failed: -22"], False)])
        self.assertFalse(bench.run_command("servo_test", {})["ok"])
        self.assertEqual(bench._exchange.call_count, 2)

    def test_cleanup_failure_blocks_switch_and_can_retry(self):
        server = suite.PeripheralServer(Path("unused-adb"))
        server._cleanup = Mock(side_effect=[RuntimeError("busy"), None])
        with self.assertRaises(RuntimeError):
            server.start("tdoa", self.device)
        self.assertIsNotNone(server._cleanup)
        server.stop()
        self.assertIsNone(server._cleanup)

    def test_loopback_lifecycle_with_fake_direction_monitor(self):
        backend = Mock()
        backend.snapshot.return_value = {"running": True}
        from http.server import BaseHTTPRequestHandler
        module = SimpleNamespace(DirectionMonitor=Mock(return_value=backend),
                                 Handler=BaseHTTPRequestHandler, __name__="fake")
        server = suite.PeripheralServer(Path("unused-adb"))
        with patch.object(suite, "load_tool", return_value=module):
            try:
                url = server.start("tdoa", self.device)
                self.assertTrue(url.startswith("http://127.0.0.1:"))
                self.assertEqual(server.snapshot(), {"running": True})
                module.DirectionMonitor.assert_called_once_with("unused-adb", 1, 16000)
            finally:
                server.stop()
        backend.stop.assert_called_once()
        self.assertIsNone(server.url)


if __name__ == "__main__":
    unittest.main()
