#!/usr/bin/env python3
"""Small, dependency-free Reachy Mini REST bridge for Impo Desktop."""

import argparse
import base64
import concurrent.futures
import contextlib
from datetime import datetime, timezone
import fcntl
import hashlib
import ipaddress
import json
import math
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

ROOT = Path(__file__).resolve().parent
CONFIG = ROOT / "reachy.local.json"
STATE = ROOT / ".bridge"
POSE_KEYS = ("x", "y", "z", "roll", "pitch", "yaw")
ANTENNA_GESTURES = {"wiggle", "wave", "alert"}
HEAD_GESTURES = {"nod", "shake", "tilt", "curious", "happy"}


class BridgeError(Exception):
    pass


def atomic_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_name(path.name + "." + uuid.uuid4().hex + ".tmp")
    try:
        with temporary.open("x", encoding="utf-8") as f:
            json.dump(value, f, ensure_ascii=False, indent=2, allow_nan=False)
            f.flush()
            os.fsync(f.fileno())
        os.replace(temporary, path)
    finally:
        temporary.unlink(missing_ok=True)


def local_url(value):
    """Only explicitly named local daemons; never route robot traffic via proxies."""
    p = urllib.parse.urlsplit(value)
    if (p.scheme != "http" or not p.hostname or p.username or p.password
            or p.path not in ("", "/") or p.query or p.fragment):
        raise BridgeError("Use a local daemon address, e.g. http://192.168.1.25:8000")
    host = p.hostname
    try:
        addresses = socket.getaddrinfo(host, p.port or 80, type=socket.SOCK_STREAM)
    except OSError as e:
        raise BridgeError("Cannot resolve robot address: " + host) from e
    if not addresses or any(not (ipaddress.ip_address(a[4][0]).is_private
                                or ipaddress.ip_address(a[4][0]).is_loopback)
                            or ipaddress.ip_address(a[4][0]).is_unspecified
                            or ipaddress.ip_address(a[4][0]).is_multicast
                            for a in addresses):
        raise BridgeError("Robot must use a private LAN or loopback address")
    return value.rstrip("/")


class Robot:
    def __init__(self, url, timeout=2.0):
        self.url = local_url(url)
        self.timeout = timeout
        self.http = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def request(self, method, path, body=None):
        data = None if body is None else json.dumps(body, allow_nan=False).encode()
        request = urllib.request.Request(self.url + path, data=data, method=method,
                                         headers={"Content-Type": "application/json"})
        try:
            with self.http.open(request, timeout=self.timeout) as response:
                raw = response.read(1024 * 1024 + 1)
                if len(raw) > 1024 * 1024:
                    raise BridgeError("Robot response exceeds the size limit")
                return json.loads(raw) if raw else None
        except urllib.error.HTTPError as e:
            detail = e.read(1000).decode("utf-8", errors="replace")
            raise BridgeError(f"Robot HTTP {e.code} for {path}: {detail}") from e
        except (OSError, ValueError, urllib.error.URLError) as e:
            suffix = (" Command outcome is unknown; do not automatically retry."
                      if method != "GET" else " Check power, connection and daemon.")
            raise BridgeError(f"Cannot complete {method} {path}: {e}.{suffix}") from e

    def get(self, path):
        return self.request("GET", path)

    def post(self, path, body):
        return self.request("POST", path, body)

    def status(self):
        # Read-only. No wake, motor enable, app stop or daemon start.
        daemon = self.get("/api/daemon/status")
        if not isinstance(daemon, dict) or not any(
                key in daemon for key in ("state", "robot_name", "version", "backend_status")):
            raise BridgeError("Endpoint does not identify as a Reachy Mini daemon")
        return {"url": self.url, "daemon": daemon,
                "state": self.get("/api/state/full"),
                "app": self.get("/api/apps/current-app-status"),
                "running_moves": self.get("/api/move/running")}

    def preflight(self, require_enabled=True):
        status = self.status()
        state = status["state"]
        if not isinstance(state, dict):
            raise BridgeError("Robot did not return a valid state")
        if require_enabled and state.get("control_mode") != "enabled":
            raise BridgeError("Motors are not enabled. Wake the robot in Reachy Mini Control first.")
        app = status["app"]
        if app and (not isinstance(app, dict)
                    or app.get("state", app.get("status")) not in ("stopped", "done", "error")):
            raise BridgeError("A robot app may be active. Stop it in Reachy Mini Control before moving.")
        if status["running_moves"]:
            raise BridgeError("Robot is already moving; try after it becomes idle")
        # Newer daemons expose a managed lock that also covers remote sessions.
        schema = self.get("/openapi.json")
        if "/api/daemon/robot-app-lock-status" in schema.get("paths", {}):
            lock = self.get("/api/daemon/robot-app-lock-status")
            if not isinstance(lock, dict) or lock.get("state") != "free":
                raise BridgeError("Robot is held by another app or remote session")
        return state


