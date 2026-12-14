#!/usr/bin/env python3
"""Upgrade only the app of the paired Watcher; verify setup regions unchanged."""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import time


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    os.umask(0o077)
    root = Path(__file__).resolve().parents[2]
    private = root / ".impo-devices/watcher"
    sdk = private / "impo-gadget-sdk-current"
    build = sdk / "esp32/build-impo-sensecap-watcher"
    for name in ["backup-copy-gate.json", "host-tests-0.1.2-gate.json"]:
        gate = json.loads((private / name).read_text())
        if not (gate.get("verified") or gate.get("passed")):
            raise SystemExit("Required verification failed: " + name)
    paired = json.loads((private / "backups/paired-0.1.0-01/manifest.json").read_text())
    if not paired.get("verified") or paired["mac"] != "8c:bf:ea:8f:3a:2c":
        raise SystemExit("Paired configuration backup is not verified")
    subprocess.run([sys.executable, str(Path(__file__).with_name("verify_build.py")), str(build)], check=True)
    bg = json.loads((build / "watcher-build-gate.json").read_text())
    image = (build / "impo-gadget.bin").read_bytes()
    if hashlib.sha256(image).hexdigest() != bg["sha256"]:
        raise SystemExit("Application hash differs from build verification")
    if args.evidence.exists():
        raise SystemExit("Refusing to replace previous upgrade evidence")
    args.evidence.mkdir(parents=True, mode=0o700)
    previous_app = (private / "releases/watcher-0.1.1-01/impo-gadget.bin").read_bytes()
    if hashlib.sha256(previous_app).hexdigest() != "361ba238dce59a43a50ffde01efadf4a433211eb84c3e9018d6452f004670c86":
        raise SystemExit("Previous application recovery image changed")
    report = {"mac": "8c:bf:ea:8f:3a:2c", "firmware": "0.1.2", "app_sha256": bg["sha256"],
              "started_at_unix": time.time(), "written": False, "verified": False}
    rp = args.evidence / "upgrade-report.json"

    def save():
        rp.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")

    save()
    spec = importlib.util.spec_from_file_location("watcher_paced", sdk / "esp32/tools/impo/paced_esptool.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    import esptool
    from esptool import cmds
    esp = None
    try:
        esp = esptool.detect_chip(args.port, baud=115200, connect_attempts=2)
        mac = ":".join(f"{x:02x}" for x in esp.read_mac())
        if mac != report["mac"] or esp.CHIP_NAME != "ESP32-S3":
            raise RuntimeError("Unexpected physical device")
        sec = esp.get_security_info()
        if sec["parsed_flags"]["SECURE_BOOT_EN"] or sec["parsed_flags"]["SECURE_DOWNLOAD_ENABLE"] or bin(sec["flash_crypt_cnt"]).count("1") % 2:
            raise RuntimeError("Unexpected security state")
        esp = esp.run_stub()
        table = (build / "partition_table/partition-table.bin").read_bytes()
        if cmds.read_flash(esp, 0x10000, len(table), no_progress=True) != table:
            raise RuntimeError("Target partition layout differs from the device")
        if esp.flash_md5sum(0x20000, len(previous_app)).lower() != hashlib.md5(previous_app).hexdigest():
            raise RuntimeError("Current app differs from verified 0.1.1; preserve it before any write")
        (args.evidence / "pre-upgrade-app.bin").write_bytes(previous_app)
        report["previous_app_sha256"] = hashlib.sha256(previous_app).hexdigest()
        preserved = []
        for name, address, size in [("nvs", 0x11000, 0xc000), ("otadata", 0x1d000, 0x2000), ("product-data", 0x820000, 0x2000)]:
            data = cmds.read_flash(esp, address, size, no_progress=True)
            md5 = esp.flash_md5sum(address, size).lower()
            if hashlib.md5(data).hexdigest() != md5:
                raise RuntimeError("Setup snapshot mismatch")
            (args.evidence / ("pre-upgrade-" + name + ".bin")).write_bytes(data)
            preserved.append({"name": name, "offset": address, "bytes": size, "md5": md5})
        import struct
        ota = (args.evidence / "pre-upgrade-otadata.bin").read_bytes()
        entries = [struct.unpack_from("<I", ota, off)[0] for off in (0, 4096)
                   if struct.unpack_from("<I", ota, off)[0] not in (0, 0xffffffff)
                   and struct.unpack_from("<I", ota, off + 24)[0] not in (3, 4)]
        if entries and (max(entries) - 1) % 2 != 0:
            raise RuntimeError("Active OTA slot is not ota_0; do not write the wrong slot")
        report["preserved_regions"] = preserved
        save()
        print("Paired setup backed up; writing application only at 0x20000", flush=True)
        cmds.write_flash(esp, [(0x20000, image)], flash_freq="keep", flash_mode="keep",
                         flash_size="keep", compress=True, no_progress=True)
        report["written"] = True
        actual_md5 = esp.flash_md5sum(0x20000, len(image)).lower()
        if actual_md5 != hashlib.md5(image).hexdigest():
            raise RuntimeError("Independent application readback mismatch")
        report["device_app_md5"] = actual_md5
        for part in preserved:
            if esp.flash_md5sum(part["offset"], part["bytes"]).lower() != part["md5"]:
                raise RuntimeError("Setup region changed: " + part["name"])
        report["verified"] = True
        report["setup_regions_unchanged"] = True
        save()
        esp.hard_reset()
        esp._port.timeout = .2
        raw = bytearray()
        with (args.evidence / "boot.log").open("wb") as f:
            end = time.monotonic() + 60
            while time.monotonic() < end:
                data = esp._port.read(8192)
                if data:
                    f.write(data)
                    f.flush()
                    raw.extend(data)
        text = raw.decode("utf-8", "replace")
        report["panic_seen"] = any(s in text for s in ["Guru Meditation", "panic'ed", "abort() was called", "Brownout detector"])
        report["startup_seen"] = "Impo Gadget starting" in text
        report["repeated_rom_boots"] = text.count("ESP-ROM:esp32s3") > 1
        report["completed_at_unix"] = time.time()
        save()
        print(text[-22000:])
        if report["panic_seen"] or report["repeated_rom_boots"] or not report["startup_seen"]:
            raise RuntimeError("Upgraded startup requires investigation")
    except BaseException as exc:
        report["error"] = f"{type(exc).__name__}: {exc}"
        save()
        raise
    finally:
        if esp:
            esp._port.close()


if __name__ == "__main__":
    main()
