# V2 句段表达迁移记录

最新检查点（2026-09-21）：收尾批已补齐持久异步交接、联合表情/动作、取消入口、终态/outbox 恢复及显式能力开关。**默认仍关闭；尚未部署、未做真实模型/真机验收**。当前启用条件和验证记录见 [收尾记录](sentence-expression-v2-closeout.md)。下文为历史批次记录，不代表当前未完成清单。

## 范围与状态

- 输入：cutover `a014745`、Agent canonical 契约 `2a0ef9d`。
- 输出：新句段意图字段的无损接收、独立有效期与执行身份、安全的未执行终态。
- 文件：canonical 生成快照与 lock；phase6 types/contracts；httpapi phase6_gateway 与 sentence_expression 适配、测试。
- 协议：`affective.v1.PresentationIntent.sentence_expression=8`，内容为 contract_version、intent、action_constraint、valid_until_unix_ms。旧 MotionCue 编号不变。
- 不做：不启用新能力，不把语义意图翻译为旧 MCP 动作，不部署、不刷机、不推送；无数据库变更。

该批**不是完整多模态迁移**。目前不会公告 `sentence-expression.v1`，不会把收到新字段或 TTS 完成当作设备动作完成。

## 接收语义

Agent 使用已有并行情绪判断，同时输出情绪、意图和可选明确动作约束。Main 不混入标签。新的动作绑定首个实际 Main 语音段；Quick 不占位，迟到动作不能挪到下一句。固件负责选择本地表现变体。

Gateway 保留 `SentenceExpression` 的存在性：nil 是旧协议；显式 NONE 仍是新协议，不得回退到 emotion-to-motion。动作有效期原样保存，不使用 TTS 的较长期限续期。命令身份包含意图、明确约束和原期限。

本阶段 TTS 仍正常进入合成/播放；带新字段的表现进入现有终态通道记录原因，不调用设备 MCP，也不产生已执行命令：

| 条件 | 状态 | reason_code |
|---|---|---|
| 合法字段，句段调度器尚未接通 | UNEVALUABLE | sentence_expression_scheduler_unavailable |
| 原动作期限已过 | TIMED_OUT | sentence_expression_expired |
| 未支持的版本 | DOWNGRADED | sentence_expression_version_unsupported |
| 未知意图 | DOWNGRADED | sentence_expression_intent_invalid |
| 未知动作约束 | DOWNGRADED | sentence_expression_constraint_invalid |
| NONE 带动作约束 | DOWNGRADED | sentence_expression_none_with_constraint |
| 调用上下文取消/超时 | CANCELLED / TIMED_OUT | sentence_expression_context_closed |

所有终态沿用认证 Scope 和当前执行引用，不从模型内容或设备 payload 重建 device_id。不以表现未执行阻断语音。

## 验收

在本仓库执行：

```sh
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts GOWORK=off go test -race ./internal/phase6 ./internal/httpapi
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts GOWORK=off go test ./...
GOWORK=off go vet ./...
```

上述检查通过。canonical 同步脚本的 `TestCanonicalWireSnapshotChecksums` 通过。测试覆盖新字段映射、JSON 持久化、独立期限、禁止降级为旧动作、无效字段/过期/取消、执行身份和默认能力不公告。它们不是模型遵循率或物理设备验收。

## 开启前必须补齐

1. 原始设备语义目录和 Gateway 执行能力的联合协商，不能仅凭 MCP 工具存在开启。
2. 将句段意图绑定到 Gateway 实际生成的 delivery、内容版本及播放段，保留原期限。
3. 移植 schedule v2 / execution v4 持久接纳、调度、幂等、取消、重放和原始回执；替换当前未执行适配器。
4. Runtime generation、playback generation、device generation、audio epoch 分域隔离；验证同连接插话→待机→唤醒。
5. 新旧动作路径排他，终态 outbox 与汇总闭环；完成后才启用能力并进行真机回归。

## 第二阶段：本地音频绑定与调度入口（2026-09-20）

### 范围