def finite_numbers(value, keys):
    if not isinstance(value, dict):
        raise BridgeError("Robot did not return an Euler head pose")
    result = {}
    for key in keys:
        n = value.get(key)
        if isinstance(n, bool) or not isinstance(n, (int, float)) or not math.isfinite(n):
            raise BridgeError("Missing or invalid robot position: " + key)
        result[key] = n
    return result


def mechanical_readiness(state):
    """Physical standby is independent of cloud reachability; no writes."""
    result = {'mechanical_awake': None, 'mechanical_motion_ready': False,
              'posture': 'unknown', 'requires_mechanical_wake': None,
              'blockers': ['pose_unavailable']}
    if not isinstance(state, dict):
        return result
    try:
        head = finite_numbers(state.get('head_pose'), POSE_KEYS)
        antennas = state.get('antennas_position')
        if (not isinstance(antennas, list) or len(antennas) != 2 or
                any(isinstance(v, bool) or not isinstance(v, (int, float))
                    or not math.isfinite(v) for v in antennas)):
            return result
    except BridgeError:
        return result
    sleeping = head['z'] < -.03 or any(abs(v) > math.radians(120) for v in antennas)
    enabled = state.get('control_mode') == 'enabled'
    blockers = (['robot_sleeping'] if sleeping else []) + ([] if enabled else ['motors_not_enabled'])
    return {'mechanical_awake': not sleeping, 'mechanical_motion_ready': not blockers,
            'posture': 'sleeping' if sleeping else 'awake',
            'requires_mechanical_wake': sleeping, 'motors_enabled': enabled,
            'head_z_mm': round(head['z'] * 1000, 2),
            'antenna_positions_degrees': [round(math.degrees(v), 2) for v in antennas],
            'blockers': blockers,
            'scope': 'physical_pose_and_motors_only; controller ownership must also be idle'}


@contextlib.contextmanager
def movement_lock():
    STATE.mkdir(parents=True, exist_ok=True)
    with (STATE / "movement.lock").open("a") as f:
        try:
            fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as e:
            raise BridgeError("Another bridge movement is active") from e
        yield


