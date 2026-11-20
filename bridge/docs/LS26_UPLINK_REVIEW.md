# LS26 上行方案会审记录

日期：2026-11-03。评审对象：[实施方案](LS26_UPLINK_PLAN.md)。用户已授权会审通过后开始实施。

| 独立审查者 | 结论 | 范围 |
| --- | --- | --- |
| `ls26_uplink_gateway_audit` | 通过 P1，无 P1 阻断项 | 默认未挂载的持久提交边界；不批准跳过真实 Gateway 准入后上线 |
| `ls26_uplink_impo_audit` | 通过 P1；P2 线上启用尚不通过 | 复用现有 ChatChannel 的本地边界；真实上行/跨设备权限另验 |

根代理已采纳以下意见：

1. Gateway outbox 和 owner 原子持久冻结，保留最终准入、partner authorization，并等待 response verdict 后才发送给 Impo。
2. P1 明确不提供可恢复回复交付；P2 修复 reducer emitted 与内存队列之间的崩溃窗口。
3. 活跃语音 Turn 通过同轮 RuntimePort/output 进入原 TTS 协调器，不调用独立 say 冒充同轮回复。
4. 处理来源盒子工具 say 与最终文本重复播报，不能仅靠提示词保证一次输出。
5. 上线前核实正式上行授权、实时会话/fence、原身份生命周期与跨设备目标工具权限。

源码依据：`impo_devices/chat.py`、`turns.py`、`runtime.py`；Gateway 隔离工作区的 `phase6_gateway.go`、`internal/phase6`、`internal/voicecoord/reducer.go`。现有真实手工文本证据只证明平台协议往返，不作为设备 ASR 或跨设备执行证据。

实施范围：新增上行提交边界及模拟测试，默认不接入线上运行。代码已再次独立审查；发布及物理验收分别记录。

## P1 代码会审与验证

已新增 `impo_devices/uplink.py` 和 `tests/test_uplink.py`。两位原审查者均独立审查代码并通过 P1。Gateway 审查者实际复现了“SQLite 取消墓碑已提交、reducer 尚未保存”崩溃窗；现已增加启动对账及对账失败拒绝启动，匹配原 parent 的迟到回复测试覆盖该窗口。

本地取消状态与提交状态分离保存：`cancelled` 不会抹掉 `accepted/unknown`，也不表示远程工具已取消。上行账本只存 scope、散列、阶段与时间，不保存语音正文或 owner proof。账本独占锁、容量上限、同轮修订冲突和非法 UTF-8 拒绝均有测试。

最终使用 Python 3.12 `asyncio.timeout` 为整次 `channel.submit` 设置截止时间，覆盖锁等待、网络发送背压和 ACK 等待；到期保留 unknown，不重发。Gateway 审查者已完成最终差异复核并确认 P1 批准仍成立。

验证命令：

```sh
.venv-impo/bin/python -m unittest tests.test_uplink tests.test_chat tests.test_turns -q
.venv-impo/bin/python -m unittest tests.test_runtime tests.test_release tests.test_migration tests.test_container_entrypoint -q
```

第一组最终 38 项通过；第二组 37 项通过。Noise 使用既有官方 SDK 的假 VM 执行真实握手和 HTTP envelope；结果属于模拟协议验证。该 P1 阶段没有新线上 submit、设备命令、manifest 修改或部署；当时 runtime 未挂载 uplink。后续 P2 增量如下。

## P2 代码会审

2026-11-03：Gateway、持久回复、worker 和原 runtime 接线已经实现。`ls26_uplink_gateway_audit` 独立审查 Python consumer；`impo_frontend_trace_audit` 独立审查 Gateway glue、schema 与最终 worker，均明确通过**默认关闭、精确单设备、受保护试运行的代码范围**。具体合同见 [实施记录](LS26_UPLINK_IMPLEMENTATION.md)。不是线上或实机验收通过。

会审发现并已修复：

1. 同 client turn 更换 RunID 后，关闭开关可能漏查原 owner。现在同时查冻结 scope 下的 canonical turn key，禁止回退重做。
2. main 尚未检查启动错误，构造函数已启动后台 terminal outbox。现在通过配置/依赖门禁后才启动，失败时没有后台 canonical RPC。
3. Reserve 已提交但返回错误，原本地处理已结束，孤立 accepted 行仍可能获准上行。现在先撤原 run live context，再尝试持久取消；取消入库也失败时仍不能授权。
4. MySQL Ready 只检查列而未检查事务与唯一约束。现在同时验证 InnoDB、精确主键和 session/run 唯一索引。
5. 适配器本地拒绝超长回复后，Gateway 仍等待超时。新增原 key/proof 的幂等取消反馈；未知先读回，仅重试抑制，不重发聊天或回复。

父消息校验明确位于可信 adapter 的原 Noise 会话；Gateway 不宣称独立核验平台 ACK。首个完整短消息交接是本地策略，不能作为 Impo 整轮或远程工具已经结束的证据。

根代理完成 Python 上行/回复/runtime/release/migration/entrypoint 相关回归。真实隔离 MySQL 8.4 验证并发 reserve、claim 唯一性、重新连接恢复、取消不可复活；schema 强化后已复跑通过。凭据仅为新临时容器生成，容器已移除，原两个 BuildKit 容器保留。证据：[MySQL 验证](../.impo-devices/evidence/ls26-uplink-real-mysql-schema-20261103.json)。这不包括 mysqld 掉电恢复或线上数据库。

固定 SDK 的完整记录树校验通过；无 vendor、Reachy 或私有身份修改。正式 grant、来源 health-only 模式、目标工具权限、真实 ASR 和现场效果仍需分项验收。

## 20:35 部署前准入修复会审

现有test环境显式关闭全局response provider。原上行在此配置下会因decision为空拒绝全部输入，故新增仅目标+uplink enabled时生效的局部配置副本，使用已有FastDecide endpoint；原全局及其他设备不变。作者与独立审查者分别运行新增测试，目标开/关、非目标、显式provider保留、显式唤醒不调用HTTP、endpoint503不能通过上行准入均通过。history/speaker同步有效配置；独立审查通过，生产文件SHA256 `8222bd94ba8115d78a2d10289848c31aa969c46e69007b3a04a7f9bc2754b5a2`。根代理另完成Linux amd64 CGO/Opus定向回归与正式镜像构建、远端digest核验。

固定SQL运维工具另经独立源码审查：test限定、既有DSN、实际数据库目标散列绑定、缺表才单次DDL、DDL未知禁止重试、精确schema/trigger可见性及无trigger检查、独立运行时Ready；审查通过后根代理仅在test执行。实际g90已部署但上行开关关闭，设备离线故未签发新授权或执行真实ASR验收。代码会审、部署成功与现场通过继续分别记录。
