# Debug Session: voice-dialog-instability
- **Status**: [OPEN]
- **Issue**: 语音对话链路存在偶发不回复、首响慢、连续对话与 TTS 打断后不稳定的问题，需要通过运行时日志确认卡点并最小修复。
- **Debug Server**: pending
- **Log File**: .dbg/trae-debug-log-voice-dialog-instability.ndjson

## Reproduction Steps
1. 设备空闲一段时间后，使用唤醒词发起对话，观察是否只播唤醒回复而不进入正常对话。
2. 正常说一句话，观察首响时间、`task_started`、音频上送与 TTS 播放是否完整。
3. 在 TTS 播放期间再次唤醒并说一句，观察打断后是否重新上送并收到回复。
4. 连续多轮重复，观察会话结束、idle 回收和下一轮启动是否稳定。

## Hypotheses & Verification
| ID | Hypothesis | Likelihood | Effort | Evidence |
|----|------------|------------|--------|----------|
| A | WebSocket 复用旧 handler 时，`start_task` 偶发发送失败或回包缺失，导致 `task_started` 不稳定 | High | Low | Confirmed |
| B | 打断重启后状态机 / 上传门控不同步，录音线程启动了但 `server_ready` 未放行，最终 `sent=0` | High | Low | Partially confirmed |
| C | 生命周期 finished/starting 事件过早或重复，扰乱连续对话与 idle 计时，导致下一轮被错误拒绝 | Medium | Medium | Inconclusive |
| D | 静置后网络 / 连接恢复慢，导致首响慢或新会话卡在建连阶段 | Medium | Low | Partially confirmed |
| E | 本地 VAD 或录音线程在边界场景误判 no speech，导致实际说话但未上云 | Medium | Medium | Inconclusive |

## Log Evidence
- `tmp/flow-analysis/human-lifecycle-fix-live-log.txt:2360-2559`：可见 `upload:start_call` 后长时间没有 `task_started` / `chat:upload_ai_ready` / `record sender sent=1`，最终以 `local VAD no speech` 结束，说明一类“不回复”根因是 `start_task` 后上传门控未被放行。
- `tmp/flow-analysis/human-lifecycle-fix-live-log.txt:1807-1969`：打断轮次中存在 `chat:send_start_before_continue`、`record sender sent=1`、后续 `audio_response_start/text_output`，说明补种子修复能打通一部分打断链路。
- `tmp/flow-analysis/human-appcode-live-log.txt:1272-1315`：出现 `life:session_start_ignored_after_finish`，但同轮仍收到 `text_output` 与音频 chunk，说明生命周期事件存在噪声，但并非当前“完全不回复”的唯一根因。
- 最新修复中已额外加入 `chat_manager_diag_start_task_sent` / `chat_manager_diag_task_started_wait_end` / `chat_manager_start_task_timeout`，用于直接测量 `start_task -> task_started` 的等待窗口。

## Verification Conclusion
- 已完成最小修复：
  1. 保留 `start_task` 发送失败时的重建 websocket 兜底。
  2. 新增 `task_started` 等待超时保护（4 秒），避免设备在上传态悬挂 30 秒后才以 no-speech 退出。
  3. 新增运行时探针，记录 `start_task` 发送、等待结束原因、以及 `task_not_started` 时的等待时长。
  4. 新增唤醒启动重试：若首轮命中时状态机仍处于 `Terminate/Exit/NoVoice_*` 过渡态，异步启动线程会短暂重试，避免“第一次唤醒不回、第二次才回”。
  5. 修正打断后并行播放收尾：当 `task_interrupted` 场景的下行播放结束且 `task_ended` 已到，不再直接回 `Idle`，而是进入 `State_Task_Complete` 走正常 continue 链路。
- 已编译并烧录到设备，待继续进行真人长句 / TTS 中打断 / 连续多轮验证。
