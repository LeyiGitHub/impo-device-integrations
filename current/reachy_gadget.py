#!/usr/bin/env python3
"""Reachy-only Impo Gadget: camera, status, and finite robot motions.

Uses the unmodified Impo Linux SDK for pairing and Noise transport. The
service/session adapter follows its Apache-2.0/MIT service.py implementation;
copyright Meta Platforms, Inc. and affiliates; see vendor/impo_gadget_sdk.
The SDK's generic Executor and shell/file capabilities are never installed
as this gadget's command handler.
"""
from __future__ import annotations

import argparse
import asyncio
import base64
from datetime import datetime, timezone
import hashlib
import json
import logging
import math
import os
from pathlib import Path
import signal
import subprocess
import sys
import time
import uuid

ROOT = Path(__file__).resolve().parent
sys.path.insert(0, str(ROOT / "vendor/impo_gadget_sdk/linux/src"))

import reachy_bridge as bridge
import reachy_motion as motion
import reachy_watch as watch
import reachy_extras as extras
import reachy_search as search
import reachy_open as native_open
from impo_devices.story import command_specs as story_specs, StoryStore
from reachy_story import command_specs as playback_specs

DAEMON_URL = "http://127.0.0.1:8000"
CAMERA_PYTHON = "/venvs/mini_daemon/bin/python"
MAX_CHILD_OUTPUT = 250_000
MAX_PHOTO_BYTES = 140_000
VERSION = "reachy-bridge-24"

