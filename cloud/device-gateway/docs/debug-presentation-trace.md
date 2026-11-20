# 句段意图链路只读调试视图（开发环境）

输入：已认证且在线的 Control 会话 ID。输出：该会话最近 96 条意图/调度/设备执行元数据。涉及 `internal/httpapi/debug_presentation.go`、Runtime 输出接入、句段下发及执行回执入口；不改变生产设备协议、动作选择、数据库或执行门禁。

`GET /debug/agent/presentation?session_id=<当前会话>` 仅在开发环境且设置 `DEVICE_GATEWAY_DEBUG_TOKEN` 时可用，沿用 `X-Debug-Token`。必须显式传入会话 ID；其他会话、离线会话、无 MCP 的会话均拒绝。服务端只从认证后的 Session 取 tenant/device，不相信查询参数中的设备身份。重连产生新 Session，旧会话的内存记录不出现在新会话中。

响应为 `session_id`、`tenant_id`、`device_id` 与 `events`。每个事件只有时间、`client_turn_id`/Run/segment/delivery/command/cue 身份和以下阶段元数据：

- `runtime_output`：Runtime 输出携带的 `intent`、`action_constraint`、屏幕表情及 lane。`NONE` 是明确无句段动作；字段缺失是未携带句段意图，不等同模型判断为 NONE。
- `schedule_sent`：Gateway 已将 schedule 写入原 Control WebSocket；不代表设备接纳、动作完成或用户观察到。
- `schedule_not_sent`：Gateway 决定不下发及其原因码。若完全没有该阶段，页面只说“未观察到”，不能推断原因。
- `schedule_unconfirmed`：写入 Control 时发生非确定错误，不能据此断言设备没有收到。
- `media_start_failed`：对应音频开始事件写入失败。
- `device_execution`：原 Control 收到设备的 cue 执行回执及存储 ACK 状态。`COMPLETED` 是设备报告，不由页面推断物理视觉效果。

记录只保存在 Session 内存中，按 96 条截断；不记录用户输入、回复正文、音频、密钥或原始协议 payload。调试令牌未启用时也不采集。页面的 Reachy 视图经本机反向代理固定绑定另一台设备，只有 GET；不能从浏览器指定 tenant/device，也不能从此入口触发设备命令。

## 聊天正文与动作证据合并展示

新增 `GET /debug/agent/presentation-chat?session_id=<当前会话>`，与上面的元数据接口分离；只在开发环境、持有同一个调试令牌且指定当前已认证在线 Session 时可读。Gateway 用认证 Session 的 device ID 和 Session ID 查询 Runtime 已有的只读聊天历史投影，只返回当前连接最多 24 条 `user`/`assistant` 文本消息及 `run_id`、`client_turn_id`、时间、`partial`；每条正文最多 1500 字符。不返回其他会话列表、工具内容、音频或凭据，也不建立新的持久存储。上游返回的设备/会话作用域不一致即拒绝。Runtime 历史不可用时返回错误，页面明确显示未知，动作事件仍可单独展示。

页面以 `run_id`（或 `client_turn_id`）将消息和上述事件关联成聊天轮次；Agent 历史正文只表示已生成/写入历史，不证明下行播放完成。`schedule_sent` 只证明 Control 写入；`device_execution` 只证明设备报告。当前页刚提交的文字在历史投影出现前仅保存在浏览器内存并标记等待，重载页面不保留。此接口是开发诊断 API，不更改设备协议、Runtime 协议、数据库或生产聊天服务。

验收命令：

```sh
GOWORK=off go test ./internal/httpapi -run 'TestDebugPresentation|TestSentence' -count=1
GOWORK=off go test ./internal/httpapi -race -run TestDebugPresentation -count=1
```

真机验收须另行核对实际意图、schedule、设备回执及可见动作；此页面不替代用户观察和物理播放证据。
