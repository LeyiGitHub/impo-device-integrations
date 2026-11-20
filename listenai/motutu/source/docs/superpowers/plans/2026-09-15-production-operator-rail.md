# 量产操作列 Implementation Plan

**Goal:** 左侧固定五步操作，右侧只读关键数据；批次设置、完整 KV 和日志默认收起。
**Architecture:** 仅调整 ProductionPanel 的 Tk 布局和界面状态，不改变 ProductionFlow、设备协议与 Excel 事务。沿用现有目录和未提交改动，不新建工作副本或提交。
**Tech Stack:** Python / Tk / unittest / PyInstaller。
**Spec:** 本次用户确认的“左侧操作列、右侧关键数据展示列”。

- [x] 在 `test_tool/test_production_operator_ui.py` 加入真实 Tk 测试：五个操作始终可见、SN 不截断、设置默认隐藏、下一台清理显示但保留批次、忙时禁止换台。
- [x] 运行 `python -B -m unittest test_tool.test_production_operator_ui -v`，确认旧界面缺失行为。
- [x] 修改 `test_tool/production_ui.py`：固定操作栏；可折叠本批设置；右侧阶段、结果、身份、步骤；人工确认仅待确认时显示；下一台不删除追溯记录。
- [x] 运行全部工具测试，检查实际窗口尺寸及布局；更新 `doc/量产工具操作指南.md`。
- [x] 运行 `test_tool/build_mass_tool.ps1 -SkipInstall`，原路径替换 EXE，保留 data 与 Excel，验证打包自检。不烧录设备。

## 验证记录

- 全工具测试：140 项通过（最后运行 11.313 秒）。
- 真实 Tk 窗口检查：`build/production-operator-ui.png`、`build/production-operator-settings.png`。
- 独立复核发现换台详情残留，已补回归测试并修复；仅清屏，不删除追溯记录。
- 最终 EXE 1.2.1：2026-09-15 21:54:30，6386166 字节。
- 打包自检：`build/pyinstaller-LifelikeCoreMassTool-20260915-215352-a130b287/package-self-test.json`，ok=true，hardware_accessed=false。
- 本次未连接硬件做真实烧录/KV 写入；仅界面重排及测试、打包。
