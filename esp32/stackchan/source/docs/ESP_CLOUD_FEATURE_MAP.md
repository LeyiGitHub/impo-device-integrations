# ESP 云端方案功能梳理

本文档梳理的是当前 `xiaozhi-esp32` 源码里“原厂云端方案”对 ESP 设备提供的完整协作能力。目标不是再写一层临时 WebSocket，而是弄清楚原本云端怎样驱动设备，后续 Android 手机端要作为“本地云端”时，应复刻哪些协议和行为。

源码基准：

- ESP 固件：`xiaozhi-esp32`
- Android 本地桥接：`/Users/xiejiaxing/Documents/yunxi/phoneclaw`
- 主要源码入口：`xiaozhi-esp32/main/application.cc`
- WebSocket 协议文档：`xiaozhi-esp32/docs/websocket_zh.md`

## 一句话结论

原厂云端体验不是“给 ESP 推一段音频”这么简单，而是由这些部分一起完成：

- 设备负责唤醒词、录音、Opus 编解码、播放、屏幕状态、表情、MCP 工具执行、休眠条件判断。
- 云端负责 ASR 端点判断、模型调用、TTS 流式下发、每轮会话状态控制、表情指令、工具调用、OTA/激活配置、必要时关闭通道。
- 设备的“多久没声音就不继续听”主要依赖云端 ASR/VAD 端点判断；ESP 本地 AFE 会产生 VAD 状态，但当前应用层没有独立完成完整的云端级停听策略。
- 设备能进入休眠的前提是：状态为 `Idle`、音频通道关闭、音频队列空闲。因此手机端如果一直保持 WebSocket 打开或让设备停在 `Listening/Speaking`，设备就不会像原厂云端那样自然回到待机/休眠。

## 总体架构

```mermaid
flowchart LR
  Boot["启动"] --> Network["WiFi/网络"]
  Network --> OTA["OTA/激活/配置"]
  OTA --> Protocol["协议选择"]
  Protocol --> MQTT["MQTT JSON + UDP 音频"]
  Protocol --> WS["WebSocket JSON + Binary 音频"]
  WS --> App["Application 状态机"]
  MQTT --> App
  App --> Audio["AudioService: AFE/VAD/Opus/播放"]
  App --> Display["Display: 状态/聊天/表情"]
  App --> MCP["MCP Server: 设备工具"]
  App --> Sleep["SleepTimer: 空闲休眠"]
```

核心目录：

| 功能 | 代码路径 |
| --- | --- |
| 应用状态机、消息分发 | `xiaozhi-esp32/main/application.cc`, `application.h` |
| 状态转移合法性 | `xiaozhi-esp32/main/device_state_machine.cc`, `device_state.h` |
| 协议抽象 | `xiaozhi-esp32/main/protocols/protocol.cc`, `protocol.h` |
| WebSocket 音频通道 | `xiaozhi-esp32/main/protocols/websocket_protocol.cc` |
| MQTT + UDP 音频通道 | `xiaozhi-esp32/main/protocols/mqtt_protocol.cc` |
| 音频输入/输出/Opus | `xiaozhi-esp32/main/audio/audio_service.cc` |
| AFE/VAD/降噪/AEC | `xiaozhi-esp32/main/audio/processors/afe_audio_processor.cc` |
| 唤醒词 | `xiaozhi-esp32/main/audio/wake_words/` |
| MCP 工具 | `xiaozhi-esp32/main/mcp_server.cc`, `mcp_server.h` |
| OTA/激活/配置 | `xiaozhi-esp32/main/ota.cc`, `ota.h` |
| 屏幕/表情 | `xiaozhi-esp32/main/display/` |
| 休眠 | `xiaozhi-esp32/main/boards/common/sleep_timer.cc` |
| 编译配置 | `xiaozhi-esp32/main/Kconfig.projbuild` |

## 协议形态

### 1. WebSocket 方案

WebSocket 是当前我们做 Android 本地云端时最直接的方案。它使用：

- JSON 文本帧做控制消息。
- Binary 帧传 Opus 音频。
- 设备主动连接服务端。
- 服务端必须先响应 `hello`，否则设备等待 10 秒后超时。

