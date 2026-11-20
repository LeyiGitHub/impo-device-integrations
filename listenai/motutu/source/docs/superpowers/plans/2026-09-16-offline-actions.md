# Offline Actions Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans. Steps use checkbox syntax for tracking.

**Goal:** 把已验证的离线三种网球语义接入受控的本地动作会话，不影响正常云端对话。

**Architecture:** 一个应用级离线协调服务拥有会话状态、代际和有界队列。公共 AP 回调仅做分类和非阻塞投递；协调服务工作线程负责算法控制、提示音门控和现有 gait 调用。在线链路保留原实现，通过明确所有权入口互斥。

**Tech Stack:** C / FreeRTOS / LISA / cJSON / Python unittest / RISC-V simulator.

**Spec:** `docs/superpowers/specs/2026-09-16-offline-actions-design.md`

## Global Constraints

- 在当前 `mtt1.0-half-talking` 工作区开发；保留无关变更，不移动工作区。
- 只使用 `build/` 构建，板型 `arcs_mini_v2_1`，软件回采，版本 `2.6.3`。
- 不修改 SDK/HAL、不改 KV/Wi-Fi 凭据、不更换 wake_word.bin/ap.bin。
- 应用代码优先放在 `apps/arcs-mini/services/`；公共唤醒层仅添加必要的窄接口。
- 不重构正常在线录音、MP3、WebSocket 协议。
- 不删除现有安全/电量/翻转保护，不降低舵机电气限制。

### Task 1: 离线协调服务、边界接入及可执行回归测试

**Files:**
- Create: `apps/arcs-mini/services/service_offline_action.c/.h` (worker/coordinator).
- Create: `apps/arcs-mini/services/service_offline_action_policy.c/.h` (pure mapping/state/queue if needed).
- Modify: `apps/arcs-mini/services/CMakeLists.txt`, `apps/arcs-mini/main.c` (initialization and button exit).
- Modify: `src/server/lschat_server/wakeup/app_wakeup.c` (nonblocking product hooks and diagnostic ownership).
- Modify as required: `src/category/comm/msgs/voice_wakeup_msg.c`, `voice_rcmd_msg.c`, `apps/arcs-mini/voice_player.c`, service voice action/standby integration; do not restructure unrelated paths.
- Modify as required: `src/middleware/netcfg_portal/app_netcfg_portal.c/.h` and existing BLE provisioning status boundary: distinguish automatic/manual provisioning; only permit takeover of automatic provisioning with no connected phone (BLE/SoftAP) and no credential transaction. User explicitly approved this refinement during implementation preparation. No credentials deletion.
- Test: `tools/test_offline_action.py`, retain `tools/test_offline_probe.py` and wakeup diagnostic regression.

**Interfaces:**
- Consume existing `acomp_wakeup_set_timeout`, `acomp_wakeup_set_algo_mode(WAKEUP)`, `sys_network_get_status`, `service_v2_gait_submit_if_idle`, `service_v2_gait_stop` or verified equivalent, gait status/completion, local prompt completion events.
- Produce `int service_offline_action_init(void)`, `bool service_offline_action_active(void)`, nonblocking `bool service_offline_action_handle_result(const char *intent, bool keyword)` and explicit cancel/diagnostic coordination APIs. Name and document any additional narrow hooks.
- Exact supported semantic mapping: `wang3 qiu2 zheng4 shou3` => `DOG_TENNIS_FOREHAND`; `wang3 qiu2 dan1 fan3` => `DOG_TENNIS_BACKHAND`; `wang3 qiu2 shuang1 fan3` => `DOG_TENNIS_DOUBLE_BACKHAND`. No substring matching. Optional explicit action-code/Chinese canonical forms must also be exact and tested.

- [ ] Step 1: Read relevant call boundaries and write failing executable tests. Follow the existing simulator harness pattern in `tools/test_offline_probe.py`, exercising production C rather than a Python reimplementation. Cases include:

```c
/* Expected behavior, express via the actual policy/adapter APIs introduced: */
assert(map("wang3 qiu2 zheng4 shou3") == FOREHAND);
assert(map("zheng4 shou3 da3 wang3 qiu2") == UNKNOWN);
assert(!accept_command(ONLINE, FOREHAND));
assert(!accept_command(OFFLINE_PROMPT, FOREHAND));
assert(!idle_expired(OFFLINE_ACTIVE, 30000, /* gait busy */ true));
assert(idle_expired(OFFLINE_ACTIVE, 30000, false));
/* Rewake and exit invalidate captured old generation; queue cap is 3. */
```

- [ ] Step 2: Run `python -B tools/test_offline_action.py`; record the expected failing assertions before production changes.
- [ ] Step 3: Implement single-owner state and bounded ingress. Poll network outside event callbacks. Set ESR nonzero before natural wake; do not force ESR. Unknown/malformed/oversize intents drop. Accepted events carry generation. Match runtime eligibility at dispatch and execution. Reuse verified prompt completion plus 200 ms tail gating, no timer-only guess for prompt duration. Enforce all product rules in the spec; report any missing integration rather than silently omit it.
- [ ] Step 4: Add integration tests proving no cloud start from an offline wake, no offline movement online, no stale events after cancellation, and diagnostic mutual exclusion. Tests for sleep/provisioning/OTA gating must assert behavior, not merely string presence. Existing diagnostic fake AP boundary can be reused.
- [ ] Step 5: Run focused tests and `python -B tools/test_offline_probe.py`, `python -B tools/test_wakeup_diagnostics.py`. Report exact commands, RED/GREEN evidence, remaining device-only checks. Do not flash or run ADB (controller owns hardware). Commit only task source/tests with conventional Chinese message, current author and truthful Codex coauthor. Do not push. Put report in task report path supplied by controller.

### Task 2: 应用构建、板上验证和用户文档（controller）

**Files:** `doc/聆思离线命令词配置.md`, `doc/离线命令实测记录-20260916.md`; generated `build/`, `tmp/offline-*` evidence.

**Interfaces:** Task 1's coordinator status and existing ADB probe/capture utility. No new firmware behavior.

- [ ] Step 1: Record generalization logs `tmp/offline-generalization-20260916-a.log` and `-b.log`: positive controls at 00:23:31.098 and 00:23:39.756; unconfigured middle phrase absent; orderly END commands=2, keywords=1, mode=0.
- [ ] Step 2: Review Task 1, run covering tests and build `./build.ps1 -S ./apps/arcs-mini -B build -DBOARD=arcs_mini_v2_1`. Confirm `.config` software AEC and version. Preserve restore artifact before replacing installed CP image.
- [ ] Step 3: ADB only application flash using repository script; verify target/MD5; do not download resources or KV. Need real recognition/action checks with user; ask one short bounded sequence after READY. Compare raw recognition, ownership, queue/start/finish and physical user observation.
- [ ] Step 4: Test timeout, button exit/rewake, offline-to-online transition and online-only behavior, as available. Label injected vs acoustic tests accurately; never claim full integration pass from build alone.
- [ ] Step 5: Update docs with current commands, supported semantics, unsupported resource phrases, product mode rules and evidence/limitations. Present exact image and log paths, no auto-push beyond initial requested snapshot.
