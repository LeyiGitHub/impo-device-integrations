# 产品客服模式：Gateway 可信继承与本地验证

日期：2026-09-22。验证基线：`463a0d21ce552b1915557d1453020fa2875e4d8a` 加本批次产品客服继承改动。本文记录源码与本地测试结果，不表示已部署或完成整机验收。

## 实现边界

设备是否必须进入客服模式，由服务端产品归属决定，无需逐台保存客服策略。

```text
device 表的 tenant_id / product_id / device_id
  → 同租户关联 product_definition（未软删除）
  → play_mode == customer_service
  → Binding.SupportRequired
  → 签名 Token 的 support_required
  → 固定到认证 Session
  → canonical GatewayTurn.Context.Baggage["support_required"] = "true"
  → Runtime 按可信 tenant/product 选择并固定 Control 发布版本
```

- `internal/deviceregistry/registry.go` 通过 `device` 与 `product_definition` 的同租户、同产品关联获取模式。设备或产品被软删除、产品不存在、租户不匹配时均返回未注册。此变更要求数据库账号能够读取这两张表；存量孤儿设备也会被拒绝。
- `internal/config/config.go` 的 `Binding.SupportRequired` 不参与 JSON 配置反序列化。客户端提交的同名字段、租户或 baggage 不能覆盖注册信息。
- Robot 认证和 Xiaozhi OTA 将该标记写入签名 Token；WebSocket 验证后传入 Session。Token 原有签名与校验机制不变。
- `internal/httpapi/session.go` 固定本次连接的模式；恢复会话时额外比较 `SupportRequired`，模式不一致不能复用旧 Session。
- `internal/httpapi/phase6_gateway.go` 仅从受信 Session 传入标记。canonical 请求 baggage 包含注册产品 `product_id`，客服产品另有精确值 `support_required=true`；普通产品不携带该标记。
- 当前 canonical 入口重新构造上下文，不转发设备自选 persona、CharacterRuntimeRelease 或 knowledge 覆盖字段。Runtime 对知识版本的严格校验未放宽。

### 禁止降级到旧 Agent

客服产品必须使用 `Phase6Gateway.Mode=cutover`。在 `disabled` 或 `shadow` 模式下，Robot Token、Xiaozhi OTA 和两种 WebSocket 入口均返回 HTTP 503，错误码为 `support_runtime_unavailable`。

WebSocket 会再次检查该条件，因此先前签发的客服 Token 也不能在 Gateway 配置变更后接入旧对话路径。普通产品保留原有流程。此检查只确认路由模式；不能替代 Runtime、Control、模型或知识服务的可用性验证。

### 身份与版本的生效时点

产品归属与客服模式在认证时读取，并由签名 Token、Session 固定；不会每轮查询 Platform。注册服务不可用时，原有机制只能使用此前已验证的绑定缓存；明确返回未注册时不会使用默认配置绕过。

已经签发的 Token 和活跃连接不实时刷新产品归属或模式。变更设备归属或产品模式后，需要重新取得 Token 并建立连接；此实现不承诺对旧连接即时切换。产品应在设备认证前确定客服模式。

同一客服产品的内容版本由 Control 产品绑定管理：新 run 使用当前发布版本，进行中的 run 保持已固定版本；撤销独立于普通内容更新。Gateway 不保存逐设备客服版本，也不读取 Platform 的 `runtime_config_pointer` 作为运行授权。

## Gateway 回归结果

命令均在 `device-gateway` 仓库根目录执行。

### 非音频模块与静态检查：通过

```sh
GOWORK=off CGO_ENABLED=0 go test ./internal/config ./internal/deviceregistry ./internal/robot -count=1
GOWORK=off CGO_ENABLED=0 go vet ./internal/config ./internal/deviceregistry ./internal/robot ./internal/httpapi
GOWORK=off go test -race ./internal/deviceregistry ./internal/robot -count=1
git diff --check
```

未配置数据库测试环境变量时，数据库集成用例会跳过；下面记录的是另行完成的真实数据库验证。

### 身份、继承和准入专项：通过