COMMAND_SPECS = {
    "device.health": {
        "description": "Read robot/cloud and mechanical_readiness without movement. Online/registered is NOT mechanically awake. Check mechanical_awake, requires_mechanical_wake, motors_enabled and blockers before actions; sleeping/folded antennas are not a narrower bridge range. Readiness covers physical pose/motors, not controller ownership. No auto-wake or voice start. completed and verified are separate; a timeout does not prove an action never ran. Inspect original receipts, never replay unknown effects.",
        "required": {}, "optional": {}, "timeout_ms": 15000,
    },
    "camera.capture": {
        "description": "Take ONE current front-camera photo (960x540 JPEG), only when requested. No head movement. To read a cached reachy.scan or reachy.search view, supply BOTH scan_id and view, without reuse_last: this returns that existing survey photo with NO new capture. Otherwise reuse_last=true returns the last saved front photo without retaking. Check captured_at/photo_id/view; open each returned image before describing it.",
        "required": {}, "optional": {"reuse_last": {"type": "boolean", "description": "True returns the last saved front photo without retaking; omit when reading a scan."},
                                     "scan_id": {"type": "string", "description": "Existing survey32-character hexadecimal scan_id; requires view; no new capture"},
                                     "view": {"type": "string", "description": "Existing survey left, center or right; requires scan_id"}}, "timeout_ms": 20000,
    },
    "reachy.antenna": {
        "description": "Bounded antenna gestures with return: wiggle default30deg (degrees4-45), wave/alert35deg. Requires mechanically awake and idle; robot_sleeping means folded/resting, no target sent. Check device.health mechanical_readiness; do not call it a narrow travel range or start voice to enable motion. No auto-wake, head control or motor enable; do not retry unknown outcomes.",
        "required": {"action": {"type": "string", "description": "Exactly wiggle, wave, or alert."}},
        "optional": {"degrees": {"type": "number", "description": "Only for wiggle; 4 through 45 degrees. Otherwise omit."}, "duration":{"type":"number","description":"Per antenna step0.5-4 seconds, default0.65; large swings may take longer"}},
        "timeout_ms": 20000,
    },
    "reachy.stop": {
        "description": "Cancel only this Gadget's active head/body/antenna trajectory. Does not stop other apps; not a hardware emergency stop.",
        "required": {}, "optional": {}, "timeout_ms": 10000,
    },
    "reachy.look": {
        "description": "Turn head and HOLD to look left/right/up/down/center; no body turn, photo or automatic return. Left/right relative to body(default30deg); up/down pitch(default20); center returns neutral head pose. completed and verified are separate: user accepts positioning error,6deg/8mm check is advisory. Report actual viewing direction before requested camera.capture; do not claim requested angle if unverified. No automatic retry or wake.",
        "required": {"direction":{"type":"string","description":"left, right, up, down, center"}},
        "optional": {"degrees":{"type":"number","description":"4-60 left/right, 4-30 up/down; omit for center"},"duration":{"type":"number","description":"Per step0.5-4 seconds, default1.0; smaller=faster, large moves may extend duration"}}, "timeout_ms":20000,
    },
    "reachy.turn": {
        "description": "Rotate BODY relative to current orientation and HOLD, head follows. Positive=left; negative=right. One turn<=60deg, absolute body<=120. No walking/photos/wake. User accepts positioning error: completed means trajectory ended, verified independently checks6deg/8mm; report actual state.",
        "required":{"degrees":{"type":"number","description":"Relative body turn -60 to60 degrees; left positive, right negative"}},
        "optional":{"duration":{"type":"number","description":"0.5-4 seconds, default1.2; smaller=faster, large turns may take longer"}},"timeout_ms":20000,
    },
    "reachy.pose": {
        "description": "Set bounded head/body pose and HOLD. Angles in DEGREES; head yaw relative to body, pitch positive DOWN. x/y/z in MILLIMETERS from SDK neutral(x forward,y left,z up). body_yaw absolute from boot forward. Omitted intended fields preserved; head follows body. At least one coordinate. No raw joints/wake/photos/retries. completed independent of advisory6deg/8mm verified; return actual errors.",
        "required":{},
        "optional":{**{k:{"type":"number","description":desc} for k,desc in {
            "yaw":"Head relative yaw -60 to60 degrees", "pitch":"-30 to30 degrees, positive down", "roll":"-30 to30 degrees", "x_mm":"-20 to20 mm forward/back", "y_mm":"-20 to20 mm left/right", "z_mm":"-20 to20 mm height", "body_yaw":"Absolute -120 to120 degrees; one turn <=60"}.items()},
            "duration":{"type":"number","description":"0.5-4 seconds, default1.0(head) or1.2(body); large changes may take longer"}},"timeout_ms":20000,
    },
    "reachy.gesture": {
        "description": "One finite gesture with return attempt: nod=点头, shake=摇头, tilt=歪头, curious=好奇, happy=开心, bow=鞠躬, stretch=伸展, dance=短舞蹈. Default nod/tilt18deg,shake25deg. User accepts positioning error: completed means trajectory ended; verified is separate6deg/8mm check. Claim return only if returned_to_original_pose=true. Stops on fault or gross deviation; no retries/auto-wake/continuous loop.",
        "required":{"action":{"type":"string","description":"nod, shake, tilt, curious, happy, bow, stretch, dance"}},
        "optional":{"degrees":{"type":"number","description":"Only nod/shake/tilt:4-25 degrees"},"duration":{"type":"number","description":"Per head/antenna segment0.5-4 seconds; defaults head1.0,antenna0.65. Smaller=faster. Segments sequential; large moves may take longer."}},"timeout_ms":50000,
    },
    "reachy.antennas": {
        "description":"Position both antennas and HOLD; left/right in degrees, -85 to85. Does not move head/body, wake, or take photos. For animated antenna gestures use reachy.antenna.",
        "required":{"left_degrees":{"type":"number","description":"Left antenna -85 to85 degrees"},"right_degrees":{"type":"number","description":"Right antenna -85 to85 degrees"}},
        "optional":{"duration":{"type":"number","description":"0.5-4 seconds, default0.65"}},"timeout_ms":12000,
    },
    "reachy.wake": {
        "description":"Official wake trajectory ONLY when user explicitly asks to wake Reachy (唤醒瑞奇). Never use as automatic recovery or prerequisite for another request. confirm=true required. Lifecycle pose check is not a2degree accuracy verification.",
        "required":{"confirm":{"type":"boolean","description":"Must be true after an explicit user wake request"}},"optional":{},"timeout_ms":25000,
    },
    "reachy.sleep": {
        "description":"Official sleep trajectory ONLY when user explicitly requests sleep (让瑞奇睡觉). confirm=true required. Moves into sleeping pose; does not power off robot or stop its cloud connection.",
        "required":{"confirm":{"type":"boolean","description":"Must be true after an explicit user sleep request"}},"optional":{},"timeout_ms":25000,
    },
    "reachy.watch": {
        "description":"Office visual-change statistics and alerts; NO face/person detection or identity requirement. start ONLY on explicit 开启守望 with confirm=true;20sec warmup, default8hours,120sec alert cooldown. All above-noise visual changes count, including lighting/curtains, distant/back-facing subjects; one changed frame qualifies. Continuous change=one segment;2sec quiet then another change=new segment. Statistics count independently during alert cooldown. status=守望状态/活动统计 reads statistics.counts/recent_visual_segments, runtime/delivery; statistics_scope tells current vs previous session. Counts are NOT people or visits. Retain latest session totals and last200 segment times after stop/update. Default sensitivity high(.3% changed area),normal(.7%),low(2%); noise filters and robot-motion suppression remain. Local changes/sudden sound -> proactive text and cached event-photo request. No audio saved/uploaded, video upload, movement or wake. Sound does NOT confirm opening a door. stop=关闭守望. test_message with confirm=true ONLY on explicit request sends one fixed text after default90sec; delay_seconds5-180. Any account client foreground can suppress phone pushes. Reboot/update disarms; api_accepted is not phone delivery; active=true is only an arm request, check runtime=watching for actual sensing.",
        "required":{"action":{"type":"string","description":"start, stop, status, test_message"}},
        "optional":{"confirm":{"type":"boolean","description":"true required for explicit start/test_message"},
                    "duration_minutes":{"type":"number","description":"start only:1-480,default480"},
                    "cooldown_seconds":{"type":"number","description":"start only:30-900,default120"},
                    "delay_seconds":{"type":"number","description":"test_message only:5-180 seconds,default90; leave all Impo clients background until arrival"},
                    "sensitivity":{"type":"string","description":"start only:low(2% changed area),normal(.7%),high(.3%); defaulthigh. No face/person filter."}},
        "timeout_ms":10000,
    },
    "reachy.watch.photo": {
        "description":"Retrieve the ONE already saved JPEG for an office-watch event_id; never take a replacement/new photo. Owner authorized event photos during explicitly armed watch. Open/display returned image before describing; report captured_at and distinguish sensor fact from inference. Missing/expired photo is an error, not permission to capture again. Does not arm watch or move robot.",
        "required":{"event_id":{"type":"string","description":"Exact32-character hexadecimal event_id in alert; no paths or URLs"}},
        "optional":{},"timeout_ms":10000,
    },
}
COMMAND_SPECS.update(extras.COMMAND_SPECS)
COMMAND_SPECS.update(search.COMMAND_SPECS)
COMMAND_SPECS.update({name: {**spec, "timeout_ms": 10000} for name, spec in story_specs().items()})
COMMAND_SPECS.update(playback_specs())
COMMAND_SPECS.update(native_open.COMMAND_SPECS)


