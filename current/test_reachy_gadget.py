"""Verify the mobile Gadget exposes bounded motions without a generic shell."""
import base64
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch, MagicMock
from contextlib import redirect_stdout

import reachy_gadget as gadget
import reachy_bridge as bridge


class GadgetTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.state = patch.object(bridge, "STATE", Path(self.temporary.name))
        self.state.start()
        self.addCleanup(self.state.stop)

    def photo_result(self, data=b"\xff\xd8frame\xff\xd9"):
        return {"ok": True, "data_base64": base64.b64encode(data).decode(),
                "sha256": hashlib.sha256(data).hexdigest(), "width": 960, "height": 540}

    def test_failed_child_preserves_its_scoped_partial_survey_payload(self):
        failure = {'result_contract': 'reachy-partial-v1', 'ok': False,
                   'error': 'return blocked; three photos cached',
                   'payload': {'scan_id': 'b' * 32, 'completed': False,
                               'capture_completed': True, 'views': [{}, {}, {}]}}
        child = subprocess.CompletedProcess([], 1, json.dumps(failure).encode(), b'')
        with patch.object(subprocess, 'run', return_value=child) as run:
            result = gadget.ReachyExecutor().run('reachy.search', {'target': '人'})
        self.assertFalse(result['ok'])
        self.assertEqual(result['payload'], failure['payload'])
        self.assertEqual(result['error'], failure['error'])
        self.assertEqual(run.call_count, 1)

    def test_cli_returns_partial_evidence_even_with_failure_exit_code(self):
        payload = {'scan_id': 'c' * 32, 'views': [{'view': 'left'}], 'completed': False}
        error = gadget.extras.SurveyInterrupted(bridge.BridgeError('controller blocked'), payload)
        output = io.StringIO()
        with patch('sys.argv', ['reachy_gadget.py', 'execute', 'reachy.search']), \
                patch('sys.stdin', io.TextIOWrapper(io.BytesIO(b'{"target":"person"}'))), \
                patch.object(gadget, 'execute', side_effect=error), redirect_stdout(output):
            status = gadget.main()
        result = json.loads(output.getvalue())
        self.assertEqual(status, 1)
        self.assertEqual(result['result_contract'], 'reachy-partial-v1')
        self.assertFalse(result['ok'])
        self.assertEqual(result['payload']['views'], [{'view': 'left'}])

    def test_registration_exposes_camera_and_finite_robot_commands_only(self):
        params = gadget.device_description("homelink-aabbcc").register_params()
        self.assertEqual(params["device_family"], "homehub")
        self.assertTrue(params["capabilities"]["camera"])
        self.assertTrue(params["capabilities"]["speaker"])
        self.assertTrue(params["capabilities"]["microphone"])
        self.assertEqual(set(params["commands_v2"]),
                         {"camera.capture", "device.health", "reachy.antenna", "reachy.stop", "reachy.watch", "reachy.watch.photo", "story.publish", "story.status"} | gadget.motion.COMMANDS | gadget.extras.COMMAND_SPECS.keys() | gadget.playback_specs().keys() | gadget.search.COMMAND_SPECS.keys() | gadget.native_open.COMMAND_SPECS.keys())
        self.assertEqual(params['version'], gadget.VERSION)

    def test_product_binding_preserves_node_and_registered_execution_contract(self):
        with patch.dict(os.environ, {"IMPO_REACHY_PRODUCT_ID": ""}):
            original = gadget.device_description("homelink-aabbcc").register_params()
        product = "6f1c2b9e-4a7d-4e2b-9c1a-3d5e7f9a1b2c"
        with patch.dict(os.environ, {"IMPO_REACHY_PRODUCT_ID": product}):
            bound = gadget.device_description("homelink-aabbcc").register_params()
        self.assertEqual(bound.pop("product_id"), product)
        self.assertEqual(bound, original)
        for invalid in ("reachy", "../pairing.json", product.upper(), " " + product):
            with self.subTest(invalid=invalid), patch.dict(os.environ, {"IMPO_REACHY_PRODUCT_ID": invalid}):
                with self.assertRaisesRegex(bridge.BridgeError, "product UUID"):
                    gadget.device_description("homelink-aabbcc")

    def test_product_manifest_covers_registered_commands_without_extra_authority(self):
        manifest = json.loads((gadget.ROOT / "config/reachy.manifest.json").read_text())
        commands = {command["name"]: command for command in manifest["commands"]}
        self.assertEqual(set(commands), set(gadget.COMMAND_SPECS))
        self.assertEqual(manifest["minFirmware"], "0")
        for name, spec in gadget.COMMAND_SPECS.items():
            with self.subTest(command=name):
                self.assertLessEqual(len(commands[name]["description"]), 500)
                schema = commands[name]["parameters"]
                self.assertFalse(schema["additionalProperties"])
                self.assertEqual(set(schema["properties"]), set(spec["required"]) | set(spec["optional"]))
                self.assertEqual(set(schema["required"]), set(spec["required"]))
        self.assertEqual(manifest["events"], [])

    def test_unknown_commands_are_rejected_before_a_child_runs(self):
        with patch.object(subprocess, "run") as child:
            for command in ("system.run", "file.read", "file.write", "head.goto", "wake", "device.ota", [], None):
                with self.subTest(command=command):
                    result = gadget.ReachyExecutor().run(command, {})
                    self.assertFalse(result["ok"])
            child.assert_not_called()

    def test_unexpected_parameters_cannot_change_paths_or_executables(self):
        with patch.object(subprocess, "run") as child:
            for command in gadget.COMMAND_SPECS:
                self.assertFalse(gadget.ReachyExecutor().run(command, {"command": "id", "cwd": "/"})["ok"])
            child.assert_not_called()

    def test_antenna_bounds_and_head_actions_are_checked_before_execution(self):
        invalid = [{"action": x} for x in ("nod", "shake", "tilt", "wake", "../head", [], None)]
        invalid += [{"action": "wiggle", "degrees": n} for n in (True, "30", 3, 46, float("inf"), float("nan"))]
        invalid += [{"action": "wave", "degrees": 30}]
        with patch.object(bridge, "Robot") as robot:
            for params in invalid:
                with self.subTest(params=params), self.assertRaises(bridge.BridgeError):
                    gadget.execute("reachy.antenna", params)
            robot.assert_not_called()

    def test_antenna_action_uses_existing_verified_bridge(self):
        with patch.object(bridge, "Robot") as robot, patch.object(bridge, "gesture", return_value={"verified": True}) as gesture:
            self.assertTrue(gadget.execute("reachy.antenna", {"action": "wiggle", "degrees": 40})["verified"])
            robot.assert_called_once_with("http://127.0.0.1:8000")
            gesture.assert_called_once_with(robot.return_value, "wiggle", 40, antenna_duration=.65)

    def test_status_reports_approximate_policy_without_movement(self):
        with patch.object(bridge, "Robot") as robot, patch.object(bridge, "gesture") as gesture:
            robot.return_value.status.return_value = {"state": {"control_mode": "disabled"}}
            result = gadget.execute("device.health", {})
            self.assertFalse(result["head_actions_paused"])
            self.assertEqual(result['motion_policy']['angular_tolerance_degrees'],6)
            robot.return_value.post.assert_not_called()
            gesture.assert_not_called()

    def test_health_separates_sleeping_geometry_from_cloud_registration(self):
        state = {'control_mode': 'enabled',
                 'head_pose': dict(x=0., y=0., z=-.044, roll=0., pitch=0., yaw=0.),
                 'antennas_position': [-3.05, 3.05]}
        with patch.object(bridge, 'Robot') as robot:
            robot.return_value.status.return_value = {'state': state, 'daemon': {'state': 'running'}}
            result = gadget.execute('device.health', {})
            self.assertTrue(result['ok'])
            self.assertEqual(result['mechanical_readiness']['posture'], 'sleeping')
            self.assertFalse(result['mechanical_readiness']['mechanical_motion_ready'])
            robot.return_value.post.assert_not_called()

    def test_photo_uses_native_gadget_image_contract_without_motion(self):
        photo = self.photo_result()
        completed = subprocess.CompletedProcess([], 0, json.dumps(photo).encode(), b"")
        with patch.object(bridge, "Robot") as robot, patch.object(subprocess, "run", return_value=completed) as child:
            result = gadget.execute("camera.capture", {})
            self.assertEqual(result["format"], "jpeg-base64")
            self.assertEqual(base64.b64decode(result["data_base64"]), b"\xff\xd8frame\xff\xd9")
            robot.return_value.preflight.assert_called_once_with(require_enabled=False)
            robot.return_value.post.assert_not_called()
            self.assertEqual(child.call_args.args[0], [gadget.CAMERA_PYTHON, str(gadget.ROOT / "camera_capture_remote.py"), "--gadget"])
            self.assertFalse(result["reused"])
            saved = json.loads((bridge.STATE / "last-photo.json").read_text())
            self.assertEqual(saved["photo_id"], result["photo_id"])

    def test_lost_photo_can_be_retrieved_without_camera_or_robot_access(self):
        completed = subprocess.CompletedProcess([], 0, json.dumps(self.photo_result()).encode(), b"")
        with patch.object(bridge, "Robot"), patch.object(subprocess, "run", return_value=completed):
            original = gadget.execute("camera.capture", {})
        with patch.object(bridge, "Robot") as robot, patch.object(subprocess, "run") as child:
            reused = gadget.execute("camera.capture", {"reuse_last": True})
            self.assertTrue(reused["reused"])
            self.assertEqual(reused["photo_id"], original["photo_id"])
            self.assertEqual(reused["captured_at"], original["captured_at"])
            self.assertEqual(reused["data_base64"], original["data_base64"])
            robot.assert_not_called()
            child.assert_not_called()

    def test_missing_cache_does_not_fall_back_to_retaking(self):
        with patch.object(subprocess, "run") as child:
            with self.assertRaisesRegex(bridge.BridgeError, "No new photo"):
                gadget.execute("camera.capture", {"reuse_last": True})
            child.assert_not_called()

    def test_corrupted_cache_does_not_fall_back_to_retaking(self):
        bridge.atomic_json(bridge.STATE / "last-photo.json", dict(self.photo_result(), sha256="0"*64))
        with patch.object(subprocess, "run") as child:
            with self.assertRaisesRegex(bridge.BridgeError, "No new photo"):
                gadget.execute("camera.capture", {"reuse_last": True})
            child.assert_not_called()

    def test_cache_request_requires_boolean(self):
        with patch.object(subprocess, "run") as child:
            for value in ("true", 1, None, []):
                self.assertFalse(gadget.ReachyExecutor().run("camera.capture", {"reuse_last": value})["ok"])
            child.assert_not_called()

    def test_health_reports_saved_photo_metadata_without_its_bytes(self):
        photo = {**self.photo_result(), "photo_id": "last", "captured_at": "2026-10-23T02:00:00Z"}
        bridge.atomic_json(bridge.STATE / "last-photo.json", photo)
        with patch.object(bridge, "Robot") as robot:
            robot.return_value.status.return_value = {"state": {}}
            result = gadget.execute("device.health", {})
            self.assertEqual(result["last_photo"]["photo_id"], "last")
            self.assertNotIn("data_base64", result["last_photo"])

    def test_bad_checksum_does_not_deliver_a_photo(self):
        photo = dict(self.photo_result(), sha256="0"*64)
        completed = subprocess.CompletedProcess([], 0, json.dumps(photo).encode(), b"")
        with patch.object(bridge, "Robot"), patch.object(subprocess, "run", return_value=completed) as child:
            with self.assertRaisesRegex(bridge.BridgeError, "validation"):
                gadget.execute("camera.capture", {})
            self.assertEqual(child.call_count, 1)

    def test_oversized_image_is_rejected_without_retaking(self):
        photo = self.photo_result(b"\xff\xd8" + b"x"*gadget.MAX_PHOTO_BYTES + b"\xff\xd9")
        completed = subprocess.CompletedProcess([], 0, json.dumps(photo).encode(), b"")
        with patch.object(bridge, "Robot"), patch.object(subprocess, "run", return_value=completed) as child:
            with self.assertRaisesRegex(bridge.BridgeError, "validation"):
                gadget.execute("camera.capture", {})
            self.assertEqual(child.call_count, 1)

    def test_child_executable_is_fixed_and_caller_timeout_cannot_extend_it(self):
        completed = subprocess.CompletedProcess([], 0, b'{"ok":true}', b"")
        with patch.object(subprocess, "run", return_value=completed) as child:
            self.assertTrue(gadget.ReachyExecutor().run("device.health", {}, timeout_ms=99999999)["ok"])
            args, kwargs = child.call_args
            self.assertEqual(args[0], [gadget.sys.executable, str(gadget.ROOT / "reachy_gadget.py"), "execute", "device.health"])
            self.assertEqual(kwargs["timeout"], 15)
            self.assertFalse(kwargs.get("shell", False))

    def test_timeout_is_unknown_and_never_retried(self):
        with patch.object(subprocess, "run", side_effect=subprocess.TimeoutExpired("fixed", 20)) as child:
            result = gadget.ReachyExecutor().run("reachy.antenna", {"action": "wave"})
            self.assertFalse(result["ok"])
            self.assertIn("effects may have occurred", result["error"])
            self.assertEqual(child.call_count, 1)

    def test_story_requires_authenticated_account_scope_and_never_starts_audio(self):
        with tempfile.TemporaryDirectory() as directory, patch.object(subprocess, "run") as child:
            store = gadget.StoryStore(Path(directory) / "published-story.json")
            args = {"title": "协作故事", "content": "这是确认过的故事正文。"}
            self.assertFalse(gadget.ReachyExecutor().run("story.publish", args)["ok"])
            executor = gadget.ReachyExecutor(store)
            publication = executor.run("story.publish", args)
            self.assertTrue(publication["ok"])
            self.assertFalse(publication["payload"]["playback_started"])
            self.assertEqual(store.read()["content"], args["content"])
            self.assertEqual(executor.run("story.publish", args)["payload"]["version"], publication["payload"]["version"])
            child.assert_not_called()


if __name__ == "__main__":
    unittest.main()
