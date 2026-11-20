# ESP / PhoneClaw 语音打断链路说明

本文记录当前 ESP 设备与 PhoneClaw App 协作完成“播放期间打断”的整体流程，覆盖设备侧本地命令词、App 侧播放期兜底 ASR、主人声纹判断、打断词兜底，以及关键代码位置。

记录时间：2026-05-30

## 目标行为

播放期间用户说话时，系统按下面顺序处理：

1. ESP 设备侧本地命令词先尝试识别。
2. 命中设备侧命令词时，设备立即停止播放，并把事件同步给 App。
3. 未命中设备侧命令词时，播放期上行音频继续通过 WS 发到 App。
4. App 播放期兜底 ASR 产出文本和声纹信息。
5. 如果是当前 ESP 注册的主人声纹，App 不要求命中“停下/闭嘴”等词，直接停播、停生成，并把这句 ASR 文本作为用户输入继续对话。
6. 如果没有可用声纹分数，再走 App 打断词兜底。

## 总体流程

```mermaid
flowchart TD
    A[ESP 正在播放 TTS] --> B[ESP 设备端本地命令词监听]
    B --> C{命中设备侧打断词?}
    C -- 是 --> D[ESP 本地触发 wake/abort 回调]
    D --> E[Application AbortSpeaking / 状态切 idle 或 listening]
    E --> F[通过 WS / shadow / listen 事件同步 App]

    C -- 否 --> G[ESP 麦克风 Opus 音频持续上行到 App]
    G --> H[PhoneClaw 播放期 barge-in monitor]
    H --> I[Aliyun ADB 实时 ASR + speaker_identified]
    I --> J{ASR final?}
    J -- 否 --> H
    J -- 是 --> K{主人声纹命中?}
    K -- 是 --> L[App 停播、停生成、取消播放期监听]
    L --> M[ASR 文本作为用户输入 sendMessage]
    K -- 否 --> N{没有可用声纹分数?}
    N -- 是 --> O{命中 App 打断词?}
    O -- 是 --> P[App 停播、停生成，并恢复 ESP 收音]
    O -- 否 --> Q[忽略这段播放期 ASR]
    N -- 否 --> Q
```

## ESP 设备侧

### 本地命令词

关键文件：

- 固件仓库：`main/audio/wake_words/custom_wake_word.cc`
- 固件仓库：`main/audio/audio_service.cc`
- 固件仓库：`main/application.cc`

`CustomWakeWord` 里维护两类命令：

- 主唤醒词：运行时配置，例如 `xiao zhu` / `小蛛`。
- 播放期本地打断词：固定追加到命令表里。

当前设备侧本地打断词在 `custom_wake_word.cc` 中：

```cpp
{"bie shuo le", "别说了"}
{"bu yao shuo le", "不要说了"}
{"bie nian le", "别念了"}
{"ting zhi", "停止"}
{"ting xia", "停下"}
{"ting yi xia", "停一下"}
```

这些命令的 action 是 `abort`。`CustomWakeWord::Detect()` 检测到 action 为 `wake` 或 `abort` 时，会设置 `last_detected_wake_word_`，停止当前 wake word running 状态，并触发 `wake_word_detected_callback_`。

关键日志：

```text
CustomWakeWord: Custom wake word detected: command_id=..., string=..., prob=...
Application: Wake word detected: ...
Application: Abort speaking
```

### 音频模式切换

`AudioService` 用两个开关描述当前音频处理状态：

- `EnableWakeWordDetection(true/false)`：启动或停止本地唤醒词 / 命令词识别。
- `EnableVoiceProcessing(true/false)`：启动或停止语音处理，上行 Opus 音频给协议层。

对应状态会通过 device shadow 上报：

- `wake_word_running`
- `audio_processor_running`
- `state.device`
- `state.listening_mode`

调试时重点看这些组合：

```text
idle + wake_word_running=true + audio_processor_running=false
```

这是理想的空闲待唤醒状态。

```text
idle + wake_word_running=false + audio_processor_running=true
```

这是可疑状态，通常出现在收音刚结束的收尾窗口。如果长期停在这个状态，设备可能看起来在线但唤醒词不工作。

### App 控制命令

`main/application.cc` 处理 App 通过 WS 下发的 control 命令：

- `start_listening`：让设备进入主动收音。
- `stop_listening`：停止主动收音。
- `refresh_wake_word`：空闲态下刷新唤醒词链路。

`refresh_wake_word` 当前逻辑：

```cpp
audio_service_.EnableVoiceProcessing(false);
audio_service_.EnableWakeWordDetection(false);
audio_service_.EnableWakeWordDetection(true);
PublishDeviceStateSnapshot("wake_word_refreshed");
```

它用于从 `idle + wake_word_running=false + audio_processor_running=true` 这类异常收尾状态恢复到待唤醒。

## PhoneClaw App 侧

PhoneClaw 相关路径以下均相对于 App 仓库：

```text
/Users/wyg/StudioProjects/phoneclaw
```

