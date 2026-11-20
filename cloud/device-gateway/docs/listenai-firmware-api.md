# 聆思新固件接入 Device Gateway 接口文档

> 面向对象：聆思/ListenAI 固件开发、联调与测试人员
> 协议范围：AIUI 兼容设备协议，不包含 Xiaozhi 协议
> 文档状态：以当前 `device-gateway` 实现为准
> 更新日期：2026-07-30

## 1. 接入结论

新固件应实现下面这条主链路：

1. 设备使用 `productId`、`deviceId`、`secret` 获取短期 token。
2. 使用 token 建立 AIUI 控制 WebSocket。
3. 控制通道收到 `connected` 后，使用同一 token 建立媒体 WebSocket。
4. 发送 `start`，然后通过媒体 WebSocket 连续上传 PCM16 麦克风音频。
5. 接收 Gateway 下发的 PCM16 TTS 流并播放。
6. 按 `delivery_id` 上报真实播放状态。
7. 用户停止录音时发送 `end`；用户取消对话时发送 `cancel`。
8. 如果固件提供设备工具，则实现 MCP `initialize`、`tools/list`、`tools/call`。

新固件推荐一次性声明以下能力：

```json
{
  "scene": "main",
  "type": "fullduplex",
  "mcp": true,
  "tool_protocol_version": "2024-11-05",
  "asr_rejection_feedback": true,
  "playback_feedback": true,
  "pcm_stream_playback": true,
  "pcm_stream_output_lane": true,
  "media_websocket": true,
  "firmware_info": {
    "type": "arcs-mini",
    "version": "新固件版本号"
  }
}
```

推荐上行音频格式：

| 项目 | 要求 |
| --- | --- |
| 编码 | PCM signed 16-bit little-endian |
| 采样率 | 16000 Hz |
| 声道 | 单声道 |
| 帧时长 | 推荐 20 ms |
| 每帧大小 | 推荐 640 bytes |
| 容器 | 无 WAV 头，直接发送 PCM 字节 |
| AIUI `aue` | `raw` |

新固件不要默认使用 ICO。Gateway 只有在服务端配置了厂商提供的 ICO decoder 时才能接收 ICO；`raw` PCM16 不依赖额外解码器。

## 2. 整体架构

```mermaid
sequenceDiagram
    participant F as 固件
    participant G as Device Gateway
    participant A as Agent Service

    F->>G: POST /v1/auth/tokens
    G-->>F: token、expiresAt、expires_in
    F->>G: GET /v1/interaction?param=Base64(JSON)
    G-->>F: WebSocket 101
    G-->>F: {"action":"connected"}
    F->>G: GET /v1/media
    G-->>F: WebSocket 101
    F->>G: control: {"action":"start",...}
    G-->>F: control: {"action":"started",...}
    loop 录音期间
        F->>G: media: binary PCM16
        G->>A: PCM16
    end
    A-->>G: TTS PCM16
    G-->>F: media: pcm_stream start
    G-->>F: media: binary PCM16
    G-->>F: media: pcm_stream end
    F->>G: media: playback started
    F->>G: media: playback completed
```

### 2.1 两条 WebSocket 的职责

| 通道 | 地址 | 固件发送 | Gateway 发送 |
| --- | --- | --- | --- |
| 控制通道 | `/v1/interaction` | `start`、`end`、`cancel`、MCP 响应、设备事件/状态 | `connected`、`started`、`finish`、`vad`、`error`、MCP 请求 |
| 媒体通道 | `/v1/media` | 麦克风 PCM16 binary、播放回执 | `pcm_stream` 控制帧、TTS PCM16 binary |

当声明 `media_websocket:true` 时：

- 麦克风二进制帧只能发到媒体通道；发到控制通道会被拒绝。
- TTS 的 JSON 控制帧和二进制 PCM 都从媒体通道下发。
- 媒体通道断线不会关闭控制通道。
- 固件应在控制通道仍在线时自动重连媒体通道。
- 同一设备重复建立媒体通道时，新连接替换旧连接。

## 3. 公共约定

### 3.1 地址

本文用以下占位符：

```text
HTTPS_BASE = https://gateway.example.com
WSS_BASE   = wss://gateway.example.com
```

开发环境允许 `http/ws`，生产环境应使用 `https/wss`。

### 3.2 鉴权头

除获取 token 外，固件请求使用：

```http
Authorization: Bearer <token>
```

`Bearer` 大小写及其后的空格应按上例发送。

### 3.3 JSON 与字符编码

- JSON 使用 UTF-8。
- JSON WebSocket 消息使用 text frame。
- 音频使用 binary frame。
- 未声明可以忽略的新字段，固件应向前兼容。
- 固件不能在消息里自行声明可信的 `tenant_id`、`product_id`、`device_id` 或 `session_id`；Gateway 只信任 token 中的设备绑定。

### 3.4 关联字段

| 字段 | 产生方 | 用途 |
| --- | --- | --- |
| `cid` | 固件 | 一次 AIUI 交互的客户端关联 ID |
| `rid` | 固件 | 一次录音/请求关联 ID |
| `stream_id` | Gateway | 一条 PCM 播放流 ID |
| `delivery_id` | Gateway | 一次 TTS 投递 ID，播放回执必须原样返回 |
| MCP `id` | Gateway | 一次设备工具调用 ID，响应必须原样返回 |

固件不应解析这些 ID 的内部格式，也不应自行截断。

## 4. 获取设备 token

### 4.1 接口

```http
POST /v1/auth/tokens
Content-Type: application/json
```

此接口不使用 `Authorization`。

### 4.2 签名算法

```text
curtime = 当前 Unix 时间，单位为秒
checksum_source = secret + deviceId + decimal(curtime)
checksum = lowercase_hex(md5(checksum_source))
```

