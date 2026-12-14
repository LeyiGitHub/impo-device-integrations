import concurrent.futures
import copy
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import tempfile
import threading
import time
import unittest

from impo_devices.core import DeviceError
from impo_devices.xiaowei_network import EXTENSION, NetworkWakeup, control_handler


class NetworkTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.wake = NetworkWakeup("f17c0a1a5628d2ad", Path(self.tmp.name))
        self.seq = 0
        self.boot = "a" * 32

    def tearDown(self):
        self.wake.close()
        self.tmp.cleanup()

    def beat(self, active=0, response=None, **updates):
        self.seq += 1
        value = dict(protocol=1, extension=EXTENSION, chip=self.wake.chip, boot=self.boot,
                     seq=self.seq, tick=1000+self.seq,
                     status=f"xiaowei connected=0 active={active} uploading=0 aec_available=1 "
                            "status=0 rx_overflow=0 tx_failures=0 rejected_audio=0")
        if response is not None:
            value["response"] = response
        value.update(updates)
        return self.wake.exchange(value)

    def test_status_requires_fresh_device_heartbeat_not_bridge_registration(self):
        with self.assertRaisesRegex(DeviceError, "No recent"):
            self.wake.run("status")
        self.beat()
        self.assertTrue(self.wake.run("status")["physical_online"])
        self.wake.last_seen -= 6
        self.assertFalse(self.wake.snapshot()["physical_online"])
        with self.assertRaises(DeviceError):
            self.wake.run("start")

    def test_start_is_consumed_once_and_returns_matching_device_ack(self):
        self.beat()
        with concurrent.futures.ThreadPoolExecutor() as pool:
            future = pool.submit(self.wake.run, "start")
            while self.wake.pending is None:
                time.sleep(.001)
            command = self.beat()["command"]
            self.assertNotIn("command", self.beat())
            result = self.beat(active=1, response=dict(id=command["id"], ok=True, changed=True))
            self.assertEqual(result["ack_id"], command["id"])
            evidence = future.result(1)
        self.assertEqual(evidence["network_request_id"], command["id"])
        self.assertEqual(evidence["transport"], "https_outbound")
        self.assertFalse(evidence["audible_effect_verified"])

    def test_boot_change_invalidates_pending_and_old_boot_cannot_return(self):
        self.beat()
        with concurrent.futures.ThreadPoolExecutor() as pool:
            future = pool.submit(self.wake.run, "start")
            while self.wake.pending is None:
                time.sleep(.001)
            self.beat()
            self.boot = "b" * 32
            self.beat()
            with self.assertRaises(DeviceError):
                future.result(1)
        with self.assertRaises(ValueError):
            self.beat(boot="a" * 32)

    def test_lost_http_command_response_is_not_requeued(self):
        self.beat()
        with concurrent.futures.ThreadPoolExecutor() as pool:
            future = pool.submit(self.wake.run, "start")
            while self.wake.pending is None:
                time.sleep(.001)
            self.assertIn("command", self.beat())
            with self.wake.condition:
                self.wake.pending["deadline"] = time.monotonic() - 1
                self.wake.condition.notify_all()
            with self.assertRaises(DeviceError) as error:
                future.result(1)
            self.assertEqual(error.exception.code, "network_result_unknown")
        self.assertNotIn("command", self.beat())

    def test_wrong_device_invalid_status_replay_and_boolean_sequence_rejected(self):
        self.beat()
        for updates in [dict(chip="other"), dict(seq=True), dict(protocol=True),
                        dict(extension="unknown"), dict(status="malformed"), dict(seq=0)]:
            with self.subTest(updates=updates), self.assertRaises(ValueError):
                self.beat(**updates)

    def test_stop_ack_does_not_claim_success_while_device_remains_active(self):
        self.beat(active=1)
        with concurrent.futures.ThreadPoolExecutor() as pool:
            future = pool.submit(self.wake.run, "stop")
            while self.wake.pending is None:
                time.sleep(.001)
            command = self.beat(active=1)["command"]
            self.beat(active=1, response=dict(id=command["id"], ok=True, changed=True))
            with self.assertRaises(DeviceError) as error:
                future.result(1)
        self.assertEqual(error.exception.code, "network_stop_unconfirmed")

    def test_unauthorized_http_cannot_publish_status_and_existing_broker_route_survives(self):
        class Base(BaseHTTPRequestHandler):
            def log_message(self, *args): pass
            def send_json(self, status, value):
                raw = json.dumps(value).encode()
                self.send_response(status)
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)
            def do_POST(self): self.send_json(202, {"broker": True})
        server = ThreadingHTTPServer(("127.0.0.1", 0), control_handler(Base, self.wake, self.wake.chip, "secret"))
        thread = threading.Thread(target=server.serve_forever, daemon=True); thread.start()
        try:
            conn = http.client.HTTPConnection(*server.server_address)
            conn.request("POST", "/v1/device/control", b"{}", {"Device-Id": self.wake.chip, "Authorization": "Bearer wrong"})
            r = conn.getresponse(); self.assertEqual(r.status, 403); r.read(); conn.close()
            self.assertFalse(self.wake.snapshot()["physical_online"])
            conn = http.client.HTTPConnection(*server.server_address)
            conn.request("POST", "/v1/device/session-token", b"{}")
            r = conn.getresponse(); self.assertEqual(r.status, 202); r.read(); conn.close()
        finally:
            server.shutdown(); server.server_close(); thread.join()


if __name__ == "__main__":
    unittest.main()
