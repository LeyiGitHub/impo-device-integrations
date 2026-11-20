"""Real Tk widget smoke test with all device discovery replaced by fakes."""
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from test_tool import mass_production_tool as ui
from test_tool import mass_tool_support as support


class MassToolUiTest(unittest.TestCase):
    def test_status_tab_and_existing_tabs_build_without_hardware(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            with patch.object(support, "data_dir", return_value=directory), \
                 patch.object(ui, "data_dir", return_value=directory), \
                 patch.object(ui, "default_lingxin_workbook", return_value=None), \
                 patch.object(ui, "list_adb_devices", return_value=[]), \
                 patch.object(ui, "list_serial_ports", return_value=[]):
                app = ui.MassProductionApp()
                try:
                    app.withdraw()
                    app.update_idletasks()
                    self.assertEqual(len(app.smoke_results), 9)
                    self.assertEqual(set(v.get() for v in app.smoke_results.values()), {"未测"})
                    self.assertTrue(app.tab_download.winfo_exists())
                    self.assertTrue(app.tab_lingxin.winfo_exists())
                    self.assertTrue(app.tab_status.winfo_exists())
                    self.assertTrue(app.tab_chipid.winfo_exists())
                    self.assertTrue(app.tab_lpk.winfo_exists())
                    self.assertTrue(hasattr(app, "production_panel"), "缺少三步量产首页")
                    self.assertEqual(app.notebook.index(app.production_panel), 0)
                    self.assertTrue(app.production_panel.trace_tree.winfo_exists())
                    self.assertLess(app.production_panel.winfo_reqwidth(), 1180)
                    self.assertLess(app.production_panel.winfo_reqheight(), 705)
                    self.assertIn("mic1", app.selftest_item_vars)
                    self.assertIn("mic2", app.selftest_item_vars)
                    self.assertFalse(app.selftest_item_vars["mic1"].get())
                    self.assertFalse(app.selftest_item_vars["mic2"].get())
                    app.selftest_item_vars["mic1"].set(True)
                    app.selftest_duration_var.set("10")
                    app._save_selftest_template_named("单 MIC1")
                    app.selftest_item_vars["mic1"].set(False)
                    app.selftest_duration_var.set("30")
                    app._apply_selftest_template("单 MIC1")
                    self.assertEqual(app.selftest_duration_var.get(), "10")
                    self.assertTrue(app.selftest_item_vars["mic1"].get())
                    self.assertFalse(app.selftest_item_vars["mic2"].get())
                    app._refresh_monitor_view()
                    self.assertEqual(app.status_vars["running"].get(), "未运行")
                    app.smoke_results[next(iter(app.smoke_results))].set("失败")
                    app._reset_smoke()
                    self.assertEqual(set(v.get() for v in app.smoke_results.values()), {"未测"})
                    # Advanced KV/download workers share the same board; manual release must wait.
                    panel = app.production_panel
                    panel.flow = object()
                    panel.last_result = {"id": "test", "status": "PENDING", "report": {"selected": ["rgb_manual"]}}
                    panel.manual["rgb_manual"].set("通过")
                    app.peripheral_busy = True
                    with patch("test_tool.production_ui.threading.Thread"):
                        panel.confirm()
                    self.assertFalse(panel.busy, "高级操作期间不得启动人工放行 worker")
                finally:
                    for callback in app.tk.call("after", "info"):
                        app.tk.call("after", "cancel", callback)
                    app.destroy()


if __name__ == "__main__":
    unittest.main()
