from __future__ import annotations

import os
import queue
import subprocess
import sys
import tempfile
import threading
import time
import webbrowser
import tkinter as tk
from pathlib import Path
from tkinter import filedialog, messagebox, simpledialog, ttk
from tkinterdnd2 import DND_FILES, TkinterDnD

if __package__ in {None, ""}:
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from test_tool.mic_test_audio import collect_test_window
from test_tool.mass_tool_support import (
    DEFAULT_LPK_LAYOUT,
    DEFAULT_SELF_TEST_SELECTION,
    DEFAULT_SERIAL_BAUD,
    SELF_TEST_ITEM_LABELS,
    SELF_TEST_DURATIONS,
    AdbDevice,
    AdbMonitor,
    ChipIdWorkbookStore,
    LingxinWorkbookStore,
    SelfTestTemplateStore,
    V2BenchServer,
    app_runtime_dir,
    bundled_adb,
    bundled_cskburn,
    bundled_recovery_boot,
    clear_lingxin_config_via_adb,
    create_lpk,
    data_dir,
    default_lingxin_workbook,
    flash_lpk_via_adb,
    flash_lpk_via_serial,
    evaluate_summary_snapshot,
    load_lpk_manifest,
    materialize_download_lpk,
    list_adb_devices,
    list_serial_ports,
    normalize_chip_id,
    normalize_flash_addr,
    persist_lingxin_config_via_adb,
    read_chip_id_via_adb,
    read_chip_id_via_serial,
    read_lingxin_config_via_adb,
)
from test_tool.peripheral_suite import (
    MODES, SMOKE_ITEMS, RESULTS, PeripheralServer, make_smoke_report, export_smoke_report,
)
from test_tool.copyable_fields import CopyableText, copyable_entry
from test_tool.production_ui import ProductionPanel
from test_tool.production_flow import provision_bound
from test_tool.production_store import TOOL_VERSION, OperatorLease, BindingStore
from test_tool.kv_repair_ui import RepairPanel