- 输入：本分支第一阶段 `1489f81`、Gateway 已有 TTS/PCM 流与原始 Session 播放代次；Agent `6e3a266` 输出保持不变。
- 输出：句段意图在首个 PCM 块写入本地播放流后进入表现队列，冻结真实 delivery、内容版本及分域代次；该事实不代表设备接纳、物理播放或动作完成。
- 文件：`internal/phase6/sentence_binding.go`、`mysql_sentence_binding.go`、`coordinator*.go`、`ledger.go`、`types.go`、`migrations/0006_sentence_audio_binding.sql`；`internal/httpapi/phase6_gateway.go` 和对应测试。
- 协议：未改 Agent protobuf、设备 wire 或原终态编号；新增内部 `SentenceAudioBinding` 与 `SentenceBindingStore`，本批错误原因如下。**数据库新增表**，不修改已有记录。
- 验收：Gateway 全量单测、受影响包 race、全模块 vet；临时 MySQL 上的迁移、重开、并发和隔离测试。
- 不做：不公告新能力，不发送 schedule，不移植旧 Main 标签，不操作固件/已有服务/开发库，不推送。

### 不可变音频绑定

`SentenceBoundPlaybackStream.SentenceAudioIdentity` 从原 `phase6SessionPlaybackStream.tts` 获取 delivery、Run/Turn、output、正文 hash、Runtime generation、**实际 DevicePlaybackGeneration** 和 audio epoch。无 PCM、流已结束、Run 已被打断或代次过期时不提供可用身份；不从“当前最新代次”重贴旧流。

`SentenceAudioBinding` 另外冻结认证租户/设备/会话、output segment、connection epoch、原意图/约束/有效期。`ContentVersion` 来源于原内容及归属，不是可续期的派发许可。`ExecutionRef.Generation` 保留 Runtime 域，设备代次保存在单独字段，数值不互相覆盖。

MySQL 表 `device_gateway_sentence_audio_binding`：

- 主键 `(tenant_id, binding_key)`；binding_key 是租户、设备、会话、Run、句段标识的有分隔 hash，不包含代次或有效期，防止改代次后生成另一条旧句绑定。
- `content_hash` 是整份不可变绑定的指纹；`payload` 仅保存身份、内容 hash、意图与期限，不保存正文或音频；`created_at` 为数据库创建时间。
- 新表查询都显式限定 tenant_id；连接门限沿用现有全局 session_id 表，只读锁定核对，不由绑定写操作推进。
- 重复且完全相同返回原记录；改内容、delivery、约束、期限、Runtime/设备代次或 audio epoch 均冲突。重连不能改写旧句归属。
- MySQL 与内存测试实现共用校验；生产 `DurableStore` 必须实现持久绑定，不能以缺少 store 静默放行动作。
- 迁移是加表；回退应用代码不需要删表。本批只在独立临时数据库执行，**尚未应用到开发库**。历史绑定清理策略仍待完整调度/回执保留期确定后补充。

### 调度与错误处理

仅新句段协议调整排队时机：不再收到 TTS 文本就直接调用表现适配器，先等待首个 PCM 写入与身份校验。绑定持久化成功后才允许进入后续适配步骤。队列使用 `min(现有排队期限, 语音期限, 原动作期限)`，后续音频块不再重复提交动作。

空音频、缺少身份、存储故障、关联冲突、过期和取消都不能调用动作适配器。表现失败仍不阻断可用语音；缺少音频本身则保持原有 TTS 失败逻辑。原终态账本独立拒绝旧连接结果，不能把旧连接的取消回执改写到新连接。

| reason_code | 含义/状态 |
|---|---|
| sentence_audio_binding_missing | 缺少原音频身份，UNEVALUABLE |
| sentence_audio_binding_conflict | 绑定内容或归属不一致，FAILED |
| sentence_audio_store_unavailable | 持久存储不可用，UNEVALUABLE |
| sentence_audio_stale_connection | 旧连接已失效，禁止执行；终态仍受原连接门限校验 |
| sentence_audio_context_closed | 调用已取消/超时，CANCELLED/TIMED_OUT |
| sentence_expression_expired | 原动作有效期过期，TIMED_OUT；队列级过期沿用 deadline_exceeded |

新增 `device_gateway.phase6.sentence_audio_bound` 日志包含 tenant/device/session/trace/run/turn、delivery、binding_id、Runtime/设备代次、audio epoch、原期限及 duplicate，不记录正文或凭据。

