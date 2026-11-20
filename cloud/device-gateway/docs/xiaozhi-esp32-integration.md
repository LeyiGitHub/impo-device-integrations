# Xiaozhi ESP32 接入 Device Gateway

## 范围

本接入层兼容 `xiaozhi-esp32` WebSocket 协议 v1，并复用 Device Gateway
已有的设备鉴权、会话、Agent Runtime、MCP command ledger 和可观测性链路。

第一版不提供匿名 OTA/激活服务，也不修改固件升级策略。WebSocket URL 和
短期 token 必须由可信的设备开通/OTA 服务下发。

非生产环境可同时设置 `DEVICE_GATEWAY_XIAOZHI_OTA_BOOTSTRAP_ENABLED=true`
和 `DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN`，显式启用
`/xiaozhi/ota/?bootstrap=...` 调试入口。该入口仍要求 `Device-Id` 已登记，
prod 环境始终不会注册该路由。

## 连接入口与身份

```text
wss://<gateway-host>/xiaozhi/v1/ws
```

连接请求必须包含：

```http
Authorization: Bearer <device-gateway-signed-token>
Protocol-Version: 1
Device-Id: <device-mac>
Client-Id: <firmware-generated-uuid>
```

平台设备注册时，应把固件 `SystemInfo::GetMacAddress()` 的规范值登记为
`robot_device_id`。Gateway 验证签名 token 后，将 `Device-Id` 与 token
中的 `robot_device_id` 做不区分大小写的相等校验。连接上下文中的
`tenant_id`、`product_id`、`device_id` 和 `robot_device_id` 只取自签名
token，不取自设备 JSON 或普通请求头。

`Client-Id` 仅保留为协议兼容字段，不参与授权。

## Hello 与音频协议

设备首先发送：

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

Gateway 返回：

```json
{
  "type": "hello",
  "version": 1,
  "transport": "websocket",
  "session_id": "<trusted-gateway-session-id>",
  "audio_params": {
    "format": "opus",
    "sample_rate": 24000,
    "channels": 1,
    "frame_duration": 60
  }
}
```

随后：

- `listen/start` 开启采集；`manual` 映射为单轮，`auto`/`realtime` 映射为连续会话。
- 每个设备二进制 WebSocket frame 是一个 16 kHz、单声道 Opus packet。
- Gateway 解码成 PCM16 后送入现有 Agent Runtime 音频流。
- 接受的 ASR 文本以 `{"type":"stt","text":"..."}` 发回设备。
- Gateway 除标准 WebSocket Ping 外，每 30 秒发送一次
  `{"type":"ping","session_id":"..."}` 数据帧。该帧用于刷新固件的
  120 秒应用层通道计时，不改变设备会话状态。
- TTS 按 `tts/start`、`tts/sentence_start`、一个或多个 24 kHz Opus
  二进制 frame、`tts/stop` 的顺序发回。一个回复内的多个分句共享同一条
  60ms 发包时间线，仅首个分句预缓冲。非最终分句末尾插入一个 60ms
  静音 Opus frame，作为接近 50ms 的稳定句间停顿；最终分句合成失败也
  必须发送 `tts/stop`，避免设备停留在 speaking 状态。
- `abort` 停止当前采集和 Agent turn，并向设备发送 `tts/stop`。

## MCP

设备在 hello 中声明 `features.mcp=true` 后，Gateway 使用小智固件支持的
JSON-RPC 2.0 envelope：

```json
{
  "type": "mcp",
  "session_id": "<session-id>",
  "payload": {
    "jsonrpc": "2.0",
    "id": "<command-id>",
    "method": "tools/call",
    "params": {"name": "tool.name", "arguments": {}}
  }
}
```

`id` 直接复用 Gateway 的 `command_id`，因此设备重试不会生成第二次物理
动作。回复仍进入已有 ACK/NACK command ledger。

## 固件配置

开源固件在 OTA 检查响应的 `websocket` 对象中读取并持久化：

```json
{
  "websocket": {
    "url": "wss://<gateway-host>/xiaozhi/v1/ws",
    "token": "<device-gateway-signed-token>",
    "version": 1
  }
}
```

固件会自动为不含空格的 token 添加 `Bearer ` 前缀。Gateway token 默认是
短期凭据；OTA/开通服务应在设备启动或 token 失效前刷新，不能把签名密钥
或设备 secret 编进固件，也不应依赖
`DEVICE_GATEWAY_ACCEPT_EXPIRED_ROBOT_TOKENS` 作为生产续期方案。

## 构建和验收

Gateway 需要 CGO 和 libopus。生产 Dockerfile 已安装 `opus-dev`（构建）
和 `opus`（运行）。本地验证：

```bash
make verify
```

重点测试覆盖：

- 错误 `Device-Id` 无法建立会话；
- hello 参数和输出采样率；
- 16 kHz Opus 上行解码；
- MCP JSON-RPC command_id/ACK；
- 24 kHz TTS PCM 到 Opus 二进制 frame。

真机冒烟时应检查结构化日志事件：

```text
device_gateway.xiaozhi.hello_completed
device_gateway.xiaozhi.listen_started
device_gateway.audio.accepted_summary
device_gateway.xiaozhi.tts_delivered
```

日志包含认证后的 tenant/device/session/trace 字段，但不记录 token、设备
secret 或原始音频。