def validate(command, params):
    if not isinstance(command, str) or command not in COMMAND_SPECS:
        raise bridge.BridgeError("Unsupported Reachy command; generic shell, file access and raw joint control are not exposed")
    if not isinstance(params, dict):
        raise bridge.BridgeError("Parameters must be an object")
    spec = COMMAND_SPECS[command]
    allowed = set(spec["required"]) | set(spec["optional"])
    if set(params) - allowed or set(spec["required"]) - set(params):
        raise bridge.BridgeError("Unexpected or missing command parameters")
    if command in native_open.COMMAND_SPECS:
        try:
            native_open.validate(command, params)
        except ValueError as error:
            raise bridge.BridgeError(str(error)) from error
    if command in motion.COMMANDS:
        motion.validate_parameters(command, params)
    if command in extras.COMMAND_SPECS:
        extras.validate(command, params)
    if command == search.COMMAND:
        search.validate(params)
    if command in ('reachy.watch','reachy.watch.photo'):
        watch.validate(command,params)
    if command == "camera.capture" and "reuse_last" in params and not isinstance(params["reuse_last"], bool):
        raise bridge.BridgeError("reuse_last must be a boolean")
    if command == 'camera.capture' and ('scan_id' in params or 'view' in params):
        if set(params) != {'scan_id', 'view'}:
            raise bridge.BridgeError('Cached survey requires only scan_id and view; no new capture')
        extras.validate('reachy.scan.photo', params)
    if command == "reachy.antenna":
        if not isinstance(params["action"], str) or params["action"] not in bridge.ANTENNA_GESTURES:
            raise bridge.BridgeError("Only wiggle, wave and alert are supported")
        if "degrees" in params:
            n = params["degrees"]
            if (params["action"] != "wiggle" or isinstance(n, bool)
                    or not isinstance(n, (float, int)) or not math.isfinite(n) or not 4 <= n <= 45):
                raise bridge.BridgeError("Only wiggle accepts degrees, between 4 and 45")
        if 'duration' in params:
            motion.number(params['duration'],.5,4,'duration')