设备 hello 示例：

```json
{
  "type": "hello",
  "version": 1,
  "features": {
    "mcp": true
  },
  "transport": "websocket",
  "audio_params": {
    "format": "opus",
    "sample_rate": 16000,
    "channels": 1,
    "frame_duration": 60
  }
}
```

服务端 hello 示例：

```json
{
  "type": "hello",
  "transport": "websocket",
  "session_id": "session-xxx",
  "audio_params": {
    "format": "opus",
    "sample_rate": 24000,
    "channels": 1,
    "frame_duration": 60
  }
}
```

设备连接时还会带 HTTP Header：

- `Authorization`
- `Protocol-Version`
- `Device-Id`
- `Client-Id`

本地桥接模式 `CONFIG_USE_ESP_MOBILE_BRIDGE` 下，WebSocket 地址来源顺序是：

1. UDP 自动发现 Android App 返回的 URL。
2. NVS `esp_mobile_bridge` 保存的 `url/token/version`。
3. Kconfig 默认值 `CONFIG_ESP_MOBILE_BRIDGE_URL`。

相关代码：

- `websocket_protocol.cc::OpenAudioChannel`
- `websocket_protocol.cc::DiscoverMobileBridgeUrl`
- `websocket_protocol.cc::GetHelloMessage`
- `websocket_protocol.cc::ParseServerHello`

### 2. MQTT + UDP 方案

原厂云端也支持 MQTT 控制 + UDP 音频：

- MQTT 传 JSON 控制消息。
- UDP 传音频包。
- UDP 音频用 AES-CTR 加密。
- 服务端 hello 返回 `udp.server`、`udp.port`、`key`、`nonce`。
- MQTT 收到 `goodbye` 时设备会关闭音频通道，但不会再回发 `goodbye`，避免 ping-pong。

服务端 hello 必须包含：

```json
{
  "type": "hello",
  "transport": "udp",
  "session_id": "session-xxx",
  "audio_params": {
    "format": "opus",
    "sample_rate": 24000,
    "channels": 1,
    "frame_duration": 60
  },
  "udp": {
    "server": "x.x.x.x",
    "port": 12345,
    "key": "...",
    "nonce": "..."
  }
}
```

相关代码：

- `mqtt_protocol.cc::GetHelloMessage`
- `mqtt_protocol.cc::ParseServerHello`
- `mqtt_protocol.cc::OpenAudioChannel`
- `mqtt_protocol.cc::CloseAudioChannel`

对我们当前手机端方案来说，优先复刻 WebSocket 即可；MQTT/UDP 属于后续性能或兼容增强项。

## 设备到云端消息

| 类型 | 方向 | 用途 | 手机端必须处理吗 |
| --- | --- | --- | --- |
| `hello` | ESP -> 云端 | 建立会话，声明音频参数和特性 | 必须 |
| Binary Opus | ESP -> 云端 | 麦克风音频流 | 必须 |
| `listen/start` | ESP -> 云端 | 开始听用户说话 | 必须 |
| `listen/stop` | ESP -> 云端 | 手动停止听 | 必须 |
| `listen/detect` | ESP -> 云端 | 唤醒词已检测，携带唤醒词文本 | 必须 |
| `abort` | ESP -> 云端 | 打断当前回复 | 必须 |
| `mcp` | ESP -> 云端 | MCP JSON-RPC 响应或设备能力交互 | 建议补齐 |
| `goodbye` | ESP -> 云端 | MQTT 模式关闭会话 | WebSocket 暂不需要 |

`listen/start` 的三种模式：

| mode | 含义 | 行为重点 |
| --- | --- | --- |
| `auto` | 自动停听 | 云端应做静音/端点判断，拿到最终文本后进入模型/TTS |
| `manual` | 手动停听 | 需要用户再次触发停止 |
| `realtime` | 实时对话/AEC | 可边听边播，依赖 AEC 支持 |

当前默认策略：

- `aec_mode_ == kAecOff` 时默认 `auto`。
- 开启 AEC 后默认 `realtime`。
- 代码：`Application::GetDefaultListeningMode`。