注意：

- 字符串直接拼接，中间没有分隔符。
- `curtime` 不是毫秒。
- 设备必须先完成时间同步。
- Gateway 默认允许设备时间与服务端时间相差不超过 10 分钟；部署方可调整该窗口。
- `secret` 只存固件安全区，不通过 WebSocket 或普通日志输出。

伪代码：

```c
char source[256];
snprintf(source, sizeof(source), "%s%s%lld", secret, device_id, curtime);
checksum = md5_lowercase_hex(source);
```

### 4.3 请求

```json
{
  "productId": "PRODUCT_ID",
  "deviceId": "ROBOT_DEVICE_ID",
  "curtime": 1785376800,
  "checksum": "0c5f9f1b7f0f0d6e3dcd000000000000"
}
```

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `productId` | string | 是 | 平台给固件分配的产品 ID |
| `deviceId` | string | 是 | 设备侧 ID，即平台注册记录中的 `robot_device_id` |
| `curtime` | integer | 是 | Unix 秒 |
| `checksum` | string | 是 | 上述 MD5，32 位十六进制 |

### 4.4 成功响应

HTTP `200`：

```json
{
  "token": "<opaque-token>",
  "expiresAt": "2026-07-30T18:30:00+08:00",
  "expires_in": 1799
}
```

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `token` | string | 不透明短期 token |
| `expiresAt` | string | RFC 3339 过期时间 |
| `expires_in` | integer | 从响应时刻计算的剩余秒数 |

默认 token 有效期为 30 分钟，部署方可调整。固件应：

1. 保存 `expiresAt` 或 `expires_in`。
2. 在过期前主动重新获取 token。
3. 收到 HTTP `401 invalid_token` 时立即重新鉴权，不要无限重试旧 token。
4. 不依赖解析 token 内部内容。

### 4.5 错误响应

| HTTP | `error` | 含义 | 固件处理 |
| --- | --- | --- | --- |
| `400` | `invalid_json` | JSON 非法或缺少字段 | 修正请求，不要原样重试 |
| `400` | `invalid_curtime` | `curtime` 不是合法整数 | 修正时间字段 |
| `401` | `invalid_device_binding` | 产品或设备未注册/不匹配 | 检查烧录参数 |
| `401` | `invalid_curtime` | 设备时钟超出允许窗口 | 重新同步时间 |
| `401` | `invalid_checksum` | secret 或签名算法错误 | 检查密钥和拼接顺序 |
| `503` | `device_registry_unavailable` | 设备注册服务暂不可用 | 指数退避重试 |
| `500` | `token_issue_failed` | Gateway 内部错误 | 退避重试并上报 |

## 5. 建立控制 WebSocket

### 5.1 推荐接口

```http
GET /v1/interaction?param=<URL_ENCODED_BASE64_JSON>
Authorization: Bearer <token>
Upgrade: websocket
Connection: Upgrade
```

`param` 的生成步骤：

1. 构造 UTF-8 JSON。
2. 使用标准 Base64、Raw Base64、URL-safe Base64 或 Raw URL-safe Base64 编码。
3. 把结果作为 URL query value 编码后放入 `param`。

推荐使用 Base64URL 无填充，可以减少 URL 转义问题。

示例原始 JSON：

```json
{
  "scene": "main",
  "type": "fullduplex",
  "mcp": true,
  "tool_protocol_version": "2024-11-05",
  "asr_rejection_feedback": true,
  "playback_feedback": true,
  "pcm_stream_playback": true,
  "pcm_stream_output_lane": true,
  "media_websocket": true,
  "firmware_info": {
    "type": "arcs-mini",
    "version": "3.0.0"
  }
}
```

### 5.2 `param` 字段

| 字段 | 类型 | 必填 | 推荐值 | 说明 |
| --- | --- | --- | --- | --- |
| `scene` | string | 是 | `main` | 交互场景 |
| `type` | string | 否 | `fullduplex` | 会话模式 |
| `mcp` | bool/string | 否 | `true` | 是否支持 MCP；兼容 `"true"` |
| `tool_protocol_version` | string | 否 | `2024-11-05` | 固件 MCP 版本标识 |
| `asr_rejection_feedback` | bool | 否 | `true` | 是否接收可重试的 ASR 拒绝通知 |
| `playback_feedback` | bool | 否 | `true` | 是否按 `delivery_id` 上报播放状态 |
| `pcm_stream_playback` | bool | 否 | `true` | 是否支持直接 PCM 播放 |
| `pcm_stream_output_lane` | bool | 否 | `true` | 是否接收 `start.output_lane`；不声明则 Gateway 保持旧的 start 帧 |
| `media_websocket` | bool | 否 | `true` | 是否使用独立媒体通道 |
| `firmware_info.type` | string | 否 | `arcs-mini` | 固件/硬件系列 |
| `firmware_info.version` | string | 否 | 实际版本 | 用于联调和兼容性定位 |

`pcm_stream_playback:true` 只有与 `playback_feedback:true` 同时声明才会启用。
`pcm_stream_output_lane:true` 是独立的可选协商；只有声明它的固件才会收到
`output_lane`，避免严格 JSON 客户端因未知字段拒绝 PCM start 帧。

### 5.3 兼容接口

```http
GET /v1/websocket
Authorization: Bearer <token>
Upgrade: websocket
```

该接口默认等价于：

```json
{"scene":"main","type":"fullduplex","mcp":"true"}
```

它用于旧固件兼容。新固件应使用 `/v1/interaction`，否则无法声明直接 PCM、独立媒体通道等能力。

### 5.4 建连结果

鉴权及 WebSocket upgrade 成功后，Gateway 首条 text frame：

```json
{
  "action": "connected",
  "control_session_id": "sess_example",
  "current_media_epoch": 4,
  "next_media_epoch": 5
}
```