def execute(command, params):
    """Fixed local operations. No caller-controlled executable, path or URL."""
    validate(command, params)
    if command == 'camera.capture' and 'scan_id' in params:
        return extras.scan_photo(params, read_saved_photo)
    if command == "camera.capture" and params.get("reuse_last"):
        return read_saved_photo()
    if command=='reachy.watch':
        return watch.configure(params)
    if command=='reachy.watch.photo':
        return watch.event_photo(params['event_id'])
    robot = bridge.Robot(DAEMON_URL)
    if command == search.COMMAND:
        return search.execute(robot, params, capture_photo)
    if command in extras.COMMAND_SPECS:
        return extras.execute(command, params, robot, capture_photo=capture_photo,
                              read_photo=read_saved_photo, all_commands=COMMAND_SPECS)
    if command == "device.health":
        snapshot = robot.status()
        return {"ok": True, **snapshot, "version":VERSION,"head_actions_paused": False,
                "mechanical_readiness": bridge.mechanical_readiness(snapshot.get('state')),
                "motion_policy":{"angular_tolerance_degrees":motion.ANGULAR_TOLERANCE,
                                 "translation_tolerance_mm":motion.TRANSLATION_TOLERANCE_MM,
                                 "user_accepted_approximate_motion":True,
                                 "pose_accuracy_required_for_completion":False,
                                 "gross_deviation_stop_degrees":15,"automatic_wake":False,
                                 "explicit_search_mechanical_wake":"reachy.search only; wake_if_needed=true; idle controller; no voice start"},
                "motion_timing":{"head_default_seconds":motion.DEFAULT_DURATION,
                                 "body_default_seconds":motion.BODY_DURATION,
                                 "antenna_default_seconds":motion.ANTENNA_DURATION,
                                 "duration_min_seconds":.5,"duration_max_seconds":4,
                                 "head_antenna_overlap":False,"large_moves_extend_duration":True},
                "last_motion":motion.last_motion(),
                "office_watch":watch.status(),
                "link": read_link_state(), "cloud_route": read_route_state(),
                "last_photo": saved_photo_metadata(),
                "last_scan": extras.scan_metadata(),
                "commands": sorted(COMMAND_SPECS),
                "collaboration": {"hub": "impo", "role": "source_and_target",
                                  "discovery": "authorized_account_dynamic",
                                  "story_publication": True}}
    if command == "reachy.antenna":
        return bridge.gesture(robot, params["action"], params.get("degrees"),
                              antenna_duration=params.get('duration',motion.ANTENNA_DURATION))
    if command in motion.COMMANDS:
        return motion.perform(robot, command, params)
    if command == "reachy.stop":
        return bridge.stop(robot)
    if command == "camera.capture":
        with bridge.movement_lock():
            robot.preflight(require_enabled=False)
            return capture_photo()
    raise bridge.BridgeError("Unsupported command")