```sh
GOWORK=off CGO_ENABLED=0 go test ./internal/httpapi \
  -run 'Test(Phase6ExistingAndNewDevicesInheritRegistryProductIdentity|SupportProduct|Phase6GatewayTurnCarriesRegisteredProductForControl|RobotToken|ConsumerRuntimeConfigRefresh|Phase6Persona|XiaozhiDevOTA)' \
  -count=1
```

新增用例位于 `internal/httpapi/phase6_product_inheritance_test.go`，覆盖：

| 场景 | 确认结果 |
| --- | --- |
| 同产品已有设备与后加入设备 | 自动继承同一受信产品与客服标记 |
| 不同产品、不同租户 | 保留各自注册身份，固件产品别名不覆盖 SaaS 产品 |
| 客户端提交相反标记及伪造 baggage | 不能启用或清除客服要求 |
| 注册绑定缺失 | 返回 401，不回退默认产品 |
| 会话恢复时客服模式不同 | 拒绝复用旧会话 |
| canonical baggage | 仅含可信产品与可选客服标记，无设备配置覆盖 |
| 客服产品接入 disabled/shadow Gateway | Token、OTA 和 WebSocket 均返回明确的 503 |
| 普通产品相关既有用例 | 保持通过 |

### 真实 MySQL 关联：通过

在本地测试 MySQL 上，安全注入 `DEVICE_GATEWAY_TEST_MYSQL_DSN` 后执行；不要在命令或报告中写入、打印凭证。

```sh
GOWORK=off CGO_ENABLED=0 go test ./internal/deviceregistry \
  -run '^TestMySQLProductSupportInheritance$' -count=1 -v
```

`internal/deviceregistry/registry_integration_test.go` 使用单连接的 MySQL 临时表，遮蔽同名永久表；不读取或修改业务设备记录，连接关闭即销毁临时表。确认了真实 SQL 的已有/新增设备继承、普通产品区分，以及孤儿、跨租户、软删除产品和软删除设备的拒绝行为。

## 独立的 Control 发布协议验证

本地脚本位于 `/private/tmp/ustar-support-product-probe/probe.sh`，使用真实 Profile HTTP 发布/撤销端点，以及 Runtime 正式 Control 客户端的 gRPC 调用。它不复制 Runtime 的快照投影或绑定选择逻辑。

本次验证结果为 PASS：

1. 重复发布请求返回同一结果。
2. 模拟的已有设备与新增设备取得同一产品快照。
3. 普通产品不会取得该客服策略。
4. 后续发布使新 run 使用新版本，旧 run 仍固定旧版本。
5. 普通发布不撤销旧 run 的授权。
6. 撤销后，旧版本授权与新 run 均被拒绝，不回退普通模式。
7. 重新发布后新 run 可用，但先前被撤销的旧授权不会复活。

独立证据文件：

- `/private/tmp/ustar-support-product-probe/evidence.json`：HTTP → Runtime Control 客户端的协议验证结果。
- `/private/tmp/ustar-support-product-probe/gateway-evidence.json`：Gateway 边界、测试和环境限制摘要。
- 同目录 `main.go` 与 `README.md`：临时 probe 源码及运行说明。这些文件未纳入本仓库，临时目录可能被清理。

该协议测试明确使用 fixture：Profile 内存存储、已发布的 `companion-agent/2.5.0` 模板、`fixture/fixture-main` 模型路由、测试知识 release 和模拟的受信设备身份。没有实际调用模型或知识服务，也没有通过物理 Gateway 认证设备；Gateway 身份边界由前述独立测试覆盖。该证据不包含 SaaS 浏览器发布验收。

## Opus 与整机验收限制

本机缺少 `pkg-config`/Opus 构建依赖，HTTP 专项使用 `CGO_ENABLED=0` 完成。尝试运行完整 `internal/httpapi` 测试时，Xiaozhi 音频用例出现 `opus_unavailable`、帧/时长断言失败及后续等待超时。因此不能把本轮结果描述为 Gateway 全量测试通过或音频链路通过。

本轮没有调整原有音色、声线、待机语音或舵机行为；未完成实机 ASR → 客服 → TTS 播放、打断与重连验收。未实施云部署。后续需在具备 Opus 依赖的环境完成音频回归，并在真实 LS26 设备上验证整机对话。
