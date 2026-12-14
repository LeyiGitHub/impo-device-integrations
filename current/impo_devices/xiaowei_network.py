"""Authenticated, device-initiated mailbox for this Xiaowei box's wake control.

The existing TLS broker authenticates the device. Only status/start/stop are
available; a dispatched command is never queued again after a lost response.
"""
from __future__ import annotations

import json
from pathlib import Path
import re
import threading
import time
import uuid

from .authorize import save_private
from .core import DeviceError

EXTENSION = "xiaowei-network/0.9.0"
PATH = "/v1/device/control"
STATUS = re.compile(r"xiaowei connected=([01]) active=([01]) uploading=([01]) "
                    r"aec_available=([01]) status=(-?\d+) rx_overflow=(\d+) "
                    r"tx_failures=(\d+) rejected_audio=(\d+)(?: warm_enabled=[01] warm_ready=[01])?\s*")
FIELDS = ("connected", "active", "uploading", "aec_available", "status",
          "rx_overflow", "tx_failures", "rejected_audio")


class NetworkWakeup:
    def __init__(self, chip, directory):
        self.chip, self.directory = chip, Path(directory)
        self.condition = threading.Condition(threading.RLock())
        self.boot = None
        self.retired = set()
        self.seq = -1
        self.last_seen = 0
        self.state = None
        self.pending = None
        self.closed = False

    def exchange(self, value):
        if (not isinstance(value, dict) or value.get("protocol") != 1
                or type(value.get("protocol")) is not int or value.get("extension") != EXTENSION
                or value.get("chip") != self.chip
                or not isinstance(value.get("boot"), str)
                or not re.fullmatch(r"[0-9a-f]{32}", value["boot"])
                or type(value.get("seq")) is not int or not 0 <= value["seq"] <= 0xffffffff
                or type(value.get("tick")) is not int or not 0 <= value["tick"] <= 0xffffffff
                or not isinstance(value.get("status"), str) or len(value["status"]) > 384):
            raise ValueError("Invalid network wake identity")
        status = STATUS.fullmatch(value["status"])
        if not status:
            raise ValueError("Invalid device status")
        response = value.get("response")
        if response is not None and (not isinstance(response, dict)
                or not isinstance(response.get("id"), str) or len(response["id"]) > 96
                or type(response.get("ok")) is not bool or type(response.get("changed")) is not bool
                or response.get("error", "") not in {"", "busy", "rejected", "expired", "duplicate", "invalid_command"}):
            raise ValueError("Invalid network wake response")
        with self.condition:
            if self.closed or value["boot"] in self.retired:
                raise ValueError("Retired device boot")
            if self.boot == value["boot"] and value["seq"] <= self.seq:
                raise ValueError("Stale network wake heartbeat")
            if self.boot != value["boot"]:
                if self.boot:
                    self.retired.add(self.boot)
                if len(self.retired) > 128:
                    raise ValueError("Restart service before accepting more device boots")
                if self.pending:
                    self.pending["error"] = "network_boot_changed"
                self.boot, self.seq = value["boot"], -1
            self.seq = value["seq"]
            self.last_seen = time.monotonic()
            self.state = dict(zip(FIELDS, map(int, status.groups())))
            p = self.pending
            if response is not None and p and response["id"] == p["id"] and p["sent"]:
                p["response"] = response
            result = {"protocol": 1, "boot": self.boot, "seq": self.seq}
            if response is not None:
                result["ack_id"] = response["id"]
            if p and not p["sent"] and "error" not in p and time.monotonic() < p["deadline"]:
                p["sent"] = True  # consume before writing the HTTP response
                result["command"] = {"id": p["id"], "op": p["action"], "boot": self.boot,
                                     "issued_tick": value["tick"], "ttl_ms": 2000}
            self.condition.notify_all()
            save_private(self.directory / "network-wakeup-status.json", self.snapshot())
            return result

    def snapshot(self):
        with self.condition:
            online = not self.closed and self.state is not None and time.monotonic() - self.last_seen <= 5
            return {"physical_device_id": self.chip, "physical_online": online,
                    "device_state": dict(self.state) if online else None,
                    "boot": self.boot, "source": "identified_device_https",
                    "transport": "https_outbound", "extension": EXTENSION,
                    "observed_at": time.time(), "audible_effect_verified": False}

    def run(self, action):
        if action not in {"status", "start", "stop"}:
            raise DeviceError("unsupported_wakeup_action", "Unsupported network control")
        with self.condition:
            before = self.snapshot()
            if not before["physical_online"]:
                raise DeviceError("network_device_offline", "No recent authenticated device heartbeat")
            if action == "status":
                return before
            needed = not self.state["active"] if action == "start" else self.state["active"] or self.state["connected"]
            if not needed:
                return dict(before, control_changed=False)
            if self.pending:
                raise DeviceError("network_control_busy", "Another network control is pending")
            p = self.pending = {"id": uuid.uuid4().hex, "action": action,
                                "deadline": time.monotonic() + 7, "sent": False}
            try:
                while "response" not in p and "error" not in p and not self.closed:
                    remaining = p["deadline"] - time.monotonic()
                    if remaining <= 0:
                        raise DeviceError("network_result_unknown" if p["sent"] else "network_not_dispatched",
                                          "Network control expired; do not replay")
                    self.condition.wait(min(remaining, .5))
                if self.closed or "error" in p:
                    raise DeviceError(p.get("error", "network_result_unknown"), "Network control result unknown")
                response = p["response"]
                if not response["ok"]:
                    raise DeviceError("network_control_" + response.get("error", "rejected"), "Device rejected control")
                after = self.snapshot()
                if not after["physical_online"]:
                    raise DeviceError("network_result_unknown", "Device status expired")
                if action == "stop" and (self.state["active"] or self.state["connected"]):
                    raise DeviceError("network_stop_unconfirmed", "Stop not confirmed")
                if action == "start" and not self.state["active"]:
                    raise DeviceError("network_start_unconfirmed", "Start not confirmed")
                return dict(after, control_changed=response["changed"], network_request_id=p["id"])
            finally:
                self.pending = None

    def close(self):
        with self.condition:
            self.closed = True
            self.condition.notify_all()


def control_handler(base, wakeup, device_id, device_auth):
    import hmac

    class Handler(base):
        def do_POST(self):
            if self.path != PATH:
                return super().do_POST()
            self.connection.settimeout(5)
            ids, auth = self.headers.get_all("Device-Id", []), self.headers.get_all("Authorization", [])
            if (ids != [device_id] or len(auth) != 1 or not auth[0].startswith("Bearer ")
                    or not auth[0][7:].isascii() or not hmac.compare_digest(auth[0][7:], device_auth)):
                return self.send_json(403, {"error": "device_not_authorized"})
            lengths = self.headers.get_all("Content-Length", [])
            if (self.headers.get_all("Transfer-Encoding", []) or len(lengths) != 1
                    or not re.fullmatch(r"[0-9]{1,4}", lengths[0]) or not 0 < int(lengths[0]) <= 2048):
                return self.send_json(400, {"error": "invalid_framing"})
            try:
                raw = self.rfile.read(int(lengths[0]))
                if len(raw) != int(lengths[0]):
                    raise ValueError("Incomplete body")
                def unique(pairs):
                    value = {}
                    for key, item in pairs:
                        if key in value:
                            raise ValueError("Duplicate field")
                        value[key] = item
                    return value
                result = wakeup.exchange(json.loads(raw, object_pairs_hook=unique))
            except (ValueError, OSError, TimeoutError):
                return self.send_json(400, {"error": "invalid_exchange"})
            return self.send_json(200, result)

    return Handler
