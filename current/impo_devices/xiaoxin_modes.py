"""Cloud-only mode selection. Original firmware reads it at next bootstrap."""
from pathlib import Path

from .authorize import save_private
from .xiaoxin_service import private_json


def mode_command(directory, name, params, *, automatic=False):
    directory = Path(directory)
    if automatic:
        if name == "device.mode.get" and not params:
            return {"ok": True, "payload": {"configured_mode": "automatic",
                "restart_required": False, "device_restarted": False,
                "instructions": "普通对话走原生，明确调用应诺/IMPO时逐轮分流；日常使用不切整机模式、不需重启。"}}
        return {"ok": False, "error": "automatic_routing_enabled",
                "instructions": "自动分流已启用；维护回退须由管理员操作，不把日常请求改为整机切换。"}
    if name == "device.mode.set":
        if set(params) != {"mode"} or params["mode"] not in ("native", "impo"):
            return {"ok": False, "error": "mode_requires_native_or_impo"}
        save_private(directory / "mode.json", {"mode": params["mode"]})
    elif name != "device.mode.get" or params:
        return {"ok": False, "error": "unsupported_command"}
    configured = private_json(directory / "mode.json")["mode"]
    path = directory / "last-bootstrap.json"
    last = private_json(path).get("mode") if path.exists() else None
    return {"ok": True, "payload": {
        "configured_mode": configured, "last_bootstrap_mode": last,
        "effective": "next_device_bootstrap", "device_restarted": False,
        "restart_required": configured != last,
        "instructions": "切换需断电重启小新。原生模式下，回到 IMPO 请在手机 IMPO 设置此设备 mode=impo，再重启。",
        "original_backend_modified": False, "mac_bridge_required": False}}
