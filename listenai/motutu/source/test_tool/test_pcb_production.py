"""Bare PCB regressions: real Excel/SQLite and flow, fake only board I/O."""
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest.mock import patch

from openpyxl import load_workbook
from test_tool import mass_tool_support as s
from test_tool.production_flow import ProductionFlow, ProductionHardware
from test_tool.production_store import BindingStore, ProductionStore
from test_tool.test_production import make_book


class BareBoard:
    mode = "serial"
    chip = "0011223344556677"

    def __init__(self, fail=False):
        self.flashed = False
        self.fail = fail
        self.calls = []

    def identity(self):
        if not self.flashed:
            raise RuntimeError("blank PCB has no shell")
        self.calls.append("identity")
        return self.chip

    def application_version(self):
        return "2.6.3"

    def flash(self, log):
        self.calls.append("flash")
        if self.fail:
            raise RuntimeError("COM verify failed")
        self.flashed = True
        return "2.6.3"

    def provision(self, entry, log):
        self.calls.append(entry.sn)
        self.config = dict(chip_id=self.chip, sn=entry.sn, provisioned="1", license=entry.license_key,
                    app_code=entry.app_code, device_code=entry.device_code, app_id=entry.app_id)
        return self.config

    def read_config(self):
        return dict(self.config)

    def test(self, selected, duration, progress):
        self.calls.append(tuple(selected))
        return {"running": True, "error": ""}


class PcbFlowTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.book = self.root / "auth.xlsx"
        make_book(self.book)
        self.store = ProductionStore(self.root / "trace.sqlite3")
        self.meta = dict(batch="pcb", station="com", operator="test", selected=["communication"], duration_seconds=5)

    def test_blank_board_flash_stops_without_identity_or_authorization(self):
        hw = BareBoard()
        events = []
        result = ProductionFlow(self.store, hw, lambda *event: events.append(event)).run(self.book, self.meta)
        self.assertEqual(result["status"], "FLASHED", result)
        self.assertEqual(hw.calls, ["flash"])
        self.assertEqual(BindingStore(self.book).records(), [])
        wb = load_workbook(self.book)
        self.assertIsNone(wb.active["F2"].value)
        self.assertIsNone(wb.active["F3"].value)
        wb.close()
        self.assertFalse(any(e[0] == "kv" for e in events))
        self.assertEqual(self.store.runs()[0]["chip"], "")
        self.assertEqual(self.store.yield_summary()["devices"], 0)

    def test_second_stage_reads_identity_then_binds_without_reflashing(self):
        hw = BareBoard()
        hw.mode, hw.flashed = "adb", True
        result = ProductionFlow(self.store, hw, lambda *e: None).run(self.book, self.meta)
        self.assertEqual(result["status"], "PROVISIONED", result)
        self.assertEqual(hw.calls, ["identity", "SN-A"])
        wb = load_workbook(self.book)
        self.assertEqual(wb.active["F2"].value, hw.chip)
        wb.close()

    def test_first_stage_does_not_require_authorization_or_test_selection(self):
        hw = BareBoard()
        result = ProductionFlow(self.store, hw, lambda *e: None).run(
            self.root / "missing.xlsx", {**self.meta, "selected": []})
        self.assertEqual(result["status"], "FLASHED", result)
        self.assertEqual(hw.calls, ["flash"])

    def test_failed_blank_flash_is_traced_without_consuming_authorization(self):
        hw = BareBoard(fail=True)
        result = ProductionFlow(self.store, hw, lambda *e: None).run(self.book, self.meta)
        self.assertEqual(result["status"], "FAIL")
        self.assertEqual(hw.calls, ["flash"])
        self.assertEqual(BindingStore(self.book).records(), [])
        self.assertEqual(self.store.runs()[0]["status"], "FAIL")
        self.assertIn("COM verify", self.store.runs()[0]["error"])
        self.assertEqual(self.store.yield_summary()["devices"], 0)
        self.assertEqual(self.store.yield_summary()["attempts"], 1)

    def test_interrupted_flash_is_audited_and_does_not_escape_the_flow(self):
        class InterruptedBoard(BareBoard):
            def flash(self, log):
                self.calls.append("flash")
                raise KeyboardInterrupt("operator cancelled")

        holder = {}

        def run_flow():
            try:
                holder["result"] = ProductionFlow(
                    self.store, InterruptedBoard(), lambda *event: None
                ).run(self.book, self.meta)
            except BaseException as exc:
                holder["escaped"] = exc

        worker = threading.Thread(target=run_flow)
        worker.start()
        worker.join(timeout=2)

        self.assertFalse(worker.is_alive())
        self.assertNotIn("escaped", holder)
        self.assertEqual(holder["result"]["status"], "INTERRUPTED")
        row = self.store.runs()[0]
        self.assertEqual(row["status"], "INTERRUPTED")
        self.assertIn("中断", row["error"])
        self.assertEqual(self.store.events(row["id"])[-1]["status"], "INTERRUPTED")

    def test_preview_order_and_reservations_do_not_consume_or_reuse_rows(self):
        bindings = BindingStore(self.book)
        self.assertTrue(hasattr(bindings, "inventory"), "缺少界面授权预览")
        before = bindings.inventory()
        self.assertEqual([(r["row"], r["state"]) for r in before], [(2, "AVAILABLE"), (3, "AVAILABLE")])
        self.assertEqual(bindings.records(), [])
        bindings.reserve("0011223344556677")
        self.assertEqual([r["sn"] for r in bindings.inventory() if r["state"] == "AVAILABLE"], ["SN-B"])

    def test_old_template_cannot_reintroduce_servo_motion_in_pcb_flow(self):
        hw = BareBoard()
        hw.mode, hw.flashed = "adb", True
        result = ProductionFlow(self.store, hw, lambda *e: None).run(
            self.book, {**self.meta, "selected": ["communication", "servo_manual"]})
        self.assertEqual(result["status"], "PROVISIONED", result)
        result = ProductionFlow(self.store, hw, lambda *e: None).test_board({**self.meta, "selected": ["communication", "servo_manual"]})
        self.assertEqual(result["status"], "PASS", result)
        self.assertIn(("communication",), hw.calls)