def gesture_targets(state, kind, degrees=None):
    defaults = {"nod": 12, "wiggle": 30, "shake": 18, "tilt": 12}
    if degrees is not None and (kind not in defaults or not math.isfinite(degrees)
                                or not 4 <= degrees <= (45 if kind == "wiggle" else 25)):
        raise BridgeError("Degrees must be 4–25 for head gestures, 4–45 for wiggle")
    if kind == "wake":
        return [{}]
    amplitude = math.radians(degrees if degrees is not None else defaults.get(kind, 12))
    head = finite_numbers(state.get("head_pose"), POSE_KEYS)
    antennas = state.get("antennas_position")
    if (not isinstance(antennas, list) or len(antennas) != 2
            or any(isinstance(n, bool) or not isinstance(n, (int, float))
                   or not math.isfinite(n) for n in antennas)):
        raise BridgeError("Cannot safely read original antenna positions")
    if kind in ANTENNA_GESTURES and mechanical_readiness(state)['mechanical_awake'] is False:
        raise BridgeError('robot_sleeping: Robot is mechanically asleep (head lowered or antennas folded). '
                          'No antenna target was sent. Mechanically wake it before moving; '
                          'this is not a narrower antenna range. Do not start voice just to move.')
    if kind not in ANTENNA_GESTURES:
        if any(abs(head[k]) > math.radians(20) for k in ("roll", "pitch", "yaw")):
            raise BridgeError("Head is too far from neutral for this gesture")
        if any(abs(head[k]) > 0.04 for k in ("x", "y", "z")):
            raise BridgeError("Head translation is too far from neutral for this gesture")
    def pose(axis, delta):
        return {"head_pose": dict(head, **{axis: head[axis] + delta})}
    def antenna(delta):
        return {"antennas": [antennas[0] + delta, antennas[1] - delta]}
    if kind == "nod":
        targets = [pose("pitch", amplitude), {"head_pose": head}]
    elif kind == "wiggle":
        targets = [antenna(amplitude), antenna(-amplitude), {"antennas": antennas}]
    elif kind == "wave":
        targets = [{"antennas": [antennas[0] + math.radians(35), antennas[1]]},
                   {"antennas": [antennas[0], antennas[1] - math.radians(35)]},
                   {"antennas": antennas}]
    elif kind == "alert":
        targets = [antenna(math.radians(35)), {"antennas": antennas}]
    elif kind == "shake":
        targets = [pose("yaw", amplitude), pose("yaw", -amplitude), {"head_pose": head}]
    elif kind == "tilt":
        targets = [pose("roll", amplitude), pose("roll", -amplitude), {"head_pose": head}]
    elif kind == "curious":
        targets = [{"head_pose": dict(head, roll=head["roll"] + math.radians(12),
                                     pitch=head["pitch"] - math.radians(6)),
                    "antennas": [antennas[0] + math.radians(20), antennas[1]]},
                   {"head_pose": head, "antennas": antennas}]
    elif kind == "happy":
        targets = [{**pose("roll", math.radians(8)), **antenna(math.radians(25))},
                   {**pose("roll", -math.radians(8)), **antenna(-math.radians(25))},
                   {"head_pose": head, "antennas": antennas}]
    else:
        raise BridgeError("Unknown gesture")
    for target in targets:
        p = target.get("head_pose")
        if p and (any(abs(p[k]) > math.radians(30) for k in ("roll", "pitch", "yaw"))
                  or abs(p["yaw"] - state.get("body_yaw", 0.0)) > math.radians(55)):
            raise BridgeError("Gesture would exceed this bridge's head limits; reduce degrees or start near neutral")
        if any(abs(n) > math.radians(85) for n in target.get("antennas", [])):
            raise BridgeError("Gesture would exceed this bridge's antenna limits")
    return targets


def verify_target(robot, target, wake=False):
    deadline = time.monotonic() + 0.8
    while True:
        observed = robot.get("/api/state/full")
        if not isinstance(observed, dict) or observed.get("control_mode") != "enabled":
            raise BridgeError("Motor state changed during movement")
        errors = {}
        if wake or "head_pose" in target:
            actual = finite_numbers(observed.get("head_pose"), POSE_KEYS)
            if wake:
                errors = {k: actual[k] for k in POSE_KEYS if abs(actual[k]) >
                          (0.04 if k in ("x", "y", "z") else math.radians(20))}
            else:
                errors = {k: actual[k] - target["head_pose"][k] for k in POSE_KEYS
                          if abs(actual[k] - target["head_pose"][k]) >
                          (0.006 if k in ("x", "y", "z") else math.radians(2))}
        if "antennas" in target:
            actual = observed.get("antennas_position")
            if (not isinstance(actual, list) or len(actual) != 2
                    or any(isinstance(n, bool) or not isinstance(n, (int, float))
                           or not math.isfinite(n) for n in actual)):
                raise BridgeError("Invalid antenna state")
            errors.update({f"antenna_{i}": a-b for i,(a,b) in enumerate(zip(actual, target["antennas"]))
                           if abs(a-b) > math.radians(3)})
        if not errors:
            return observed
        if time.monotonic() >= deadline:
            detail = {k: round(v * (1000 if k in ("x", "y", "z") else 180/math.pi), 2)
                      for k,v in errors.items()}
            raise BridgeError("Movement did not reach its target (position mm / angle degrees): " + json.dumps(detail))
        time.sleep(0.08)


