"""Guided production and searchable evidence pages; hardware runs off the Tk thread."""
from __future__ import annotations

import hashlib
import json
import os
import queue
import shutil
import tempfile
import threading
import tkinter as tk
from datetime import datetime
from pathlib import Path
from tkinter import filedialog, messagebox, ttk

from test_tool.copyable_fields import CopyableText, copyable_entry
from test_tool import mass_tool_support as s
from test_tool.production_flow import ProductionFlow, ProductionHardware, STEP_NAMES
from test_tool.production_store import BindingStore, ProductionStore, TOOL_VERSION

LABELS = {"RUNNING": "进行中", "PASS": "通过", "FAIL": "失败", "PENDING": "待确认", "INTERRUPTED": "已中断", "FLASHED": "已下载 · 待手动开机", "PROVISIONED": "KV 写入成功"}
COLORS = {"PASS": "#17734C", "FAIL": "#AC3434", "PENDING": "#946400", "RUNNING": "#175E91"}


class ProductionPanel(ttk.Frame):
    def __init__(self, app, notebook):
        super().__init__(notebook, padding=12)
        self.app, self.notebook = app, notebook
        self.store = ProductionStore(s.data_dir() / "production.sqlite3")
        self.messages = queue.Queue()
        self.flow = None
        self.last_result = None
        self.written_config = None
        self.busy = False
        self.cancel_event = threading.Event()
        self.kv_error = tk.StringVar(value="KV：尚未执行写入")
        self.kv_result = tk.StringVar(value="步骤 1 · 写入 KV：未执行")
        self.test_result = tk.StringVar(value="步骤 2 · 设备测试：未执行")
        self.test_detail = tk.StringVar(value="点击“设备测试”后显示检测结果。")
        self.current_value_fields = {k: tk.StringVar(value="未读取") for k in ("sn", "chip", "app_id", "app_code", "device_code", "license", "provisioned")}
        self.kv_read_status = tk.StringVar(value="请选择左侧正常 ADB，再读取当前板子 KV。")
        self.expected_marker = tk.StringVar(value="1（写入并校验后）")
        self.current_kv = tk.StringVar(value="尚未读取设备 KV；请先选择左侧正常 ADB。")
        self.app.download_adb_var.trace_add("write", lambda *_: self._reset_current_kv())
        self.config_path = s.data_dir() / "production_settings.json"
        try:
            saved = json.loads(self.config_path.read_text(encoding="utf-8")) if self.config_path.exists() else {}
        except (OSError, ValueError):
            saved = {}
        self.batch = tk.StringVar(value=saved.get("batch", datetime.now().strftime("%Y%m%d")))
        self.station = tk.StringVar(value=saved.get("station", os.environ.get("COMPUTERNAME", "ST01")))
        self.operator = tk.StringVar(value=saved.get("operator", ""))
        self.firmware = tk.StringVar(value=saved.get("firmware", ""))
        self.expected_version = tk.StringVar(value=saved.get("expected_version", ""))
        self.mode = tk.StringVar(value="serial")
        self.current_stage = tk.StringVar(value="准备 · COM 裸板烧录")
        self.current_detail = tk.StringVar(value="COM 下载校验完成即结束；请手动开机并选择正常 ADB 后依次写入 KV、设备测试。")
        self.authorization_text = tk.StringVar(value="请选择授权 Excel，查看下一条待写入参数。")
        self.authorization_fields = {key: tk.StringVar(value="—") for key in ("row", "sn", "chip", "state")}
        self.credential_fields = {key: tk.StringVar() for key in ("app_id", "app_code", "device_code", "license")}
        self.show_credentials = tk.BooleanVar(value=True)
        self.inventory_summary = tk.StringVar(value="未加载授权表")
        self._inventory_rows = []
        self.flash_progress_text = tk.StringVar(value="已完成 0 / 0 BIN · 等待下载")
        self.test_items = {k: v for k, v in s.SELF_TEST_ITEM_LABELS.items() if k != "servo_manual"}
        self._frozen = {}
        self.result_text = tk.StringVar(value="写入 KV 与设备测试分别执行、分别显示结果。")
        self.hint = tk.StringVar(value="选择正常 ADB 后可写入 KV；已有 KV 的设备可直接测试。")
        self.steps = {}
        self.manual = {"rgb_manual": tk.StringVar(value="未确认")}
        self.filter_batch = tk.StringVar()
        self.search = tk.StringVar()
        self.yield_text = tk.StringVar()
        self.operator_column = ttk.LabelFrame(self, text="生产操作", padding=12)
        self.operator_column.pack(side="left", fill="y", padx=(0, 18))
        canvas = tk.Canvas(self, highlightthickness=0)
        self.content_canvas = canvas
        scroll = ttk.Scrollbar(self, orient="vertical", command=canvas.yview)
        scroll.pack(side="right", fill="y")
        canvas.pack(side="left", fill="both", expand=True)
        canvas.configure(yscrollcommand=scroll.set)
        self.content = ttk.Frame(canvas)
        window = canvas.create_window((0, 0), window=self.content, anchor="nw")
        self.content.bind("<Configure>", lambda _e: canvas.configure(scrollregion=canvas.bbox("all")))
        canvas.bind("<Configure>", lambda e: canvas.itemconfigure(window, width=e.width))
        self._build()
        self.refresh_inventory()
        self.trace_tab = ttk.Frame(notebook, padding=12)
        notebook.add(self.trace_tab, text="追溯与良率")
        self._build_trace()
        self.refresh_trace()
        self.after(150, self._pump)

    def _build(self):
        view = self.content
        rail = self.operator_column
        style = ttk.Style(self)
        style.configure("Production.TButton", font=("Microsoft YaHei UI", 11, "bold"), padding=(12, 10))
        style.configure("Next.Production.TButton", foreground="#175E91")
        ttk.Label(rail, text="下载并开机 → ① 写入 KV → ② 设备测试", foreground="#526677",
                  wraplength=240).pack(anchor="w", pady=(0, 10))
        self.prepare_button = ttk.Button(rail, text="本批准备 / 收起设置", style="Production.TButton", command=self.toggle_settings)
        self.prepare_button.pack(fill="x")
        ttk.Label(rail, text="镜像、Excel、模板每批设置一次", foreground="#526677").pack(anchor="w", pady=(3, 12))
        self.flash_button = self.start_button = ttk.Button(rail, text="下载镜像", style="Next.Production.TButton", command=lambda: self.start("serial"))
        self.flash_button.pack(fill="x")
        self.cancel_button = ttk.Button(rail, text="取消下载", command=self.cancel_download, state="disabled")
        self.cancel_button.pack(fill="x", pady=3)
        ttk.Label(rail, text="COM 串口（裸板不用开机）").pack(anchor="w", pady=(4, 0))
        serial_row = ttk.Frame(rail)
        serial_row.pack(fill="x", pady=(2, 10))
        self.port = ttk.Combobox(serial_row, textvariable=self.app.download_serial_var, state="readonly", width=20,
                                 postcommand=self.app.refresh_serial_ports)
        self.port.pack(side="left", fill="x", expand=True)
        self.serial_refresh_button = ttk.Button(serial_row, text="刷新串口", command=self.app.refresh_serial_ports)
        self.serial_refresh_button.pack(side="left", padx=(6, 0))
        self.connect_button = ttk.Button(rail, text="已手动开机 · 刷新连接", style="Production.TButton", command=self.connect_board)
        self.connect_button.pack(fill="x")
        ttk.Label(rail, text="选择这块 PCB 的正常 ADB", foreground="#526677").pack(anchor="w", pady=(4, 0))
        self.target = ttk.Combobox(rail, textvariable=self.app.download_adb_var, state="readonly", width=28)
        self.target.pack(fill="x", pady=2)
        self.provision_button = ttk.Button(rail, text="① 写入 KV", style="Production.TButton", command=lambda: self.start("adb"))
        self.provision_button.pack(fill="x")
        ttk.Label(rail, text="回读校验并回填 Excel，完成后停止", foreground="#526677").pack(anchor="w", pady=(3, 12))
        self.test_button = ttk.Button(rail, text="② 设备测试 / 重测", style="Production.TButton", command=lambda: self.start("test"))
        self.test_button.pack(fill="x")
        ttk.Label(rail, text="只检测当前设备，不改写或分配 KV", foreground="#526677").pack(anchor="w", pady=(3, 10))
        ttk.Label(rail, text="已写入的设备可直接单独测试", foreground="#526677",
                  wraplength=240).pack(anchor="w", pady=4)
        ttk.Separator(rail).pack(fill="x", pady=12)
        ttk.Button(rail, text="追溯记录 / 导出良率", command=lambda: self.notebook.select(self.trace_tab)).pack(fill="x")
        self.rail_buttons = [self.prepare_button, self.flash_button, self.connect_button, self.provision_button,
                             self.serial_refresh_button, self.test_button]
        ttk.Label(view, text=f"量产工作台  ·  v{TOOL_VERSION}", font=("Microsoft YaHei UI", 16, "bold")).pack(anchor="w")
        status = ttk.LabelFrame(view, text="当前进度与结果", padding=12)
        status.pack(fill="x")
        ttk.Label(status, textvariable=self.current_stage, font=("Microsoft YaHei UI", 12, "bold"), foreground="#175E91").pack(anchor="w")
        self.result_label = ttk.Label(status, textvariable=self.result_text, font=("Microsoft YaHei UI", 12, "bold"), wraplength=710)
        self.result_label.pack(anchor="w", pady=3)
        self.flash_panel = ttk.Frame(status)
        ttk.Label(self.flash_panel, textvariable=self.flash_progress_text, wraplength=710).pack(anchor="w", pady=(0, 4))
        self.flash_progress_bar = ttk.Progressbar(self.flash_panel, mode="determinate", maximum=100)
        self.flash_progress_bar.pack(fill="x", pady=(0, 8))
        ttk.Label(status, textvariable=self.hint, foreground="#526677", wraplength=710).pack(anchor="w")
        results = ttk.Frame(status)
        results.pack(fill="x", pady=(4, 0))
        self.kv_result_label = ttk.Label(results, textvariable=self.kv_result, font=("Microsoft YaHei UI", 10, "bold"))
        self.kv_result_label.pack(anchor="w")
        self.test_result_label = ttk.Label(results, textvariable=self.test_result, font=("Microsoft YaHei UI", 10, "bold"))
        self.test_result_label.pack(anchor="w")
        self.test_detail_box = CopyableText(status, textvariable=self.test_detail, height=3, foreground="#AC3434")
        self.kv_error_box = CopyableText(status, textvariable=self.kv_error, height=2,
                                        foreground="#AC3434", font=("Microsoft YaHei UI", 10))
        self.kv_error_box.pack(fill="x", pady=(6, 0))
        self.settings_panel = ttk.Frame(view)
        setup = self.setup = ttk.LabelFrame(self.settings_panel, text="本批生产设置 · 设置后点击左侧“本批准备”收起", padding=10)
        setup.pack(fill="x")
        row = ttk.Frame(setup)
        row.pack(fill="x")
        for label, variable, width in (("批次", self.batch, 16), ("工位", self.station, 14), ("操作员", self.operator, 12)):
            ttk.Label(row, text=label).pack(side="left")
            ttk.Entry(row, textvariable=variable, width=width).pack(side="left", padx=(6, 18))
        for label, variable, browse in (("固件 LPK", self.firmware, self._browse_firmware),
                                         ("授权 Excel", self.app.lingxin_workbook_var, self._browse_workbook)):
            row = ttk.Frame(setup)
            row.pack(fill="x", pady=(7, 0))
            ttk.Label(row, text=label, width=12).pack(side="left")
            ttk.Entry(row, textvariable=variable).pack(side="left", fill="x", expand=True)
            ttk.Button(row, text="选择…", command=browse).pack(side="left", padx=(8, 0))
        row = ttk.Frame(setup)
        row.pack(fill="x", pady=(7, 0))
        ttk.Label(row, text="波特率").pack(side="left", padx=6)
        ttk.Combobox(row, textvariable=self.app.download_baud_var, state="readonly", width=9,
                     values=(1500000, 3000000, 6000000)).pack(side="left")
        ttk.Button(row, text="刷新设备", command=self.app.refresh_targets).pack(side="left", padx=(8, 0))
        row = ttk.Frame(setup)
        row.pack(fill="x", pady=(7, 0))
        ttk.Label(row, text="期望应用版本", width=12).pack(side="left")
        ttk.Entry(row, textvariable=self.expected_version, width=24).pack(side="left")
        ttk.Label(row, text="留空不限制；2.6.6 允许 Git 后缀，指定完整版本则精确匹配。", foreground="#526677").pack(side="left", padx=8)
        auth = self.auth_panel = ttk.LabelFrame(view, text="步骤 1 · KV 参数对照（可选中复制）", padding=10)
        self.current_kv_panel = auth
        auth.pack(fill="x", pady=(8, 0))
        ttk.Label(auth, textvariable=self.authorization_text, foreground="#175E91", wraplength=710).pack(anchor="w", pady=(0, 4))
        actions = ttk.Frame(auth)
        actions.pack(fill="x", pady=(0, 6))
        self.kv_read_button = ttk.Button(actions, text="读取当前板子 KV", command=self.read_current_kv)
        self.kv_read_button.pack(side="left")
        self.kv_delete_button = ttk.Button(actions, text="删除当前板子 KV", command=self.delete_current_kv)
        self.kv_delete_button.pack(side="left", padx=8)
        ttk.Button(actions, text="复制当前 KV", command=lambda: self.current_kv_text.copy_all()).pack(side="right")
        ttk.Label(auth, textvariable=self.kv_read_status, foreground="#526677", wraplength=700).pack(anchor="w", pady=(0, 6))
        table = self.credential_details = ttk.Frame(auth)
        table.pack(fill="x")
        for col, title in enumerate(("字段", "本次授权 · Excel", "当前板子 · 实际回读")):
            ttk.Label(table, text=title, font=("Microsoft YaHei UI", 10, "bold")).grid(row=0, column=col, sticky="w", padx=4, pady=(0, 6))
        table.columnconfigure(1, weight=1, uniform="kv")
        table.columnconfigure(2, weight=1, uniform="kv")
        self.authorization_entries = {}
        self.current_value_entries = {}
        for index, (key, label) in enumerate((("sn", "SN"), ("chip", "ChipID"), ("app_id", "AppId"),
                ("app_code", "AppCode"), ("device_code", "Device Code"), ("license", "License"), ("provisioned", "配置标记")), 1):
            ttk.Label(table, text=label, width=11).grid(row=index, column=0, sticky="w", padx=4)
            variable = (self.authorization_fields[key] if key in ("sn", "chip") else
                        self.expected_marker if key == "provisioned" else self.credential_fields[key])
            entry = copyable_entry(table, textvariable=variable, width=24, font=("Consolas", 9))
            entry.grid(row=index, column=1, sticky="ew", padx=4, pady=2)
            self.authorization_entries[key] = entry
            actual = copyable_entry(table, textvariable=self.current_value_fields[key], width=24, font=("Consolas", 9))
            actual.grid(row=index, column=2, sticky="ew", padx=4, pady=2)
            self.current_value_entries[key] = actual
        ttk.Label(auth, textvariable=self.inventory_summary, foreground="#526677", wraplength=700).pack(anchor="w", pady=(6, 0))
        ttk.Button(setup, text="解析 / 刷新 Excel", command=self.refresh_inventory).pack(anchor="e")
        tests = self.tests_setup = ttk.LabelFrame(self.settings_panel, text="PCB 测试项目与模板（无舵机实体动作）", padding=10)
        tests.pack(fill="x", pady=(8, 0))
        row = ttk.Frame(tests)
        row.pack(fill="x")
        ttk.Label(row, text="模板").pack(side="left")
        self.template = ttk.Combobox(row, textvariable=self.app.selftest_template_var, state="readonly", width=26)
        self.template.pack(side="left", padx=6)
        self.template.bind("<FocusIn>", lambda _e: self.template.configure(values=sorted(self.app.selftest_template_store.load())))
        self.template.bind("<<ComboboxSelected>>", self._apply_template)
        ttk.Label(row, text="自测时长（秒）").pack(side="left", padx=(12, 0))
        ttk.Combobox(row, textvariable=self.app.selftest_duration_var, state="readonly", values=s.SELF_TEST_DURATIONS, width=6).pack(side="left", padx=6)
        ttk.Button(row, text="保存项目和时长为模板", command=self._save_template).pack(side="left", padx=6)
        grid = ttk.Frame(tests)
        grid.pack(fill="x", pady=5)
        for index, (key, label) in enumerate(self.test_items.items()):
            ttk.Checkbutton(grid, text=label, variable=self.app.selftest_item_vars[key]).grid(row=index // 4, column=index % 4, sticky="w", padx=(0, 12), pady=2)
        ttk.Label(tests, text="只焊 MIC1 就只勾 MIC1。勾选 MIC 后电脑自动播放测试音，请开启扬声器并靠近板子，勿用耳机。MIC 仅检测收音电平；触摸、IMU、NFC 自动项检测接口状态。", foreground="#795400", wraplength=680).pack(anchor="w")
        cards = ttk.Frame(view)
        for index, (key, name) in enumerate(STEP_NAMES.items()):
            card = ttk.LabelFrame(cards, text=name, padding=10)
            card.grid(row=0, column=index, sticky="nsew", padx=(0, 8))
            cards.columnconfigure(index, weight=1, uniform="steps")
            self.steps[key] = tk.StringVar(value="等待开始")
            ttk.Label(card, textvariable=self.steps[key], font=("Microsoft YaHei UI", 11, "bold")).pack(anchor="w")
        manual = self.manual_panel = ttk.LabelFrame(view, text="待人工确认 · 请观察实物后选择", padding=8)
        for key, variable in self.manual.items():
            ttk.Label(manual, text=s.SELF_TEST_ITEM_LABELS[key]).pack(side="left")
            ttk.Combobox(manual, textvariable=variable, state="readonly", values=("未确认", "通过", "失败"), width=9).pack(side="left", padx=(6, 16))
        self.confirm_button = ttk.Button(manual, text="保存人工结果", command=self.confirm, state="disabled")
        self.confirm_button.pack(side="left")
        self.show_log = tk.BooleanVar(value=False)
        ttk.Checkbutton(view, text="展开执行明细 / 日志（排查失败时查看）", variable=self.show_log, command=self.toggle_log).pack(anchor="w", pady=5)
        self.log_panel = ttk.Frame(view)
        cards.pack(in_=self.log_panel, fill="x", pady=6)
        self.current_kv_text = CopyableText(self.log_panel, textvariable=self.current_kv, height=8, font=("Consolas", 9))
        self.current_kv_text.pack(fill="x")
        ttk.Label(self.log_panel, textvariable=self.current_detail, wraplength=710).pack(anchor="w")
        self.log = tk.Text(self.log_panel, width=70, height=7, wrap="word", state="disabled", font=("Consolas", 10))
        self.log.pack(fill="both", expand=True)
        self._sync_actions()

    def _show_kv_error(self, reason):
        self.kv_error.set("KV 操作：" + str(reason))
        self.kv_error_box.configure(foreground=COLORS["FAIL"])
        self.kv_error_box.pack(fill="x", pady=(8, 0))
        self.hint.set("请核对下方失败原因和当前板子 KV 后重试。")
        self.content_canvas.yview_moveto(0)

    def _set_kv_busy(self, busy):
        self.busy = self.app.peripheral_busy = busy
        self._freeze_setup(busy)
        for tab in self.notebook.tabs():
            if tab != str(self):
                self.notebook.tab(tab, state="disabled" if busy else "normal")
        self._sync_actions()

    def _reset_current_kv(self):
        self.written_config = None
        if hasattr(self, "authorization_fields"):
            self._clear_authorization()
        if hasattr(self, "kv_result"):
            self.kv_result.set("步骤 1 · 写入 KV：当前设备尚未确认")
            self.test_result.set("步骤 2 · 设备测试：未执行")
            self.kv_error.set("KV：请选择设备后读取或写入")
            if hasattr(self, "test_detail_box"): self.test_detail_box.pack_forget()
            if hasattr(self, "rail_buttons"): self._sync_actions()
        self.current_kv.set("尚未读取当前所选设备 KV。")
        self.kv_read_status.set("请选择左侧正常 ADB，再读取当前板子 KV。")
        for variable in self.current_value_fields.values():
            variable.set("未读取")

    def _display_current_kv(self, config, heading="设备当前 KV（本次读取）"):
        if self.written_config and any(config.get(key) != self.written_config.get(key)
                for key in ("chip_id", "sn", "provisioned", "app_id", "app_code", "device_code", "license")):
            self._reset_current_kv()
        errors = config.get("read_errors", {})
        lines = [heading, f"ChipID: {config.get('chip_id', '')}"]
        for key in ("provisioned", "app_id", "sn", "app_code", "device_code", "license"):
            value = config.get(key, "")
            lines.append(f"user.lingxin.{key}: " + (f"未读到（{errors[key]}）" if key in errors else str(value)))
        self.current_kv.set("\n".join(lines))
        for key, variable in self.current_value_fields.items():
            source = "chip_id" if key == "chip" else key
            variable.set("未读到 · 详见执行明细" if source in errors else str(config.get(source, "")))
        self.kv_read_status.set(heading + ("；部分字段未读到，展开执行明细查看原因。" if errors else " · 可选择复制"))
        self.update_idletasks()
        self.content_canvas.yview_moveto(0)

    def read_current_kv(self):
        self._start_kv_inspection(False)

    def delete_current_kv(self):
        self._start_kv_inspection(True)

    def _start_kv_inspection(self, delete):
        if self.busy or self.app.peripheral_busy:
            return
        try:
            device = self.app._selected_adb_device(self.app.download_adb_var.get())
            if device.is_boot or device.state != "device":
                raise ValueError("请先开机并选择正常 ADB，BOOT 设备不能读写灵芯 KV")
        except Exception as exc:
            self._show_kv_error(exc)
            return
        self._set_kv_busy(True)
        for variable in self.current_value_fields.values():
            variable.set("读取中")
        self.current_kv.set("正在读取所选设备 KV…")
        self.kv_read_status.set("正在读取当前板子 KV…")
        def worker():
            try:
                self.app._shutdown_peripherals()
                config = s.inspect_factory_kv_via_adb(self.app.adb_path, device)
                self.messages.put(("kv_inspected", (delete, device, config)))
            except Exception as exc:
                self.messages.put(("kv_operation_error", "读取当前 KV 失败：" + str(exc)))
        threading.Thread(target=worker, daemon=True).start()

    def _clear_inspected_kv(self, device, config):
        def worker():
            try:
                result = s.clear_factory_kv_for_device(self.app.adb_path, device, config, lambda _text: None)
                self.messages.put(("kv_cleared", result))
            except Exception as exc:
                self.messages.put(("kv_operation_error", "删除当前 KV 失败：" + str(exc)))
        threading.Thread(target=worker, daemon=True).start()

    def cancel_download(self):
        if self.busy and str(self.cancel_button.cget("state")) != "disabled":
            self.cancel_event.set()
            self.cancel_button.configure(state="disabled")
            self.hint.set("正在取消并释放串口；镜像可能不完整，请重新完整下载后再开机。")

    def toggle_settings(self):
        if self.busy or self.app.peripheral_busy: return
        if self.settings_panel.winfo_manager(): self.settings_panel.pack_forget()
        else: self.settings_panel.pack(fill="x", pady=8, before=self.auth_panel)

    def toggle_log(self):
        if self.show_log.get(): self.log_panel.pack(fill="x")
        else: self.log_panel.pack_forget()

    def connect_board(self):
        if self.busy or self.app.peripheral_busy: return
        self.app.refresh_targets()
        self.current_stage.set("设备连接 · 选择正常 ADB")
        self.hint.set("选择左侧正常 ADB，再点 ① 写入 KV；已有配置可直接点 ② 设备测试。工具自动读取并校验 ChipID。")

    def _initialize_operation(self, mode):
        """Safely start another operation without a mandatory next-board click."""
        if self.busy or self.app.peripheral_busy:
            return False
        status = (self.last_result or {}).get("status")
        if status in {"PENDING", "INTERRUPTED"}:
            if not messagebox.askyesno(
                "上一轮尚未完成",
                "上一轮待确认或未完成，追溯记录会保留。确定开始新的操作？",
            ):
                return False
        self.last_result = self.flow = None
        if mode != "test":
            self.written_config = None
            self.kv_error.set("KV：尚未执行写入")
            self.kv_result.set("步骤 1 · 写入 KV：未执行")
        self.test_result.set("步骤 2 · 设备测试：未执行")
        self.test_detail_box.pack_forget()
        if mode == "serial":
            self.app.download_adb_var.set("")
        if mode != "test":
            self._clear_authorization()
        self.manual_panel.pack_forget()
        self.confirm_button.configure(state="disabled")
        for variable in self.manual.values(): variable.set("未确认")
        for key, variable in self.steps.items():
            if mode != "test" or key == "test": variable.set("等待开始")
        self.current_stage.set("准备 · COM 下载" if mode == "serial" else ("步骤 2 · 设备测试" if mode == "test" else "步骤 1 · 写入 KV"))
        self.current_detail.set("新流程尚未开始；上一轮已保留在追溯记录中。")
        self.log.configure(state="normal")
        self.log.delete("1.0", "end")
        self.log.configure(state="disabled")
        self.result_text.set("未开始 · 上一轮结果已保留；请核对当前 PCB。")
        self.result_label.configure(foreground="#16344A")
        self.flash_progress_bar.stop()
        self.flash_progress_bar.configure(mode="determinate", value=0)
        self.flash_progress_text.set("已完成 0 / 0 BIN · 等待下载")
        self.hint.set("本批设置已保留。裸板先下载镜像；已有固件可开机、刷新连接后写入 KV 或测试。")
        self.refresh_inventory(preserve_current=mode == "test")
        if mode == "serial": self.flash_panel.pack(fill="x")
        else: self.flash_panel.pack_forget()
        self._sync_actions()
        return True

    def _sync_actions(self):
        if not hasattr(self, "rail_buttons"): return
        busy = self.busy or self.app.peripheral_busy
        for button in (self.kv_read_button, self.kv_delete_button, *self.rail_buttons):
            button.configure(state="disabled" if busy else "normal")
        for button in self.rail_buttons: button.configure(style="Production.TButton")
        for widget in (self.target, self.port): widget.configure(state="disabled" if busy else "readonly")
        device = self.app.adb_device_map.get(self.app.download_adb_var.get())
        ready = bool(device and device.state == "device" and not device.is_boot)
        for button in (self.provision_button, self.test_button):
            button.configure(state="normal" if ready and not busy else "disabled")
        if not busy:
            button = self.test_button if (self.last_result or {}).get("status") == "PROVISIONED" else self.provision_button if ready else self.connect_button
            button.configure(style="Next.Production.TButton")

    def _browse_firmware(self):
        path = filedialog.askopenfilename(title="选择量产固件包", filetypes=[("LPK", "*.lpk")])
        if path:
            self.firmware.set(path)

    def _browse_workbook(self):
        path = filedialog.askopenfilename(title="选择授权库存表", filetypes=[("Excel", "*.xlsx")])
        if path:
            self.app.lingxin_workbook_var.set(path)
            self.app.lingxin_workbook = Path(path)
            self.refresh_inventory()

    def _apply_template(self, _event=None):
        self.app._apply_selftest_template(self.app.selftest_template_var.get())
        self.app.selftest_item_vars["servo_manual"].set(False)

    def _save_template(self):
        self.app.selftest_item_vars["servo_manual"].set(False)
        self.app._save_selftest_template()

    def _show_authorization(self, row):
        state = "候选记录 · 尚未绑定" if row.get("preview") else {"RESERVED": "已预留", "VERIFIED": "KV 已校验", "COMPLETE": "Excel 已回填"}.get(row.get("state"), "本机绑定")
        total = int(row.get("total") or len(self._inventory_rows) or 1)
        position = row.get("position")
        if not position:
            position = next((index for index, item in enumerate(self._inventory_rows, 1)
                             if item.get("row") == row.get("row")), 1)
        prefix = "授权候选（尚未绑定）" if row.get("preview") else "当前设备已绑定"
        self.authorization_text.set(
            f"{prefix}：第 {position}/{total} 条 · Excel 第 {row['row']} 行 · SN {row['sn']} · {state}"
        )
        for key, variable in self.authorization_fields.items():
            variable.set(state if key == "state" else str(row.get(key) or ("写入时读取" if key == "chip" else "—")))
        for key, variable in self.credential_fields.items(): variable.set(row.get(key, ""))

    def _toggle_credentials(self):
        if self.show_credentials.get(): self.credential_details.pack(fill="x", pady=5)
        else: self.credential_details.pack_forget()

    def _copy_credential(self, key):
        self.clipboard_clear()
        self.clipboard_append(self.credential_fields[key].get())

    def _clear_authorization(self):
        self.authorization_text.set("当前设备尚未关联本次写入记录；请读取 KV 或执行写入。")
        for variable in self.authorization_fields.values(): variable.set("—")
        for variable in self.credential_fields.values(): variable.set("")

    def refresh_inventory(self, preserve_current=False):
        if self.busy:
            return
        try:
            rows = BindingStore(Path(self.app.lingxin_workbook_var.get().strip())).inventory()
            self._inventory_rows = rows
            available = [r for r in rows if r["state"] == "AVAILABLE"]
            next_row = available[0] if available else None
            position = rows.index(next_row) + 1 if next_row else 0
            self.inventory_summary.set(
                f"授权总条数 {len(rows)}；可用 {len(available)}；已用/预留 {len(rows)-len(available)}。"
                + (f" 当前候选第 {position}/{len(rows)} 条 · Excel 第 {next_row['row']} 行 · {next_row['sn']}"
                   if next_row else " 无空闲授权，仅可复测已有绑定。")
            )
            if not preserve_current:
                if next_row:
                    self._show_authorization({**next_row, "preview": True, "position": position, "total": len(rows)})
                else:
                    self._clear_authorization()
                    self.authorization_text.set("没有未写入记录；如为返修板，识别 ChipID 后显示其原绑定行。")
        except Exception as exc:
            self.inventory_summary.set(f"授权表未就绪：{exc}")
            if not preserve_current:
                self._clear_authorization()
                self.authorization_text.set("请选择有效的授权 Excel 后点击解析。")

    def _freeze_setup(self, frozen):
        if frozen:
            def walk(widget):
                for child in widget.winfo_children():
                    if isinstance(child, (ttk.Entry, ttk.Combobox, ttk.Button, ttk.Checkbutton)):
                        self._frozen[child] = str(child.cget("state"))
                        child.configure(state="disabled")
                    walk(child)
            walk(self.setup)
            walk(self.tests_setup)
        else:
            for widget, state in self._frozen.items(): widget.configure(state=state)
            self._frozen.clear()

    def refresh_targets(self):
        self.target.configure(values=list(self.app.adb_device_map))
        self.port.configure(values=list(self.app.serial_port_map))

    def start(self, mode="serial"):
        if self.app.peripheral_busy or self.busy:
            messagebox.showinfo("量产", "正在操作设备，请等待当前任务完成")
            return
        try:
            if mode not in {"serial", "adb", "test"}: raise ValueError("未知操作")
            self.active_operation = {"serial": "com_download", "adb": "adb_provision", "test": "adb_test"}[mode]
            firmware = Path(self.firmware.get().strip()).resolve()
            workbook = Path(self.app.lingxin_workbook_var.get().strip()).resolve()
            if mode == "serial" and not firmware.is_file():
                raise ValueError("阶段 1 请选择有效的固件 LPK")
            if mode == "adb" and not workbook.is_file():
                raise ValueError("写入 KV 请选择有效的授权 Excel")
            metadata = {"batch": self.batch.get().strip(), "station": self.station.get().strip(), "operator": self.operator.get().strip(),
                        "selected": [k for k in self.app._selected_selftest_items() if k in self.test_items], "duration_seconds": int(self.app.selftest_duration_var.get()) if mode == "test" else 5,
                        "template": self.app.selftest_template_var.get(), "expected_version": self.expected_version.get().strip()}
            if not all(metadata[key] for key in ("batch", "station", "operator")) or (mode == "test" and not metadata["selected"]):
                raise ValueError("请填写批次、工位、操作员，并至少勾选一个测试项目")
            if mode == "test": s.validate_selftest_duration(metadata["duration_seconds"])
            device = self.app._selected_adb_device(self.app.download_adb_var.get()) if mode != "serial" else None
            if mode != "serial" and (not device or device.is_boot or device.state != "device"):
                raise ValueError("请手动开机，刷新并选择正常 ADB 设备；BOOT 设备不能配参")
            port = self.app._selected_serial_port(self.app.download_serial_var.get()) if mode == "serial" else ""
            metadata.update(operation=self.active_operation,
                            operator_target_confirmed=False, target=device.display_name if device else port)
            baud = int(self.app.download_baud_var.get())
            if mode == "serial" and not port:
                raise ValueError("请选择裸 PCB 所连接的 COM 串口")
            settings = {"batch": metadata["batch"], "station": metadata["station"], "operator": metadata["operator"],
                        "firmware": str(firmware), "expected_version": metadata["expected_version"]}
            temp = self.config_path.with_suffix(".tmp")
            temp.write_text(json.dumps(settings, ensure_ascii=False, indent=2), encoding="utf-8")
            temp.replace(self.config_path)
        except Exception as exc:
            messagebox.showerror("开始前检查", str(exc))
            return
        if not self._initialize_operation(mode):
            return
        self.cancel_event.clear()
        self.cancel_button.configure(state="normal" if mode == "serial" else "disabled")
        self.busy = self.app.peripheral_busy = True
        self._sync_actions()
        self.manual_panel.pack_forget()
        self._freeze_setup(True)
        self.start_button.configure(state="disabled")
        self.provision_button.configure(state="disabled")
        self.confirm_button.configure(state="disabled")
        for tab in self.notebook.tabs():
            if tab != str(self):
                self.notebook.tab(tab, state="disabled")
        for key, value in self.steps.items():
            if mode != "test" or key == "test": value.set("等待开始")
        for value in self.manual.values(): value.set("未确认")
        self.current_stage.set("准备 · COM 下载" if mode == "serial" else ("步骤 2 · 设备测试" if mode == "test" else "步骤 1 · 写入 KV"))
        self.current_detail.set("解析并固定 LPK 文件。" if mode == "serial" else ("仅读取当前配置并测试，不写入 KV。" if mode == "test" else "读取 ChipID，分配或沿用授权，写入后独立回读。"))
        self.result_text.set("处理中，请勿拔线；结束后会明确显示通过 / 失败 / 待确认。")
        self.hint.set("写入 KV 与设备测试独立执行；重试写入沿用原绑定 SN，测试不会消耗授权。")
        def worker():
            try:
                self.app._shutdown_peripherals()
                if mode != "serial":
                    hardware = ProductionHardware(
                        self.app.adb_path, self.app.cskburn_path, device, None, "adb", "", 3000000,
                        lambda event: self.messages.put(("flash_progress", event)),
                    )
                    self.flow = ProductionFlow(self.store, hardware, lambda *event: self.messages.put(("event", event)))
                    self.messages.put(("done", self.flow.test_board(metadata) if mode == "test" else self.flow.run(workbook, metadata)))
                    return
                with tempfile.TemporaryDirectory(prefix="mass-production-") as temp:
                    # Snapshot the chosen package before hashing or using it; edits cannot race a run.
                    snapshot = Path(temp) / "firmware.lpk"
                    shutil.copyfile(firmware, snapshot)
                    images = s.verify_lpk(snapshot)
                    chosen = [i for i in images if mode != "adb" or int(i.addr, 16) != 0]
                    if not chosen:
                        raise ValueError("没有可下载分区；ADB 不允许覆盖 boot，请用串口高级下载")
                    if not any(i.name == "app" or int(i.addr, 16) == 0x600000 for i in chosen):
                        raise ValueError("一键量产固件包必须包含 app 分区；仅资源更新请使用高级下载")
                    if mode == "serial" and not any(int(i.addr, 16) == 0 for i in chosen):
                        raise ValueError("裸 PCB 串口量产必须包含 boot 分区，请选择完整 LPK")
                    metadata["firmware"] = {"file": firmware.name, "sha256": hashlib.sha256(snapshot.read_bytes()).hexdigest(),
                                            "partitions": [{"name": i.name, "address": i.addr, "size": i.size, "md5": i.md5} for i in chosen]}
                    hardware = ProductionHardware(
                        self.app.adb_path, self.app.cskburn_path, device, snapshot, mode, port, baud,
                        lambda event: self.messages.put(("flash_progress", event)),
                    )
                    hardware.selected_names = [i.name for i in chosen]
                    hardware.cancel_event = self.cancel_event
                    self.flow = ProductionFlow(self.store, hardware, lambda *event: self.messages.put(("event", event)))
                    self.messages.put(("done", self.flow.run(workbook, metadata)))
            except KeyboardInterrupt as exc:
                detail = "操作已中断" + (f"：{exc}" if str(exc) else "")
                self.messages.put(("done", {"operation": self.active_operation, "status": "INTERRUPTED", "error": detail}))
            except Exception as exc:
                self.messages.put(("done", {"operation": self.active_operation, "status": "FAIL", "error": str(exc)}))
        threading.Thread(target=worker, daemon=True).start()

    def _append(self, line):
        self.log.configure(state="normal")
        self.log.insert("end", line + "\n")
        if int(self.log.index("end-1c").split(".")[0]) > 350:
            self.log.delete("1.0", "100.0")
        self.log.see("end")
        self.log.configure(state="disabled")

    def _pump(self):
        while True:
            try: kind, payload = self.messages.get_nowait()
            except queue.Empty: break
            if kind == "event":
                step, status, detail = payload
                if status == "READBACK":
                    self._display_current_kv(detail, "本次独立回读 KV" if step == "kv" else "测试前读取的当前 KV")
                    continue
                if status == "BINDING":
                    self._show_authorization(detail)
                    continue
                self.current_stage.set(STEP_NAMES[step] + " · " + LABELS.get(status, "进行中"))
                self.current_detail.set(str(detail)[-500:])
                if step == "test" and status == "RUNNING":
                    self.hint.set(str(detail))
                if step == "kv" and status == "FAIL":
                    self._show_kv_error(detail)
                if status == "PROGRESS":
                    self.steps[step].set(f"检测中 · 剩余 {detail} 秒")
                else:
                    if status in LABELS: self.steps[step].set(LABELS[status])
                    self._append(f"{datetime.now():%H:%M:%S}  {STEP_NAMES[step]}  {detail}")
            elif kind == "kv_inspected":
                delete, device, config = payload
                self._display_current_kv(config)
                if delete and messagebox.askyesno(
                    "确认删除当前设备 KV",
                    f"设备：{device.display_name}\nChipID：{config.get('chip_id')}\n"
                    f"当前 SN：{config.get('sn') or '未读到 / 未配置'}\n\n"
                    "将删除本设备灵芯 AppId、License、SN、AppCode、Device Code。\n"
                    "Excel 和本机绑定记录保留，重试仍沿用原授权。确认删除？",
                ):
                    self._clear_inspected_kv(device, config)
                else:
                    self._set_kv_busy(False)
            elif kind == "kv_cleared":
                self._reset_current_kv()
                self.kv_error.set("KV：已删除")
                self.kv_result.set("步骤 1 · KV 已删除，需重新写入")
                self.test_result.set("步骤 2 · 设备测试：未执行")
                self._display_current_kv(payload, "删除完成 · 当前 KV 回读")
                self.last_result = self.flow = None
                self.manual_panel.pack_forget()
                self.confirm_button.configure(state="disabled")
                self.result_text.set("当前设备 KV 已删除；请重新核对设备，写 KV 并测试。")
                self.hint.set("Excel 和本机绑定记录已保留，重试沿用原授权。")
                self._set_kv_busy(False)
            elif kind == "kv_operation_error":
                self._show_kv_error(payload)
                self.kv_read_status.set(str(payload))
                for variable in self.current_value_fields.values():
                    variable.set("未确认 · 请重新读取")
                self.current_kv.set(str(payload) + "\n请重新读取当前 KV，确认设备状态。")
                self._set_kv_busy(False)
            elif kind == "flash_progress":
                self.flash_panel.pack(fill="x")
                event = payload
                completed = int(event.get("completed", 0))
                total = int(event.get("total", 0))
                file_name = event.get("file") or event.get("name") or "未知 BIN"
                addr = event.get("addr") or "未知地址"
                stage = event.get("stage") or event.get("status") or "处理中"
                percent = event.get("percent")
                self.flash_progress_text.set(
                    f"已完成 {completed} / {total} BIN · 当前 {file_name} · {addr} · {stage}"
                    + ("" if percent is None else f" {percent}%")
                )
                self.current_stage.set(f"COM 下载 · {stage}")
                self.current_detail.set(f"{file_name} / {addr} / {stage}")
                self.flash_progress_bar.stop()
                self.flash_progress_bar.configure(mode="determinate", value=100 * completed / total if total else 0)
                self.steps["flash"].set(f"已完成 {completed}/{total} · {stage}")
            elif kind == "done":
                self.cancel_button.configure(state="disabled")
                self.busy = self.app.peripheral_busy = False
                self._freeze_setup(False)
                for tab in self.notebook.tabs(): self.notebook.tab(tab, state="normal")
                self.start_button.configure(state="normal")
                self.provision_button.configure(state="normal")
                self.last_result = payload
                self.manual_panel.pack_forget()
                status = payload["status"]
                operation = payload.get("operation", "com_download" if status == "FLASHED" else getattr(self, "active_operation", "adb_test"))
                report = payload.get("report") or {}
                error = payload.get("error") or "；".join(
                    f"{name}：{value}" for name, value in report.get("checks", {}).items()
                    if not str(value).startswith("通过"))
                self.current_stage.set({"com_download": "COM 下载", "adb_provision": "步骤 1 · 写入 KV", "adb_test": "步骤 2 · 设备测试"}[operation] + " · " + LABELS[status])
                self.current_detail.set(error or payload.get("detail", "本次结果已保存。"))
                self.result_text.set(f"ChipID {payload.get('chip') or '未识别'}  SN {payload.get('sn') or '未分配'}")
                self.result_label.configure(foreground=COLORS.get(status, "#16344A"))
                if operation != "com_download": self.flash_panel.pack_forget()
                if operation == "adb_provision":
                    kv_ok, excel_ok = payload.get("kv_status") == "PASS", payload.get("excel_status") == "PASS"
                    self.kv_result.set("步骤 1 · 设备 KV：" + ("写入 / 回读成功" if kv_ok else "未确认成功") + "；Excel：" + ("已回填" if excel_ok else "未完成"))
                    self.kv_result_label.configure(foreground=COLORS["PASS" if kv_ok and excel_ok else "FAIL"])
                    if payload.get("binding"): self._show_authorization(payload["binding"])
                    if kv_ok and payload.get("config"):
                        self.written_config = dict(payload["config"])
                        self._display_current_kv(payload["config"], "写入后独立回读通过")
                    self.kv_error.set(error or f"KV 成功 · Excel 第 {payload.get('row', '—')} 行 · SN {payload.get('sn', '')}")
                    self.kv_error_box.configure(foreground=COLORS["PASS" if kv_ok and excel_ok else "FAIL"])
                    self.hint.set("写入完成，尚未测试。请点击左侧 ② 设备测试。" if status == "PROVISIONED" else "请按 KV / Excel 各自结果处理后重试写入；不会自动开始测试。")
                elif operation == "adb_test":
                    if self.written_config and payload.get("chip") and payload["chip"] != self.written_config.get("chip_id"):
                        self._reset_current_kv()
                    self.test_result.set("步骤 2 · 设备测试：" + LABELS[status])
                    self.test_result_label.configure(foreground=COLORS.get(status, "#946400"))
                    self.test_detail.set(error or ("所有已选测试项目通过。" if status == "PASS" else "本次测试未完成，请查看执行明细。"))
                    self.test_detail_box.configure(foreground=COLORS["PASS" if status == "PASS" else "FAIL"])
                    self.test_detail_box.pack(fill="x", pady=(4, 0))
                    self.hint.set("本步骤仅测试，未写入 KV；上方 KV 写入结果保持独立。")
                    if status == "PENDING":
                        self.manual_panel.pack(fill="x", pady=6, before=self.auth_panel)
                        self.confirm_button.configure(state="normal")
                elif status == "FLASHED":
                    self.current_stage.set("COM 下载完成 · 下一步：手动开机")
                    self.result_text.set("下载及校验完成，请长按电源键开机。")
                    self.hint.set("开机后刷新连接 → 选择正常 ADB → ① 写入 KV → ② 设备测试。")
                else:
                    self.hint.set(error or "下载未完成，请查看执行明细。")
                if status in {"FAIL", "INTERRUPTED"}:
                    self._append(error or "本步骤未完成")
                self.content_canvas.yview_moveto(0)
                self.refresh_trace()
                self.refresh_inventory(preserve_current=True)
                self._sync_actions()
            elif kind == "confirmation_error":
                self.busy = self.app.peripheral_busy = False
                self.start_button.configure(state="normal")
                self.provision_button.configure(state="normal")
                self.confirm_button.configure(state="normal")
                self.hint.set(str(payload))
                self._append(f"人工结果未保存：{payload}")
                self._sync_actions()
        self.after(150, self._pump)

    def confirm(self):
        if self.busy or self.app.peripheral_busy or not self.last_result or not self.flow:
            return
        try:
            selected = self.last_result["report"]["selected"]
            values = {key: var.get() for key, var in self.manual.items() if key in selected}
            if not values:
                raise ValueError("没有待人工确认项目，请排查自动检测警告后重测")
            if any(value not in {"通过", "失败"} for value in values.values()):
                raise ValueError("请确认所有已选人工项目，再保存")
        except Exception as exc:
            messagebox.showerror("人工结果", str(exc))
            return
        self.busy = self.app.peripheral_busy = True
        self._sync_actions()
        self.start_button.configure(state="disabled")
        self.provision_button.configure(state="disabled")
        self.confirm_button.configure(state="disabled")
        self.hint.set("正在复核同一设备的 KV 和固件版本，核对后保存人工结果，请勿拔线。")
        result = dict(self.last_result)
        def worker():
            try:
                self.app._shutdown_peripherals()
                status, report = self.flow.confirm_manual(result["id"], values)
                result.update(status=status, report=report, error="")
                self.messages.put(("event", ("test", status, "\n".join(report["lines"]))))
                self.messages.put(("done", result))
            except Exception as exc:
                self.messages.put(("confirmation_error", str(exc)))
        threading.Thread(target=worker, daemon=True).start()

    def _build_trace(self):
        row = ttk.Frame(self.trace_tab)
        row.pack(fill="x")
        ttk.Label(row, text="批次（空为全部）").pack(side="left")
        ttk.Entry(row, textvariable=self.filter_batch, width=22).pack(side="left", padx=6)
        ttk.Label(row, text="查找 SN / ChipID").pack(side="left")
        ttk.Entry(row, textvariable=self.search, width=30).pack(side="left", padx=6)
        ttk.Button(row, text="查询", command=self.refresh_trace).pack(side="left")
        ttk.Button(row, text="导出本批良率报表", command=self.export).pack(side="left", padx=8)
        ttk.Label(self.trace_tab, textvariable=self.yield_text, font=("Microsoft YaHei UI", 12, "bold")).pack(anchor="w", pady=12)
        ttk.Label(self.trace_tab, text="良率以批次筛选为准，搜索仅过滤明细；双击记录查看全过程。待确认 / 中断不算通过。", foreground="#526677").pack(anchor="w")
        columns = ("time", "batch", "chip", "sn", "status", "operator")
        self.trace_tree = ttk.Treeview(self.trace_tab, columns=columns, show="headings")
        for key, label, width in zip(columns, ("开始时间", "批次", "ChipID", "SN", "结果", "操作员"), (180, 140, 170, 280, 90, 110)):
            self.trace_tree.heading(key, text=label)
            self.trace_tree.column(key, width=width)
        self.trace_tree.pack(fill="both", expand=True, pady=8)
        self.trace_tree.bind("<Double-1>", self.show_detail)

    def refresh_trace(self):
        batch, search = self.filter_batch.get().strip(), self.search.get().strip().lower()
        rows = self.store.runs(batch)
        for child in self.trace_tree.get_children(): self.trace_tree.delete(child)
        for row in reversed(rows):
            if search and search not in (row["chip"] + row["sn"]).lower(): continue
            self.trace_tree.insert("", "end", iid=row["id"], values=(row["started"], row["metadata"].get("batch"), row["chip"], row["sn"], LABELS.get(row["status"], row["status"]), row["metadata"].get("operator")))
        y = self.store.yield_summary(batch)
        def percent(value): return "无数据" if value is None else f"{value:.1%}"
        self.yield_text.set(f"已识别 {y['devices']} 台    运行 {y['attempts']} 次（未识别 {y['unidentified']} 次）    首次通过率 {percent(y['first_pass_yield'])}    最终通过率 {percent(y['final_yield'])}    待确认 {y['pending']} 台")

    def show_detail(self, _event=None):
        selected = self.trace_tree.selection()
        if not selected: return
        run = next(r for r in self.store.runs() if r["id"] == selected[0])
        window = tk.Toplevel(self)
        window.title("设备追溯详情")
        window.geometry("1050x650")
        text = tk.Text(window, wrap="word")
        text.pack(fill="both", expand=True)
        text.insert("end", json.dumps({**run, "steps": self.store.events(run["id"])}, ensure_ascii=False, indent=2))
        text.configure(state="disabled")

    def export(self):
        target = filedialog.asksaveasfilename(title="导出良率报表", defaultextension=".xlsx", filetypes=[("Excel", "*.xlsx")],
                                             initialfile=f"良率报表-{datetime.now():%Y%m%d-%H%M%S}.xlsx")
        if not target: return
        try:
            self.store.export(Path(target), self.filter_batch.get().strip())
            messagebox.showinfo("报表已导出", f"包含良率汇总、运行明细、步骤记录。\n{target}")
        except Exception as exc:
            messagebox.showerror("报表导出失败", str(exc))
