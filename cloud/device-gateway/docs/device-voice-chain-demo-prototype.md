# Voice Chain Lab 页面原型

## 1. 定位

`/debug/device/` 是一张面向现场演示的真实语音全链路页面，不是静态大屏，也不应成为第二套 Agent Gateway 模拟器。

页面采用“单会话、双层视图”：

- 演示层只保留启动设备、连续对话、播放打断、设备控制和声纹录入等高频动作。
- 白盒层承接 Agent 原调试页的身份证据、群聊状态、模型请求、协议事件和原始数据。
- 两层必须关联同一个 Device Gateway Session、Agent Run、Turn 和 Delivery。

## 2. 演示主链

```text
设备麦克风
  -> PCM16 / 16 kHz / mono
  -> AIUI WebSocket
  -> Device Gateway
  -> Agent StreamAudio
  -> Speech Identity / ASR / Voiceprint Gate
  -> Agent Runtime
  -> LLM / Tools
  -> Speech Synthesis
  -> Gateway TTS URL
  -> 虚拟扬声器

虚拟扬声器
  -> Playback / MCP / Interrupt ACK
  -> Device Gateway
  -> Agent Runtime
```

链路节点统一使用五种状态：`waiting`、`active`、`ready`、`disabled`、`error`。耗时、分数、缓冲深度等数值只能显示真实采集值；没有证据时显示 `—`。

## 3. 页面层级

### 3.1 顶栏

- 产品标识：Voice Chain Lab。
- Gateway / Agent 服务状态。
- 浏览器声音解锁。
- 诊断入口。

### 3.2 操作舞台

- 一句话解释真实链路。
- 展示 `16 kHz PCM`、`Full duplex`、设备 MCP 能力数。
- 启动或关闭虚拟设备。
- 打开 Agent 原始白盒作为兼容入口。
- 虚拟设备形象随在线、聆听、思考、播放和打断状态变化。

### 3.3 本轮链路

七段节点：

1. 设备收音
2. Device Gateway
3. Speech Identity
4. Agent Runtime
5. LLM / Tools
6. Speech Synthesis
7. 设备播放

下方单独显示 Playback、MCP 和 Interrupt 回执方向，避免把全双工链路误画成单向流水线。

### 3.4 全链路对话

- 顶部固定展示当前转写、身份判定和 Agent Run。
- 对话按 Turn 组织，而不是把全部底层事件混成普通聊天气泡。
- 输入显示身份准入证据；输出区分 Quick、Main、Tool 和 Status。
- TTS 显示加载、播放、完成、停止和失败。
- 空状态提供连续问答、主人声纹、播放打断、MCP 控制四个演示脚本。

### 3.5 虚拟设备

- Device ID、Session、Agent ID、MCP Catalog、Playback。
- 当前 Agent TTS 音色目录、Session 级音色切换、扬声器音量、屏幕表情、停止播放。
- 音色切换只影响后续新 Turn；断开设备后恢复 consumer-service 配置或 Agent 默认值。
- Agent 下发的 MCP 调用与页面手动控制共用同一份设备状态。

### 3.6 身份与声纹

- 未注册时允许 ASR-only 演示。
- 主人名称与判定阈值，范围 `0.35–0.95`。
- 明示授权后录制 5 秒。
- 录音由 Agent 通过 `voiceprint_enroll_capture` MCP 请求设备采集。
- 支持注册、查询、解绑和重新录入。
- 浏览器不持有 provider voiceprint ID，诊断事件必须脱敏音频内容。

### 3.7 Agent 白盒

诊断抽屉包含：

- 事件流：AIUI、Agent Runtime、MCP、TTS、播放和打断。
- 身份声纹：转写、准入方式、质量、分数、阈值和档案状态。
- 群聊：OFF / PRE_OPEN / OPEN、判定门槛、模型判定、候选转写和 Cue。
- 模型请求：Quick / Main lanes、attempt、Route Key、messages、tools 和原始请求。
- 协议状态：Transport、Audio、MCP、TTS。
- 原始数据：Bootstrap、Runtime、Device、Voice Profile 和有限事件窗口。

