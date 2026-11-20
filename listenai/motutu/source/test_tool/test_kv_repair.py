"""Repair must restore an exact identity, never silently allocate another row."""
import importlib.util
import tempfile
import subprocess
import unittest
from pathlib import Path
from unittest.mock import patch

from openpyxl import Workbook, load_workbook
from test_tool.production_store import BindingStore, ProductionStore
from test_tool import mass_tool_support as support

CHIP = "63180B1A143BD59D"
OTHER = "63180B1A553CD59D"


def book(path, rows, sheet="设备"):
    wb = Workbook()
    wb.active.title = sheet
    wb.active.append(["SN", "LicenseKey", "AppCode", "Device Code", "AppId", "ChipID"])
    for sn, chip in rows:
        wb.active.append([sn, "license-" + sn, "app", "code-" + sn, "id", chip])
    wb.save(path)
    wb.close()
    return path


class Board:
    def __init__(self, chip=CHIP, values=None):
        self.chip = chip
        self.values = values or {}
        self.writes = []
        self.marker = "1"

    def identity(self):
        return self.chip

    def inspect(self):
        return {"chip_id": self.chip, "read_errors": {}, **self.values}

    def write(self, entry, log):
        self.writes.append(entry.sn)
        self.values = dict(sn=entry.sn, license=entry.license_key, app_code=entry.app_code,
                           device_code=entry.device_code, app_id=entry.app_id, provisioned=self.marker)

    def runtime(self):
        return {"chip_id": self.chip, "provisioned": "0", **dict.fromkeys(("sn", "license", "app_code", "device_code", "app_id"), ""), **self.values}


