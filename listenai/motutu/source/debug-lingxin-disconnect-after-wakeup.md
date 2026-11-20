# Debug Session: lingxin-disconnect-after-wakeup
- **Status**: [OPEN]
- **Issue**: 唤醒词触发后先提示“网络连接断开”，随后又提示“网络连接成功”，怀疑与灵芯全双工 WebSocket 建连/任务报文格式/服务端主动断连有关。
- **Debug Server**: N/A（本轮优先用设备 ADB/串口日志）
- **Log File**: `tmp/lingxin-disconnect-after-wakeup-*.log`

## Reproduction Steps
1. 上电设备并等待联网。
2. 触发一次唤醒词。
3. 观察是否先播报网络断开、随后网络成功，以及灵芯是否有文本/TTS 返回。

## Hypotheses & Verification
| ID | Hypothesis | Likelihood | Effort | Evidence |
|----|------------|------------|--------|----------|
| A | `start_task` 全双工报文字段仍不符合阿里文档，服务端快速关闭任务/连接 | High | Low | Pending |
| B | `task_started` 后端侧发送了不符合当前任务状态的控制事件，服务端返回错误后断开 | High | Low | Pending |
| C | 唤醒后网络探测自身触发 `VOICE_MSG_SYSTEM_NETWORK_PROBE_FAIL/SUCCESS`，与 WebSocket 无关 | Medium | Low | Pending |
| D | 服务端已经返回错误事件，但当前日志缺少错误码/错误信息，导致误判为网络问题 | High | Low | Pending |
| E | 静态 Wi-Fi bootstrap 在 WiFi Manager 自动连接已启用时又手动调用阻塞式 `sys_network_connect_wifi()`，晚返回 `-116` 并撞断现有 STA 链路 | High | Low | Confirmed |
| F | 自动结束录音后，`wait_send_left=1` 路径没有及时回调 `on_record_stop()`，导致 `end_audio` 未发送，服务端一直不进入下行 TTS | High | Medium | In Progress |

## Log Evidence
- `tmp/lingxin-full-duplex-live.log:2812` 收到服务端 `task_started`，说明 `start_task` 至少被服务端接受。
- `tmp/lingxin-full-duplex-live.log:2846` 仍在正常发送上行音频，`sent=100 bytes=128000`。
- `tmp/lingxin-full-duplex-live.log:2859-2887` 先发生 `wifi disconnected`、`voice_wifi_disconnected`、并清空 `voice_cloud_connected`。
- `tmp/lingxin-full-duplex-live.log:2899-2927` 随后立即播放网络断开提示音。
- `tmp/lingxin-full-duplex-live.log:2935-2945` 在 Wi-Fi 断开之后才出现 `nopoll_conn_tls_receive connection error return -76` 与 `ws:disconnected`。
- `tmp/lingxin-full-duplex-live.log:3287-3433` Wi-Fi 重连成功后，灵芯云连接重新恢复。
- `tmp/lingxin-disconnect-after-wakeup-live.log` 里先出现 `voice_cloud_connected` 和 `task_started`，随后同一轮日志才出现 `wifi_bootstrap` 线程中的 `arcs_wifi_sta_connect return: -116` / `static WiFi bootstrap connect request failed: -116`，紧接着才是 `wifi disconnected` 和 `ws:disconnected`。
- `src/system/sys_wifi.c` 通过 `sys_wifi_start(true)` 启用了 WiFi Manager 自动连接；`arcs-sdk/modules/wifi_manager/README.md` 明确说明启用自动连接后不建议再手动调用 `wifi_mgr_sta_connect()`。
- 取消强制 `chat_full_duplex` 后，设备日志不再出现 `task_started` 后立刻 `wifi disconnected` 的现象；同一轮只看到 `task_started` 和持续上行音频，未看到 `response_data` / `text_output` / `task_ended`。
- `C:\Users\marshall\AppData\Local\Temp\trae-agent-toolhost\jobs\job-4847df9b2ad3477fb46f4a3da1a52750\output.log` 里：
  - `22:46:39` 收到 `task_started`，随后开始正常 `chat_manager_send_audio_ok`。
  - `22:46:49` `lx.auto.end` 线程调用 `stop_chat_record(NULL)`，录音器成功关闭并销毁。
  - 但同一份日志里没有出现 `end_audio` / `task_ended` / `response_data` / `text_output`。
  - `22:48:18` 才出现一次 `chat_manager_recv_parse_error event null`，时间上晚于自动结束录音约 89 秒，更像后续杂帧/保活兼容性问题，而不是“无 TTS”的第一阻断点。

## Verification Conclusion
- Hypothesis A：**当前证据不支持**。服务端已返回 `task_started`，并非 `start_task` 一发出就因格式错误被拒。
- Hypothesis B：**当前证据不支持**。在 WebSocket 断开前没有看到服务端错误事件，先出现的是 Wi-Fi 断链。
- Hypothesis C：**已确认**。网络断开/成功提示来自真实的 Wi-Fi 断链和后续重连，而不是单纯 WebSocket 业务错误。
- Hypothesis D：**部分待查**。当前未看到服务端 `error` 事件，后续如果需要可继续补 `error/status` 观测点，但它不是当前主因。
- Hypothesis E：**已确认**。静态 Wi-Fi bootstrap 同时使用“保存 AP + 手动阻塞式 connect”，与已启用的 WiFi Manager 自动连接冲突，导致晚返回的手动连接请求把已建立的语音会话链路撞断。
- Hypothesis F：**正在收敛**。自动结束录音会触发 `stop_chat_record()`，但日志缺少后续 `end_audio`。当前最像的原因是 recorder manager 的 `wait_send_left=1` 停止路径没有及时跑到 `run_stop_callback(true) -> on_record_stop() -> voiceChatStopSendAudio()`。

## Fix Attempt
- `apps/arcs-mini/main.c`
  - 保留静态热点凭据写入。
  - 移除 bootstrap 中额外的 `sys_network_connect_wifi()` 调用，改为保存后等待 WiFi Manager 自动连接。
  - 保留日志，区分“保存时已连上 WiFi”和“等待自动连接”两种路径。

## Current Diagnostics
- 已为以下链路补充日志，待设备重新上线后验证：
  - `recorder_manager.c`: `run_stop_callback()`、`recorder_thread_wait_send_complete_callback`
  - `chat_upload_manager.c`: `on_record_stop()`、发送 `end_audio` 前
  - `protocol_manager.c`: `voiceChatStopSendAudio()` 实际发送前、`event null` 原始 message
