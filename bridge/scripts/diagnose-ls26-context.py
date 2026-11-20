#!/usr/bin/env python3
"""Bounded read-only context comparison; no ADB restart, shell or USB reset."""
import hashlib
import json
import os
from pathlib import Path
import platform
import plistlib
import socket
import subprocess
import sys

root = Path(__file__).resolve().parents[1]
config = root / "impo-devices.local.json"
device = next(x for x in json.loads(config.read_text())["devices"] if x["id"] == "arcs-mini")
serial = device["service"]["usb_serial"]
out = {"check_kind": "read_only_execution_context", "system": platform.system(), "machine": platform.machine(),
       "uid": os.getuid(), "python": sys.executable, "config_sha256": hashlib.sha256(config.read_bytes()).hexdigest(),
       "environment_flags_present": [k for k in ["ADB_LIBUSB", "ADB_SERVER_SOCKET", "ANDROID_ADB_SERVER_PORT", "ADB_SERVER_PORT",
                                                   "ANDROID_SERIAL", "APP_SANDBOX_CONTAINER_ID"] if k in os.environ]}
for name, command in [("usb_registry", ["/usr/sbin/ioreg", "-r", "-c", "IOUSBHostDevice", "-l", "-a"]),
                      ("adb_list", [device["service"]["adb_path"], "devices", "-l"])]:
    try:
        r = subprocess.run(command, capture_output=True, timeout=4)
        row = {"exit_code": r.returncode, "stdout_bytes": len(r.stdout), "stderr_bytes": len(r.stderr)}
        if name == "adb_list":
            row["target_states"] = [l.split()[1] for l in r.stdout.decode(errors="replace").splitlines()
                                     if len(l.split()) >= 2 and l.split()[0] == serial]
        else:
            entries = plistlib.loads(r.stdout) if r.stdout.strip() else []
            def matched(x):
                if isinstance(x, dict):
                    return (x.get("USB Serial Number", "").casefold() == serial.casefold() and x.get("idVendor") == 0x0483
                            and x.get("idProduct") == 0x0adb) or any(matched(v) for v in x.values())
                return any(matched(v) for v in x) if isinstance(x, list) else False
            row["exact_target_enumerated"] = matched(entries)
        out[name] = row
    except Exception as error:
        out[name] = {"error_type": type(error).__name__}
try:
    with socket.create_connection(("127.0.0.1", 5037), timeout=2):
        out["default_adb_socket"] = "reachable"
except OSError as error:
    out["default_adb_socket"] = type(error).__name__
print(json.dumps(out, indent=2))