## 云端到设备消息

| 类型 | 示例 | ESP 行为 | 手机端责任 |
| --- | --- | --- | --- |
| `hello` | `{"type":"hello","transport":"websocket","session_id":"..."}` | 握手完成，打开音频通道 | 必须最先返回 |
| `stt` | `{"type":"stt","text":"几点了"}` | 屏幕显示用户文字 | ASR 成功后发送 |
| `llm` | `{"type":"llm","emotion":"happy"}` | 设置表情 | 模型回复前/中动态发送 |
| `tts/start` | `{"type":"tts","state":"start"}` | 进入 `Speaking`，停止录音 | 下发音频前发送 |
| `tts/sentence_start` | `{"type":"tts","state":"sentence_start","text":"现在是..."}` | 屏幕显示助手文字 | 每句/每段 TTS 前发送 |
| Binary Opus | 二进制帧 | 解码播放 | 按服务端 hello 的音频参数下发 |
| `tts/stop` | `{"type":"tts","state":"stop"}` | 播放结束，转 `Listening` 或 `Idle` | 音频结束后必须发送 |
| `mcp` | JSON-RPC payload | 执行设备工具/返回工具结果 | 需要补齐 |
| `system` | `{"type":"system","command":"reboot"}` | 重启设备 | 可选 |
| `alert` | `{"type":"alert","status":"...","message":"...","emotion":"..."}` | 弹提示、震动音、表情 | 建议补齐 |
| `custom` | `{"type":"custom","payload":{...}}` | 编译开启后显示 payload | 可选 |

关键点：

- ESP 只有在 `Speaking` 状态才会把收到的二进制音频放入播放队列。
- 所以下发音频前必须先发 `tts/start`。
- `tts/stop` 之后，如果当前 `listening_mode_ == manual`，设备回 `Idle`；否则会回 `Listening`。
- 如果我们希望单轮对话结束后回待机，手机端要么关闭 WebSocket 音频通道，要么让状态机确实回到 `Idle`。

## 音频能力

### 输入

设备侧麦克风音频：

- 采样率：16kHz。
- 声道：mono。
- 编码：Opus。
- 帧长：`OPUS_FRAME_DURATION_MS`，常见为 60ms。
- 发送位置：`Application::Run` 处理 `MAIN_EVENT_SEND_AUDIO`，调用 `protocol_->SendAudio(...)`。

AFE 处理链路：

- 输入任务读 codec PCM。
- AFE 做降噪、VAD、可选 AEC。
- 输出固定按 Opus 帧长度聚合。
- Opus 编码后放入发送队列。

相关代码：

- `audio_service.cc`
- `afe_audio_processor.cc`

### 输出

云端下发音频：

- WebSocket binary frame。
- Opus 编码。
- sample rate 由服务端 hello 的 `audio_params.sample_rate` 决定。
- ESP 解码器按设备 codec 输出采样率初始化，如果服务端采样率不同，固件会提示可能重采样失真。

要稳定播放，手机端需要保证：

- 先发 `tts/start`，再发 `sentence_start`，再推 Opus binary。
- Opus 帧参数和 hello 里声明的一致。
- 不要一次性塞爆播放队列，最好按帧间隔节流。
- 一轮所有音频发完后再发 `tts/stop`。
- 中途收到 `abort` 要立即停止模型/TTS/音频发送。

## 唤醒词与“唤醒词变输入”的问题

当前源码支持多种唤醒词：

- `USE_ESP_WAKE_WORD`
- `USE_AFE_WAKE_WORD`
- `USE_CUSTOM_WAKE_WORD`

当前配置里自定义唤醒词相关项：

- `CUSTOM_WAKE_WORD = "xiao tu dou"`
- `CUSTOM_WAKE_WORD_DISPLAY = "小土豆"`
- `CUSTOM_WAKE_WORD_THRESHOLD = 20`
- `SEND_WAKE_WORD_DATA = y`

唤醒流程：

