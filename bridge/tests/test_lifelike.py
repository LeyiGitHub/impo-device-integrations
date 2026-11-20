"""Simulated runtime-status protocol, not hardware acceptance."""
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from impo_devices.core import DeviceError, utc
from impo_devices.lifelike import LifeLikeProvider


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        self.server.calls.append((self.path, self.headers.get("X-Internal-Token")))
        self.send_response(self.server.status)
        self.end_headers()
        self.wfile.write(json.dumps(self.server.body).encode())


class LifeLikeTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join()

    def setUp(self):
        self.server.status = 200
        self.server.calls = []
        self.server.body = {"device_id": "physical-1", "online": True, "connection_status": "online", "last_seen_at": utc()}
        self.env = patch.dict(os.environ, {"IMPO_LIFELIKE_TOKEN": "test-only-token"})
        self.env.start()
        self.addCleanup(self.env.stop)
        self.provider = LifeLikeProvider({"base_url": "http://127.0.0.1:"+str(self.server.server_port)}, "physical-1")

    def execute(self):
        return self.provider.execute("device.health", {}, request_id="r", deadline=time.time()+2)

    def test_fresh_observation_but_no_acoustic_claim(self):
        status, evidence = self.execute()
        self.assertEqual(status, "completed")
        self.assertTrue(evidence["physical_online"])
        self.assertEqual(evidence["operation_kind"], "read_only_status_query")
        self.assertEqual(self.server.calls, [("/internal/consumer/v1/devices/physical-1/runtime-status", "test-only-token")])

    def test_old_unknown_or_future_status_is_not_current_online(self):
        for timestamp in [None, "bad", utc(time.time()-600), utc(time.time()+60)]:
            self.server.body["last_seen_at"] = timestamp
            self.assertIsNone(self.execute()[1]["physical_online"])

    def test_wrong_physical_target_rejected(self):
        self.server.body["device_id"] = "other-device"
        with self.assertRaises(DeviceError):
            self.execute()

    def test_auth_network_and_route_failures_are_distinct_from_offline(self):
        for status, reason in [(401, "service_auth_rejected"), (404, "device_or_route_unavailable"), (502, "service_http_error")]:
            self.server.status = status
            state, evidence = self.execute()
            self.assertEqual(state, "failed")
            self.assertEqual(evidence["reason"], reason)
            self.assertIsNone(evidence["physical_online"])

    def test_no_control_or_cleartext_remote_credentials(self):
        for base in ["http://example.com", "https://token@example.com", "https://example.com?key=token"]:
            with self.assertRaises(DeviceError):
                LifeLikeProvider({"base_url": base}, "physical-1")
        with self.assertRaises(DeviceError):
            self.provider.execute("speaker.say", {"text": "do not send"}, request_id="r", deadline=time.time()+3)
        self.assertFalse(self.server.calls)


if __name__ == "__main__":
    unittest.main()
