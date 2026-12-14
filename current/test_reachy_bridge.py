"""Exercise the real HTTP boundary against a fake daemon, without a robot."""
import copy
import base64
import hashlib
import http.server
import json
from pathlib import Path
import tempfile
import struct
import subprocess
import threading
import unittest
from unittest.mock import patch
import uuid

import reachy_bridge as bridge


class Daemon(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        self.server.requests.append(("GET", self.path, None))
        data = {
            "/api/daemon/status": {"state": "running", "version": "test"},
            "/api/state/full": self.server.robot_state,
            "/api/apps/current-app-status": self.server.app,
            "/api/move/running": [],
            "/openapi.json": {"paths": {"/api/daemon/robot-app-lock-status": {}}},
            "/api/daemon/robot-app-lock-status": self.server.lock,
        }
        if self.path not in data:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(data[self.path]).encode())

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.requests.append(("POST", self.path, body))
        if self.path == "/api/move/play/wake_up" and not self.server.ignore_moves:
            self.server.robot_state["control_mode"] = "enabled"
            self.server.robot_state["head_pose"] = {k: 0.0 for k in bridge.POSE_KEYS}
        if self.path == "/api/move/goto" and not self.server.ignore_moves:
            if "head_pose" in body:
                self.server.robot_state["head_pose"] = body["head_pose"]
            if "antennas" in body:
                self.server.robot_state["antennas_position"] = body["antennas"]
        if self.path == "/api/move/set_target" and not self.server.ignore_moves:
            self.server.robot_state["antennas_position"] = body["target_antennas"]
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        reply = ({"status": "ignored" if self.server.ignore_moves else "ok"}
                 if self.path == "/api/move/set_target"
                 else {} if self.server.missing_id else {"uuid": str(uuid.uuid4())})
        self.wfile.write(json.dumps(reply).encode())


class BridgeTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.patch = patch.object(bridge, "STATE", Path(self.tmp.name))
        self.patch.start()
        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Daemon)
        self.server.robot_state = {"control_mode": "enabled",
                                   "head_pose": {k: 0.0 for k in bridge.POSE_KEYS},
                                   "antennas_position": [0.1, -0.2]}
        self.original = copy.deepcopy(self.server.robot_state)
        self.server.requests = []
        self.server.app = None
        self.server.lock = {"state": "free"}
        self.server.ignore_moves = False
        self.server.missing_id = False
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.robot = bridge.Robot(f"http://127.0.0.1:{self.server.server_port}")

    def tearDown(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()
        self.patch.stop()
        self.tmp.cleanup()

    def posts(self):
        return [r for r in self.server.requests if r[0] == "POST"]

    def test_status_never_mutates_robot(self):
        self.assertTrue(self.robot.status()["state"])
        self.assertEqual(self.posts(), [])

    def test_nod_preserves_translation_and_returns_to_original(self):
        result = bridge.gesture(self.robot, "nod")
        self.assertTrue(result["verified"])
        posts = self.posts()
        self.assertEqual(len(posts), 2)
        self.assertEqual(posts[0][1], "/api/move/goto")
        self.assertAlmostEqual(posts[0][2]["head_pose"]["pitch"], bridge.math.radians(12))
        self.assertEqual(self.server.robot_state, self.original)
        self.assertFalse((bridge.STATE / "active.json").exists())
        record = json.loads((bridge.STATE / "last_result.json").read_text())
        self.assertEqual(record["phase"], "completed")
        self.assertTrue(record["verified"])
        self.assertEqual(record["last_verified_step"], 2)

    def test_wiggle_returns_to_original_antennas(self):
        self.assertTrue(bridge.gesture(self.robot, "wiggle")["verified"])
        self.assertEqual(self.server.robot_state, self.original)
        self.assertTrue(all(p[1] == "/api/move/set_target" and set(p[2]) == {"target_antennas"}
                            for p in self.posts()))
        self.assertAlmostEqual(max(p[2]["target_antennas"][0] for p in self.posts()) - self.original["antennas_position"][0],
                               bridge.math.radians(30))

    def test_sleeping_antennas_are_rejected_as_sleep_before_any_target(self):
        self.server.robot_state['head_pose']['z'] = -.044
        self.server.robot_state['antennas_position'] = [-3.05, 3.05]
        readiness = bridge.mechanical_readiness(self.server.robot_state)
        self.assertFalse(readiness['mechanical_awake'])
        self.assertTrue(readiness['requires_mechanical_wake'])
        with self.assertRaisesRegex(bridge.BridgeError, '^robot_sleeping:'):
            bridge.gesture(self.robot, 'wiggle', degrees=10, antenna_duration=.5)
        self.assertEqual(self.posts(), [])

    def test_awake_but_near_antenna_limit_is_still_rejected_without_clipping(self):
        self.server.robot_state['antennas_position'] = [bridge.math.radians(80), 0.]
        self.assertTrue(bridge.mechanical_readiness(self.server.robot_state)['mechanical_awake'])
        with self.assertRaisesRegex(bridge.BridgeError, "bridge's antenna limits"):
            bridge.gesture(self.robot, 'wiggle', degrees=10)
        self.assertEqual(self.posts(), [])

    def test_unknown_or_disabled_pose_is_not_motion_ready(self):
        self.assertIsNone(bridge.mechanical_readiness(None)['mechanical_awake'])
        self.server.robot_state['control_mode'] = 'disabled'
        readiness = bridge.mechanical_readiness(self.server.robot_state)
        self.assertFalse(readiness['mechanical_motion_ready'])
        self.assertIn('motors_not_enabled', readiness['blockers'])

    def test_antenna_greetings_never_command_the_head(self):
        for kind in ("wave", "alert"):
            with self.subTest(kind=kind):
                self.server.requests = []
                self.assertTrue(bridge.gesture(self.robot, kind)["verified"])
                self.assertEqual(self.server.robot_state, self.original)
                self.assertTrue(all(set(p[2]) == {"target_antennas"} for p in self.posts()))

    def test_antenna_takeover_is_not_retried(self):
        self.server.ignore_moves = True
        with self.assertRaisesRegex(bridge.BridgeError, "not accepted"):
            bridge.gesture(self.robot, "wiggle")
        self.assertEqual(len(self.posts()), 1)
        self.assertFalse(json.loads((bridge.STATE / "last_result.json").read_text())["verified"])

    def test_stop_cancels_only_local_antenna_stream(self):
        errors = []
        def run():
            try:
                bridge.gesture(self.robot, "wiggle")
            except bridge.BridgeError as error:
                errors.append(str(error))
        worker = threading.Thread(target=run)
        worker.start()
        for _ in range(100):
            if self.posts():
                break
            threading.Event().wait(0.01)
        result = bridge.stop(self.robot)
        worker.join(timeout=3)
        self.assertFalse(worker.is_alive())
        self.assertTrue(result["cancel_requested"])
        self.assertEqual(errors, ["Movement cancelled"])
        self.assertTrue(self.posts())
        self.assertTrue(all(p[1] == "/api/move/set_target" for p in self.posts()))
        record = json.loads((bridge.STATE / "last_result.json").read_text())
        self.assertFalse(record["verified"])
        self.assertEqual(record["last_verified_step"], 0)

    def test_new_gestures_verify_every_target_and_return_to_original(self):
        for kind in ("shake", "tilt", "curious", "happy"):
            with self.subTest(kind=kind):
                self.server.requests = []
                result = bridge.gesture(self.robot, kind)
                self.assertTrue(result["verified"])
                self.assertEqual(self.server.robot_state, self.original)
                self.assertEqual(len(self.posts()), result["steps"])

    def test_larger_target_exceeding_pose_limit_sends_no_movement(self):
        self.server.robot_state["head_pose"]["pitch"] = bridge.math.radians(19)
        with self.assertRaisesRegex(bridge.BridgeError, "limits"):
            bridge.gesture(self.robot, "nod")
        self.assertEqual(self.posts(), [])

    def test_known_head_position_failure_blocks_head_but_not_status(self):
        bridge.atomic_json(bridge.STATE / "head_validation.json", {"url": self.robot.url, "paused": True})
        self.assertTrue(self.robot.status())
        with self.assertRaisesRegex(bridge.BridgeError, "paused"):
            bridge.gesture(self.robot, "nod")
        self.assertEqual(self.posts(), [])
        self.assertFalse(self.server.requests[-1][0] == "POST")

    def test_custom_amplitude_is_used_and_invalid_amplitude_sends_nothing(self):
        result = bridge.gesture(self.robot, "shake", degrees=10)
        self.assertTrue(result["verified"])
        self.assertAlmostEqual(self.posts()[0][2]["head_pose"]["yaw"], bridge.math.radians(10))
        self.server.requests = []
        with self.assertRaises(bridge.BridgeError):
            bridge.gesture(self.robot, "nod", degrees=50)
        self.assertEqual(self.posts(), [])

    def test_explicit_wake_uses_official_trajectory(self):
        self.server.robot_state["control_mode"] = "disabled"
        self.server.robot_state["head_pose"]["pitch"] = 0.46
        result = bridge.gesture(self.robot, "wake")
        self.assertTrue(result["verified"])
        self.assertFalse(result["returned_to_original_pose"])
        self.assertEqual([p[1] for p in self.posts()], ["/api/move/play/wake_up"])

    def test_failed_wake_is_not_reported_as_awake(self):
        self.server.robot_state["head_pose"]["pitch"] = 0.46
        self.server.ignore_moves = True
        with self.assertRaisesRegex(bridge.BridgeError, "did not reach"):
            bridge.gesture(self.robot, "wake")
        self.assertEqual(len(self.posts()), 1)

    def test_explicit_wake_does_not_interrupt_an_app(self):
        self.server.app = {"state": "running", "name": "conversation"}
        with self.assertRaisesRegex(bridge.BridgeError, "app"):
            bridge.gesture(self.robot, "wake")
        self.assertEqual(self.posts(), [])

    def test_disabled_motors_are_not_automatically_enabled(self):
        self.server.robot_state["control_mode"] = "disabled"
        with self.assertRaisesRegex(bridge.BridgeError, "Motors"):
            bridge.gesture(self.robot, "nod")
        self.assertEqual(self.posts(), [])

    def test_running_app_is_not_stopped(self):
        self.server.app = {"state": "running", "name": "conversation"}
        with self.assertRaisesRegex(bridge.BridgeError, "app"):
            bridge.gesture(self.robot, "nod")
        self.assertEqual(self.posts(), [])

    def test_remote_session_blocks_movement(self):
        self.server.lock = {"state": "remote_session"}
        with self.assertRaisesRegex(bridge.BridgeError, "held"):
            bridge.gesture(self.robot, "nod")
        self.assertEqual(self.posts(), [])

    def test_nan_pose_is_rejected_without_writing(self):
        self.server.robot_state["head_pose"]["pitch"] = float("nan")
        with self.assertRaisesRegex(bridge.BridgeError, "invalid"):
            bridge.gesture(self.robot, "nod")
        self.assertEqual(self.posts(), [])

    def test_finished_move_without_motion_is_not_reported_as_success(self):
        self.server.ignore_moves = True
        with self.assertRaisesRegex(bridge.BridgeError, "did not reach"):
            bridge.gesture(self.robot, "nod")
        self.assertEqual(len(self.posts()), 1)
        record = json.loads((bridge.STATE / "last_result.json").read_text())
        self.assertFalse(record["verified"])
        self.assertEqual(record["phase"], "failed_or_interrupted")
        self.assertEqual(record["last_verified_step"], 0)

    def test_missing_receipt_does_not_retry_movement(self):
        self.server.missing_id = True
        with self.assertRaisesRegex(bridge.BridgeError, "do not retry"):
            bridge.gesture(self.robot, "nod")
        self.assertEqual(len(self.posts()), 1)

    def test_stop_does_not_stop_unowned_movements(self):
        self.assertFalse(bridge.stop(self.robot)["stopped"])
        self.assertEqual(self.posts(), [])

    def test_other_target_receipt_cannot_be_cancelled(self):
        bridge.atomic_json(bridge.STATE / "active.json", {
            "url": "http://192.168.1.1:8000", "run_id": "a" * 32, "move_id": str(uuid.uuid4())})
        with self.assertRaisesRegex(bridge.BridgeError, "different"):
            bridge.stop(self.robot)
        self.assertEqual(self.posts(), [])

    def test_bad_urls_are_rejected(self):
        for url in ("https://127.0.0.1:8000", "http://user:pass@127.0.0.1:8000",
                    "http://127.0.0.1:8000/api", "http://8.8.8.8:8000"):
            with self.subTest(url=url), self.assertRaises(bridge.BridgeError):
                bridge.Robot(url)

    def test_photo_keeps_original_and_fits_native_command_output(self):
        # Generate an image fixture, then exercise the actual macOS JPEG/preview pipeline.
        width, height = 96, 64
        row_bytes = width * 3
        pixels = bytes((x * 37 + y * 13 + channel * 83) % 256
                       for y in range(height) for x in range(width) for channel in range(3))
        header = b"BM" + struct.pack("<IHHI", 54 + len(pixels), 0, 0, 54)
        header += struct.pack("<IiiHHIIiiII", 40, width, height, 1, 24, 0, len(pixels), 0, 0, 0, 0)
        bmp = bridge.STATE / "fixture.bmp"
        bmp.write_bytes(header + pixels)
        jpeg = bridge.STATE / "fixture.jpg"
        subprocess.run(["/usr/bin/sips", "-s", "format", "jpeg", str(bmp), "--out", str(jpeg)],
                       check=True, capture_output=True)
        original = jpeg.read_bytes()
        result = bridge.pack_photo(original, width, height)
        self.assertLess(len(json.dumps(result, indent=2)), 7800)
        preview = base64.b64decode(result["preview"]["data_base64"], validate=True)
        self.assertEqual(hashlib.sha256(preview).hexdigest(), result["preview"]["sha256"])
        manifest = json.loads(Path(result["original_manifest"]).read_text())
        restored = base64.b64decode("".join((Path(manifest["directory"]) / p).read_text()
                                            for p in manifest["chunks"]), validate=True)
        self.assertEqual(restored, original)
        self.assertEqual(self.posts(), [])

    def test_photo_refuses_corrupt_jpeg(self):
        with self.assertRaisesRegex(bridge.BridgeError, "valid"):
            bridge.pack_photo(b"not a picture", 640, 360)

    def test_camera_respects_active_robot_app(self):
        self.server.app = {"state": "running", "name": "conversation"}
        with self.assertRaisesRegex(bridge.BridgeError, "app"):
            bridge.capture_photo(self.robot)
        self.assertEqual(self.posts(), [])


if __name__ == "__main__":
    unittest.main()