固件只有收到 `connected` 后才把控制通道标记为可用。建立媒体通道时必须使用该
`control_session_id`，并让 `media_epoch` 不小于 `next_media_epoch`。后两个 epoch
字段为向后兼容提示，用于逻辑控制会话跨越固件网络重启时避免逐个尝试过期 epoch。

HTTP 握手错误：

| HTTP | `error` | 处理 |
| --- | --- | --- |
| `400` | `invalid_param` | 检查 Base64、JSON 和必填 `scene` |
| `401` | `invalid_token` | 重新获取 token |
| `405` | `method_not_allowed` | 必须使用 GET |

### 5.5 心跳和重连

- Gateway 默认每 30 秒发送标准 WebSocket Ping control frame。
- 固件 WebSocket 栈必须及时回复 Pong。
- 固件不要只实现 JSON `ping/pong` 而忽略 WebSocket control Ping。
- 控制通道断开后，应关闭旧媒体通道，重新鉴权或使用仍有效的 token 重建控制通道，再重建媒体通道。
- 建议使用带抖动的指数退避，例如 1、2、4、8、15、30 秒，避免设备群同时重连。

## 6. 建立媒体 WebSocket

收到控制通道 `connected` 后建立：

```http
GET /v1/media?control_session_id=<connected.control_session_id>&media_epoch=<epoch>
Authorization: Bearer <token>
Upgrade: websocket
Connection: Upgrade
```

Gateway 同时校验 token 中的设备绑定、显式控制会话和单调递增的媒体 epoch。

握手错误：

| HTTP | `error` | 含义 |
| --- | --- | --- |
| `401` | `invalid_token` | token 无效或过期 |
| `409` | `control_session_not_found` | 尚未建立对应控制会话 |
| `409` | `stale_media_epoch` | 使用响应中的 `next_media_epoch` 立即重试 |

过期 epoch 响应示例：

```json
{
  "error": "stale_media_epoch",
  "current_media_epoch": 4,
  "next_media_epoch": 5
}
```

媒体通道没有 `connected` 应用层消息；WebSocket upgrade 成功即表示媒体通道可用。

### 6.1 下行 VPCM 音频帧

Gateway 下发的每个音频 binary frame 都包含自封闭的 VPCM 帧头，固件必须在播放前校验帧头，不得把它当作原始 PCM 样本。当版本为 `1` 时，帧头固定为 32 字节：

| 偏移 | 长度 | 字段 | 字节序 / 说明 |
| --- | --- | --- | --- |
| 0 | 4 | magic | ASCII `VPCM` |
| 4 | 1 | version | `1` |
| 5 | 1 | reserved | 保留，当前为 `0` |
| 6 | 2 | header_size | big-endian 无符号整数，当前为 `32` |
| 8 | 8 | media_epoch | big-endian `media_epoch` |
| 16 | 8 | playback_generation | big-endian `playback_generation` |
| 24 | 8 | chunk_seq | big-endian `chunk_seq` |
| 32 | 剩余 | payload | PCM signed 16-bit little-endian |

固件只播放当前 `media_epoch` 和 `playback_generation` 的帧，并且要求 `chunk_seq` 严格递增。旧 epoch、旧播放世代、重复或倒退的帧必须丢弃。

## 7. 麦克风音频上行

### 7.1 开始录音

在控制通道发送：

```json
{
  "action": "start",
  "cid": "cid-000001",
  "rid": "rid-000001",
  "tag": "listenai-firmware",
  "params": {
    "data_type": "audio",
    "aue": "raw",
    "fullduplex": true
  }
}
```

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `action` | string | 是 | 固定为 `start` |
| `cid` | string | 推荐 | 固件生成的交互 ID |
| `rid` | string | 推荐 | 固件生成的请求 ID |
| `tag` | string | 否 | 固件自定义调试标识 |
| `params.data_type` | string | 是 | 音频固定为 `audio` |
| `params.aue` | string | 是 | 新固件固定为 `raw` |
| `params.fullduplex` | bool | 推荐 | 与会话模式保持一致 |

成功响应：

```json
{
  "action": "started",
  "cid": "cid-000001",
  "rid": "rid-000001",
  "tag": "listenai-firmware"
}
```

固件应在收到匹配的 `started` 后再开始发送音频，避免首帧落在未初始化状态。

### 7.2 发送音频

当 `media_websocket:true` 时，把每个 PCM 块作为媒体 WebSocket binary frame 发送。

推荐每帧：

```text
16000 samples/s × 1 channel × 2 bytes/sample × 20 ms = 640 bytes
```

硬性要求：

- binary payload 不能为空。
- PCM16 字节数必须为偶数。
- 样本采用 little-endian。
- 不附带 WAV、RIFF、长度头、JSON 或 Base64。
- 不要把多个协议控制消息混入 binary payload。
- 一次 `start` 到 `end/cancel` 之间保持同一音频格式。

Gateway 当前也接受大小不是 640 bytes 的偶数字节 PCM 块，但 20 ms/640 bytes 是推荐的实时帧粒度。

### 7.3 ICO 兼容

旧固件可以声明：

```json
{"params":{"data_type":"audio","aue":"ico"}}
```

但只有 Gateway 配置了 ICO decoder 时可用。否则会收到：

```json
{
  "action": "error",
  "code": "415",
  "message": "audio codec unsupported: ico_decode is not configured"
}
```

新固件应使用 `raw` PCM16，避免依赖服务端厂商私有解码器。

### 7.4 结束录音

正常停止本次采集：

```json
{
  "action": "end",
  "cid": "cid-000001",
  "rid": "rid-000001"
}
```

`end` 表示音频输入结束，不等于取消已经进入 Agent 的本轮处理。发送 `end` 后不要再发送本轮音频 binary frame。