### WS 音频入口

关键文件：

- `peripheral/src/main/kotlin/ai/openclaw/android/peripheral/esp/EspMobileBridgeServer.kt`
- `feature/feature-chat/src/main/kotlin/ai/openclaw/android/feature/chat/delegate/VoiceDelegate.kt`

ESP 通过 WS binary frame 上行 Opus 音频。App 侧桥接服务收到后进入 ESP 麦克风 provider，解码成 PCM，再交给 ASR。

关键日志：

```text
ESP Mobile Bridge audio frame <= index=... bytes=...
ESP Mobile Bridge microphone opus frame index=...
ESP Mobile Bridge microphone PCM frame index=... peak=...
ESP Mobile Bridge ASR send frame index=...
```

### 播放期兜底 ASR

关键入口：

- `VoiceDelegate.startEspPlaybackBargeInMonitor(...)`
- `ChatViewModel` 中 TTS 播放开始处会调用 `voiceDelegate.startEspPlaybackBargeInMonitor("tts_started")`

播放期监听启动后，App 使用 ESP 上行音频喂给实时 ASR。当前主要依赖 Aliyun ADB 链路，因为它能返回 `speaker_identified`。

关键日志：

```text
[APP_AUDIO_STAGE:TTS_BARGE_MONITOR_START]
[APP_AUDIO_STAGE:TTS_BARGE_PCM_COLLECT]
[APP_AUDIO_STAGE:TTS_BARGE_STT_SEND_PCM]
[APP_AUDIO_STAGE:TTS_BARGE_ASR_TRANSCRIPT] final=... speaker=... score=... voiceprintId=... text=...
```

### ASR 声纹结果来源

关键文件：

- `tools/src/main/kotlin/ai/openclaw/android/tools/impl/conversation/AliyunAdbRealtimeSttClient.kt`

Aliyun ADB 事件主要有：

- `partial`：中间文本。
- `sentence_end`：一句话结束，给出 final 文本。
- `speaker_identified`：声纹识别结果，给出 `speaker` / `confidence`。

`AliyunAdbRealtimeSttClient` 会把 `speaker_identified.confidence` 映射为：

```kotlin
StreamingTranscriptResult.voiceprintScore
```

并把 `speaker` 映射为：

```kotlin
StreamingTranscriptResult.voiceprintId
```

如果 `sentence_end` 已到但 `speaker_identified` 没有到，或音频太短、质量差、服务端没有返回声纹分数，则 `voiceprintScore` 可能为 `null`。

## App 主人声纹打断

关键文件：

- `feature/feature-chat/src/main/kotlin/ai/openclaw/android/feature/chat/ChatViewModel.kt`
- `feature/feature-chat/src/main/kotlin/ai/openclaw/android/feature/chat/delegate/VoiceDelegate.kt`

回调注册位置：

```kotlin
voiceDelegate.init(
    espBargeInStopPhraseCallback = { text, source ->
        handleEspBargeInStopPhraseIfNeeded(text, source)
    },
    espBargeInOwnerVoiceCallback = { text, voiceprintScore, voiceprintId, source ->
        handleEspBargeInOwnerVoiceIfNeeded(text, voiceprintScore, voiceprintId, source)
    },
)
```

播放期 ASR final 后，`VoiceDelegate.startEspPlaybackBargeInMonitor()` 会先调用：

```kotlin
espBargeInOwnerVoiceCallback(text, result.voiceprintScore, result.voiceprintId, "tts_barge_in_asr")
```

`ChatViewModel.handleEspBargeInOwnerVoiceIfNeeded()` 内部调用：

```kotlin
evaluateOwnerVoiceprint(voiceprintScore, trimmed)
```

它会检查：

- 当前设备类型是否是 ESP。
- ESP 是否已有声纹样本。
- 是否命中最近 TTS 回声过滤。
- `voiceprintScore` 是否达到动态阈值。

命中后执行：

1. `ttsDelegate.stopSpeaking()`
2. `stopGeneration()`
3. `voiceDelegate.stopEspPlaybackBargeInMonitor("owner_voice_hit")`
4. `sendMessage(textOverride = trimmed, voiceprintScoreOverride = ..., useVoiceprintOverride = true)`

这意味着主人在播放期间说的任意一句话，只要声纹命中，就会直接成为下一轮用户输入，不需要包含“停下/闭嘴”等词。

关键日志：

```text
[APP_AUDIO_STAGE:ESP_BARGE_OWNER_VOICE_CHECK] matched=... reason=... score=... threshold=... text=...
[APP_AUDIO_STAGE:ESP_BARGE_OWNER_VOICE_HIT] score=... text=...
[APP_AUDIO_STAGE:TTS_BARGE_HANDLED] ownerVoice=true phraseFallback=false text=...
```

## App 打断词兜底

如果主人声纹没有命中，并且当前结果被认为没有可用声纹信号，才会尝试 App 打断词兜底。

关键文件：