### 验证与边界

- 全量 `GOWORK=off go test ./...`、`GOWORK=off go vet ./...` 通过。
- `AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts GOWORK=off go test -race ./internal/phase6 ./internal/httpapi` 通过。
- 独立临时 `mysql:8.4.10` 上执行全部 Phase6 数据库集成/race 测试通过，包括新增 `TestMySQLSentenceBindingReopenConflictAndTenantIsolation`。使用仅绑定 127.0.0.1 的随机端口、临时数据目录，无现有数据库凭据。
- 验收后停止临时容器，`--rm` 和 tmpfs 清理仅本批生成的测试数据；测试库可按迁移重建，已有服务、开发库及 Agent 工作区未修改。
- 专项命令：为**空的隔离测试库**设置 `DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN`，执行 `GOWORK=off go test -race ./internal/phase6 -run TestMySQLSentenceBinding -count=1 -v`；既有数据库测试另读 `DEVICE_GATEWAY_TEST_MYSQL_DSN`。全量数据库测试每轮需新 schema：复用上轮 schema 时，既有全局 outbox 断言会读到上轮残留记录；本轮遇到过该失败，随后在全新 schema 验证通过，未删改已有业务数据或放宽断言。
- 回归覆盖：无 PCM 不执行、存储故障不阻断语音、原期限压过较长 TTS 期限、一次句段只提交一次、并发幂等、不可变冲突、同连接新 Run 可绑定、旧流在插话/再唤醒后不能复活、取消与旧连接终态隔离。

**仍未完成的关键边界**：本地首个 PCM 写入不是物理播放 STARTED，也不是最终设备 schedule 发送点。下一阶段必须在原媒体出口冻结 device boot/control/media/session/coordinator 上下文与 segment order，把持久接纳和派发接入 media start 时序，不能简单从当前队列直接下发而重现 CUE_LATE。schedule v2 / execution v4 原始回执、设备取消/重连、终态 outbox 汇总、新旧动作排他和真机验收仍未完成，Gate 保持关闭。

## 第三批：设备协议与持久回执组件（2026-09-20）

### 范围和准确状态

- 输入：第二批 `e1ee9c1` 的不可变音频绑定，以及旧分支 `7fd9fca` 已有的 semantic-intents.v3 设备契约；不迁入旧 Agent protobuf 的计划生产逻辑。
- 输出：握手能力按值保存、原控制连接上的上下文发现；schedule v2 / segment v1 编码、不可变命令及一次性派发资格；execution v4 严格解析、生命周期校验、持久去重及原连接 ACK。
- 文件：`internal/robot/presentation_*.go`、`aiui.go`；`internal/phase6/sentence_device.go`、`mysql_sentence_device.go`、`migrations/0007_sentence_device_execution.sql`；`internal/httpapi/phase6_sentence_{context,execution}.go`、Session/voice_state/resume 接入；`internal/ws/ws.go` 的非阻塞写入方法及对应测试。
- 协议：沿用设备 `presentation-capabilities.v2` + `semantic-intents.v3`、`presentation_context` v1、schedule v2、segment v1、execution v4；不改 Agent canonical protobuf。不增加物理动作/UI 预览标记，不回退 MCP。
- 数据库：新增不可变 command、execution 两表，只在独立临时 MySQL 验证；**开发库未执行 0006/0007**。
- 不做：不部署、不重启现有服务、不刷机、不推送、不修改旧工作区；本批不启用新能力，不声称完成真机验收。

**本批不是设备出口全链路完成**。`DispatchSentenceCommand` 目前只有单元测试调用，`SentenceScheduleEgress` 尚无生产 Session 实现；`SentenceDeviceContext`/segment 的校验和冻结格式已经建立，但尚未从真实媒体出口采集并写入。生产适配器仍返回 `sentence_expression_scheduler_unavailable`，不能把构造出命令误称为已下发。

### 上下文与协议边界

认证握手保存 canonical `PresentationAdvertisement`（不可变字符串）。嵌套重复 JSON key、未知的已知版本字段、实现细节混入语义目录都拒绝；未来版本保留但不能按已知能力解释、不能恢复旧 Session。换 boot 或改变能力使既有参数比较失配，从而不复用原连接会话；未公告 presentation 的旧客户端保持原行为。

