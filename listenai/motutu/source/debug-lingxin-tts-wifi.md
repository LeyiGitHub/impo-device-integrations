# Debug Session: lingxin-tts-wifi
- **Status**: [OPEN]
- **Issue**: 灵芯对话存在 TTS 首包回复慢、网络连接反复断开和重连的问题，需要按运行时证据定位 WebSocket 断连来源、各阶段耗时和重连链路。
- **Debug Server**: pending
- **Log File**: .dbg/trae-debug-log-lingxin-tts-wifi.ndjson

## Reproduction Steps
1. 设备联网并保持 ADB 可连通。
2. 触发一轮灵芯对话，观察从唤醒/发起到 `task_started`、首包 TTS、开始播放的时间。
3. 连续发起多轮对话，观察 Wi-Fi / WebSocket 是否出现断开与重连抖动。
4. 保留本轮运行日志，用于对比 `pre-fix` 与 `post-fix`。

## Hypotheses & Verification
| ID | Hypothesis | Likelihood | Effort | Evidence |
|----|------------|------------|--------|----------|
| A | WebSocket 1006 由底层发送/接收错误或心跳超时触发，但当前应用层缺少断开前最后一跳证据 | High | Medium | Pending |
| B | `task_started -> 首包TTS` 的主要耗时发生在云端启动确认、服务端首包准备或上传收口，而不是本地播放器 | High | Medium | Pending |
| C | 处理后音频接回后，静音判定或 `end_audio` 收口仍然过慢，导致服务端迟迟不返回 TTS | Medium | Medium | Pending |
| D | Wi-Fi 重连链路存在状态清理不完整或重复连接，造成断开/重连抖动 | High | Medium | Pending |

## Log Evidence
- Instrumentation added:
  - `src/server/lingxin_server/adapter/lingxin_websocket_adapter.c`
    - log Wi-Fi state and connect result when WebSocket enters `connecting / connected / error / disconnected`
    - log binary send retries in realtime audio path
  - `src/system/sys_wifi.c`
    - log `connecting / connected / connect_failed / disconnected` with Wi-Fi manager error details
  - `src/server/lingxin_server/adapter/lingxin_audio_adapter.c`
    - timing marks for `auto_end_requested / auto_end_stop_record / auto_end_vad_exit`
    - log speech-detected and silence-accumulating transitions for local auto-end
    - log processed mono audio level snapshot every 25 frames
  - `third_party/AI2T_LingXinEngine/src/voice_chat/protocol_manager.c`
    - timing marks for `end_audio_begin / end_audio_sent`
  - `apps/arcs-mini/voice_player.c`
    - timing mark for `tts_player_playing`
    - log key player message inputs: wakeup / probe / cloud connect / disconnect / TTS URL
  - `src/category/comm/msgs/voice_wakeup_msg.c`
    - log wakeup snapshot before Lingxin chat async start
  - `src/category/comm/msgs/voice_platform.c`
    - log probe success/fail and Lingxin cloud-connect snapshot
  - `src/server/lingxin_server/lingxin_server.c`
    - log chat_start/chat_end_record state snapshot
  - `arcs-sdk/components/lisa_websocket/lisa_websocket.c`
    - log websocket queue depth, pending-write progress, and binary enqueue pressure
- Evidence summary:
  - `tmp/live-network.txt`
    - multiple rounds show `task_started` quickly, but `audio_response_start` arrives after `12s~31s`
    - repeated `auto end requested: reason=max_record_duration, speech_ms=30000, silence_ms=0`
    - repeated `queue has more data, ignore this frame` followed by `chat_manager_send_audio_fail`
  - `tmp/tts-text-control.txt`
    - text control round reaches `task_started -> audio_response_start -> first_audio_frame` in about `4s`
    - indicates Lingxin backend itself can return TTS promptly when voice upload is bypassed
  - `tmp/processed-voice-test.txt`
    - processed mono `avg_abs` samples are typically `907~1429`
    - current local auto-end thresholds are `speech>=600`, `silence<=500`
    - upload path applies `+6dB (x2)` gain before forwarding to Lingxin, which can bias local VAD toward "always speech"

## Intermediate Conclusions
- Hypothesis A: partially confirmed
  - wakeup path can hit `chat:wakeup_keep_current_task`, but this is not the only blocker
- Hypothesis B: confirmed
  - local websocket send path drops voice frames under backpressure, causing `chat_manager_send_audio_fail`
- Hypothesis C: confirmed
  - local VAD/auto-end is miscalibrated for boosted processed audio, so voice rounds often stop only at `max_record_duration=30000ms`
- Hypothesis D: partially confirmed
  - legacy LSChat cloud-state compatibility remains in app layer and can create state ambiguity, but current no-TTS primary blockers are voice upload/VAD related

## 2026-09-05 Second Repro Evidence
- `tmp/lingxin-live-capture.log`
  - `13:30:28.553`: `websocket_connected`
  - `13:30:28.688`: `task_started`
  - `13:30:28.689`: `chat:upload_ai_ready`
  - `13:30:28.962`: `speech_seen=0 vad_upload=0 speech_ms=144 total_ms=2000`
  - `13:30:28.290`: `speech_seen=0 vad_upload=0 speech_ms=224 total_ms=2400`
- Conclusion:
  - 服务端已经进入可收音状态，但本地仍未满足 `LINGXIN_AUTO_END_MIN_SPEECH_MS=320ms`，导致上传闸门未打开。
  - 这说明“无 TTS”并不总是 WebSocket 未连上；本轮更具体的根因是本地 VAD 开闸过晚。

## Fix Attempt
- `src/server/lingxin_server/adapter/lingxin_audio_adapter.c`
  - 将 `LINGXIN_AUTO_END_MIN_SPEECH_MS` 从 `320ms` 下调到 `160ms`
  - 保留现有 silence-based auto-end 逻辑不变
  - 新增 `local_vad_upload_enabled` 时序点，便于 post-fix 验证本地开闸时机
- Build:
  - `build/arcs-mini.bin` rebuilt successfully at 2026-09-05 after the fix

## 2026-09-05 Structural Fix
- 对照 `doc/对话完整流程.md`，`task_started` 后应立即连续上传音频，而不是继续等待本地 VAD 判定“已说话”。
- 旧逻辑中，`lingxin_record_enqueue_after_vad()` 会在 `auto_end_speech_seen=0` 时持续只写 preroll，不真正上送，这会导致：
  - 服务端已经 `AI_READY`
  - 本地 sender 线程已就绪
  - 但短句或轻声说话仍可能一帧都不上送
- 新逻辑：
  - `module_record_is_server_ready()==false` 时仍只缓存 preroll
  - 一旦 `AI_READY`，立即开启 upstream upload 并释放 preroll
  - 本地 VAD 只负责 `auto_end` / `vad_exit`，不再决定“是否允许开始上传”
- 这属于链路职责拆分修复，不再依赖继续调整 `speech_ms` 阈值碰运气。

## Verification Conclusion
- Pending
