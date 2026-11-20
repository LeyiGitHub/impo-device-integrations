# 新硬件设备接入 Device Gateway

本文给硬件/固件对接方使用。设备只对接 Device Gateway，不直接调用 Agent、模型、存储或其他内部服务，也不需要提供 HTTP 回调地址。

## 1. 开始前确认

平台在开始开发前向设备方提供以下信息，并明确本次要交付的能力组合。

| 项目 | 平台提供或确认 | 设备方动作 |
| --- | --- | --- |
| Gateway 地址 | `<gateway-base-url>`，例如 `https://gateway.example.com` | 所有 HTTP 使用 HTTPS，所有 WebSocket 使用 WSS |
| 设备身份 | `productId`、`deviceId`、`robot_secret` | 写入安全存储；不写日志、不回传给业务服务 |
| 接入协议 | 新硬件选 AIUI；已有 Xiaozhi 固件才选 Xiaozhi v1 | 两种协议不要混用 |
| 交付范围 | P0 及本次选定的 P1-P5 | 只声明并实现已选能力 |

### 能力组合

| 能力 | 场景 | 依赖 | 设备新增工作 |
| --- | --- | --- | --- |
| P0 基础语音对话，必选 | 用户说话，设备播放 AI 回复 | 无 | 鉴权、控制连接、上行音频、下载并播放 TTS |
| P1 播放状态，推荐 | 准确结束播放、后续打断 | P0 | 回传真实播放器状态 |
| P2 流式播放和打断 | 边生成边播放、插话停播/压低音量 | P1 | 媒体连接、PCM 播放和打断 |
| P3 设备 MCP 工具 | 音量、灯光、屏幕、动作等 | P0 | `initialize`、`tools/list`、`tools/call` |
| P4 声纹采集 | 授权后的声纹录入 | P3 | `voiceprint_enroll_capture` 工具 |
| P5 拍照和图片回传 | 用户拍照或为后续视觉业务提供图片 | P3 | `camera.capture` 工具和图片 URL 或 Base64 回传 |

推荐交付顺序：先完成 P0 联调，再按产品选择 P1/P2 和 P3；P4/P5 只在产品需要时接入。

## 2. P0 基础语音对话

### 2.1 换取 token

```http
POST <gateway-base-url>/v1/auth/tokens
Content-Type: application/json
```

```json
{
  "productId": "product_xxx",
  "deviceId": "device_xxx",
  "curtime": 1796976000,
  "checksum": "md5(robot_secret + deviceId + curtime)"
}
```

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `productId` | 是 | 平台下发的产品 ID |
| `deviceId` | 是 | 平台登记的设备 ID |
| `curtime` | 是 | 当前 Unix 秒时间戳；设备需可靠校时 |
| `checksum` | 是 | `md5(robot_secret + deviceId + curtime)` 的小写十六进制值 |

Dev/test 环境可以临时启用 `DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH=true`。启用后，只要 Gateway 实时从平台数据库查到 `deviceId`，Token 和 OTA 鉴权就不再校验请求中的 `productId` 与 `checksum`；签发的 Token 仍使用数据库中的租户、产品和设备归属。该模式不使用数据库故障时的缓存放行，且生产环境禁止开启。

成功返回：

```json
{
  "token": "<access-token>",
  "expiresAt": "2026-08-10T10:30:00Z",
  "expires_in": 1800
}
```

`token` 是短期凭据。启动、连接失败或临近 `expires_in` 时重新换取；`invalid_checksum`、`invalid_device_binding` 表示设备身份配置错误，`invalid_curtime` 表示设备需要校时。

### 2.2 建立控制连接

新硬件使用 AIUI 控制连接：

```http
GET wss://<gateway-host>/v1/interaction?param=<base64-json>
Authorization: Bearer <access-token>
```

`param` 是以下 JSON 的 Base64 编码。P0 最小配置如下：

```json
{
  "scene": "main",
  "type": "fullduplex",
  "mcp": false,
  "playback_feedback": false,
  "pcm_stream_playback": false,
  "media_websocket": false,
  "firmware_info": {
    "type": "<device-model>",
    "version": "<firmware-version>"
  }
}
```

连接成功后 Gateway 返回：

```json
{"action":"connected"}
```

