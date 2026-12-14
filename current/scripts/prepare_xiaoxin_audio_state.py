#!/usr/bin/env python3
"""Offline v1->v2 A02 telemetry candidate, with pinned call-site ABIs. No USB."""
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
from scripts.prepare_xiaoxin_status_probe import private_write

V1_APP_SHA = "7f073d4bb9f3daf076be43b2b4cf18e0bf674aeb9c881eaf639361067fa7f289"


def prepare(source, expected_sha, out, compiler):
    source, out, compiler = Path(source), Path(out), Path(compiler)
    data = source.read_bytes()
    sha = lambda b: hashlib.sha256(b).hexdigest()
    if len(data) != 0x800000 or sha(data) != expected_sha:
        raise ValueError("source_readback_mismatch")
    app = next(p for p in parse_table(data, 0x16000) if p.name == "customer_app")
    if (app.start, app.address, app.size) != (0x512000, 0x80512000, 0x1c2000):
        raise ValueError("unsupported_A02_layout")
    old = data[app.start:app.start + app.image_size]
    if sha(old) != V1_APP_SHA:
        raise ValueError("unsupported_source_v1_application")
    signatures = {0x7734: 0x8056df6d, 0x7774: 0x8056df6d, 0x7818: 0x8056de1d,
                  0x7858: 0x8056de69, 0xf7b8: 0x806323d1, 0x5bc64: 0x7e46139c}
    for offset, value in signatures.items():
        if struct.unpack_from("<I", old, offset)[0] != value:
            raise ValueError("audio_or_boot_ABI_mismatch")
    if struct.unpack_from("<II", old) != (len(old) - 8, word_checksum(old[8:])):
        raise ValueError("source_checksum_mismatch")
    table = bytearray(data[0x16000:0x17000])
    if zlib.crc32(table[:2184]) != struct.unpack_from("<I", table, 2184)[0]:
        raise ValueError("source_table_crc_mismatch")
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    offset = (len(old) + 15) & ~15
    address = app.address + offset
    link = out / "shim.ld"
    private_write(link, ("SECTIONS { . = 0x%x; .text : { KEEP(*(.text.entry)) KEEP(*(.text*)) *(.rodata*) } "
                        "/DISCARD/ : { *(.comment*) *(.ARM.attributes*) *(.ARM.exidx*) } }" % address).encode())
    elf, blob = out / "shim.elf", out / "shim.bin"
    root = Path(__file__).resolve().parents[1]
    subprocess.run([str(compiler), "-mcpu=cortex-r5", "-mthumb", "-mfloat-abi=soft", "-Os",
        "-ffreestanding", "-fno-builtin", "-fno-pic", "-fno-stack-protector", "-fno-unwind-tables",
        "-fno-asynchronous-unwind-tables", "-nostdlib", "-Wl,--build-id=none", "-Wl,--gc-sections",
        "-Wl,-e,xiaoxin_audio_status_format", "-T", str(link),
        str(root / "firmware/xiaoxin/a02_audio_state_shim.c"), "-o", str(elf)], check=True)
    prefix = str(compiler).removesuffix("gcc")
    if subprocess.check_output([prefix + "nm", "-u", str(elf)]).strip():
        raise ValueError("unresolved_runtime_dependency")
    symbols = {}
    for line in subprocess.check_output([prefix + "nm", "-n", str(elf)], text=True).splitlines():
        pieces = line.split()
        if len(pieces) == 3 and pieces[2].startswith("xiaoxin_"):
            symbols[pieces[2]] = int(pieces[0], 16) | 1
    wanted = {"xiaoxin_record_control", "xiaoxin_track_open", "xiaoxin_track_write",
              "xiaoxin_track_event", "xiaoxin_audio_status_format"}
    if set(symbols) != wanted or symbols["xiaoxin_audio_status_format"] != address | 1:
        raise ValueError("unexpected_shim_symbols")
    subprocess.run([prefix + "objcopy", "-O", "binary", str(elf), str(blob)], check=True)
    for p in (elf, blob):
        p.chmod(0o600)
    code = blob.read_bytes()
    if not 0 < len(code) <= 2048 or offset + len(code) > app.size:
        raise ValueError("unexpected_shim_size")
    new = bytearray(old.ljust(offset, b"\0") + code)
    new.extend(b"\0" * (-len(new) % 4))
    edits = {0x7734: symbols["xiaoxin_record_control"], 0x7774: symbols["xiaoxin_record_control"],
        0x7818: symbols["xiaoxin_track_open"], 0x7858: symbols["xiaoxin_track_write"],
        0xf7b8: symbols["xiaoxin_audio_status_format"], 0x5bc64: 0x7e4613c0}
    for position, target in edits.items():
        struct.pack_into("<I", new, position, target)
    struct.pack_into("<II", new, 0, len(new) - 8, word_checksum(new[8:]))
    allowed = set(range(8)) | {i for p in edits for i in range(p, p + 4)}
    if any(a != b and i not in allowed for i, (a, b) in enumerate(zip(old, new))):
        raise ValueError("unexpected_original_code_change")
    struct.pack_into("<I", table, app.entry_offset - 0x16000 + 60, len(new))
    struct.pack_into("<I", table, 2184, zlib.crc32(table[:2184]))
    candidate = bytearray(data)
    candidate[app.start:app.start + len(new)] = new
    candidate[0x16000:0x17000] = table
    private_write(out / "candidate-main.bin", candidate)
    private_write(out / "application.bin", new)
    private_write(out / "partition.bin", table)
    receipt = {"source_sha256": expected_sha, "source_application_sha256": V1_APP_SHA,
        "candidate_sha256": sha(candidate), "shim_sha256": sha(code), "shim_bytes": len(code),
        "symbols": symbols, "literal_edits": {hex(k): hex(v) for k, v in edits.items()},
        "appended_offset": offset, "state_RAM": "0x7e4613a0", "state_bytes": 32,
        "old_BSS_end": "0x7e46139c", "new_BSS_end": "0x7e4613c0",
        "hardware_modified": False, "flash_package_created": False, "ready_to_flash": False}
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
