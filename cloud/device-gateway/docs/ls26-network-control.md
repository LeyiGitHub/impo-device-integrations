# LS26 受保护网络控制 v1

基线：`origin/dev_v2@da182d6ea2de2fac5ce85e9e367a4d03343de58a`。实现位于隔离分支 `codex/ls26-network`。这是新增服务协议与本地验证；尚未部署、签发真实 grant 或对硬件发指令。现有固件、Impo 身份、产品和配对不变。

## 范围与认证

仅提供当前真实状态/目录、音量设置、设备独立音量读取、原操作查询。没有精确 TTS、停止、ASR 出口或 Agent owner 切换入口，不能注册 `speaker.say`。已有 `application-announcements` 会运行 LifeLike Agent，禁止替代精确播报。

所有入口使用 **独立 `Authorization: Bearer <integration-grant-token>`**。它不是 Debug Token、Internal Token、设备 Token 或 Impo 账号级 key。只在已经核实的私网/TLS 通路部署，不增加 public ingress，不开放 `/debug` 或其他 `/internal`。

服务端受控 grant 文件固定 `grant_id`、`user_id`、`tenant_id`、`product_id`、canonical `device_id`、固件 `robot_device_id`、Impo `source_node_id`，以及明确的写权限。调用方不能覆盖这些归属；未知 JSON 字段会拒绝。`user_id` 是 LifeLike 的真实账号，不能使用本地 owner_ref 代替。芯片 ID 和云 canonical ID 是否相等必须实查；本接口没有芯片 ID 回退。

grant 由已有授权管理员在确认当前平台账号/设备归属后配置；本代码不会生成账号、绑定设备、自动签发或扩权。文件只保存随机 token 的 SHA256；真实 token 放适配器私有凭据。grant 文件 0400/0600、不可向组/其他用户开放，原子替换以撤销。每次请求重读，派发前再次重读；有效期最多24小时，建议验收使用短期 grant。`allow_volume_set` 默认 false；模板保持禁用，不能因日志出现设备而自行打开。

除 grant 外，每次 context 与派发前都通过当前 `DeviceRegistry.Resolve(robot_device_id)` 核对设备/租户/产品，再由独立 `HTTPConsumerBindingVerifier` 调用受保护 Consumer 服务核验当前唯一有效个人绑定。Gateway registry 和 Consumer 可以分库：不得把 registry DSN 改指 Consumer，也不再通过 registry 查询 `consumer_user*`。没有明确 Consumer 调用凭据、权威接口未部署、超时/认证失败、账号不匹配或多重绑定均 fail closed；没有 stale binding/ownership cache 或同库回退。

Consumer 负责在自己的真实数据库以只读一致快照查询设备/产品/租户及全部有效 bound 行，只有唯一绑定、预期 active 未删用户、exact tenant/product/device 均匹配才返回权威证据。新合同是 `POST /internal/gateway/v1/devices/{canonical_device_id}/ownership/verify`，`X-Internal-Token`，body仅 `user_id/tenant_id/product_id`；200严格返回八字段 `authority:consumer_active_binding_v1,user_id,tenant_id,product_id,device_id,active:true,unique_binding:true,verified_at`。此 POST 不产生绑定或其他写入。Gateway 禁止redirect、限制8KiB严格JSON/重复key、无代理/无结果缓存、最多3秒请求期限，要求响应scope完全相等、JSON content-type、真实verified_at在本请求窗口（最多1秒时钟偏差，最大age5秒）。403/404拒绝归属；401/超时/异常/错误schema/旧证据等均不可用。现有 Consumer config getter 无 user 字段，不能冒用；`ensure-binding`会写入，不能作为查询。账号绑定/写权限变化后仍应立即撤销相应grant；已经发出的效果不会因撤销而被宣称撤回。配套Consumer实现见隔离分支 `codex/ls26-consumer-binding` 的 `docs/device-ownership-authority.md`，须协调发布后才可用。

