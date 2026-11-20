# ESP Mobile Bridge 云端 WebSocket 对齐方案

## 结论

可以，而且应该这么做：手机 App 在局域网里扮演“小智云端 WebSocket 服务端”，ESP 固件尽量不做私有改动，只按原小智云端协议接入。这样能最大程度减少“不兼容”：ESP 看到的握手、状态消息、Opus 音频参数、播放时序都和云端一致。

但要注意，兼容不只等于 JSON 指令一致，还包括音频二进制格式一致。ESP 期待的是裸 Opus packet，不是 MP3、PCM、Ogg、WebM，也不是带 Android 容器头的数据。

## 代码依据

- ESP WebSocket 协议：`xiaozhi-esp32/main/protocols/websocket_protocol.cc`
- ESP 通用协议消息：`xiaozhi-esp32/main/protocols/protocol.cc`
- ESP 收到云端消息后的业务逻辑：`xiaozhi-esp32/main/application.cc`
- ESP 音频解码/播放：`xiaozhi-esp32/main/audio/audio_service.cc`
- 官方源码协议文档：`xiaozhi-esp32/docs/websocket_zh.md`
- 当前手机端实现：`phoneclaw/peripheral/src/main/kotlin/ai/openclaw/android/peripheral/esp/`

## 连接和握手

ESP 是 WebSocket 客户端，手机 App 是 WebSocket 服务端。

ESP 连接时会带这些 HTTP Header：

| Header | 含义 |
| --- | --- |
| `Authorization` | 可选 token |
| `Protocol-Version` | 二进制音频协议版本，当前默认 `1` |
| `Device-Id` | ESP MAC 地址 |
| `Client-Id` | ESP 本地 UUID |

ESP 连接成功后先发：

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

手机端应回复云端式 hello：

```json
{
  "type": "hello",
  "version": 1,
  "transport": "websocket",
  "session_id": "esp-mobile-bridge-1710000000000",
  "audio_params": {
    "format": "opus",
    "sample_rate": 24000,
    "channels": 1,
    "frame_duration": 20
  }
}
```

这里有两个方向的音频参数：

| 方向 | 参数 | 用途 |
| --- | --- | --- |
| ESP -> 手机 | `16000Hz / mono / 60ms / Opus` | ESP 麦克风上传给手机做 ASR |
| 手机 -> ESP | `24000Hz / mono / 20ms / Opus` | 手机 TTS 下发给 ESP 播放 |

当前 `esp-vocat` 的音频输出采样率是 `24000Hz`。手机端播放侧固定使用 `24000Hz / 20ms`：采样率对齐 ESP 输出链路，帧时长对齐 Android `MediaCodec` Opus 编码器实际输出的 20ms packet，避免把 20ms 音频按 60ms 节奏慢速播放。

## ESP 发给手机的消息

| 类型 | 示例 | 手机端动作 |
| --- | --- | --- |
| `hello` | 见上文 | 回复服务端 hello，建立 session |
| `listen/detect` | `{"type":"listen","state":"detect","text":"小土豆"}` | 记录唤醒词，仅作为唤醒事件，不作为用户输入 |
| `listen/start` | `{"type":"listen","state":"start","mode":"manual"}` | 开始收集 ESP 二进制麦克风 Opus 帧 |
| `listen/stop` | `{"type":"listen","state":"stop"}` | 停止 ASR 输入，提交 final transcript |
| `abort` | `{"type":"abort","reason":"wake_word_detected"}` | 取消当前 TTS/模型输出，停止继续发音频 |
| `mcp` | `{"type":"mcp","payload":{...}}` | JSON-RPC 2.0，处理设备工具发现/调用返回 |

ESP -> 手机的二进制帧在协议版本 1 下就是裸 Opus packet。手机端收到后要按 `16000Hz / 60ms / mono` 解码成 PCM，再给 App 内 ASR。

## 手机发给 ESP 的消息

| 类型 | 示例 | ESP 端行为 |
| --- | --- | --- |
| `hello` | 见上文 | 保存 `session_id`、`server_sample_rate`、`server_frame_duration` |
| `stt` | `{"type":"stt","text":"几点了"}` | 在屏幕显示用户文本 |
| `llm` | `{"type":"llm","emotion":"neutral"}` | 设置表情 |
| `tts/start` | `{"type":"tts","state":"start"}` | 进入 `Speaking` 状态，只有此后音频帧才会进入播放队列 |
| `tts/sentence_start` | `{"type":"tts","state":"sentence_start","text":"现在是下午两点。"}` | 在屏幕显示助手文本 |
| `binary audio` | 裸 Opus packet | 解码并从 ESP 扬声器播放 |
| `tts/stop` | `{"type":"tts","state":"stop"}` | 本轮播报结束，回到 Idle 或 Listening |
| `mcp` | `{"type":"mcp","payload":{...}}` | 设备侧 MCP JSON-RPC |
| `system/reboot` | `{"type":"system","command":"reboot"}` | 重启设备，平时不要发 |
| `alert` | `{"type":"alert","status":"...","message":"...","emotion":"..."}` | 弹提示并播放震动提示音 |

