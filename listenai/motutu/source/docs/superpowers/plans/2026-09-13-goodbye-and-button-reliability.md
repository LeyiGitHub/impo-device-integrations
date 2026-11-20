# Goodbye Action And Button Reliability Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 可靠处理 `SAY_GOODBYE` 会话退出指令，并让单击、双击、三击、五击、六击只在最终击数确定后执行一次。

**Architecture:** 按键中间件负责消抖和最终击数判定，应用层只消费最终事件；Lingxin 适配层负责把退出动作绑定到当前会话代次，并在本轮 TTS 播放结束后异步退出。提示音走现有 tone ROMFS 资源通路。

**Tech Stack:** C、FreeRTOS、FlexibleButton、eBus、cJSON、Python `unittest` 契约测试、CMake/ARCS 构建。

**Spec:** 本任务对话中已确认的推荐方案，以及 `doc/官方半双工文档.docx`。

## Global Constraints

- 保留当前工作区所有既有未提交修改，不覆盖用户文件。
- 默认板型固定为 `arcs_mini_v2_1`，构建目录固定为 `build`。
- `SAY_GOODBYE` 必须等待本轮告别 TTS 播放完成后退出，且不能泄漏到下一轮。
- 多击序列只执行一个最终事件；本板型相邻点击间隔使用 500ms。
- listening 单击必须播放“我要退出了”本地提示音。

---

### Task 1: 按键最终击数与消抖

**Files:**
- Modify: `src/middleware/button/lisa_btn.h`
- Modify: `src/middleware/button/lisa_btn.c`
- Modify: `apps/arcs-mini/services/service_button.c`
- Test: `tools/test_button_click_contract.py`

**Interfaces:**
- Consumes: `lisa_btn_gpio_config_t.time_config`
- Produces: 可配置的 `multiple_click_interval`，以及消抖后的唯一最终 `lisa_btn_event_t`

- [ ] **Step 1: Write the failing test**

```python
def test_power_button_uses_500ms_final_click_window():
    assert ".multiple_click_interval = 500U" in SERVICE_BUTTON_C

def test_gpio_button_has_stable_level_debounce():
    assert "debounce" in LISA_BTN_C
```

- [ ] **Step 2: Run test to verify it fails**

Run: `python tools/test_button_click_contract.py`
Expected: FAIL because the interval field and debounce logic do not exist.

- [ ] **Step 3: Write minimal implementation**

Add `uint16_t multiple_click_interval` to `lisa_btn_time_config_t`; initialize each flexible button with the configured interval when nonzero, otherwise retain 300ms. Debounce the GPIO level for two 20ms scans before exposing a state transition. Configure the power key to 500ms.

- [ ] **Step 4: Run test to verify it passes**

Run: `python tools/test_button_click_contract.py`
Expected: PASS.

### Task 2: 状态化单击与退出提示音

**Files:**
- Modify: `apps/arcs-mini/main.c`
- Modify: `src/server/lingxin_server/lingxin_server.c`
- Modify: `src/server/lingxin_server/lingxin_server.h`
- Modify: `apps/arcs-mini/tone/tone.h`
- Create: `res/arcs-mini/tone/114_exit_dialog.mp3`
- Modify generated: `res/arcs-mini/tone.bin`
- Test: `tools/test_button_dialog_state_contract.py`

**Interfaces:**
- Consumes: `lingxin_server_dialog_phase()` and button final events
- Produces: `lingxin_server_dialog_button_click()` returning a state-aware result; `TONE_ID_114`

- [ ] **Step 1: Extend the failing contract**

Require transition-state clicks to be retained/retried, listening exit to stop upload/task and play `TONE_ID_114`, and the tone header/resource to contain ID 114.

- [ ] **Step 2: Run test to verify it fails**

Run: `python tools/test_button_dialog_state_contract.py`
Expected: FAIL on missing transition handling and tone.

- [ ] **Step 3: Implement state-aware click handling**

Keep idle as wakeup, speaking as suppress-old-TTS plus new wakeup, listening as end-record/stop plus local exit prompt. For SDK terminal transitions, defer one pending click until the state reaches idle instead of dropping it; do not block the eBus callback.

- [ ] **Step 4: Generate and pack the prompt**

Generate `114_exit_dialog.mp3` containing “我要退出了”, add `TONE_ID_114`, and run `python tools/repack_tone.py --source res/arcs-mini/tone --output res/arcs-mini/tone.bin`.

- [ ] **Step 5: Run contract and resource tests**

Run: `python tools/test_button_dialog_state_contract.py && python tools/test_tone_repack.py`
Expected: PASS.

### Task 3: `SAY_GOODBYE` 播放后退出

**Files:**
- Modify: `src/server/lingxin_server/lingxin_server.c`
- Modify: `src/server/lingxin_server/lingxin_server.h`
- Test: `tools/test_lingxin_goodbye_contract.py`

**Interfaces:**
- Consumes: Lingxin `action_list`, `CHAT_LIFE_CYCLE_EVENT_PLAY_END`, current dialog generation
- Produces: per-session `goodbye_pending` latch and asynchronous `VOICE_MSG_CLOUD_MCP_CHAT_EXIT`

- [ ] **Step 1: Write the failing test**

Assert that `SAY_GOODBYE` is intercepted before publishing motion actions, records the active generation, exits only on matching `PLAY_END`, and resets on new chat/exit/error.

- [ ] **Step 2: Run test to verify it fails**

Run: `python tools/test_lingxin_goodbye_contract.py`
Expected: FAIL because `SAY_GOODBYE` is currently logged as an unmapped action.

- [ ] **Step 3: Implement deferred exit**

Consume `SAY_GOODBYE` in the Lingxin action parser, latch it to the active session, and on matching playback completion publish the existing chat-exit message. Add a bounded fallback worker so a missing playback completion cannot leave the session stuck.

- [ ] **Step 4: Run the focused tests**

Run: `python tools/test_lingxin_goodbye_contract.py`
Expected: PASS.

### Task 4: 文档、回归与构建

**Files:**
- Create: `doc/按键功能定义.md`

**Interfaces:**
- Consumes: Tasks 1-3 behavior
- Produces: 用户可按串口日志逐项验收的按键定义

- [ ] **Step 1: Document every button action**

Document single-click state behavior, double assembly reset, triple provisioning, quadruple reserved, five standby, six clear-Wi-Fi and provisioning, seven BLE provisioning, eight-or-more factory reset, and long-hold shutdown. Include 500ms finalization and expected logs.

- [ ] **Step 2: Run focused and existing regression tests**

Run the new tests plus existing button, Lingxin, tone, Wi-Fi, action and state-machine contract suites.

- [ ] **Step 3: Build the fixed board in the fixed directory**

Run: `.\build.ps1 -S .\apps\arcs-mini -B build -DBOARD=arcs_mini_v2_1`
Expected: exit code 0 and updated `build/arcs-mini.bin`.

- [ ] **Step 4: Review the scoped diff**

Verify no unrelated dirty files were staged or overwritten, record image size and MD5, and report that hardware behavior still needs an on-device click/TTS test unless the user asks to flash.
