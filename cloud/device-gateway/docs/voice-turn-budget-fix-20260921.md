# 语音整轮时限修复（2026-09-21）

## 范围与契约

- 输入：语义句尾判定后的 final ASR，以及兼容语音 final transcript。
- 输出：整轮回答统一由 `processPhase6FinalASR` 的 `TurnTimeout` 管理，默认 90 秒；不再继承入口误套的短 RPC/连接时限。
- 文件：`internal/httpapi/phase6_semantic_eou.go`、`internal/httpapi/agent_events.go`、`internal/httpapi/phase6_voice_turn_timeout_test.go` 及验收记录。
- 协议字段、数据库、ACK/NACK、批次与设备身份规则均不变。继续使用认证后的连接身份。
- 不做：不改 Runtime、LLM Gateway、固件、3 分钟待机策略，不取消过期批次隔离，不延长动作回执等待，不推送远程。

## 原因与修复

语音接纳入口以 `RequestTimeout`（默认 5 秒）创建父 context，再调用整轮流式处理。
内层 90 秒不能延长父 context，导致模型、TTS 或终态持久化仍在处理时被取消。
兼容 final transcript 入口也把 `AgentRuntime.DialTimeout` 用作整轮父 deadline。
两个入口现在传递 Session context，由已有整轮处理函数统一施加 `TurnTimeout`。
单次依赖调用保留原短时限；新语音替换、父取消及更短父 deadline 仍有效。
这里限制的是整轮处理墙钟时间，不是音频时长。

## 验证

修复前，新增真实语音接纳路径测试中 5.2 秒模拟处理在 5.0 秒收到
`context deadline exceeded`；兼容入口也复现继承短连接时限。
修复后以下六项通过：

1. 语义 EOU 入口：5 秒短时限下，5.2 秒模拟处理完整结束。
2. 整轮时限到期仍取消。
3. 默认 90 秒生效，显式父取消可传播。
4. 更短的显式父 deadline 不被延长。
5. 新语音替换已接纳 Run 时立即取消本地处理，不等待整轮到期。
6. 兼容 transcript 入口不继承连接时限。

```sh
go test -race ./internal/httpapi -run 'TestVoiceTurnBudget|TestPhase6.*(Recall|Supersed|Cancel|Stop|Idle)' -count=1 -timeout=90s
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts ARCS_MINI_ROOT=/Users/me/lifelike-os/arcs_mini_official go test ./...
```

两条命令通过。最初沙箱内运行因端口监听和编译缓存权限受限失败，授权运行后通过；
测试夹具曾在启动后台 worker 后修改 Session context，已改为不修改该共享 context，race 检查通过。
测试使用模拟协调器，不等同于真实模型、音频下发和真人听感验收。

## 部署与剩余验收

已于本地部署，仅替换 Gateway：PID `5359` → `6813`，二进制
`/private/tmp/multimodal-v2-build.L8gLO2/device-gateway-voice-budget-20260921`。
Gateway `28080/readyz` 与 Runtime `19084/readyz` 均返回 HTTP 200。
Runtime PID `3439`、LLM Gateway PID `58407` 均未改变，未刷机。
Arcs Mini `f17c0a1a3037d2ad` 自动重连，调试界面状态 `online=true`，新 Session 为
`sess_1789978246382941000_6`。上一 Gateway 二进制和配置保留用于回退。

最终版本的真实语音“长回复 → 插话 → 下一问 → 待机再唤醒”和真实工具续答仍需补验；
不要求用户为了本次修复保持 3 分钟静默。
