"""Offline packages for the pinned, read-only A02 status shim. No USB I/O."""
import io
import json
import struct
import zipfile
import zlib

from .xiaoxin_firmware import digest, parse_table, word_checksum, VERIFIED_RAM_PACKAGE_SHA256

SOURCE_APP_SHA = "0a3a2858ecbe921b8c270cdc5f1b6ffa34fbd5b07420405cfa43f77294577463"
PROBE_SHA = "8cf14e851d56224828f56fc422261c67b897d6746fdb47e7e607551d5ce3875e"
PROBE_BYTES = 255
AUDIO_SOURCE_SHA = "7f073d4bb9f3daf076be43b2b4cf18e0bf674aeb9c881eaf639361067fa7f289"
AUDIO_CODE_SHA = "a74d1991c5ea8132016d818e280fa271e5c5d62c7058ae33856d43f48ebfce19"
AUDIO_CODE_BYTES = 744
AUDIO_EDITS = {0x7734: 0x8063267d, 0x7774: 0x8063267d, 0x7818: 0x80632601,
               0x7858: 0x80632641, 0x5bc64: 0x7e4613c0}


def validate(source, expected_sha, candidate):
    return _validate(source, expected_sha, candidate, source_app_sha=SOURCE_APP_SHA,
        code_sha=PROBE_SHA, code_bytes=PROBE_BYTES, extra_edits={})


def validate_audio_state(source, expected_sha, candidate):
    return _validate(source, expected_sha, candidate, source_app_sha=AUDIO_SOURCE_SHA,
        code_sha=AUDIO_CODE_SHA, code_bytes=AUDIO_CODE_BYTES, extra_edits=AUDIO_EDITS)


def _validate(source, expected_sha, candidate, *, source_app_sha, code_sha, code_bytes, extra_edits):
    if len(source) != 0x800000 or len(candidate) != len(source) or digest(source) != expected_sha:
        raise ValueError("source_readback_mismatch")
    source_rows = parse_table(source, 0x16000)
    app = next(p for p in source_rows if p.name == "customer_app")
    if (app.start, app.address, app.size) != (0x512000, 0x80512000, 0x1c2000):
        raise ValueError("unsupported_A02_layout")
    old = source[app.start:app.start + app.image_size]
    if digest(old) != source_app_sha:
        raise ValueError("unsupported_source_application")
    old_size, old_checksum = struct.unpack_from("<II", old)
    if old_size + 8 != len(old) or word_checksum(old[8:]) != old_checksum:
        raise ValueError("source_application_checksum")
    entry = (len(old) + 15) & ~15
    end = (entry + code_bytes + 3) & ~3
    new = candidate[app.start:app.start + end]
    if digest(new[entry:entry + code_bytes]) != code_sha:
        raise ValueError("unverified_status_probe_code")
    if (new[len(old):entry] != b"\0" * (entry - len(old))
            or new[entry + code_bytes:] != b"\0" * (end - entry - code_bytes)):
        raise ValueError("unexpected_probe_padding")
    edits = {0xf7b8: (app.address + entry) | 1, **extra_edits}
    for position, value in edits.items():
        if struct.unpack_from("<I", new, position)[0] != value:
            raise ValueError("incorrect_formatter_or_hook_target")
    allowed = set(range(8)) | {i for p in edits for i in range(p, p + 4)}
    if any(a != b and i not in allowed for i, (a, b) in enumerate(zip(old, new))):
        raise ValueError("unexpected_original_code_change")
    if struct.unpack_from("<II", new) != (end - 8, word_checksum(new[8:])):
        raise ValueError("candidate_application_checksum")
    old_table, table = source[0x16000:0x17000], candidate[0x16000:0x17000]
    for block in (old_table, table):
        if zlib.crc32(block[:2184]) != struct.unpack_from("<I", block, 2184)[0]:
            raise ValueError("partition_crc_mismatch")
    size_offset = app.entry_offset - 0x16000 + 60
    allowed_table = set(range(size_offset, size_offset + 4)) | set(range(2184, 2188))
    if any(a != b and i not in allowed_table for i, (a, b) in enumerate(zip(old_table, table))):
        raise ValueError("unexpected_partition_layout_change")
    if struct.unpack_from("<I", table, size_offset)[0] != end:
        raise ValueError("partition_image_size_mismatch")
    # Everything else, including the old endpoint patch and all runtime NV,
    # must be byte-for-byte identical to the fresh backup.
    reconstructed = bytearray(source)
    reconstructed[app.start:app.start + end] = new
    reconstructed[0x16000:0x17000] = table
    if reconstructed != candidate:
        raise ValueError("unexpected_change_outside_probe")
    return app