1. ESP 本地检测到唤醒词。
2. `Application::HandleWakeWordDetectedEvent` 进入连接/唤醒流程。
3. 如果开启 `SEND_WAKE_WORD_DATA`，设备会先把唤醒词对应的音频帧发送给云端。
4. 然后发送 `listen/detect`，`text` 是唤醒词显示文本。
5. 设备进入默认监听模式，继续发送用户后续语音。

之前“唤醒后模型直接回复小土豆”的原因很可能是：

- 云端/手机端把 `listen/detect.text = 小土豆` 当成了一条真实用户输入。
- 或者 ASR 把唤醒词音频也识别成了用户文本并送入模型。

正确处理：

- `listen/detect` 只作为唤醒事件，不应进入聊天模型。
- 唤醒词音频可以用于云端增强唤醒确认，但不能直接拼进用户问题。
- 手机端 ASR 的最终文本如果只等于唤醒词，应丢弃这一轮文本，继续等待后续语音或超时回待机。

## VAD、自动停听与休眠

### VAD 在哪里

设备本地 AFE 会产生 VAD 状态：

- `VAD_SPEECH` -> 说话中。
- `VAD_SILENCE` -> 静音。

代码：

- `AfeAudioProcessor::AudioProcessorTask`
- `AudioService::OnVadStateChange`
- `Application` 中 VAD 主要用于 LED 状态提示。

### “多久没声音后不继续听”

当前 ESP 固件的应用层没有完整实现“本地端点判断后自动提交”的云端逻辑。它做的是：

- 进入 `Listening` 后发送 `listen/start mode:auto`。
- 持续把 Opus 音频发给云端。
- 云端负责判断用户说完了没有。
- 云端拿到最终文本后发送 `stt`、模型回复、`tts/start/audio/stop`。

所以手机端作为本地云端时，必须补齐端点策略：

| 场景 | 手机端应做 |
| --- | --- |
| 唤醒后一直没人说话 | 几秒后停止 ASR，关闭通道，让设备回 `Idle` |
| 用户说话后静音 | 认定一句话结束，提交 ASR 最终文本 |
| ASR 只识别到唤醒词 | 忽略文本，继续短暂等待真正问题 |
| 模型/TTS 过程中再次唤醒 | 收到 `abort` 后取消模型/TTS，清空发送队列，重新听 |
| TTS 播完 | 发 `tts/stop`，必要时关闭 WebSocket |

### 休眠条件

`Application::CanEnterSleepMode()` 必须同时满足：

- `DeviceState == Idle`
- `protocol_->IsAudioChannelOpened() == false`
- `audio_service_.IsIdle() == true`

`SleepTimer` 默认在空闲约 20 秒后进入 light sleep，deep sleep 默认关闭。

因此本地手机云端要模拟原厂体验，关键不是“发一个休眠命令”，而是：

- 正确结束本轮会话。
- 不要让设备停在 `Listening`。
- 不要长期保持音频通道打开。
- TTS 后收尾要干净，必要时主动关闭 WS。

## 状态机

设备状态：

| 状态 | 含义 |
| --- | --- |
| `Starting` | 启动中 |
| `WifiConfiguring` | 配网中 |
| `Activating` | OTA/激活检查 |
| `Idle` | 待机，可唤醒 |
| `Connecting` | 正在打开音频通道 |
| `Listening` | 正在录音上传 |
| `Speaking` | 正在播放云端音频 |
| `Upgrading` | OTA 升级 |
| `AudioTesting` | 音频测试 |
| `FatalError` | 致命错误 |

典型单轮对话：

```mermaid
sequenceDiagram
  participant ESP
  participant Cloud
  ESP->>ESP: 本地唤醒词
  ESP->>Cloud: WebSocket connect
  ESP->>Cloud: hello
  Cloud-->>ESP: hello + session_id
  ESP->>Cloud: wake word audio frames
  ESP->>Cloud: listen/detect
  ESP->>Cloud: listen/start mode=auto
  ESP->>Cloud: Opus microphone frames
  Cloud-->>ESP: stt text
  Cloud-->>ESP: llm emotion
  Cloud-->>ESP: tts/start
  Cloud-->>ESP: tts/sentence_start
  Cloud-->>ESP: Opus playback frames
  Cloud-->>ESP: tts/stop
  Cloud-->>ESP: close channel or let ESP return to listening
```

