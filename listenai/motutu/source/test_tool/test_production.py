import hashlib
import json
import subprocess
import tempfile
import unittest
import importlib.util
from pathlib import Path
from unittest.mock import patch

from test_tool import mass_tool_support as s
from openpyxl import Workbook, load_workbook


def make_book(path):
    wb = Workbook()
    wb.active.append(["SN", "LicenseKey", "AppCode", "Device Code", "AppId", "ChipID"])
    wb.active.append(["SN-A", "license-a", "app-a", "code-a", "id-a", ""])
    wb.active.append(["SN-B", "license-b", "app-b", "code-b", "id-b", ""])
    wb.save(path)
    wb.close()


class ProductionStorageTest(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(importlib.util.find_spec("test_tool.production_store"), "缺少持久授权事务")
        from test_tool.production_store import BindingStore, ProductionStore
        self.BindingStore, self.ProductionStore = BindingStore, ProductionStore
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.book = self.root / "auth.xlsx"
        make_book(self.book)

    def test_reservation_survives_restart_and_does_not_consume_another_sn(self):
        first = self.BindingStore(self.book).reserve("0011223344556677")
        again = self.BindingStore(self.book).reserve("0011223344556677")
        other = self.BindingStore(self.book).reserve("0011223344556688")
        self.assertEqual((first.sn, again.sn, other.sn), ("SN-A", "SN-A", "SN-B"))

    def test_excel_sync_failure_preserves_verified_binding(self):
        store = self.BindingStore(self.book)
        entry = store.reserve("0011223344556677")
        store.verified(entry, "0011223344556677")
        with patch("test_tool.production_store.os.replace", side_effect=PermissionError("Excel opened")):
            with self.assertRaises(PermissionError):
                store.complete(entry, "0011223344556677")
        self.assertEqual(store.lookup("0011223344556677")["state"], "VERIFIED")
        self.assertEqual(store.reserve("0011223344556677").sn, "SN-A")
        store.complete(entry, "0011223344556677")
        wb = load_workbook(self.book)
        self.assertEqual(wb.active["F2"].value, "0011223344556677")
        wb.close()


class ProductionFlowTest(ProductionStorageTest):
    def setUp(self):
        super().setUp()
        self.assertIsNotNone(importlib.util.find_spec("test_tool.production_flow"), "缺少三步量产引擎")
        from test_tool.production_flow import ProductionFlow
        from test_tool.production_store import ProductionStore
        self.Flow, self.Store = ProductionFlow, ProductionStore

    def test_manual_confirmation_does_not_override_warning(self):
        with tempfile.TemporaryDirectory() as tmp:
            store = self.Store(Path(tmp) / "trace.db")
            run = store.start("0011223344556677", {"batch": "B1"})
            report = s.evaluate_summary_snapshot({"running": True}, ("rgb_manual", "network"))
            report.update(kv_fingerprint="expected", firmware_version="v2.6.1-test")
            store.finish(run, "PENDING", report)
            class SameBoard:
                def identity(self): return "0011223344556677"
                def final_state(self): return {"kv_fingerprint": "expected", "version": "v2.6.1-test"}
            flow = self.Flow(store, SameBoard(), lambda *e: None)
            status, report = flow.confirm_manual(run, {"rgb_manual": "通过"})
            self.assertEqual(status, "PENDING")
            self.assertEqual(report["checks"]["网络"], "警告")
            with self.assertRaises(ValueError):
                flow.confirm_manual(run, {"network": "通过"})

    def test_manual_release_rejects_cleared_kv_or_changed_firmware(self):
        for field in ("kv_fingerprint", "version"):
            with self.subTest(field=field), tempfile.TemporaryDirectory() as tmp:
                store = self.Store(Path(tmp) / "trace.db")
                run = store.start("0011223344556677", {})
                report = s.evaluate_summary_snapshot({"running": True}, ("rgb_manual",))
                report.update(kv_fingerprint="expected", firmware_version="v2.6.1-test")
                store.finish(run, "PENDING", report)
                class ChangedBoard:
                    def identity(self): return "0011223344556677"
                    def final_state(self):
                        return {"kv_fingerprint": "expected", "version": "v2.6.1-test", field: "changed"}
                flow = self.Flow(store, ChangedBoard(), lambda *e: None)
                with self.assertRaisesRegex(RuntimeError, "复核"):
                    flow.confirm_manual(run, {"rgb_manual": "通过"})
                self.assertEqual(store.runs()[0]["status"], "PENDING")

    def test_manual_confirmation_records_identity_guard(self):
        with tempfile.TemporaryDirectory() as tmp:
            store = self.Store(Path(tmp) / "trace.db")
            run = store.start("0011223344556677", {"batch": "B1"})
            store.finish(run, "PENDING", s.evaluate_summary_snapshot({"running": True}, ("rgb_manual",)))
            class OtherBoard:
                def identity(self): return "0011223344556688"
            flow = self.Flow(store, OtherBoard(), lambda *e: None)
            with self.assertRaisesRegex(RuntimeError, "设备"):
                flow.confirm_manual(run, {"rgb_manual": "通过"})

    def test_simultaneous_reservations_never_allocate_same_sn(self):
        from concurrent.futures import ThreadPoolExecutor
        with ThreadPoolExecutor(max_workers=2) as pool:
            results = list(pool.map(lambda chip: self.BindingStore(self.book).reserve(chip).sn,
                                    ("0011223344556677", "0011223344556688")))
        self.assertEqual(set(results), {"SN-A", "SN-B"})

    def test_inventory_distinguishes_reserved_and_complete(self):
        store = self.BindingStore(self.book)
        entry = store.reserve("0011223344556677")
        self.assertTrue(hasattr(store, "records"))
        self.assertEqual(store.records()[0]["state"], "RESERVED")
        store.verified(entry, "0011223344556677")
        store.complete(entry, "0011223344556677")
        self.assertEqual(store.records()[0]["state"], "COMPLETE")

    def test_failed_kv_retry_reuses_authorization_without_flashing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            book = root / "auth.xlsx"
            make_book(book)
            calls = []
            class Hardware:
                fail = True
                def identity(self): return "0011223344556677"
                def application_version(self): return "v2.6.1-test"
                def flash(self, log):
                    raise AssertionError("stage 2 must never flash")
                def provision(self, entry, log):
                    calls.append(entry.sn)
                    if self.fail: raise RuntimeError("KV readback failed")
                    return {"chip_id": "0011223344556677", "provisioned": "1", "sn": entry.sn,
                            "license": entry.license_key, "app_code": entry.app_code, "device_code": entry.device_code, "app_id": entry.app_id}
                def test(self, selected, duration, progress):
                    calls.append((tuple(selected), duration))
                    return {"running": True, "error": ""}
            hardware = Hardware()
            store = self.Store(root / "trace.db")
            flow = self.Flow(store, hardware, lambda *args: None)
            config = {"batch": "batch", "station": "s1", "operator": "op", "selected": ["communication"], "duration_seconds": 5}
            failed = flow.run(book, config)
            self.assertEqual(failed["status"], "FAIL")
            self.assertEqual(calls, ["SN-A"])
            hardware.fail = False
            passed = flow.run(book, config)
            self.assertEqual(passed["status"], "PROVISIONED")
            self.assertEqual(calls, ["SN-A", "SN-A"])
            self.assertEqual(store.yield_summary()["devices"], 0)

    def test_changed_credentials_and_duplicate_sn_fail_before_write(self):
        store = self.BindingStore(self.book)
        store.reserve("0011223344556677")
        wb = load_workbook(self.book)
        wb.active["B2"] = "changed"
        wb.save(self.book)
        wb.close()
        with self.assertRaisesRegex(ValueError, "变更"):
            store.reserve("0011223344556677")

    def test_yield_counts_devices_not_retries_and_pending_not_pass(self):
        store = self.ProductionStore(self.root / "trace.db")
        for chip, status in (("0011223344556677", "FAIL"), ("0011223344556677", "PASS"),
                             ("0011223344556688", "PASS"), ("0011223344556699", "PENDING")):
            run = store.start(chip, {"batch": "B1", "station": "S1", "operator": "test"})
            store.finish(run, status)
        report = store.yield_summary("B1")
        self.assertEqual(report["devices"], 3)
        self.assertEqual(report["attempts"], 4)
        self.assertAlmostEqual(report["first_pass_yield"], 1 / 3)
        self.assertAlmostEqual(report["final_yield"], 2 / 3)
        self.assertEqual(report["pending"], 1)
        self.assertEqual(store.yield_summary("empty")["final_yield"], None)
        target = self.root / "yield.xlsx"
        store.export(target, "B1")
        wb = load_workbook(target, data_only=True)
        self.assertEqual(wb["运行明细"].max_row, 5)
        self.assertIn("良率汇总", wb.sheetnames)
        wb.close()


class ProductionGuardsTest(unittest.TestCase):
    def test_changed_identity_in_prewrite_config_never_writes_credentials(self):
        from test_tool.production_flow import write_bound_config
        entry = s.LingxinConfigEntry(2, "SN-A", "lic", "app", "code", "id")
        with patch.object(s, "read_chip_id_via_adb", return_value="0011223344556677"), \
             patch.object(s, "read_lingxin_config_via_adb", return_value={"chip_id": "0011223344556688", "provisioned": "0"}), \
             patch.object(s, "persist_lingxin_config_via_adb", side_effect=AssertionError("wrong board written")):
            with self.assertRaisesRegex(RuntimeError, "设备.*切换|身份"):
                write_bound_config(Path("adb"), None, "0011223344556677", entry, lambda _: None)

    def test_md5_success_requires_application_readback(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary = root / "app.bin"
            binary.write_bytes(b"verified firmware")
            lpk = s.create_lpk([{"name": "app", "addr": "0x600000", "path": str(binary)}], root / "test.lpk")
            device = s.AdbDevice("BOOT-0011223344556677", "device", 1, "usb1")
            commands = []
            def run(args, *a, **kw):
                commands.append(args)
                return subprocess.CompletedProcess(args, 0, hashlib.md5(binary.read_bytes()).hexdigest(), "")
            with patch.object(s, "ensure_adb_sync_available"), \
                 patch.object(s, "run_process", side_effect=run), \
                 patch.object(s.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "", "")), \
                 patch.object(s, "wait_for_application", side_effect=RuntimeError("应用未启动")):
                with self.assertRaisesRegex(RuntimeError, "应用未启动"):
                    s.flash_lpk_via_adb(lpk, Path("adb"), device, lambda x: None)
            self.assertEqual(commands[-1][-2:], ["md5sum", "/RAW/NAND/600000/11"])

    def test_existing_config_is_reused_and_independently_verified(self):
        from test_tool.production_flow import write_bound_config
        entry = s.LingxinConfigEntry(2, "SN-A", "lic", "app", "code", "id")
        cfg = {"chip_id": "0011223344556677", "provisioned": "1", "sn": "SN-A", "license": "lic", "app_code": "app", "device_code": "code", "app_id": "id"}
        with patch.object(s, "read_chip_id_via_adb", return_value=cfg["chip_id"]), \
             patch.object(s, "read_lingxin_config_via_adb", side_effect=[cfg, {**cfg, "sn": "wrong"}]), \
             patch.object(s, "persist_lingxin_config_via_adb", side_effect=AssertionError("重复写入")):
            with self.assertRaisesRegex(RuntimeError, "独立回读"):
                write_bound_config(Path("adb"), None, cfg["chip_id"], entry, lambda x: None)

    def test_process_lease_rejects_second_writer(self):
        from test_tool import production_store as store
        self.assertTrue(hasattr(store, "OperatorLease"), "缺少跨进程写互斥")
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "operator.lock"
            with store.OperatorLease(path):
                with self.assertRaises(RuntimeError):
                    with store.OperatorLease(path):
                        self.fail("不应有两个写入工具实例")
            with store.OperatorLease(path):
                pass

    def test_restart_marks_abandoned_run_incomplete(self):
        from test_tool.production_store import ProductionStore
        with tempfile.TemporaryDirectory() as tmp:
            store = ProductionStore(Path(tmp) / "trace.db")
            run = store.start("0011223344556677", {})
            self.assertTrue(hasattr(store, "recover_interrupted"), "缺少异常退出恢复")
            store.recover_interrupted()
            self.assertEqual(store.runs()[0]["status"], "INTERRUPTED")
            self.assertEqual(store.yield_summary()["final_pass"], 0)

    def test_reboot_selection_rejects_other_chip(self):
        self.assertTrue(hasattr(s, "wait_for_application"), "下载后缺少应用身份回读")
        other = s.AdbDevice("app-other", "device", 2, "")
        with patch.object(s, "list_adb_devices", return_value=[other]), \
             patch.object(s, "read_chip_id_via_adb", return_value="0011223344556688"):
            with self.assertRaisesRegex(RuntimeError, "应用"):
                s.wait_for_application(Path("adb"), "0011223344556677", lambda x: None, timeout=0.02)

    def test_manual_pass_cannot_override_failed_automatic_check(self):
        report = s.evaluate_summary_snapshot({}, ("communication", "rgb_manual"), manual_results={"rgb_manual": "通过", "communication": "通过"})
        self.assertEqual(report["overall"], "失败")
    def test_warning_and_manual_pending_never_pass(self):
        for items in (("battery",), ("network",), ("rgb_manual",), ()):
            with self.subTest(items=items):
                self.assertNotEqual(s.evaluate_summary_snapshot({}, items)["overall"], "通过")
        self.assertNotEqual(s.evaluate_summary_snapshot({"running": False, "mic_peaks": {"mic1": 2000}}, ("mic1",))["overall"], "通过")

    def test_templates_keep_duration_and_read_legacy(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "templates.json"
            path.write_text(json.dumps({"templates": {"old": ["mic1"]}}), encoding="utf-8")
            store = s.SelfTestTemplateStore(path)
            self.assertTrue(hasattr(store, "load_profiles"), "模板还不能保存时长")
            self.assertEqual(store.load_profiles()["old"]["duration_seconds"], 20)
            store.save("new", ("mic2",), duration_seconds=5)
            self.assertEqual(store.load_profiles()["new"], {"items": ["mic2"], "duration_seconds": 5})
            with self.assertRaises(ValueError):
                store.save("bad", ("mic1",), duration_seconds=7)

    def test_push_without_matching_device_md5_does_not_complete(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            binary = tmp / "app.bin"
            binary.write_bytes(b"firmware-test")
            lpk = s.create_lpk([{"name": "app", "addr": "0x600000", "path": str(binary)}], tmp / "fw.lpk")
            device = s.AdbDevice("BOOT-0011223344556677", "device", 1, "usb1")
            progress = []
            def run(args, *a, **kw):
                return subprocess.CompletedProcess(args, 0, "0" * 32 if "md5sum" in args else "pushed", "")
            with patch.object(s, "ensure_boot_device", return_value=device), \
                 patch.object(s, "ensure_adb_sync_available"), \
                 patch.object(s, "run_process", side_effect=run), \
                 patch.object(s.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "", "")):
                with self.assertRaisesRegex(RuntimeError, "MD5"):
                    s.flash_lpk_via_adb(lpk, Path("adb"), device, lambda x: None, progress=progress.append)
            self.assertFalse(any(x["percent"] == 100 for x in progress))


if __name__ == "__main__":
    unittest.main()