**此版本只证明Consumer个人绑定，不代表支持全部LifeLike/SaaS授权模型。** SaaS管理员、产品所有者与Consumer个人用户不自动等同。缺少真实个人绑定时保持拒绝；用户明确授权的个人绑定修正应通过Consumer已有正式用户认证/绑定流程单独完成，Gateway不执行绑定/转移，不以ensure-binding、演示账号、直写SQL或修改产品归属来让测试通过。日志线索不能用于签发grant。当前Gateway库缺少Consumer表是分库事实，不是Consumer零绑定证明；新authority必须查询Consumer自己的DB。

## 配置与存储

仅环境变量配置，默认关闭：

```text
DEVICE_GATEWAY_LS26_CONTROL_GRANT_FILE=/run/secrets/ls26-control/grants.json
DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN=
DEVICE_GATEWAY_CONSUMER_SERVICE_URL=http://consumer-service
DEVICE_GATEWAY_CONSUMER_INTERNAL_TOKEN=<通过现有Consumer内部Secret注入，勿填入仓库>
```

未设置第二项时复用 `DEVICE_GATEWAY_MYSQL_DSN` / 已有 DeviceRegistry DSN。全部 Gateway 副本必须使用同一持久操作库。Gateway registry 账号保持原权限，不新增 Consumer 跨库权限；归属由 Consumer 在自己的数据库查询。操作库账号仅需新表 SELECT/INSERT/UPDATE，不需要 DDL 或删除。

`deploy/sql/ls26-network-control.sql` 是独立、增量、待审查执行的建表文件；应用启动绝不自动迁移。表/配置不可用时拒绝请求，不退回内存 ledger。无真实数据库凭据写入源码、模板或日志。示例见 `deploy/ls26-control/`。

## HTTP 合同

`GET /internal/integrations/v1/ls26/context`

返回200的扁平字段：

```json
{
  "user_id":"verified-user","tenant_id":"verified-tenant",
  "product_id":"verified-product","device_id":"verified-canonical-device",
  "robot_device_id":"verified-firmware-id","source_node_id":"existing-impo-node",
  "online":true,"session_id":"current-authenticated-session","connection_epoch":1,
  "catalog_version":"actual-catalog-hash","last_seen_at":"2026-11-02T15:00:00Z",
  "observed_at":"2026-11-02T15:00:00Z","catalog_observed_at":"2026-11-02T15:00:00Z",
  "tools":[{"name":"ls.get_device_info","input_schema":{"type":"object"}}]
}
```

`observed_at` 是本次查询时间，`last_seen_at` 是 Gateway 实际观察设备时间，`catalog_observed_at` 是真实 MCP `tools/list` 目录观察时间，不能互相替代。每个 control epoch 的首个集成请求会重新从实际设备读取目录，随后最多缓存30秒；新 epoch 或旧目录会重新读取。只返回实际目录里存在的两个白名单工具，且无写权限时不返回 setter；不会暴露其他工具、事件正文或秘密。

设备离线或没有精确匹配的当前已认证控制连接时返回200 `online:false`，空 session/catalog、epoch0、空 tools；不是云服务或 Impo 断线证明。仅 GET context 可对静默超过90秒但仍精确匹配的 online session/epoch/socket 发起8秒总期限内的只读 `tools/list` 探活，强制绕过目录缓存；只有匹配的实际设备ACK建立新鲜性，此时 `last_seen_at` 与 `catalog_observed_at` 均为该ACK实际接收时间。查询时间和传输Ping/Pong不能建立设备新鲜性；探活失败、被替换或无法核验归属均保持不可用。操作POST仍要求90秒内的新鲜观察，不会主动探活后跳过写前门禁。registry/ownership 无法核验时返回503，不能输出推测身份。

`POST /internal/integrations/v1/ls26/operations`

请求字段精确如下（不能添加 user/tenant/product/device）：

```json
{
  "request_id":"project-stable-request","invoke_id":"original-impo-invoke",
  "source_node_id":"existing-impo-node","action_id":"impo-stable-action",
  "session_id":"current-authenticated-session","connection_epoch":1,
  "catalog_version":"actual-catalog-hash","deadline_at":"2026-11-02T15:00:20.123456Z",
  "tool_name":"ls.set_volume",
  "arguments":{"intent":"set","value":"30","unit":"百分比"}
}
```

