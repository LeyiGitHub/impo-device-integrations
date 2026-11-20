"""Production adapters for the V2.1 tools; no hardware I/O at import time."""
from __future__ import annotations

import importlib.util
import json
import sys
import threading
import uuid
from datetime import datetime, timezone
from http.server import ThreadingHTTPServer
from pathlib import Path

from test_tool.mass_tool_support import bundled_resource_root

MODES = {
    "tdoa": "声源方向",
    "pair": "双板 NFC 通用检测",
    "peer": "NFC 互认 / 实卡测速（限定样机）",
    "speed": "NFC 板端延迟（限定样机）",
    "motion": "四足运动工作台",
}
SMOKE_ITEMS = (
    "IMU 身份与翻面读数", "PA09 / PA13 触摸变化", "NFC 实卡读取",
    "双板 NFC 靠近 / 移开", "双麦左 / 右声源", "RGB 三色与亮度",
    "扬声器开 / 关机音", "四舵机动作与急停", "离线网页配网 / 恢复联网",
)
RESULTS = ("未测", "通过（人工确认）", "失败", "不适用")
# Source firmware deliberately assigns peer roles to these sample identities.
# Do not silently change the product identity/allowlist as part of tooling.
PEER_READER = "6b3bc01b1642ccbd"
PEER_TARGET = "6b3bc01b1442ccbd"


def load_tool(name: str):
    if name not in {"tdoa_direction_dashboard", "nfc_board_pair_test",
                    "nfc_peer_dashboard", "nfc_speed_test", "quadruped_motion_studio"}:
        raise ValueError("不支持的外设工具")
    path = bundled_resource_root() / "tools" / f"{name}.py"
    key = f"mass_peripheral_{name}_{uuid.uuid4().hex}"
    spec = importlib.util.spec_from_file_location(key, path)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"无法加载 {path.name}")
    module = importlib.util.module_from_spec(spec)
    sys.modules[key] = module  # dataclasses needs a registered module
    try:
        spec.loader.exec_module(module)
    except Exception:
        sys.modules.pop(key, None)
        raise
    return module


def validate_pair(device, peer, identities, *, product_peer=False):
    if peer is None or peer.transport_id is None or device.transport_id == peer.transport_id:
        raise ValueError("请选择另一台在线 ADB 设备，不能与 Reader 相同")
    if len(identities) != 2 or len(set(identities)) != 2:
        raise ValueError("两台设备必须返回不同的有效 ChipID")
    if product_peer and tuple(identities) != (PEER_READER, PEER_TARGET):
        raise ValueError("产品互认仅支持固件白名单 Reader 1642 / Target 1442；"
                         "量产任意设备请使用“双板 NFC 通用检测”或测试台实卡扫描")


