# 充电空闲、配网页面及按键行为实施计划

**Goal:** 充电时停止后台动作并释放空闲舵机，先提交推送，再改善手机配网和对话按键。用户确认后空翻保持现有动作。

**Architecture:** 沿用应用状态门控与 gait/actuator 所有权锁。网络页面不扩展 SDK 扫描结构；按键保存用户输入意图，避免延迟回调根据新状态改变动作。

**Tech Stack:** ARCS / FreeRTOS / C，Python unittest + RISC-V 模拟器，嵌入式 HTML/CSS/JavaScript。

**Spec:** 本任务用户 2026-09-29 最新要求及 `AGENTS.md`；后空翻历史依据 `doc/后空翻视频对照-20260922.md`。

## 约束

- 仅编译软件 AEC，交付路径固定 `build/arcs-mini.bin`；不采集 PCM。
- 本次不继续修断网灯光或声音问题；保留已完成的网络、OTA 修复。
- USB 接入含充满时不做自动 idle 动作，主动对话、播音、命令动作不被释放 PWM 打断。
- 提交仅暂存明确源文件和测试，保留现有 history-bin 删除及其他无关工作区内容。

## 1. 充电与 Git 检查点

- [x] 在 `service_v2_idle_action.c` 分离业务空闲判断与后台动作许可；充电取消后台动作计时。
- [x] 在 `service_v2_gait.c/.h` 与 `service_v2_actuators.c/.h` 加原子空闲释放接口，拒绝 worker、待执行命令、唤醒换姿、frame、sweep、watchdog 所有权竞争。
- [x] 真实 C 用例覆盖充电空闲释放、对话/前台动作不释放、竞争插入命令与 USB 拔出恢复。
- [x] 更新用户状态说明，执行相关回归、软件 AEC 构建并固定复制路径。
- [x] 保存先前稳定性修复及本次充电改动，成功推送 `e0580e58`、`47cf9d1c` 到 `mtt1.0-half-talking`。

充电检查点：`tmp/charging-checkpoint-tests-20260929.log` 46 项通过；补充拔线不自动补动作的测试后 4 项充电用例再次通过。软件 AEC 构建 `tmp/build-charging-idle-20260929.log` 退出 0，BIN SHA-256 `054233FFE6AE873BCBBEDBFC06B668EBA1881EF418C80B7E7E2388DFE758D128`；最终交付会由后续页面/按键构建替换，不自动烧录。

## 2. 配网页面

- [x] 保留 `scan_and_cache()` 信道 1–14 筛选；补混合信道、同名双频回归。
- [x] `netcfg_portal_page.c` 增加 2.4GHz 说明、可滚动正文与始终可达的底部操作区；去除依赖自动弹键盘显示按钮的行为。
- [x] 从真实 C 页面提取 HTML，检查小屏/横屏、长列表、键盘 viewport 缩小及错误提示。

页面验证：原页面在 320×568 上连接按钮 y=727–778，列表内部滚动不使其可见。新页面浏览器 13 项通过，扫描/配网 C 回归 6 项通过，根独立复核日志 `tmp/portal-root-final-20260929.log`、`tmp/portal-root-runtime-20260929.log`。模拟了布局 viewport 与 visualViewport 两种缩高及缺 API 回退；真实手机软键盘仍需实机复测。请求中断或坏 JSON 显示结果未确认，不再误报成功。

## 3. 按键打断

- [x] 用实际 C 复现按下时 SPEAKING、延迟单击回调时已 LISTENING 导致退出，以及重试时意图漂移。证据 `tmp/button-intent-red-20260929/result.log`，两项失败、稳定播报对照通过。
- [x] 在输入时锁定此次单击语义；等待旧会话退出后启动新聆听，超时不可误执行主动告别。
- [x] 验证播报打断、稳定聆听单击、过渡态、双击/三击/长按原行为。

按键实现：物理 PRESS 记录意图，确认 CLICK 后按该意图执行。旧 CLICK 在本地取消前检查归属；已接受的按钮唤醒只建立一次归属，声音、动作、灯光及异步会话启动共同使用。保留 OTA 确认、多击、长按和旧 NULL 唤醒事件。已接受事件不因后续原始 PRESS 半途失效；旧启动请求在停止音频前被拒绝。

真实 C 回归覆盖延迟事件总线、播报转聆听、过渡态、旧 CLICK 竞争、本地动作退出、订阅顺序和主动聆听退出时已开始的 TTS 停止。独立代码复核通过；设备未连接，本次未验证真实按键和语音时序。

## 4. 后空翻

- [x] 核对两蹬前 PWM、进入路径与历史失败候选：第一、二蹬目标相同，机身接地状态不同。
- [x] 用户确认“先保留现有后空翻，其他先改”，本次不修改后空翻轨迹、不执行候选测试。

## 最终交付与验证结果

- Python 集成回归 **345 项全部通过**，覆盖充电、动作、按键、对话、网络、OTA、配网等；日志 `tmp/charging-button-portal-final-20260929.log`，模块清单 `tmp/charging-button-portal-modules-20260929.txt`。
- 浏览器页面 **13 项全部通过**，日志 `tmp/portal-root-final-20260929.log`；未把合成 viewport 检查当作真实手机软键盘验证。
- 软件 AEC 最终构建退出 0，日志 `tmp/build-button-portal-final-20260929.log`；配置 `CONFIG_AUDIO_AEC_REFERENCE_SOFTWARE=y`、硬回采关闭、`ARCS_TEMP_UPLINK_SAMPLE=OFF`。
- 固件版本维持 **2.7.2**；最终路径 `build/arcs-mini.bin`，**3,091,944 字节**。与 `build-aec-software/arcs-mini.bin` SHA-256 一致：`8FCAAB5D2A1113F512B024A5D84E17147CD702F41F2A1AB079BB06E5E8DEF1A4`。
- 按用户顺序，充电检查点已提交推送；随后页面、按键和对应文档/测试留在本地未提交，未暂存无关文件。
- 本轮未烧录、未录音。后空翻保持原样。

## 验证命令

```powershell
$env:PYTHONPATH=(Get-Location).Path+';'+(Join-Path (Get-Location).Path 'tools')
python -m unittest -v tools.test_v2_idle_stretch tools.test_v2_idle_scratch tools.test_v2_idle_pushup
.\build.ps1 -S .\apps\arcs-mini -B build-aec-software '-DBOARD=arcs_mini_v2_1' '-DCONFIG_FILES=aec-software.conf' '-DARCS_TEMP_UPLINK_SAMPLE=OFF'
Copy-Item build-aec-software/arcs-mini.bin build/arcs-mini.bin -Force
Get-FileHash build/arcs-mini.bin -Algorithm SHA256
```