class RepairTest(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(importlib.util.find_spec("test_tool.kv_repair"), "缺少KV目录查询与补录服务")
        from test_tool import kv_repair
        self.m = kv_repair
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.history = self.root / "history"
        self.history.mkdir()
        self.trace = ProductionStore(self.root / "production.sqlite3")

    def test_lookup_is_read_only_and_reports_actual_row(self):
        p = book(self.history / "08.xlsx", [("A", CHIP), ("B", OTHER)])
        before = p.read_bytes()
        q = self.m.search(self.history, CHIP.lower())
        self.assertEqual([(r.path, r.sheet, r.entry.row, r.entry.sn) for r in q.matches], [(p, "设备", 2, "A")])
        self.assertEqual(p.read_bytes(), before)
        self.assertFalse(p.with_suffix(".xlsx.bindings.sqlite3").exists())

    def test_empty_directory_never_defaults_to_process_working_directory(self):
        with self.assertRaisesRegex(ValueError, "目录"):
            self.m.search("", CHIP)

    def test_subdirectories_opt_in_and_historical_chip_requires_explicit_record(self):
        current = book(self.history / "now.xlsx", [("A", CHIP)])
        sub = self.history / "after"; sub.mkdir()
        book(sub / "old.xlsx", [("B", CHIP)])
        self.assertFalse(self.m.search(self.history, CHIP).error)
        q = self.m.search(self.history, CHIP, recursive=True)
        self.assertIn("多套", q.warning)
        self.assertEqual(len(q.matches), 2)
        selected = next(r for r in q.matches if r.path == current)
        board = Board()
        self.m.write_selected(q, selected, board, self.trace)
        self.assertEqual(board.writes, ["A"])

    def test_identical_copies_can_be_selected_but_other_chip_same_sn_blocks(self):
        book(self.history / "a.xlsx", [("A", CHIP)])
        book(self.history / "copy.xlsx", [("A", CHIP)])
        self.assertEqual(len(self.m.search(self.history, CHIP).matches), 2)
        book(self.history / "other.xlsx", [("A", OTHER)])
        self.assertIn("冲突", self.m.search(self.history, CHIP).error)

    def test_blank_excel_reserved_row_can_be_found_by_chip(self):
        p = book(self.history / "a.xlsx", [("A", "")])
        BindingStore(p).reserve(CHIP)
        q = self.m.search(self.history, CHIP)
        self.assertEqual(q.matches[0].entry.row, 2)
        self.assertEqual(q.matches[0].state, "RESERVED")

    def test_corrupt_workbook_blocks_fallback_instead_of_becoming_not_found(self):
        (self.history / "broken.xlsx").write_bytes(b"broken")
        fallback = book(self.root / "new.xlsx", [("N", "")])
        q = self.m.search(self.history, CHIP, fallback=fallback)
        self.assertTrue(q.error)
        self.assertEqual(q.candidates, [])

    def test_missing_chip_offers_only_unallocated_fallback_rows(self):
        book(self.history / "a.xlsx", [("A", OTHER)])
        fallback = book(self.root / "new.xlsx", [("X", ""), ("N", "")])
        BindingStore(fallback).reserve("1111222233334444")
        q = self.m.search(self.history, CHIP, fallback=fallback)
        self.assertEqual([(r.entry.row, r.entry.sn) for r in q.candidates], [(3, "N")])
        board = Board()
        result = self.m.write_selected(q, q.candidates[0], board, self.trace)
        self.assertEqual(board.writes, ["N"])
        self.assertEqual(result["status"], "PROVISIONED")
        wb = load_workbook(fallback); self.assertEqual(wb.active["F3"].value, CHIP); wb.close()

    def test_repair_rewrites_existing_row_and_never_consumes_empty_row(self):
        p = book(self.history / "08.xlsx", [("A", CHIP), ("N", "")])
        q = self.m.search(self.history, CHIP)
        board = Board()
        result = self.m.write_selected(q, q.matches[0], board, self.trace)
        self.assertEqual(board.writes, ["A"])
        self.assertEqual(result["row"], 2)
        self.assertEqual(BindingStore(p).lookup(CHIP)["sn"], "A")
        wb = load_workbook(p); self.assertIsNone(wb.active["F3"].value); wb.close()
        self.assertNotIn("license-A", str(self.trace.runs()))
        self.assertEqual(self.trace.yield_summary()["devices"], 0, "补录不应污染设备测试良率")

    def test_changed_identity_or_partial_different_sn_never_writes(self):
        book(self.history / "08.xlsx", [("A", CHIP)])
        q = self.m.search(self.history, CHIP)
        for board in (Board(OTHER), Board(values={"sn": "WRONG", "provisioned": "0"})):
            with self.assertRaises(RuntimeError):
                self.m.write_selected(q, q.matches[0], board, self.trace)
            self.assertEqual(board.writes, [])

    def test_changed_source_after_lookup_rejected_before_device_write(self):
        p = book(self.history / "08.xlsx", [("A", CHIP)])
        q = self.m.search(self.history, CHIP)
        book(p, [("B", CHIP)])
        board = Board()
        with self.assertRaisesRegex(RuntimeError, "变化|变更"):
            self.m.write_selected(q, q.matches[0], board, self.trace)
        self.assertEqual(board.writes, [])

    def test_source_changed_during_identity_check_never_writes(self):
        p = book(self.history / "08.xlsx", [("A", CHIP)])
        q = self.m.search(self.history, CHIP)
        board = Board()
        calls = 0
        def identity():
            nonlocal calls
            calls += 1
            if calls == 2:
                wb = load_workbook(p)
                wb.active.append(["B", "license-A", "app", "code-B", "id", OTHER])
                wb.save(p); wb.close()
            return CHIP
        board.identity = identity
        with self.assertRaises(RuntimeError):
            self.m.write_selected(q, q.matches[0], board, self.trace)
        self.assertEqual(board.writes, [])

    def test_new_history_match_prevents_fallback_allocation(self):
        fallback = book(self.root / "new.xlsx", [("N", "")])
        q = self.m.search(self.history, CHIP, fallback=fallback)
        book(self.history / "arrived.xlsx", [("A", CHIP)])
        board = Board()
        with self.assertRaises(RuntimeError):
            self.m.write_selected(q, q.candidates[0], board, self.trace)
        self.assertEqual(board.writes, [])

    def test_history_arriving_after_new_row_claim_cannot_be_treated_as_reviewed_history(self):
        fallback = book(self.root / "new.xlsx", [("N", "")])
        q = self.m.search(self.history, CHIP, fallback=fallback)
        original = BindingStore.reserve_exact
        def reserve(store, *args, **kwargs):
            result = original(store, *args, **kwargs)
            book(self.history / "arrived.xlsx", [("ORIGINAL", CHIP)])
            return result
        board = Board()
        with patch.object(BindingStore, "reserve_exact", reserve):
            with self.assertRaises(RuntimeError):
                self.m.write_selected(q, q.candidates[0], board, self.trace)
        self.assertEqual(board.writes, [])

    def test_failed_marker_readback_preserves_reserved_row_without_excel_backfill(self):
        fallback = book(self.root / "new.xlsx", [("N", "")])
        q = self.m.search(self.history, CHIP, fallback=fallback)
        board = Board(); board.marker = "0"
        with self.assertRaises(RuntimeError):
            self.m.write_selected(q, q.candidates[0], board, self.trace)
        self.assertEqual(BindingStore(fallback).lookup(CHIP)["state"], "RESERVED")
        wb = load_workbook(fallback); self.assertIsNone(wb.active["F2"].value); wb.close()
        self.assertEqual(self.trace.runs()[-1]["status"], "FAIL")

    def test_blank_raw_reads_cannot_hide_existing_or_truncated_runtime_for_new_allocation(self):
        fallback = book(self.root / "new.xlsx", [("N", "")])
        q = self.m.search(self.history, CHIP, fallback=fallback)
        for runtime in ({"chip_id": CHIP, "provisioned": "0"},
                        {"chip_id": CHIP, "provisioned": "1", "sn": "OLD", "license": "OLD", "app_id": "OLD", "app_code": "OLD", "device_code": "OLD"}):
            board = Board();board.runtime = lambda: runtime
            with self.assertRaises(RuntimeError):
                self.m.write_selected(q, q.candidates[0], board, self.trace)
            self.assertEqual(board.writes, [])

    def test_excel_save_failure_does_not_lose_verified_identity(self):
        fallback = book(self.root / "new.xlsx", [("N", "")])
        q = self.m.search(self.history, CHIP, fallback=fallback)
        with patch("test_tool.production_store.os.replace", side_effect=PermissionError("locked")):
            with self.assertRaisesRegex(RuntimeError, "Excel"):
                self.m.write_selected(q, q.candidates[0], Board(), self.trace)
        self.assertEqual(BindingStore(fallback).lookup(CHIP)["state"], "VERIFIED")

    def test_nonactive_sheet_is_located_and_backfilled_without_touching_cover(self):
        p = book(self.history / "a.xlsx", [("A", "")])
        wb = load_workbook(p); wb.create_sheet("说明", 0); wb.active = 0; wb.save(p); wb.close()
        q = self.m.search(self.history, CHIP, fallback=p)
        result = self.m.write_selected(q, q.candidates[0], Board(), self.trace)
        self.assertEqual(result["sheet"], "设备")
        wb = load_workbook(p); self.assertEqual(wb["设备"]["F2"].value, CHIP); self.assertIsNone(wb["说明"]["A1"].value); wb.close()

    def test_verify_is_read_only_and_requires_persisted_marker(self):
        p = book(self.history / "a.xlsx", [("A", CHIP)])
        q = self.m.search(self.history, CHIP); selected = q.matches[0]
        board = Board(); board.write(selected.entry, lambda _: None)
        before = p.read_bytes()
        self.m.verify_selected(q, selected, board, self.trace)
        self.assertEqual(self.trace.runs()[-1]["report"]["power_cycle_status"], "OPERATOR_CONFIRMED_PASS")
        self.assertEqual(self.trace.yield_summary()["devices"], 0)
        board.values["provisioned"] = "0"
        with self.assertRaises(RuntimeError):self.m.verify_selected(q, selected, board)
        self.assertEqual(p.read_bytes(), before)

    def test_adapter_does_not_replace_wrong_runtime_fields_with_good_flash_values(self):
        p = book(self.history / "a.xlsx", [("A", CHIP)])
        q = self.m.search(self.history, CHIP); selected = q.matches[0]
        hardware = self.m.RepairHardware(Path("adb"), support.AdbDevice("serial", "device", 7, "usb"))
        raw = dict(chip_id=CHIP, read_errors={}, **self.m.expected(selected.entry))
        output = "provisioned=1\nsn=WRONG\nlicense=license-A\napp_code=app\ndevice_code=code-A\napp_id=id\n"
        with patch.object(support, "read_chip_id_via_adb", return_value=CHIP), \
             patch.object(support, "inspect_factory_kv_via_adb", return_value=raw), \
             patch.object(support.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, output, "")), \
             patch.object(support, "_read_lingxin_kv_bundle", return_value=({k:raw[k] for k in self.m.FIELDS}, "factory")):
            with self.assertRaises(RuntimeError):
                self.m.verify_selected(q, selected, hardware)


if __name__ == "__main__":
    unittest.main()
