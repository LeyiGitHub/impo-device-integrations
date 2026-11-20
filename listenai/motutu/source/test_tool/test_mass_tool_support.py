from __future__ import annotations

import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

from test_tool import mass_tool_support as support
from test_tool.mass_tool_support import (
    ChipIdWorkbookStore,
    LingxinWorkbookStore,
    LingxinConfigEntry,
    AdbDevice,
    create_lpk,
    ensure_adb_sync_available,
    evaluate_summary_snapshot,
    materialize_download_lpk,
    persist_lingxin_config_via_adb,
    read_lingxin_config_via_adb,
    select_lpk_images,
    verify_lpk,
)


class LpkBuildTest(unittest.TestCase):
    def test_create_and_verify_lpk(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            root = Path(temp_dir)
            app_bin = root / "app.bin"
            tone_bin = root / "tone.bin"
            app_bin.write_bytes(b"app")
            tone_bin.write_bytes(b"tone")

            output = create_lpk(
                [
                    {"name": "app", "addr": "0x600000", "path": str(app_bin)},
                    {"name": "tone", "addr": "0x100000", "path": str(tone_bin)},
                ],
                root / "demo.lpk",
            )

            images = verify_lpk(output)
            self.assertEqual([item.name for item in images], ["app", "tone"])
            self.assertEqual([item.size for item in images], [3, 4])
            with zipfile.ZipFile(output, "r") as archive:
                self.assertIn("manifest.json", archive.namelist())
                self.assertIn("app.bin", archive.namelist())
                self.assertIn("tone.bin", archive.namelist())

    def test_create_lpk_renames_duplicate_bin_basenames(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            root = Path(temp_dir)
            first_dir = root / "one"
            second_dir = root / "two"
            first_dir.mkdir()
            second_dir.mkdir()
            (first_dir / "image.bin").write_bytes(b"one")
            (second_dir / "image.bin").write_bytes(b"two")
            output = create_lpk(
                [
                    {"name": "app", "addr": "0x600000", "path": str(first_dir / "image.bin")},
                    {"name": "tone", "addr": "0x100000", "path": str(second_dir / "image.bin")},
                ],
                root / "duplicates.lpk",
            )
            images = verify_lpk(output)
            self.assertEqual(len({image.file for image in images}), 2)
            with zipfile.ZipFile(output) as archive:
                self.assertEqual({archive.read(image.file) for image in images}, {b"one", b"two"})

    def test_select_lpk_images_rejects_boot_for_adb(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            root = Path(temp_dir)
            boot_bin = root / "boot.bin"
            app_bin = root / "app.bin"
            boot_bin.write_bytes(b"boot")
            app_bin.write_bytes(b"app")

            output = create_lpk(
                [
                    {"name": "boot", "addr": "0x000000", "path": str(boot_bin)},
                    {"name": "app", "addr": "0x600000", "path": str(app_bin)},
                ],
                root / "demo.lpk",
            )

            images = verify_lpk(output)
            with self.assertRaisesRegex(ValueError, "0x000000"):
                select_lpk_images(images, ["boot"], transport="adb")

            chosen = select_lpk_images(images, ["app"], transport="adb")
            self.assertEqual([item.name for item in chosen], ["app"])

    def test_adb_rejects_any_image_at_boot_address(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            root = Path(temp_dir)
            custom_bin = root / "factory-loader.bin"
            custom_bin.write_bytes(b"boot-compatible payload")
            output = create_lpk(
                [{"name": "custom", "addr": "0x0", "path": str(custom_bin)}],
                root / "custom.lpk",
            )

            with self.assertRaisesRegex(ValueError, "0x000000"):
                select_lpk_images(verify_lpk(output), transport="adb")

    def test_materialize_download_lpk_supports_lpk_replacement_and_direct_bin(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            root = Path(temp_dir)
            app_bin = root / "app.bin"
            tone_bin = root / "tone.bin"
            replacement = root / "new tone.bin"
            extra = root / "custom.bin"
            app_bin.write_bytes(b"old-app")
            tone_bin.write_bytes(b"old-tone")
            replacement.write_bytes(b"new-tone")
            extra.write_bytes(b"custom")
            source_lpk = create_lpk(
                [
                    {"name": "app", "addr": "0x600000", "path": str(app_bin)},
                    {"name": "tone", "addr": "0x100000", "path": str(tone_bin)},
                ],
                root / "source.lpk",
            )

            output = materialize_download_lpk(
                source_lpk,
                [
                    {"name": "app", "addr": "0x610000", "archive_file": "app.bin"},
                    {"name": "tone", "addr": "0x100000", "archive_file": "tone.bin", "path": str(replacement)},
                    {"name": "custom", "addr": "0x700000", "path": str(extra)},
                ],
                root / "download.lpk",
            )

            images = verify_lpk(output)
            self.assertEqual([image.name for image in images], ["app", "tone", "custom"])
            self.assertEqual([image.addr for image in images], ["0x610000", "0x100000", "0x700000"])
            with zipfile.ZipFile(output) as archive:
                self.assertEqual(archive.read("app.bin"), b"old-app")
                self.assertEqual(archive.read("new tone.bin"), b"new-tone")
                self.assertEqual(archive.read("custom.bin"), b"custom")

    def test_old_recovery_without_adb_sync_gets_actionable_error(self) -> None:
        device = AdbDevice(serial="BOOT-123", state="device", transport_id=3, usb="1-1")
        completed = __import__("subprocess").CompletedProcess([], 1, stdout="", stderr="remote couldn't create file")
        with patch("test_tool.mass_tool_support.subprocess.run", return_value=completed):
            with self.assertRaisesRegex(RuntimeError, "boot.bin.*0x000000"):
                ensure_adb_sync_available(Path("adb.exe"), device, lambda _line: None)


class ChipWorkbookTest(unittest.TestCase):
    def test_chip_id_is_unique_per_workbook(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            store = ChipIdWorkbookStore(Path(temp_dir))
            ok, message = store.add_chip_id(store.session_file, "0011223344556677", "adb")
            self.assertTrue(ok)
            self.assertIn("写入", message)

            ok, message = store.add_chip_id(store.session_file, "0011223344556677", "adb")
            self.assertFalse(ok)
            self.assertIn("已存在", message)

            rows = store.load_rows(store.session_file)
            self.assertEqual(len(rows), 1)
            self.assertEqual(rows[0]["chip_id"], "0011223344556677")


class LingxinWorkbookTest(unittest.TestCase):
    def test_chip_id_column_is_added_and_nonempty_chip_id_marks_written(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            root = Path(temp_dir)
            workbook = root / "lingxin.xlsx"

            from openpyxl import Workbook

            wb = Workbook()
            ws = wb.active
            ws.title = "设备"
            ws.append(("SN", "LicenseKey", "AppCode", "Device Code", "AppId"))
            ws.append(("sn-1", "lic-1", "app-1", "dev-1", "id-1"))
            ws.append(("sn-2", "lic-2", "app-2", "dev-2", "id-2"))
            wb.save(workbook)
            wb.close()

            store = LingxinWorkbookStore()
            rows = store.load_rows(workbook)
            self.assertEqual(len(rows), 2)
            self.assertEqual(rows[0]["chip_id"], "")

            first = store.next_pending_entry(workbook)
            self.assertIsNotNone(first)
            assert first is not None
            self.assertEqual(first.row, 2)
            self.assertEqual(first.sn, "sn-1")

            store.mark_provisioned(workbook, first.row, "0011223344556677")

            rows = store.load_rows(workbook)
            self.assertEqual(rows[0]["chip_id"], "0011223344556677")

            second = store.next_pending_entry(workbook)
            self.assertIsNotNone(second)
            assert second is not None
            self.assertEqual(second.row, 3)
            self.assertEqual(second.sn, "sn-2")

    def test_legacy_imported_column_does_not_invent_chip_id(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            root = Path(temp_dir)
            workbook = root / "legacy.xlsx"
            from openpyxl import Workbook

            wb = Workbook()
            ws = wb.active
            ws.append(("SN", "LicenseKey", "AppCode", "Device Code", "AppId", "是否导入"))
            ws.append(("sn-1", "lic-1", "app-1", "dev-1", "id-1", "是"))
            wb.save(workbook)
            wb.close()

            store = LingxinWorkbookStore()
            rows = store.load_rows(workbook)
            self.assertEqual(rows[0]["chip_id"], "")
            self.assertEqual(store.next_pending_entry(workbook).row, 2)

    def test_read_config_includes_device_chip_id_even_when_unprovisioned(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=None, usb="")
        completed = __import__("subprocess").CompletedProcess(
            [], 1, stdout="provisioned=0\napp_id=\nsn=\napp_code=\ndevice_code=\n", stderr=""
        )
        with patch("test_tool.mass_tool_support.subprocess.run", return_value=completed), \
             patch("test_tool.mass_tool_support.read_chip_id_via_adb", return_value="8899AABBCCDDEEFF"):
            config = read_lingxin_config_via_adb(Path("adb.exe"), device)
        self.assertEqual(config["chip_id"], "8899AABBCCDDEEFF")
        self.assertEqual(config["provisioned"], "0")

    def test_read_config_replaces_masked_license_with_raw_kv_value(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=7, usb="1-2")
        completed = __import__("subprocess").CompletedProcess(
            [],
            0,
            stdout=(
                "provisioned=1\napp_id=app-id\nlicense=<configured>\n"
                "sn=SN-001\napp_code=app-code\ndevice_code=device-code\n"
            ),
            stderr="",
        )
        raw_values = {
            "user.lingxin.app_id": "app-id",
            "user.lingxin.license": "full-license",
            "user.lingxin.sn": "SN-001",
            "user.lingxin.app_code": "app-code",
            "user.lingxin.device_code": "device-code",
        }
        with patch("test_tool.mass_tool_support.subprocess.run", return_value=completed), \
             patch("test_tool.mass_tool_support.read_chip_id_via_adb", return_value="8899AABBCCDDEEFF"), \
             patch("test_tool.mass_tool_support._read_lingxin_kv_string", side_effect=lambda _a, _d, key, _l: raw_values[key]) as read_raw:
            config = read_lingxin_config_via_adb(Path("adb.exe"), device)

        self.assertEqual(config["license"], "full-license")
        self.assertEqual(config["storage_source"], "factory")
        self.assertEqual(read_raw.call_count, 5)

    def test_read_config_prefers_complete_primary_kv_bundle_over_stale_runtime_cache(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=7, usb="1-2")
        completed = __import__("subprocess").CompletedProcess(
            [],
            0,
            stdout=(
                "provisioned=1\napp_id=app-old\nlicense=license-old\n"
                "sn=SN-OLD\napp_code=code-old\ndevice_code=device-old\n"
            ),
            stderr="",
        )
        primary = {
            "user.lingxin.app_id": "app-new",
            "user.lingxin.license": "license-new",
            "user.lingxin.sn": "SN-NEW",
            "user.lingxin.app_code": "code-new",
            "user.lingxin.device_code": "device-new",
        }

        def read_raw(_adb, _device, key, _log):
            return primary[key]

        with patch("test_tool.mass_tool_support.subprocess.run", return_value=completed), \
             patch("test_tool.mass_tool_support.read_chip_id_via_adb", return_value="8899AABBCCDDEEFF"), \
             patch("test_tool.mass_tool_support._read_lingxin_kv_string", side_effect=read_raw):
            config = read_lingxin_config_via_adb(Path("adb.exe"), device)

        self.assertEqual(
            config,
            {
                "provisioned": "1",
                "app_id": "app-new",
                "license": "license-new",
                "sn": "SN-NEW",
                "app_code": "code-new",
                "device_code": "device-new",
                "chip_id": "8899AABBCCDDEEFF",
                "storage_source": "factory",
            },
        )

    def test_persist_accepts_missing_text_ack_when_full_readback_matches(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=7, usb="1-2")
        entry = LingxinConfigEntry(
            row=2,
            sn="SN-001",
            license_key="license-full-value",
            app_code="app-code-full-value",
            device_code="device-code-1",
            app_id="app-id-1",
        )
        completed = __import__("subprocess").CompletedProcess([], 0, stdout="", stderr="")
        readback = {
            "provisioned": "1",
            "app_id": entry.app_id,
            "license": entry.license_key,
            "sn": entry.sn,
            "app_code": entry.app_code,
            "device_code": entry.device_code,
            "chip_id": "8899AABBCCDDEEFF",
        }
        logs: list[str] = []
        with patch("test_tool.mass_tool_support.run_process", return_value=completed), \
             patch("test_tool.mass_tool_support.read_lingxin_config_via_adb", return_value=readback):
            actual = persist_lingxin_config_via_adb(Path("adb.exe"), device, entry, logs.append)

        self.assertEqual(actual, readback)
        self.assertTrue(any("未返回文本确认" in line for line in logs))
        self.assertTrue(any("license=license-full-value" in line for line in logs))

    def test_persist_surfaces_direct_kv_failure_after_transaction_readback_mismatch(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=7, usb="1-2")
        entry = LingxinConfigEntry(2, "SN-001", "license-want", "code-want", "device-want", "app-want")
        completed = __import__("subprocess").CompletedProcess([], 0, stdout="success", stderr="")
        readback = {
            "provisioned": "1",
            "app_id": "app-got",
            "license": "license-got",
            "sn": entry.sn,
            "app_code": "code-got",
            "device_code": entry.device_code,
            "chip_id": "8899AABBCCDDEEFF",
        }
        logs: list[str] = []
        with patch("test_tool.mass_tool_support.run_process", return_value=completed), \
             patch("test_tool.mass_tool_support.read_lingxin_config_via_adb", return_value=readback), \
             patch(
                 "test_tool.mass_tool_support._persist_lingxin_config_via_kv",
                 side_effect=RuntimeError("factory kv write failed"),
             ):
            with self.assertRaises(RuntimeError) as raised:
                persist_lingxin_config_via_adb(Path("adb.exe"), device, entry, logs.append)

        message = str(raised.exception)
        self.assertEqual("factory kv write failed", message)
        self.assertTrue(any("app_id" in line and "license" in line and "app_code" in line for line in logs))

    def test_persist_falls_back_to_direct_kv_when_old_firmware_keeps_previous_values(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=7, usb="1-2")
        entry = LingxinConfigEntry(2, "SN-NEW", "license-new", "code-new", "device-new", "app-new")
        completed = __import__("subprocess").CompletedProcess([], 0, stdout="", stderr="")
        stale = {
            "provisioned": "1",
            "app_id": "app-old",
            "license": "<configured>",
            "sn": "SN-OLD",
            "app_code": "code-old",
            "device_code": "device-old",
            "chip_id": "8899AABBCCDDEEFF",
        }
        fallback = {
            "provisioned": "1",
            "app_id": entry.app_id,
            "license": entry.license_key,
            "sn": entry.sn,
            "app_code": entry.app_code,
            "device_code": entry.device_code,
            "chip_id": "8899AABBCCDDEEFF",
        }
        logs: list[str] = []
        with patch("test_tool.mass_tool_support.run_process", return_value=completed), \
             patch("test_tool.mass_tool_support.read_lingxin_config_via_adb", return_value=stale), \
             patch("test_tool.mass_tool_support._persist_lingxin_config_via_kv", return_value=fallback) as direct:
            actual = persist_lingxin_config_via_adb(Path("adb.exe"), device, entry, logs.append)

        self.assertEqual(actual, fallback)
        direct.assert_called_once_with(Path("adb.exe"), device, entry, logs.append)
        self.assertTrue(any("工厂 KV" in line for line in logs))

    def test_persist_accepts_masked_license_without_reboot_or_compatibility_fallback(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=7, usb="1-2")
        entry = LingxinConfigEntry(2, "SN-NEW", "license-new", "code-new", "device-new", "app-new")
        completed = __import__("subprocess").CompletedProcess([], 0, stdout="success", stderr="")
        readback = {
            "provisioned": "1",
            "app_id": entry.app_id,
            "license": "<configured>",
            "sn": entry.sn,
            "app_code": entry.app_code,
            "device_code": entry.device_code,
            "chip_id": "8899AABBCCDDEEFF",
        }
        commands: list[list[str]] = []

        def fake_run(args, _log, **_kwargs):
            commands.append(args)
            if args[-4:-1] == ["kv", "get", "string"]:
                return __import__("subprocess").CompletedProcess(
                    args, 0, stdout=f"flash get {args[-1]}:{entry.license_key} success\n", stderr=""
                )
            return completed

        with patch("test_tool.mass_tool_support.run_process", side_effect=fake_run), \
             patch("test_tool.mass_tool_support.read_lingxin_config_via_adb", return_value=readback), \
             patch("test_tool.mass_tool_support._persist_lingxin_config_via_kv") as compatibility:
            actual = persist_lingxin_config_via_adb(Path("adb.exe"), device, entry, lambda _line: None)

        compatibility.assert_not_called()
        self.assertEqual(actual["license"], entry.license_key)
        self.assertFalse(any("reboot" in command for command in commands))

    def test_direct_kv_write_plan_uses_only_factory_namespace_transactionally(self) -> None:
        entry = LingxinConfigEntry(2, "SN-NEW", "license-new", "code-new", "device-new", "app-new")

        plan = support._lingxin_kv_write_plan(entry)

        self.assertEqual(plan[0], ("int", "user.lingxin.provisioned", "0"))
        self.assertEqual(plan[-1], ("int", "user.lingxin.provisioned", "1"))
        expected_strings = {
            ("string", "user.lingxin.app_id", "app-new"),
            ("string", "user.lingxin.license", "license-new"),
            ("string", "user.lingxin.sn", "SN-NEW"),
            ("string", "user.lingxin.app_code", "code-new"),
            ("string", "user.lingxin.device_code", "device-new"),
        }
        self.assertEqual(set(plan[1:-1]), expected_strings)

    def test_read_config_never_falls_back_to_legacy_namespace(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=7, usb="1-2")
        completed = __import__("subprocess").CompletedProcess(
            [], 0,
            stdout=(
                "provisioned=1\napp_id=app-id\nlicense=<configured>\n"
                "sn=SN-001\napp_code=app-code\ndevice_code=device-code\n"
            ),
            stderr="",
        )
        reads: list[str] = []

        def missing_factory(_adb, _device, key, _log):
            reads.append(key)
            raise RuntimeError(f"{key} missing")

        with patch("test_tool.mass_tool_support.subprocess.run", return_value=completed), \
             patch("test_tool.mass_tool_support._read_lingxin_kv_string", side_effect=missing_factory):
            with self.assertRaisesRegex(RuntimeError, "设备灵芯工厂 KV 不完整"):
                read_lingxin_config_via_adb(Path("adb.exe"), device)

        self.assertEqual(
            reads,
            [
                "user.lingxin.app_id",
                "user.lingxin.license",
                "user.lingxin.sn",
                "user.lingxin.app_code",
                "user.lingxin.device_code",
            ],
        )

    def test_parse_kv_get_returns_full_unmasked_value(self) -> None:
        output = "flash get user.lingxin.license:full-license-value success\r\n"
        self.assertEqual(
            support._parse_kv_get_output(output, "user.lingxin.license"),
            "full-license-value",
        )

    def test_direct_kv_fallback_verifies_values_and_accepts_masked_license(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=7, usb="1-2")
        entry = LingxinConfigEntry(2, "SN-NEW", "license-new", "code-new", "device-new", "app-new")
        wanted = {key: value for kind, key, value in support._lingxin_kv_write_plan(entry) if kind == "string"}
        commands: list[list[str]] = []

        def fake_run(args, _log, **_kwargs):
            commands.append(args)
            if "get" in args:
                key = args[-1]
                output = f"flash get {key}:{wanted.get(key, '1')} success\n"
            elif args[-2:] == ["lingxin", "config-reload"]:
                output = "Lingxin config reload success\n"
            else:
                output = "success\n"
            return __import__("subprocess").CompletedProcess(args, 0, stdout=output, stderr="")

        masked_readback = {
            "provisioned": "1",
            "app_id": entry.app_id,
            "license": "<configured>",
            "sn": entry.sn,
            "app_code": entry.app_code,
            "device_code": entry.device_code,
            "chip_id": "8899AABBCCDDEEFF",
        }
        with patch("test_tool.mass_tool_support.run_process", side_effect=fake_run), \
             patch("test_tool.mass_tool_support.read_chip_id_via_adb", return_value="8899AABBCCDDEEFF"), \
             patch("test_tool.mass_tool_support.read_lingxin_config_via_adb", return_value=masked_readback):
            actual = support._persist_lingxin_config_via_kv(
                Path("adb.exe"), device, entry, lambda _line: None
            )

        self.assertEqual(actual["license"], "license-new")
        self.assertEqual(actual["sn"], "SN-NEW")
        set_commands = [command for command in commands if "set" in command]
        self.assertEqual(set_commands[0][-3:], ["int", "user.lingxin.provisioned", "0"])
        self.assertEqual(set_commands[-1][-3:], ["int", "user.lingxin.provisioned", "1"])
        self.assertTrue(any(command[-2:] == ["lingxin", "config-reload"] for command in commands))
        self.assertFalse(any("reboot" in command for command in commands))

    def test_direct_kv_fallback_stops_before_commit_when_raw_readback_differs(self) -> None:
        device = AdbDevice(serial="SERIAL", state="device", transport_id=None, usb="")
        entry = LingxinConfigEntry(2, "SN-NEW", "license-new", "code-new", "device-new", "app-new")
        commands: list[list[str]] = []

        def fake_run(args, _log, **_kwargs):
            commands.append(args)
            output = ""
            if "get" in args:
                key = args[-1]
                output = f"flash get {key}:WRONG success\n"
            return __import__("subprocess").CompletedProcess(args, 0, stdout=output, stderr="")

        with patch("test_tool.mass_tool_support.run_process", side_effect=fake_run):
            with self.assertRaisesRegex(RuntimeError, "工厂 KV 回读校验失败"):
                support._persist_lingxin_config_via_kv(
                    Path("adb.exe"), device, entry, lambda _line: None
                )

        commit = [command for command in commands if command[-3:] == ["int", "user.lingxin.provisioned", "1"]]
        self.assertEqual(commit, [])


class SummarySelfCheckTest(unittest.TestCase):
    def test_healthy_snapshot_passes_without_claiming_physical_actions(self) -> None:
        report = evaluate_summary_snapshot({
            "running": True,
            "error": "",
            "board": {"board": "arcs_mini_v2_1", "actuators": "ready", "servos": "disabled-by-default"},
            "power": {"millivolt": 4010, "battery": "discharging"},
            "touches": {"PA09": {"status": 0}, "PA13": {"status": 0}},
            "mpu": {"status": 0, "who": "0x68"},
            "nfc": {"status": 0, "ic": "FM17660"},
            "tdoa": {"valid": False},
            "netcfg": {"wifi_connected": True},
            "mic_peaks": {"mic1": 1800, "mic2": 0},
        }, selected=("communication", "board", "actuators", "servo_safe", "touch_left",
                     "touch_right", "imu", "nfc", "battery", "network", "mic1"))
        self.assertEqual("通过", report["overall"])
        self.assertEqual("通过", report["checks"]["基础通信"])
        self.assertEqual("通过", report["checks"]["固件版型"])
        self.assertEqual("通过", report["checks"]["执行器驱动初始化"])
        self.assertEqual("通过", report["checks"]["舵机默认安全状态"])
        self.assertEqual("通过（峰值 1800）", report["checks"]["MIC1"])
        self.assertNotIn("MIC2", report["checks"])

    def test_missing_imu_fails_but_missing_battery_only_warns(self) -> None:
        report = evaluate_summary_snapshot({
            "running": True,
            "error": "",
            "board": {"board": "arcs_mini_v2_1", "actuators": "ready", "servos": "disabled-by-default"},
            "power": {"millivolt": 0, "battery": "no-battery"},
            "touches": {"PA09": {"status": 0}, "PA13": {"status": 0}},
            "mpu": {"status": -1},
            "nfc": {"status": 0},
        }, selected=("communication", "board", "actuators", "servo_safe", "imu", "battery"))
        self.assertEqual("失败", report["overall"])
        self.assertEqual("失败", report["checks"]["IMU"])
        self.assertEqual("警告", report["checks"]["电池"])

    def test_mic1_and_mic2_are_independent_selectable_checks(self) -> None:
        snapshot = {
            "running": True,
            "error": "",
            "mic_peaks": {"mic1": 2200, "mic2": 18},
        }
        first = evaluate_summary_snapshot(snapshot, selected=("communication", "mic1"))
        second = evaluate_summary_snapshot(snapshot, selected=("communication", "mic2"))

        self.assertEqual("通过", first["overall"])
        self.assertEqual("通过（峰值 2200）", first["checks"]["MIC1"])
        self.assertNotIn("MIC2", first["checks"])
        self.assertEqual("失败", second["overall"])
        self.assertEqual("失败（峰值 18，请对 MIC2 说话或拍手）", second["checks"]["MIC2"])
        self.assertNotIn("MIC1", second["checks"])


class SelfTestTemplateStoreTest(unittest.TestCase):
    def test_named_template_round_trip_and_delete(self) -> None:
        self.assertTrue(hasattr(support, "SelfTestTemplateStore"))
        with tempfile.TemporaryDirectory() as temp_dir:
            path = Path(temp_dir) / "selftest_templates.json"
            store = support.SelfTestTemplateStore(path)
            selected = ("communication", "board", "mic1")

            store.save("单麦基础测试", selected)
            self.assertEqual(store.load()["单麦基础测试"], list(selected))
            store.delete("单麦基础测试")
            self.assertEqual(store.load(), {})

    def test_template_rejects_unknown_items_and_empty_names(self) -> None:
        self.assertTrue(hasattr(support, "SelfTestTemplateStore"))
        with tempfile.TemporaryDirectory() as temp_dir:
            store = support.SelfTestTemplateStore(Path(temp_dir) / "templates.json")
            with self.assertRaisesRegex(ValueError, "模板名称"):
                store.save("  ", ("mic1",))
            with self.assertRaisesRegex(ValueError, "未知自测项目"):
                store.save("错误模板", ("mic3",))


if __name__ == "__main__":
    unittest.main()