### 7.5 取消

取消当前对话/处理：

```json
{
  "action": "cancel",
  "cid": "cid-000001",
  "rid": "rid-000001",
  "reason_code": "DEVICE_CANCELLED"
}
```

如果用户明确退出整个连续对话，可使用：

```json
{
  "action": "cancel",
  "reason_code": "CONVERSATION_ENDED"
}
```

Gateway 可能响应：

```json
{
  "action": "finish",
  "cid": "cid-000001",
  "rid": "rid-000001"
}
```

### 7.6 ASR 质量拒绝

声明 `asr_rejection_feedback:true` 后，如果云端听到声音但认为文本质量不足，Gateway 发送：

```json
{
  "action": "vad",
  "cid": "cid-000001",
  "rid": "rid-000001",
  "reason": "transcript_quality_rejected",
  "retryable": true
}
```

固件处理：

- 保持连续采集，不需要重新建立 WebSocket。
- 可以显示“没有听清，请再说一次”。
- 不要把它当成连接错误或本轮永久失败。

## 8. TTS 播放：推荐的直接 PCM 模式

启用条件：

```json
{
  "playback_feedback": true,
  "pcm_stream_playback": true,
  "pcm_stream_output_lane": true,
  "media_websocket": true
}
```

同一媒体通道上任意时刻最多播放一条 PCM 流。WebSocket 保证 JSON 与 binary frame 的顺序。

### 8.1 预热

Gateway 可能先发送：

```json
{
  "action": "pcm_stream",
  "event": "prewarm",
  "cid": "cid-000001",
  "rid": "rid-000001",
  "format": {
    "encoding": "PCM_S16LE",
    "sample_rate_hz": 24000,
    "channel_count": 1,
    "bits_per_sample": 16
  }
}
```

`prewarm`：

- 没有 `stream_id` 和 `delivery_id`。
- 只要求准备播放器、采样率转换或 DMA 缓冲区。
- 不代表播放开始。
- 不需要回执。
- 预热失败不能阻塞后续真正的 `start`。

### 8.2 开始播放流

```json
{
  "action": "pcm_stream",
  "event": "start",
  "cid": "cid-000001",
  "rid": "rid-000001",
  "stream_id": "pcm-stream-001",
  "delivery_id": "delivery-001",
  "format": {
    "encoding": "PCM_S16LE",
    "sample_rate_hz": 24000,
    "channel_count": 1,
    "bits_per_sample": 16
  }
}
```

固件必须按 `format` 配置播放器，不应写死 24 kHz。当前 Gateway 允许的直接 PCM 格式：

| 项目 | 范围 |
| --- | --- |
| `encoding` | `PCM_S16LE` |
| `sample_rate_hz` | 8000–48000 |
| `channel_count` | 1–2 |
| `bits_per_sample` | 16 |

固件收到 `start` 后：

1. 为该 `stream_id` 清空旧流缓存。
2. 绑定 `delivery_id`。
3. 配置播放器。
4. 接收随后到达的 binary PCM。
5. 播放器真正开始出声时发送 `playback started`，不要在收到 `start` JSON 时提前上报。

### 8.3 PCM 数据

`start` 后的媒体 WebSocket binary frame 全部属于当前 `stream_id`，没有额外帧头。

Gateway 当前把较大的 TTS 块拆为不超过约 4096 bytes 的 WebSocket binary frame；固件不能依赖每帧恰好为 4096 bytes，应按连续字节流写入播放缓冲。

### 8.4 正常结束

```json
{
  "action": "pcm_stream",
  "event": "end",
  "stream_id": "pcm-stream-001",
  "delivery_id": "delivery-001"
}
```

`end` 表示不会再有该流的 PCM 数据，不表示扬声器已经播放完。固件应：

1. 继续播放缓冲区剩余 PCM。
2. 扬声器真正播放完后发送 `playback completed`。
3. 完成后释放本流资源。

### 8.5 取消

```json
{
  "action": "pcm_stream",
  "event": "cancel",
  "stream_id": "pcm-stream-001",
  "delivery_id": "delivery-001",
  "reason_code": "PLAYBACK_INTERRUPTED"
}
```

收到 `cancel` 后必须：

1. 立即停止该 `stream_id` 的解码/DMA/扬声器输出。
2. 丢弃该流剩余缓冲。
3. 发送匹配 `delivery_id` 的终态回执：
   - 正常响应取消：`state:"cancelled"`；
   - 停止播放器失败：`state:"failed"`。
4. 只有发送终态回执后，才把播放器槽位视为可安全复用。

Gateway 等待取消回执的安全上限为 5 秒。固件保持连接但 5 秒内不回终态，会导致媒体通道被轮换重连，以避免两条 TTS 流重叠。

## 9. 播放回执

声明 `playback_feedback:true` 后，固件必须对每个已接收的 `delivery_id` 上报真实播放器状态。

建议从媒体 WebSocket 发送：

### 9.1 开始播放

```json
{
  "action": "playback",
  "delivery_id": "delivery-001",
  "state": "started",
  "occurred_unix_ms": 1785376800123
}
```

### 9.2 正常完成

```json
{
  "action": "playback",
  "delivery_id": "delivery-001",
  "state": "completed",
  "occurred_unix_ms": 1785376802456
}
```

### 9.3 已取消

```json
{
  "action": "playback",
  "delivery_id": "delivery-001",
  "state": "cancelled",
  "reason_code": "USER_BARGE_IN",
  "occurred_unix_ms": 1785376801000
}
```

### 9.4 播放失败

```json
{
  "action": "playback",
  "delivery_id": "delivery-001",
  "state": "failed",
  "reason_code": "AUDIO_DEVICE_ERROR",
  "occurred_unix_ms": 1785376801000
}
```

