# Debug Session: dog-front-leg-direction
- **Status**: [OPEN]
- **Issue**: 左招手和左前发球在实物上仍表现为左前腿向后踢，和预期的向前抬腿不一致。
- **Debug Server**: pending
- **Log File**: .dbg/trae-debug-log-dog-front-leg-direction.ndjson

## Reproduction Steps
1. 打开控制页并强刷缓存。
2. 生成或选择 `wave_left` / `serve_left` 模板。
3. 发送到设备执行，观察左前腿实际方向。

## Hypotheses & Verification
| ID | Hypothesis | Likelihood | Effort | Evidence |
|----|------------|------------|--------|----------|
| A | 网页模板里左前腿逻辑角已经反转，但设备端 joint dir / abs 映射把它再次翻回去了 | High | Low | Pending |
| B | 网页发送的 JSON 不是当前页面看到的模板，实际还在用旧缓存或旧生成结果 | High | Low | Pending |
| C | 设备端 `motutu_execute_sequence_json()` 对 logical/abs 的解释与网页/LeRobot 不一致 | Medium | Medium | Pending |
| D | 左前腿单腿方向校准（servo dir / calibration）和当前动作模板假设不一致 | High | Low | Pending |
| E | 动作执行顺序里后续收尾帧覆盖了观察窗口，让人看到的是“回摆”而不是“前抬”主动作 | Medium | Low | Pending |

## Log Evidence
- Debug server started: `http://127.0.0.1:7777/event`
- Device page check returned `PAGE_HAS_CORRECTED_LEFT_TEMPLATES`
  - `wave_left` template on device page is `lf:-24, rf:-10, lr:-22, rr:14`
  - `serve_left` template on device page is `lf:-20, rf:-8, lr:-24, rr:18`
- Runtime calibration from `dog calib show`:
  - `lf dir=1`, `rf dir=-1`, `lr dir=1`, `rr dir=-1`
- Runtime evidence from `dog wave_left`:
  - First visible target reached `logical lf=-24 rf=-10 lr=-22 rr=14`
  - Converted abs values were `lf=66 rf=100 lr=68 rr=76`
- Web API runtime evidence:
  - `/api/dog/sequence` request body preview showed corrected left-wave sequence with `lf` values `70 -> 56 -> 74 ...`
  - Device accepted the request and returned `{"ok":true,"ret":0}`

## Verification Conclusion
- `B` disproved: device page is already serving corrected left-action templates, not an old template.
- `C` not supported by current evidence: web and device both resolve to the same left-wave angle family (`lf < 90`).
- Current software chain is internally consistent:
  - page template -> web request body -> device parse -> runtime apply
  - all are sending left-front absolute angles below `90`.
- Remaining likely causes:
  - `D`: current physical assembly / user-observed direction may no longer match the original calibration assumption.
  - `E`: with single-DOF front leg, a “forward raise” still looks like a kick because body support posture is weak; the issue may be motion design rather than stale direction data.