def capture_photo(*, scan=False):
    """Caller owns the movement lock; scans use their own bounded image cache."""
    result = subprocess.run(
        [CAMERA_PYTHON, str(ROOT / "camera_capture_remote.py"), "--gadget-scan" if scan else "--gadget"],
        stdin=subprocess.DEVNULL, capture_output=True, timeout=10)
    if result.returncode or len(result.stdout) > MAX_CHILD_OUTPUT:
        raise bridge.BridgeError("Camera helper failed or exceeded its output budget; not retried")
    photo = json.loads(result.stdout)
    if not photo.get("ok"):
        raise bridge.BridgeError("Camera capture failed: " + str(photo.get("error")))
    data = base64.b64decode(photo["data_base64"], validate=True)
    if (not data.startswith(b"\xff\xd8") or not data.endswith(b"\xff\xd9")
            or len(data) > MAX_PHOTO_BYTES
            or hashlib.sha256(data).hexdigest() != photo.get("sha256")):
        raise bridge.BridgeError("Camera image failed format, size or checksum validation")
    payload = {"format": "jpeg-base64", "data_base64": photo["data_base64"],
               "width": photo["width"], "height": photo["height"],
               "sha256": photo["sha256"], "source": "reachy_mini_camera",
               "photo_id": uuid.uuid4().hex,
               "captured_at": datetime.now(timezone.utc).isoformat(), "reused": False}
    if not scan:
        bridge.atomic_json(bridge.STATE / "last-photo.json", payload)
    return payload


def read_saved_photo(path=None):
    path = path if path is not None else bridge.STATE / "last-photo.json"
    if not path.exists():
        raise bridge.BridgeError("No saved photo is available. No new photo was taken.")
    if path.stat().st_size > MAX_CHILD_OUTPUT:
        raise bridge.BridgeError("Saved photo exceeds its size limit. No new photo was taken.")
    photo = json.loads(path.read_text())
    data = base64.b64decode(photo["data_base64"], validate=True)
    if (len(data) > MAX_PHOTO_BYTES or not data.startswith(b"\xff\xd8")
            or not data.endswith(b"\xff\xd9") or hashlib.sha256(data).hexdigest() != photo["sha256"]):
        raise bridge.BridgeError("Saved photo failed validation. No new photo was taken.")
    return {**photo, "reused": True}


def saved_photo_metadata():
    path = bridge.STATE / "last-photo.json"
    if not path.exists():
        return None
    try:
        photo = read_saved_photo()
        return {k: photo[k] for k in ("photo_id", "captured_at", "sha256", "width", "height")}
    except (bridge.BridgeError, OSError, ValueError, KeyError):
        return {"available": False, "error": "Saved photo validation failed"}


def read_link_state():
    path = bridge.STATE / "link-state.json"
    try:
        return json.loads(path.read_text()) if path.exists() else None
    except (OSError, ValueError):
        return {"state": "unknown"}


def read_route_state():
    path = bridge.STATE / 'cloud-route.json'
    try:
        return json.loads(path.read_text()) if path.exists() else {'gateway_route': 'unknown'}
    except (OSError, ValueError):
        return {'gateway_route': 'unknown'}