字段：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `action` | string | 是 | 固定为 `playback` |
| `delivery_id` | string | 是 | Gateway 下发值，必须原样返回 |
| `state` | string | 是 | `started`、`completed`、`cancelled`、`failed` |
| `reason_code` | string | 失败/取消推荐 | 固件稳定、可检索的原因码 |
| `occurred_unix_ms` | integer | 推荐 | 实际状态发生时间，Unix 毫秒 |

状态约束：

- 每个 `delivery_id` 最多发送一个 `started`。
- `completed`、`cancelled`、`failed` 都是终态，只能选择一个。
- 终态之后不能再发送其他状态。
- 未知或旧 `delivery_id` 不应发送。
- `started` 必须对应真实出声，不是“数据已收到”。
- `completed` 必须对应播放器缓冲真正排空，不是收到 `pcm_stream end`。

## 10. 兼容的 TTS URL 模式

如果固件不声明直接 PCM 能力，Gateway 通过控制通道发送：

```json
{
  "action": "result",
  "cid": "cid-000001",
  "rid": "rid-000001",
  "delivery_id": "delivery-001",
  "data": {
    "sub": "tts",
    "is_last": true,
    "content": "aHR0cHM6Ly9nYXRld2F5LmV4YW1wbGUuY29tL3YxL2FpdWkvdHRzL3R0c18wMDE="
  }
}
```

`data.content` 是“音频 URL 字符串”的标准 Base64，不是音频内容。固件处理：

1. Base64 解码 `data.content` 得到 URL。
2. 立即 HTTP GET URL。
3. 根据响应 `Content-Type` 解码。
4. 如果存在 `delivery_id`，仍按第 9 节上报播放状态。

可能的 URL：

```http
GET /v1/aiui/tts/{id}
GET /v1/aiui/tts-stream/{id}
```

说明：

- `/v1/aiui/tts/{id}` 返回完整音频并带 `Content-Length`。
- `/v1/aiui/tts-stream/{id}` 使用流式 HTTP 响应，可能没有最终长度；固件必须支持边下载边播放。
- URL 是短期对象，默认最多保留约 5 分钟；收到后不要延迟拉取。
- 新固件优先实现直接 PCM 模式，URL 模式只作为兼容回退。

## 11. MCP 设备工具协议

MCP 是可选能力。固件声明 `mcp:true` 后，Gateway 会在控制通道调用设备工具。

### 11.1 请求格式

```json
{
  "action": "mcp",
  "data": {
    "id": "mcp-request-001",
    "method": "tools/call",
    "params": {
      "name": "audio_speaker_set_volume",
      "arguments": {
        "volume": 30
      }
    }
  }
}
```

固件必须：

- 原样保留 `data.id`。
- 按 `method` 分发。
- 同一个 `id` 的物理动作只执行一次。
- 不把未知工具当成成功。
- 工具执行完成后再响应；异步硬件动作应有明确的超时。

### 11.2 `initialize`

Gateway 请求示例：

```json
{
  "action": "mcp",
  "data": {
    "id": "mcp-init-001",
    "method": "initialize",
    "params": {
      "protocolVersion": "2024-11-05",
      "clientInfo": {
        "name": "device-gateway",
        "version": "v1"
      },
      "capabilities": {}
    }
  }
}
```

最小成功响应：

```json
{
  "id": "mcp-init-001",
  "action": "mcp",
  "method": "initialize",
  "result": {
    "protocolVersion": "2024-11-05",
    "serverInfo": {
      "name": "listenai-firmware",
      "version": "3.0.0"
    },
    "capabilities": {
      "tools": {}
    }
  }
}
```

### 11.3 `tools/list`

请求：

```json
{
  "action": "mcp",
  "data": {
    "id": "mcp-list-001",
    "method": "tools/list",
    "params": {}
  }
}
```

响应：

```json
{
  "id": "mcp-list-001",
  "action": "mcp",
  "method": "tools/list",
  "result": {
    "tools": [
      {
        "name": "audio_speaker_get_volume",
        "description": "读取扬声器音量",
        "inputSchema": {
          "type": "object",
          "properties": {},
          "additionalProperties": false
        }
      },
      {
        "name": "audio_speaker_set_volume",
        "description": "设置扬声器音量，范围 0 到 100",
        "inputSchema": {
          "type": "object",
          "properties": {
            "volume": {
              "type": "integer",
              "minimum": 0,
              "maximum": 100
            }
          },
          "required": ["volume"],
          "additionalProperties": false
        }
      }
    ]
  }
}
```

Gateway 同时兼容 `inputSchema`/`input_schema` 和 `nextCursor`/`next_cursor`，新固件推荐使用 MCP 标准驼峰字段。

分页时响应携带：

```json
{
  "result": {
    "tools": [],
    "nextCursor": "next-page-token"
  }
}
```

Gateway 最多读取 16 页；最后一页省略或返回空 `nextCursor`。

### 11.4 `tools/call`

成功响应：

```json
{
  "id": "mcp-request-001",
  "action": "mcp",
  "method": "tools/call",
  "result": {
    "tool": "audio_speaker_set_volume",
    "volume": 30
  }
}
```

失败响应：

```json
{
  "id": "mcp-request-001",
  "action": "mcp",
  "method": "tools/call",
  "error": {
    "code": 2,
    "message": "volume must be between 0 and 100",
    "tool": "audio_speaker_set_volume",
    "executionTime": 5
  }
}
```

固件 MCP 错误码：

| `code` | Gateway 映射 | 建议含义 |
| --- | --- | --- |
| `2` | `MCP_INVALID_PARAM` | 参数非法 |
| `3` | `MCP_NOT_FOUND` | 工具不存在 |
| `4` | `MCP_TIMEOUT` | 执行超时 |
| `5` | `MCP_BUSY` | 硬件忙 |
| 其他 | `MCP_ERROR` | 通用执行失败 |