class MassProductionApp(TkinterDnD.Tk):
    def __init__(self) -> None:
        super().__init__()
        self.title(f"LifelikeCoreMassTool {TOOL_VERSION} · 量产工作台")
        self.geometry("1360x900")
        self.minsize(1180, 760)

        self.ui_queue: queue.Queue[tuple[str, tuple]] = queue.Queue()
        self.adb_path = bundled_adb()
        self.cskburn_path = bundled_cskburn()
        self.workbook_store = ChipIdWorkbookStore()
        self.monitor = AdbMonitor(self.adb_path)
        self.dashboard = V2BenchServer(self.adb_path)
        self.peripheral = PeripheralServer(self.adb_path)
        self.peripheral_busy = False
        self.smoke_device = None
        self.smoke_chip_id = None
        self.smoke_mode = None
        self.last_smoke_snapshot = {}
        self.adb_devices: list[AdbDevice] = []
        self.serial_ports = []
        self.adb_device_map: dict[str, AdbDevice] = {}
        self.serial_port_map: dict[str, str] = {}
        self.current_workbook = self.workbook_store.session_file
        self.lingxin_store = LingxinWorkbookStore()
        self.selftest_template_store = SelfTestTemplateStore()
        self.lingxin_workbook = default_lingxin_workbook()
        self.status_vars: dict[str, tk.StringVar] = {}
        self.lpk_row_vars: dict[str, dict[str, tk.StringVar]] = {}
        self.download_images: list[dict] = []

        self.download_mode_var = tk.StringVar(value="adb")
        self.download_lpk_var = tk.StringVar()
        self.download_adb_var = tk.StringVar()
        self.download_serial_var = tk.StringVar()
        self.download_baud_var = tk.StringVar(value=str(DEFAULT_SERIAL_BAUD))
        self.download_summary_var = tk.StringVar(value="未加载 LPK")
        self.download_overall_var = tk.DoubleVar(value=0.0)
        self.dashboard_url_var = tk.StringVar(value="网页工作台未启动")
        self.monitor_target_var = tk.StringVar()
        self.peer_target_var = tk.StringVar()
        self.smoke_session_var = tk.StringVar(value="尚未建立检测会话；单次读数不等于功能通过")
        self.smoke_results = {item: tk.StringVar(value="未测") for item in SMOKE_ITEMS}
        self.smoke_note_var = tk.StringVar()
        self.chip_source_var = tk.StringVar(value="adb")
        self.chip_target_var = tk.StringVar()
        self.chip_serial_var = tk.StringVar()
        self.chip_baud_var = tk.StringVar(value="921600")
        self.workbook_var = tk.StringVar(value=self.current_workbook.name)
        self.workbook_path_var = tk.StringVar(value=str(self.current_workbook))
        self.workbook_stats_var = tk.StringVar(value="0 条记录")
        self.edit_chip_id_var = tk.StringVar()
        self.edit_source_var = tk.StringVar(value="adb")
        self.lingxin_target_var = tk.StringVar()
        self.lingxin_workbook_var = tk.StringVar(
            value="" if self.lingxin_workbook is None else str(self.lingxin_workbook)
        )
        self.lingxin_stats_var = tk.StringVar(value="未选择 Excel")
        self.lingxin_next_var = tk.StringVar(value="下一条待导入：-")
        self.lingxin_device_config_var = tk.StringVar(
            value="尚未读取设备当前配置\n\n请先选择 ADB 目标，然后点击“读取当前配置”。"
        )
        self.selftest_item_vars = {
            key: tk.BooleanVar(value=key in DEFAULT_SELF_TEST_SELECTION)
            for key in SELF_TEST_ITEM_LABELS
        }
        self.selftest_template_var = tk.StringVar()
        self.selftest_duration_var = tk.StringVar(value="20")
        self.lpk_output_var = tk.StringVar(
            value=str(data_dir() / "LifelikeCore_mass_package.lpk")
        )

        self._build_ui()
        self.refresh_targets()
        self.refresh_workbook_files(select=self.current_workbook.name)
        self.load_chip_rows()
        self._refresh_lingxin_rows()
        self.after(200, self._pump_ui_queue)
        self.after(500, self._refresh_monitor_view)
        self.protocol("WM_DELETE_WINDOW", self._on_close)

    def _build_ui(self) -> None:
        root = ttk.Frame(self, padding=10)
        root.pack(fill="both", expand=True)

        top = ttk.Frame(root)
        top.pack(fill="x")
        ttk.Label(
            top,
            text=(
                f"运行目录：{app_runtime_dir()}    "
                f"ADB：{self.adb_path.name}    "
                f"CSKBurn：{self.cskburn_path.name}"
            ),
        ).pack(side="left", anchor="w")

        notebook = ttk.Notebook(root)
        self.notebook = notebook
        notebook.pack(fill="both", expand=True, pady=(8, 0))

        self.tab_download = ttk.Frame(notebook, padding=10)
        self.tab_lingxin = ttk.Frame(notebook, padding=10)
        self.tab_status = ttk.Frame(notebook, padding=10)
        self.tab_chipid = ttk.Frame(notebook, padding=10)
        self.tab_lpk = ttk.Frame(notebook, padding=10)

        notebook.add(self.tab_download, text="下载")
        notebook.add(self.tab_lingxin, text="灵芯配置")
        notebook.add(self.tab_status, text="外设状态")
        notebook.add(self.tab_chipid, text="ChipID")
        notebook.add(self.tab_lpk, text="LPK 合成")

        self._build_download_tab()
        self._build_lingxin_tab()
        self._build_status_tab()
        self._build_chipid_tab()
        self._build_lpk_tab()
        self.production_panel = ProductionPanel(self, notebook)
        notebook.insert(0, self.production_panel, text="量产操作")
        self.repair_panel = RepairPanel(self, notebook)
        notebook.insert(1, self.repair_panel, text="KV 查询 / 补录")
        notebook.select(self.production_panel)

    def _build_download_tab(self) -> None:
        top = ttk.LabelFrame(self.tab_download, text="镜像下载", padding=10)
        top.pack(fill="x")

        ttk.Label(top, text="LPK 文件").grid(row=0, column=0, sticky="w")
        ttk.Entry(top, textvariable=self.download_lpk_var, width=90).grid(
            row=0, column=1, sticky="ew", padx=6
        )
        ttk.Button(top, text="选择", command=self._browse_download_lpk).grid(row=0, column=2)

        ttk.Label(top, text="下载方式").grid(row=1, column=0, sticky="w", pady=(8, 0))
        mode_box = ttk.Frame(top)
        mode_box.grid(row=1, column=1, sticky="w", pady=(8, 0))
        ttk.Radiobutton(
            mode_box, text="ADB", variable=self.download_mode_var, value="adb",
            command=self._sync_mode_visibility
        ).pack(side="left")
        ttk.Radiobutton(
            mode_box, text="串口", variable=self.download_mode_var, value="serial",
            command=self._sync_mode_visibility
        ).pack(side="left", padx=(10, 0))
        ttk.Button(top, text="刷新设备", command=self.refresh_targets).grid(
            row=1, column=2, pady=(8, 0)
        )

        self.download_adb_frame = ttk.Frame(top)
        self.download_adb_frame.grid(row=2, column=1, sticky="ew", pady=(8, 0))
        ttk.Label(self.download_adb_frame, text="ADB 目标").pack(side="left")
        self.download_adb_combo = ttk.Combobox(
            self.download_adb_frame, textvariable=self.download_adb_var, state="readonly", width=72
        )
        self.download_adb_combo.pack(side="left", padx=(8, 0), fill="x", expand=True)

        self.download_serial_frame = ttk.Frame(top)
        self.download_serial_frame.grid(row=3, column=1, sticky="ew", pady=(8, 0))
        ttk.Label(self.download_serial_frame, text="串口").pack(side="left")
        self.download_serial_combo = ttk.Combobox(
            self.download_serial_frame, textvariable=self.download_serial_var, state="readonly", width=40
        )
        self.download_serial_combo.pack(side="left", padx=(8, 12))
        ttk.Label(self.download_serial_frame, text="波特率").pack(side="left")
        ttk.Combobox(
            self.download_serial_frame,
            textvariable=self.download_baud_var,
            state="readonly",
            values=("1500000", "3000000", "6000000"),
            width=12,
        ).pack(side="left", padx=(8, 0))

        action_box = ttk.Frame(top)
        action_box.grid(row=4, column=1, sticky="w", pady=(12, 0))
        ttk.Button(action_box, text="解析 LPK", command=self._load_download_manifest_from_entry).pack(side="left")
        ttk.Button(action_box, text="添加 BIN", command=self._browse_download_bins).pack(side="left", padx=(10, 0))
        ttk.Button(action_box, text="开始下载", command=self._start_download).pack(side="left", padx=(10, 0))
        self.download_cancel_event = threading.Event()
        self.download_cancel_button = ttk.Button(action_box, text="取消下载", state="disabled", command=self._cancel_download)
        self.download_cancel_button.pack(side="left", padx=8)

        top.columnconfigure(1, weight=1)

        manifest_frame = ttk.LabelFrame(self.tab_download, text="镜像清单", padding=8)
        manifest_frame.pack(fill="x", pady=(10, 0))
        manifest_toolbar = ttk.Frame(manifest_frame)
        manifest_toolbar.pack(fill="x")
        ttk.Label(
            manifest_toolbar,
            textvariable=self.download_summary_var,
        ).pack(side="left", anchor="w")
        ttk.Label(manifest_toolbar, text="可把 BIN 拖到空白处添加，拖到某行文件名上替换").pack(side="left", padx=(16, 0))
        ttk.Button(manifest_toolbar, text="全选", command=self._select_all_download_images).pack(side="right")
        ttk.Button(manifest_toolbar, text="全不选", command=self._clear_download_images).pack(side="right", padx=(8, 0))
        ttk.Button(manifest_toolbar, text="ADB 推荐", command=self._select_adb_safe_images).pack(side="right", padx=(8, 0))
        ttk.Button(manifest_toolbar, text="添加 Recovery Boot 修复", command=self._add_recovery_boot).pack(side="right", padx=(8, 0))
        header = ttk.Frame(manifest_frame)
        header.pack(fill="x", pady=(8, 0))
        for column, text, width in (
            (0, "下载", 8),
            (1, "镜像", 12),
            (2, "地址", 14),
            (3, "文件", 42),
            (4, "大小", 12),
            (5, "进度", 18),
            (6, "操作", 18),
        ):
            ttk.Label(header, text=text, width=width, anchor="w").grid(row=0, column=column, sticky="w", padx=(0, 6))

        self.download_manifest_rows = ttk.Frame(manifest_frame)
        self.download_manifest_rows.pack(fill="x", pady=(6, 0))
        self.download_manifest_rows.drop_target_register(DND_FILES)
        self.download_manifest_rows.dnd_bind("<<Drop>>", self._drop_download_bins)

        progress_box = ttk.Frame(self.tab_download)
        progress_box.pack(fill="x", pady=(8, 0))
        ttk.Label(progress_box, text="总进度").pack(side="left")
        ttk.Progressbar(
            progress_box,
            variable=self.download_overall_var,
            maximum=100,
            mode="determinate",
        ).pack(side="left", fill="x", expand=True, padx=(8, 0))

        log_frame = ttk.LabelFrame(self.tab_download, text="下载日志", padding=8)
        log_frame.pack(fill="both", expand=True, pady=(10, 0))
        self.download_log = tk.Text(log_frame, height=26, wrap="word")
        self.download_log.pack(side="left", fill="both", expand=True)
        scroll = ttk.Scrollbar(log_frame, orient="vertical", command=self.download_log.yview)
        scroll.pack(side="right", fill="y")
        self.download_log.configure(yscrollcommand=scroll.set)

        self._sync_mode_visibility()

    def _build_lingxin_tab(self) -> None:
        top = ttk.LabelFrame(self.tab_lingxin, text="灵芯配置导入", padding=10)
        top.pack(fill="x")

        ttk.Label(
            top,
            text="将 Excel 中 ChipID 为空的下一条记录写入设备 KV；成功后回读芯片 ChipID 并写入该行，非空即表示已写入。",
            wraplength=1100,
            justify="left",
        ).grid(row=0, column=0, columnspan=4, sticky="w")

        ttk.Label(top, text="Excel 文件").grid(row=1, column=0, sticky="w", pady=(10, 0))
        ttk.Entry(top, textvariable=self.lingxin_workbook_var, width=90).grid(
            row=1, column=1, sticky="ew", padx=6, pady=(10, 0)
        )
        ttk.Button(top, text="选择", command=self._browse_lingxin_workbook).grid(
            row=1, column=2, pady=(10, 0)
        )
        ttk.Button(top, text="打开", command=self._open_lingxin_workbook).grid(
            row=1, column=3, pady=(10, 0)
        )

        ttk.Label(top, text="ADB 目标").grid(row=2, column=0, sticky="w", pady=(8, 0))
        self.lingxin_adb_combo = ttk.Combobox(
            top,
            textvariable=self.lingxin_target_var,
            state="readonly",
            width=82,
        )
        self.lingxin_adb_combo.grid(row=2, column=1, sticky="ew", padx=6, pady=(8, 0))
        ttk.Button(top, text="刷新设备", command=self.refresh_targets).grid(row=2, column=2, pady=(8, 0))
        ttk.Button(top, text="刷新表格", command=self._refresh_lingxin_rows).grid(row=2, column=3, pady=(8, 0))

        action = ttk.Frame(top)
        action.grid(row=3, column=1, sticky="w", pady=(12, 0))
        ttk.Button(action, text="查看下一条", command=self._preview_next_lingxin_entry).pack(side="left")
        ttk.Button(action, text="读取当前配置", command=self._read_current_lingxin_config).pack(side="left", padx=(10, 0))
        ttk.Button(action, text="导入下一条", command=self._start_lingxin_import).pack(side="left", padx=(10, 0))
        ttk.Button(action, text="删除设备配置", command=self._start_lingxin_clear).pack(side="left", padx=(10, 0))

        ttk.Label(top, text="统计").grid(row=4, column=0, sticky="nw", pady=(10, 0))
        copyable_entry(top, textvariable=self.lingxin_stats_var).grid(
            row=4, column=1, columnspan=3, sticky="w", padx=6, pady=(10, 0)
        )
        ttk.Label(top, text="待导入").grid(row=5, column=0, sticky="nw", pady=(6, 0))
        copyable_entry(top, textvariable=self.lingxin_next_var, width=100).grid(
            row=5, column=1, columnspan=3, sticky="w", padx=6, pady=(6, 0)
        )
        config_frame = tk.LabelFrame(
            top,
            text="设备当前配置（读取后在这里核对）",
            font=("Microsoft YaHei UI", 11, "bold"),
            fg="#B45309",
            bg="#FFF7D6",
            padx=12,
            pady=10,
            bd=2,
            relief="groove",
        )
        config_frame.grid(row=6, column=0, columnspan=4, sticky="ew", pady=(10, 0))
        self.lingxin_config_label = CopyableText(
            config_frame,
            textvariable=self.lingxin_device_config_var,
            height=6, width=72,
            bg="#FFF7D6",
            fg="#7C2D12",
            font=("Consolas", 12, "bold"),
            padx=6,
            pady=4,
        )
        self.lingxin_config_label.pack(fill="x")
        ttk.Button(config_frame, text="复制全部配置", command=self.lingxin_config_label.copy_all).pack(anchor="e", pady=(4, 0))

        top.columnconfigure(1, weight=1)

        table = ttk.LabelFrame(self.tab_lingxin, text="Excel 内容", padding=10)
        table.pack(fill="both", expand=True, pady=(10, 0))
        self.lingxin_tree = ttk.Treeview(
            table,
            columns=("row", "sn", "license_key", "app_code", "device_code", "app_id", "chip_id", "binding"),
            show="headings",
            selectmode="browse",
        )
        columns = (
            ("row", "行号", 60),
            ("sn", "SN", 220),
            ("license_key", "LicenseKey", 220),
            ("app_code", "AppCode", 260),
            ("device_code", "Device Code", 240),
            ("app_id", "AppId", 220),
            ("chip_id", "ChipID（非空=已写入）", 180),
            ("binding", "授权事务状态", 180),
        )
        for key, title, width in columns:
            self.lingxin_tree.heading(key, text=title)
            self.lingxin_tree.column(key, width=width, anchor="w")
        self.lingxin_tree.pack(side="left", fill="both", expand=True)
        scroll = ttk.Scrollbar(table, orient="vertical", command=self.lingxin_tree.yview)
        scroll.pack(side="right", fill="y")
        self.lingxin_tree.configure(yscrollcommand=scroll.set)

        log_frame = ttk.LabelFrame(self.tab_lingxin, text="导入日志", padding=8)
        log_frame.pack(fill="both", expand=True, pady=(10, 0))
        self.lingxin_log = tk.Text(log_frame, height=14, wrap="word")
        self.lingxin_log.pack(side="left", fill="both", expand=True)
        log_scroll = ttk.Scrollbar(log_frame, orient="vertical", command=self.lingxin_log.yview)
        log_scroll.pack(side="right", fill="y")
        self.lingxin_log.configure(yscrollcommand=log_scroll.set)

    def _build_status_tab(self) -> None:
        ctrl = ttk.LabelFrame(self.tab_status, text="监控控制", padding=10)
        ctrl.pack(fill="x")
        ttk.Label(ctrl, text="ADB 目标").grid(row=0, column=0, sticky="w")
        self.monitor_combo = ttk.Combobox(
            ctrl, textvariable=self.monitor_target_var, state="readonly", width=78
        )
        self.monitor_combo.grid(row=0, column=1, sticky="ew", padx=6)
        ttk.Button(ctrl, text="刷新", command=self.refresh_targets).grid(row=0, column=2, padx=(0, 6))
        ttk.Button(ctrl, text="开始自动检测", command=self._start_monitor).grid(row=0, column=3, padx=(0, 6))
        ttk.Button(ctrl, text="打开网页工作台", command=self._open_web_dashboard).grid(row=0, column=5, padx=(0, 6))
        ttk.Button(ctrl, text="停止网页工作台", command=self._stop_web_dashboard).grid(row=0, column=6)
        ctrl.columnconfigure(1, weight=1)
        ttk.Label(
            ctrl,
            text="完整测试台：IMU、PA09/PA13、NFC、RGB、舵机、电源、音频。切换时安全停止旧会话。",
        ).grid(row=1, column=0, columnspan=3, sticky="w", pady=(8, 0))
        ttk.Label(ctrl, textvariable=self.dashboard_url_var, foreground="#0b63c8").grid(
            row=1, column=3, columnspan=4, sticky="w", pady=(8, 0)
        )

        selftest = ttk.LabelFrame(self.tab_status, text="自测项目、时长与模板", padding=8)
        selftest.pack(fill="x", pady=(8, 0))
        for index, (key, label) in enumerate(SELF_TEST_ITEM_LABELS.items()):
            ttk.Checkbutton(
                selftest,
                text=label,
                variable=self.selftest_item_vars[key],
            ).grid(row=index // 7, column=index % 7, sticky="w", padx=(0, 12), pady=2)
        template_row = ttk.Frame(selftest)
        template_row.grid(row=2, column=0, columnspan=7, sticky="ew", pady=(7, 0))
        ttk.Label(template_row, text="模板").pack(side="left")
        self.selftest_template_combo = ttk.Combobox(
            template_row,
            textvariable=self.selftest_template_var,
            state="readonly",
            width=26,
        )
        self.selftest_template_combo.pack(side="left", padx=(6, 6))
        self.selftest_template_combo.bind(
            "<<ComboboxSelected>>",
            lambda _event: self._apply_selftest_template(self.selftest_template_var.get()),
        )
        ttk.Button(template_row, text="保存当前选择", command=self._save_selftest_template).pack(side="left")
        ttk.Button(template_row, text="删除模板", command=self._delete_selftest_template).pack(
            side="left", padx=(6, 0)
        )
        ttk.Label(
            template_row,
            text="MIC 按焊接勾选；测试时说话/拍手。",
            foreground="#8a5a00",
        ).pack(side="left", padx=(14, 0))
        self._refresh_selftest_templates()

        ttk.Label(template_row, text="时长（秒）").pack(side="left", padx=(12, 0))
        ttk.Combobox(template_row, textvariable=self.selftest_duration_var, state="readonly",
                     values=SELF_TEST_DURATIONS, width=5).pack(side="left", padx=6)

        advanced = ttk.LabelFrame(self.tab_status, text="专项工作台（本机网页，保留来源完整界面）", padding=8)
        advanced.pack(fill="x", pady=(8, 0))
        ttk.Label(advanced, text="NFC 第二台 / Target").pack(side="left")
        self.peer_combo = ttk.Combobox(advanced, textvariable=self.peer_target_var,
                                      state="readonly", width=32)
        self.peer_combo.pack(side="left", padx=5)
        for mode, label in (("tdoa", "声源方向"), ("pair", "双板 NFC"),
                            ("motion", "运动工作台"), ("peer", "样机互认"), ("speed", "样机延迟")):
            ttk.Button(advanced, text=label, command=lambda m=mode: self._launch_peripheral(m)).pack(side="left", padx=3)

        smoke = ttk.LabelFrame(self.tab_status, text="量产冒烟记录（手动验收，默认全部未测）", padding=8)
        smoke.pack(fill="x", pady=(8, 0))
        ttk.Label(smoke, textvariable=self.smoke_session_var).grid(row=0, column=0, columnspan=6, sticky="w")
        for index, item in enumerate(SMOKE_ITEMS):
            row, col = 1 + index // 3, (index % 3) * 2
            ttk.Label(smoke, text=item).grid(row=row, column=col, sticky="w", padx=(0, 4), pady=2)
            ttk.Combobox(smoke, textvariable=self.smoke_results[item], state="readonly",
                         values=RESULTS, width=16).grid(row=row, column=col+1, padx=(0, 16))
        ttk.Label(smoke, text="操作员 / 备注（勿填密码）").grid(row=4, column=0, sticky="w")
        ttk.Entry(smoke, textvariable=self.smoke_note_var).grid(row=4, column=1, columnspan=3, sticky="ew")
        ttk.Button(smoke, text="导出本次 JSON", command=self._export_smoke).grid(row=4, column=4, padx=5)
        ttk.Button(smoke, text="新一轮检测", command=self._reset_smoke).grid(row=4, column=5)

        summary = ttk.Frame(self.tab_status)
        summary.pack(fill="both", expand=True, pady=(10, 0))
        left = ttk.LabelFrame(summary, text="状态概览", padding=10)
        left.pack(side="left", fill="both", expand=True)
        right = ttk.LabelFrame(summary, text="最近事件", padding=10)
        right.pack(side="left", fill="both", expand=True, padx=(10, 0))

        fields = [
            ("running", "监控状态"),
            ("error", "异常"),
            ("board", "板型"),
            ("power", "电池"),
            ("touch", "触摸"),
            ("mpu", "IMU"),
            ("nfc", "NFC"),
            ("tdoa", "声源定位"),
            ("mic", "MIC1 / MIC2"),
            ("netcfg", "网络"),
            ("cloud", "云端对话"),
        ]
        for row, (key, label) in enumerate(fields):
            ttk.Label(left, text=label).grid(row=row, column=0, sticky="nw", pady=2)
            var = tk.StringVar(value="-")
            self.status_vars[key] = var
            ttk.Label(left, textvariable=var, wraplength=480, justify="left").grid(
                row=row, column=1, sticky="w", pady=2
            )
        left.columnconfigure(1, weight=1)

        self.events_list = tk.Listbox(right, height=20)
        self.events_list.pack(side="left", fill="both", expand=True)
        scroll = ttk.Scrollbar(right, orient="vertical", command=self.events_list.yview)
        scroll.pack(side="right", fill="y")
        self.events_list.configure(yscrollcommand=scroll.set)

    def _build_chipid_tab(self) -> None:
        top = ttk.LabelFrame(self.tab_chipid, text="ChipID 台账", padding=10)
        top.pack(fill="x")

        ttk.Label(top, text="Excel 文件").grid(row=0, column=0, sticky="w")
        self.workbook_combo = ttk.Combobox(top, textvariable=self.workbook_var, state="readonly", width=60)
        self.workbook_combo.grid(row=0, column=1, sticky="w", padx=6)
        self.workbook_combo.bind("<<ComboboxSelected>>", lambda _e: self._on_workbook_changed())
        ttk.Button(top, text="刷新文件", command=self.refresh_workbook_files).grid(row=0, column=2, padx=(0, 6))
        ttk.Button(top, text="打开 data 目录", command=self._open_data_dir).grid(row=0, column=3)
        ttk.Button(top, text="打开当前 Excel", command=self._open_current_workbook).grid(row=0, column=4)
        ttk.Label(top, text="当前文件").grid(row=1, column=0, sticky="nw", pady=(8, 0))
        ttk.Label(top, textvariable=self.workbook_path_var, wraplength=900, justify="left").grid(
            row=1, column=1, columnspan=4, sticky="w", padx=6, pady=(8, 0)
        )
        ttk.Label(top, text="记录数").grid(row=2, column=0, sticky="w", pady=(8, 0))
        ttk.Label(top, textvariable=self.workbook_stats_var).grid(row=2, column=1, sticky="w", padx=6, pady=(8, 0))

        ttk.Label(top, text="读取方式").grid(row=3, column=0, sticky="w", pady=(8, 0))
        chip_mode = ttk.Frame(top)
        chip_mode.grid(row=3, column=1, sticky="w", pady=(8, 0))
        ttk.Radiobutton(
            chip_mode, text="ADB", variable=self.chip_source_var, value="adb",
            command=self._sync_chip_source_visibility
        ).pack(side="left")
        ttk.Radiobutton(
            chip_mode, text="串口", variable=self.chip_source_var, value="serial",
            command=self._sync_chip_source_visibility
        ).pack(side="left", padx=(10, 0))

        self.chip_adb_frame = ttk.Frame(top)
        self.chip_adb_frame.grid(row=4, column=1, sticky="ew", pady=(8, 0))
        ttk.Label(self.chip_adb_frame, text="ADB 目标").pack(side="left")
        self.chip_adb_combo = ttk.Combobox(
            self.chip_adb_frame, textvariable=self.chip_target_var, state="readonly", width=72
        )
        self.chip_adb_combo.pack(side="left", padx=(8, 0), fill="x", expand=True)

        self.chip_serial_frame = ttk.Frame(top)
        self.chip_serial_frame.grid(row=5, column=1, sticky="ew", pady=(8, 0))
        ttk.Label(self.chip_serial_frame, text="串口").pack(side="left")
        self.chip_serial_combo = ttk.Combobox(
            self.chip_serial_frame, textvariable=self.chip_serial_var, state="readonly", width=40
        )
        self.chip_serial_combo.pack(side="left", padx=(8, 12))
        ttk.Label(self.chip_serial_frame, text="波特率").pack(side="left")
        ttk.Combobox(
            self.chip_serial_frame,
            textvariable=self.chip_baud_var,
            state="readonly",
            values=("921600", "1500000", "3000000"),
            width=12,
        ).pack(side="left", padx=(8, 0))

        action = ttk.Frame(top)
        action.grid(row=6, column=1, sticky="w", pady=(12, 0))
        ttk.Button(action, text="读取并保存", command=self._read_chip_id).pack(side="left")
        ttk.Button(action, text="手动新增", command=self._manual_add_chip_id).pack(side="left", padx=(10, 0))

        edit = ttk.LabelFrame(self.tab_chipid, text="编辑选中记录", padding=10)
        edit.pack(fill="x", pady=(10, 0))
        ttk.Label(edit, text="ChipID").grid(row=0, column=0, sticky="w")
        ttk.Entry(edit, textvariable=self.edit_chip_id_var, width=40).grid(row=0, column=1, sticky="w", padx=6)
        ttk.Label(edit, text="来源").grid(row=0, column=2, sticky="w")
        ttk.Combobox(
            edit,
            textvariable=self.edit_source_var,
            state="readonly",
            values=("adb", "serial", "manual"),
            width=12,
        ).grid(row=0, column=3, sticky="w", padx=6)
        ttk.Button(edit, text="保存修改", command=self._save_chip_row).grid(row=0, column=4, padx=(8, 0))
        ttk.Button(edit, text="删除选中", command=self._delete_chip_row).grid(row=0, column=5, padx=(8, 0))

        table = ttk.LabelFrame(self.tab_chipid, text="Excel 内容", padding=10)
        table.pack(fill="both", expand=True, pady=(10, 0))
        self.chip_tree = ttk.Treeview(
            table,
            columns=("time", "chip_id", "source"),
            show="headings",
            selectmode="browse",
        )
        self.chip_tree.heading("time", text="时间")
        self.chip_tree.heading("chip_id", text="ChipID")
        self.chip_tree.heading("source", text="来源")
        self.chip_tree.column("time", width=180, anchor="w")
        self.chip_tree.column("chip_id", width=220, anchor="w")
        self.chip_tree.column("source", width=100, anchor="center")
        self.chip_tree.pack(side="left", fill="both", expand=True)
        self.chip_tree.bind("<<TreeviewSelect>>", lambda _e: self._on_chip_tree_selected())
        scroll = ttk.Scrollbar(table, orient="vertical", command=self.chip_tree.yview)
        scroll.pack(side="right", fill="y")
        self.chip_tree.configure(yscrollcommand=scroll.set)

        self._sync_chip_source_visibility()

    def _build_lpk_tab(self) -> None:
        top = ttk.LabelFrame(self.tab_lpk, text="标准分区 LPK 合成", padding=10)
        top.pack(fill="x")
        ttk.Label(
            top,
            text="按标准地址生成量产 LPK；如果某个镜像留空，则默认不打进包里。",
        ).grid(row=0, column=0, columnspan=4, sticky="w")

        for row, (name, addr) in enumerate(DEFAULT_LPK_LAYOUT, start=1):
            name_var = tk.StringVar(value=name)
            addr_var = tk.StringVar(value=addr)
            path_var = tk.StringVar()
            self.lpk_row_vars[name] = {"name": name_var, "addr": addr_var, "path": path_var}

            ttk.Label(top, text=name).grid(row=row, column=0, sticky="w", pady=4)
            ttk.Entry(top, textvariable=addr_var, width=14).grid(row=row, column=1, sticky="w", padx=6)
            ttk.Entry(top, textvariable=path_var, width=78).grid(row=row, column=2, sticky="ew", padx=6)
            ttk.Button(
                top,
                text="选择",
                command=lambda key=name: self._browse_lpk_bin(key),
            ).grid(row=row, column=3)

        output_row = len(DEFAULT_LPK_LAYOUT) + 1
        ttk.Label(top, text="输出 LPK").grid(row=output_row, column=0, sticky="w", pady=(10, 0))
        ttk.Entry(top, textvariable=self.lpk_output_var, width=78).grid(
            row=output_row, column=2, sticky="ew", padx=6, pady=(10, 0)
        )
        ttk.Button(top, text="保存到", command=self._browse_lpk_output).grid(
            row=output_row, column=3, pady=(10, 0)
        )

        action = ttk.Frame(top)
        action.grid(row=output_row + 1, column=2, sticky="w", pady=(12, 0))
        ttk.Button(action, text="自动填充常见路径", command=self._autofill_lpk_rows).pack(side="left")
        ttk.Button(action, text="生成 LPK", command=self._generate_lpk).pack(side="left", padx=(10, 0))

        top.columnconfigure(2, weight=1)

        log_frame = ttk.LabelFrame(self.tab_lpk, text="LPK 日志", padding=8)
        log_frame.pack(fill="both", expand=True, pady=(10, 0))
        self.lpk_log = tk.Text(log_frame, height=22, wrap="word")
        self.lpk_log.pack(side="left", fill="both", expand=True)
        scroll = ttk.Scrollbar(log_frame, orient="vertical", command=self.lpk_log.yview)
        scroll.pack(side="right", fill="y")
        self.lpk_log.configure(yscrollcommand=scroll.set)

    def _sync_mode_visibility(self) -> None:
        mode = self.download_mode_var.get()
        if mode == "adb":
            self.download_adb_frame.grid()
            self.download_serial_frame.grid_remove()
        else:
            self.download_serial_frame.grid()
            self.download_adb_frame.grid_remove()
        self._apply_download_mode_constraints()

    def _sync_chip_source_visibility(self) -> None:
        if self.chip_source_var.get() == "adb":
            self.chip_adb_frame.grid()
            self.chip_serial_frame.grid_remove()
        else:
            self.chip_serial_frame.grid()
            self.chip_adb_frame.grid_remove()

    def _browse_download_lpk(self) -> None:
        path = filedialog.askopenfilename(
            title="选择 LPK 文件",
            filetypes=[("LPK 文件", "*.lpk"), ("所有文件", "*.*")],
        )
        if path:
            self.download_lpk_var.set(path)
            self._load_download_manifest(Path(path))

    def _browse_lpk_output(self) -> None:
        path = filedialog.asksaveasfilename(
            title="保存 LPK",
            defaultextension=".lpk",
            filetypes=[("LPK 文件", "*.lpk")],
            initialdir=str(data_dir()),
            initialfile=Path(self.lpk_output_var.get()).name,
        )
        if path:
            self.lpk_output_var.set(path)

    def _browse_lpk_bin(self, key: str) -> None:
        path = filedialog.askopenfilename(
            title=f"选择 {key} bin 文件",
            filetypes=[("BIN 文件", "*.bin"), ("所有文件", "*.*")],
        )
        if path:
            self.lpk_row_vars[key]["path"].set(path)

    def _autofill_lpk_rows(self) -> None:
        repo_root = Path(__file__).resolve().parent.parent
        candidates = {
            "boot": repo_root / "res/arcs-mini/boot.bin",
            "ap": repo_root / "res/arcs-mini/ap.bin",
            "tone": repo_root / "res/arcs-mini/tone.bin",
            "wake_word": repo_root / "res/arcs-mini/wake_word.bin",
            "emoji": repo_root / "res/arcs-mini/emoji.bin",
            "respak": repo_root / "res/arcs-mini/respak.bin",
            "app": repo_root / "build/arcs-mini.bin",
        }
        for key, path in candidates.items():
            if path.exists():
                self.lpk_row_vars[key]["path"].set(str(path))
        self._append_lpk_log("已按仓库常见路径自动填充可用文件")

    def refresh_targets(self) -> None:
        if self.peripheral_busy:
            return
        try:
            self.adb_devices = [item for item in list_adb_devices(self.adb_path) if item.state == "device"]
        except Exception as exc:
            self.adb_devices = []
            messagebox.showwarning("ADB 设备", f"刷新 ADB 设备失败：{exc}")
        self.adb_device_map = {item.display_name: item for item in self.adb_devices}
        adb_values = list(self.adb_device_map.keys())
        self.download_adb_combo["values"] = adb_values
        self.monitor_combo["values"] = adb_values
        self.peer_combo["values"] = adb_values
        self.chip_adb_combo["values"] = adb_values
        self.lingxin_adb_combo["values"] = adb_values
        if adb_values:
            default = adb_values[0]
            if self.download_adb_var.get() not in self.adb_device_map:
                self.download_adb_var.set(default)
            if self.monitor_target_var.get() not in self.adb_device_map:
                self.monitor_target_var.set(default)
            if self.chip_target_var.get() not in self.adb_device_map:
                self.chip_target_var.set(default)
            if self.lingxin_target_var.get() not in self.adb_device_map:
                self.lingxin_target_var.set(default)

        self.refresh_serial_ports()

    def refresh_serial_ports(self) -> None:
        """Refresh COM choices without querying ADB or changing a busy target."""
        if self.peripheral_busy:
            return
        try:
            self.serial_ports = list_serial_ports()
        except Exception as exc:
            self.serial_ports = []
            messagebox.showwarning("串口设备", f"刷新串口失败：{exc}")
        self.serial_port_map = {item.display_name: item.device for item in self.serial_ports}
        serial_values = list(self.serial_port_map.keys())
        self.download_serial_combo["values"] = serial_values
        self.chip_serial_combo["values"] = serial_values
        if serial_values:
            default = serial_values[0]
            if self.download_serial_var.get() not in self.serial_port_map:
                self.download_serial_var.set(default)
            if self.chip_serial_var.get() not in self.serial_port_map:
                self.chip_serial_var.set(default)
        else:
            self.download_serial_var.set("")
            self.chip_serial_var.set("")

        if hasattr(self, "production_panel"):
            self.production_panel.refresh_targets()
        if hasattr(self, "repair_panel"):
            self.repair_panel.refresh_targets()

    def refresh_workbook_files(self, select: str | None = None) -> None:
        files = self.workbook_store.list_files()
        values = [item.name for item in files]
        self.workbook_combo["values"] = values
        if not values:
            self.workbook_var.set("")
            self.workbook_path_var.set("")
            self.workbook_stats_var.set("0 条记录")
            return
        wanted = select or self.workbook_var.get() or values[0]
        if wanted not in values:
            wanted = values[0]
        self.workbook_var.set(wanted)
        self.current_workbook = self.workbook_store.base_dir / wanted
        self.workbook_path_var.set(str(self.current_workbook))

    def _on_workbook_changed(self) -> None:
        self.current_workbook = self.workbook_store.base_dir / self.workbook_var.get()
        self.workbook_path_var.set(str(self.current_workbook))
        self.load_chip_rows()

    def load_chip_rows(self) -> None:
        for item in self.chip_tree.get_children():
            self.chip_tree.delete(item)
        if not self.current_workbook.exists():
            self.workbook_stats_var.set("0 条记录")
            return
        rows = self.workbook_store.load_rows(self.current_workbook)
        for row in rows:
            self.chip_tree.insert(
                "",
                "end",
                iid=row["row"],
                values=(row["time"], row["chip_id"], row["source"]),
            )
        self.workbook_stats_var.set(f"{len(rows)} 条记录")

    def _on_chip_tree_selected(self) -> None:
        selected = self.chip_tree.selection()
        if not selected:
            return
        values = self.chip_tree.item(selected[0], "values")
        self.edit_chip_id_var.set(values[1])
        self.edit_source_var.set(values[2])

    def _selected_adb_device(self, value: str) -> AdbDevice:
        device = self.adb_device_map.get(value)
        if device is None:
            raise ValueError("请先选择在线 ADB 设备")
        return device

    def _selected_serial_port(self, value: str) -> str:
        port = self.serial_port_map.get(value)
        if port is None:
            raise ValueError("请先选择串口")
        return port

    def _format_size(self, size: int) -> str:
        if size >= 1024 * 1024:
            return f"{size / (1024 * 1024):.2f} MiB"
        if size >= 1024:
            return f"{size / 1024:.1f} KiB"
        return f"{size} B"

    def _load_download_manifest_from_entry(self) -> None:
        try:
            self._load_download_manifest(Path(self.download_lpk_var.get()).expanduser())
        except Exception as exc:
            messagebox.showerror("解析 LPK", str(exc))

    def _load_download_manifest(self, lpk_path: Path) -> None:
        if not lpk_path.is_file():
            raise ValueError("请先选择有效的 LPK 文件")
        selected_map = {
            row["name_var"].get().strip(): bool(row.get("selected_var").get())
            if row.get("selected_var") else bool(row.get("selected", True))
            for row in self.download_images
        }
        images = load_lpk_manifest(lpk_path)
        mode = self.download_mode_var.get()
        self.download_images = []
        for index, image in enumerate(images):
            selected = selected_map.get(image.name, True)
            status = "待下载"
            if mode == "adb" and int(normalize_flash_addr(image.addr), 16) == 0:
                selected = False
                status = "ADB 不支持"
            self.download_images.append(
                {
                    "iid": f"img:{index}",
                    "image": image,
                    "name_var": tk.StringVar(value=image.name),
                    "addr_var": tk.StringVar(value=image.addr),
                    "file_var": tk.StringVar(value=image.file),
                    "archive_file": image.file,
                    "path": "",
                    "size": image.size,
                    "selected_var": tk.BooleanVar(value=selected),
                    "status_var": tk.StringVar(value=status),
                }
            )
        self._refresh_download_manifest_rows()
        self._append_download_log(f"已解析 LPK：{lpk_path.name}，共 {len(images)} 个镜像")

    def _refresh_download_manifest_rows(self) -> None:
        for widget in self.download_manifest_rows.winfo_children():
            widget.destroy()
        selected_count = 0
        done_count = 0
        for row_index, row in enumerate(self.download_images):
            selected_var = row["selected_var"]
            status_var = row["status_var"]
            selected = bool(selected_var.get())
            status = status_var.get()
            if selected:
                selected_count += 1
                if status == "已完成":
                    done_count += 1
            check = ttk.Checkbutton(
                self.download_manifest_rows,
                variable=selected_var,
                command=self._on_download_checkbox_changed,
            )
            check.grid(row=row_index, column=0, sticky="w", padx=(0, 6), pady=2)
            ttk.Entry(self.download_manifest_rows, textvariable=row["name_var"], width=12).grid(
                row=row_index, column=1, sticky="w", padx=(0, 6), pady=2
            )
            ttk.Entry(self.download_manifest_rows, textvariable=row["addr_var"], width=14).grid(
                row=row_index, column=2, sticky="w", padx=(0, 6), pady=2
            )
            file_label = ttk.Label(self.download_manifest_rows, textvariable=row["file_var"], width=42, anchor="w")
            file_label.grid(
                row=row_index, column=3, sticky="w", padx=(0, 6), pady=2
            )
            file_label.drop_target_register(DND_FILES)
            file_label.dnd_bind("<<Drop>>", lambda event, iid=row["iid"]: self._drop_replace_download_bin(event, iid))
            ttk.Label(self.download_manifest_rows, text=self._format_size(row["size"]), width=12, anchor="e").grid(
                row=row_index, column=4, sticky="e", padx=(0, 6), pady=2
            )
            ttk.Label(self.download_manifest_rows, textvariable=status_var, width=18, anchor="w").grid(
                row=row_index, column=5, sticky="w", padx=(0, 6), pady=2
            )
            operations = ttk.Frame(self.download_manifest_rows)
            operations.grid(row=row_index, column=6, sticky="w", pady=2)
            ttk.Button(
                operations, text="替换", width=6,
                command=lambda iid=row["iid"]: self._browse_replace_download_bin(iid),
            ).pack(side="left")
            ttk.Button(
                operations, text="删除", width=6,
                command=lambda iid=row["iid"]: self._remove_download_row(iid),
            ).pack(side="left", padx=(4, 0))
        total = len(self.download_images)
        self.download_summary_var.set(f"共 {total} 个镜像，已选择 {selected_count} 个，已完成 {done_count} / {selected_count} 个")
        self.download_overall_var.set(0.0 if selected_count == 0 else (done_count * 100.0 / selected_count))

    def _on_download_checkbox_changed(self) -> None:
        self._apply_download_mode_constraints()
        self._refresh_download_manifest_rows()

    def _apply_download_mode_constraints(self) -> None:
        mode = self.download_mode_var.get()
        changed = False
        for row in self.download_images:
            selected_var = row["selected_var"]
            status_var = row["status_var"]
            try:
                is_boot = int(normalize_flash_addr(row["addr_var"].get()), 16) == 0
            except ValueError:
                is_boot = False
            if mode == "adb" and is_boot:
                if selected_var.get():
                    selected_var.set(False)
                    changed = True
                if status_var.get() in {"待下载", "已完成", "失败", "下载中", "烧录中", "排队中"}:
                    status_var.set("ADB 不支持")
                    changed = True
            elif status_var.get() == "ADB 不支持":
                status_var.set("待下载")
                changed = True
        if changed:
            self._refresh_download_manifest_rows()

    def _set_download_selection(self, selected: bool) -> None:
        mode = self.download_mode_var.get()
        for row in self.download_images:
            try:
                is_boot = int(normalize_flash_addr(row["addr_var"].get()), 16) == 0
            except ValueError:
                is_boot = False
            if mode == "adb" and is_boot:
                row["selected_var"].set(False)
                row["status_var"].set("ADB 不支持")
            else:
                row["selected_var"].set(selected)
                if row["status_var"].get() == "ADB 不支持":
                    row["status_var"].set("待下载")
        self._refresh_download_manifest_rows()

    def _select_all_download_images(self) -> None:
        self._set_download_selection(True)

    def _clear_download_images(self) -> None:
        self._set_download_selection(False)

    def _select_adb_safe_images(self) -> None:
        for row in self.download_images:
            try:
                is_boot = int(normalize_flash_addr(row["addr_var"].get()), 16) == 0
            except ValueError:
                is_boot = False
            row["selected_var"].set(not is_boot)
            row["status_var"].set("ADB 不支持" if is_boot else "待下载")
        self._refresh_download_manifest_rows()

    def _selected_download_image_names(self) -> list[str]:
        return [row["name_var"].get().strip() for row in self.download_images if row["selected_var"].get()]

    def _download_row(self, iid: str) -> dict:
        for row in self.download_images:
            if row["iid"] == iid:
                return row
        raise ValueError("下载列表中的目标行已不存在")

    def _unique_download_name(self, stem: str) -> str:
        existing = {row["name_var"].get().strip() for row in self.download_images}
        base = stem.strip() or "image"
        candidate = base
        suffix = 2
        while candidate in existing:
            candidate = f"{base}_{suffix}"
            suffix += 1
        return candidate

    def _add_download_bins(self, paths: list[Path]) -> None:
        added = 0
        for path in paths:
            resolved = path.expanduser().resolve()
            if not resolved.is_file() or resolved.suffix.lower() != ".bin":
                self._append_download_log(f"已忽略非 BIN 文件：{resolved}")
                continue
            iid = f"custom:{len(self.download_images)}:{resolved.stat().st_mtime_ns}"
            self.download_images.append(
                {
                    "iid": iid,
                    "image": None,
                    "name_var": tk.StringVar(value=self._unique_download_name(resolved.stem)),
                    "addr_var": tk.StringVar(value=""),
                    "file_var": tk.StringVar(value=str(resolved)),
                    "archive_file": "",
                    "path": str(resolved),
                    "size": resolved.stat().st_size,
                    "selected_var": tk.BooleanVar(value=True),
                    "status_var": tk.StringVar(value="请设置地址"),
                }
            )
            added += 1
        if added:
            self._refresh_download_manifest_rows()
            self._append_download_log(f"已添加 {added} 个自定义 BIN，请逐项确认下载地址")

    def _browse_download_bins(self) -> None:
        paths = filedialog.askopenfilenames(title="添加 BIN 镜像", filetypes=[("BIN 镜像", "*.bin")])
        if paths:
            self._add_download_bins([Path(path) for path in paths])

    def _add_recovery_boot(self) -> None:
        try:
            path = bundled_recovery_boot()
            self._add_download_bins([path])
            row = self.download_images[-1]
            row["name_var"].set("boot")
            row["addr_var"].set("0x000000")
            row["status_var"].set("仅串口")
            self.download_mode_var.set("serial")
            self._sync_mode_visibility()
            self._refresh_download_manifest_rows()
        except Exception as exc:
            messagebox.showerror("Recovery Boot 修复", str(exc))

    def _drop_paths(self, event) -> list[Path]:
        return [Path(item) for item in self.tk.splitlist(event.data)]

    def _drop_download_bins(self, event):
        self._add_download_bins(self._drop_paths(event))
        return "break"

    def _replace_download_bin(self, iid: str, path: Path) -> None:
        resolved = path.expanduser().resolve()
        if not resolved.is_file() or resolved.suffix.lower() != ".bin":
            raise ValueError("只能选择 BIN 镜像文件")
        row = self._download_row(iid)
        row["path"] = str(resolved)
        row["file_var"].set(str(resolved))
        row["size"] = resolved.stat().st_size
        row["status_var"].set("待下载")
        self._refresh_download_manifest_rows()

    def _browse_replace_download_bin(self, iid: str) -> None:
        path = filedialog.askopenfilename(title="替换该行 BIN", filetypes=[("BIN 镜像", "*.bin")])
        if path:
            try:
                self._replace_download_bin(iid, Path(path))
            except Exception as exc:
                messagebox.showerror("替换 BIN", str(exc))

    def _drop_replace_download_bin(self, event, iid: str):
        try:
            paths = self._drop_paths(event)
            if len(paths) != 1:
                raise ValueError("替换一行时请只拖入一个 BIN 文件")
            self._replace_download_bin(iid, paths[0])
        except Exception as exc:
            messagebox.showerror("替换 BIN", str(exc))
        return "break"

    def _remove_download_row(self, iid: str) -> None:
        self.download_images = [row for row in self.download_images if row["iid"] != iid]
        self._refresh_download_manifest_rows()

    def _snapshot_download_rows(self) -> list[dict[str, str]]:
        snapshot: list[dict[str, str]] = []
        names: set[str] = set()
        for row in self.download_images:
            if not row["selected_var"].get():
                continue
            name = row["name_var"].get().strip()
            if not name:
                raise ValueError("镜像名称不能为空")
            if name in names:
                raise ValueError(f"镜像名称重复：{name}")
            names.add(name)
            addr = normalize_flash_addr(row["addr_var"].get(), int(row["size"]))
            snapshot.append(
                {
                    "name": name,
                    "addr": addr,
                    "archive_file": row.get("archive_file", ""),
                    "path": row.get("path", ""),
                }
            )
        if not snapshot:
            raise ValueError("请至少选择一个要下载的镜像")
        return snapshot

    def _queue_download_progress(self, payload: dict) -> None:
        self.ui_queue.put(("download_progress", (payload,)))

    def _start_download(self) -> None:
        if self.peripheral_busy:
            messagebox.showinfo("下载", "设备正在操作中，请等待完成")
            return
        try:
            lpk_text = self.download_lpk_var.get().strip()
            lpk_path = Path(lpk_text).expanduser() if lpk_text else None
            if not self.download_images and lpk_path is not None:
                self._load_download_manifest(lpk_path)
            rows = self._snapshot_download_rows()
            selected_names = [row["name"] for row in rows]
            mode = self.download_mode_var.get()
            device = self._selected_adb_device(self.download_adb_var.get()) if mode == "adb" else None
            port = self._selected_serial_port(self.download_serial_var.get()) if mode == "serial" else ""
            baudrate = int(self.download_baud_var.get())
        except Exception as exc:
            messagebox.showerror("下载", str(exc))
            return
        for row in self.download_images:
            if row["selected_var"].get():
                row["status_var"].set("排队中")
        self._refresh_download_manifest_rows()

        self.download_cancel_event.clear()
        self.download_cancel_button.configure(state="normal")
        def worker() -> None:
            try:
                with tempfile.TemporaryDirectory(prefix="lifelike_download_") as temp_dir:
                    self._shutdown_peripherals()
                    effective_lpk = materialize_download_lpk(
                        lpk_path,
                        rows,
                        Path(temp_dir) / "download.lpk",
                    )
                    if mode == "adb":
                        assert device is not None
                        flash_lpk_via_adb(
                            effective_lpk,
                            self.adb_path,
                            device,
                            self._queue_download_log,
                            selected_names=selected_names,
                            progress=self._queue_download_progress,
                            cancel_event=self.download_cancel_event,
                        )
                    else:
                        flash_lpk_via_serial(
                            effective_lpk,
                            self.cskburn_path,
                            port,
                            baudrate,
                            self._queue_download_log,
                            selected_names=selected_names,
                            progress=self._queue_download_progress,
                            cancel_event=self.download_cancel_event,
                        )
                self.ui_queue.put(("info", ("下载完成", "镜像已下载并校验。串口下载后请长按电源键开机，再到量产操作页刷新 ADB，执行写 KV 并测试。")))
            except KeyboardInterrupt:
                self.ui_queue.put(("info", ("下载已取消", "镜像可能不完整，请重新完整下载后再开机。")))
            except Exception as exc:
                self.ui_queue.put(("error", ("下载失败", str(exc))))
            finally:
                self.ui_queue.put(("download_done", ()))
                self.ui_queue.put(("lingxin_operation_done", ()))

        self.peripheral_busy = True
        self._append_download_log("开始执行下载流程")
        threading.Thread(target=worker, daemon=True).start()

    def _cancel_download(self):
        self.download_cancel_event.set()
        self.download_cancel_button.configure(state="disabled")
        self._append_download_log("正在取消下载，等待释放设备；请重新完整下载后再开机。")

    def _selected_selftest_items(self) -> tuple[str, ...]:
        return tuple(key for key in SELF_TEST_ITEM_LABELS if self.selftest_item_vars[key].get())

    def _refresh_selftest_templates(self, select: str | None = None) -> None:
        templates = self.selftest_template_store.load()
        names = sorted(templates)
        self.selftest_template_combo.configure(values=names)
        if select in templates:
            self.selftest_template_var.set(select)
        elif self.selftest_template_var.get() not in templates:
            self.selftest_template_var.set("")

    def _apply_selftest_template(self, name: str) -> None:
        profile = self.selftest_template_store.load_profiles().get(name, {})
        selected = set(profile.get("items", []))
        self.selftest_duration_var.set(str(profile.get("duration_seconds", 20)))
        for key, variable in self.selftest_item_vars.items():
            variable.set(key in selected)
        self.selftest_template_var.set(name if selected else "")

    def _save_selftest_template_named(self, name: str) -> None:
        self.selftest_template_store.save(name, self._selected_selftest_items(),
                                         duration_seconds=int(self.selftest_duration_var.get()))
        self._refresh_selftest_templates(select=name.strip())

    def _save_selftest_template(self) -> None:
        name = simpledialog.askstring(
            "保存自测模板",
            "请输入模板名称：",
            initialvalue=self.selftest_template_var.get(),
            parent=self,
        )
        if name is None:
            return
        try:
            self._save_selftest_template_named(name)
        except Exception as exc:
            messagebox.showerror("保存自测模板失败", str(exc))

    def _delete_selftest_template(self) -> None:
        name = self.selftest_template_var.get().strip()
        if not name:
            messagebox.showwarning("删除自测模板", "请先选择模板")
            return
        if not messagebox.askyesno("删除自测模板", f"确认删除模板“{name}”吗？"):
            return
        try:
            self.selftest_template_store.delete(name)
            self._refresh_selftest_templates()
        except Exception as exc:
            messagebox.showerror("删除自测模板失败", str(exc))

    def _start_monitor(self) -> None:
        selected = self._selected_selftest_items()
        if not selected:
            messagebox.showwarning("自动检测", "请至少选择一个自测项目")
            return
        if any(item in selected for item in ("mic1", "mic2")):
            microphones = "、".join(SELF_TEST_ITEM_LABELS[item] for item in selected if item in {"mic1", "mic2"})
            if not messagebox.askokcancel(
                "麦克风测试准备",
                f"即将检测 {microphones}。\n电脑将在采集就绪后播放测试音。请开启电脑扬声器，把板子靠近扬声器；不要使用耳机输出。\n测试窗口 {self.selftest_duration_var.get()} 秒，只检测收音电平。",
            ):
                return
        self._launch_peripheral("summary", summary_selected=selected)

    def _stop_monitor(self) -> None:
        self._stop_web_dashboard()

    def _open_web_dashboard(self) -> None:
        self._launch_peripheral("bench")

    def _peripheral_snapshot(self) -> dict:
        if self.dashboard.url:
            return self.dashboard.snapshot()
        if self.peripheral.url:
            return self.peripheral.snapshot()
        return self.monitor.snapshot()

    def _shutdown_peripherals(self) -> None:
        self.monitor.stop()
        self.dashboard.stop()
        self.peripheral.stop()

    def _launch_peripheral(self, mode: str, summary_selected: tuple[str, ...] | None = None) -> None:
        if self.peripheral_busy:
            messagebox.showinfo("外设状态", "工作台正在启动或安全停止，请稍候")
            return
        try:
            device = self._selected_adb_device(self.monitor_target_var.get())
            if device.transport_id is None or device.is_boot:
                raise ValueError("请选择运行中固件的 ADB 设备")
            peer = (self._selected_adb_device(self.peer_target_var.get())
                    if mode in {"pair", "peer", "speed"} else None)
            if peer is not None and peer.transport_id == device.transport_id:
                raise ValueError("NFC 第二台设备不能与 Reader 相同")
            if mode == "motion" and not messagebox.askokcancel(
                    "运动安全", "请固定设备、清空运动空间；工作台默认锁定。\n"
                    "先检查电池和 IMU，再手动解锁；不要绕过固件 Type-C 门控。"):
                return
        except Exception as exc:
            messagebox.showerror("外设状态", str(exc))
            return
        self.peripheral_busy = True
        self.dashboard_url_var.set("正在停止旧会话并绑定设备…")
        duration = int(self.selftest_duration_var.get())
        def worker():
            try:
                self._shutdown_peripherals()
                chip = read_chip_id_via_adb(self.adb_path, device)
                identities = (chip, read_chip_id_via_adb(self.adb_path, peer)) if peer else (chip,)
                if mode == "summary":
                    self.monitor.start(device.transport_id)
                    self.ui_queue.put(("summary_running", (device, chip, duration)))
                    try:
                        snapshot = collect_test_window(self.monitor, summary_selected, duration,
                            lambda remaining: self.ui_queue.put(("summary_progress", (remaining, duration))))
                    finally:
                        self.monitor.stop()
                    report = evaluate_summary_snapshot(snapshot, selected=summary_selected, duration_seconds=duration)
                    self.ui_queue.put(("summary_complete", (device, chip, snapshot, report)))
                    return
                elif mode == "bench":
                    url = self.dashboard.start(device)
                else:
                    url = self.peripheral.start(mode, device, peer=peer, identities=identities,
                        project=data_dir() / f"motion-{chip}.json")
                self.ui_queue.put(("peripheral_started", (device, chip, mode, url)))
            except Exception as exc:
                self.ui_queue.put(("peripheral_error", (str(exc),)))
        threading.Thread(target=worker, daemon=True).start()

    def _stop_web_dashboard(self) -> None:
        if self.peripheral_busy:
            return
        self.last_smoke_snapshot = self._peripheral_snapshot()
        self.peripheral_busy = True
        self.dashboard_url_var.set("安全停止中（NFC Target 最长约 35 秒）…")
        def worker():
            try:
                self._shutdown_peripherals()
                self.ui_queue.put(("peripheral_stopped", ()))
            except Exception as exc:
                self.ui_queue.put(("peripheral_error", (str(exc),)))
        threading.Thread(target=worker, daemon=True).start()

    def _reset_smoke(self) -> None:
        for value in self.smoke_results.values():
            value.set("未测")
        self.smoke_note_var.set("")
        self.last_smoke_snapshot = {}

    def _export_smoke(self) -> None:
        if self.peripheral_busy or self.smoke_device is None:
            messagebox.showwarning("冒烟记录", "请先启动检测会话，读取实际 ChipID")
            return
        report = make_smoke_report(self.smoke_chip_id, self.smoke_device,
            {item: value.get() for item, value in self.smoke_results.items()},
            self.smoke_note_var.get(), self.smoke_mode,
            self._peripheral_snapshot() if (self.dashboard.url or self.peripheral.url or
                self.monitor.snapshot().get("running")) else self.last_smoke_snapshot)
        path = filedialog.asksaveasfilename(title="保存本次冒烟记录",
            initialdir=str(data_dir()), initialfile=f"smoke-{self.smoke_chip_id}.json",
            defaultextension=".json", filetypes=[("JSON", "*.json")])
        if not path:
            return
        try:
            export_smoke_report(Path(path), report)
            messagebox.showinfo("冒烟记录", f"{report['overall']}\n已保存：{path}")
        except FileExistsError:
            messagebox.showwarning("冒烟记录", "文件已存在，请换一个名称；历史结果不会被覆盖")
        except Exception as exc:
            messagebox.showerror("冒烟记录", str(exc))

    def _refresh_monitor_view(self) -> None:
        snapshot = self._peripheral_snapshot()
        self.status_vars["running"].set("运行中" if snapshot.get("running") else "未运行")
        if self.peripheral.url:
            self.status_vars["running"].set("专项页面已启动；实时设备状态见页面")
        self.status_vars["error"].set(snapshot.get("error") or "-")

        board = snapshot.get("board") or {}
        self.status_vars["board"].set(
            f"{board.get('board', '-')}, actuators={board.get('actuators', '-')}, servos={board.get('servos', '-')}"
        )

        power = snapshot.get("power") or {}
        if power:
            self.status_vars["power"].set(
                f"{power.get('battery_label', '-')}, {power.get('millivolt', 0)}mV, {power.get('percent', '-')}"
            )
        else:
            self.status_vars["power"].set("-")

        touch = snapshot.get("touch") or {}
        touches = snapshot.get("touches") or {}
        self.status_vars["touch"].set(
            f"{touch.get('pad', '-')}, level={touch.get('level', '-')}, touched={touch.get('touched', '-')}"
            if touch else "-"
        )

        if touches:
            self.status_vars["touch"].set(" | ".join(
                f"{pad}: level={value.get('level', '-')}, touched={value.get('touched', '-')}"
                for pad, value in touches.items()))

        mpu = snapshot.get("mpu") or {}
        self.status_vars["mpu"].set(
            f"status={mpu.get('status', '-')}, who={mpu.get('who', '-')}, accel={mpu.get('accel', '-')}"
            if mpu else "-"
        )

        nfc = snapshot.get("nfc") or {}
        self.status_vars["nfc"].set(
            f"status={nfc.get('status', '-')}, ic={nfc.get('ic', '-')}, fw={nfc.get('firmware', '-')}"
            if nfc else "-"
        )

        tdoa = snapshot.get("tdoa") or {}
        self.status_vars["tdoa"].set(
            f"{tdoa.get('side_label', '-')}, delay_us={tdoa.get('delay_us', '-')}, valid={tdoa.get('valid', '-')}"
            if tdoa else "-"
        )
        mic_peaks = snapshot.get("mic_peaks") or {}
        mic_levels = snapshot.get("mic_levels") or {}
        self.status_vars["mic"].set(
            f"MIC1 level={mic_levels.get('mic1', 0)}, peak={mic_peaks.get('mic1', 0)} | "
            f"MIC2 level={mic_levels.get('mic2', 0)}, peak={mic_peaks.get('mic2', 0)}"
            if mic_peaks or mic_levels else "-"
        )

        netcfg = snapshot.get("netcfg") or {}
        if netcfg:
            self.status_vars["netcfg"].set(json_like(netcfg))
        else:
            self.status_vars["netcfg"].set("-")

        cloud = snapshot.get("cloud") or {}
        self.status_vars["cloud"].set(cloud.get("stage_label") or "-")

        self.events_list.delete(0, "end")
        for item in reversed((snapshot.get("events") or [])[-40:]):
            self.events_list.insert("end", f"{item.get('clock', '--:--:--')} [{item.get('label', '-')}] {item.get('text', '')}")
        self.after(700, self._refresh_monitor_view)

    def _read_chip_id(self) -> None:
        def worker() -> None:
            try:
                source = self.chip_source_var.get()
                if source == "adb":
                    device = self._selected_adb_device(self.chip_target_var.get())
                    chip_id = read_chip_id_via_adb(self.adb_path, device)
                else:
                    port = self._selected_serial_port(self.chip_serial_var.get())
                    chip_id = read_chip_id_via_serial(port, int(self.chip_baud_var.get()))
                ok, message = self.workbook_store.add_chip_id(self.current_workbook, chip_id, source)
                self.ui_queue.put(("chip_reload", ()))
                title = "ChipID 读取成功" if ok else "ChipID 已存在"
                self.ui_queue.put(("info", (title, f"{chip_id}\n{message}")))
            except Exception as exc:
                self.ui_queue.put(("error", ("读取 ChipID 失败", str(exc))))

        threading.Thread(target=worker, daemon=True).start()

    def _manual_add_chip_id(self) -> None:
        value = simpledialog.askstring("手动新增", "请输入 16 位十六进制 ChipID：", parent=self)
        if not value:
            return
        try:
            chip_id = normalize_chip_id(value)
            ok, message = self.workbook_store.add_chip_id(self.current_workbook, chip_id, "manual")
            self.refresh_workbook_files(select=self.current_workbook.name)
            self.load_chip_rows()
            messagebox.showinfo("手动新增", f"{chip_id}\n{message}")
        except Exception as exc:
            messagebox.showerror("手动新增", str(exc))

    def _save_chip_row(self) -> None:
        selected = self.chip_tree.selection()
        if not selected:
            messagebox.showwarning("编辑", "请先选择一行记录")
            return
        try:
            row_number = int(selected[0])
            self.workbook_store.update_chip_id(
                self.current_workbook,
                row_number,
                self.edit_chip_id_var.get(),
                self.edit_source_var.get(),
            )
            self.load_chip_rows()
            messagebox.showinfo("编辑", "已保存修改")
        except Exception as exc:
            messagebox.showerror("编辑", str(exc))

    def _delete_chip_row(self) -> None:
        selected = self.chip_tree.selection()
        if not selected:
            messagebox.showwarning("删除", "请先选择一行记录")
            return
        if not messagebox.askyesno("删除", "确认删除选中的 ChipID 记录吗？"):
            return
        try:
            self.workbook_store.delete_row(self.current_workbook, int(selected[0]))
            self.load_chip_rows()
        except Exception as exc:
            messagebox.showerror("删除", str(exc))

    def _generate_lpk(self) -> None:
        rows = []
        for key, fields in self.lpk_row_vars.items():
            path_text = fields["path"].get().strip()
            if not path_text:
                continue
            rows.append(
                {
                    "name": fields["name"].get(),
                    "addr": fields["addr"].get(),
                    "path": path_text,
                }
            )
        try:
            output = create_lpk(rows, Path(self.lpk_output_var.get()).expanduser())
        except Exception as exc:
            messagebox.showerror("LPK 合成", str(exc))
            return
        self.download_lpk_var.set(str(output))
        self._append_lpk_log(f"LPK 已生成：{output}")
        messagebox.showinfo("LPK 合成", f"已生成：\n{output}")

    def _queue_download_log(self, text: str) -> None:
        self.ui_queue.put(("download_log", (text,)))

    def _append_download_log(self, text: str) -> None:
        self.download_log.insert("end", text.rstrip() + "\n")
        self.download_log.see("end")

    def _append_lpk_log(self, text: str) -> None:
        self.lpk_log.insert("end", text.rstrip() + "\n")
        self.lpk_log.see("end")

    def _open_data_dir(self) -> None:
        path = self.workbook_store.base_dir
        if os.name == "nt":
            os.startfile(path)  # type: ignore[attr-defined]
        else:
            subprocess.Popen(["xdg-open", str(path)])

    def _open_current_workbook(self) -> None:
        path = self.current_workbook
        if not path.exists():
            messagebox.showwarning("Excel 文件", "当前 Excel 文件不存在")
            return
        if os.name == "nt":
            os.startfile(path)  # type: ignore[attr-defined]
        else:
            subprocess.Popen(["xdg-open", str(path)])

    def _lingxin_workbook_path(self) -> Path:
        path = Path(self.lingxin_workbook_var.get()).expanduser()
        if not path.is_file():
            raise ValueError("请先选择有效的灵芯配置 Excel 文件")
        return path

    def _browse_lingxin_workbook(self) -> None:
        initial_dir = app_runtime_dir()
        current = self.lingxin_workbook_var.get().strip()
        if current:
            current_path = Path(current).expanduser()
            if current_path.exists():
                initial_dir = current_path.parent
        path = filedialog.askopenfilename(
            title="选择灵芯配置 Excel",
            initialdir=str(initial_dir),
            filetypes=[("Excel 文件", "*.xlsx"), ("所有文件", "*.*")],
        )
        if path:
            self.lingxin_workbook_var.set(path)
            self._refresh_lingxin_rows()

    def _open_lingxin_workbook(self) -> None:
        try:
            path = self._lingxin_workbook_path()
        except Exception as exc:
            messagebox.showwarning("灵芯配置", str(exc))
            return
        if os.name == "nt":
            os.startfile(path)  # type: ignore[attr-defined]
        else:
            subprocess.Popen(["xdg-open", str(path)])

    def _refresh_lingxin_rows(self) -> None:
        for item in self.lingxin_tree.get_children():
            self.lingxin_tree.delete(item)
        workbook_text = self.lingxin_workbook_var.get().strip()
        if not workbook_text:
            self.lingxin_stats_var.set("未选择 Excel")
            self.lingxin_next_var.set("下一条待导入：-")
            return
        path = Path(workbook_text).expanduser()
        if not path.is_file():
            self.lingxin_stats_var.set("Excel 文件不存在")
            self.lingxin_next_var.set("下一条待导入：-")
            return
        try:
            rows = self.lingxin_store.load_rows(path)
            records = {r["sn"]: r for r in BindingStore(path).records()}
        except Exception as exc:
            messagebox.showerror("灵芯配置", str(exc))
            return
        for row in rows:
            self.lingxin_tree.insert(
                "",
                "end",
                iid=row["row"],
                values=(
                    row["row"],
                    row["sn"],
                    row["license_key"],
                    row["app_code"],
                    row["device_code"],
                    row["app_id"],
                    row["chip_id"],
                    {"RESERVED": "已预留（重试沿用）", "VERIFIED": "设备已验证，Excel待同步", "COMPLETE": "已完成"}.get(
                        records.get(row["sn"], {}).get("state", ""), "已写入" if row["chip_id"] else "待分配"),
                ),
            )
        imported_count = sum(1 for row in rows if row["chip_id"])
        reserved_count = sum(1 for r in records.values() if r["state"] != "COMPLETE")
        pending_count = sum(1 for row in rows if not row["chip_id"] and row["sn"] not in records)
        self.lingxin_stats_var.set(
            f"共 {len(rows)} 条记录，Excel已写入 {imported_count} 条，待分配 {pending_count} 条，预留/待恢复 {reserved_count} 条"
        )
        self.lingxin_next_var.set("写入时按真实 ChipID 分配；已绑定设备沿用原 SN，失败预留不会分给其他设备。")

    def _preview_next_lingxin_entry(self) -> None:
        try:
            path = self._lingxin_workbook_path()
            records = {r["sn"] for r in BindingStore(path).records()}
            available = next((r for r in self.lingxin_store.load_rows(path) if not r["chip_id"] and r["sn"] not in records), None)
        except Exception as exc:
            messagebox.showerror("灵芯配置", str(exc))
            return
        if available is None:
            messagebox.showinfo("灵芯配置", "当前 Excel 没有待导入记录")
            return
        messagebox.showinfo(
            "下一条待导入",
            (
                "新设备可用授权示例（未预留）；已有绑定的设备仍使用原 SN。\n"
                + "\n".join(f"{key}: {value}" for key, value in available.items())
            ),
        )

    def _queue_lingxin_log(self, text: str) -> None:
        self.ui_queue.put(("lingxin_log", (text,)))

    def _append_lingxin_log(self, text: str) -> None:
        self.lingxin_log.insert("end", text.rstrip() + "\n")
        self.lingxin_log.see("end")

    def _start_lingxin_import(self) -> None:
        if self.peripheral_busy:
            messagebox.showinfo("灵芯配置", "ADB 正在执行检测或切换，请等待当前操作完成")
            return
        try:
            path = self._lingxin_workbook_path()
            device = self._selected_adb_device(self.lingxin_target_var.get())
        except Exception as exc:
            messagebox.showerror("灵芯配置", str(exc))
            return
        self.peripheral_busy = True

        def worker() -> None:
            try:
                # The firmware exposes one interactive ADB shell. An old monitor
                # must be stopped before config-set or it can consume the reply.
                self._shutdown_peripherals()
                config = provision_bound(path, self.adb_path, device, self._queue_lingxin_log)
                chip_id = config.get("chip_id", "")
                self._queue_lingxin_log(f"授权事务完成，已记录 ChipID={chip_id} / SN={config.get('sn', '')}")
                self.ui_queue.put(("lingxin_config", (config,)))
                self.ui_queue.put(("lingxin_reload", ()))
                self.ui_queue.put(
                    (
                        "info",
                        (
                            "灵芯配置导入完成",
                            f"KV 独立回读、Excel 保存回读均通过。ChipID={chip_id}",
                        ),
                    )
                )
            except Exception as exc:
                self.ui_queue.put(("error", ("灵芯配置导入失败", str(exc))))
            finally:
                self.ui_queue.put(("lingxin_operation_done", ()))

        threading.Thread(target=worker, daemon=True).start()

    def _format_lingxin_config(self, config: dict[str, str]) -> str:
        if not config:
            return "设备当前配置为空"
        return (
            "已读取设备当前配置\n"
            f"ChipID      : {config.get('chip_id', '-')}\n"
            f"Provisioned : {config.get('provisioned', '-')}\n"
            f"KV Source   : {config.get('storage_source', '-')}\n"
            f"AppId       : {config.get('app_id', '-')}\n"
            f"SN          : {config.get('sn', '-')}\n"
            f"AppCode     : {config.get('app_code', '-')}\n"
            f"Device Code : {config.get('device_code', '-')}\n"
            f"License     : {config.get('license', '-')}"
        )

    def _read_current_lingxin_config(self) -> None:
        if self.peripheral_busy:
            messagebox.showinfo("灵芯配置", "ADB 正在执行检测或切换，请等待当前操作完成")
            return
        try:
            device = self._selected_adb_device(self.lingxin_target_var.get())
        except Exception as exc:
            messagebox.showerror("灵芯配置", str(exc))
            return
        self.peripheral_busy = True

        def worker() -> None:
            try:
                self._shutdown_peripherals()
                self._queue_lingxin_log("开始读取设备当前灵芯配置")
                config = read_lingxin_config_via_adb(self.adb_path, device)
                self._queue_lingxin_log("设备当前灵芯配置读取完成")
                self.ui_queue.put(("lingxin_config", (config,)))
            except Exception as exc:
                self.ui_queue.put(("error", ("读取灵芯配置失败", str(exc))))
            finally:
                self.ui_queue.put(("lingxin_operation_done", ()))

        threading.Thread(target=worker, daemon=True).start()

    def _start_lingxin_clear(self) -> None:
        if self.peripheral_busy:
            messagebox.showinfo("灵芯配置", "ADB 正在执行检测或切换，请等待当前操作完成")
            return
        try:
            device = self._selected_adb_device(self.lingxin_target_var.get())
        except Exception as exc:
            messagebox.showerror("灵芯配置", str(exc))
            return
        if not messagebox.askyesno(
            "删除设备配置",
            "将删除设备内全部灵芯 AppId/License/SN/AppCode/Device Code。\n"
            "Excel 中已记录的 ChipID 不会自动清除，是否继续？",
        ):
            return
        self.peripheral_busy = True

        def worker() -> None:
            try:
                self._shutdown_peripherals()
                self._queue_lingxin_log("开始删除设备当前灵芯配置")
                config = clear_lingxin_config_via_adb(self.adb_path, device, self._queue_lingxin_log)
                self.ui_queue.put(("lingxin_config", (config,)))
                self.ui_queue.put(("info", ("灵芯配置已删除", "设备配置已清空，ChipID 台账保持不变")))
            except Exception as exc:
                self.ui_queue.put(("error", ("删除灵芯配置失败", str(exc))))
            finally:
                self.ui_queue.put(("lingxin_operation_done", ()))

        threading.Thread(target=worker, daemon=True).start()

    def _pump_ui_queue(self) -> None:
        while True:
            try:
                kind, payload = self.ui_queue.get_nowait()
            except queue.Empty:
                break
            if kind == "peripheral_started":
                device, chip, mode, url = payload
                self.peripheral_busy = False
                if chip != self.smoke_chip_id:
                    self._reset_smoke()
                self.smoke_device, self.smoke_chip_id, self.smoke_mode = device, chip, mode
                self.smoke_session_var.set(f"本次设备 ChipID：{chip} · transport {device.transport_id} · {mode}；切换设备自动清空结果")
                self.dashboard_url_var.set(url or "摘要监控运行中")
                if url:
                    webbrowser.open(url)
            elif kind == "summary_running":
                device, chip, duration = payload
                if chip != self.smoke_chip_id:
                    self._reset_smoke()
                self.smoke_device, self.smoke_chip_id, self.smoke_mode = device, chip, "summary"
                self.smoke_session_var.set(
                    f"本次设备 ChipID：{chip} · transport {device.transport_id} · {duration}秒自动检测"
                )
            elif kind == "summary_progress":
                self.dashboard_url_var.set(f"{payload[1]}秒自动检测中，剩余 {payload[0]} 秒…")
            elif kind == "summary_complete":
                device, chip, snapshot, report = payload
                self.peripheral_busy = False
                self.last_smoke_snapshot = snapshot
                self.smoke_device, self.smoke_chip_id, self.smoke_mode = device, chip, "summary"
                self.dashboard_url_var.set(f"自动检测完成：{report['overall']}")
                messagebox.showinfo("自动检测结果", "\n".join(report["lines"]))
            elif kind == "peripheral_stopped":
                self.peripheral_busy = False
                self.dashboard_url_var.set("工作台已停止")
            elif kind == "peripheral_error":
                self.peripheral_busy = False
                self.dashboard_url_var.set("启动/停止失败，请检查设备；不会自动切换到其他设备")
                messagebox.showerror("外设工作台", payload[0])
            elif kind == "peripheral_closed":
                self.destroy()
                return
            elif kind == "download_log":
                self._append_download_log(*payload)
            elif kind == "lingxin_log":
                self._append_lingxin_log(*payload)
            elif kind == "download_progress":
                event = payload[0]
                for row in self.download_images:
                    if row["name_var"].get().strip() == event.get("name"):
                        row["status_var"].set(event.get("status", row["status_var"].get()))
                        break
                self._refresh_download_manifest_rows()
            elif kind == "download_done":
                self.download_cancel_button.configure(state="disabled")
            elif kind == "info":
                title, message = payload
                if payload and "ChipID" in title:
                    self.load_chip_rows()
                messagebox.showinfo(title, message)
            elif kind == "error":
                title, message = payload
                messagebox.showerror(title, message)
            elif kind == "chip_reload":
                self.refresh_workbook_files(select=self.current_workbook.name)
                self.load_chip_rows()
            elif kind == "lingxin_config":
                self.lingxin_device_config_var.set(self._format_lingxin_config(payload[0]))
            elif kind == "lingxin_reload":
                self._refresh_lingxin_rows()
            elif kind == "lingxin_operation_done":
                self.peripheral_busy = False
        self.after(200, self._pump_ui_queue)

    def _on_close(self) -> None:
        if self.peripheral_busy:
            messagebox.showinfo("退出", "外设会话正在安全切换，请稍候再关闭")
            return
        self.peripheral_busy = True
        self.dashboard_url_var.set("等待外设安全停止后退出…")
        def worker():
            try:
                self._shutdown_peripherals()
                self.ui_queue.put(("peripheral_closed", ()))
            except Exception as exc:
                self.ui_queue.put(("peripheral_error", (str(exc),)))
        threading.Thread(target=worker, daemon=True).start()


def json_like(data: dict) -> str:
    return ", ".join(f"{key}={value}" for key, value in data.items() if key != "host_time")


def main() -> int:
    if len(sys.argv) == 3 and sys.argv[1] == "--self-test":
        from test_tool.packaged_selftest import run
        return run(Path(sys.argv[2]))
    try:
        with OperatorLease(data_dir() / "operator.lock"):
            app = MassProductionApp()
            app.production_panel.store.recover_interrupted()
            app.production_panel.refresh_trace()
            app.mainloop()
    except Exception as exc:
        messagebox.showerror("量产工具无法启动", str(exc))
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
