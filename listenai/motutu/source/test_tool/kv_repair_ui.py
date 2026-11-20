"""Operator-facing directory lookup, exact-row repair, and post-power-cycle readback."""
from __future__ import annotations

import json
import os
import queue
import threading
import tkinter as tk
from pathlib import Path
from tkinter import filedialog, messagebox, ttk

from test_tool import kv_repair as repair, mass_tool_support as s
from test_tool.copyable_fields import copyable_entry


class RepairPanel(ttk.Frame):
    def __init__(self, app, notebook):
        super().__init__(notebook, padding=12)
        self.app, self.notebook = app, notebook
        self.messages = queue.Queue()
        self.busy = False
        self.query = None
        self.config_path = s.data_dir() / "kv_repair_settings.json"
        try:
            saved = json.loads(self.config_path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            saved = {}
        self.directory = tk.StringVar(value=saved.get("directory", ""))
        self.recursive = tk.BooleanVar(value=saved.get("recursive", False))
        self.fallback = tk.StringVar(value=saved.get("fallback", ""))
        self.chip = tk.StringVar()
        self.target = tk.StringVar()
        self.selection_text = tk.StringVar(value="先读取设备或输入 ChipID，再查询目录。")
        self.status = tk.StringVar(value="查询只读；找到原记录可补录，未找到才使用新授权表。")
        self.device_status = tk.StringVar(value="设备 KV：未读取")
        self.verification = tk.StringVar(value="断电复核：未执行")
        self.canvas = tk.Canvas(self, highlightthickness=0, width=1000, height=620)
        scrollbar = ttk.Scrollbar(self, orient="vertical", command=self.canvas.yview)
        scrollbar.pack(side="right", fill="y")
        self.canvas.pack(side="left", fill="both", expand=True)
        self.canvas.configure(yscrollcommand=scrollbar.set)
        self.content = ttk.Frame(self.canvas)
        window = self.canvas.create_window((0, 0), window=self.content, anchor="nw")
        self.content.bind("<Configure>", lambda _: self.canvas.configure(scrollregion=self.canvas.bbox("all")))
        self.canvas.bind("<Configure>", lambda event: self.canvas.itemconfigure(window, width=event.width))
        self._build()
        for var in (self.directory, self.recursive, self.fallback, self.chip):
            var.trace_add("write", self._invalidate)
        self.target.trace_add("write", self._target_changed)
        self.after(120, self._pump)

    def _build(self):
        source = ttk.LabelFrame(self.content, text="1 · 查询授权记录", padding=10)
        source.pack(fill="x")
        source.columnconfigure(1, weight=1)
        ttk.Label(source, text="Excel 目录").grid(row=0, column=0, sticky="w")
        ttk.Entry(source, textvariable=self.directory).grid(row=0, column=1, sticky="ew", padx=8)
        ttk.Button(source, text="选择目录", command=self._browse_directory).grid(row=0, column=2)
        ttk.Checkbutton(source, text="包含子目录（默认不包含 after 等拷贝）", variable=self.recursive).grid(row=1, column=1, sticky="w", pady=5)
        ttk.Label(source, text="ChipID").grid(row=2, column=0, sticky="w")
        ttk.Entry(source, textvariable=self.chip).grid(row=2, column=1, sticky="ew", padx=8)
        self.search_button = ttk.Button(source, text="查询文件和行号", command=self.lookup)
        self.search_button.grid(row=2, column=2)
        ttk.Label(source, text="支持 .xlsx 的全部工作表；历史多条记录须选择有效原表，授权被其他芯片占用时禁止写入。", foreground="#526677").grid(row=3, column=0, columnspan=3, sticky="w", pady=(6, 0))

        found = ttk.LabelFrame(self.content, text="原授权命中记录 · 选择需要补录的文件", padding=8)
        found.pack(fill="both", expand=True, pady=(8, 0))
        self.matches_tree = self._tree(found)
        self.matches_tree.bind("<<TreeviewSelect>>", lambda _: self._selection_changed())
        fallback = ttk.LabelFrame(self.content, text="2 · 未找到时使用新授权表", padding=8)
        fallback.pack(fill="both", expand=True, pady=(8, 0))
        row = ttk.Frame(fallback); row.pack(fill="x", pady=(0, 6))
        ttk.Entry(row, textvariable=self.fallback).pack(side="left", fill="x", expand=True)
        ttk.Button(row, text="选择新授权 Excel", command=self._browse_fallback).pack(side="left", padx=8)
        self.candidates_tree = self._tree(fallback)
        self.candidates_tree.bind("<<TreeviewSelect>>", lambda _: self._selection_changed())
        ttk.Label(self.content, textvariable=self.selection_text, wraplength=1030, foreground="#175E91").pack(fill="x", pady=6)

        device = ttk.LabelFrame(self.content, text="3 · 当前设备与写入", padding=10)
        device.pack(fill="x")
        row = ttk.Frame(device); row.pack(fill="x")
        ttk.Label(row, text="正常 ADB").pack(side="left")
        self.target_combo = ttk.Combobox(row, textvariable=self.target, state="readonly", width=55)
        self.target_combo.pack(side="left", fill="x", expand=True, padx=8)
        ttk.Button(row, text="刷新设备", command=self.app.refresh_targets).pack(side="left")
        self.read_button = ttk.Button(row, text="读取设备 ChipID / KV 并查询", command=self.read_device)
        self.read_button.pack(side="left", padx=(8, 0))
        copyable_entry(device, textvariable=self.device_status).pack(fill="x", pady=5)
        buttons = ttk.Frame(device); buttons.pack(fill="x")
        self.write_button = ttk.Button(buttons, text="按所选原记录补录 KV", command=lambda: self.write(False), state="disabled")
        self.write_button.pack(side="left")
        self.new_button = ttk.Button(buttons, text="按新授权表所选行写入", command=lambda: self.write(True), state="disabled")
        self.new_button.pack(side="left", padx=8)
        self.verify_button = ttk.Button(buttons, text="断电后复核（只读）", command=self.verify, state="disabled")
        self.verify_button.pack(side="left")
        ttk.Button(buttons, text="打开所选 Excel", command=self.open_selected).pack(side="right")
        ttk.Label(device, textvariable=self.verification, foreground="#946400").pack(anchor="w", pady=(6, 0))
        ttk.Label(self.content, textvariable=self.status, wraplength=1030, foreground="#175E91").pack(fill="x", pady=(8, 0))
        ttk.Label(self.content, text="补录包含 SN、License、AppCode、Device Code、AppId。写后校验原始 KV 和完成标志，再回填 Excel。", foreground="#526677").pack(anchor="w")

    @staticmethod
    def _tree(parent):
        box = ttk.Frame(parent); box.pack(fill="both", expand=True)
        tree = ttk.Treeview(box, columns=("file", "sheet", "row", "sn", "chip", "state"), show="headings", height=3, selectmode="browse")
        for key, name, width in (("file", "文件", 320), ("sheet", "工作表", 65), ("row", "Excel行", 60),
                                 ("sn", "SN", 270), ("chip", "ChipID", 145), ("state", "绑定状态", 100)):
            tree.heading(key, text=name); tree.column(key, width=width, minwidth=40, stretch=key == "file")
        scroll = ttk.Scrollbar(box, orient="vertical", command=tree.yview)
        tree.configure(yscrollcommand=scroll.set)
        tree.pack(side="left", fill="both", expand=True); scroll.pack(side="right", fill="y")
        return tree

    def _invalidate(self, *_):
        self.query = None
        for tree in (self.matches_tree, self.candidates_tree):
            tree.delete(*tree.get_children())
        self.selection_text.set("查询条件已改变，请重新查询。")
        self.verification.set("断电复核：未执行")
        self._sync()

    def _target_changed(self, *_):
        self.device_status.set("设备目标变化，请重新读取；写入时会核对真实 ChipID。")
        self.verification.set("断电复核：未执行")

    def _browse_directory(self):
        value = filedialog.askdirectory(title="选择当前授权 Excel 目录", initialdir=self.directory.get() or None)
        if value: self.directory.set(value)

    def _browse_fallback(self):
        value = filedialog.askopenfilename(title="选择新授权 Excel", filetypes=[("Excel", "*.xlsx")])
        if value:
            self.fallback.set(value)
            if self.directory.get() and self.chip.get(): self.lookup()

    def refresh_targets(self):
        values = [d.display_name for d in self.app.adb_devices if not d.is_boot and d.state == "device"]
        self.target_combo["values"] = values
        if self.target.get() not in values:
            self.target.set(values[0] if len(values) == 1 else "")

    def _args(self):
        return self.directory.get().strip(), self.chip.get().strip(), self.recursive.get(), self.fallback.get().strip() or None

    def _save_settings(self):
        content = dict(directory=self.directory.get(), recursive=self.recursive.get(), fallback=self.fallback.get())
        temp = self.config_path.with_suffix(".tmp")
        temp.write_text(json.dumps(content, ensure_ascii=False), encoding="utf-8")
        temp.replace(self.config_path)

    def _start(self, work):
        if self.busy or self.app.peripheral_busy:
            messagebox.showinfo("KV 查询 / 补录", "设备或工具正在执行其他操作，请等待结束。")
            return
        self.busy = self.app.peripheral_busy = True
        self._frozen = []
        def freeze(parent):
            for child in parent.winfo_children():
                if isinstance(child, (ttk.Entry, ttk.Combobox, ttk.Button, ttk.Checkbutton)):
                    self._frozen.append((child, str(child.cget("state"))))
                    child.configure(state="disabled")
                freeze(child)
        freeze(self)
        self._tab_states = [(tab, self.notebook.tab(tab, "state")) for tab in self.notebook.tabs()]
        for tab, _ in self._tab_states:
            if tab != str(self):self.notebook.tab(tab, state="disabled")
        self._sync()
        def worker():
            try:
                self.app._shutdown_peripherals()
                self.messages.put(("done", work()))
            except Exception as exc:
                # Service errors are sanitized. Raw device exceptions must not expose credentials.
                detail = str(exc) if isinstance(exc, (ValueError, RuntimeError)) else f"操作失败（{type(exc).__name__}），请检查连接和文件后重试"
                self.messages.put(("error", detail))
        threading.Thread(target=worker, daemon=True).start()

    def lookup(self):
        args = self._args()
        self.status.set("正在扫描 Excel 与绑定记录…")
        self._start(lambda: ("query", repair.search(*args)))

    def _display_query(self, query):
        self.query = query
        for tree, records in ((self.matches_tree, query.matches), (self.candidates_tree, query.candidates)):
            tree.delete(*tree.get_children())
            for index, r in enumerate(records):
                try: name = str(r.path.relative_to(query.directory))
                except ValueError: name = str(r.path)
                state = {"AVAILABLE": "未分配", "EXCEL_BOUND": "Excel已绑定", "RESERVED": "预留待恢复", "VERIFIED": "KV已验证", "COMPLETE": "已回填"}.get(r.state, r.state)
                tree.insert("", "end", iid=str(index), values=(name, r.sheet, r.entry.row, r.entry.sn, r.chip or "待写入", state))
            if len(records) == 1 or (tree is self.candidates_tree and records):tree.selection_set("0")
        if query.error:self.status.set(query.error)
        elif query.matches:self.status.set(query.warning or f"扫描 {query.files} 份表，找到 {len(query.matches)} 个位置；请选择原记录。同内容拷贝只需选择一个。")
        elif query.candidates:self.status.set(f"目录未找到此 ChipID，新授权表有 {len(query.candidates)} 条可用记录；请选择后写入。")
        else:self.status.set("未找到此 ChipID。请选择有未分配条目的新授权 Excel，再查询。")
        self._selection_changed()

    def _selected_record(self):
        if not self.query:return None
        tree, records = (self.matches_tree, self.query.matches) if self.query.matches else (self.candidates_tree, self.query.candidates)
        selected = tree.selection()
        return records[int(selected[0])] if selected else None

    def _selection_changed(self):
        selected = self._selected_record()
        self.selection_text.set(f"{selected.location}\nSN：{selected.entry.sn} · 查询 ChipID：{self.query.chip}" if selected else "请选择一条记录。")
        if selected:
            problem = repair.selection_error(self.query, selected)
            if problem:self.status.set(problem)
            elif self.query.warning:self.status.set(self.query.warning)
        self._sync()

    def _sync(self):
        selected = self._selected_record()
        available = not self.busy and self.query is not None and selected is not None and not repair.selection_error(self.query, selected)
        self.write_button.configure(state="normal" if available and self.query.matches else "disabled")
        self.new_button.configure(state="normal" if available and not self.query.matches else "disabled")
        self.verify_button.configure(state="normal" if available else "disabled")

    def _hardware(self):
        return repair.RepairHardware(self.app.adb_path, self.app._selected_adb_device(self.target.get()))

    @staticmethod
    def _device_text(raw):
        missing = [k for k in repair.FIELDS if not raw.get(k)]
        errors = list(raw.get("read_errors", {}))
        return (f"ChipID：{raw.get('chip_id', '未知')}   SN：{raw.get('sn') or '未读到'}   "
                f"provisioned：{raw.get('provisioned') or '未读到'}   "
                + ("缺失/读取异常：" + "、".join(sorted(set(missing + errors))) if missing or errors else "五字段已读到"))

    def read_device(self):
        try: hardware = self._hardware()
        except Exception as exc: messagebox.showerror("读取设备", str(exc)); return
        directory, _, recursive, fallback = self._args()
        def work():
            try:
                raw = hardware.inspect()
            except Exception as exc:
                raise RuntimeError(f"读取设备失败（{type(exc).__name__}），不能判定设备没有 KV") from None
            query = repair.search(directory, raw["chip_id"], recursive, fallback) if directory else None
            return "device", (raw, query)
        self.status.set("正在读取设备 ChipID 与持久化 KV…")
        self._start(work)

    def write(self, new):
        selected = self._selected_record()
        if not selected or self.query.error or bool(self.query.matches) == new:return
        try: hardware = self._hardware()
        except Exception as exc: messagebox.showerror("写入设备", str(exc)); return
        query = self.query
        if not messagebox.askyesno("确认写入当前设备", f"ChipID：{query.chip}\n{selected.location}\nSN：{selected.entry.sn}\n\n"
                                  + (query.warning + "\n请确认恢复所选文件的授权。其他历史台账将保留。\n\n" if query.warning else "")
                                  + ("目录无原记录，将分配所选新授权。请确认该设备允许建立新身份；已有部分配置或读取不完整将停止。" if new else "将重新写入此行的整套原授权。")
                                  + "\n写入前会再次核对实际芯片及源表，完成后需断电复核。"):
            return
        self.status.set("正在核对目标、写入 KV 并独立回读；请勿拔线…")
        self.verification.set("断电复核：待写入完成后执行")
        def work():
            result = repair.write_selected(query, selected, hardware, self.app.production_panel.store)
            fresh = repair.search(query.directory, query.chip, query.recursive, query.fallback)
            return "written", (result, fresh)
        self._start(work)

    def verify(self):
        selected = self._selected_record()
        if not selected or self.query.error:return
        try: hardware = self._hardware()
        except Exception as exc: messagebox.showerror("复核设备", str(exc)); return
        if not messagebox.askyesno("断电后复核", "请确认已经将该板完全断电再上电，并刷新、选择了重新上线的正常 ADB。\n\n本次只读取并比较六项 KV，不会写入。是否开始？"):
            return
        query = self.query
        self.verification.set("断电复核：读取中…")
        def work():
            try: raw = repair.verify_selected(query, selected, hardware, self.app.production_panel.store)
            except Exception as exc:
                raise RuntimeError(f"断电后复核未通过（{type(exc).__name__}），请重新读取 KV；不能放行") from None
            return "verified", raw
        self._start(work)

    def open_selected(self):
        selected = self._selected_record()
        if selected:
            try:os.startfile(selected.path)
            except OSError as exc:messagebox.showerror("打开 Excel", f"打开失败：{exc}")

    def _pump(self):
        while True:
            try: kind, payload = self.messages.get_nowait()
            except queue.Empty:break
            self.busy = self.app.peripheral_busy = False
            for child, state in self._frozen:child.configure(state=state)
            for tab, state in self._tab_states:self.notebook.tab(tab, state=state)
            if kind == "error":
                self.status.set(payload)
                self.verification.set("本次操作未完成；需重新查询和复核")
                self.query = None
            else:
                operation, value = payload
                if operation == "query":self._display_query(value)
                elif operation == "device":
                    raw, query = value
                    self.chip.set(raw["chip_id"])
                    self.device_status.set(self._device_text(raw))
                    if query:self._display_query(query)
                    else:self.status.set("已读取设备，请选择 Excel 目录后查询。")
                elif operation == "written":
                    result, query = value
                    self._display_query(query)
                    self.device_status.set(self._device_text(result["config"]))
                    self.status.set(f"KV 五字段及 Flash 完成标志一致，Excel 已回填：第 {result['row']} 行，SN {result['sn']}。")
                    self.verification.set("当次写入成功；请完全断电再上电，刷新设备后点击“断电后复核”。")
                elif operation == "verified":
                    self.device_status.set(self._device_text(value))
                    self.verification.set("复核通过：同一 ChipID、五字段及完成标志一致（断电由操作员确认）。")
                    self.status.set("只读复核完成；未再次写入 KV。")
                try:self._save_settings()
                except OSError:self.status.set(self.status.get() + "；目录偏好保存失败")
            self._sync()
            self.app.production_panel.refresh_trace()
        self.after(120, self._pump)