def package(source, expected_sha, candidate, ram_package, *, rollback=False):
    app = validate(source, expected_sha, candidate)
    return _package(source, expected_sha, candidate, ram_package, app=app, rollback=rollback,
                    expected_pages=[0x632000, 0x521000, 0x512000], kind="read_only_status_probe")


def package_audio_state(source, expected_sha, candidate, ram_package, *, rollback=False):
    if not rollback:
        raise ValueError("audio_state_v2_failed_hardware_boot_do_not_flash")
    app = validate_audio_state(source, expected_sha, candidate)
    return _package(source, expected_sha, candidate, ram_package, app=app, rollback=rollback,
                    expected_pages=[0x632000, 0x56d000, 0x521000, 0x519000, 0x512000], kind="audio_state_v2")


def _package(source, expected_sha, candidate, ram_package, *, app, rollback, expected_pages, kind):
    if digest(ram_package) != VERIFIED_RAM_PACKAGE_SHA256:
        raise ValueError("unverified_RAM_loader")
    with zipfile.ZipFile(io.BytesIO(ram_package)) as archive:
        original = json.loads(archive.read("download.json"))
        if [c["command"] for c in original] != ["require"] * 3 + ["progress", "call", "call", "partition", "partition", "upload"]:
            raise ValueError("unexpected_loader_commands")
        commands = [dict(c) for c in original[:8]]
        images = {n: archive.read(n) for n in ("preboot.img", "flasher.img", "flashinfo.bin", "firmware.bin")}
    pages = list(reversed([n for n in range(app.start, app.start + app.size, 4096)
                          if source[n:n+4096] != candidate[n:n+4096]]))
    if pages != expected_pages:
        raise ValueError("unexpected_probe_page_scope")
    host = bytearray(source[0x16000:0x16000 + 2188])
    count = struct.unpack_from("<I", host, 4)[0]
    if count + len(pages) > 32:
        raise ValueError("sector_alias_overflow")
    target = source if rollback else candidate
    for index, offset in enumerate(pages):
        alias, name = "impo_status_" + str(index), "page" + str(index) + ".bin"
        struct.pack_into("<32s16s5I", host, 8 + (count + index) * 68,
            alias.encode(), b"raw", offset, 4096, 0x80000000 + offset, 4096, app.depth)
        images[name] = target[offset:offset + 4096]
        commands.append({"command": "flash", "group": str(index + 1), "image": name,
                         "partition": alias, "weight": 8192})
    struct.pack_into("<I", host, 4, count + len(pages))
    struct.pack_into("<I", host, 2184, zlib.crc32(host[:2184]))
    commands[7]["image"] = "partition-config.bin"
    commands[3]["value"] = 8192 * (len(pages) + 1)
    images["partition-config.bin"], images["partition.bin"] = bytes(host), target[0x16000:0x17000]
    commands.append({"command": "flash", "group": str(len(pages) + 1), "image": "partition.bin",
                     "partition": "ptable", "weight": 8192})
    reconstructed = bytearray(candidate if rollback else source)
    for i, offset in enumerate(pages):
        reconstructed[offset:offset + 4096] = images["page" + str(i) + ".bin"]
    reconstructed[0x16000:0x17000] = images["partition.bin"]
    if reconstructed != target:
        raise ValueError("sector_reconstruction_mismatch")
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w", zipfile.ZIP_DEFLATED) as archive:
        archive.writestr("download.json", json.dumps(commands, indent=2))
        for name, content in images.items():
            archive.writestr(name, content)
    result = output.getvalue()
    return result, {"kind": kind + "_rollback" if rollback else kind,
        "sha256": digest(result), "source_main_sha256": expected_sha, "target_sha256": digest(target),
        "app_page_offsets": pages, "physical_ptable_offset": 0x16000, "only_customer_app_and_ptable": True,
        "sector_reconstruction_verified": True, "rollback_hardware_tested": False}
