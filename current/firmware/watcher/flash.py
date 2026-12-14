#!/usr/bin/env python3
"""Historical 0.1.0 initial migration; not for the already paired Watcher."""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import time


EXPECTED_MAC = "8c:bf:ea:8f:3a:2c"


def main():
    raise SystemExit("Historical initial-migration script is disabled. The paired 0.1.1 device must use application-only upgrade.py; see README.md.")


def historical_main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", required=True)
    parser.add_argument("--backup", type=Path, required=True)
    parser.add_argument("--sdk", type=Path, required=True)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    os.umask(0o077)
    args.evidence.mkdir(mode=0o700, parents=True, exist_ok=True)
    report_path = args.evidence / "flash-report.json"
    if report_path.exists():
        raise SystemExit("Flash evidence already exists; review it before another write")
    backup = json.loads((args.backup / "backup-manifest.json").read_text())
    original = (args.backup / "full-flash.bin").read_bytes()
    if not (backup.get("complete") and backup.get("verified") and backup.get("mac") == EXPECTED_MAC):
        raise SystemExit("Backup is not verified for the expected device")
    if len(original) != 32 * 1024 * 1024 or hashlib.sha256(original).hexdigest() != backup["sha256"]:
        raise SystemExit("Full backup file checksum/length mismatch")
    if hashlib.md5(original).hexdigest() != backup["device_md5"]:
        raise SystemExit("Backup does not match its device digest")
    check = Path(__file__).with_name("verify_build.py")
    subprocess.run([sys.executable, str(check), str(args.build)], check=True)
    gate = json.loads((args.build / "watcher-build-gate.json").read_text())
    root = Path(__file__).resolve().parents[2]
    state = root / ".impo-devices/watcher"
    manifest_gate = json.loads((state / "manifest-gate.json").read_text())
    test_gate = json.loads((state / "host-tests-gate.json").read_text())
    if not manifest_gate.get("passed") or not test_gate.get("passed"):
        raise SystemExit("Manifest readback or SDK host tests are not verified")
    actual_manifest = json.loads((state / "manifest-readback.json").read_text())
    if actual_manifest.get("product") != gate["product_id"]:
        raise SystemExit("Manifest belongs to a different product")
    flasher = json.loads((args.build / "flasher_args.json").read_text())
    files = [(int(address, 0), (args.build / file).read_bytes())
             for address, file in flasher["flash_files"].items()]
    if {address for address, _ in files} != {0, 0x10000, 0x1d000, 0x20000}:
        raise SystemExit("Unexpected target flash offsets")
    if hashlib.sha256(dict(files)[0x20000]).hexdigest() != gate["sha256"]:
        raise SystemExit("Application is not the gated image")

    wrapper = args.sdk / "esp32/tools/impo/paced_esptool.py"
    spec = importlib.util.spec_from_file_location("watcher_paced_esptool", wrapper)
    paced = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(paced)
    import esptool
    from esptool import cmds

    report = {"mac": EXPECTED_MAC, "backup_sha256": backup["sha256"],
              "build_gate": gate, "started_at_unix": time.time(),
              "written": False, "verified": False, "files": []}

    def save():
        report_path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")

    save()
    esp = None
    try:
        esp = esptool.detect_chip(args.port, baud=115200, connect_attempts=2)
        actual_mac = ":".join(f"{x:02x}" for x in esp.read_mac())
        if actual_mac != EXPECTED_MAC or esp.CHIP_NAME != "ESP32-S3":
            raise RuntimeError("Connected hardware differs from the backed-up Watcher")
        security = esp.get_security_info()
        flags = security["parsed_flags"]
        if flags["SECURE_BOOT_EN"] or flags["SECURE_DOWNLOAD_ENABLE"] or bin(security["flash_crypt_cnt"]).count("1") % 2:
            raise RuntimeError("Device security state changed")
        report["security_info"] = security
        esp = esp.run_stub()
        if (esp.flash_id() >> 16) & 0xff != 0x19:
            raise RuntimeError("Physical flash is not 32 MB")
        # The original firmware can update NVS after its backup. Code and
        # assets must still match the backed-up device before migration.
        for address, size in [(0x20000, 0x3f0000), (0x800000, 0x800000)]:
            expected = hashlib.md5(original[address:address + size]).hexdigest()
            if esp.flash_md5sum(address, size).lower() != expected:
                raise RuntimeError("Original application/assets changed after backup")
        print("Verified backup, target build and physical hardware; starting migration", flush=True)
        # Only the new layout's setup and product-data sectors are cleared.
        # A full chip erase would unnecessarily destroy untouched regions.
        cmds.erase_region(esp, 0x11000, 0xc000)
        cmds.erase_region(esp, 0x820000, 0x2000)
        report["erased_regions"] = [[0x11000, 0xc000], [0x820000, 0x2000]]
        save()
        settings = flasher["flash_settings"]
        cmds.write_flash(esp, files, flash_freq=settings["flash_freq"],
                         flash_mode=settings["flash_mode"],
                         flash_size=settings["flash_size"], compress=True, no_progress=True)
        report["written"] = True
        save()
        for address, blob in files:
            expected = hashlib.md5(blob).hexdigest()
            got = esp.flash_md5sum(address, len(blob)).lower()
            if isinstance(got, bytes):
                got = got.decode("ascii")
            if got != expected:
                raise RuntimeError(f"Independent readback digest mismatch at {address:#x}")
            report["files"].append({"offset": address, "bytes": len(blob),
                                    "sha256": hashlib.sha256(blob).hexdigest(),
                                    "device_md5": got})
        part = dict(files)[0x10000]
        if esp.read_flash(0x10000, len(part)) != part:
            raise RuntimeError("Partition table byte readback mismatch")
        report["verified"] = True
        report["verification"] = "independent device MD5 for every image + partition table byte readback"
        save()
        print("FLASH VERIFIED; resetting and capturing startup", flush=True)
        esp.hard_reset()
        esp._port.timeout = .2
        raw = bytearray()
        deadline = time.monotonic() + 45
        with (args.evidence / "first-boot.log").open("wb") as log:
            while time.monotonic() < deadline:
                data = esp._port.read(8192)
                if data:
                    log.write(data)
                    log.flush()
                    raw.extend(data)
        text = raw.decode("utf-8", "replace")
        report["boot_bytes"] = len(raw)
        report["panic_seen"] = any(x in text for x in ["Guru Meditation", "panic'ed", "abort() was called", "Brownout detector"])
        report["startup_seen"] = "Impo Gadget starting" in text
        report["repeated_rom_boots"] = text.count("ESP-ROM:esp32s3") > 1
        report["finished_at_unix"] = time.time()
        save()
        print(text[-18000:])
        if report["panic_seen"] or report["repeated_rom_boots"] or not report["startup_seen"]:
            raise RuntimeError("Startup requires investigation; pairing is not yet ready")
    except BaseException as exc:
        report["error"] = f"{type(exc).__name__}: {exc}"
        save()
        raise
    finally:
        if esp is not None:
            esp._port.close()


if __name__ == "__main__":
    main()
