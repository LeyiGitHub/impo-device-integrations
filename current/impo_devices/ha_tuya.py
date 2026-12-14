"""Allowlisted Tuya camera operations through the existing HA Supervisor API."""
import json
from .ha_camera import CameraError
from .ha_camera_api import request, snapshot

CAMERA = "camera.ke_ting_zhi_neng_she_xiang_ji"
DIRECTIONS = ["up", "down", "left", "right", "stop"]
SPECS = {
    "tuya.move": {"description": "Move the bedroom Tuya camera one short step, or stop it.",
                  "required": {"direction": {"type": "string", "enum": DIRECTIONS}}, "optional": {}, "timeout_ms": 30000},
    "tuya.observations": {"description": "Read Tuya vision monitor health, last frame time and recent scene changes and person observations.",
                          "required": {}, "optional": {}, "timeout_ms": 6000},
}


def command(name, params, timeout_ms):
    if not isinstance(params, dict):
        raise CameraError("invalid_tuya_parameters")
    if timeout_ms is not None and (type(timeout_ms) not in (int, float) or timeout_ms < 1000):
        raise CameraError("invalid_tuya_deadline")
    timeout = min(28, (timeout_ms or 30000) / 1000 - 0.5)
    if name == "tuya.move" and set(params) == {"direction"} and params["direction"] in DIRECTIONS:
        request("services/impo_tuya/move", timeout, params)
        return {"source": CAMERA, "room": "卧室", "direction": params["direction"], "command_completed": True}
    if name == "tuya.observations" and not params:
        state = json.loads(request("states/sensor.impo_tuya_observations", timeout))
        attrs = state["attributes"]
        return {"source": CAMERA, "room": "卧室", "monitor": state["state"], "last_frame": attrs.get("last_frame"),
                "frames": attrs.get("frames"), "recent": attrs.get("recent", [])}
    if name != "camera.capture" or params != {"camera": "tuya"}:
        raise CameraError("unsupported_tuya_parameters")
    return snapshot(CAMERA, {"room": "卧室", "camera_model": "Tuya Security Camera"}, timeout)
