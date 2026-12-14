import io
import json
import struct
import zipfile
import zlib

import pytest
from impo_devices import xiaoxin_status_patch as patch
from impo_devices.xiaoxin_firmware import digest, word_checksum


@pytest.fixture
def candidate(monkeypatch):
    source = bytearray(b"\xff" * 0x800000)
    table = bytearray(4096)
    struct.pack_into("<4sI", table, 0, b"BTPA", 3)
    length = 0x1203cc
    for i, (name, start, size, address, image_size) in enumerate([
        (b"qspi", 0, 0x800000, 0x80000000, 0x800000),
        (b"ptable", 0x16000, 4096, 0x80016000, 2188),
        (b"customer_app", 0x512000, 0x1c2000, 0x80512000, length)]):
        struct.pack_into("<32s16s5I", table, 8 + 68 * i, name, b"raw", start, size, address, image_size, 2)
    struct.pack_into("<I", table, 2184, zlib.crc32(table[:2184]))
    source[0x16000:0x17000] = table
    old = bytearray(b"\x11" * length)
    struct.pack_into("<II", old, 0, length - 8, word_checksum(old[8:]))
    source[0x512000:0x512000 + length] = old
    monkeypatch.setattr(patch, "SOURCE_APP_SHA", digest(old))
    code = b"\xab" * 255
    monkeypatch.setattr(patch, "PROBE_SHA", digest(code))
    entry = (length + 15) & ~15
    new = bytearray(old.ljust(entry, b"\0") + code)
    new.extend(b"\0" * (-len(new) % 4))
    struct.pack_into("<I", new, 0xf7b8, (0x80512000 + entry) | 1)
    struct.pack_into("<II", new, 0, len(new) - 8, word_checksum(new[8:]))
    struct.pack_into("<I", table, 8 + 68 * 2 + 60, len(new))
    struct.pack_into("<I", table, 2184, zlib.crc32(table[:2184]))
    proposed = bytearray(source)
    proposed[0x16000:0x17000] = table
    proposed[0x512000:0x512000 + len(new)] = new
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, "w") as archive:
        commands = [{"command": n} for n in ["require"] * 3 + ["progress", "call", "call", "partition", "partition", "upload"]]
        archive.writestr("download.json", json.dumps(commands))
        for name in ("preboot.img", "flasher.img", "flashinfo.bin", "firmware.bin"):
            archive.writestr(name, b"test-loader")
    loader = buffer.getvalue()
    monkeypatch.setattr(patch, "VERIFIED_RAM_PACKAGE_SHA256", digest(loader))
    return bytes(source), bytes(proposed), loader


@pytest.mark.parametrize("rollback", [False, True])
def test_only_three_app_sectors_and_ptable_reconstruct_exact_image(candidate, rollback):
    source, proposed, loader = candidate
    payload, receipt = patch.package(source, digest(source), proposed, loader, rollback=rollback)
    reconstructed = bytearray(proposed if rollback else source)
    target = source if rollback else proposed
    with zipfile.ZipFile(io.BytesIO(payload)) as archive:
        commands = json.loads(archive.read("download.json"))
        flashes = [c for c in commands if c["command"] == "flash"]
        assert [c["partition"] for c in flashes] == ["impo_status_0", "impo_status_1", "impo_status_2", "ptable"]
        for i, offset in enumerate([0x632000, 0x521000, 0x512000]):
            page = archive.read("page" + str(i) + ".bin")
            assert len(page) == 4096
            reconstructed[offset:offset + 4096] = page
        reconstructed[0x16000:0x17000] = archive.read("partition.bin")
        host = archive.read("partition-config.bin")
        assert struct.unpack_from("<I", host, 4)[0] == 6
        assert struct.unpack_from("<I", host, 2184)[0] == zlib.crc32(host[:2184])
        assert b"impo_status_" not in archive.read("partition.bin")
        assert not any(c["command"] in {"erase", "reboot"} for c in commands)
    assert reconstructed == target
    assert receipt["sector_reconstruction_verified"]


