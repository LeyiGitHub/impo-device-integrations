import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from test_tool import mass_production_tool as ui, mass_tool_support as support
from test_tool.test_kv_repair import CHIP, OTHER, book


class RepairUiTest(unittest.TestCase):
    def test_query_selection_and_source_changes_gate_the_correct_write_button(self):
        from test_tool.kv_repair import search
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp); history = directory / "history"; history.mkdir()
            original = book(history / "08.xlsx", [("A", CHIP)])
            fresh = book(directory / "new.xlsx", [("N", "")])
            with patch.object(support, "data_dir", return_value=directory), patch.object(ui, "data_dir", return_value=directory), \
                 patch.object(ui, "default_lingxin_workbook", return_value=None), patch.object(ui, "list_adb_devices", return_value=[]), \
                 patch.object(ui, "list_serial_ports", return_value=[]):
                app = ui.MassProductionApp()
                try:
                    app.withdraw()
                    self.assertTrue(hasattr(app, "repair_panel"), "缺少独立KV查询补录Tab")
                    panel = app.repair_panel
                    self.assertEqual(str(panel.write_button["state"]), "disabled")
                    panel.directory.set(str(history)); panel.chip.set(CHIP)
                    panel._display_query(search(history, CHIP))
                    self.assertEqual(panel._selected_record().path, original)
                    self.assertIn("第 2 行", panel.selection_text.get())
                    self.assertEqual(str(panel.new_button["state"]), "disabled")
                    panel.chip.set(OTHER)
                    self.assertIsNone(panel.query)
                    self.assertEqual(str(panel.write_button["state"]), "disabled")
                    panel.fallback.set(str(fresh))
                    panel._display_query(search(history, OTHER, fallback=fresh))
                    self.assertEqual(panel._selected_record().entry.sn, "N")
                    self.assertEqual(str(panel.write_button["state"]), "disabled")
                    self.assertNotEqual(str(panel.new_button["state"]), "disabled")
                    app.update_idletasks()
                    self.assertLess(panel.winfo_reqwidth(), 1180)
                finally:
                    for callback in app.tk.call("after", "info"):app.tk.call("after", "cancel", callback)
                    app.destroy()


if __name__ == "__main__":unittest.main()