## 推荐的一轮对话时序

```text
ESP    -> Phone  hello
Phone  -> ESP    hello(session_id, playback audio_params=24000/20)

ESP    -> Phone  listen detect text="小土豆"
ESP    -> Phone  listen start mode="manual"
ESP    -> Phone  binary Opus mic frames...
ESP    -> Phone  listen stop

Phone  -> ESP    stt text="几点了"
Phone  -> ESP    llm emotion="neutral"
Phone  -> ESP    tts start
Phone  -> ESP    tts sentence_start text="现在是下午两点。"
Phone  -> ESP    binary Opus TTS frames, 24000Hz mono 20ms, paced every 20ms
Phone  -> ESP    tts sentence_start text="今天是星期一。"
Phone  -> ESP    binary Opus TTS frames, 24000Hz mono 20ms, paced every 20ms
Phone  -> ESP    tts stop
```

关键点：`tts start` 必须在二进制音频之前。流式长回复也只应在整段回复开始时发一次 `tts start`，每个句子更新一次 `sentence_start` 并发送对应音频，整段回复全部结束后再发一次 `tts stop`。不要每个句子都发 `tts stop`，否则 ESP 可能回到 Listening 并打断后续句子。

## 二进制音频格式

当前默认协议版本是 `1`：

- WebSocket text frame：JSON 控制消息
- WebSocket binary frame：裸 Opus packet
- 不带长度头，不带 Ogg/WebM 容器，不带 JSON 包裹

ESP 还支持协议版本 `2` 和 `3` 的二进制头，但当前手机端先按版本 `1` 实现最稳。若后续开启 server AEC，再考虑版本 `2` 的 timestamp。

手机 -> ESP 播放音频建议：

| 参数 | 值 |
| --- | --- |
| codec | Opus |
| container | 无，裸 packet |
| sample rate | `24000Hz` |
| channels | `1` |
| frame duration | `20ms` |
| pacing | `tts/start` 后等待约 `120ms`，再每 `20ms` 发送一帧，不要一次性爆发发送 |

## 当前手机端差异

已经发现或需要收敛的点：

1. 播放侧参数需要和 ESP 固件输出链路、Android Opus 编码输出一致。手机端拆分“ESP 输入参数”和“ESP 播放参数”，当前播放侧固定 `24000Hz / 20ms`，对齐 `esp-vocat` 的扬声器输出采样率和 `MediaCodec` 实际 Opus packet 时长。
2. 当前发送顺序需要调整成 `tts start -> sentence_start -> audio frames -> tts stop`，不要先发 `sentence_start` 再 `start`。
3. TTS 编码要保证输出是裸 Opus packet。Android `MediaCodec` 理论可用，但为了完全对齐云端，建议抽象出 `OpusPacketEncoder`，优先使用可控的 libopus/Concentus 实现，显式设置与固件输出一致的 `sampleRate / mono / 20ms`。
4. 如果 ESP 发 `abort`，手机端必须取消当前模型/TTS任务，并停止继续发送二进制音频。
5. `listen/detect` 的 `text` 是唤醒词，不能进入用户消息和模型输入；用户真正的问题来自后续音频 ASR final transcript。
6. 手机端日志需要按 session 记录完整 WS 收发顺序：JSON type、audio frame count、sample rate、frame duration、首尾帧大小、断开 code/reason。

## 建议改造顺序

1. 建一个 `XiaozhiCloudWsProtocol` 层，把 JSON 消息和二进制音频时序封装起来，ESP Bridge 只调用它。
2. 手机端 hello 回复固件播放参数：`24000Hz / mono / 20ms`。
3. 调整 TTS 下发顺序为云端顺序。
4. 给 TTS 音频编码增加可验证的 `OpusPacketEncoder`，确保输出裸 Opus packet。
5. 在 App 看板展示 ESP WS 的协议状态：session、input 参数、playback 参数、最近 JSON、音频帧数量、断开原因。
6. 串口和 App 日志一起看，确认 ESP 是否还有 panic/backtrace；如果没有 panic，只是 WS 断开，就继续从协议状态机排查。
