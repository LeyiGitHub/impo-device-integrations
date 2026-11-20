# IMU Shake And Cloud Action Fallback Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Require three independent large shakes within two seconds before playing the shake warning, and execute whitelisted motion actions when the cloud embeds a `json[...]` action array in `agent_response_text` instead of sending the documented `action_list` type.

**Architecture:** Keep the IMU policy inside the existing product-specific interaction service, but replace sample-counting with a hysteretic pulse detector so a single impact cannot count repeatedly. Keep the documented `action_list` path authoritative and add a narrowly-scoped compatibility extractor at the Lingxin text-output boundary; both paths publish the same existing `VOICE_MSG_CLOUD_ACTION_LIST` event and share per-round duplicate suppression. Do not modify the half-duplex state machine or TTS audio path.

**Tech Stack:** C, FreeRTOS/LISA services, cJSON, Python `unittest` contract tests, ARCS firmware build.

**Spec:** User-approved design in the 2026-09-08 conversation: 2-second window, 3 independent shakes, at least 250 ms apart, approximately 0.37 g trigger threshold.

## Global Constraints

- Build `apps/arcs-mini` into the existing `build` directory.
- Use `-DBOARD=arcs_mini_v2_1` explicitly.
- Do not flash the device; the user performs all flashing.
- Preserve the official `text_output.type=action_list` route as the primary route.
- Only parse fallback JSON following an explicit `json` marker and only publish well-formed objects containing a string `action` field.
- Do not change half-duplex task/TTS state transitions.

---

### Task 1: Independent large-shake detector

**Files:**
- Modify: `apps/arcs-mini/services/service_v2_imu_interaction.c`
- Test: `tools/test_imu_shake_contract.py`

**Interfaces:**
- Consumes: 20 ms MPU6050 acceleration samples and the existing low-pass gravity estimate.
- Produces: the existing `SERVICE_V2_IMU_EVENT_SHAKE` only after three re-armed pulses in a two-second window.

- [x] **Step 1: Write the failing regression test**

  Add tests that model the approved pulse sequence and assert: one sustained impact counts once; three released pulses within two seconds trigger; pulses outside the window do not trigger; samples closer than 250 ms do not count twice.

- [x] **Step 2: Run the focused test and verify RED**

  Run `python -m unittest tools.test_imu_shake_contract -v` and confirm it fails because the source still uses the 300 ms sample-hit ring.

- [x] **Step 3: Implement the minimal detector**

  Replace the energy ring with `shake_armed`, a below-threshold release counter, three event timestamps, and a pulse-count window. Use a 6000 LSB residual trigger, 2500 LSB release, 250 ms minimum event spacing, and a 2000 ms accumulation window. Reset the pulse state after emission while retaining the existing eight-second event cooldown.

- [x] **Step 4: Verify GREEN**

  Run `python -m unittest tools.test_imu_shake_contract -v`.

### Task 2: Strict embedded action compatibility path

**Files:**
- Modify: `src/server/lingxin_server/lingxin_server.c`
- Test: `tools/test_lingxin_embedded_action_contract.py`

**Interfaces:**
- Consumes: `agent_response_text` values such as `好的，收到。json[{"action":"FORWARD","params":{"SPEED":50}}]` and documented `action_list` payloads.
- Produces: one `VOICE_MSG_CLOUD_ACTION_LIST` event per valid action object, with duplicate payloads suppressed within the current input round.

- [x] **Step 1: Write the failing regression test**

  Add fixtures for plain prose, malformed JSON, explicit `json[...]`, fenced ````json` arrays, and duplicate formal/fallback payloads. Assert that only explicit valid action arrays reach the shared publisher and that action logs identify source and duplicate suppression.

- [x] **Step 2: Run the focused test and verify RED**

  Run `python -m unittest tools.test_lingxin_embedded_action_contract -v` and confirm it fails because `agent_response_text` currently only publishes TTS text events.

- [x] **Step 3: Implement the minimal compatibility path**

  Add a bounded explicit-marker extractor, a shared action-array/object publisher, and per-input-round hashes reset on `CHAT_PHASE_INPUTING`. Call the extractor after publishing the original agent response text. Keep malformed content non-fatal and log `type`, source, action code, publish result, and dedupe decisions.

- [x] **Step 4: Verify GREEN**

  Run `python -m unittest tools.test_lingxin_embedded_action_contract -v`.

### Task 3: Regression and firmware build

**Files:**
- Verify: `apps/arcs-mini/services/service_v2_imu_interaction.c`
- Verify: `src/server/lingxin_server/lingxin_server.c`
- Verify: `build/.config`

**Interfaces:**
- Consumes: Tasks 1 and 2.
- Produces: a compile-verified `build/arcs-mini.bin` for `arcs_mini_v2_1` plus exact serial markers for device verification.

- [x] **Step 1: Run focused and existing regressions**

  Run `python -m unittest tools.test_imu_shake_contract tools.test_lingxin_embedded_action_contract tools.test_merge_contract tools.test_conversation_restore -v` and fix only regressions caused by this change.

  Result: the five focused/merge tests pass. `test_conversation_restore` retains the same seven pre-existing failures recorded before implementation because its rollback baseline predates current branch changes.

- [x] **Step 2: Build the target firmware**

  Run `.\build.ps1 -S .\apps\arcs-mini -B build -DBOARD=arcs_mini_v2_1`.

- [x] **Step 3: Verify the effective board and artifacts**

  Check `build/.config` for the selected board/config and report the absolute firmware artifact path and timestamp. Do not flash.
