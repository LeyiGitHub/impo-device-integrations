# 对话、电源与 ADB 鲁棒性 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 修复半双工首轮偶发无 TTS、反复中断后的传输/录音残留、长按关机被音频路径阻塞，以及 Windows ADB 下载忽略无 transport_id 设备的问题。

**Architecture:** 保留现有灵芯 V2 半双工状态机，不做高风险重写；先恢复已经存在但被工作区差异移除的 WebSocket pending、关闭重入和录音门控保护，再把录音发送线程改成可收敛退出。关机使用独立 worker，正常提示音不再阻塞按键消息线程；ADB 目标统一为 serial/transport-id 双选择器。

**Tech Stack:** C11、FreeRTOS、LISA/noPoll、PowerShell、Python unittest、RISC-V host simulator。

**Spec:** `doc/官方半双工文档.docx`，并结合 `D:/work/mhzw/pcba/PDF_LifelikeCord_QQ_V1.1_FM17660_2026-09-05.pdf` 的 PB02/PB03 电源锁存电路。

## Global Constraints

- 默认应用为 `apps/arcs-mini`，本机实际目标板型锁定为 `arcs_mini_v2_1`。
- 所有固件输出只写入仓库根目录 `build`；本计划不执行设备烧录。
- 不覆盖当前工作区中动作兼容、音量、舵机、RGB、OTA 和资源文件的用户改动。
- 半双工必须在 `task_started` 且本地唤醒音播放完成并经过 200ms 尾音保护后才能上传录音。
- `task_stage_end` 触发 `end_task`；第一个有效 TTS 二进制包触发 speaking；旧 task_id 的迟到事件必须丢弃。

---

### Task 1: 恢复传输与录音门控保护

**Files:**
- Modify: `tools/test_button_wakeup_rgb_contract.py`
- Create: `tools/test_lingxin_transport_integration_contract.py`
- Modify: `arcs-sdk/components/lisa_websocket/lisa_websocket.c`
- Modify: `src/server/lingxin_server/adapter/lingxin_websocket_adapter.c`
- Modify: `src/server/lingxin_server/adapter/lingxin_audio_adapter.c`

**Interfaces:**
- Consumes: `lisa_ws_classify_send_result()`、`lisa_ws_pending_tracker_update()`、`lingxin_ws_close_guard_begin()`。
- Produces: 有序、非重复的 noPoll 发送路径；带在途调用排空的幂等 WebSocket 关闭；关闭门控后不会上传已出队的旧帧。

- [x] **Step 1: 写生产集成失败测试**

  扩展现有唤醒门控测试，并新增传输集成测试，验证实际生产文件调用 pending policy、关闭 guard 和最终上传边界的 gate，而不是只验证辅助文件可以单独编译。

- [x] **Step 2: 运行测试确认 RED**

  Run: `python -m unittest tools.test_button_wakeup_rgb_contract tools.test_lingxin_transport_integration_contract -v`

  Expected: 门控清缓存、pending policy 接入和关闭 guard 接入至少一项失败。

- [x] **Step 3: 最小恢复三处保护**

  恢复 `EAGAIN` 不重复提交、pending 超时断线、pending 时不发 ping、发送失败退出；关闭时先原子摘除 handler 再 cleanup；门控开关都清理 active recorder 的 queue/pending/preroll/auto-end，并在发送前复查 gate。

- [x] **Step 4: 运行测试确认 GREEN**

  Run: `python -m unittest tools.test_websocket_pending_policy tools.test_lingxin_ws_close_guard tools.test_button_wakeup_rgb_contract tools.test_lingxin_transport_integration_contract -v`

  Expected: 全部通过。

### Task 2: 让录音发送线程可确定退出

**Files:**
- Create: `tools/test_recorder_manager_lifecycle_contract.py`
- Modify: `third_party/AI2T_LingXinEngine/src/voice_chat/recorder_manager.c`
- Modify: `src/server/lingxin_server/adapter/lingxin_thread_adapter.c`

**Interfaces:**
- Consumes: `lingxin_thread_create()`、`lingxin_thread_destroy()`、发送信号量。
- Produces: 单个 sender；停止时不持有生命周期锁睡眠；发送线程释放自有资源后才公布 stopped；失败创建不会泄漏信号量。

- [x] **Step 1: 写录音线程生命周期失败测试**

  测试应拒绝动态 `send_thread_pid_ptr`、永久 `sleep(60000)` 和持有 `send_thread_mutex` 的 5 秒轮询，并要求线程正常返回时由 trampoline 删除自身。

- [x] **Step 2: 运行测试确认 RED**

  Run: `python -m unittest tools.test_recorder_manager_lifecycle_contract -v`

  Expected: 当前永久休眠和锁内等待导致失败。

- [x] **Step 3: 实现最小生命周期收敛**

  sender 启动前分配私有缓冲；停止时设置 flag、唤醒 sender、释放 mutex 后按短周期等待；sender 在生命周期锁内释放 semaphore，最后才公布 stopped；超时保留仍被线程引用的资源并返回失败，禁止外部强杀；trampoline 在 entry 返回后释放上下文并删除当前任务。

- [x] **Step 4: 运行测试确认 GREEN**

  Run: `python -m unittest tools.test_recorder_manager_lifecycle_contract -v`

  Expected: 全部通过。

### Task 3: 收敛半双工中断和旧任务事件