### 11.5 推荐的基础工具

工具目录由固件真实能力决定，不要求伪造不支持的工具。建议优先实现：

| 工具名 | 优先级 | 用途 |
| --- | --- | --- |
| `audio_speaker_get_volume` | 推荐 | 查询当前音量 |
| `audio_speaker_set_volume` | 推荐 | 设置 0–100 音量 |
| `ls.playback_control` | 推荐 | 使用 `{"intent":"STOP"}` 立即停止 TTS |
| `ls.built_in.set_emotion` | 可选 | 设置设备表情 |
| `ls.built_in.set_interaction_config` | 可选 | 更新交互配置 |
| `ls.built_in.switch_full_duplex_v2` | 可选 | 切换单双工 |
| `build_action_sequence` | 可选 | 执行机器人动作序列 |
| `voiceprint_enroll_capture` | 可选 | 采集声纹注册音频 |

`ls.playback_control` 如果被列入 `tools/list`，固件必须把 STOP 当成权威的播放器停止指令，不能只返回成功而继续播放。

## 12. 表情搜索接口

如果固件通过 HTTP 搜索表情：

```http
POST /v1/emoji/search
Authorization: Bearer <token>
Content-Type: application/json
```

请求：

```json
{"words":"开心"}
```

成功响应：

```json
{
  "code": 200,
  "data": {
    "results": [
      "https://gateway.example.com/v1/emoji/assets/happy.png"
    ]
  }
}
```

固件从 `data.results` 选择 URL 后直接 GET：

```http
GET /v1/emoji/assets/happy.png
```

资源响应：

```http
Content-Type: image/png
Cache-Control: public, max-age=3600
```

当前输出尺寸为 160×120 PNG。

搜索错误：

| HTTP | `error` | 含义 |
| --- | --- | --- |
| `400` | `invalid_words` | `words` 为空或请求非法 |
| `400` | `invalid_json` | JSON 后还有非法内容 |
| `401` | `invalid_token` | token 无效 |

## 13. 设备素材上传

用于照片、WAV 等设备素材：

```http
POST /v1/device/assets
Authorization: Bearer <token>
Content-Type: multipart/form-data; boundary=...
```

multipart 文件字段固定为：

```text
file
```

成功响应：

```json
{
  "statusCode": 0,
  "data": {
    "url": "https://..."
  }
}
```

约束：

- 整个请求最大 8 MiB。
- 文件不能为空。
- 应提供正确文件名和 part `Content-Type`。
- WAV 建议使用 `audio/wav`。
- 图片建议使用实际编码对应的 MIME 类型，如 `image/jpeg`。

错误：

| HTTP | 响应 | 含义 |
| --- | --- | --- |
| `400` | `{"statusCode":1,"message":"invalid_file"}` | 缺少/空文件或 multipart 非法 |
| `401` | `{"statusCode":1,"message":"invalid_token"}` | token 无效 |
| `502` | `{"statusCode":1,"message":"asset_upload_failed"}` | 云端素材服务失败 |

## 14. 可选的设备事件与状态上报

固件可以在控制通道发送外部主机消息。

### 14.1 事件

```json
{
  "type": "event",
  "data": {
    "type": "EVENT_EMOTION",
    "msg": "{\"name\":\"happy\",\"url\":\"https://...\"}"
  }
}
```

当前可识别的常用事件：

- `EVENT_IAT_UPDATE_TEXT`
- `EVENT_MCP`
- `EVENT_MCP_ACTION_RESULT`
- `EVENT_INTERACTIVE_MODE`
- `EVENT_EMOTION`
- `EVENT_PHOTO_URL`
- `EVENT_IMG`

### 14.2 状态

```json
{
  "type": "status",
  "data": {
    "type": "STATUS_SPEAKER_VOLUME",
    "value": "30"
  }
}
```

当前可识别：

- `STATUS_BODY_TRACK`
- `STATUS_BODY_COUNT`
- `STATUS_MIC_MUTE`
- `STATUS_SPEAKER_VOLUME`
- `STATUS_GESTURE`

### 14.3 应用层 ping

固件可选发送：

```json
{
  "type": "ping",
  "data": {
    "detail": {
      "nonce": "ping-001"
    }
  }
}
```

Gateway 返回：

```json
{
  "type": "pong",
  "data": {
    "nonce": "ping-001",
    "product_id": "<可信产品ID>",
    "device_id": "<可信云端设备ID>"
  }
}
```

应用层 ping 不能替代 WebSocket Ping/Pong control frame。

## 15. Gateway 下行通用消息

| `action` | 方向 | 含义 |
| --- | --- | --- |
| `connected` | Gateway → 固件 | 控制通道已建立 |
| `started` | Gateway → 固件 | `start` 已接受 |
| `finish` | Gateway → 固件 | 当前交互结束 |
| `vad` | Gateway → 固件 | VAD/可重试语音质量提示 |
| `result` | Gateway → 固件 | 兼容模式 ASR/TTS 结果 |
| `pcm_stream` | Gateway → 固件 | 直接 PCM 播放控制 |
| `mcp` | 双向 | 工具请求/响应 |
| `error` | Gateway → 固件 | 协议或云端错误 |

通用错误格式：

```json
{
  "action": "error",
  "code": "400",
  "message": "invalid aiui action"
}
```

常见 WebSocket 错误：

