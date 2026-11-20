# ARCS-MINI 对接阿里灵芯全双工 Voice-In/Voice-Out 计划

更新时间：2026-09-02
适用工程：apps/arcs-mini，默认板型 arcs_mini/当前产品板型
参考协议：https://eagent.edu-aliyun.com/console/device/#/help/api_device_without_sdk_voice_in_voice_out_app_full_duplex_api

本文供后续 AI 或开发人员使用。目标是按协议阶段取得证据，区分 Wi-Fi、WebSocket/鉴权、PCM 上传、云端 TTS 返回、MP3 播放和 ADB/USB 调试链路。

## 1. 官方流程与当前源码对照

阿里流程：建立 WebSocket，发送 start_task，等待 task_started；持续发送音频；服务端返回 asr_ended，必要时返回 task_interrupted；随后下行音频和一次 text_output，最后 task_ended。terminate_task 是可选主动中断，不是每轮正常结束必发。

| 官方步骤 | 当前实现/源码位置 | 当前行为 | 一致性与风险 |
|---|---|---|---|
| 1 请求 WebSocket | third_party/AI2T_LingXinEngine/src/voice_chat/chat_state_machine.c；src/server/lingxin_server/adapter/lingxin_websocket_adapter.c | 唤醒后懒加载 WSS，固定 /gw/ws/open/api/v1/agentChat、443、TLS | 每轮必须从 State_Idle 干净开始；旧会话残留会让新唤醒不再建连 |
| 2 确认连接 | lingxin_websocket_adapter.c 的 LISA_WS_ON_CONNECTED；protocol_manager.c | 设置连接标志，调用 sendStartTask | 已补 ws:connecting/ws:connected；握手前 DISCONNECTED/ERROR 转为失败事件 |
| 3 发送 start_task | protocol_manager.c: sendStartTask | header.action=start_task、header.task_id，payload 由运行时上下文生成 | 需核对 task_id、ai_app_code、设备身份和完整 payload；connect 返回成功不等于首帧成功 |
| 4 返回 task_started | protocol_manager.c: dealEventFromServer | isTaskStarted=true，通知 CHAT_EVENT_ON_AI_READY，随后启动录音 | 必须出现；否则 voiceChatSendAudio 因未启动而丢弃 PCM |
| 5-6 持续发送 PCM | state_upload_module_manager/chat_upload_manager.c、multimodal_upload.c、protocol_manager.c: voiceChatSendAudio | 录音回调产生 PCM，经 WebSocket binary 发送 | recorder frames 增长不等于云端收到；同时确认 send_audio_ok、binary 成功字节数、drop=0 |
| 7 asr_ended | protocol_manager.c | 已解析并记录 chat_manager_recv_asr_ended，主要做日志 | 不会自动结束录音；全双工时序需按服务端事件处理 |
| 8 task_interrupted | protocol_manager.c + chat_state_machine.c | 设置打断标志，再发送 CHAT_EVENT_ON_VAD_END，停录并发 end_audio | 项目自定义拼接；需防止重复停录、重复 end_audio，以及 TTS 首包到达时状态仍在上传态 |
| 9-10 Agent Flow/TTS | 云端 | 客户端等待下行，没有单独调用 | 正常；不要自行补发不存在的 TTS API |
| 11-12、14-15 音频流 | protocol_manager.c: dealResponseDataEvent；chat_state_machine.c: state_machine_receive_mp3_data；lingxin_audio_adapter.c | 支持 JSON response_data.payload.data.frame_base64 解码和 WebSocket binary 两条路径 | frame_type 必须是 audio；last_frame 目前只读取，结束通知仍是 TODO |
| 13 text_output | protocol_manager.c 转发；src/server/lingxin_server/lingxin_server.c 解析 | 预期处理 asr_final_text、agent_response_text、action_list | 需核对服务端 payload 是否真的是当前 type/result 结构；结构不符会漏文本但不一定影响音频 |
| 16 task_ended | protocol_manager.c | 清理任务标志，触发 State_Event_VoiceChat_AIEnd | 当前主要的结束依据；若只收到 last_frame 而没有 task_ended，状态可能卡住 |
| 17 terminate_task | protocol_manager.c、module_voiceChat_terminate | 仅满足连接和任务状态条件时发送 | 只用于主动打断；正常收到 task_ended 后不要强制发送 |
| 18 task_terminated | protocol_manager.c | 清除等待标志并触发终止回调 | 只能作为主动终止流程的确认，不要与 task_ended 混用 |
| 19-20 关闭连接 | closeWebsocket、ON_WEBSOCKET_DESTROY、状态机退出清理 | 会话退出/销毁时关闭；握手前失败没有 destroy，已补失败清理 | 验证录音停止、播放/任务结束、关闭 WebSocket、回 Idle 全部完成 |

### 最重要的差异