仅明确公告 expressive intents 且支持 voice_state 的设备得到 `presentation_context`。其中 logical owner **沿用新版已有的 `Session.ID + SessionGeneration + CoordinatorEpoch`**，不是照搬旧分支另一套逻辑会话 ID；voice_state 的外层与 presentation_context 取同一快照。此字段仅用于发现，不表示 Gateway 支持 schedule 执行。

构造 schedule 时，原 audio binding 与独立的 boot/control/media/logical owner、sentence_seq/segment_order 一起冻结。Runtime generation、DevicePlaybackGeneration、AudioEpoch、SentenceSeq 不混用；wire uint64 使用十进制字符串。只传语义 `AFFIRM/DISAGREE/INQUIRE/GREET` 与可选明确动作约束，固定中等强度 `0.5`（当前上游没有动作强度字段），实际表现及变体仍由固件选择。NONE/不支持的字段不构造动作；本批尚未实现 screen expression cue。

命令保留原表达有效期与冻结时间，不用 TTS 期限续期。派发前后均检查取消和原绝对期限；设备相对接纳 TTL 是原命令固定字节，不在重试时延长。绝对期限是 Gateway 派发门限，不应误解为跨机器同步的动作完成时刻。未来媒体出口还必须在同一发送门限下检查原上下文及段是否已开始，不能用“先检查、稍后无锁发送”代替。

### 持久化、重放与证据

- `device_gateway_sentence_device_command`：主键 `(tenant_id, command_id)`，保存设备/认证 Session 索引、原音频绑定、完整设备归属、冻结时间、精确 schedule JSON 和校验指纹。仅身份/hash/语义，不存回复正文、音频或凭据。
- `ClaimSentenceCommand` 在事务中依次锁 connection fence、原绑定和命令。原绑定必须已经持久化且完全相同；不能先发送再补存。相同命令返回 duplicate；改期限、boot/media/control/owner 等发生冲突。
- **派发资格最多使用一次**：写入失败或不确定、进程退出、命令重放均不自动重发。持久化成功也不证明实际网络发送；发送成功也不是设备 STARTED。后续需由原始回执/超时报告说明实际结果。
- `device_gateway_sentence_device_execution`：主键 `(tenant_id, command_id, event_seq)`，外键关联原命令，存原始结构化事实。每次写入持有原 command 行锁，跨进程并发仍串行验证。
- 回执按认证 tenant/device/Session 查询原命令，严格匹配 boot、owner、plan、content、cue、modality；不相信设备提交的 device_id（该字段在协议内也不允许）。必须连续 event_seq、单调 device clock；单个 cue 只能有一次 INITIAL，只有 STARTED 后才允许一次 TERMINAL。未知字段（包括空 evidence_level/timing_mode）、嵌套重复 key、超过容量都拒绝。
- 历史回执与派发许可分开：原连接门限推进后旧命令不能重发，但有效历史事实仍可保存/去重；不受“当前最新轮次”或已过 TTL 拦截，也不迁移成新命令的完成。
- `STORED` / `DUPLICATE` ACK 只在事务提交后生成，保留原状态和原因。存储失败或冲突不回成功 ACK；固件可重传。原 Control reader 使用容量 4 的非阻塞 inbox；溢出不 ACK，不阻塞 cancel。每次存储限时 1 秒；ACK 最多写 50 ms，不等其他 writer，只写接收时的原 conn，不写替换连接。
- 新日志 `device_gateway.phase6.sentence_execution` 带 tenant/device/session/trace、command、event_seq、state/phase、status、reason_code 和原 control epoch；不记录正文或原始凭据。没有持久回执时不产生完成事实。

### 本批验收

```sh
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts GOWORK=off go test ./...
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts GOWORK=off go test -race ./internal/phase6 ./internal/httpapi ./internal/robot ./internal/ws
GOWORK=off go vet ./...
# 以下仅使用新建的隔离测试 schema，不能填入开发库 DSN：
DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN='<isolated-dsn>' GOWORK=off go test -race ./internal/phase6 -run TestMySQLSentence -count=1 -v
```