def gesture(robot, kind, degrees=None, *, antenna_duration=1.5):
    with movement_lock():
        validation = STATE / "head_validation.json"
        if kind in HEAD_GESTURES and validation.exists():
            report = json.loads(validation.read_text())
            if report.get("url") == robot.url and report.get("paused"):
                raise BridgeError("Head gestures are paused after a measured return-position error. "
                                  "Inspect the head/linkages and complete validation before using head gestures. "
                                  "Antenna gestures and photo remain available.")
        state = robot.preflight(require_enabled=kind != "wake")
        targets = gesture_targets(state, kind, degrees)
        run_id = uuid.uuid4().hex
        receipt = {"run_id": run_id, "url": robot.url, "action": kind, "move_id": None,
                   "started_at": datetime.now(timezone.utc).isoformat(),
                   "last_verified_step": 0}
        receipt_path = STATE / "active.json"
        cancel_path = STATE / (run_id + ".cancel")
        atomic_json(receipt_path, receipt)

        def record(phase, **extra):
            atomic_json(STATE / "last_result.json", {
                **receipt, "phase": phase, "verified": False,
                "updated_at": datetime.now(timezone.utc).isoformat(), **extra})

        completed = False
        try:
            record("started")
            for step, target in enumerate(targets, start=1):
                if cancel_path.exists():
                    raise BridgeError("Movement cancelled")
                receipt["target"] = target
                if kind in ANTENNA_GESTURES:
                    record("streaming_antennas", step=step)
                    stream_antennas(robot, target["antennas"], cancel_path, duration=antenna_duration)
                    observed = verify_target(robot, target)
                    receipt["last_verified_step"] = step
                    record("step_verified", step=step, observed=observed)
                    continue
                body = {} if kind == "wake" else dict(target, duration=1.5, interpolation="minjerk",
                                                      body_yaw=state.get("body_yaw", 0.0))
                endpoint = "/api/move/play/wake_up" if kind == "wake" else "/api/move/goto"
                record("requesting_move", step=step, target=target)
                reply = robot.post(endpoint, body)
                move_id = reply.get("uuid") if isinstance(reply, dict) else None
                try:
                    uuid.UUID(move_id)
                except (ValueError, TypeError, AttributeError) as e:
                    raise BridgeError("Move was submitted but no valid move ID was returned; do not retry") from e
                receipt["move_id"] = move_id
                atomic_json(receipt_path, receipt)
                record("move_submitted", step=step, target=target)
                deadline = time.monotonic() + (12.0 if kind == "wake" else 4.0)
                while True:
                    if cancel_path.exists():
                        raise BridgeError("Movement cancelled")
                    running = robot.get("/api/move/running")
                    if not isinstance(running, list):
                        raise BridgeError("Invalid running-move response")
                    if not any(isinstance(m, dict) and m.get("uuid") == move_id for m in running):
                        break
                    if time.monotonic() > deadline:
                        raise BridgeError("Move did not finish within its deadline")
                    time.sleep(0.1)
                observed = verify_target(robot, target, wake=kind == "wake")
                receipt["last_verified_step"] = step
                record("step_verified", step=step, target=target, observed=observed)
            record("completed", verified=True, returned_to_original_pose=kind != "wake")
            completed = True
            return {"ok": True, "action": kind, "url": robot.url,
                    "verified": True, "returned_to_original_pose": kind != "wake",
                    "steps": len(targets)}
        finally:
            if not completed:
                with contextlib.suppress(OSError):
                    record("failed_or_interrupted", error=str(sys.exc_info()[1] or "Movement incomplete"))
            if not completed and receipt["move_id"]:
                # Cancel only the movement owned by this bridge. Never stop another app.
                try:
                    running = robot.get("/api/move/running")
                    if any(m.get("uuid") == receipt["move_id"] for m in running):
                        robot.post("/api/move/stop", {"uuid": receipt["move_id"]})
                except (BridgeError, TypeError, AttributeError):
                    pass
            if completed:
                receipt_path.unlink(missing_ok=True)
            cancel_path.unlink(missing_ok=True)


