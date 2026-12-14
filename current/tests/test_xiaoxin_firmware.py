import struct
import zlib
import pytest

from impo_devices.xiaoxin_firmware import (FIRMWARE, OTA_URL, digest,
    inspect_readback, patch_ota_url, word_checksum)


@pytest.fixture
def readback():
    data = bytearray(b"\xff" * 0x800000)
    rows = [("qspi", "flash", 0, 0x800000, 0x80000000, 0x800000, 1),
            ("ptable", "raw", 0x16000, 0x1000, 0x80016000, 212, 2),
            ("customer_app", "raw", 0x512000, 0x1c2000, 0x80512000, 1024, 2)]
    data[0x16000:0x17000] = b"\0" * 4096
    struct.pack_into("<4sI", data, 0x16000, b"BTPA", len(rows))
    for i, (name, fmt, *values) in enumerate(rows):
        struct.pack_into("<32s16s5I", data, 0x16008 + i * 68,
                         name.encode(), fmt.encode(), *values)
    image = bytearray(b"\x55" * 1024)
    image[128:128 + len(OTA_URL) + 1] = OTA_URL + b"\0"
    image[256:256 + len(FIRMWARE)] = FIRMWARE
    struct.pack_into("<I", image, 64, 0x80512000 + 128)
    struct.pack_into("<II", image, 0, 1016, word_checksum(image[8:]))
    data[0x512000:0x512400] = image
    struct.pack_into("<I", data, 0x16000 + 2184, zlib.crc32(data[0x16000:0x16000+2184]))
    return bytes(data)


def test_vendor_word_xor_vector():
    assert word_checksum(bytes.fromhex("0403020140302010")) == 0x11223344
    assert word_checksum(b"\x01\x02\x03") == 0x00030201


def test_short_url_keeps_code_and_partition_table(readback):
    out = patch_ota_url(readback, digest(readback), "https://example.org/ota")
    assert not out["requires_partition_table_update"]
    assert len(out["application"]) == 1024
    assert out["application"][64:68] == struct.pack("<I", 0x80512080)
    assert out["application"][128:152] == b"https://example.org/ota\0"
    assert not out["validation"]["flash_ready"]


def test_long_url_relocates_literal_and_updates_only_app_size(readback):
    url = "https://a-long-private-endpoint.example.org/ota"
    out = patch_ota_url(readback, digest(readback), url)
    new_image = out["application"]
    assert out["requires_partition_table_update"]
    assert new_image[1024:].startswith(url.encode() + b"\0")
    assert new_image[64:68] == struct.pack("<I", 0x80512000 + 1024)
    original = readback[0x16000:0x17000]
    table = out["partition_table"]
    changed = [i for i, (a, b) in enumerate(zip(original, table)) if a != b]
    assert changed and set(changed) <= (set(range(8 + 2 * 68 + 60, 8 + 2 * 68 + 64)) | set(range(2184,2188)))
    assert struct.unpack_from("<I", table, 8 + 2 * 68 + 60)[0] == len(new_image)
    assert new_image[128:128 + len(OTA_URL) + 1] == OTA_URL + b"\0"


def test_rejects_wrong_readback_checksum_and_layout(readback):
    with pytest.raises(ValueError, match="hash_or_size"):
        inspect_readback(readback, "0" * 64)
    corrupt = bytearray(readback)
    corrupt[0x512200] ^= 1
    with pytest.raises(ValueError, match="checksum_or_version"):
        inspect_readback(bytes(corrupt), digest(corrupt))
    wrong = bytearray(readback)
    struct.pack_into("<I", wrong, 0x16008 + 2 * 68 + 48, 0x500000)
    struct.pack_into("<I", wrong, 0x16000+2184,zlib.crc32(wrong[0x16000:0x16000+2184]))
    with pytest.raises(ValueError, match="unsupported_A02_layout"):
        inspect_readback(bytes(wrong), digest(wrong))


@pytest.mark.parametrize("url", ["http://example.org/ota", "https://user:pass@example.org/ota",
    "https://example.org:8443/ota", "https://example.org/ota\r\n", "https://example.org/ota?token=x",
    "https://example.org/" + "x" * 126])
def test_rejects_unsupported_urls(readback, url):
    with pytest.raises(ValueError, match="invalid_OTA_url"):
        patch_ota_url(readback, digest(readback), url)


@pytest.mark.parametrize("rollback", [False, True])
def test_sector_package_preserves_layout_and_restores_app_tail(readback, monkeypatch, rollback):
    import io
    import json
    import zipfile
    from impo_devices import xiaoxin_firmware as firmware
    buffer = io.BytesIO()
    commands = [{"command": name} for name in (
        "require", "require", "require", "progress", "call", "call", "partition", "partition", "upload")]
    with zipfile.ZipFile(buffer, "w") as archive:
        archive.writestr("download.json", json.dumps(commands))
        for name in ("preboot.img", "flasher.img", "flashinfo.bin", "firmware.bin"):
            archive.writestr(name, b"test-loader")
    ram = buffer.getvalue()
    monkeypatch.setattr(firmware, "VERIFIED_RAM_PACKAGE_SHA256", digest(ram))
    patch = patch_ota_url(readback, digest(readback), "https://long-private-endpoint.example.org/ota")
    package, receipt = firmware.sector_package(readback, digest(readback), ram, patch=patch, rollback=rollback)
    with zipfile.ZipFile(io.BytesIO(package)) as archive:
        host = archive.read("partition-config.bin")
        assert struct.unpack_from("<I", host, 4)[0] == 4
        assert struct.unpack_from("<I", host, 2184)[0] == zlib.crc32(host[:2184])
        physical = archive.read("partition.bin")
        assert struct.unpack_from("<I", physical, 4)[0] == 3
        assert b"impo_page_" not in physical
        assert physical == (readback[0x16000:0x17000] if rollback else patch["partition_table"])
        target = bytearray(readback[0x512000:0x513000])
        if not rollback:
            target[:len(patch["application"])] = patch["application"]
        assert archive.read("page0.bin") == bytes(target)
        flash = [c for c in json.loads(archive.read("download.json")) if c["command"] == "flash"]
        assert [c["partition"] for c in flash] == ["impo_page_0", "ptable"]
        assert all(len(archive.read(c["image"])) == 4096 for c in flash)
    assert receipt["app_page_offsets"] == [0x512000]
    assert not receipt["aliases_persisted"]
