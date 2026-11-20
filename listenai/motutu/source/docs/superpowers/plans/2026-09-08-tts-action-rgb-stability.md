# TTS、云端动作与 RGB 稳定性 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 `arcs_mini_v2_1` 上修复多轮语音 WebSocket 堵塞、恢复量产 eAgent 身份与原生 `action_list` 动作链，并提供 PA08 WS2812 对话状态呼吸灯。

**Architecture:** WebSocket 层只处理单帧 pending-write 排空与幂等关闭，不改半双工协议状态机。身份层兼容 `user.lingxin.*` 与 `lingxin.*` 两代 KV，量产键优先且不输出凭据。RGB 使用独立状态机订阅现有语音消息，通过执行器服务输出颜色，不直接争用 PA08。

**Tech Stack:** C、FreeRTOS、noPoll WebSocket、EasyFlash KV、eBus/voice_msg、WS2812、Python host contract tests、ARCS CMake/Kconfig。

**Spec:** 本线程中用户批准的“三项修复设计”（2026-09-08）。

## Global Constraints

- 固定构建目录为 `build`。
- 固定板型为 `arcs_mini_v2_1`。
- 不烧录设备，由用户手动烧录。
- 保留官方 Cloud VAD 半双工流程及 TTS 期间本地唤醒词打断。
- 不清理、不覆盖用户现有 KV；日志不得输出 License 等敏感凭据。
- 不覆盖当前工作区内与本任务无关的修改和未跟踪文件。

---

### Task 1: WebSocket pending-write 与退出幂等

**Files:**
- Modify: `arcs-sdk/components/lisa_websocket/lisa_websocket.c`
- Test: `tools/test_websocket_pending_write_contract.py`

**Interfaces:**
- Consumes: noPoll 的 `nopoll_conn_pending_write_bytes()` 与 `nopoll_conn_complete_pending_write()`。
- Produces: 一帧只提交一次、pending 未排空时不取下一帧、卡死超过 pong 周期才断开；关闭回调只释放一次。

- [x] **Step 1: 写失败测试**：构造 `-2/EAGAIN`、pending 多轮排空和重复关闭契约。
- [x] **Step 2: 运行测试确认因当前实现会重发原帧/缺少 pending 状态而失败。**
- [x] **Step 3: 移植参考仓库已经实机验证的 pending-write 状态处理和关闭重入保护。**
- [x] **Step 4: 运行测试确认通过，并执行现有对话契约测试。**

### Task 2: eAgent KV 兼容与原生 action_list 链路

**Files:**
- Modify: `src/middleware/kv/kv_user.h`
- Modify: `src/server/lingxin_server/lingxin_server_config.c`
- Modify: `src/server/lingxin_server/lingxin_server.c`
- Test: `tools/test_lingxin_identity_contract.py`
- Test: `tools/test_lingxin_embedded_action_contract.py`

**Interfaces:**
- Consumes: 量产键 `user.lingxin.*`、兼容键 `lingxin.*`、云端 `payload.type=action_list`。
- Produces: 量产身份优先、旧键无损回退、每条动作发布到 `VOICE_MSG_CLOUD_ACTION_LIST`、脱敏来源日志。

- [x] **Step 1: 写失败测试**：量产键优先、旧键回退、原生 action 数组逐条发布、`params/parameters` 兼容。
- [x] **Step 2: 运行测试确认当前键空间和发布行为不满足契约。**
- [x] **Step 3: 实现只读优先级与无损兼容，保留已有远程配置作为缺失身份时的后备。**
- [x] **Step 4: 运行身份、动作和对话契约测试确认通过。**

### Task 3: PA08 对话状态呼吸灯

**Files:**
- Create: `apps/arcs-mini/services/service_v2_rgb_effect.h`
- Create: `apps/arcs-mini/services/service_v2_rgb_effect.c`
- Modify: `apps/arcs-mini/services/CMakeLists.txt`
- Modify: `apps/arcs-mini/main.c`
- Test: `tools/host_tests/test_v2_rgb_effect.c`
- Test: `tools/test_v2_rgb_effect_contract.py`

**Interfaces:**
- Consumes: `VOICE_MSG_WAKEUP_*`、`VOICE_MSG_CLOUD_SESSION_*`、`VOICE_MSG_PLAYER_TTS_*`；`service_v2_actuators_rgb_set()`。
- Produces: Idle 浅绿色呼吸、Listening 粉红呼吸、Speaking 每轮随机色呼吸；手动 RGB owner 期间不抢占，释放后恢复系统灯效。

- [x] **Step 1: 写失败测试**：状态转换、呼吸亮度边界、Speaking 每轮颜色选择和 owner 仲裁。
- [x] **Step 2: 运行测试确认服务尚不存在而失败。**
- [x] **Step 3: 实现纯状态/亮度逻辑和低优先级灯效任务，在执行器初始化成功后启动。**
- [x] **Step 4: 运行 RGB 单测与硬件契约测试确认通过。**

### Task 4: 集成验证与交付

**Files:**
- Modify: `docs/superpowers/plans/2026-09-08-tts-action-rgb-stability.md`

**Interfaces:**
- Consumes: Tasks 1–3 的实现和测试。
- Produces: 固定目录/板型固件、哈希和用户手动烧录后的串口验收命令。

- [x] **Step 1: 运行相关 Python/C host tests 和已有对话回归测试。**
- [x] **Step 2: 执行 `./build.ps1 -C -S ./apps/arcs-mini -B build -DBOARD=arcs_mini_v2_1`。**
- [x] **Step 3: 核对 `build/.config` 板型、半双工和 PA08 配置。**
- [x] **Step 4: 计算 `build/arcs-mini.bin` 的大小与 SHA-256，并给出烧录后验收步骤。**