只允许：

- `ls.set_volume`：精确 `intent:set`、`unit:百分比`、10–100十进制规范字符串 `value`；不支持相对调整或隐式夹取。
- `ls.get_device_info`：精确 `arguments:{"fields":["volume"]}`；这是设备独立读取，使用另一稳定 ActionID，不查询其他隐私字段。

标识符均为 `[A-Za-z0-9_.:-]` 1–128字符，不强制 UUID。epoch 为非零 uint64；catalog 必须与当前目录一致。期限为 RFC3339/RFC3339Nano，首次派发最多未来30秒；原字符串持久化并原样返回。相同 ActionID 的 scope、全部请求字段、参数和期限均被冻结；改变任何字段返回409，不改原操作。客户端超时后只 GET 原 ID，不能生成新 ID 重做。

返回200 `{"operation":{...}}`。operation 包含原请求所有字段、可信 scope，以及：

```json
{
  "requested_at":"...","updated_at":"...","status":"device_received",
  "reason":"device_tool_ack","dispatch_intent_recorded":true,
  "not_dispatched":false,"device_received":true,
  "execution_started":null,"execution_completed":null,
  "reported_volume":30,"gateway_status":"ack_success",
  "acknowledged_at":"...","dispatched_at":"..."
}
```

setter 只报告匹配稳定 ActionID、设备、产品、session、catalog 的真实 MCP ACK，解析设备实际返回值；不报告声学效果或执行完成。getter 必须解析设备 `ls.get_device_info` 回执的单个 JSON volume，成功为 `status:completed`、`execution_completed:true`、`completion_scope:device_volume_read`，只表示这次设备查询完成。不能用 setter ACK、旧 USB 75、Twin 缓存或请求参数冒充独立读回。

其他结果：

- `unknown / dispatch_reserved`：持久 intent 已写，但派发/回执无法确认；包括进程崩溃窗口。
- `unknown / device_result_unconfirmed`：可能已发送/执行，不能证明完成。
- `unknown / invalid_device_receipt`：真实响应不足以作效果证明。
- `unknown / operation_result_persistence_failed`：设备证据不能持久化；原记录仍未知，不重发。
- `failed / <reason>` 且 `not_dispatched:true`：已持久 reservation 后、真正调用 MCP 前的撤销/期限/会话检查失败。

同 ID 重复请求只返回原记录（包括 in-flight unknown），没有第二次工具执行。采用全局 action_id 主键与事务 commit-before-dispatch，跨 Gateway 副本同样只允许一次 reservation；这不是端到端 exactly-once 物理效果承诺。存储 intent 和网络发送之间发生崩溃可能永远未知，不能为提高成功率重放。

`GET /internal/integrations/v1/ls26/operations/{action_id}`

仅从持久库查询原记录，不连接设备、不派发工具；过期/重启/离线后也可查询。只允许原 grant+账号/目标/source 查询；否则404。原 grant 被撤销时不能借旧 token 继续读记录，需在受控授权流程中处理审计。

## 错误和调用语义

错误结构：`{"error":"code","not_dispatched":true,"dispatch_scope":"this_http_request","prior_operation_may_have_executed":null}`。

**错误里的 not_dispatched 仅证明本次 HTTP 请求没有发新设备操作，不能描述原 ActionID 的历史。** `action_conflict`、`operation_store_unavailable` 会标 `prior_operation_may_have_executed:true`，必须保留原动作未知并查询/恢复存储；不能将拒绝本次改参请求理解成原动作未执行。已 reserve 并可能调用 MCP 后的结果返回 operation unknown，不走此前置错误结构。

