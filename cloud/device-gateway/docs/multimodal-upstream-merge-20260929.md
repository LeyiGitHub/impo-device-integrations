# 多模态 Gateway 上游合并记录（2026-09-29）

## 范围

- 输入：`feature/multimodal-coordination-v2` 的 `1ccde7a`，远程
  `origin/codex/gateway-v2-cutover` 的 `991e613`。
- 输出：`feature/multimodal-coordination-v2-sync-20260929`；原分支不变。
- 重点文件：`internal/httpapi/agent_playback.go`、`easy_turn_v2.go`、
  `phase6_semantic_recall.go`、`phase6_gateway.go`、`session.go`、
  `internal/phase6/{types,coordinator}.go` 和 canonical wire 快照。
- 不做：不推送、不部署、不重启本地服务、不驱动机器人、不修改设备配置。

## 合并原则与协议

- 保留上游取消所有权原子校验和跨轮接纳修复。Locked 方法不自行解锁；
  本地取消、EasyTurn 插话、语义替换均在释放状态锁后取消旧句段动作，
  只处理旧 generation，不取消并发接纳的新计划。
- 保留多模态 lane、稳定 output_id、emoji 和动作绑定。
  `TextOutput.Final` 与 `ContinuePlayback` 分离，合成与物理播放器使用同一个
  封口结果；Quick bridge 仍不关闭整轮播放器。
- 保留上游产品客服模式和预览会话字段，同时保留原有调试状态。
- 新版连接初始化暴露一处测试夹具竞争：启动后修改 immutable
  `disableVoiceprint`。删除多余改写，断言现有禁用策略；不改变生产声纹行为。
- TTS 字段编号为 output_lane=8、optional final_sentence=9、output_id=10、
  emoji_expression=11。上游独立分支的 final_sentence=8 不兼容，禁止两套编号混搭。
  Agent 配套分支为 `feature/multimodal-coordination-sync-20260929`。
- 设备 message/schema 不因本次冲突处理新增字段；未应用数据库迁移。
  保留认证后的连接身份与原有日志脱敏边界。

## 验收

```sh
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts \
ARCS_MINI_ROOT=/Users/me/lifelike-os/arcs_mini_official \
GOWORK=off go test ./...
GOWORK=off go vet ./...
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts \
GOWORK=off go test -race ./internal/httpapi ./internal/phase6 \
  -run 'Test(Merged|Phase6|Sentence|SpeechBoundary|Emoji|EasyTurnV2)' -count=1
```

重点回归：`TestMergedSpeechWireFieldNumbers` 固定协议编号及 optional presence；
`TestMergedInterruptPathsCancelSentenceButPreserveNewGeneration` 验证三个取消入口；
原有 Quick/Main、流式连续播放、emoji、同连接插话—待机—唤醒测试保留。
Go 测试与真实设备表现是两层验收：本次不部署，未进行真机复测。

结果：完整 Go 测试、vet 和上述专项 race 检查通过。Agent 合并提交为
`fddd22a9bbcbe54c14bf135ce2d3169c60a59084`；其 Gateway/common/affective proto
与之前固定的 canonical 快照源完全相同，因此保留生成文件与校验和，仅更新来源提交。
