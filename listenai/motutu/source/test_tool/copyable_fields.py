"""Read-only device values with keyboard and context-menu copying."""
import tkinter as tk
from tkinter import ttk


def enable_copy(widget, read_all):
    def select_all(_event=None):
        widget.focus_set()
        if isinstance(widget, tk.Text):
            widget.tag_add("sel", "1.0", "end-1c")
        else:
            widget.selection_range(0, "end")
        return "break"

    def copy_selection(_event=None):
        try:
            value = (widget.get("sel.first", "sel.last") if isinstance(widget, tk.Text)
                     else widget.get()[widget.index("sel.first"):widget.index("sel.last")])
        except tk.TclError:
            return "break"
        widget.clipboard_clear()
        widget.clipboard_append(value)
        return "break"

    def copy_all():
        widget.clipboard_clear()
        widget.clipboard_append(read_all())

    menu = tk.Menu(widget, tearoff=False)
    menu.add_command(label="复制选中内容", command=copy_selection)
    menu.add_command(label="复制全部", command=copy_all)
    menu.add_command(label="全选", command=select_all)
    def popup(event):
        widget.focus_set()
        try:
            menu.tk_popup(event.x_root, event.y_root)
        finally:
            menu.grab_release()
        return "break"
    widget.bind("<Control-a>", select_all)
    widget.bind("<Control-c>", copy_selection)
    widget.bind("<Control-Insert>", copy_selection)
    widget.bind("<Button-3>", popup)
    widget.copy_all = copy_all
    return widget


def copyable_entry(parent, **options):
    options.update(state="readonly", exportselection=False)
    entry = ttk.Entry(parent, **options)
    return enable_copy(entry, entry.get)


class CopyableText(tk.Text):
    def __init__(self, parent, textvariable, **options):
        super().__init__(parent, state="disabled", exportselection=False, wrap="word", **options)
        self.variable = textvariable
        self._trace = self.variable.trace_add("write", self._refresh)
        self._refresh()
        enable_copy(self, self.variable.get)

    def _refresh(self, *_args):
        value = self.variable.get()
        if self.get("1.0", "end-1c") != value:
            self.configure(state="normal")
            self.delete("1.0", "end")
            self.insert("1.0", value)
            self.configure(state="disabled")

    def destroy(self):
        self.variable.trace_remove("write", self._trace)
        super().destroy()
