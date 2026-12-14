#!/usr/bin/env python3
"""Load the Cube diagnostic to RAM, collect sanitized fields, then hard-reset.

Does not write flash/NVS. The PPP probe temporarily takes over UART1 and uses
the existing context 1, without modifying APN or modem firmware.
"""
import argparse
import datetime
import hashlib
import json
import os
from pathlib import Path
import select
import subprocess
import sys
import time

root = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(root / "firmware/xiaozhi"))
from configure_wifi import Console, comports, MAC


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("name", help="Unique private evidence name")
    args = parser.parse_args()
    if not args.name.replace("-", "").isalnum():
        raise SystemExit("Simple evidence name required")
    ports = [p.device for p in comports() if p.vid == 0x303A and p.pid == 0x1001
             and (p.serial_number or "").lower() == MAC]
    if len(ports) != 1:
        raise SystemExit("Exact Cube not uniquely identified")
    console = Console(ports[0])
    try:
        before = console.status()
        if before.get("link", {}).get("paired") is not True:
            raise SystemExit("Original pairing not confirmed")
    finally:
        console.close()
    image = root / ".impo-devices/xiaozhi/cellular-probe-build/cube-cellular-probe.bin"
    sources = list(Path(__file__).resolve().parent.rglob("*.c"))
    sources += [Path(__file__).resolve().parent / "sdkconfig.defaults",
                Path(__file__).resolve().parent / "main/CMakeLists.txt"]
    if not image.is_file() or image.stat().st_mtime < max(p.stat().st_mtime for p in sources):
        raise SystemExit("Diagnostic binary missing or older than source; build must succeed first")
    config = (image.parent / "sdkconfig").read_text()
    for required in ("CONFIG_APP_BUILD_TYPE_RAM=y", "CONFIG_APP_BUILD_TYPE_PURE_RAM_APP=y"):
        if required not in config.splitlines():
            raise SystemExit("RAM-only build gate failed")
    os.umask(0o077)
    path = root / ".impo-devices/xiaozhi/evidence" / (args.name + ".jsonl")
    command = [sys.executable, "-m", "esptool", "--chip", "esp32s3", "--port", ports[0], "--no-stub"]
    with path.open("x") as out:
        def log(kind, value):
            obj = {"at": datetime.datetime.now(datetime.timezone.utc).isoformat(), "kind": kind, "value": value}
            text = json.dumps(obj, ensure_ascii=False)
            out.write(text + "\n"); out.flush(); print(text, flush=True)
        log("intent", {"operation": "load-ram", "flash_write": False,
                       "image_sha256": hashlib.sha256(image.read_bytes()).hexdigest()})
        try:
            result = subprocess.run(command + ["--after", "no-reset", "load-ram", str(image)], capture_output=True, text=True, timeout=30)
            log("load_ram", {"exit": result.returncode, "summary": result.stdout[-200:], "error": result.stderr[-500:]})
            if result.returncode:
                raise RuntimeError("RAM load failed")
            console = Console(ports[0])
            pending = b""; end = time.monotonic() + 90; finished = False
            try:
                while time.monotonic() < end and not finished:
                    if not select.select([console.fd], [], [], .3)[0]:
                        continue
                    data = os.read(console.fd, 8192)
                    if not data:
                        raise RuntimeError("USB disconnected")
                    pending += data
                    while b"\n" in pending:
                        line, pending = pending.split(b"\n", 1)
                        pos = line.find(b"@cell ")
                        if pos >= 0:
                            try:
                                value = json.loads(line[pos + 6:])
                            except ValueError:
                                continue
                            log("probe", value)
                            if value.get("finished"):
                                finished = True
                        elif b"Guru Meditation" in line or b"assert failed" in line:
                            log("error", "RAM diagnostic exception")
                        elif b"esp-x509-crt-bundle:" in line:
                            log("certificate_diagnostic", line.decode(errors="replace")[:400])
                    if len(pending) > 16384:
                        pending = b""
                log("result", {"finished": finished})
            finally:
                console.close()
        finally:
            # RAM boot can leave the ROM download strap latched across an
            # esp_restart(). A hardware reset is required to boot flash again.
            result = subprocess.run(command + ["--after", "hard-reset", "read-mac"], capture_output=True, text=True, timeout=30)
            log("return_to_flash", {"reset_exit": result.returncode})
            if result.returncode:
                raise RuntimeError("Hardware reset failed; original flash is unchanged")


if __name__ == "__main__":
    main()
