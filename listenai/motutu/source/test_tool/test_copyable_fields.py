import tkinter as tk
import unittest

from test_tool.copyable_fields import CopyableText, copyable_entry


class CopyableFieldsTest(unittest.TestCase):
    def test_values_are_readonly_selectable_and_refreshable(self):
        root = tk.Tk()
        root.withdraw()
        try:
            value = tk.StringVar(root, "SN: abc123\n芯片: xyz")
            widgets = [copyable_entry(root, textvariable=value),
                       CopyableText(root, textvariable=value)]
            for widget in widgets:
                widget.copy_all()
                self.assertEqual(root.clipboard_get(), value.get())
                # Execute the actual keyboard bindings without requiring focus.
                root.clipboard_clear()
                for key in ("<Control-a>", "<Control-c>"):
                    callback = widget.bind(key).split('[', 1)[1].split(' ', 1)[0]
                    root.tk.call(callback)
                self.assertEqual(root.clipboard_get(), value.get())
                if isinstance(widget, tk.Text):
                    widget.insert("1.0", "changed")
                    self.assertEqual(widget.get("1.0", "end-1c"), value.get())
                else:
                    widget.insert(0, "changed")
                    self.assertEqual(widget.get(), value.get())
            value.set("SN: updated")
            for widget in widgets:
                widget.copy_all()
                self.assertEqual(root.clipboard_get(), "SN: updated")
            self.assertEqual(widgets[1].get("1.0", "end-1c"), "SN: updated")
        finally:
            root.destroy()