| 参数 | 何时声明 | 含义 |
| --- | --- | --- |
| `scene` | 必填 | 固定为 `main` |
| `type` | 推荐 | `fullduplex` 支持连续对话和打断 |
| `playback_feedback` | P1/P2 | 能回传真实播放状态 |
| `pcm_stream_playback` | P2 | 能播放 Gateway 下发的 PCM |
| `media_websocket` | P2 物理设备 | 使用独立媒体连接 |
| `mcp` | P3-P5 | 完整实现 MCP 三类请求 |
| `urgent_playback_stop` | P2 停播 | 支持立即停止 |
| `urgent_playback_duck` | P2 压低音量 | 支持临时降音量和恢复 |

设备必须响应 WebSocket 协议层的 Ping/Pong。断线后重新建立连接；token 失效时先换 token。

### 2.3 发起一轮语音

1. 发送 `start`，收到 `started` 后再上传音频。
2. 发送连续 WebSocket binary 音频帧。
3. 用户说完后发送 `end`；用户取消则发送 `cancel`。
4. 收到 TTS URL 后下载并播放；收到 `finish` 或 `error` 后结束本轮。

```json
{
  "action": "start",
  "cid": "client-conversation-id",
  "rid": "request-id",
  "params": {
    "data_type": "audio",
    "aue": "raw"
  }
}
```

推荐的 P0 上行音频基线是 PCM16 little-endian、16 kHz、单声道，`aue` 显式传 `raw` 或 `pcm16`。不要省略 `aue`；只有设备和平台已经确认服务端具备 ICO decoder 时才使用 `ico`。

```json
{"action":"end"}
```

```json
{"action":"cancel","reason_code":"DEVICE_CANCELLED"}
```

Gateway 接收开始采集后的确认：

```json
{
  "action": "started",
  "cid": "client-conversation-id",
  "rid": "request-id"
}
```

### 2.4 播放 TTS

P0 的默认返回是 TTS URL：

```json
{
  "action": "result",
  "cid": "client-conversation-id",
  "rid": "request-id",
  "data": {
    "sub": "tts",
    "is_last": true,
    "content": "base64(url)"
  }
}
```

设备将 `data.content` Base64 解码为 URL，使用 HTTPS 下载并播放。无需 HTTP 回调；正常收尾可能收到：

```json
{"action":"finish","cid":"client-conversation-id","rid":"request-id"}
```

错误帧示例：

```json
{"action":"error","code":"415","message":"unsupported audio codec"}
```

| 错误码 | 设备处理 |
| --- | --- |
| `400` | 检查 JSON 帧、`action` 和音频帧 |
| `415` | 检查 `aue` 和编码器配置；新设备改用 `raw`/`pcm16` |
| `502` | 下游暂时异常；结束本轮，按退避策略重试下一轮 |

## 3. 可选能力

### 3.1 P1 播放状态

声明 `playback_feedback=true` 后，设备必须在真实播放器状态变化时回传 Gateway 下发的 `delivery_id`：

```json
{
  "action": "playback",
  "delivery_id": "delivery_xxx",
  "state": "started",
  "occurred_unix_ms": 1796976000123
}
```

`state` 只能是 `started`、`completed`、`cancelled` 或 `failed`。失败/取消可增加 `reason_code`。不要自行生成或修改 `delivery_id`。

### 3.2 P2 流式播放和打断

P2 必须同时声明：

```json
{
  "playback_feedback": true,
  "pcm_stream_playback": true,
  "media_websocket": true,
  "urgent_playback_stop": true
}
```

先建立控制连接，再使用同一个 token 建立媒体连接：

```http
GET wss://<gateway-host>/v1/media
Authorization: Bearer <access-token>
```

| 通道 | 设备发送 | Gateway 下发 |
| --- | --- | --- |
| 控制连接 `/v1/interaction` | `start`、`end`、MCP、控制事件 | `playback_interrupt`、MCP |
| 媒体连接 `/v1/media` | 上行 PCM binary、播放状态 | `pcm_stream` JSON、下行 PCM binary |

播放顺序为 `pcm_stream.start` -> 一个或多个 PCM binary frame -> `pcm_stream.end`。`start` 指定本次格式：

```json
{
  "action": "pcm_stream",
  "event": "start",
  "stream_id": "stream_xxx",
  "delivery_id": "delivery_xxx",
  "playback_generation": 1,
  "format": {
    "encoding": "PCM_S16LE",
    "sample_rate_hz": 24000,
    "channel_count": 1,
    "bits_per_sample": 16
  }
}
```

