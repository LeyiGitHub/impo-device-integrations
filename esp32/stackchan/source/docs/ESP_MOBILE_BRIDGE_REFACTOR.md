# ESP Mobile Bridge 云端协议封装改造说明

## 改造目标

这次改造把手机端对 ESP 的 WebSocket 下发逻辑收敛到一个“云端协议层”，让 App 像小智云端一样服务 ESP，而不是在不同业务模块里零散发送 JSON 和音频帧。

主要解决三类不稳定：

1. 播放音频参数混用：ESP 麦克风上传是 `16000Hz/60ms`，但 `esp-vocat` 的扬声器输出链路是 `24000Hz`。手机下发给 ESP 播放必须和当前固件输出链路一致，并且要和 Android `MediaCodec` 实际输出的 Opus packet 时长一致，因此固定为 `24000Hz/20ms`。
2. TTS 控制消息和二进制音频分散发送，容易出现顺序漂移。
3. 多句流式回复/并发播报时，两个回复可能交错往同一个 ESP WebSocket 发帧，导致断续、丢帧或 ESP 播放状态异常。

## 新增协议层

手机端新增：

```text
phoneclaw/peripheral/src/main/kotlin/ai/openclaw/android/peripheral/esp/EspCloudWebSocketProtocol.kt
```

职责：

- 构造云端式 `hello` 回复。
- 统一记录 ESP 输入音频参数和手机播放音频参数。
- 封装 `stt` 文本下发。
- 封装助手播报时序：`llm -> tts/start -> tts/sentence_start -> audio frames -> tts/stop`。
- 用 `Mutex` 串行化播报，防止两个 TTS 序列交错发送。
- 低噪声记录播放日志：开始、关键帧进度、结束。

## 对齐的小智云端时序

推荐的一轮对话现在是：

```text
ESP    -> Phone  hello
Phone  -> ESP    hello(session_id, playback audio_params=24000Hz/20ms)

ESP    -> Phone  listen/detect text="小土豆"
ESP    -> Phone  listen/start mode="manual"
ESP    -> Phone  binary Opus mic frames...
ESP    -> Phone  listen/stop

Phone  -> ESP    stt text="几点了"
Phone  -> ESP    llm emotion="neutral"
Phone  -> ESP    tts start
Phone  -> ESP    tts sentence_start text="现在是下午两点。"
Phone  -> ESP    binary Opus TTS frames, 24000Hz mono 20ms, paced every 20ms
Phone  -> ESP    tts sentence_start text="今天是星期一。"
Phone  -> ESP    binary Opus TTS frames, 24000Hz mono 20ms, paced every 20ms
Phone  -> ESP    tts stop
```

关键点：二进制音频帧只在 `tts/start` 之后发。ESP 固件里只有设备处于 `Speaking` 状态时，收到的二进制音频才会进入播放队列。长回复的多个句子共用一个 `tts/start ... tts/stop` 会话，中间只追加 `sentence_start` 和音频帧，避免 ESP 在第一句后回到 Listening。

## 改动文件

Android 端：

```text
phoneclaw/peripheral/src/main/kotlin/ai/openclaw/android/peripheral/esp/EspCloudWebSocketProtocol.kt
phoneclaw/peripheral/src/main/kotlin/ai/openclaw/android/peripheral/esp/EspMobileBridgeServer.kt
phoneclaw/peripheral/src/main/kotlin/ai/openclaw/android/peripheral/esp/EspMobileBridgeSpeechOutput.kt
phoneclaw/feature/feature-chat/src/main/kotlin/ai/openclaw/android/feature/chat/delegate/VoiceDelegate.kt
phoneclaw/peripheral/src/test/kotlin/ai/openclaw/android/peripheral/esp/EspCloudWebSocketProtocolTest.kt
```

已有的自动发现、看板字段、TTS 重试等文件保持继续使用。

## 模块关系

```mermaid
flowchart LR
  ESP["ESP 固件 WebSocket Client"]
  Server["EspMobileBridgeServer"]
  Protocol["EspCloudWebSocketProtocol"]
  Speech["EspMobileBridgeSpeechOutput"]
  Voice["VoiceDelegate"]
  TTS["EdgeTTS + Opus encode"]

  ESP <--> Server
  Server --> Protocol
  Speech --> Server
  Voice --> Server
  Speech --> TTS
  Protocol --> Server
```

`EspMobileBridgeServer` 现在只负责连接、WebSocket 传输、UDP 自动发现和状态更新；云端协议细节放到 `EspCloudWebSocketProtocol`。

## 已验证

新增/更新单测覆盖：

- 服务端 hello 返回 `24000Hz/20ms` 播放参数，同时保留 ESP 输入参数。
- 助手播报按云端顺序发送。
- 流式多句播报只打开一个 TTS 会话，整段回复结束时才发送 `tts/stop`。
- 音频帧在 `tts/start` 后等待 120ms，再按 `frameDurationMs` 节奏发送。
- 两个并发播报不会交错。
- 用户 ASR 文本通过协议层发 `stt`。

运行命令：

```bash
JAVA_HOME="/Applications/Android Studio.app/Contents/jbr/Contents/Home" ./gradlew :peripheral:testDebugUnitTest --tests 'ai.openclaw.android.peripheral.esp.EspCloudWebSocketProtocolTest'
```

## 后续仍需观察

这次改造先解决协议时序和并发问题。若 ESP 仍然播报断续，下一步重点看音频编码本身：

- 当前 TTS 仍使用 Android `MediaCodec` 生成裸 Opus packet。
- 如果 ESP 仍偶发重启或播放异常，建议继续抽象 `OpusPacketEncoder`，换成更可控的 libopus/Concentus 编码器，显式生成和固件输出采样率一致的 `24000Hz / mono / 20ms` 裸 Opus packet。
- 复现时看 App 日志中的 `ESP cloud speech audio frame x/y`，以及 ESP 串口是否有 decoder error 或 panic backtrace。
