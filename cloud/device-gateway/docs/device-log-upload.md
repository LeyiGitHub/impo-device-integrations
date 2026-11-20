# 设备日志上传到 SLS

Gateway 通过设备 MCP 工具 `ls.built_in.upload_log` 按需回收设备日志。调用方不需要生成或传递
`upload_url`：Gateway 会创建一个三分钟有效的一次性接收地址，将它下发给在线设备，并把设备
上传的 UTF-8 文本按 32 KB 分片写入结构化日志。ACK 上的 `AliyunLogConfig` 会继续将这些
stdout JSON 日志采集到 `dev-device-gateway` Logstore。

## 触发接口

```http
POST /internal/consumer/v1/devices/{deviceId}/log-uploads
X-Internal-Token: <internal-token>
Content-Type: application/json

{
  "command_id": "device-log-20260820-001"
}
```

`command_id` 必须全局稳定且不超过 160 字节。重复业务请求应复用相同的 `command_id`，避免
重复触发物理设备动作。接口同步等待设备 MCP 终态，最长 130 秒。

成功响应示例：

```json
{
  "upload_id": "device_log_...",
  "command_id": "device-log-20260820-001",
  "device_id": "device-001",
  "session_id": "session_...",
  "status": "ack_success",
  "result": {
    "mcp": {
      "content": [{"type": "text", "text": "日志上传成功。"}],
      "isError": false
    }
  },
  "sls_event": "device_gateway.device_log.chunk"
}
```

## SLS 日志

日志分片事件名为 `device_gateway.device_log.chunk`，关键字段如下：

- `tenant_id`、`product_id`、`device_id`、`robot_device_id`、`session_id`
- `upload_id`、`command_id`
- `chunk_index`、`chunk_count`、`chunk_bytes`
- `log_sha256`、`device_log_text`

整包接收完成后还会写入 `device_gateway.device_log.uploaded` 汇总事件。可用以下条件查询：

```text
event: device_gateway.device_log.chunk and device_id: device-001
```

一次上传最多接收 512 KB，只接受 `text/plain` 合法 UTF-8。上传票据使用随机 token，成功后
立即失效；Gateway 的应用日志和访问日志均不记录 token 或完整上传 URL。固件自身日志中若
包含收到的 MCP URL，Gateway 也会在写入 SLS 前将该 ticket 精确替换为
`[redacted-upload-ticket]`。