class PeripheralServer:
    """One loopback-only dashboard; stop fully before handing ADB to another."""
    def __init__(self, adb_path: Path):
        self.adb_path = adb_path
        self.url = None
        self.mode = None
        self._server = None
        self._thread = None
        self._module = None
        self._cleanup = None
        self._snapshot = lambda: {}

    def start(self, mode, device, *, peer=None, identities=(), project=None):
        self.stop()
        if device.transport_id is None or device.is_boot:
            raise ValueError("请选择已运行固件的 ADB 设备")
        if mode not in MODES:
            raise ValueError("未知工作台")
        if mode in {"pair", "peer", "speed"}:
            validate_pair(device, peer, identities, product_peer=mode != "pair")
        name = {"tdoa": "tdoa_direction_dashboard", "pair": "nfc_board_pair_test",
                "peer": "nfc_peer_dashboard", "speed": "nfc_speed_test",
                "motion": "quadruped_motion_studio"}[mode]
        module = self._module = load_tool(name)
        adb = str(self.adb_path)
        transport = int(device.transport_id)
        try:
            if mode == "tdoa":
                backend = module.DirectionMonitor(adb, transport, 16000)
                self._cleanup = backend.stop
                self._snapshot = backend.snapshot
                handler = type("ProductionDirectionHandler", (module.Handler,), {"monitor": backend})
                backend.start()
            elif mode == "motion":
                backend = module.MotionStudio(
                    module.ServoProtocol(module.AdbPersistentShell(adb, transport)),
                    module.ProjectStore(project), allow_power_override=False)
                self._cleanup = backend.shutdown
                self._snapshot = backend.snapshot
                handler = module.handler_for(backend)
                backend.start()  # locked; UI unlock retains VBAT and watchdog lease gates
            elif mode == "pair":
                selected = {transport, int(peer.transport_id)}
                parse = module.parse_adb_devices
                module.parse_adb_devices = lambda output: [
                    item for item in parse(output) if item["transport_id"] in selected]
                module.DEFAULT_READER_ID, module.DEFAULT_TARGET_ID = identities
                backend = module.PairController(adb)
                # Fail closed if either selected transport was unplugged/reassigned.
                discover = module.discover_devices
                def discover_bound(adb_arg):
                    found = discover(adb_arg)
                    actual = {item.transport_id: item.chip_id for item in found}
                    if actual != {transport: identities[0], int(peer.transport_id): identities[1]}:
                        raise OSError("设备连接/ChipID 已变化，请停止并重新选择设备")
                    return found
                module.discover_devices = discover_bound
                self._cleanup = backend.shutdown
                self._snapshot = backend.snapshot
                result = backend.refresh()
                if not result.get("ok"):
                    raise RuntimeError(result.get("error") or "双板未就绪")
                handler = module.make_handler(backend)
            elif mode == "peer":
                module.PEER_READER_ID, module.PEER_TARGET_ID = identities
                module.KNOWN_BOARDS = {identities[0]: ("Reader", "green", "Reader"),
                                       identities[1]: ("Target", "blue", "Target")}
                module.FIXED_ROLES = {identities[0]: "reader", identities[1]: "target"}
                selected = {transport, int(peer.transport_id)}
                discover = module.discover_devices
                module.discover_devices = lambda *a, **kw: [
                    d for d in discover(*a, **kw) if d.transport_id in selected]
                store = module.StateStore()
                card = module.CardTestController(adb, store, 1000)
                peer_test = module.PeerTestController(adb, store, card)
                poller = module.Poller(adb, .25, store,
                    pause_provider=lambda: card.is_active() or peer_test.is_setup_active())
                def cleanup():
                    poller.stop_event.set()
                    peer_test.wait_setup()
                    if not card.stop(wait_seconds=10.5):
                        raise RuntimeError("NFC 扫描仍在安全收尾，不能启动其他工作台")
                    poller.join(timeout=3)
                    if poller.is_alive():
                        raise RuntimeError("NFC 轮询尚未退出")
                self._cleanup = cleanup
                self._snapshot = store.get
                handler = module.make_handler(store, card, peer_test)
                poller.start()
            else:
                # Isolated module instance: source CLI defaults remain unchanged.
                module.READER_ID, module.CURRENT_TARGET_ID = identities
                selected = {transport, int(peer.transport_id)}
                discover = module.discover_transports
                module.discover_transports = lambda adb_arg: [
                    d for d in discover(adb_arg) if d["transport_id"] in selected]
                backend = module.TestController(adb, identities[0], identities[1],
                                                target_transport=int(peer.transport_id))
                self._cleanup = backend.stop
                self._snapshot = backend.snapshot
                handler = type("ProductionSpeedHandler", (module.Handler,), {"controller": backend})
            self._server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
            self._server.daemon_threads = True
            self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
            self._thread.start()
            self.mode = mode
            self.url = f"http://127.0.0.1:{self._server.server_address[1]}/"
            return self.url
        except Exception:
            self.stop()
            raise

    def snapshot(self):
        return self._snapshot() if self.url else {}

    def stop(self):
        if self._server is not None:
            self._server.shutdown()
            self._server.server_close()
            if self._thread is not None:
                self._thread.join(timeout=2)
            self._server = self._thread = None
        # Keep cleanup on failure so the next attempt cannot bypass it.
        if self._cleanup is not None:
            self._cleanup()
            self._cleanup = None
        self.url = self.mode = None
        self._snapshot = lambda: {}
        if self._module is not None:
            sys.modules.pop(self._module.__name__, None)
            self._module = None


def make_smoke_report(chip_id, device, results, note, mode, snapshot):
    """Explicit operator verdicts; never infer PASS from a cached readout."""
    if not chip_id or len(chip_id) != 16:
        raise ValueError("请先启动工作台并读取实际 ChipID")
    checked = {item: results.get(item, "未测") for item in SMOKE_ITEMS}
    if any(value not in RESULTS for value in checked.values()):
        raise ValueError("无效的测试结果")
    overall = ("失败" if "失败" in checked.values() else
               "未完成" if "未测" in checked.values() else "人工验收完成")
    # Whitelist hardware fields only: no raw ADB/cloud logs, keys or passwords.
    observations = {key: snapshot[key] for key in
        ("running", "stale", "power_age", "board", "power", "touch", "touches",
         "mpu", "nfc", "tdoa", "touch_transition_counts", "success_count",
         "attempts", "last_uid", "latest_ms", "count") if key in snapshot}
    return {"schema": "lifelike-smoke/1", "time": datetime.now(timezone.utc).isoformat(),
            "chip_id": chip_id.lower(), "transport_id": device.transport_id,
            "usb": device.usb, "backend": mode, "overall": overall,
            "results": checked, "operator_note": note,
            "observations": observations,
            "notice": "状态读数不代表实体功能通过；通过项均为本次人工确认。"}


def export_smoke_report(path: Path, report):
    # Exclusive create prevents silently overwriting a previous device's report.
    with path.open("x", encoding="utf-8") as stream:
        json.dump(report, stream, ensure_ascii=False, indent=2)
        stream.write("\n")
