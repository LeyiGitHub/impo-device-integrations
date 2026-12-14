#!/usr/bin/env python3
"""Read and verify the exact Watcher before migration; never writes flash/eFuses."""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import struct
import time


EXPECTED_MAC = "8c:bf:ea:8f:3a:2c"
FLASH_SIZE = 32 * 1024 * 1024


def save_json(path, data):
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n")
    tmp.chmod(0o600)
    tmp.replace(path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sdk", type=Path, required=True)
    parser.add_argument("--port", required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--baud", type=int, default=115200, choices=[115200, 230400, 460800])
    parser.add_argument("--resume", action="store_true", help="Revalidate an existing partial image against this device")
    args = parser.parse_args()
    os.umask(0o077)
    out = args.output.resolve()
    out.mkdir(parents=True, mode=0o700, exist_ok=True)
    if (out / "full-flash.bin").exists() or ((out / "full-flash.partial").exists() and not args.resume):
        raise SystemExit("Refusing to overwrite a previous backup")
    if shutil.disk_usage(out).free < FLASH_SIZE * 4:
        raise SystemExit("Insufficient backup disk space")

    wrapper = args.sdk / "esp32/tools/impo/paced_esptool.py"
    spec = importlib.util.spec_from_file_location("watcher_paced_esptool", wrapper)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    import esptool
    from esptool import cmds

    manifest = {"complete": False, "verified": False, "mac": EXPECTED_MAC,
                "port": args.port, "flash_bytes": FLASH_SIZE, "baud": args.baud,
                "esptool_version": esptool.__version__, "chunks": [],
                "started_at_unix": time.time(), "operation": "read_only_flash_backup"}
    mp = out / "backup-manifest.json"
    save_json(mp, manifest)
    esp = None
    try:
        esp = esptool.detect_chip(args.port, baud=115200, connect_attempts=2)
        actual_mac = ":".join(f"{x:02x}" for x in esp.read_mac())
        if actual_mac != EXPECTED_MAC or esp.CHIP_NAME != "ESP32-S3":
            raise RuntimeError(f"Unexpected hardware: {esp.CHIP_NAME} {actual_mac}")
        security = esp.get_security_info()
        manifest.update(chip=esp.get_chip_description(), security_info=security)
        if security["parsed_flags"]["SECURE_BOOT_EN"] or security["parsed_flags"]["SECURE_DOWNLOAD_ENABLE"]:
            raise RuntimeError("Unexpected security configuration; stop migration")
        if bin(security["flash_crypt_cnt"]).count("1") % 2:
            raise RuntimeError("Encrypted flash; stop migration")
        esp = esp.run_stub()
        flash_id = esp.flash_id()
        if (flash_id >> 16) & 0xff != 0x19:
            raise RuntimeError(f"Unexpected flash capacity code: {flash_id:#x}")
        manifest["flash_id"] = hex(flash_id)
        if args.baud != 115200:
            esp.change_baud(args.baud)

        prefix = cmds.read_flash(esp, 0, 0x10000, no_progress=True)
        (out / "boot-prefix-64k.bin").write_bytes(prefix)
        entries = []
        for offset in (0x8000, 0x10000):
            if offset + 4096 > len(prefix):
                continue
            for pos in range(offset, offset + 4096, 32):
                row = prefix[pos:pos + 32]
                if len(row) != 32 or row[:2] != b"\xaa\x50":
                    break
                _, typ, subtype, address, size, raw_name, flags = struct.unpack("<HBBII16sI", row)
                name = raw_name.split(b"\0", 1)[0].decode("ascii", "replace")
                if address + size > FLASH_SIZE:
                    raise RuntimeError("Partition extends beyond physical flash")
                entries.append(dict(name=name, type=typ, subtype=subtype,
                                    offset=address, size=size, flags=flags))
            if entries:
                manifest["original_partition_table_offset"] = offset
                break
        if not entries:
            raise RuntimeError("Original partition table was not recognized")
        manifest["partitions"] = entries
        # Save all small data partitions early; do not display their contents.
        for part in entries:
            if part["type"] == 1 and part["size"] <= 512 * 1024:
                blob = cmds.read_flash(esp, part["offset"], part["size"], no_progress=True)
                safe_name = "".join(c if c.isalnum() or c in "_-" else "_" for c in part["name"])
                file_name = f"original-{safe_name}-{part['offset']:x}.bin"
                (out / file_name).write_bytes(blob)
                part.update(backup_file=file_name, sha256=hashlib.sha256(blob).hexdigest())
        save_json(mp, manifest)
        print("Hardware/security checked; original small data partitions saved.", flush=True)

        md5 = hashlib.md5()
        sha256 = hashlib.sha256()
        block = 256 * 1024
        erased = b"\xff" * block
        erased_md5 = hashlib.md5(erased).hexdigest()
        partial = out / "full-flash.partial"
        existing_size = partial.stat().st_size if partial.exists() else 0
        with partial.open("r+b" if partial.exists() else "xb") as f:
            for address in range(0, FLASH_SIZE, block):
                size = min(block, FLASH_SIZE - address)
                remote_md5 = esp.flash_md5sum(address, size)
                if isinstance(remote_md5, bytes):
                    remote_md5 = remote_md5.decode("ascii")
                remote_md5 = remote_md5.lower()
                blob = None
                source = "serial_read"
                if address + size <= existing_size:
                    f.seek(address)
                    candidate = f.read(size)
                    if hashlib.md5(candidate).hexdigest() == remote_md5:
                        blob = candidate
                        source = "existing_bytes_revalidated_against_device"
                if blob is None and size == block and remote_md5 == erased_md5:
                    blob = erased
                    source = "erased_bytes_verified_by_device_md5"
                if blob is None:
                    blob = cmds.read_flash(esp, address, size, no_progress=True)
                if len(blob) != size or hashlib.md5(blob).hexdigest() != remote_md5:
                    raise RuntimeError("Short flash read")
                f.seek(address)
                f.write(blob)
                f.flush()
                os.fsync(f.fileno())
                md5.update(blob)
                sha256.update(blob)
                manifest["chunks"].append({"offset": address, "bytes": len(blob),
                                           "sha256": hashlib.sha256(blob).hexdigest(),
                                           "device_md5": remote_md5, "source": source})
                manifest["read_bytes"] = address + len(blob)
                save_json(mp, manifest)
                if (address + len(blob)) % (1024 * 1024) == 0 or source == "serial_read":
                    print(f"BACKUP {address + len(blob)}/{FLASH_SIZE} ({100 * (address + len(blob)) // FLASH_SIZE}%) {source}", flush=True)
            f.truncate(FLASH_SIZE)
        # Each serial read checks the stub's per-read MD5. Erased blocks and
        # previous partial bytes are independently checked against device MD5.
        # Also verify
        # the complete file against an independent device-side flash digest.
        device_md5 = esp.flash_md5sum(0, FLASH_SIZE).lower()
        if isinstance(device_md5, bytes):
            device_md5 = device_md5.decode("ascii")
        if device_md5 != md5.hexdigest():
            raise RuntimeError("Independent full flash MD5 mismatch")
        whole = (out / "full-flash.partial").read_bytes()
        for part in entries:
            if "backup_file" in part:
                small = (out / part["backup_file"]).read_bytes()
                if whole[part["offset"]:part["offset"] + part["size"]] != small:
                    raise RuntimeError("Small partition does not match full backup")
        (out / "full-flash.partial").replace(out / "full-flash.bin")
        manifest.update(complete=True, verified=True, md5=md5.hexdigest(),
                        device_md5=device_md5, sha256=sha256.hexdigest(),
                        completed_at_unix=time.time(),
                        verification="128 device-MD5-verified blocks + independent device full MD5 + data partition equality")
        save_json(mp, manifest)
        print("BACKUP VERIFIED", manifest["sha256"], flush=True)
    except BaseException as exc:
        manifest["error"] = f"{type(exc).__name__}: {exc}"
        save_json(mp, manifest)
        raise
    finally:
        if esp is not None:
            try:
                esp.hard_reset()
            except Exception as exc:
                manifest["reset_error"] = f"{type(exc).__name__}: {exc}"
                save_json(mp, manifest)
                print("Device reset unavailable; backup verification status is unchanged", flush=True)
            finally:
                esp._port.close()


if __name__ == "__main__":
    main()
