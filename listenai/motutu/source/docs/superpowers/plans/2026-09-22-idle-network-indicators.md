# Idle shutdown and network indication implementation plan

**Goal:** Disable five-minute automatic sleep, retain twenty-minute idle shutdown, make provisioning/network/low-battery failures visible and investigate connection recovery.

**Architecture:** Keep the standby coordinator alive with automatic sleep disabled by configuration. Its shutdown deadline must also work in ACTIVE. Render status alerts centrally through the existing RGB worker and five-pixel system frame, using cached network-manager status instead of cloud session lifetime. Fix network recovery only where code/test evidence establishes a defect.

**Tech stack:** ARCS C, FreeRTOS, Kconfig, existing RISC-V simulator tests.

**Spec:** User request in this task, 2026-09-22.

## Constraints

- No audio recording; state logs only. Do not change dialogue task ownership, microphone/gain, or saved credentials.
- Provisioning: orange, eyes (pixels 2 and 4), 300 ms on/700 ms off.
- Disconnected: orange, all five pixels, same cadence. Normal cloud session closure is not a network failure.
- Discharging battery <=20%: red, eyes, same cadence; retain 25% hysteresis.
- Priority: provisioning/success, network unavailable, low battery, existing dialogue/show effects. Sleep/manual RGB ownership still respected.
- Twenty-minute timeout measures user inactivity while awake as well as manually sleeping; background idle stretch must not keep the device alive. Busy foreground work and accepted input must win over shutdown.

## Work

- [x] Add failing timer tests for awake deadline, user/wake race, cancelled shutdown, busy work, USB guard, wraparound, automatic sleep disabled.
- [x] Add configuration switch and independent awake shutdown deadline in service_v2_voice_standby.c; preserve manual sleep APIs.
- [x] Add RGB policy/frame tests for on/off boundaries, physical pixel masks, priority and network restoration. Update service_v2_rgb_effect_policy.c/h and service_v2_rgb_effect.c.
- [x] Audit sys_wifi, network manager/probe, wake/offline recovery and voice notifications. Document proven gaps; add focused tests before fixes.
- [x] Run relevant timer/RGB/network/dialogue regression tests, build software and hardware AEC without changing version or release archive.
- [x] Independent review; repair findings, record unresolved device verification needs. Do not claim customer failure reproduced without a matching device trace.

## Outcome

116 checks passed; both AEC variants built successfully. See `doc/网络恢复与灯效调整-20260922.md` for confirmed defects, artifact hashes and remaining device validation. No device flash or release-archive replacement performed.