class SerialTransportTest(unittest.TestCase):
    def test_second_stage_version_reads_selected_target_and_rejects_switch(self):
        device = s.AdbDevice("app", "device", 9, "usb9")
        hw = ProductionHardware(Path("adb"), Path("burn"), device, None)
        with patch.object(s, "read_chip_id_via_adb", side_effect=["0011223344556677", "0011223344556677", "0011223344556688"]), \
             patch.object(s, "run_process", return_value=subprocess.CompletedProcess([], 0, "v2.6.3", "")) as process:
            hw.identity()
            with self.assertRaisesRegex(RuntimeError, "身份|切换"):
                hw.application_version()
            self.assertEqual(process.call_args.args[0], ["adb", "-t", "9", "shell", "version"])

    def test_identity_query_does_not_assert_boot_reset_control_lines(self):
        class Port:
            def __init__(self, port=None, **kwargs):
                self.port = port
                self.dtr = self.rts = True
                self.in_waiting = 0
                self.command = False
                if port is not None: self.open()
            def open(self):
                if self.dtr or self.rts:
                    raise ValueError("BOOT/RESET asserted while opening COM")
            def __enter__(self):
                self.open()
                return self
            def __exit__(self, *args): pass
            def close(self): pass
            def reset_input_buffer(self): pass
            def reset_output_buffer(self): pass
            def flush(self): pass
            def write(self, data): self.command = b"get_device_id" in data
            def read(self, length): return b"0011223344556677" if self.command else b""
        with patch.object(s.serial, "Serial", Port), patch.object(s.time, "sleep"):
            try:
                actual = s.read_chip_id_via_serial("COM9", 921600)
            except ValueError as exc:
                self.fail(str(exc))
            self.assertEqual(actual, "0011223344556677")

    def test_serial_progress_is_visible_before_process_exits_and_timeout_stops_it(self):
        observed = []
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "done"
            # Real child process; its final marker proves whether logs were buffered.
            code = "import time,pathlib; print('writing app',flush=True); time.sleep(.4); pathlib.Path(" + repr(str(marker)) + ").touch()"
            try:
                s.run_process([sys.executable, "-u", "-c", code],
                              lambda line: observed.append((line, marker.exists())), timeout=5, stream=True)
            except TypeError as exc:
                self.fail(f"缺少串口实时输出：{exc}")
            self.assertIn(("writing app", False), observed)
            with self.assertRaises(subprocess.TimeoutExpired):
                s.run_process([sys.executable, "-u", "-c", "import time; time.sleep(20)"], lambda _: None,
                              timeout=.2, stream=True)

    def test_streaming_process_delivers_carriage_return_progress_before_child_exit(self):
        observed = []
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "child-finished"
            code = (
                "import sys,time,pathlib;"
                "sys.stdout.write('Writing 17%\\r');sys.stdout.flush();"
                "time.sleep(.4);pathlib.Path(" + repr(str(marker)) + ").touch()"
            )
            s.run_process(
                [sys.executable, "-u", "-c", code],
                lambda line: observed.append((line, marker.exists())),
                timeout=3,
                stream=True,
            )

        self.assertIn(("Writing 17%", False), observed)

    def test_streaming_process_decodes_split_utf8_without_replacement(self):
        observed = []
        payload = "量产进度✓".encode("utf-8")
        code = (
            "import os,sys,time;data=bytes(" + repr(list(payload)) + ");"
            "fd=sys.stdout.fileno();os.write(fd,data[:2]);time.sleep(.05);"
            "os.write(fd,data[2:5]);time.sleep(.05);os.write(fd,data[5:]+b'\\r')"
        )
        s.run_process(
            [sys.executable, "-u", "-c", code],
            lambda line: observed.append(line),
            timeout=3,
            stream=True,
        )

        self.assertIn("量产进度✓", observed)

    def test_flash_stops_after_verify_without_opening_com_or_adb(self):
        hw = ProductionHardware(Path("adb"), Path("burn"), None, Path("fw.lpk"), "serial", "COM9")
        calls = []
        def burn(*a, **kw): calls.append("burn")
        with patch.object(s, "flash_lpk_via_serial", side_effect=burn), \
             patch.object(s, "read_chip_id_via_serial", side_effect=AssertionError("COM runtime query")), \
             patch.object(s, "wait_for_application", side_effect=AssertionError("automatic ADB wait")):
            self.assertIsNone(hw.flash(lambda x: None))
        self.assertEqual(calls, ["burn"])

    def test_all_serial_partitions_are_written_in_one_rom_session(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary = root / "image.bin"
            binary.write_bytes(b"test-only")
            lpk = s.create_lpk([dict(name="boot", addr="0x0", path=str(binary)),
                                dict(name="app", addr="0x600000", path=str(binary))], root / "fw.lpk")
            commands, progress = [], []
            def run(args, *a, **kw):
                commands.append(args)
                return subprocess.CompletedProcess(args, 0, "verified", "")
            with patch.object(s, "run_process", side_effect=run):
                s.flash_lpk_via_serial(lpk, Path("cskburn"), "COM9", 3000000, lambda x: None, progress=progress.append)
            self.assertEqual(len(commands), 1, "reset between partitions loses ROM boot mode")
            self.assertIn("--verify-all", commands[0])
            self.assertIn("0x600000", commands[0])
            self.assertEqual([e["name"] for e in progress if e["status"] == "已完成"], ["boot", "app"])

    def test_serial_failure_reports_the_active_partition_without_false_completion(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary = root / "image.bin"
            binary.write_bytes(b"test-only")
            lpk = s.create_lpk([dict(name="boot", addr="0x0", path=str(binary)),
                                dict(name="app", addr="0x600000", path=str(binary))], root / "fw.lpk")
            commands, progress = [], []

            def run(args, log, **_kwargs):
                commands.append(args)
                log("Burning partition 1/2... (0x00000000, 0.01 KB)")
                log("Writing 100%")
                log("Verifying 100%")
                log("Burning partition 2/2... (0x00600000, 0.01 KB)")
                log("Writing 42%")
                raise RuntimeError("command failed")

            with patch.object(s, "run_process", side_effect=run):
                with self.assertRaisesRegex(RuntimeError, "app.*0x600000"):
                    s.flash_lpk_via_serial(
                        lpk, Path("cskburn"), "COM9", 3000000, lambda _line: None,
                        progress=progress.append,
                    )

            self.assertEqual(len(commands), 1)
            self.assertEqual(progress[-1]["stage"], "失败")
            self.assertEqual(progress[-1]["name"], "app")
            self.assertEqual(progress[-1]["completed"], 1)
            self.assertFalse(any(event["completed"] == 2 for event in progress))

    def test_serial_tool_error_is_failure_even_when_process_exits_zero(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary = root / "image.bin"
            binary.write_bytes(b"test-only")
            lpk = s.create_lpk(
                [dict(name="boot", addr="0x0", path=str(binary))], root / "fw.lpk"
            )
            logs, progress = [], []

            def run(args, log, **_kwargs):
                log("Burning partition 1/1... (0x00000000, 0.01 KB)")
                log("Verifying 100%")
                log("ERROR: MD5 mismatch")
                return subprocess.CompletedProcess(args, 0, "Finished", "")

            with patch.object(s, "run_process", side_effect=run):
                with self.assertRaisesRegex(RuntimeError, "boot.*MD5 mismatch"):
                    s.flash_lpk_via_serial(
                        lpk, Path("cskburn"), "COM9", 3000000, logs.append,
                        progress=progress.append,
                    )

            self.assertEqual(progress[-1]["stage"], "失败")
            self.assertEqual(progress[-1]["completed"], 0)
            self.assertNotIn("串口烧录完成", logs)

    def test_production_hardware_forwards_flash_progress_callback(self):
        progress = []
        hw = ProductionHardware(
            Path("adb"), Path("burn"), None, Path("fw.lpk"), "serial", "COM9",
            progress=progress.append,
        )

        def burn(*_args, progress=None, **_kwargs):
            progress({"name": "app", "stage": "校验", "completed": 0})

        with patch.object(s, "flash_lpk_via_serial", side_effect=burn):
            hw.flash(lambda _line: None)

        self.assertEqual(progress, [{"name": "app", "stage": "校验", "completed": 0}])


class PcbGuiTest(unittest.TestCase):
    def test_com_default_previews_row_and_displays_running_stage_without_adb(self):
        import gc
        gc.collect()
        from types import SimpleNamespace
        from test_tool import mass_production_tool as ui, production_ui
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            book = root / "auth.xlsx"
            make_book(book)
            image = root / "test.bin"
            image.write_bytes(b"synthetic-only")
            lpk = s.create_lpk([dict(name="boot", addr="0x0", path=str(image)),
                                dict(name="app", addr="0x600000", path=str(image))], root / "fw.lpk")
            release = threading.Event()
            reached = threading.Event()
            class Hardware(BareBoard):
                def __init__(self, *args):
                    super().__init__()
                    if args[4:6] != ("serial", "COM9"):
                        raise RuntimeError("wrong transport")
                def flash(self, log):
                    log("COM9 正在烧录 app 分区")
                    reached.set()
                    if not release.wait(5): raise RuntimeError("test timeout")
                    return super().flash(log)
            with patch.object(s, "data_dir", return_value=root), patch.object(ui, "data_dir", return_value=root), \
                 patch.object(ui, "default_lingxin_workbook", return_value=book), \
                 patch.object(ui, "list_adb_devices", return_value=[]), \
                 patch.object(ui, "list_serial_ports", return_value=[SimpleNamespace(display_name="COM9 USB", device="COM9")]), \
                 patch.object(production_ui, "ProductionHardware", Hardware), \
                 patch.object(production_ui.messagebox, "showerror", side_effect=AssertionError("unexpected GUI error")):
                app = ui.MassProductionApp()
                app.withdraw()
                try:
                    panel = app.production_panel
                    self.assertTrue(hasattr(panel, "mode"), "PCB transport must not share advanced ADB default")
                    self.assertEqual(panel.mode.get(), "serial")
                    panel.refresh_inventory()
                    self.assertIn("SN-A", panel.authorization_text.get())
                    self.assertNotIn("servo_manual", panel.test_items)
                    panel.firmware.set(str(lpk))
                    panel.operator.set("tester")
                    for key, var in app.selftest_item_vars.items(): var.set(key in {"communication", "servo_manual"})
                    panel.start()
                    deadline = time.monotonic() + 4
                    while (not reached.is_set() or "COM9" not in panel.current_detail.get()) and time.monotonic() < deadline:
                        app.update()
                        time.sleep(.02)
                    app.update()
                    self.assertTrue(reached.is_set())
                    self.assertIn("SN-A", panel.authorization_text.get())
                    self.assertIn("下载", panel.current_stage.get())
                    self.assertIn("COM9", panel.current_detail.get())
                    release.set()
                    deadline = time.monotonic() + 5
                    while panel.busy and time.monotonic() < deadline:
                        app.update()
                        time.sleep(.02)
                    self.assertEqual(panel.last_result["status"], "FLASHED", panel.last_result)
                    self.assertIn("SN-A", panel.authorization_text.get())
                    self.assertIn("SN-A", panel.inventory_summary.get())
                    self.assertIn("手动开机", panel.current_detail.get())
                    self.assertTrue(panel.flash_button.winfo_exists())
                    self.assertTrue(panel.provision_button.winfo_exists())
                    self.assertTrue(panel.credential_details.winfo_ismapped())
                    self.assertEqual(panel.authorization_fields["sn"].get(), "SN-A")
                    uuid_sn = "12345678-1234-1234-1234-123456789abc"
                    panel._show_authorization({"row": 2, "sn": uuid_sn, "chip": "0011223344556677", "state": "COMPLETE"})
                    app.deiconify()
                    app.update_idletasks()
                    self.assertEqual(panel.authorization_entries["sn"].xview(), (0.0, 1.0))
                finally:
                    release.set()
                    for callback in app.tk.call("after", "info"): app.tk.call("after", "cancel", callback)
                    app.destroy()


if __name__ == "__main__":
    unittest.main()
