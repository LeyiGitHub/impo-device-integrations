# 多模态迁移出口边界修复

输入：当前 V2 cutover 的 Quick/Main 语音及句段表达。输出：保留流式换段边界、分离整轮预算、编码固件能解析的计划。涉及 config、phase6 coordinator/types/DTO、HTTP canonical adapter、sentence_device 和相应测试。无数据库 schema 变更；不刷机、不修改 LLM Gateway，不推送。

## 协议与配置

- canonical TTS 新增 `output_lane`、optional `final_sentence` 与稳定 `output_id`。缺失 final 按旧独立段 true 处理；明确 false 不得覆盖成 true。Quick bridge 的逻辑 final 不关闭物理播放器。同一正文跨句段保留 output_id，不能因 delivery/segment 变化误取消已开始动作；不跨 run/output 继承。
- 新配置 `phase6_gateway.turn_timeout_seconds` / `DEVICE_GATEWAY_PHASE6_TURN_TIMEOUT_SECONDS`，默认 90 秒，仅整轮模型/工具/TTS 流程。原 request_timeout_seconds 默认 5 秒用于单次请求/取消/查询，Speech Identity 也有独立该预算。TTS 使用每段绝对截止时间（最多 30 秒），父上下文取消/更短 deadline 优先。
- 语义动作绝对期限由 Runtime 当前轮次决定，不再与即时情绪 TTL 混用；Gateway 原样保存并校验，队列/重试/重连不能续期，不放行旧代音频。
- 设备 schedule 的 EXPRESSION cue 必须带 `hold_ms=3000`、`handoff_policy=HOLD_UNTIL_NEXT_SEGMENT`；MOTION 不带。此次恢复固件原有要求，不改变设备协议。旧冻结命令原指纹仍可核验，仅用于审计，不能重新下发。

## 验收

```sh
export AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts
export ARCS_MINI_ROOT=/Users/me/lifelike-os/arcs_mini_official
GOWORK=off go test ./...
GOWORK=off go test -race ./internal/phase6 ./internal/httpapi -run 'TestSentence|TestSpeechBoundary|TestPhase6.*(Speech|Streaming|Cancel|Barge|Standby|Wake|Generation)|TestDevicePCMFinal'
GOWORK=off go vet ./...
```

上述测试通过；固件解码器测试实际编译仓库 C parser，验证旧缺字段计划拒绝、新计划接受。MySQL 条件集成测试未配置专属 DSN 时仍 skip，不把跳过算通过。自动诊断缺真实适配器仍 UNEVALUABLE。

完整人工触发真机证据记录于 Agent workspace `architecture/multimodal-boundary-fixes-20260921.md`。首次三轮播放闭环，但曾出现模型点头漏标和表情字段缺失；不把合成完成/数据库 claim 当作设备动作完成。没有真人观察时只报告设备回执事实。

最终版本同一 Arcs Mini 会话 `sess_1789973294606502000_6`：三轮分别 2/2/6 项独立 delivery 全部播放完成；禁止动作无 MOTION；长回复 `run_2e1287084253f7c6f4ca0f3fa4016810` 的 AFFIRM/NOD 返回 STARTED→COMPLETED，Gateway 5346ms 完成，正常换段不再误取消动作。短回复一轮被模型漏标 NONE，点头用例仍不通过，按既有要求保留 TODO。没有修改禁止旧 generation/epoch 的校验。

本机当前部署 Gateway PID 3420、Runtime PID 3439，旧二进制与私有配置留作回退；未更改固件、其他依赖、生产环境或数据库 schema。原有未提交验收记录保留，不混入本批代码提交。未推送远程。