| `code` | `message` 示例 | 固件处理 |
| --- | --- | --- |
| `400` | `invalid external host message` | 检查外部主机 JSON |
| `400` | `invalid aiui action` | 检查 AIUI JSON |
| `400` | `unsupported aiui action` | 删除未知上行动作 |
| `400` | `invalid audio frame` | 检查空帧、奇数字节、编码 |
| `415` | `audio codec unsupported: ...` | 切换为 `raw` PCM16 |
| `502` | `agent request failed` | 本轮失败，可稍后重试 |
| `502` | `agent runtime error` | 云端暂不可用 |
| `502` | `agent run failed` | 本轮 Agent 处理失败 |

收到协议级 `400`/`415` 后不要继续原样发送同类错误帧。收到 `502` 时可以保持 WebSocket 在线并在用户下一轮重试。

### 15.1 待机引导语下发

待机引导语属于人设的设备展示配置。Consumer 保存 `persona.standby_prompts`，并在
Gateway 拉取设备运行时配置时投影为：

```json
{
  "standby_guidance": {
    "interval_ms": 5000,
    "prompts": [
      "#唤醒词#，你的梦想是什么",
      "#唤醒词#，今天想聊点什么"
    ]
  }
}
```

Gateway 在 AIUI 控制通道建立或人设配置刷新后，下发兼容现有 ARCS 固件的 `pushup`
消息：

```json
{
  "action": "result",
  "from": "pushup",
  "pushup": true,
  "data": {
    "sub": "theme",
    "mp_guide": {
      "role_config": {
        "image_url": ""
      }
    },
    "theme": {
      "frontend": {
        "banner": {
          "interval_ms": 5000,
          "resources": [
            {"text": "#唤醒词#，你的梦想是什么"}
          ]
        }
      }
    }
  }
}
```

协议约束：

- 最多 10 条；单条最多 40 个 Unicode 字符且 UTF-8 不超过 120 字节。
- 空列表回退为 `#唤醒词#，你的梦想是什么`，相同文本去重并保留原顺序。
- `#唤醒词#` 由固件展示层替换为当前唤醒词；Gateway 不随机生成文案。
- `sub` 与空的 `mp_guide` 是旧固件解析 `theme` 所需的兼容外壳；新固件应能独立处理
  `theme.frontend.banner`，不得把空二维码当作下载任务。
- 该消息仅更新运行时待机展示，不属于 OTA 资源，不修改设备身份、账号归属或固件分区。

## 16. 固件状态机建议

```mermaid
stateDiagram-v2
    [*] --> TimeSync
    TimeSync --> Authenticating
    Authenticating --> ControlConnecting: token 成功
    Authenticating --> Backoff: 鉴权服务暂不可用
    ControlConnecting --> ControlOnline: 收到 connected
    ControlOnline --> MediaConnecting
    MediaConnecting --> Ready: media upgrade 成功
    MediaConnecting --> MediaBackoff: media 失败
    MediaBackoff --> MediaConnecting: 控制仍在线
    Ready --> Capturing: 发送 start 并收到 started
    Capturing --> Ready: 发送 end
    Capturing --> Ready: 发送 cancel
    Ready --> Playing: 收到 pcm_stream start
    Playing --> Ready: end 后播放完成并回执
    Playing --> Ready: cancel 后停止并回执
    ControlOnline --> ControlConnecting: 控制断线且 token 有效
    Ready --> ControlConnecting: 控制断线且 token 有效
    ControlConnecting --> Authenticating: token 过期/401
    Backoff --> Authenticating
```

实现注意：

- 控制连接是会话主连接。
- 媒体连接是可独立恢复的数据连接。
- 不要在网络回调线程里阻塞执行耗时 MCP 动作或音频播放。
- 上行录音和下行播放使用独立环形缓冲。
- 每次重连清理旧的 `stream_id`、`delivery_id` 和 MCP pending 表。
- 播放终态回执和 MCP 响应应做幂等保护。

## 17. 最小联调验收清单

### 17.1 鉴权

- [ ] 设备完成时间同步。
- [ ] checksum 为 `md5(secret + deviceId + curtime)`。
- [ ] 能处理 token 过期和重新鉴权。
- [ ] 日志中不输出 secret、checksum 或完整 token。

### 17.2 连接

- [ ] 控制通道带 Bearer token。
- [ ] 收到 `connected` 后才建立媒体通道。
- [ ] 自动回复 WebSocket Pong。
- [ ] 媒体断线只重连媒体，不重启整机。
- [ ] 控制断线时清理媒体和旧播放状态。

### 17.3 上行音频

- [ ] `start.params.aue` 为 `raw`。
- [ ] PCM16、16 kHz、mono、little-endian。
- [ ] 推荐 20 ms/640 bytes binary frame。
- [ ] 收到 `started` 后才发 PCM。
- [ ] `end` 后不再发本轮 PCM。

### 17.4 下行播放

- [ ] 按下发 `format` 配置播放器。
- [ ] `prewarm` 不占用正式播放流。
- [ ] binary frame 按连续 PCM 消费。
- [ ] `end` 后排空缓冲再回 `completed`。
- [ ] `cancel` 后立即停止并在 5 秒内回终态。
- [ ] `started` 对应实际出声时间。

### 17.5 MCP

- [ ] 支持 `initialize`、`tools/list`、`tools/call`。
- [ ] 请求 `id` 原样返回。
- [ ] 同一个 `id` 不重复执行物理动作。
- [ ] `tools/list` 只声明真实可用工具。
- [ ] 参数非法、工具不存在、超时和忙状态返回不同错误码。

## 18. 一次完整会话示例

以下省略 HTTP upgrade 细节。