以上通过。临时 `mysql:8.4.10` 随机 loopback 端口、tmpfs 数据卷，新增 0007 实际执行成功；数据库测试覆盖并发首次 claim、重开后重复、缺少音频绑定拒绝、改 media epoch 冲突、租户/设备/会话隔离、回执并发去重、错误顺序、篡改终态拒绝、推进连接门限后只允许历史回执。受影响包 race 验证回执队列不阻塞、换连接不续处理旧队列/不把 ACK 写到新连接。端口/数据库访问仅针对本批临时容器。验证结束已停止该容器，`--rm`/tmpfs 清理了本批可重建测试数据；现有服务及数据库未改动。

### 开启前剩余工作（不可跳过）

1. 在首个媒体 start **之前**建立意图声明与音频出口的汇合，实际采集原始设备上下文和 segment order；普通无动作段也要传递 segment identity。不能把当前“首个本地 PCM Write 后提交表现”的回调直接当作网络出口。
2. 实现持有原发送门限的 Session `SentenceScheduleEgress`，加入 schedule/segment/media start 排序、过期/存储失败的可诊断降级；验证首次 PCM 与表现工作线程竞争。
3. 接入插话、待机、重连的本地撤销门限和设备 urgent cancel；本批只有调用上下文取消/旧连接拒绝，不等同于已迁完设备取消协议。
4. 从持久 execution 生命周期聚合 Runtime terminal/outbox，补缺失回执的 UNKNOWN/超时报告及 screen expression，严格排斥旧 MCP 动作路径。
5. 上述闭环通过后才公告新能力，部署并做“回答→插话→下一问→待机→唤醒”同连接真机回归。当前不能据此宣布迁移完成。

## 第四批：媒体出口汇合与执行结果汇总（2026-09-20）

### 范围

- 输入：第三批 `78af126` 的命令/回执存储，以及原 Gateway TTS 流、单一 PCM 写线程、播放代次中断入口。
- 输出：PCM 入队前声明；在唯一媒体线程上持久 claim → Control schedule → 携带 segment 的 Media start；后续 PCM/Opus/END 固定到原媒体；本地门限推进后撤销旧计划；查询已持久化回执并汇总是否真正闭环。
- 文件：`internal/httpapi/phase6_sentence_egress.go` 及测试；`phase6_gateway.go`、`agent_tts.go`、`agent_playback.go`、`media.go`、Session/Server 内部状态；`internal/phase6/coordinator.go`、`types.go`、`sentence_binding.go`、`sentence_cancel.go`、`sentence_outcome.go` 及测试；WebSocket 有界非等待二进制写。
- 协议：设备 wire schema 未变，新增实际使用 `presentation/cancel` schema 1、PLAN scope；内部 PlaybackRequest 增加可选 SentenceExpression。全零 SentenceExpression 仅表示无动作音频段，不能构造 schedule；不生成虚假有效期或替代动作。
- 验收：全量 Go 测试、受影响包 race、全模块 vet；真实 loopback WebSocket 的顺序/隔离测试；独立临时 MySQL 的一致性汇总查询。
- 不做：不部署、重启、刷机、推送；不改 Agent/固件；不应用开发库迁移。本批没有新增数据库 DDL，复用 0006/0007。

### 入队与出口顺序

Coordinator 在调用 BeginStream 前把意图/约束按值复制到 PlaybackRequest；流第一次 Write 校验 PCM 后，**先**在原 pending TTS 内声明，**再**把音频事件交给现有队列。声明不是设备接纳，不证明音频已经下发。scope 必须与认证 Session 的 tenant/device/session 相等；原 delivery、内容 hash、Runtime/设备播放代次、audio epoch 一起校验。

声明捕获 boot、逻辑会话 generation、coordinator、原 Control/Media 指针及 epoch，绑定后不因等待或重连更新。句序和段序由 Gateway 在同一设备播放代次中独立计数，不能直接复用 Runtime revision；最多 256 段。无模型动作和显式 NONE 的段同样带 segment metadata，但不构造或发送 schedule，覆盖该流入口的 Quick/无动作句段。

