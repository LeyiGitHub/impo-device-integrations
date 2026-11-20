# Debug Session: wakeup-fullchain-debug
- **Status**: [OPEN]
- **Issue**: 在设备已手动启动的前提下，按唤醒词触发全链路调试，排查 `WebSocket 建连 -> start_task/task_started -> 上行音频 -> ASR -> TTS -> 播放` 全流程中的延迟、异常、卡顿和无回复问题。
- **Scope**:
  - 唤醒词触发后的网络交互与状态机时序
  - 音频采集、上行发送、录音结束信号
  - ASR / `text_output` / `response_data` / `task_ended`
  - TTS 参数构造、下行音频接收、解码与播放
- **Reference**:
  - `https://eagent.edu-aliyun.com/console/device/#/help/api_device_without_sdk_voice_in_voice_out_app_full_duplex_api`

## Hypotheses
| ID | Hypothesis | Likelihood | Evidence |
|----|------------|------------|----------|
| A | 唤醒词后链路没有真正走到 `start_task -> task_started`，问题停在建连或任务启动前 | Medium | Pending |
| B | `task_started` 已成功，但上行音频停止/`end_audio` 未正确发送，导致服务端不进入 TTS 下行 | High | Pending |
| C | 服务端已返回 `response_data` / `text_output`，但本地事件解析兼容性不足，导致被丢弃 | High | Pending |
| D | TTS 音频已下发，但本地 MP3/PCM 流式播放、状态回调或播放器切换环节丢失 | Medium | Pending |
| E | 全双工任务模式与当前固件默认 `chat_vad`/录音结束策略存在时序冲突，造成延迟或打断异常 | High | Pending |

## Evidence Targets
- 设备侧：
  - `ws:connecting/connected/disconnected`
  - `chat:start_new_chat*`
  - `chat_manager_recv_event`
  - `chat_manager_send_audio_ok`
  - `chat_api_stop_chat_record_called`
  - `chat_manager_send_end_audio_try`
  - `chat_manager_recv_audio_frame`
  - `life:text_*`
  - `PLAYER_EVT_*`
- 云端时序对照：
  - `start_task`
  - `task_started`
  - `asr_ended`
  - `task_interrupted`
  - `response_data`
  - `text_output`
  - `task_ended`

## Reproduction Steps
1. 连接当前设备，确认在线方式。
2. 通过 `adb devices` 与 `COM3` 串口检查当前可访问设备。
3. 通过串口发送 `help / threads / lingxin help / device get_device_id` 探测 app shell 是否已启动。

## Log Evidence
- `adb devices` 当前为空，未发现可用 ADB 设备。
- `tmp/serial-shell-check-fullchain.log` 显示：
  - 仅有 boot 早期日志：`boot running...`、`serial num: 6b3bc01b1342ccbd`
  - `18s` 内发送 `help / threads / lingxin help / device get_device_id` 没有任何 shell 回应
  - 说明当前可达设备仍停留在 boot 早期或未进入 CP app shell，暂时无法执行“唤醒词 -> 网络全链路”运行时调试
- 在用户手动重启后，设备恢复 `ADB`，可进入 shell，`version` 为 `2.6.0-e1860f9c`。
- 单因素复现结果：
  - 单独执行 `lingxin chat` 后，`ADB` 在 `12s` 内保持在线，未复现“必须拔电”的严重故障。
  - 单独执行 `interact start` 后，`ADB` 也保持在线，未复现硬死机。
  - 一次并发 `lingxin chat / lingxin trace / lingxin text hello` 复现中，设备从 `ADB` 完全消失，且用户反馈必须拔电才能恢复；该问题已作为**高严重度稳定性问题**记录，但当前尚未证明单因素必现。
- `interact start` / `lingxin text hello` 的 `lingxin trace` 进入聊天状态机：
  - `chat:begin`
  - `chat:sm_state=0`
  - `chat:get_start_props`
  - `chat:task_id_protocol_ok`
  - `chat:disable_welcome_audio`
  - 后续可见 `sm:wakeup_detected`、`sm:wakeup_idle_branch`、`sm:wakeup_to_upload_init`
- 文本链路证据：
  - `lingxin text hello` 过程中看到实时日志 `life:agent=汪汪！又见面啦～`
  - 说明纯文本下游链路并非完全无响应，至少 agent 文本输出已有返回
- 关键观测限制：
  - `tmp/lingxin-text-seq.log` 的原始字节显示 `lingxin trace` 缓冲区中出现真实的 `0x00`，例如：
    - `chat:task_id_protocol_ok|c\\0`
  - 这会让 `strlen()` 提前截断 trace，导致后续步骤不可见，当前 `trace` 不能再作为完整链路的唯一证据来源

## Hypotheses & Verification
| ID | Hypothesis | Status | Evidence Summary |
|----|------------|--------|------------------|
| A | 唤醒后链路没有走到 `start_task -> task_started` | ⏳ Inconclusive | `interact start` / `lingxin text hello` 已进入 `sm:wakeup_*`，但 `trace` 被 `0x00` 污染截断，尚未直接看到 `task_started` |
| B | `task_started` 成功但 `end_audio` 未发送，导致云端不进入 TTS | ⏳ Inconclusive | 纯文本路径不依赖 `end_audio`，但已出现 agent 文本输出；语音链仍缺完整运行时证据 |
| C | 服务端已返回 `response_data/text_output`，但本地解析兼容性不足 | ⏳ Inconclusive | 已见 `life:agent=汪汪！又见面啦～`，说明至少有文本输出回到本地，但尚未拿到完整协议事件日志 |
| D | TTS 音频已下发，但本地播放链路没接住 | ⏳ Inconclusive | 当前还未抓到可靠的 `response_data/PLAYER_EVT_*` 闭环 |
| E | 全双工时序与当前录音/状态机策略冲突 | ⏳ Inconclusive | `sm:wakeup_to_upload_init` 已出现，但缺少 `task_started/response_data/task_ended` 的连续证据 |

## Current Status
- **Open finding 1**: 设备存在一次“触发后 ADB 消失，需拔电恢复”的高严重度稳定性问题，但当前只在并发 shell 命令复现中出现，尚未单因素复现。
- **Open finding 2**: `lingxin_trace` 缓冲区存在 `0x00` 污染，正在破坏链路观测结果；后续需要依赖新增纯日志插桩而非仅靠 trace。

## Current Status
- **Blocker**: 当前可访问板子未进入可调试的 app/shell 状态，无法开始全链路唤醒词运行时取证。