收到 `pcm_stream.cancel` 或以下停止帧时，立即停止对应代次的播放并回传 `cancelled`：

```json
{
  "action": "playback_interrupt",
  "data": {
    "intent": "STOP",
    "playback_generation": 1,
    "reason_code": "USER_BARGE_IN"
  }
}
```

支持压低音量时声明 `urgent_playback_duck=true`，并处理 `intent: "DUCK"`。媒体连接断开不代表控制会话结束；重连媒体连接后再开始新的 PCM 流。

### 3.3 P3 设备 MCP 工具

声明 `mcp=true` 后，设备是 MCP 工具服务端。Gateway 会按顺序调用 `initialize`、分页 `tools/list` 和 `tools/call`；所有结果使用请求中的原 `id` 回传。

| Gateway 请求 | 设备必须返回 |
| --- | --- |
| `initialize` | 支持的协议版本和 capabilities |
| `tools/list` | 当前可用工具及其参数 Schema；工具多时返回 `nextCursor` |
| `tools/call` | 工具结果或错误 |

初始化：

```json
{"action":"mcp","data":{"id":"mcp_initialize_xxx","method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{}}}}
```

```json
{"action":"mcp","id":"mcp_initialize_xxx","method":"initialize","result":{"protocolVersion":"2024-11-05","capabilities":{}}}
```

工具目录示例：

```json
{
  "action": "mcp",
  "id": "mcp_tools_list_xxx",
  "method": "tools/list",
  "result": {
    "tools": [
      {
        "name": "device.set_volume",
        "description": "Set speaker volume.",
        "inputSchema": {
          "type": "object",
          "properties": {
            "volume": {"type": "integer", "minimum": 0, "maximum": 100}
          },
          "required": ["volume"]
        }
      }
    ]
  }
}
```

工具调用和成功回传：

```json
{"action":"mcp","data":{"id":"action_xxx","method":"tools/call","params":{"name":"device.set_volume","arguments":{"volume":30}}}}
```

```json
{"action":"mcp","id":"action_xxx","method":"tools/call","result":{"tool":"device.set_volume","content":"volume set to 30","structuredContent":{"volume":30}}}
```

失败时使用 `error.code`：`2` 参数错误、`3` 工具不存在、`4` 超时、`5` 资源忙。相同 `id` 只能执行一次物理动作；重复请求返回已有结果或执行中状态。工具实现不得阻塞音频收发和播放控制。

### 3.4 P4 声纹采集

在 `tools/list` 中声明 `voiceprint_enroll_capture`。Gateway 调用时要求 WAV、16 kHz、16-bit、单声道；`duration_ms` 为 1-15 秒，默认 5 秒。设备采集时独占麦克风，忙时返回 `MCP_BUSY`。

成功后使用同一 `id` 返回临时 `audio_url`（推荐）或 `audio_base64`：

```json
{"action":"mcp","id":"voiceprint_capture_xxx","method":"tools/call","result":{"tool":"voiceprint_enroll_capture","content":"{\"audio_url\":\"https://storage.example/voiceprint.wav\",\"content_type\":\"audio/wav\"}"}}
```

用户授权、声纹注册和长期存储由平台业务处理；设备不记录或展示原始声纹音频。

### 3.5 P5 拍照和图片回传

在 `tools/list` 中声明 `camera.capture`，入参至少包含 `capture_id`。设备收到调用后提示用户、拍摄一张图片，再使用同一 MCP `id` 回传图片内容。

结果必须包含 `capture_id`、`content_type`，并在 `image_url` 与 `image_base64` 中二选一：

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `image_url` | 二选一 | 推荐。先上传图片，再返回模型在本次请求内可访问的 `https` URL。适合正常拍照。 |
| `image_base64` | 二选一 | 原始图片的 Base64 字符串，解码后不超过 4 MiB。仅用于无法上传图片的设备。 |
| `content_type` | 是 | `image/jpeg`、`image/png`、`image/webp` 等实际图片类型。 |

不得同时传 `image_url` 和 `image_base64`；Base64 不应写入设备日志。平台会优先使用 URL，避免 WebSocket、Agent 与模型网关的消息体膨胀。