状态变更里的设备侧动作：

| 状态 | 设备动作 |
| --- | --- |
| `Idle` | 显示待机，清聊天，表情 neutral，关闭语音处理，开启唤醒词 |
| `Connecting` | 显示连接中 |
| `Listening` | 显示聆听，发送 `listen/start`，开启语音处理，通常关闭 listening 中的唤醒词 |
| `Speaking` | 显示说话，非 realtime 模式关闭语音处理，重置播放解码器 |
| `WifiConfiguring` | 关闭语音处理和唤醒词 |

## 表情、屏幕和提示

云端主要通过 `llm` 消息控制表情：

```json
{
  "type": "llm",
  "emotion": "happy"
}
```

固件支持的常见表情键：

- `neutral`
- `happy`
- `laughing`
- `funny`
- `sad`
- `angry`
- `crying`
- `loving`
- `embarrassed`
- `surprised`
- `shocked`
- `thinking`
- `winking`
- `cool`
- `relaxed`
- `delicious`
- `kissy`
- `confident`
- `sleepy`
- `silly`
- `confused`

如果表情键不存在，部分显示实现会尝试按 FontAwesome icon 名称显示。

聊天文字：

- `stt` -> `display->SetChatMessage("user", text)`
- `tts/sentence_start` -> `display->SetChatMessage("assistant", text)`
- 系统消息 -> `display->SetChatMessage("system", text)`

提示弹窗：

```json
{
  "type": "alert",
  "status": "提示",
  "message": "连接已断开",
  "emotion": "sad"
}
```

`alert` 会触发：

- 状态文字。
- 聊天/系统提示。
- 表情。
- 震动/提示音。

## MCP 设备工具

ESP 内置 MCP Server。云端通过 `type:"mcp"` 下发 JSON-RPC 2.0 payload，设备解析后执行工具。

基础工具：

| 工具 | 作用 |
| --- | --- |
| `self.get_device_status` | 获取设备状态、音量、电池、网络、屏幕等 |
| `self.audio_speaker.set_volume` | 设置扬声器音量 |
| `self.screen.set_brightness` | 设置屏幕亮度，有背光时可用 |
| `self.screen.set_theme` | 设置主题，LVGL 主题可用 |
| `self.camera.take_photo` | 拍照并可结合 vision 服务解释图片 |

用户专用工具：

| 工具 | 作用 |
| --- | --- |
| `self.get_system_info` | 获取系统信息 |
| `self.reboot` | 重启 |
| `self.upgrade_firmware` | 从指定 URL 升级固件 |
| `self.screen.get_info` | 获取屏幕信息 |
| `self.screen.snapshot` | 截屏并上传 |
| `self.screen.preview_image` | 预览图片 |
| `self.assets.set_download_url` | 设置资源包下载地址 |

还有大量 board-specific MCP 工具，例如：

- 灯光/LED。
- 机器人/底盘/舵机。
- 摄像头翻转/红外。
- 重新配网。

MCP 方法：

| 方法 | 作用 |
| --- | --- |
| `initialize` | 初始化 MCP，会返回协议版本、能力和服务信息 |
| `tools/list` | 分页列出工具 |
| `tools/call` | 调用工具 |
| `notifications*` | 当前设备侧忽略 |

手机端如果要成为完整本地云端，至少要能：

1. 发送 `initialize`。
2. 发送 `tools/list` 收集设备能力。
3. 根据模型工具调用发送 `tools/call`。
4. 把工具结果回填给模型上下文。

## OTA、激活、模型和远端配置

原厂云端还承担这些职责：

### OTA/激活

设备启动联网后会访问 OTA URL，提交系统信息。服务端可能返回：

- `activation`: 激活码、challenge、超时。
- `mqtt`: MQTT 连接参数。
- `websocket`: WebSocket 连接参数。
- `server_time`: 时间戳和时区。
- `firmware`: 版本、固件 URL、是否强制升级。

相关代码：

- `ota.cc::CheckVersion`
- `application.cc::ActivationTask`