- `ChatViewModel.handleEspBargeInStopPhraseIfNeeded(...)`
- `ChatViewModel.isEspBargeInStopPhrase(...)`
- `VoiceDelegate.startEspPlaybackBargeInMonitor(...)`

App 侧打断词包括：

```text
停下
停一下
停止
别说了
不要说了
别念了
闭嘴
你别烦了
```

强匹配短语包括：

```text
闭嘴
你闭嘴
你给我闭嘴
别烦了
你别烦了
别烦我
你别烦我
不要烦我
```

命中后执行：

1. `ttsDelegate.stopSpeaking()`
2. `stopGeneration()`
3. `voiceDelegate.resumeEspVoiceInputAfterBargeIn(source)`
4. 清理 UI 输入状态

关键日志：

```text
[APP_AUDIO_STAGE:APP_STOP_PHRASE_HIT] source=... text=...
[APP_AUDIO_STAGE:TTS_BARGE_HANDLED] ownerVoice=false phraseFallback=true text=...
```

## 当前需要注意的判断细节

`VoiceDelegate.startEspPlaybackBargeInMonitor()` 当前用于决定是否允许“打断词兜底”的条件是：

```kotlin
val hasVoiceprintSignal = result.voiceprintScore != null ||
    !result.voiceprintId.isNullOrBlank()

val canUsePhraseFallback = engine != STTEngineType.ALIYUN_ADB ||
    (result.isFinal && !hasVoiceprintSignal)
```

这里有一个容易误判的点：

- `voiceprintScore != null` 才代表真的拿到了可用声纹分数。
- 但某些情况下，Aliyun ADB client 即使没有拿到分数，也可能把配置的 `voiceprintName` 填进 `voiceprintId`。
- 因此可能出现 `score=null voiceprintId=owner_xxx`。
- 这种情况下业务语义上是“没有可用声纹分数”，但当前 `hasVoiceprintSignal` 会被判断为 true，从而不走打断词兜底。

如果后续发现“闭嘴”“你别烦了”等词在播放期没有触发 App 兜底，需要优先检查这段判断。更稳妥的判断通常应以 `voiceprintScore != null` 为主。

## 调试日志速查

### 设备本地首拦命中

```text
CustomWakeWord: Custom wake word detected: command_id=..., string= ting xia, prob=...
Application: Wake word detected: 停下
Application: Abort speaking
```

### ESP 音频上行到 App

```text
ESP Mobile Bridge audio frame <= index=... bytes=...
ESP Mobile Bridge microphone PCM frame index=... peak=...
ESP Mobile Bridge ASR send frame index=...
```

### App 播放期兜底 ASR

```text
[APP_AUDIO_STAGE:TTS_BARGE_MONITOR_START]
[APP_AUDIO_STAGE:TTS_BARGE_ASR_TRANSCRIPT] final=true speaker=... score=... voiceprintId=... text=...
```

### 主人声纹命中

```text
[APP_AUDIO_STAGE:ESP_BARGE_OWNER_VOICE_CHECK] matched=true reason=matched ...
[APP_AUDIO_STAGE:ESP_BARGE_OWNER_VOICE_HIT] ...
[APP_AUDIO_STAGE:TTS_BARGE_HANDLED] ownerVoice=true phraseFallback=false ...
```

### 打断词兜底命中

```text
[APP_AUDIO_STAGE:APP_STOP_PHRASE_HIT] source=tts_barge_in_asr text=...
[APP_AUDIO_STAGE:TTS_BARGE_HANDLED] ownerVoice=false phraseFallback=true ...
```

### 可疑状态机状态

```text
state.device=idle
state.wake_word_running=false
state.audio_processor_running=true
```

如果该状态只是短暂出现，通常是收音停止后的切换窗口。如果长期保持，设备可能在线但无法可靠响应唤醒词，可通过 `refresh_wake_word` 恢复。

## 排查顺序建议

1. 先看 ESP 串口有没有 `Custom wake word detected`。
   - 有：说明设备侧本地识别命中，继续看 App 是否收到 `wake_word_detected` / `listen state=start`。
   - 无：检查唤醒词配置、阈值、音频输入、设备端 AEC/麦克风链路。

2. 看 App 是否收到 ESP 上行音频。
   - 关注 `audio frame <=`、`PCM frame`、`ASR send frame`。

3. 看播放期 ASR 是否有 final 文本。
   - 关注 `TTS_BARGE_ASR_TRANSCRIPT final=true`。

4. 看声纹判断结果。
   - `matched=true`：应直接停播并把文本作为用户输入。
   - `missing_score`：没有可用声纹分数，理论上应允许打断词兜底。
   - `below_threshold`：有声纹分数但未达主人阈值，当前不会走打断词兜底。
   - `echo_replay`：被判定为 TTS 回声，不应触发主人打断。

5. 看 App 打断词是否命中。
   - 关注 `APP_STOP_PHRASE_HIT`。
   - 若没有命中，检查文本归一化后是否包含配置短语。