def stream_antennas(robot, target, cancel_path, duration=1.5, *, guard=None):
    """A finite smooth antenna trajectory that never commands the head.

    Daemon 1.10 goto also reissues a measured head pose for antenna-only moves.
    The antenna-only set_target API avoids disturbing head position.
    """
    original = robot.get("/api/state/full").get("antennas_position")
    if (not isinstance(original, list) or len(original) != 2
            or any(isinstance(n, bool) or not isinstance(n, (float, int))
                   or not math.isfinite(n) for n in original)):
        raise BridgeError("Invalid antenna state before trajectory")
    if (isinstance(duration, bool) or not isinstance(duration, (int, float))
            or not math.isfinite(duration) or not .4 <= duration <= 4):
        raise BridgeError("Antenna duration must be 0.4–4 seconds")
    # Minjerk peak speed is 1.875 times mean speed. Stretch large swings.
    duration = max(duration, 1.875 * max(abs(a-b) for a,b in zip(original,target)) / math.radians(180))
    samples = max(8, math.ceil(duration*20))
    started = time.monotonic()
    for index in range(1, samples + 1):
        if guard:
            guard()
        wait = started + duration * index / samples - time.monotonic()
        if wait > 0:
            time.sleep(wait)
        if cancel_path.exists():
            raise BridgeError("Movement cancelled")
        t = index / samples
        blend = 10*t**3 - 15*t**4 + 6*t**5
        angles = list(target) if index == samples else [a + (b-a)*blend for a,b in zip(original, target)]
        reply = robot.post("/api/move/set_target", {"target_antennas": angles})
        if not isinstance(reply, dict) or reply.get("status") != "ok":
            raise BridgeError("Antenna target was not accepted; movement stopped without retry")
    return duration


def stop(robot):
    path = STATE / "active.json"
    if not path.exists():
        return {"ok": True, "stopped": False, "detail": "No bridge-owned move is recorded"}
    receipt = json.loads(path.read_text())
    if receipt.get("url") != robot.url:
        raise BridgeError("Recorded movement belongs to a different robot address")
    run_id = receipt.get("run_id", "")
    if len(run_id) != 32 or any(c not in "0123456789abcdef" for c in run_id):
        raise BridgeError("Invalid bridge movement record")
    (STATE / (run_id + ".cancel")).touch()
    move_id = receipt.get("move_id")
    running = robot.get("/api/move/running")
    stopped = bool(move_id and any(m.get("uuid") == move_id for m in running))
    if stopped:
        robot.post("/api/move/stop", {"uuid": move_id})
    return {"ok": True, "stopped": stopped, "cancel_requested": True,
            "detail": "Only this bridge's trajectory was asked to stop; antenna streaming checks its cancel marker"}