本地桥接模式下，固件会跳过云端固件 OTA 检查，但仍可能检查资源包。

### 模型、音色、ASR/TTS

原厂方案里模型、ASR、TTS、音色本质上在云端：

- ESP 不跑大模型。
- ESP 不负责完整 ASR。
- ESP 只做本地唤醒词、录音上传、TTS 音频播放。
- “音色”由云端 TTS 生成什么音频决定，ESP 只播放 Opus。

所以如果我们要完全脱离云端：

- Android App 要承接 ASR。
- Android App 要承接 LLM。
- Android App 要承接 TTS 和音色选择。
- Android App 要把 TTS 转成 ESP 可播放的 Opus 流。
- ESP 侧保留唤醒、录音、播放、显示、工具执行。

## WiFi、蓝牙和配网

源码内置配网方式：

- Hotspot 配网。
- Acoustic 声波配网。
- ESP Blufi BLE 配网。

配置项在 `Kconfig.projbuild` 的 `WiFi Configuration Method`。

当前本地桥接方案更像：

- ESP 和手机在同一局域网/手机热点。
- ESP 通过 UDP broadcast 自动发现手机 App 的 WebSocket 地址。
- ESP 使用 WiFi WebSocket 与手机通信。

蓝牙不是原厂云端主要音频通道。蓝牙可以做配网或额外外设控制，但要达到原厂云端这种双向 Opus 流、控制消息、MCP、TTS 的完整能力，WiFi WebSocket 更直接。

## 安全与身份

设备侧涉及：

- `Device-Id`: MAC。
- `Client-Id`: UUID。
- `Authorization`: token。
- `Protocol-Version`: 协议版本。
- OTA 激活 challenge + HMAC。
- MQTT/UDP 音频 AES-CTR 加密。

本地手机端至少应保留：

- 可配置 token。
- 校验 ESP 来源或局域网访问范围。
- 日志里不要明文输出敏感 token。

## 日志和诊断

固件周期性输出：

- 状态变化：`State: idle -> listening` 等。
- WebSocket/MQTT 连接日志。
- 收到/发送文本日志。
- heap/free memory 相关统计。
- 音频 sample rate mismatch 警告。
- MCP 调用日志。

可用诊断入口：

- USB 串口日志。
- Android App 日志。
- MCP `self.get_device_status`。
- 若开启 `CONFIG_USE_AUDIO_DEBUGGER`，可通过 UDP 发送音频调试数据到主机。

## 当前 Android 本地桥接与原厂能力差距

基于当前 `phoneclaw` 里 `peripheral/esp` 模块可见能力：

| 能力 | 当前状态 | 缺口 |
| --- | --- | --- |
| WebSocket server | 已有 | 需要更严格复刻云端会话生命周期 |
| UDP 自动发现 | 已有 | 需要确认异常重连/热点变更时稳定 |
| `hello` 握手 | 已有 | 需要校验版本、音频参数、token |
| ESP 麦克风 Opus 接收 | 已有 | ASR 端点和静音策略还不够像云端 |
| `stt` 下发 | 已有 | 要过滤唤醒词，不把 `listen/detect` 当输入 |
| TTS 播放到 ESP | 已有 | 需要按帧节流、完整流式、abort 取消、结束关闭 |
| `llm` emotion | 已开始补 | 需要接入模型情绪策略并验证 |
| `alert` | 已开始补 | 需要 UI/连接错误路径使用 |
| `abort` | 目前主要记录 | 必须真正取消模型、ASR、TTS、音频发送 |
| `listen/start/stop/detect` | 目前主要记录 | 必须驱动 ASR 状态机和 no-speech timeout |
| MCP | 目前未完整 | 需要实现 initialize/tools/list/tools/call |
| `system/reboot` | 未作为产品功能 | 可选 |
| `custom` | 未实现 | 可选 |
| MQTT/UDP | 未实现 | 后续可选 |
| Binary protocol v2/v3 | 当前主要 v1 | 后续可增强 timestamp/类型 |
| 休眠收尾 | 不完整 | 需要 TTS 后关闭通道或让设备确实回 Idle |

