"""Real UI → worker → SQLite/Excel → manual result, replacing only physical I/O."""
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

from openpyxl import Workbook, load_workbook
from test_tool import mass_production_tool as ui
from test_tool import mass_tool_support as s
from test_tool import production_ui


class GuidedWorkflowTest(unittest.TestCase):
    def test_gui_second_stage_without_firmware_then_manual_confirmation_and_export(self):
        import gc
        gc.collect()  # Destroy previous Tk cycles on the UI thread, never a worker.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            book = root / "authorization.xlsx"
            wb = Workbook()
            wb.active.append(["SN", "LicenseKey", "AppCode", "Device Code", "AppId", "ChipID"])
            wb.active.append(["SN-TEST", "test-license", "test-app", "test-code", "test-id", ""])
            wb.save(book)
            wb.close()
            binary = root / "app.bin"
            binary.write_bytes(b"synthetic-only")
            lpk = s.create_lpk([{"name": "app", "addr": "0x600000", "path": str(binary)}], root / "fw.lpk")
            target = s.AdbDevice("AP-0011223344556677", "device", 1, "usb1")
            observed = []
            class Hardware:
                config = {}
                def __init__(self, *args): pass
                def read_config(self): return dict(Hardware.config)
                def identity(self): return "0011223344556677"
                def application_version(self): return "v2.6.1-test"
                def flash(self, log):
                    observed.append("flash")
                    return "v2.6.1-test"
                def provision(self, entry, log):
                    observed.append(entry.sn)
                    Hardware.config = {"chip_id": "0011223344556677", "provisioned": "1", "sn": entry.sn,
                                   "license": entry.license_key, "app_code": entry.app_code, "device_code": entry.device_code, "app_id": entry.app_id}
                    return self.config
                def final_state(self):
                    from test_tool.production_flow import config_fingerprint
                    return {"kv_fingerprint": config_fingerprint(self.config), "version": "v2.6.1-test"}
                def test(self, selected, duration, progress):
                    observed.append(duration)
                    return {"running": True, "error": ""}
            with patch.object(s, "data_dir", return_value=root), \
                 patch.object(ui, "data_dir", return_value=root), \
                 patch.object(ui, "default_lingxin_workbook", return_value=book), \
                 patch.object(ui, "list_adb_devices", return_value=[target]), \
                 patch.object(ui, "list_serial_ports", return_value=[]), \
                 patch.object(production_ui, "ProductionHardware", Hardware):
                app = ui.MassProductionApp()
                try:
                    app.withdraw()
                    panel = app.production_panel
                    panel.mode.set("adb")
                    panel.firmware.set("")
                    panel.operator.set("tester")
                    app.selftest_duration_var.set("5")
                    for key, var in app.selftest_item_vars.items():
                        var.set(key in {"communication", "rgb_manual"})
                    panel.start("adb")
                    self.assertTrue(app.peripheral_busy)
                    deadline = time.monotonic() + 8
                    while panel.busy and time.monotonic() < deadline:
                        app.update()
                        time.sleep(0.02)
                    self.assertFalse(panel.busy)
                    self.assertEqual(observed, ["SN-TEST"])
                    self.assertEqual(panel.last_result["status"], "PROVISIONED")
                    self.assertIn("成功", panel.kv_result.get())
                    panel.start("test")
                    deadline = time.monotonic() + 8
                    while panel.busy and time.monotonic() < deadline:
                        app.update()
                        time.sleep(.02)
                    self.assertEqual(observed, ["SN-TEST", 5])
                    self.assertEqual(panel.last_result["status"], "PENDING")
                    panel.manual["rgb_manual"].set("通过")
                    panel.confirm()
                    deadline = time.monotonic() + 8
                    while panel.busy and time.monotonic() < deadline:
                        app.update()
                        time.sleep(0.02)
                    self.assertEqual(panel.last_result["status"], "PASS")
                    self.assertEqual(panel.store.yield_summary()["final_yield"], 1.0)
                    out = root / "report.xlsx"
                    panel.store.export(out)
                    wb = load_workbook(out, data_only=True)
                    self.assertEqual(wb["运行明细"]["F2"].value, "SN-TEST")
                    self.assertEqual(wb["运行明细"]["I2"].value, "PROVISIONED")
                    self.assertEqual(wb["运行明细"]["I3"].value, "PASS")
                    self.assertNotIn("test-license", str(list(wb["步骤记录"].values)))
                    wb.close()
                finally:
                    for callback in app.tk.call("after", "info"):
                        app.tk.call("after", "cancel", callback)
                    app.destroy()


if __name__ == "__main__":
    unittest.main()
