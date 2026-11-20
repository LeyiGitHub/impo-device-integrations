# 多模态迁移剩余验收（2026-09-21）

## 本轮范围

输入：本地 Gateway `6bd8bf5` 修复版本（PID 5359）、未变更的 Runtime PID 3439，
Arcs Mini `f17c0a1a3037d2ad`。输出：剩余验收的通过、失败与未验证边界。
仅新增本记录；不修改协议、数据库、部署配置、固件或唤醒灵敏度，不重启服务。
设备身份仍取连接认证上下文。记录不含凭据；数据库查询限指定设备、租户和 Run。

## 结果

| 项目 | 结论 | 证据边界 |
| --- | --- | --- |
| 媒体/控制重连、旧播放隔离、待机再唤醒 | 自动回归通过 | Go 集成测试及 race，不等于最终版真人插话通过 |
| Runtime 工具与续答、句段处理 | 自动回归通过 | 模拟依赖测试，不代替真实工具执行 |
| 真机音频上行 | 已恢复 | 当前会话持续收到 PCM 和语音识别事件 |
| 真机 180 秒自动待机 | 未验证 | 持续有识别文本和回复，没有完整静默窗口；保持原配置，不要求用户强行保持安静 |
| 真机文字工具续答 | 未验证 | 被新语音替换，尚未调用工具 |
| 真实语音完整链路 | 未通过 | 语音入口仍对整轮继承 5 秒 RequestTimeout；非环境噪声可解释的问题 |

## 文字工具试验

- 会话：`sess_1789976275137167000_6`。
- 15:46:32，通过既有 `/debug/agent/turn` 请求实际查询北京当天的天气并用两句话回答。
- 客户端 Turn：`agent_turn_1789976792757303000_8237`。
- Runtime Run：`run_005f034ef0c402041c2bc1da1a463e2a`。
- 约 2.1 秒后 Gateway 记录取消；Runtime 序号 32 `run.terminal` 为
  `CANCELLED / NEW_SPEECH_SUPERSEDES_TURN`，仅有 Quick 输出，未出现 `tool.requested`。
- 后续 `playback.terminal` 为 `ACTION_STATUS_CANCELLED`。不能计为工具成功或工具失败。
- 私有采证文件：`/private/tmp/multimodal-v2-live-20260921.9AzhqD/remaining-tool-20260921.json`。

## 发现的语音时限遗漏

后续状态：该缺口已修复并通过自动回归，见 [语音整轮时限修复](voice-turn-budget-fix-20260921.md)。
下文保留本次验收当时的失败证据，不代表后续修复版本仍存在该 5 秒父时限；真实语音最终验收尚未因此自动通过。

`internal/httpapi/phase6_semantic_eou.go` 的语音接纳路径在调用
`processPhase6FinalASR(ctx, input)` 前，仍以 `Phase6Gateway.RequestTimeout`
创建父 context；默认 5 秒。内层即使设置 90 秒 TurnTimeout，也不能延长父 context。
文字调试直接传 Session context，不经过此 5 秒限制，因此文字验收无法覆盖该缺口。

同一设备会话多次在约 5000 毫秒报 `begin phase6 surface transaction: context deadline exceeded`
或 terminal transaction 超时；15:46:53 的语音 Turn 耗时 5001 毫秒。
只读检查本地 Gateway 数据库连接当时均为 Sleep，没有发现正在等待锁的数据库请求；
错误显示在持久化入口并不意味着已经证实数据库慢。

下一步应修正语音整轮 context 的归属，保留单次查询/取消 RPC 的短超时、父取消传播和旧批次隔离；
补充“真实语音入口 + 回复超过短 RPC 时限”的定向回归。本轮是验收，没有顺带修改这一生产路径。

## 命令与诊断报告

```sh
go test -race ./internal/httpapi -run 'TestMediaRecovery|TestPCMStreamControlFallbackFencesActiveDeliveryAcrossReconnect|TestPCMStreamDoesNotReplayFailedRunAfterMediaReconnect|TestCoordinatorDoesNotReopenFailedRunAfterMediaRecovery|TestPhase6Idle' -count=1 -timeout=90s
# agent-split-temp/agent-runtime-service
GOWORK=off go test ./internal/integration/llmgateway ./internal/transport/grpc -run 'Test.*(Tool|Continuation|Speech|Presentation)' -count=1 -timeout=90s
# agent-split-temp
make diagnose CASE=REG-PRESENTATION-001 LAYERS=all
```

前两项通过。标准诊断 Run `20260921T074449-7362c9c7` 为 `UNEVALUABLE`，
0 executed / 0 live / 0 business E2E validated，不计作端到端通过。