class ReachyExecutor:
    """Each fixed operation gets an isolated, time-bounded child process."""

    def __init__(self, stories=None):
        self.stories = stories

    def run(self, command, params, timeout_ms=None):
        try:
            if isinstance(command, str) and command in native_open.COMMAND_SPECS:
                return {"ok": False, "error": "authenticated_impo_invocation_id_required"}
            if isinstance(command, str) and command in story_specs():
                if self.stories is None:
                    return {"ok": False, "error": "authenticated_impo_story_scope_required"}
                return self.stories.command(command, params)
            validate(command, params)
            limit = COMMAND_SPECS[command]["timeout_ms"] / 1000
            completed = subprocess.run(
                [sys.executable, str(ROOT / "reachy_gadget.py"), "execute", command],
                input=json.dumps(params).encode(), capture_output=True, timeout=limit,
                cwd=str(ROOT), start_new_session=True,
            )
            if len(completed.stdout) > MAX_CHILD_OUTPUT:
                return {"ok": False, "error": "Result exceeded its size budget; no automatic retry"}
            if completed.returncode:
                # A survey can fail AFTER taking valid photos or moving. The
                # child sends its own scoped evidence, never a global last run.
                try:
                    failure = json.loads(completed.stdout)
                except (ValueError, UnicodeDecodeError):
                    failure = None
                if (isinstance(failure, dict) and failure.get('result_contract') == 'reachy-partial-v1'
                        and failure.get('ok') is False and isinstance(failure.get('payload'), dict)
                        and isinstance(failure.get('error'), str)):
                    return {k: failure[k] for k in ('ok', 'payload', 'error')}
                return {"ok": False, "error": completed.stderr.decode(errors="replace")[:1500]
                        or "Child failed; effects may have occurred. Inspect before retrying."}
            payload = json.loads(completed.stdout)
            return {"ok": True, "payload": payload}
        except subprocess.TimeoutExpired:
            return {"ok": False, "error": "Timed out; effects may have occurred. No automatic retry. Inspect status/last result."}
        except (bridge.BridgeError, OSError, ValueError, KeyError) as error:
            return {"ok": False, "error": str(error)}


def info():
    from impogadget import config, identity
    device = identity.load_or_create()
    return {"name": "瑞奇 Reachy Mini", "version": VERSION, "node_id": device.node_id,
            "ble_name": device.ble_name,
            "paired": config.load_json(config.PAIRING_FILE) is not None,
            "commands": sorted(COMMAND_SPECS), "head_actions_paused": False,
            "angular_tolerance_degrees":motion.ANGULAR_TOLERANCE}


async def run_service():
    # Reuse token rotation and reconnection, without the SDK's local messaging
    # socket or generic shell/file Executor.
    from impogadget import identity
    from impogadget.link_client import Outcome
    from reachy_link import CheckedLinkSession
    from reachy_uplink import ReachyTaskWorker, account_directory
    from reachy_impo_voice import ImpoVoiceWorker, CombinedWorker
    from reachy_story import StoryController, build_story_session
    from impo_devices.link import run_link_with_uplink
    from impogadget.service import Service, DEFAULT_NOISE_HOST
    from impo_devices.cloud_route import GatewayRoute, device_api_transport

    route = GatewayRoute(observer=lambda state: bridge.atomic_json(bridge.STATE / 'cloud-route.json', state))

    class ReachyService(Service):
        async def _session(self, vm, pairing):
            description = device_description(self.identity.node_id)
            _, task_state = account_directory(bridge.STATE, vm["vm_id"] or vm["vm_name"])
            executor = ReachyExecutor(StoryStore(task_state / "published-story.json"))
            story_session = build_story_session(CheckedLinkSession, StoryController(task_state / "story-operations.sqlite3"))
            search_session = native_open.build_native_session(search.build_search_session(story_session, search.SearchController(executor, task_state / 'search-operations.sqlite3')))
            session = search_session(
                noise_host=pairing.get("noise_host") or DEFAULT_NOISE_HOST,
                vm_id=vm["vm_id"] or vm["vm_name"], vm_auth_token=vm["vm_auth_token"],
                device=description, run_command=executor.run,
                connect=route.connect,
            )
            self._current = session
            started = time.monotonic()
            def workers():
                account_ref, state = account_directory(bridge.STATE, vm["vm_id"] or vm["vm_name"])
                return CombinedWorker(
                    ReachyTaskWorker(session, vm_id=vm["vm_id"] or vm["vm_name"],
                                     node_id=self.identity.node_id, directory=bridge.STATE),
                    ImpoVoiceWorker(session, account_ref=account_ref, node_id=self.identity.node_id,
                                    state=state, socket_path=bridge.STATE / 'voice.sock'))
            try:
                outcome = await run_link_with_uplink(session, self._stop,
                    workers,
                    required=False)
            except Exception as error:
                logging.getLogger(__name__).warning("Session ended: %s", type(error).__name__)
                outcome = Outcome.CLOSED
            finally:
                self._current = None
                route.websocket_ended()
            return outcome, time.monotonic() - (session.registered_at or started)

    service = ReachyService(identity=identity.load_or_create(), executor=ReachyExecutor())
    loop = asyncio.get_running_loop()
    for signum in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(signum, service.stop)
    watcher=watch.WatchManager(lambda:service._current,service._stop,CAMERA_PYTHON,str(ROOT/'watch_sensor_remote.py'))
    watch_task=asyncio.create_task(watcher.run())
    try:
        with device_api_transport(route):
            await service.run()
    finally:
        watch_task.cancel()
        await asyncio.gather(watch_task,return_exceptions=True)


