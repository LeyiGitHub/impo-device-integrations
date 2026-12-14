"""Offline EC800M A02 readback inspection and narrowly scoped OTA URL patch.

Never opens USB or flashes a device. Do not publish images: main NOR contains
device-specific NV. The vendor crc_bin.exe uses a 32-bit word XOR, not CRC32.
"""
from __future__ import annotations

from dataclasses import dataclass
from functools import reduce
import hashlib
from operator import xor
import struct
import io
import json
import zipfile
import zlib
from urllib.parse import urlsplit


OTA_URL = b"https://databerrypi.com/xiaozhi/ota"
FIRMWARE = b"EC800MCNNR01A02SV01_DTN"
VERIFIED_RAM_PACKAGE_SHA256 = "09276c519d0e6fb0e079cbd1b535b37d157dd4fca3af0cf4dcfdeb5d1f9f1798"


@dataclass(frozen=True)
class Partition:
    name: str
    format: str
    start: int
    size: int
    address: int
    image_size: int
    depth: int
    entry_offset: int


def digest(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def word_checksum(body: bytes) -> int:
    padded = body + b"\0" * (-len(body) % 4)
    return reduce(xor, (v[0] for v in struct.iter_unpack("<I", padded)), 0)


def parse_table(data: bytes, offset: int) -> list[Partition]:
    if offset < 0 or data[offset:offset + 4] != b"BTPA":
        raise ValueError("missing_APTB_table")
    count = struct.unpack_from("<I", data, offset + 4)[0]
    if not 1 <= count <= 64 or offset + 8 + 68 * count > len(data):
        raise ValueError("invalid_APTB_count")
    rows = []
    for index in range(count):
        pos = offset + 8 + 68 * index
        raw = data[pos:pos + 68]
        name = raw[:32].split(b"\0", 1)[0].decode("ascii")
        fmt = raw[32:48].split(b"\0", 1)[0].decode("ascii")
        start, size, address, length, depth = struct.unpack_from("<5I", raw, 48)
        if not name or start + size > len(data) or length > size or depth > 8:
            raise ValueError("invalid_APTB_partition")
        rows.append(Partition(name, fmt, start, size, address, length, depth, pos))
    if len({row.name for row in rows}) != len(rows):
        raise ValueError("duplicate_partition")
    return rows


def inspect_readback(data: bytes, expected_sha256: str) -> dict:
    if len(data) != 0x800000 or digest(data) != expected_sha256:
        raise ValueError("readback_hash_or_size_mismatch")
    # Use the physical ptable, not the stale copy embedded in bootloader UBI.
    rows = parse_table(data, 0x16000)
    if zlib.crc32(data[0x16000:0x16000 + 2184]) != struct.unpack_from("<I", data, 0x16000 + 2184)[0]:
        raise ValueError("partition_table_crc_mismatch")
    by_name = {row.name: row for row in rows}
    table = by_name["ptable"]
    app = by_name["customer_app"]
    if (table.start != 0x16000 or table.size != 0x1000 or
            app.format != "raw" or app.start != 0x512000 or
            app.size != 0x1c2000 or app.address != 0x80512000):
        raise ValueError("unsupported_A02_layout")
    length, checksum = struct.unpack_from("<II", data, app.start)
    if length < 64 or length + 8 > app.size or length + 8 != app.image_size:
        raise ValueError("application_size_mismatch")
    image = data[app.start:app.start + 8 + length]
    if word_checksum(image[8:]) != checksum or FIRMWARE not in image:
        raise ValueError("application_checksum_or_version_mismatch")
    if image.count(OTA_URL + b"\0") != 1:
        raise ValueError("OTA_url_not_unique")
    string_offset = image.index(OTA_URL + b"\0")
    pointer = struct.pack("<I", app.address + string_offset)
    references = [pos for pos in range(8, len(image) - 3, 4)
                  if image[pos:pos + 4] == pointer]
    if len(references) != 1:
        raise ValueError("OTA_literal_reference_not_unique")
    return {"partitions": rows, "app": app, "ptable": table,
            "image": image, "length": length, "checksum": checksum,
            "ota_offset": string_offset, "ota_reference": references[0]}


def patch_ota_url(data: bytes, expected_sha256: str, url: str) -> dict:
    parsed = urlsplit(url)
    try:
        encoded = url.encode("ascii")
        port = parsed.port
    except (UnicodeError, ValueError):
        raise ValueError("invalid_OTA_url") from None
    if (parsed.scheme != "https" or not parsed.hostname or parsed.username or
            parsed.password or parsed.fragment or parsed.query or not parsed.path or
            port not in (None, 443) or len(encoded) > 125 or
            any(c <= 32 or c > 126 for c in encoded)):
        raise ValueError("invalid_OTA_url")
    original = inspect_readback(data, expected_sha256)
    app = original["app"]
    image = bytearray(original["image"])
    table = bytearray(data[0x16000:0x17000])
    if len(encoded) <= len(OTA_URL):
        offset = original["ota_offset"]
        image[offset:offset + len(OTA_URL) + 1] = encoded.ljust(len(OTA_URL) + 1, b"\0")
    else:
        image.extend(b"\0" * (-len(image) % 4))
        offset = len(image)
        image.extend(encoded + b"\0")
        image.extend(b"\0" * (-len(image) % 4))
        if len(image) > app.size:
            raise ValueError("application_partition_overflow")
        struct.pack_into("<I", image, original["ota_reference"], app.address + offset)
        struct.pack_into("<I", table, app.entry_offset - 0x16000 + 60, len(image))
        struct.pack_into("<I", table, 2184, zlib.crc32(table[:2184]))
    struct.pack_into("<II", image, 0, len(image) - 8, word_checksum(image[8:]))
    # Explicitly enumerate every byte the proposed complete flash image changes.
    candidate = bytearray(data)
    candidate[app.start:app.start + len(image)] = image
    candidate[0x16000:0x17000] = table
    checked = inspect_readback_patched(bytes(candidate), original, bytes(image))
    return {"application": bytes(image), "partition_table": bytes(table),
            "requires_partition_table_update": bytes(table) != data[0x16000:0x17000],
            "source_sha256": expected_sha256, "application_sha256": digest(image),
            "proposed_main_sha256": digest(candidate), "validation": checked}


def inspect_readback_patched(candidate: bytes, original: dict, image: bytes) -> dict:
    rows = parse_table(candidate, 0x16000)
    app = next(row for row in rows if row.name == "customer_app")
    if len(image) != app.image_size or len(image) - 8 != struct.unpack_from("<I", image)[0]:
        raise ValueError("patched_image_size_mismatch")
    if word_checksum(image[8:]) != struct.unpack_from("<I", image, 4)[0]:
        raise ValueError("patched_checksum_mismatch")
    original_image = original["image"]
    # Code and original data are preserved except one pointer (long URL) or the
    # original URL data (short URL). The first 8 bytes are the vendor header.
    allowed = set(range(8))
    if len(image) > len(original_image):
        allowed.update(range(original["ota_reference"], original["ota_reference"] + 4))
    else:
        allowed.update(range(original["ota_offset"], original["ota_offset"] + len(OTA_URL) + 1))
    if any(a != b and i not in allowed for i, (a, b) in enumerate(zip(original_image, image))):
        raise ValueError("unexpected_original_application_change")
    return {"original_code_preserved_except_OTA_literal": True,
            "word_checksum_matches": True, "partition_size_matches": True,
            "hardware_boot_tested": False, "flash_ready": False}


def application_package(readback: bytes, expected_sha256: str, ram_package: bytes, *, patch=None):
    """Prepare a native aboot app-only ZIP, or exact app-slot rollback ZIP.

    RAM loader bytes are pinned to the package used for two successful reads.
    Never copies platform, bootloader, NV, Wi-Fi or external Flash payloads.
    No reboot command: readback verification should precede reboot.
    """
    original = inspect_readback(readback, expected_sha256)
    if digest(ram_package) != VERIFIED_RAM_PACKAGE_SHA256:
        raise ValueError("unverified_RAM_loader_package")
    with zipfile.ZipFile(io.BytesIO(ram_package)) as source:
        commands = json.loads(source.read("download.json"))
        if [command["command"] for command in commands] != [
                "require", "require", "require", "progress", "call", "call", "partition", "partition", "upload"]:
            raise ValueError("unexpected_RAM_package_commands")
        images = {name: source.read(name) for name in ("preboot.img", "flasher.img", "flashinfo.bin", "firmware.bin")}
    app = original["app"]
    block = bytearray(readback[app.start:app.start + app.size])
    table = readback[0x16000:0x17000]
    if patch is not None:
        if patch["source_sha256"] != expected_sha256:
            raise ValueError("patch_source_mismatch")
        image, new_table = patch["application"], patch["partition_table"]
        if len(image) > app.size or len(new_table) != 4096:
            raise ValueError("patch_size_mismatch")
        allowed_table = set(range(app.entry_offset - 0x16000 + 60, app.entry_offset - 0x16000 + 64))
        allowed_table.update(range(2184,2188))
        if any(a != b and i not in allowed_table for i, (a, b) in enumerate(zip(table, new_table))):
            raise ValueError("unexpected_partition_layout_change")
        candidate = bytearray(readback)
        candidate[app.start:app.start + len(image)] = image
        candidate[0x16000:0x17000] = new_table
        inspect_readback_patched(bytes(candidate), original, image)
        block[:len(image)] = image
        table = new_table
    # A complete app slot preserves tail bytes for exact rollback comparison.
    images.update({"customer_app.bin": bytes(block), "partition.bin": table})
    if zlib.crc32(table[:2184]) != struct.unpack_from("<I", table,2184)[0]:
        raise ValueError("package_partition_crc_mismatch")
    images["partition-config.bin"] = table[:2188]
    commands = copy_commands = [dict(command) for command in commands[:8]]
    copy_commands[7]["image"] = "partition-config.bin"
    copy_commands[3]["value"] = 2 * (app.size + len(table))
    copy_commands.extend([
        {"command": "flash", "image": "customer_app.bin", "partition": "customer_app", "group": "1", "weight": 2 * app.size},
        {"command": "flash", "image": "partition.bin", "partition": "ptable", "group": "2", "weight": 2 * len(table)}])
    if {c.get("partition") for c in commands if c["command"] == "flash"} != {"customer_app", "ptable"}:
        raise ValueError("unexpected_programming_scope")
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w", zipfile.ZIP_DEFLATED) as archive:
        archive.writestr("download.json", json.dumps(commands, indent=2))
        for name, content in images.items():
            archive.writestr(name, content)
    package = output.getvalue()
    return package, {"sha256": digest(package), "source_main_sha256": expected_sha256,
                     "kind": "endpoint_patch" if patch else "original_app_slot_rollback",
                     "flash_partitions": ["customer_app", "ptable"], "erase_commands": [],
                     "platform_bootloader_NV_external_flash_changed": False,
                     "hardware_restore_tested": False, "commands": commands}


def sector_package(readback: bytes, expected_sha256: str, ram_package: bytes, *, patch, rollback=False):
    """Write only changed 4 KiB app pages, then the physical partition table.

    Native macOS aboot silently transferred zero bytes for the large raw app
    payload. RAM-only aliases keep each payload to one independently verifiable
    sector. Aliases are never stored in the physical partition table. Rollback
    restores the same pages from the original snapshot, including appended data.
    """
    validated, _ = application_package(readback, expected_sha256, ram_package, patch=patch)
    original = inspect_readback(readback, expected_sha256)
    app = original["app"]
    with zipfile.ZipFile(io.BytesIO(validated)) as source:
        proposed = bytearray(readback)
        proposed[app.start:app.start + app.size] = source.read("customer_app.bin")
        proposed[0x16000:0x17000] = source.read("partition.bin")
        commands = json.loads(source.read("download.json"))[:8]
        images = {name: source.read(name) for name in ("preboot.img", "flasher.img", "flashinfo.bin", "firmware.bin")}
    pages = [offset for offset in range(app.start, app.start + app.size, 4096)
             if readback[offset:offset + 4096] != proposed[offset:offset + 4096]]
    pages.reverse()  # New URL first, literal next, app header last.
    host = bytearray(readback[0x16000:0x16000 + 2188])
    count = struct.unpack_from("<I", host, 4)[0]
    if not pages or count + len(pages) > 32:
        raise ValueError("unsupported_sector_alias_count")
    target = readback if rollback else proposed
    for index, offset in enumerate(pages):
        alias = "impo_page_" + str(index)
        struct.pack_into("<32s16s5I", host, 8 + (count + index) * 68,
                         alias.encode(), b"raw", offset, 4096, 0x80000000 + offset, 4096, app.depth)
        name = "page" + str(index) + ".bin"
        images[name] = bytes(target[offset:offset + 4096])
        commands.append({"command": "flash", "group": str(index + 1), "image": name,
                         "partition": alias, "weight": 8192})
    struct.pack_into("<I", host, 4, count + len(pages))
    struct.pack_into("<I", host, 2184, zlib.crc32(host[:2184]))
    images["partition-config.bin"] = bytes(host)
    images["partition.bin"] = bytes(target[0x16000:0x17000])
    commands[3]["value"] = 8192 * (len(pages) + 1)
    commands.append({"command": "flash", "group": str(len(pages) + 1),
                     "image": "partition.bin", "partition": "ptable", "weight": 8192})
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w", zipfile.ZIP_DEFLATED) as archive:
        archive.writestr("download.json", json.dumps(commands, indent=2))
        for name, content in images.items():
            archive.writestr(name, content)
    result = output.getvalue()
    return result, {"sha256": digest(result), "source_main_sha256": expected_sha256,
                    "kind": "sector_rollback" if rollback else "sector_endpoint_patch",
                    "app_page_offsets": pages, "physical_ptable_offset": 0x16000,
                    "aliases_persisted": False, "hardware_restore_tested": False}
