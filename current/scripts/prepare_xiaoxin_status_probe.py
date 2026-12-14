#!/usr/bin/env python3
"""Prepare an OFFLINE A02 read-only formatter candidate. Never opens USB.

Input/output contain device-specific NOR data: keep them private. This tool
does not produce a flashing package or assert that appended code is executable
under the hardware MPU. Exact source application is pinned to the verified A02
endpoint-only image; new firmware versions require independent ABI analysis.
"""
import argparse
import hashlib
import json
from pathlib import Path
import struct
import subprocess
import sys
import zlib

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from impo_devices.xiaoxin_firmware import parse_table, word_checksum

APP_SHA = "0a3a2858ecbe921b8c270cdc5f1b6ffa34fbd5b07420405cfa43f77294577463"


def private_write(path, data):
    with path.open("xb") as target:
        path.chmod(0o600)
        target.write(data)


def prepare(source, expected_sha, out, compiler):
    source, out, compiler = Path(source), Path(out), Path(compiler)
    data = source.read_bytes()
    sha = lambda b: hashlib.sha256(b).hexdigest()
    if len(data) != 0x800000 or sha(data) != expected_sha:
        raise ValueError("source_readback_hash_or_size_mismatch")
    rows = parse_table(data, 0x16000)
    app = next(p for p in rows if p.name == "customer_app")
    if (app.start, app.address, app.size) != (0x512000, 0x80512000, 0x1c2000):
        raise ValueError("unsupported_application_layout")
    image = data[app.start:app.start + app.image_size]
    if sha(image) != APP_SHA:
        raise ValueError("unsupported_A02_application")
    size, checksum = struct.unpack_from("<II", image)
    table = bytearray(data[0x16000:0x17000])
    if (size + 8 != len(image) or word_checksum(image[8:]) != checksum
            or zlib.crc32(table[:2184]) != struct.unpack_from("<I", table, 2184)[0]):
        raise ValueError("source_checksum_mismatch")
    signatures = {0x42e4: "004870474004427e", 0xf7b8: "0d435780",
                  0xf732: "2049204b024628469847"}
    for offset, value in signatures.items():
        expected = bytes.fromhex(value)
        if image[offset:offset + len(expected)] != expected:
            raise ValueError("A02_call_site_ABI_mismatch")
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    offset = (len(image) + 15) & ~15
    address = app.address + offset
    link = out / "probe.ld"
    private_write(link, ("SECTIONS { . = 0x%x; .text : { KEEP(*(.text.entry)) *(.text*) *(.rodata*) } "
                        "/DISCARD/ : { *(.comment*) *(.ARM.attributes*) *(.ARM.exidx*) } }" % address).encode())
    elf, blob = out / "probe.elf", out / "probe.bin"
    root = Path(__file__).resolve().parents[1]
    subprocess.run([str(compiler), "-mcpu=cortex-r5", "-mthumb", "-mfloat-abi=soft", "-Os",
        "-ffreestanding", "-fno-builtin", "-fno-pic", "-fno-stack-protector", "-fno-unwind-tables",
        "-fno-asynchronous-unwind-tables", "-nostdlib", "-Wl,--build-id=none", "-Wl,--gc-sections",
        "-Wl,-e,xiaoxin_status_format", "-T", str(link),
        str(root / "firmware/xiaoxin/a02_status_shim.c"), "-o", str(elf)], check=True)
    prefix = str(compiler).removesuffix("gcc")
    if subprocess.check_output([prefix + "nm", "-u", str(elf)]).strip():
        raise ValueError("unresolved_runtime_dependencies")
    subprocess.run([prefix + "objcopy", "-O", "binary", str(elf), str(blob)], check=True)
    for p in (elf, blob):
        p.chmod(0o600)
    code = blob.read_bytes()
    if not 0 < len(code) <= 1024 or offset + len(code) > app.size:
        raise ValueError("invalid_probe_size")
    extended = bytearray(image.ljust(offset, b"\0") + code)
    extended.extend(b"\0" * (-len(extended) % 4))
    struct.pack_into("<I", extended, 0xf7b8, address | 1)
    struct.pack_into("<II", extended, 0, len(extended) - 8, word_checksum(extended[8:]))
    permitted = set(range(8)) | set(range(0xf7b8, 0xf7bc))
    if any(a != b and i not in permitted for i, (a, b) in enumerate(zip(image, extended))):
        raise ValueError("unexpected_original_code_change")
    struct.pack_into("<I", table, app.entry_offset - 0x16000 + 60, len(extended))
    struct.pack_into("<I", table, 2184, zlib.crc32(table[:2184]))
    candidate = bytearray(data)
    candidate[app.start:app.start + len(extended)] = extended
    candidate[0x16000:0x17000] = table
    private_write(out / "candidate-main.bin", candidate)
    private_write(out / "application.bin", extended)
    private_write(out / "partition.bin", table)
    receipt = {"source_sha256": expected_sha, "source_application_sha256": APP_SHA,
        "candidate_sha256": sha(candidate), "probe_sha256": sha(code), "probe_bytes": len(code),
        "probe_address": address, "formatter_literal_offset": 0xf7b8,
        "original_application_changed_offsets": sorted(i for i, (a, b) in enumerate(zip(image, extended)) if a != b),
        "word_checksum_matches": True, "partition_crc_matches": True,
        "other_partitions_modified": False, "hardware_modified": False,
        "flash_package_created": False, "hardware_MPU_execute_verified": False,
        "all_audio_idle_covered": False, "ready_to_flash": False}
    private_write(out / "receipt.json", (json.dumps(receipt, indent=2) + "\n").encode())
    return receipt


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source")
    parser.add_argument("--sha256", required=True)
    parser.add_argument("--out", required=True)
    parser.add_argument("--compiler", required=True)
    args = parser.parse_args()
    print(json.dumps(prepare(args.source, args.sha256, args.out, args.compiler), indent=2))