@pytest.mark.parametrize("offset,error", [
    (0x512100, "unexpected_original_code_change"),
    (0x6323d4, "unverified_status_probe_code"),
    (0x767000, "unexpected_change_outside_probe"),
    (0x16010, "partition_crc_mismatch"),
])
def test_rejects_code_probe_nv_or_table_changes(candidate, offset, error):
    source, proposed, _ = candidate
    corrupt = bytearray(proposed)
    corrupt[offset] ^= 1
    with pytest.raises(ValueError, match=error):
        patch.validate(source, digest(source), bytes(corrupt))


def test_rejects_unverified_source_and_loader(candidate):
    source, proposed, _ = candidate
    with pytest.raises(ValueError, match="source_readback_mismatch"):
        patch.validate(source, "0" * 64, proposed)
    with pytest.raises(ValueError, match="unverified_RAM_loader"):
        patch.package(source, digest(source), proposed, b"other-loader")


@pytest.fixture
def audio_candidate(candidate, monkeypatch):
    source, _, loader = candidate
    source = bytearray(source)
    length = 0x1204d0
    old = bytearray(source[0x512000:0x512000 + length])
    struct.pack_into("<II", old, 0, length - 8, word_checksum(old[8:]))
    source[0x512000:0x512000 + length] = old
    monkeypatch.setattr(patch, "AUDIO_SOURCE_SHA", digest(old))
    code = b"\xcd" * 744
    monkeypatch.setattr(patch, "AUDIO_CODE_SHA", digest(code))
    table = bytearray(source[0x16000:0x17000])
    struct.pack_into("<I", table, 8 + 68 * 2 + 60, length)
    struct.pack_into("<I", table, 2184, zlib.crc32(table[:2184]))
    source[0x16000:0x17000] = table
    new = bytearray(old + code)
    for offset, value in {0xf7b8: 0x806324d1, **patch.AUDIO_EDITS}.items():
        struct.pack_into("<I", new, offset, value)
    struct.pack_into("<II", new, 0, len(new) - 8, word_checksum(new[8:]))
    struct.pack_into("<I", table, 8 + 68 * 2 + 60, len(new))
    struct.pack_into("<I", table, 2184, zlib.crc32(table[:2184]))
    proposed = bytearray(source)
    proposed[0x512000:0x512000 + len(new)] = new
    proposed[0x16000:0x17000] = table
    return bytes(source), bytes(proposed), loader


@pytest.mark.parametrize("rollback", [False, True])
def test_audio_v2_exact_five_sectors_and_rollback(audio_candidate, rollback):
    source, proposed, loader = audio_candidate
    if not rollback:
        with pytest.raises(ValueError, match="failed_hardware_boot_do_not_flash"):
            patch.package_audio_state(source, digest(source), proposed, loader)
        return
    payload, receipt = patch.package_audio_state(source, digest(source), proposed, loader, rollback=rollback)
    reconstructed = bytearray(proposed if rollback else source)
    with zipfile.ZipFile(io.BytesIO(payload)) as archive:
        for n, offset in enumerate([0x632000, 0x56d000, 0x521000, 0x519000, 0x512000]):
            reconstructed[offset:offset + 4096] = archive.read("page" + str(n) + ".bin")
        reconstructed[0x16000:0x17000] = archive.read("partition.bin")
    assert reconstructed == (source if rollback else proposed)
    assert receipt["only_customer_app_and_ptable"]


@pytest.mark.parametrize("offset,error", [(0x56dc64, "incorrect_formatter_or_hook_target"),
    (0x519818, "incorrect_formatter_or_hook_target"), (0x512300, "unexpected_original_code_change")])
def test_audio_v2_rejects_wrong_boot_boundary_hook_or_original_code(audio_candidate, offset, error):
    source, proposed, _ = audio_candidate
    corrupt = bytearray(proposed)
    corrupt[offset] ^= 1
    with pytest.raises(ValueError, match=error):
        patch.validate_audio_state(source, digest(source), corrupt)