1. 建连是会话级懒加载，不是启动即长连接；状态机必须每轮回到 Idle。
2. task_interrupted 同时触发本地 VAD-end，必须做幂等保护。
3. response_data 的 last_frame=true 仍是 TODO，没有真正驱动音频结束，存在播放/任务结束竞态。
4. 下行同时兼容 JSON Base64 和 binary，调试时必须分别记录。
5. terminate_task 是可选中断，不应为对齐流程在正常轮次末尾强制调用。

## 2. TTS 不播报的证据链与决策树

实际链路：

response_data 或 WebSocket binary -> Base64 解码（仅 response_data） -> state_machine_receive_mp3_data -> state_download_feed_data 或 playback_manager_feed_data -> app_player_play_stream/app_player_write_stream -> PLAYER_EVT_PREPARED/PLAYING/COMPLETE。

module_bufferPlay_audioEnd 会把累计数据写入设备 /NAND:/lingxin_tts.mp3；tools/capture_lingxin_tts.ps1 通过 ADB 拉到 PC。快照写成功只证明收到了 MP3，不等于扬声器播放成功。

判断顺序：

```text
没有 ws:connected
  -> 查 Wi-Fi 关联、IP、DNS、TLS、URL、鉴权 header
有 ws:connected，没有 task_started
  -> 查 start_task 是否实际发送、JSON/payload/task_id、服务端 error
有 task_started，没有 chat_manager_send_audio_ok
  -> 查 recorder、server_ready/isTaskStarted、状态机上传状态
有 send_audio_ok，但没有 asr_ended/task_interrupted/task_ended
  -> 查 PCM 格式、binary frame、发送 drop、服务端错误
有 audio frame，没有 MP3 snapshot saved
  -> 查 frame_type=audio、frame_base64 解码、NAND/FAT 写入
有 MP3 snapshot saved，没有 PLAYER_EVT_PREPARED/PLAYING
  -> 查播放器初始化、MP3 magic、内存、app_player 返回值
有 PLAYER_EVT_PLAYING，仍听不到
  -> 查功放、音量、电源、音频输出引脚和喇叭
```

当前最值得优先验证：

- state_machine_receive_mp3_data 只接受 State_Download_Init、State_Download_Play、State_Task_Complete，或上传态且 s_full_duplex_task_interrupted=true 的特殊并行路径。首个 TTS frame 若在上传态且打断标志未置位，会打印“状态值不对,不可接受mp3数据”并丢弃。
- frame_type 缺失或不是 audio 时会走普通 stream-data，不进入 MP3 播放器。
- last_frame 当前不调用 module_bufferPlay_audioEnd 或等价事件。后续修改必须一次性结束，并兼容 last_frame 与 task_ended 先后顺序。
- stream 模式不一定产生 PLAYER_EVT_PLAYING；代码将首次成功 PCM write 视为播放启动，因此要同时看 pcm stream playback armed、PLAYER_EVT_ERROR、PLAYER_EVT_PLAYBACK_COMPLETE。

## 3. Wi-Fi、WebSocket、鉴权的判断边界

历史日志曾出现 ws:connected、chat_manager_start_task_send、task_started，证明至少有一轮 WSS、TLS、鉴权 header 和 start_task 完整成功，不能把全部故障直接归因于鉴权。

优先级：

1. Wi-Fi 是否稳定：关联、DHCP、IP、DNS、beacon lost；若 Wi-Fi 先断，WebSocket 1006 只是结果。
2. 会话是否回到 Idle：旧会话处于 State_Upload_Transfer、新唤醒进入 State_Terminate 时，可能根本没有新一轮 ws:connecting。
3. 首帧和服务端事件：有 ws:connected 但没有 task_started，才重点查 URL/header/payload/error。
4. 下行音频和播放：已有 task_started、PCM 上传、audio frame 后，鉴权已不是首要嫌疑。

已经做过的连接层修复：握手前失败转 ON_WEBSOCKET_CONNECTION_FAIL、失败异步清理 handler、连接状态跟踪、binary 发送重试和统计、nopoll 轮询让出 1 ms、WebSocket 线程优先级由 9 调为 6。仍需在设备上用完整 trace 验证。

## 4. ADB 经常断开的独立分析

这里的 ADB 是设备 USB ADB，不是灵芯 WebSocket，也不是网络 ADB。设备复位、固件崩溃、USB 栈重置或资源释放异常都可能让 adb devices 消失；主机 kill-server/start-server 无法让未重新枚举的 USB 设备恢复。

还要区分主机侧 Cannot mkdir '\\.android': Permission denied：这是 ADB server 用户目录/权限问题，不能当作 Wi-Fi 或灵芯鉴权失败。

建议：

- 烧录或复位后等待 3-5 秒，再执行 adb devices；不要并发 adb shell、日志抓取和烧录。
- ADB 消失时先物理断电重插；仍无设备则用 COM 串口、921600 波特率抓 boot/crash 日志。
- 不要在状态不明时反复执行 lingxin stop，防止 recorder/player/WebSocket 释放竞态。
- 主机侧单独修复 .android 目录权限和 ADB daemon；设备重新枚举后再执行 lingxin status/trace。

