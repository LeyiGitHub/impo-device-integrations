# 句段表达迁移收尾（2026-09-21）

> 最新本地部署状态：已切换至 V2 并连接 Arcs Mini；真实 Control 配置已发布。但11:52、11:56两轮文本真机测试均出现 `STALE_PLAYER_OWNERSHIP` 播放失败及 `sentence_expression_expired` 动作过期，**尚未通过产品验收**。旧文本控制台还有 accepted 响应缺少 client_turn_id 的兼容问题。完整证据见同级 Agent 工作区 `architecture/multimodal-local-deployment-20260921.md`。下文“未部署”为此前代码收尾批次的历史状态。

> 12:06补充：追加三轮文本测试后累计五轮。短回答两轮有真实播放完成回执，但Quick/Main重复相同内容；三句回复仍换段失败。点头请求的原始意图为NONE：Runtime强制JSONSchema，但真实judge.fast候选不支持，预检返回UNSUPPORTED_CAPABILITY。不能把该问题仅归因于动作派发过期；修复前仍不算产品验收通过。

## 任务边界

- 输入：Runtime 并行情绪判断产生的 sentence-expression.v1、真实 TTS 句段、认证连接能力及设备 execution。
- 输出：持久异步表现交接、表情与动作联合 schedule、原连接取消、可靠 terminal/outbox 和显式启用配置。
- 文件：internal/phase6 的句段契约/存储/队列，internal/httpapi 的出口/能力/生命周期，internal/config，相关测试与本文。
- 协议：沿用 presentation schedule v2、execution v4、semantic-intents.v3；补齐 EXPRESSION cue；不增加 Main 标签，不区分屏幕替代或实体动作。
- 验收：GOWORK=off go test ./...；go test -race ./internal/phase6 ./internal/httpapi ./internal/robot ./internal/ws；go vet ./...；独立 MySQL 的 TestMySQLSentence。
- 不做：不迁入其他分支、不更改 LLM Gateway、不修改固件、不关闭旧批次隔离、不擅自重启现有服务、不推送、不对共享开发库应用迁移。代码验收与真机验收分别记录。

## 实现

1. 新 profile 不进入旧表现队列的 1.5 秒执行预算。持久 handoff 接纳后即可 ACK Runtime delivery；不等待设备动作，也不提前生成 UNEVALUABLE 终态。无音频的独立 presentation 不派发动作。
2. 真实媒体 start 前必须持久保存原 Scope（含 tenant、subject、trace）、原 capability snapshot 身份及句段绑定，然后一次性 claim schedule。进程在发送后、Runtime 交接前退出，也不会丢失原执行归属。恢复只补报，不重发。
3. schedule v2 同时承载 MOTION 和 EXPRESSION；动作仍是意图及可选明确约束，表情用原 ScreenExpression 的语义值，不转换为 UI/电机实现。NONE 可有表情，但不凭情绪补造动作。联合计划最多两个 cue，全部关闭后才汇总；失败优先于取消、跳过、完成。
4. execution v4 原始事件保持 tenant/device/session、原命令、原 owner 和连续序号校验。表情或动作先结束不会提前清除另一 cue 的取消跟踪。未知、丢失回执不冒充完成。
5. 新增 `0008_sentence_handoff`：保存异步责任与冻结终态。后台每秒扫描待处理责任，与原 command/execution 汇总，将 terminal 与现有 Runtime outbox 在同一事务提交；多工作进程用行锁与 SKIP LOCKED 隔离。无完整回执，在原意图有效期/初始交接时刻中较晚者加 20 秒后生成 `UNEVALUABLE / sentence_execution_receipt_timeout`。20 秒是 3 秒等音频、15 秒计划上限、2 秒回执余量，不延长派发有效期，不影响语音继续。
6. 历史回执只在持久原归属内汇总，不推进当前连接门限；新连接不能借历史回执授权动作。已发布 UNKNOWN/不可评估的终态不因迟到事实重开；迟到原始事实仍可查询。
7. 插话/待机沿原 playback generation 入口取消；补齐 recall、新输入替代、媒体失败/断连/替换、Control 替换/断连、逻辑会话更换及 shutdown。PLAN cancel 仅写原 Control；writer busy 最多额外重试四次，持续拥塞关闭原连接促使设备撤销。不会向新连接补发旧 cancel；进程恢复不重试已失效的旧连接取消，依靠设备 context invalidation 和原计划寿命收敛。
8. 新模式排除带 `lifelike.presentation` 元数据的旧表现 MCP 工具，避免 Main 与并行判断重复驱动表现；普通工具仍暴露，保留真实 MCP catalog version，能力差异体现在独立 snapshot ID/hash。新增模式不走 emotion-to-motion 或正文关键词兜底。