def device_description(node_id):
    from impogadget.link_client import DeviceDescription
    # Product metadata is independent of the existing node/pairing identity.
    # A developer key must never be copied to the robot for this binding.
    product_id = os.environ.get("IMPO_REACHY_PRODUCT_ID", "")
    if product_id:
        try:
            if str(uuid.UUID(product_id)) != product_id:
                raise ValueError()
        except (ValueError, TypeError, AttributeError):
            raise bridge.BridgeError("IMPO_REACHY_PRODUCT_ID must be a lowercase product UUID") from None
    class ReachyDescription(DeviceDescription):
        def register_params(self):
            return {**super().register_params(), "model_id": "reachy-mini-wireless",
                    **({"product_id": product_id} if product_id else {}),
                    "capabilities": {"camera": True, "speaker": True,
                                     "microphone": True, "features": ["antenna_gestures","head_gestures","body_rotation","head_pose","wake_sleep","manual_office_watch","local_sound_event_detection","visual_change_statistics","dance_control","emotion_gestures","three_view_survey","three_view_body_search","voice_session_control","face_tracking_control","volume_control","capability_catalogue","native_audio_playback","owned_playback_receipts","native_sensor_status","local_game_control","native_behavior_settings","native_interaction_settings","paired_browser_display","persistent_local_alarms","dual_wake_voice_routes","impo_voice_notes"]}}
    return ReachyDescription(node_id=node_id, display_name="瑞奇 Reachy Mini",
                             version=VERSION, commands=COMMAND_SPECS)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("info", "pair", "run", "execute"))
    parser.add_argument("command", nargs="?", choices=tuple(COMMAND_SPECS))
    parser.add_argument("--timeout", type=int, default=600)
    args = parser.parse_args()
    os.umask(0o077)
    os.environ.setdefault("IMPOGADGET_STATE_DIR", str(ROOT / ".gadget-state"))
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s: %(message)s")
    try:
        if args.mode == "info":
            print(json.dumps(info(), ensure_ascii=False))
        elif args.mode == "pair":
            from impogadget.cli import cmd_pair
            return cmd_pair(argparse.Namespace(timeout=args.timeout, force=False))
        elif args.mode == "run":
            if os.geteuid() == 0:
                raise bridge.BridgeError("Run the Reachy Gadget service as pollen, not root")
            asyncio.run(run_service())
        elif args.mode == "execute":
            raw = sys.stdin.buffer.read(4097)
            if len(raw) > 4096:
                raise bridge.BridgeError("Parameters are too large")
            print(json.dumps(execute(args.command, json.loads(raw)), separators=(",", ":")))
        return 0
    except extras.SurveyInterrupted as error:
        print(json.dumps({'result_contract': 'reachy-partial-v1', 'ok': False,
                          'error': str(error), 'payload': error.payload}, separators=(',', ':')))
        return 1
    except (bridge.BridgeError, OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        print(str(error), file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