def strip_jpeg_metadata(data):
    """Drop APP1..APP15/COM headers; leave JPEG pixel data untouched."""
    output = bytearray(data[:2])
    offset = 2
    while offset < len(data):
        if data[offset] != 0xff or offset + 3 >= len(data):
            raise BridgeError("Malformed JPEG header")
        marker = data[offset + 1]
        if marker in (0xda, 0xd9):
            output.extend(data[offset:])
            return bytes(output)
        size = int.from_bytes(data[offset+2:offset+4], "big")
        end = offset + 2 + size
        if size < 2 or end > len(data):
            raise BridgeError("Malformed JPEG segment")
        if not (0xe1 <= marker <= 0xef or marker == 0xfe):
            output.extend(data[offset:end])
        offset = end
    raise BridgeError("JPEG is missing pixel data")


def pack_photo(data, width, height):
    if (not data.startswith(b"\xff\xd8") or not data.endswith(b"\xff\xd9")
            or len(data) > 2_000_000):
        raise BridgeError("Camera did not return a valid bounded JPEG")
    photo_id = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-" + uuid.uuid4().hex[:8]
    directory = STATE / "photos" / photo_id
    directory.mkdir(parents=True)
    original = directory / "photo.jpg"
    original.write_bytes(data)
    preview = directory / "preview.jpg"
    for size, quality in [(360, 40), (320, 30), (256, 25), (224, 20), (160, 15), (96, 10)]:
        size = min(size, max(width, height))
        result = subprocess.run(["/usr/bin/sips", "-Z", str(size), "-s", "format", "jpeg",
                                 "-s", "formatOptions", str(quality), str(original), "--out", str(preview)],
                                capture_output=True, timeout=4)
        if result.returncode:
            raise BridgeError("Cannot prepare photo preview: " + result.stderr.decode(errors="replace")[:500])
        preview.write_bytes(strip_jpeg_metadata(preview.read_bytes()))
        if preview.stat().st_size <= 3800:
            break
    thumbnail = preview.read_bytes()
    if len(thumbnail) > 3800:
        raise BridgeError("Photo saved, but preview exceeds Impo's command-output limit: " + str(original))
    metadata = subprocess.run(["/usr/bin/sips", "-g", "pixelWidth", "-g", "pixelHeight", str(preview)],
                              capture_output=True, text=True, timeout=3).stdout
    dimensions = {k: int(v) for k,v in re.findall(r"(pixelWidth|pixelHeight):\s*(\d+)", metadata)}
    full_base64 = base64.b64encode(data).decode("ascii")
    chunks = []
    for index, start in enumerate(range(0, len(full_base64), 9000)):
        part = directory / f"original-{index:03d}.b64.txt"
        part.write_text(full_base64[start:start+9000], encoding="ascii")
        chunks.append(part.name)
    manifest = directory / "manifest.json"
    atomic_json(manifest, {"photo_id": photo_id, "mime_type": "image/jpeg", "original_path": str(original),
                           "sha256": hashlib.sha256(data).hexdigest(), "width": width, "height": height,
                           "encoding": "base64", "directory": str(directory), "chunks": chunks})
    return {"ok": True, "action": "photo", "source": "reachy_mini_camera", "photo_id": photo_id,
            "captured_at": datetime.now(timezone.utc).isoformat(),
            "original": {"path": str(original), "width": width, "height": height,
                         "sha256": hashlib.sha256(data).hexdigest()},
            "original_manifest": str(manifest),
            "preview": {"mime_type": "image/jpeg", "path": str(preview),
                        "width": dimensions.get("pixelWidth"), "height": dimensions.get("pixelHeight"),
                        "sha256": hashlib.sha256(thumbnail).hexdigest(),
                        "data_base64": base64.b64encode(thumbnail).decode("ascii")}}