#### URL 回传，推荐

```http
POST <gateway-base-url>/v1/device/assets
Authorization: Bearer <access-token>
Content-Type: multipart/form-data; boundary=<boundary>

file=<JPEG 或 PNG，最大 8 MiB>
```

上传成功：

```json
{"statusCode":0,"data":{"url":"https://storage.example/photo.jpg"}}
```

再回传 MCP 结果：

```json
{"action":"mcp","id":"camera_capture_xxx","method":"tools/call","result":{"tool":"camera.capture","content":"{\"capture_id\":\"camera_capture_xxx\",\"image_url\":\"https://storage.example/photo.jpg\",\"content_type\":\"image/jpeg\"}"}}
```

#### Base64 回传

```json
{"action":"mcp","id":"camera_capture_xxx","method":"tools/call","result":{"tool":"camera.capture","content":"{\"capture_id\":\"camera_capture_xxx\",\"image_base64\":\"/9j/4AAQSkZJRgABAQ...\",\"content_type\":\"image/jpeg\"}"}}
```

重复 `id` 不得二次拍照、上传或重复发送 Base64；超时、忙和参数错误分别返回 `MCP_TIMEOUT`、`MCP_BUSY`、`MCP_INVALID_PARAM`。P5 只负责回传可访问的图片内容；是否能识图由平台视觉模型路由决定。

## 4. Xiaozhi v1 兼容路径

仅限已经兼容 Xiaozhi v1 的固件使用；不要与 AIUI 帧混用。

```http
GET wss://<gateway-host>/xiaozhi/v1/ws
Authorization: Bearer <access-token>
Protocol-Version: 1
Device-Id: <deviceId>
Client-Id: <firmware-generated-uuid>
```

连接后先发送：

```json
{
  "type": "hello",
  "version": 1,
  "features": {"mcp": true},
  "transport": "websocket",
  "audio_params": {
    "format": "opus",
    "sample_rate": 16000,
    "channels": 1,
    "frame_duration": 60
  }
}
```

监听、音频和 TTS：

```json
{"type":"listen","state":"start","mode":"manual"}
```

设备随后发送 16 kHz、单声道、60 ms Opus binary 帧，结束时发送：

```json
{"type":"listen","state":"stop"}
```

Gateway 下发 `stt` 文本；TTS 按 `tts start`、`tts sentence_start`、24 kHz 单声道 Opus binary 帧、`tts stop` 的顺序下发。MCP 仍使用同一个 `id`，但外层为 `{"type":"mcp","payload":{"jsonrpc":"2.0",...}}`。

## 5. 联调验收

P0 通过的标准：

1. 设备能换取 token 并建立 WebSocket。
2. `start` 后收到 `started`，连续音频能被接收。
3. Gateway 返回 TTS URL，设备可下载并实际播放。
4. `finish`、断线、过期 token 和格式错误不会让固件进入死循环。

按已选能力增加验收：P1 回传真实播放状态；P2 能播放 PCM 并执行打断；P3 完成三类 MCP 请求且同一 `id` 不重复执行；P4 返回声纹音频；P5 上传图片并回传 URL。

## 6. 可选的已发布故事控制

Phase6 cutover 的 `connected` 帧声明 `story_control: true`。客户端只能通过当前已认证的控制连接发送有限操作：

```json
{"action":"story_control","id":"stable_operation_id","control_session_id":"当前连接ID","data":{"operation":"play"}}
```

`operation`仅为`play/resume/pause`，不接受正文、目标设备或其他参数。play/resume使用固定指令，经既有application EVENT路径请求原生`impo_story_get`及输出；不会构造ASR或可信VOICE委托上下文。设备需先固定已发布版本、进入有效语音会话并核对占用，resume需保留原故事上下文。pause取消待执行故事应用事件及旧输出，保留会话。结束对话继续使用原有`cancel`/`CONVERSATION_ENDED`协议。

`story_control_ack`带原`id/control_session_id/operation/status/reason`。accepted表示应用输出受理或取消请求受理，不是实际听完；pending不触发再次执行。每会话最多保留256个操作ID，相同ID返回原回执、改变operation拒绝。客户端在派发前持久化意图，未知不自动重发；控制重连后不得给旧操作更换身份。控制处理不等待整个故事，pause可取消尚未返回的play。
