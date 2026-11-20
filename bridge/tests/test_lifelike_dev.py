"""SIMULATED gateway tests. No LifeLike cloud or physical device is contacted."""
from copy import deepcopy
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from impo_devices.core import Controller, DeviceError, Journal, Registry, utc
from impo_devices.lifelike_dev import LifeLikeDevProvider


class FakeGateway(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def respond(self, status, payload):
        raw = json.dumps(payload).encode()
        self.send_response(status)
        self.end_headers()
        try:
            self.wfile.write(raw)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def do_GET(self):
        self.server.calls.append(("GET", self.path, None, dict(self.headers)))
        if self.path.startswith("/internal/"):
            if self.headers.get("X-Internal-Token") != "test-internal":
                return self.respond(401, {"error": "invalid_internal_token"})
            self.server.runtime_reads += 1
            data = deepcopy(self.server.runtime)
            if self.server.runtime_reads == 2:
                data.update(self.server.second_runtime)
            return self.respond(self.server.runtime_status, data)
        if self.headers.get("X-Debug-Token") != "test-debug":
            return self.respond(401, {"error": "invalid_debug_token"})
        self.respond(200, self.server.twin)

    def do_POST(self):
        payload = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
        self.server.calls.append(("POST", self.path, payload, dict(self.headers)))
        if self.headers.get("X-Debug-Token") != "test-debug":
            return self.respond(401, {"error": "invalid_debug_token"})
        catalog = deepcopy(self.server.catalog)
        if payload.get("execute") is False:
            return self.respond(self.server.catalog_status, {"capabilities": catalog})
        tool = payload["tool_name"]
        body = ({"tool": tool, "content": "执行成功"} if tool == "ls.playback_control" else
                {"tool": tool, "content": [{"type": "text", "text": "已设置音量为%d%%" %
                 self.server.reported_volume}], "isError": False})
        result = dict(catalog)
        result.pop("tools")
        result.pop("observed_at")
        result.update(action_id="debug_mcp_generated1", status="ack_success", completed_at=utc(),
                      result={"mcp": body})
        result.update(self.server.result_changes)
        reply = {"capabilities": catalog, "result": result}
        if self.server.effect_delay:
            time.sleep(self.server.effect_delay)
        self.respond(self.server.effect_status, reply)


class LifeLikeDevTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), FakeGateway)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join()

    def setUp(self):
        self.env = patch.dict(os.environ, {"IMPO_LIFELIKE_TOKEN": "test-internal",
                                          "IMPO_LIFELIKE_DEBUG_TOKEN": "test-debug"})
        self.env.start()
        self.addCleanup(self.env.stop)
        self.server.calls, self.server.runtime_reads = [], 0
        self.server.runtime = {"device_id": "ls26-test", "online": True,
                               "connection_status": "online", "session_id": "session-test",
                               "last_seen_at": utc(), "source": "device-gateway-runtime"}
        self.server.twin = {"tenant_id": "tenant-test", "product_id": "product-test",
                            "device_id": "ls26-test", "session_id": "session-test",
                            "last_seen_at": utc(), "connection_status": "online"}
        self.server.catalog = {"product_id": "product-test", "device_id": "ls26-test",
                               "session_id": "session-test", "catalog_version": "catalog-test",
                               "observed_at": utc(), "tools": [{"name": "ls.set_volume"},
                               {"name": "ls.playback_control"}]}
        self.server.second_runtime, self.server.result_changes = {}, {}
        self.server.runtime_status = self.server.catalog_status = self.server.effect_status = 200
        self.server.effect_delay, self.server.reported_volume = 0, 30
        self.config = {"development_control": True, "tenant_id": "tenant-test", "product_id": "product-test",
                       "base_url": "http://127.0.0.1:" + str(self.server.server_port),
                       "request_timeout_seconds": .2}
        self.provider = LifeLikeDevProvider(self.config, "ls26-test")

    def execute(self, command="speaker.stop", params=None, deadline=None):
        return self.provider.execute(command, params or {}, request_id="request-test",
                                     deadline=time.time() + 5 if deadline is None else deadline)

    def effects(self):
        return [c for c in self.server.calls if c[0] == "POST" and c[2].get("execute") is True]

    def test_requires_explicit_opt_in_loopback_and_separate_credentials(self):
        for changes in ({"development_control": False}, {"development_control": "true"},
                        {"base_url": "https://gateway-test.dbpi.cloud"},
                        {"base_url": "http://192.168.1.8:18080"},
                        {"base_url": "http://127.0.0.1:bad"},
                        {"base_url": "http://localhost:1/path"},
                        {"base_url": "http://user:pass@127.0.0.1:1"},
                        {"debug_token_env": "IMPO_LIFELIKE_TOKEN"},
                        {"status_max_age_seconds": float("nan")}):
            with self.subTest(changes=changes), self.assertRaises(DeviceError):
                LifeLikeDevProvider(dict(self.config, **changes), "ls26-test")
        self.assertNotIn("speaker.say", self.provider.commands)
        self.assertEqual(self.server.calls, [])

    def test_loopback_controls_bypass_ambient_http_proxy(self):
        with patch.dict(os.environ, {"http_proxy": "http://127.0.0.1:1", "HTTP_PROXY": "http://127.0.0.1:1",
                                     "no_proxy": "", "NO_PROXY": ""}):
            self.provider = LifeLikeDevProvider(self.config, "ls26-test")
            self.assertEqual(self.execute()[0], "device_received")
        self.assertEqual(len(self.effects()), 1)

    def test_stop_uses_exact_tool_and_only_claims_correlated_device_ack(self):
        state, evidence = self.execute()
        self.assertEqual(state, "device_received")
        self.assertTrue(evidence["device_received"])
        self.assertIsNone(evidence["execution_started"])
        self.assertIsNone(evidence["execution_completed"])
        self.assertEqual(evidence["gateway_action_id"], "debug_mcp_generated1")
        self.assertEqual(evidence["request_id"], "request-test")
        effect = self.effects()[0]
        self.assertEqual(effect[1], "/debug/mcp/call")
        self.assertEqual(effect[2], {"session_id": "session-test", "tool_name": "ls.playback_control",
                                     "arguments": {"intent": "STOP"}, "execute": True})
        self.assertEqual(self.server.runtime_reads, 2)
        self.assertEqual(len(self.server.calls), 5)
        for method, path, payload, headers in self.server.calls:
            if path.startswith("/internal/"):
                self.assertEqual(headers["X-Internal-Token"], "test-internal")
                self.assertNotIn("X-Debug-Token", headers)
            else:
                self.assertEqual(headers["X-Debug-Token"], "test-debug")
                self.assertNotIn("X-Internal-Token", headers)

    def test_volume_minimum_is_explicit_and_returned_value_is_receipt(self):
        state, evidence = self.execute("speaker.set_volume", {"volume": 0})
        self.assertEqual(state, "failed")
        self.assertEqual(evidence["minimum_volume"], 10)
        self.assertEqual(self.server.calls, [])
        self.server.reported_volume = 35
        state, evidence = self.execute("speaker.set_volume", {"volume": 30})
        self.assertEqual(state, "device_received")
        self.assertEqual(evidence["reported_volume"], 35)
        self.assertEqual(self.effects()[0][2]["arguments"], {"intent": "set", "value": "30", "unit": "百分比"})

    def test_bad_runtime_identity_offline_stale_or_missing_session_never_dispatch(self):
        for changes in ({"device_id": "other"}, {"online": False}, {"last_seen_at": utc(time.time()-1000)},
                        {"last_seen_at": utc(time.time()+60)}, {"session_id": ""}, {"source": "other"}):
            with self.subTest(changes=changes):
                original = dict(self.server.runtime)
                self.server.runtime.update(changes)
                state, evidence = self.execute()
                self.assertEqual(state, "failed")
                self.assertTrue(evidence["not_dispatched"])
                self.assertEqual(self.effects(), [])
                self.server.runtime = original

    def test_wrong_twin_owner_product_or_session_never_dispatch(self):
        for field in ("tenant_id", "product_id", "device_id", "session_id"):
            with self.subTest(field=field):
                original = self.server.twin[field]
                self.server.twin[field] = "other"
                self.assertEqual(self.execute()[0], "failed")
                self.assertEqual(self.effects(), [])
                self.server.twin[field] = original

    def test_current_capability_must_match_identity_and_supported_tool(self):
        for changes in ({"product_id": "other"}, {"device_id": "other"}, {"session_id": "old-session"},
                        {"tools": [{"name": "unrelated.shell"}]}, {"observed_at": utc(time.time()-1000)}):
            with self.subTest(changes=changes):
                original = deepcopy(self.server.catalog)
                self.server.catalog.update(changes)
                self.assertEqual(self.execute()[0], "failed")
                self.assertEqual(self.effects(), [])
                self.server.catalog = original

    def test_reconnection_between_preflight_and_effect_does_not_retarget(self):
        self.server.second_runtime = {"session_id": "replacement-session"}
        state, evidence = self.execute()
        self.assertEqual((state, evidence["reason"]), ("failed", "session_changed"))
        self.assertEqual(self.effects(), [])

    def test_preflight_http_error_is_failed_and_does_not_send_effect(self):
        self.server.catalog_status = 503
        state, evidence = self.execute()
        self.assertEqual(state, "failed")
        self.assertTrue(evidence["not_dispatched"])
        self.assertEqual(evidence["http_status"], 503)
        self.assertEqual(self.effects(), [])

    def test_effect_http_error_or_wrong_ack_is_unknown_without_retry(self):
        self.server.effect_status = 500
        self.assertEqual(self.execute()[0], "unknown")
        self.assertEqual(len(self.effects()), 1)
        self.server.effect_status = 200
        for changes in ({"session_id": "other"}, {"device_id": "other"}, {"product_id": "other"},
                        {"status": "dispatched"}, {"action_id": ""}, {"catalog_version": "other"},
                        {"result": {"mcp": {"tool": "wrong", "content": "执行成功"}}}):
            with self.subTest(changes=changes):
                before = len(self.effects())
                self.server.result_changes = changes
                self.assertEqual(self.execute()[0], "unknown")
                self.assertEqual(len(self.effects()), before + 1)

    def test_deadline_and_invalid_parameters_never_send_effect(self):
        state, evidence = self.execute(deadline=time.time()-1)
        self.assertEqual(state, "failed")
        self.assertTrue(evidence["not_dispatched"])
        for command, params in (("speaker.say", {"text": "no"}), ("speaker.stop", {"target": "other"}),
                                ("speaker.set_volume", {"volume": True}), ("speaker.set_volume", {"volume": 101})):
            with self.subTest(command=command), self.assertRaises(DeviceError):
                self.execute(command, params)
        self.assertEqual(self.server.calls, [])

    def test_missing_or_swapped_credentials_never_send_effect(self):
        with patch.dict(os.environ, {"IMPO_LIFELIKE_DEBUG_TOKEN": ""}):
            self.assertEqual(self.execute()[0], "failed")
        with patch.dict(os.environ, {"IMPO_LIFELIKE_DEBUG_TOKEN": "test-internal"}):
            self.assertEqual(self.execute()[0], "failed")
        self.assertEqual(self.effects(), [])

    def test_timeout_is_unknown_and_root_journal_prevents_duplicate_replay(self):
        self.provider = LifeLikeDevProvider(dict(self.config, request_timeout_seconds=.05), "ls26-test")
        self.server.effect_delay = .15
        device = {"id": "arcs", "owner_ref": "owner-test", "enabled": True,
                  "physical_device_id": "ls26-test", "commands": ["speaker.stop"]}
        with tempfile.TemporaryDirectory() as tmp:
            controller = Controller(Registry([device]), Journal(Path(tmp)/"operations.sqlite3"), {"arcs": self.provider})
            first = controller.execute("arcs", "arcs", "speaker.stop", {}, "stable-request", time.time()+5)
            second = controller.execute("arcs", "arcs", "speaker.stop", {}, "stable-request", time.time()+5)
            self.assertEqual(first["status"], "unknown")
            self.assertEqual(second["status"], "unknown")
            self.assertTrue(second["duplicate"])
            self.assertEqual(len(self.effects()), 1)
        time.sleep(.18)  # let the fake handler finish before shared test state resets


if __name__ == "__main__":
    unittest.main()