**Files:**
- Create: `tools/test_lingxin_half_duplex_contract.py`
- Modify: `third_party/AI2T_LingXinEngine/src/voice_chat/protocol_manager.c`
- Modify: `third_party/AI2T_LingXinEngine/src/voice_chat/chat_state_machine.c`

**Interfaces:**
- Consumes: task_id 校验、`state_machine_end_audio_stream_once()`、现有 start-task watchdog。
- Produces: 每轮 reset 一次；`task_started` 才开协议上传许可；旧任务事件丢弃；terminate/end_audio/end_task 幂等；异常回调最终回到 Idle。

- [x] **Step 1: 写半双工事件失败测试**

  覆盖 start_task 重置一次性标志、旧 task_id 过滤、第一包音频进入 Download_Play、`task_stage_end` 才发送 end_task、terminate 超时后允许下一轮。

- [x] **Step 2: 运行测试确认 RED**

  Run: `python -m unittest tools.test_lingxin_half_duplex_contract -v`

  Expected: 未覆盖的超时或重置条件失败。

- [x] **Step 3: 添加最小异常收敛**

  不改协议正常路径；补充每轮 reset、终止超时和旧回调过滤，任何 timeout 只终止当前 task，不释放仍被异步回调引用的对象。

- [x] **Step 4: 运行测试确认 GREEN**

  Run: `python -m unittest tools.test_lingxin_half_duplex_contract -v`

  Expected: 全部通过。

### Task 4: 关机路径不再依赖语音线程

**Files:**
- Create: `tools/test_power_shutdown_contract.py`
- Modify: `apps/arcs-mini/main.c`
- Modify: `src/middleware/power/power_manager.c`
- Modify: `src/middleware/power/power_manager.h`

**Interfaces:**
- Consumes: `power_request_shutdown()`、PB02 `PWR_LOCK`。
- Produces: 正常长按非阻塞投递关机；重复请求合并；关机 worker 不等待 WebSocket；提示音失败或超时不阻止撤销电源锁。

- [x] **Step 1: 写关机路径失败测试**

  验证按键回调不直接调用同步提示音和 `power_shutdown()`，而是投递专用 worker；关机执行始终有提示音超时后的电源锁释放路径。

- [x] **Step 2: 运行测试确认 RED**

  Run: `python -m unittest tools.test_power_shutdown_contract -v`

  Expected: 当前同步关机路径失败。

- [x] **Step 3: 实现非阻塞关机请求**

  主按键处理只请求关机；worker 负责有界提示音和最终 `power_shutdown()`。不声称在 MCU 完全停机时可软件强关机，硬件限制保留日志说明。

- [x] **Step 4: 运行测试确认 GREEN**

  Run: `python -m unittest tools.test_power_shutdown_contract -v`

  Expected: 全部通过。

### Task 5: 修复 Windows ADB 目标选择

**Files:**
- Create: `tools/test_adb_download.ps1`
- Modify: `adb_download.ps1`

**Interfaces:**
- Consumes: `adb devices -l` 输出。
- Produces: normal/recovery 都支持 `-t transport_id` 或 `-s serial`；显式 `-Serial` 选择；recovery 设备只接受 USB 身份精确匹配。普通设备缺少可用于跨重启匹配的 USB 身份时直接报错，不猜测、不选择任意 `BOOT-*` 设备。

- [x] **Step 1: 写 PowerShell 失败测试**

  用临时 fake-adb 覆盖无 transport_id、单设备 recovery 重枚举、多设备显式 serial 三个场景，断言选择器和设备计数。

- [x] **Step 2: 运行测试确认 RED**

  Run: `powershell -ExecutionPolicy Bypass -File tools/test_adb_download.ps1`

  Expected: 无 transport_id 的 normal 设备被忽略。

- [x] **Step 3: 实现统一 target 和诊断参数**

  以 target 对象替代 `NormalTransportIds`，所有 ADB 调用使用 `Get-AdbTargetSelectorArgs`；加入 `-Serial` 和 `-Diagnose`，诊断模式只枚举和打印，不进入 recovery、不写分区。

- [x] **Step 4: 运行测试确认 GREEN**

  Run: `powershell -ExecutionPolicy Bypass -File tools/test_adb_download.ps1`

  Expected: 全部通过。

### Task 6: 回归与构建

**Files:**
- Verify: `build/.config`
- Output: `build/arcs-mini.bin`

**Interfaces:**
- Consumes: 前五个任务的代码和测试。
- Produces: `arcs_mini_v2_1` 可烧录构建产物及完整验证记录。

- [x] **Step 1: 运行所有相关单元/契约测试**

  Run: `python -m unittest tools.test_websocket_pending_policy tools.test_lingxin_ws_close_guard tools.test_button_wakeup_rgb_contract tools.test_v2_system_watchdog_contract tools.test_recorder_manager_lifecycle_contract tools.test_lingxin_half_duplex_contract tools.test_power_shutdown_contract -v`

- [x] **Step 2: 验证 ADB 脚本测试**

  Run: `powershell -ExecutionPolicy Bypass -File tools/test_adb_download.ps1`

- [x] **Step 3: 固定板型并构建**

  Run: `.\build.ps1 -S .\apps\arcs-mini -B build -DBOARD=arcs_mini_v2_1`

  Expected: exit code 0，且 `build/.config` 包含 `CONFIG_BOARD_NAME="arcs_mini_v2_1"`。

- [x] **Step 4: 审核最终差异**

  Run: `git diff --check; git status --short; git diff --stat`

  Expected: 无空白错误，只包含计划内代码、测试和文档；不烧录。