```text
固件 -> Gateway /v1/auth/tokens
Gateway -> 固件 token

固件 -> Gateway control WS /v1/interaction?... Authorization: Bearer token
Gateway -> 固件 control {"action":"connected"}

固件 -> Gateway media WS /v1/media Authorization: Bearer token

固件 -> Gateway control
{"action":"start","cid":"c1","rid":"r1","params":{"data_type":"audio","aue":"raw","fullduplex":true}}

Gateway -> 固件 control
{"action":"started","cid":"c1","rid":"r1"}

固件 -> Gateway media binary
[640 bytes PCM16]

固件 -> Gateway media binary
[640 bytes PCM16]

固件 -> Gateway control
{"action":"end","cid":"c1","rid":"r1"}

Gateway -> 固件 media
{"action":"pcm_stream","event":"start","stream_id":"s1","delivery_id":"d1","output_lane":3,"format":{"encoding":"PCM_S16LE","sample_rate_hz":24000,"channel_count":1,"bits_per_sample":16}}

Gateway -> 固件 media binary
[PCM16 chunk 1]

固件 -> Gateway media
{"action":"playback","delivery_id":"d1","state":"started","occurred_unix_ms":1785376800123}

Gateway -> 固件 media binary
[PCM16 chunk 2]

Gateway -> 固件 media
{"action":"pcm_stream","event":"end","stream_id":"s1","delivery_id":"d1"}

固件播放完缓冲

固件 -> Gateway media
{"action":"playback","delivery_id":"d1","state":"completed","occurred_unix_ms":1785376802456}
```

## 19. ARCS 固件 OTA 兼容保护接口

自定义 ARCS 固件应从当前环境的 token URL 取 origin，并在同一 Gateway 上请求下面两个路径，不要在固件中写死第三方 OTA 域名。

### 19.1 系统固件检查

```http
GET /v1/ota/packages
X-ProductID: <product-id>
X-DeviceID: <robot-device-id>
X-CurTime: <unix-seconds>
X-CheckSum: <md5(product-secret + device-id + unix-seconds)>
```

Gateway 会复用 token 接口的设备绑定、时间窗口和签名校验。当前 Gateway 不托管固件包，合法请求固定返回：

```json
{}
```

现有 ARCS OTA 客户端把缺少非空 `url` 的对象解释为“无可用更新”。

### 19.2 设备资源配置检查

```http
GET /external/device/configurations?product_id=<product-id>&device_id=<robot-device-id>&param=<base64-json>
```

`param` 可携带现有固件生成的 `firmware_info`。Gateway 先校验设备与产品绑定；配置
`DEVICE_GATEWAY_WAKE_WORD_RESOURCE_BASE_URL` 后，再使用服务端绑定记录中的可信
`product_id` 和 `device_id` 查询聆思资源配置。请求参数中的设备身份只用于和绑定记录比对，
不会直接传给上游。

Gateway 先从 Consumer 的可信内部配置读取平台缓存的 `data.wakeup_word` 和
`data.prompt_tone`。平台唤醒模型存在时不再请求聆思 configurations；尚未归档的历史配置才从
聆思响应中读取 `data.wakeup_word`。平台提示音存在时会覆盖厂商同名字段并移除单条 `greeting`；
只有尚未生成平台包的历史配置才兼容聆思的 `prompt_tone`/`greeting`。唤醒词资源名必须为
`wake_word.bin`、大小不超过 1536 KiB；完整提示音包
`prompt_tone` 不超过 tone 分区的 1 MiB；单条兼容应答语必须为不超过 32 KiB 的 MP3。
`wakeup_word` 中安全的 `sensitivity`、`source`、`updated_at` 元数据会一并保留，供
Consumer 异步角色资源应用流程判断云端资源是否已刷新；固件会忽略不认识的元数据字段。
三类资源都要求 32 位十六进制 MD5 和长度不超过 511 字节的 HTTP(S) URL。
`wakeup_word`、`prompt_tone` 和 `greeting` 下载地址只允许 `listenai.com`、`aliyuncs.com` 及其子域，
且不允许 URL userinfo。应用固件、表情和其他未知字段一律丢弃。合法响应示例：

```json
{
  "data": {
    "wakeup_word": {
      "text": "你好悟空",
      "resources": [
        {
          "name": "wake_word.bin",
          "url": "https://example.oss-cn-hangzhou.aliyuncs.com/wake_word.bin?...",
          "size": 1048576,
          "md5": "0123456789abcdef0123456789abcdef"
        }
      ]
    },
    "prompt_tone": {
      "url": "https://platform-resources.oss-cn-hangzhou.aliyuncs.com/prompt-tone/<fingerprint>.bin?...",
      "size": 338944,
      "md5": "fedcba9876543210fedcba9876543210"
    }
  }
}
```

平台 `wakeup_word` 是 Consumer 在全局模型缓存中按资源指纹复用的不可变对象，Gateway 获得短时
签名 URL 后直接覆盖聆思资源；缓存未命中时才由一台来源设备调用聆思生成并归档。平台
`prompt_tone` 是 Consumer 使用设备当前对话音色合成的完整 ROMFS，包含 000～004 号
唤醒应答和固定版本系统提示语。数据库只保存不可变对象 key、大小和 MD5；Consumer 在每次
Gateway 内部查询时生成短时 OSS URL，Gateway 不记录该 URL。平台包存在时，聆思只负责
`wake_word.bin`，不再负责任何可听提示音。

仅当平台包尚不存在时，Gateway 才保留旧资源兼容逻辑：有聆思 `prompt_tone` 时直接使用；
`prompt_tone` 和 `greeting` 都缺失时再用无 `param` 请求补单条 `greeting`，并要求回退前后的
唤醒词资源一致。

未配置资源地址时仍返回 `{"data":{}}`。聆思上游失败返回
`502 wake_word_resource_unavailable`；Consumer 平台资源查询失败或校验失败返回对应的
`consumer_resource_config_unavailable` / `invalid_wake_word_artifact`，且日志不记录带签名的 OSS URL。响应都带
`Cache-Control: no-store`。该接口是字段白名单适配器，不是厂商 OTA 响应的透明代理。