## 4. Agent 原页面能力映射

| Agent 原能力 | 新页面位置 | 当前数据来源 |
| --- | --- | --- |
| 创建/关闭会话、启用声音 | 顶栏与主按钮 | Device Gateway Session |
| Device / Session / Agent ID | 虚拟设备与原始数据 | Gateway Bootstrap / Runtime |
| 麦克风开始/停止 | 全链路对话主控 | AIUI WebSocket |
| ASR 转写与身份门控 | 对话证据条、身份诊断 | Agent Runtime debug event |
| 声纹名称、阈值、注册 | 身份与声纹卡片 | Gateway dev-only BFF |
| TTS 播放、打断、回执 | 虚拟设备与事件流 | Gateway TTS / Playback |
| Quick / Main 输出 lane | 对话与模型请求 | Agent Runtime debug event |
| Tool Request / Action State | 对话与模型请求 | Agent Runtime debug event |
| 群聊只读状态 | 群聊诊断 | Gateway Session 的参与者候选与 Agent Cue；完整 Agent 判定记录仍待同会话只读适配层 |
| 模型请求完整快照 | 模型请求诊断 | 待 Agent 按 Run 查询接口 |
| TTS 音色目录与切换 | 虚拟设备设置 | Agent `ListTtsVoices` + Gateway Session Turn 属性覆盖 |
| SSE cursor 重放 | 事件诊断 | 后续有界服务端事件环 |

## 5. 演示脚本

### 连续多轮

1. 启动虚拟设备。
2. 开启连续对话。
3. 连续说两句，验证每句 `utterance_committed` 自动切 Turn，麦克风不退出。

### 主人声纹

1. 确认授权并录入 5 秒主人声纹。
2. 主人说话，观察分数、阈值和准入理由。
3. 非主人说话，观察拒绝或群聊 observation，不伪造普通 Agent Turn。

### 播放打断

1. 让 Agent 返回较长回复。
2. 播放期间说“停一下”。
3. 验证旧播放停止、generation 更新、新 Turn 建立及取消回执。

### MCP 控制

1. 让 Agent 调节音量或切换表情。
2. 观察 Tool Request、设备执行、MCP Ack 和 Action State。

## 6. 实现边界

- 不在本页后台创建 Agent dev-console Session，否则群聊、模型请求和真实 Gateway Turn 无法关联。
- 群聊视图只能只读，不能添加伪造状态或强制切换按钮。
- 浏览器不直接调用 Speech Identity、Speech Synthesis 或 LLM provider。
- TTS 音色 ID 由 Agent 目录校验，临时选择仅保存在当前 Gateway Session，不回写设备持久配置。
- 多标签页用服务端签发的 `console_session_id` 选择各自 Gateway Session；它不是认证凭据，所有 BFF 请求仍必须通过 HttpOnly Cookie 和同源校验。
- 关闭 WebSocket 即销毁实际设备 Session，但不主动清除同源共享 Cookie，避免一个标签页让其他仍在线标签页失效；Cookie 按短 TTL 自然过期。
- `/debug/device/` 只在 `dev` 且显式启用时注册。
- Agent 原始 `/debug/gateway` 在同会话诊断适配完成前继续保留为兼容入口。

## 7. 后续实现顺序

- 群聊同会话状态与完整模型请求查询只有在目标是完全替代 Agent 白盒页时才是 P1；两者需要 Agent 先按真实 Gateway `device_id/session_id/run_id` 保存并暴露有界只读数据，不能由 Gateway 伪造。
- SSE cursor 重放是 P2 诊断连续性能力。服务端事件环必须覆盖真实 Gateway Session，并补齐浏览器本地播放事件上报后再实现，否则只能恢复部分事件。
- 上述三项都不是播放打断运行链路的前置条件；打断联调应直接以 generation、旧音频停止、新 Turn 和 Playback 回执为验收证据。