## 手机端应复刻的云端状态机

推荐把 Android App 侧做成显式状态机，而不是散落在回调里：

| 手机端状态 | 触发 | 动作 |
| --- | --- | --- |
| `Disconnected` | 无 ESP | 等待 WS/UDP 发现 |
| `Connected` | 收到 ESP hello | 回 hello，记录 session/audio params |
| `WakeDetected` | 收到 `listen/detect` | 标记唤醒，不进模型 |
| `Listening` | 收到 `listen/start` | 开启 ASR，接收 Opus |
| `Endpointing` | 静音/最终 ASR | 停止收音，得到最终文本 |
| `Thinking` | 文本有效 | 发送 `stt`，调用模型 |
| `Speaking` | 模型输出/TTS | 发送 `llm`、`tts/start`、`sentence_start`、Opus |
| `ClosingTurn` | TTS 完成/超时/异常 | 发送 `tts/stop`，关闭通道或回可听状态 |
| `Aborting` | 收到 `abort` | 取消所有当前任务，清空音频队列 |

建议策略：

1. 单轮优先：TTS 结束后主动关闭 WebSocket，让 ESP 回 `Idle`，先恢复稳定。
2. 再做连续对话：只有在 AEC 和 barge-in 稳定后，让 `tts/stop` 后进入下一轮 `Listening`。
3. 对 `listen/detect` 和纯唤醒词 ASR 文本做硬过滤。
4. 为 no-speech 设置超时，例如唤醒后 5 秒没检测到有效语音则关闭本轮。
5. 为 speech-end 设置超时，例如检测到语音后 800-1500ms 静音则提交。
6. 收到 `abort` 要取消模型请求、TTS 生成、Opus 推送 coroutine。

## 下一步改造优先级

### P0：先恢复稳定

- `listen/detect` 不进模型。
- `listen/start` 真正启动 ASR 状态。
- no-speech timeout。
- speech-end timeout。
- `abort` 真正取消 TTS/模型/发送。
- TTS 播放完成后 `tts/stop` + 关闭 WebSocket，让 ESP 回 `Idle`。

### P1：补云端控制面

- 动态 `llm emotion`。
- 错误 `alert`。
- 连接状态 UI。
- 日志里记录完整 turn id、session id、ASR/TTS 状态。

### P2：补 MCP

- `initialize`。
- `tools/list`。
- `tools/call`。
- 把设备工具结果给模型使用。

### P3：优化体验

- 流式模型 + 流式 TTS + 流式 Opus。
- 音频推送节流。
- 尝试 binary protocol v2/v3。
- 连续对话/realtime/AEC。
- 更完整的表情和屏幕指令。

## 对当前问题的直接判断

你提到的这些现象可以对应到云端能力缺口：

- “语音只读一句就结束”：手机端 TTS 分句/流式收尾不完整，可能过早 `tts/stop` 或只推了首段音频。
- “录音标识有，但识别不到说话”：`listen/start`、ASR 会话、Tingwu/麦克风桥接状态没有和 ESP turn 生命周期绑定紧。
- “以前有表情、休眠、多久没听到声音就停”：原厂云端做了控制面和端点判断；ESP 只接收结果并按状态机执行。
- “模型回复后 ESP 重启/噪音”：常见是播放音频参数不匹配、Opus 帧损坏、推流节奏/队列过载、或在错误状态推 binary。
- “本地不如云端丝滑”：当前手机端只覆盖了音频播放链路的一部分，还没有完整复刻云端 turn lifecycle。

## 需要坚持的边界

后续实现时建议明确分工：

- ESP 固件：尽量少改，保持原厂协议兼容；只加本地桥接发现、唤醒词、必要的稳定性补丁。
- Android App：扮演云端，负责 ASR/LLM/TTS/端点判断/协议控制/MCP 编排。
- 不要让 ESP 直接跑模型或完整 ASR；ESP 的定位是唤醒、采音、播放、显示和设备工具。

这样做的好处是：我们不是发明一套新协议，而是让手机端尽量变成“原厂云端的本地替身”，ESP 侧继续走它已经验证过的状态机。