## 5. 后续 AI 的代码阅读顺序

1. src/server/lingxin_server/lingxin_server.c：服务入口、生命周期文本、配置和诊断命令。
2. src/server/lingxin_server/adapter/lingxin_websocket_adapter.c：WSS URL、header、连接回调、文本/binary 收发。
3. third_party/AI2T_LingXinEngine/src/voice_chat/protocol_manager.c：start_task、task_started、PCM、response_data、task_ended。
4. third_party/AI2T_LingXinEngine/src/voice_chat/chat_state_machine.c：Idle、Upload、Download、Terminate 和 state_machine_receive_mp3_data。
5. third_party/AI2T_LingXinEngine/src/voice_chat/state_upload_module_manager/chat_upload_manager.c、multimodal_upload.c：录音回调、PCM 分片、end_audio。
6. src/server/lingxin_server/adapter/lingxin_audio_adapter.c：MP3 缓冲、播放器、快照文件、播放器事件。
7. src/category/comm/msgs/voice_wakeup_msg.c、apps/arcs-mini/main.c：唤醒/按键、三击配网、静态 Wi-Fi 启动。
8. src/system/sys_wifi.c、src/system/sys_network_manager.c：保存 AP、关联、DHCP、网络状态和断线回调。
9. arcs-sdk/components/lisa_websocket/lisa_websocket.c、arcs-sdk/components/tinyusb-appclass/adb/：仅在上层证据指向底层时深入。

## 6. 必须保留的日志关键字

```text
ws:connecting
ws:connected
chat_manager_start_task_send
task_started
chat_manager_send_audio_ok
chat_manager_send_end_audio
chat_manager_recv_asr_ended
chat_manager_recv_task_interrupted
chat_manager_recv_audio_frame
chat_manager_recv_binary
stream audio end
MP3 snapshot saved
PLAYER_EVT_PREPARED
PLAYER_EVT_PLAYING
PLAYER_EVT_ERROR
PLAYER_EVT_PLAYBACK_COMPLETE
task_ended
task_terminated
```

同时记录 Wi-Fi 关联、DHCP、IP released/beacon lost 和 ADB 是否重新枚举。没有时间戳的零散提示音不能判断协议先后。

## 7. 推荐修复路线

### 阶段 A：恢复可观测性

1. 确认镜像包含 CONFIG_APP_STATIC_WIFI_BOOTSTRAP=y、SSID=ABC，密码不写日志。
2. 设备上线后执行 adb devices、lingxin status、lingxin trace，确认 Wi-Fi 有 IP。
3. 用 tools/capture_lingxin_tts.ps1 -Serial <设备序列号> -Text hello 做文本链路，优先证明云端能返回 MP3；拉到 PC 后检查 magic、长度和 SHA-256。

### 阶段 B：修正协议状态机

1. 为每个 task_id 建立单一生命周期，旧会话完成 end_audio/task_ended/close/Idle 后才允许新唤醒。
2. task_interrupted 做幂等：停录、end_audio、进入下载/并行播放各执行一次。
3. last_frame=true 增加一次性 audio-end 事件，兼容 last_frame/task_ended 任一先到，禁止重复结束播放器。
4. 首个 audio frame 若仍在 Upload，显式切换到并行播放状态，不能依赖隐含标志。
5. 为 frame_type、Base64 解码长度、binary 类型和播放器返回值增加错误日志。

### 阶段 C：验证音频输出

区分“收到云端数据”“快照写成功”“播放器启动”“扬声器实际有声”。快照可播放但设备无声时检查音量、功放、电源和 pinmux；快照为空或 magic 错误时回到 response_data 结构、Base64 解码和服务端帧格式。

### 阶段 D：修复 ADB/崩溃

用串口确认 lingxin stop 是否触发 assert/异常地址/USB 重置；检查 recorder/player/WebSocket 释放顺序和重复释放；将 ADB 主机权限修复与设备固件修复分开验证。

## 8. 修改约束与验收标准

- 协议字段以官方文档为准；仓库已有 third_party/AI2T_LingXinEngine，通常不需要另下载运行时 SDK。
- 优先改 apps/arcs-mini 或现有灵芯适配层；只有确认是公共 WebSocket/USB 缺陷时才改 arcs-sdk。
- 每次修改后构建 apps/arcs-mini，记录 board 和镜像；涉及设备行为时再烧录并留存串口/ADB 日志。
- 一轮成功对话最低验收链：wifi_has_ip -> ws:connected -> task_started -> send_audio_ok -> asr_ended/task_interrupted -> audio frame -> MP3 snapshot saved -> PLAYER_EVT_PLAYING 或首个 PCM write 成功 -> task_ended -> Idle。
- 任一环节缺失，都以该环节日志和源码返回值定位，不以“听到网络提示音”作为结论。
