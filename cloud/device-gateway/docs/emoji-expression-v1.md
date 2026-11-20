# Main emoji 表现接入

> 2026-09-24 后续部署：本机 `28080` 已开启 emoji 模式，Runtime `0028` 与 Gateway `0009` 已应用到本地验收库。
> Reachy 实测两次 `🎉 → CELEBRATE` 接纳/下发，9 段设备播放完成；两次动作均被本地姿态保护取消，未通过动作完成验收。
> 下文未部署说明保留为实现批次历史。最新记录位于相邻 Agent 仓库
> `architecture/multimodal-emoji-deployment-acceptance-20260924.md`。未刷设备、未推送远程。

协议：`emoji-expression.v1`；仅与支持可选 `TtsSynthesisRequest.emoji_expression`
的 Runtime 协商，设备仍使用原句段 schedule/execution 协议。

开启条件：既有 cutover 与句段表达开关通过，设备公告完整语义能力，
持久化 store 支持 `EmojiClaimStore`。新增开关默认关闭：

```text
DEVICE_GATEWAY_PHASE6_EMOJI_EXPRESSION_ENABLED=true
```

文件配置等价于 `phase6_gateway.emoji_expression_enabled=true`，环境变量优先。
开启前需应用 `0009_emoji_run_claim` 及 Runtime 的 `0028_speech_projection`；
本次仅在隔离测试库验证，尚未修改业务库或运行服务。

Gateway 按冻结映射 v1 将 👍/👋/🙏/🤗/🎉 映射到
AFFIRM/GREET/THANK/COMFORT/CELEBRATE；仅公告设备实际支持的交集。
新模式下不接受情绪分支的离散动作。每个 Run 首个有效 Main 候选原子认领一次；
无标记、禁止、Quick、未知版本、过期、不支持均不认领；认领后的失败不退名额。
同候选重放沿用原始身份，真正是否能再次写设备仍由原执行账本裁决。

新增日志 `device_gateway.phase6.emoji` 的 `reason_code` 区分缺省、禁止、
过期、不支持、接纳、名额耗尽和持久化失败，并带租户/设备/会话/Run/trace/句段。
`emoji_admitted` 只是服务端准入，不代表设备执行成功。

验证：设置 `AGENT_CONTRACTS_ROOT` 为实际 contracts 目录，运行
`GOWORK=off go test ./... -count=1`、`GOWORK=off go vet ./...`。
新增 emoji 并发竞态、模拟句段绑定和隔离 MySQL 重开/栅栏测试通过；
物理动作、真实语音及真实模型触发率须部署后另验。未改设备、未部署、未推送。