def capture_photo(robot):
    with movement_lock():
        robot.preflight(require_enabled=False)
        path = STATE / "camera.json"
        if not path.exists():
            raise BridgeError("Camera bridge has not been configured; run setup_reachy_camera.py first")
        config = json.loads(path.read_text())
        if config.get("host") != urllib.parse.urlsplit(robot.url).hostname:
            raise BridgeError("Camera SSH key is configured for a different robot address")
        command = ["/usr/bin/ssh", "-T", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
                   "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=3",
                   "-o", "ConnectionAttempts=1", "-o", "UserKnownHostsFile=" + config["known_hosts"],
                   "-i", config["key"], config["user"] + "@" + config["host"]]
        try:
            response = subprocess.run(command, stdin=subprocess.DEVNULL, capture_output=True, timeout=15)
        except subprocess.TimeoutExpired as e:
            raise BridgeError("Camera capture timed out; no movement was requested") from e
        if len(response.stdout) > 3_000_000:
            raise BridgeError("Camera response exceeds the size limit")
        if response.returncode:
            raise BridgeError("Camera helper failed: " + (response.stderr or response.stdout).decode(errors="replace")[:1500])
        payload = json.loads(response.stdout)
        if not payload.get("ok"):
            raise BridgeError("Camera capture failed: " + str(payload.get("error")))
        data = base64.b64decode(payload["data_base64"], validate=True)
        if hashlib.sha256(data).hexdigest() != payload.get("sha256"):
            raise BridgeError("Camera JPEG checksum mismatch")
        return pack_photo(data, payload["width"], payload["height"])


def discover():
    def probe(url):
        try:
            robot = Robot(url, timeout=1)
            daemon = robot.get("/api/daemon/status")
            if not isinstance(daemon, dict) or not any(
                    k in daemon for k in ("state", "robot_name", "version", "backend_status")):
                raise BridgeError("Not a Reachy Mini daemon")
            return {"url": url, "reachable": True, "daemon": daemon}
        except BridgeError as e:
            return {"url": url, "reachable": False, "error": str(e)}
    candidates = ["http://127.0.0.1:8000", "http://reachy-mini.local:8000"]
    if CONFIG.exists():
        saved = json.loads(CONFIG.read_text()).get("url")
        if saved and saved not in candidates:
            candidates.insert(0, saved)
    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
        results = list(pool.map(probe, candidates))
    return {"ok": any(r["reachable"] for r in results), "probes": results}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", help="Override the saved local robot address")
    parser.add_argument("--degrees", type=float, help="Gesture amplitude: head 4–25 degrees, antennas 4–45")
    parser.add_argument("action", choices=("discover", "configure", "status", "last-result", "wake", "nod", "wiggle",
                                           "wave", "alert", "shake", "tilt", "curious", "happy", "photo", "stop"))
    args = parser.parse_args()
    try:
        if args.action == "discover":
            result = discover()
        elif args.action == "last-result":
            path = STATE / "last_result.json"
            result = {"ok": True, "record": json.loads(path.read_text()) if path.exists() else None,
                      "note": "Local action record; timestamps identify the attempt. No robot commands were sent."}
        else:
            config = json.loads(CONFIG.read_text()) if CONFIG.exists() else {}
            url = args.url or config.get("url")
            if not url:
                raise BridgeError("Robot address is not configured. Run discover or use --url http://ROBOT_IP:8000 configure")
            robot = Robot(url)
            if args.action == "configure":
                status = robot.status()
                atomic_json(CONFIG, {"url": robot.url})
                result = {"ok": True, "configured": robot.url, "status": status}
            elif args.action == "status":
                result = {"ok": True, **robot.status()}
            elif args.action == "stop":
                result = stop(robot)
            elif args.action == "photo":
                result = capture_photo(robot)
            else:
                result = gesture(robot, args.action, args.degrees)
        print(json.dumps(result, ensure_ascii=False, indent=2, allow_nan=False))
        return 0 if result["ok"] else 1
    except (BridgeError, OSError, ValueError, KeyError, subprocess.SubprocessError) as e:
        print(json.dumps({"ok": False, "error": str(e)}, ensure_ascii=False), file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        print('{"ok":false,"error":"Interrupted; no automatic movement retry"}', file=sys.stderr)
        return 130


if __name__ == "__main__":
    sys.exit(main())
