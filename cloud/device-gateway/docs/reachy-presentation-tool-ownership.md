# Reachy 句段表现工具归属修复（2026-09-22）

## 边界

- 输入：Reachy 0.16.1 的完整 MCP `tools/list`、已认证连接的句段能力。
- 输出：已协商句段模式下，Runtime 只有语义意图/约束入口，没有重复的普通点头、摇头和实体表情工具入口。
- 本仓库文件：新增 `internal/httpapi/phase6_presentation_owner_test.go` 和本文；**不改 Gateway 生产逻辑**。设备代码改动见平行 `reachy-mini-runtime` 的 `tools.py`、版本号与 `docs/MCP-TOOL-TIERS.md`。
- 协议：使用已有 `_meta.lifelike.presentation` 归属过滤；设备补充 `{ "owner": "sentence-expression.v1" }`，不声明 legacy `bindings`，不添加意图到旧工具的映射；protobuf、schedule/execution、数据库不变。
- 不做：不修改 Runtime/LLM Gateway，不部署或重启，不改冷却/过期窗口，不处理其他验收失败，不推送。

## 根因与修复

2026-09-22 真机同一 Run 先调用普通 `self.reachy.nod`，随后又发句段点头；后者被设备 foreground_cooldown 取消。`phase6SessionCapabilities.Resolve` 原已在有完整 sentence capability card 时排除 `lifelike.presentation` 所属工具，但 Reachy 没给这些工具上报标记。

Reachy 0.16.1 标记 `self.reachy.nod`、`self.reachy.shake_head` 和 `self.reachy.play_emotion`。最后一个包含 yes/no，也必须移除模型旁路。Gateway 无需硬编码 Reachy 工具名或硬件形式，只沿用现有通用归属过滤。

过滤只影响给 Runtime 的冻结设备工具快照：原始 MCP 目录、本地实现与受控调试调用仍保留；未启用句段模式的旧连接仍可走旧工具。停止、静默反馈、音量、拍照等其他工具不受影响。冷热策略不能替代归属过滤，因为 cold 工具仍能按需发现。

归属元数据改变 catalog version/hash，客户端应用版本也递增；实际部署必须重连并刷新完整目录。不能把旧 Run 冻结快照直接改成新权限；当前运行中的 0.16.0 不因这些源码改动而自动修复。

## 回归与验收

新增测试经过真实 MCP JSON 解码 → Session 原始目录 → `Resolve` → canonical Runtime protobuf 快照 → `validatePhase6DeviceToolRequest`，覆盖：

1. 协同开启后三个旧工具均不可见，猜测旧工具名不能通过新快照执行校验。
2. `AFFIRM/NOD` 的句段能力卡仍保留。
3. 原始目录不丢项；系统/业务工具继续可见、可校验。
4. 关闭句段 rollout 时旧工具保持可用。
5. 添加元数据后 catalog version 必须变化，不能复用旧缓存身份。
6. 归属声明不产生 legacy emotion-to-action bindings。

```sh
GOWORK=off go test -race ./internal/httpapi -run '^(TestSentencePresentationOwnedToolsHaveOneModelEntry|TestSentenceCapabilityRequiresRolloutFullCatalogAndOriginalLiveLinks|TestSentenceCapabilityCardOnlyOffersAdvertisedSentenceExtensions|TestDeviceToolModelExposure|TestDeviceToolExposureSurvivesCanonicalWire|TestExposureChangeInvalidatesDeviceCatalogVersion)$' -count=1
```

默认使用独立夹具；设置 `REACHY_MCP_CATALOG_FIXTURE` 可传入当前 Reachy Python 真实分页目录合并后的 `{ "tools": [...] }` JSON。该文件仅是测试输入，绝不读取设备凭据、控制设备或改变生产目录。

这修复的是重复入口，不保证模型总能选中意图，也不意味着取消恢复、句段过期或真实插话已通过。真机验收需另行部署、发出明确点头请求，关联新 snapshot、无普通点头工具调用、句段 schedule 和 motion execution 终态。

## 本轮结果

使用 Reachy 0.16.1 当前源代码实际分页目录（4 页、39 项）作为夹具，上述 6 个 Go 测试 race 通过；归属过滤、完整能力和扩展能力 3 项测试以默认独立夹具重复 10 次通过。新模式保留 36 项普通工具，旧模式 39 项；原始目录不被过滤或篡改，明确点头的句段能力仍保留。`GOWORK=off go vet ./internal/httpapi`、diff 检查通过。

Reachy 最终全量模拟为 628 passed、3 skipped（本机缺少 libopus）、6 subtests passed。未做新版真机复验；本仓库仅新增测试/本文，未改运行中的 Gateway，未部署/重启、未推送。已有 `docs/sentence-expression-v2-closeout.md` 的未提交内容属于原工作区，保留且不包含在本次提交中。