主要错误：401 `unauthorized`；403 `grant_target_mismatch`/`write_forbidden`；400 `invalid_request`/`invalid_arguments`/`unsupported_tool`/`deadline_too_far`；408 `deadline_expired`；409 `session_changed`/`epoch_changed`/`catalog_changed`/`action_conflict`；503 `grant_configuration_unavailable`/`device_registry_unavailable`/`ownership_verification_unavailable`/`operation_store_unavailable`/`capability_unavailable`/`device_offline`。关闭功能为404 `not_found`。

## 测试与未部署边界

```sh
CGO_ENABLED=0 go test ./internal/ls26control ./internal/httpapi ./internal/deviceregistry -run 'TestLS26Control|TestGrant|TestDigest' -count=1
# 对独立空测试库先审查执行 migration；禁止使用业务 DSN。
CGO_ENABLED=0 go test ./internal/ls26control -run '^TestMySQLLS26ReservationSurvivesRestartAndConcurrentClaim$' -count=1 -v
```

第二项只读取 `DEVICE_GATEWAY_LS26_TEST_MYSQL_DSN`；库名必须含 `ls26_control_test`，否则拒绝。无该环境变量时明确 skip，不能把此 skip 记为数据库持久性通过。真实测试覆盖8并发仅一 reservation、重新打开未知不重发、碰撞不覆盖、Finish/Get 跨连接证据。HTTP测试使用假设备 WebSocket；不是现场音量或脱离 Mac 验收。

可选跨语言验证使用真实 Go `Routes`、现有 Python `LifeLikeNetworkProvider` 和假设备 WebSocket，全部账号、scope、token和SQLite状态均为临时模拟值：

```sh
IMPO_LS26_CONTRACT_PYTHON=/ABSOLUTE/PATH/Impo/.venv-impo/bin/python \
IMPO_LS26_CONTRACT_SOURCE=/ABSOLUTE/PATH/Impo CGO_ENABLED=0 \
go test ./internal/httpapi -run '^TestLS26PythonProviderAgainstGatewayRoutes$' -count=1 -v
```

未配置这两个环境变量时明确 skip。已执行的模拟链路为：health实际发假设备getter读80→一次setter70→另一ActionID独立getter70→原ID结果查询/去重/改参碰撞。**模拟80→70与历史真实USB盒子80→75完全分开，前者不是实机验收。**

独立审查曾发现generic MCP旧ActionID结果可被包装成另一目标的新读回，已修复：核心ledger原子reservation冻结target/session/control epoch/method/params，仅fresh sender能派发；本接口还要求 `RequireFresh`，连相同scope的旧generic操作也不能冒作新采样。返回原网络operation走持久结果查询，不重新采样。JSON请求、grant及设备volume文本拒绝任意层级重复key，矛盾volume不能升级为完成证据。

## 精确 TTS / P2 接续缺口

现有 `phase6GRPCSynthesisPort.Synthesize` 将精确文本送 Speech Synthesis gRPC；`phase6SessionPlaybackPort.BeginStream/Write` 进入原 session 媒体调度。不能只造任意 RunID 调用它们：`phase6PhysicalPlaybackTTS` 会分配设备播放 generation，必须先有受认证外部输出 owner、busy/admission 和当前 session/control/audio epoch 的正式资格。

`phase6SessionCoordinator.RecordPlaybackTerminal` 先查已 accepted 的同 delivery/generation；没有既有 durable accepted delivery 会报 `playback terminal has no accepted delivery`。因此还需新增窄的外部输出 admission：把稳定请求/Impo最终 message ID/delivery 与真实 owner、当前 epoch、取消墓碑、语音/输出 busy 状态绑定并持久化，再经同一协调器生成 TTS/PCM，实际设备反馈再推进 started/completed/failed/cancelled。不能把 Synthesis terminal、媒体发送完毕或任意 terminal 当扬声器完成。

取消必须限定该输出/delivery，同步到现有 synth cancellation、播放 generation、recall/supersede 和原控制连接 fence，不能停止无关 LifeLike 播放。P2 还缺最终 ASR 认证事件出口与正式 final admission 后冻结 Impo/LifeLike owner；人员身份模块不是编排开关。本分支没有绕过这些边界，`speaker.say` 保持不暴露。