真实出口调用已接入原 `deliverPendingPCMStreamWrite`，实现了 `SentenceScheduleEgress`，不再只有接口和 fake。媒体线程限定 100 ms 存储/调度预算；数据库操作不持 Session 锁。持久绑定/claim 后，在原 logical owner → playback state → Control → Media 的锁顺序下复核原归属和中断门限，发送 schedule，再发送 start；单次 socket 写最多 25 ms、writer 已忙则不等待。跨两个 WebSocket 的到达先后仍由设备调度器的有界等待音频契约处理，**不等待设备 ACK 才开始音频**。

存储不可用、动作过期、不支持、容量不足或尚未写任何 schedule 字节的 Control writer 忙，可降级为只发原音频；绑定冲突、旧连接和中断不能借降级重新获得播放权限。重复持久派发不重发音频或动作。开始实际写后发生不确定错误，不自动补发 start。

后续 PCM 与 Opus 共用的媒体封装也固定原 epoch，二进制 output generation 必须匹配绑定；END 使用同一原 socket。每次写复核原连接、逻辑 owner 和播放门限；新连接不能给旧音频贴上新 epoch。旧路径未进入本批声明时保持原行为。

### 取消和持久结果

`advanceLocalPlaybackGenerationPreservingTurn` 在原本同步的中断门限更新、待播音频清理之后，撤销登记的旧代次计划，不等待数据库；同一次中断后生成的新代次不受影响。PLAN cancel 保留原 boot/owner/plan，只发送到原 Control，连接已替换则不重定向。已发或写结果不确定的计划最多跟踪 8 个；已持久化的关闭回执释放跟踪条目。cancel 写成功也不伪造设备 CANCELLED。

`ReadSentenceOutcome` 使用只读 REPEATABLE READ 事务读取命令与事件，限定认证 tenant/device/session，验证整份事件前缀后汇总。目前 schedule 只含一个 MOTION cue：

| 持久事实 | 汇总 | Closed |
|---|---|---|
| 只有命令、没有 execution | UNEVALUABLE / sentence_execution_not_observed | false |
| INITIAL STARTED、缺少终态 | ACCEPTED / sentence_execution_terminal_pending | false |
| INITIAL SKIPPED / FAILED / CANCELLED | 对应终态，保留原 reason | true |
| STARTED 后 TERMINAL COMPLETED / FAILED / CANCELLED | 对应终态，保留原 reason | true |

TTS 完成、schedule 写成功、cancel 写成功都不参与“设备执行完成”的判断。该接口目前是持久事实的查询/汇总组件，**还没有自动写入 Runtime terminal/outbox**。

### 验证与未启用边界

沿用上一批的全量、race、vet 及 `TestMySQLSentence` 命令通过。真实测试 WebSocket 覆盖 schedule/start/PCM/END/原中断入口 cancel，存储期间发生插话、Control/Media epoch 变化、逻辑 owner 变化，过期/存储失败时仅降级动作，无动作段 metadata，以及旧 PCM/Opus/取消不重定向。MySQL 测试确认仅有 claim 或 STARTED 时汇总不封口，实际 terminal 后才关闭，查询仍隔离租户。

数据库验收使用本批独立的 `mysql:8.4.10` 容器、loopback 随机端口和 tmpfs 数据目录；验证后已停止并自动清理容器及可重建测试数据，现有开发容器和数据库未修改。

`Server.sentenceEgressEnabled` 是**默认 false、未暴露配置的内部迁移门限**，仅测试显式开启；生产构造函数不打开。新代码已进入媒体调用位置，但现有部署不会因此发新命令。Runtime 能力公告仍关闭，原表现适配器仍保留未迁完的安全结果。

下一批必须完成：

1. 从原表现队列移交新 profile 的命令身份与 durable receipt，避免适配器提前写 UNEVALUABLE，或以 1.5 秒队列预算冒充整个动作执行期限。
2. 将原执行 Scope、capability snapshot 与持久命令关联，把真实回执汇总可靠地写入 terminal/outbox；进程恢复仍能修补未发布结果，缺失回执产生可诊断 UNKNOWN/超时而非完成。
3. 补齐 screen expression，核查所有非流式/特殊输出入口的能力条件；补全 recall、会话结束、连接更替等撤销入口，以及 urgent cancel writer 忙/网络失败时的收敛策略。本批取消是有界 best-effort，未实现持久重试。
4. 上述测试闭环后才开启联合能力协商并部署真机验收。本批未进行物理播放或动作验收。