## 启用与兼容

- 配置文件：`phase6_gateway.sentence_expression_enabled`；环境变量：`DEVICE_GATEWAY_PHASE6_SENTENCE_EXPRESSION_ENABLED=true`。默认 false，非法布尔值报错，env 覆盖文件。
- 只在 `phase6_gateway.mode=cutover` 生效；shadow/disabled 不启用新出口。
- 还必须有持久 handoff/command 存储、voice_state、PCM stream 与独立 Media 协议，以及当前 Control/Media 连接。
- 设备需提供 semantic-intents.v3：四个意图、三个动作约束、八种现有表情、segment_identity、unified_cancel 和至少两个 cue 的容量。部分能力不公告新 profile。
- Runtime 仍使用原并行情绪判断调用，Main 正文不混标签。冻结的原 Run snapshot 必须确实包含完整新能力卡，不能仅凭当前设备在线追认旧 Run 的权限。
- 编码仍通过共同 PCM/Opus 媒体出口；非协商/非流式特殊入口不取得新 schedule 权限。没选用新模式的旧客户端保留既有链路。
- 原 0006/0007 不修改；新增 0008。当前启动流程会应用版本化 MySQL 迁移，所以部署前必须确认目标库并备份/评审；本轮仅在独立临时库应用，不触碰共享开发库。
- 回滚代码启用状态：设置开关 false 并按批准的部署流程重启；保留新表，后台继续补报已有 handoff。不能删除表或降低旧批次门限。

## 验收范围

2026-09-21 最终复跑结果：下列 Gateway 全量、race、vet、五项独立 MySQL/协议集成测试，以及 Agent Runtime 全量与 vet **均通过**；Gateway 构建成功。临时构建产物位于 `/private/tmp/multimodal-v2-build.L8gLO2/device-gateway`，未替换运行中的服务。

- Gateway 全量测试、phase6/httpapi/robot/ws race、全模块 vet。
- 独立 MySQL：绑定、命令/回执重放、跨租户拒绝、联合 cue 等待、多工作进程原子终态与 outbox、重开连接恢复、丢失回执不可评估。
- 协议闭环测试 `TestMySQLSentenceProtocolScheduleReceiptRestartAndRuntimeOutbox`：loopback Control/Media → schedule/start → execution/ACK → 重开存储 → canonical Runtime gRPC。设备与 Runtime 是测试替身，不能作为物理播放证据。
- `TestSentenceSameConnectionBargeStandbyWakeKeepsOldFence`：不更换 Control/Media，经过插话、下一问、待机和唤醒，验证新批次正常下发，旧批次仍被阻止。它不验证真实麦克风、语义识别或扬声器。
- Agent Runtime 全量测试回归；Agent Go 实现沿用已提交的 `6e3a266`，本轮无新增模型调用或源代码改动。
- Agent `make diagnose CASE=REG-PRESENTATION-001 LAYERS=semantic,integration,e2e_device` 报告 Run `20260921T024153-c1acadbe` 为 **UNEVALUABLE**：0 live / 0 business E2E。不能将此诊断命令成功当成真实验收通过。

复验命令（`DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN` 必须指向专用可丢弃测试库；测试会创建表并写入测试记录）：

```sh
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts GOWORK=off go test ./...
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts GOWORK=off go test -race ./internal/phase6 ./internal/httpapi ./internal/robot ./internal/ws
GOWORK=off go vet ./...
GOWORK=off go test -race -p 1 ./internal/phase6 ./internal/httpapi -run TestMySQLSentence -count=1 -v
GOWORK=off go build ./cmd/device-gateway
```

## 部署后仍需真人/真机验收

代码与自动化协议验证不等同于产品验收。尚未部署、不推送、不刷机、不切换现有设备连接。真实模型动作遵循、实际数据库延迟下的 schedule 接纳、物理播放及以下完整链路仍需在独立/获准部署环境验证：

正常回答及表情/明确点头 → 播放中真实插话 → 下一问不续旧话题 → 待机 → 同连接再唤醒 → 新问题完整出声；同时比对原 command/plan、句段、execution 和实际播放。不开启真实新模式前，不得称完整迁移验收通过。

## 提交说明

- 协议：沿用现有 protobuf 与设备 wire 版本，补齐联合 cue；本地 TerminalRecord 增加可选 OriginalScope，旧持久记录兼容；既有冻结绑定/命令新增字段采用 omitempty，未改变旧空字段记录的指纹。
- 数据库：新增 0008 handoff 表；原表不破坏、不清理历史记录。
- 安全/隐私：设备身份来自认证连接，Scope 来自受信 Runtime 关联；不持久正文、音频或凭据；不让回执改变执行权限。
