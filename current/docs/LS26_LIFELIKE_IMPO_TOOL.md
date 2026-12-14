# LS26：LifeLike 主对话与 Impo 跨设备委托

## 23:31 接续结果：隔离候选已实现，线上保持原版

用户要求保护原LifeLike可用性，新代码在独立分支提交，不合回共享分支、不部署。Gateway `0287692`、Runtime `cc7a187`、Python `bbe90e3`均在`codex/`分支且干净。原轮冻结/授权、只读Action及READY回执核验、私网mTLS provider、同原Noise会话与独立持久回执接线已实现并独立会审；下文“待实现接口”描述为上一轮历史缺口，以本段为准。

可选工具配置、证书或服务故障不使普通Gateway/Runtime/Noise退出；慢provider有独立发现预算。回执账本损坏、错来源、孤立任务在监听前拒绝；HTTP成功不视为原轮应用，结果未知不重投，原截止时间后只关闭本地等待。任务授权文件独立，不改原control grant、pairing、身份或旧账本。固定SDK48份记录均逐一核对，不改SDK版本或原vendor；新副本只补齐运行源码包遗漏的原始支持文件。

完整Python回归、Go focused/vet、冻结Linux amd64 CGO及新任务race通过；真实Go客户端→Python mTLS/HTTP→固定SDK Noise仿真也通过。authority与下游目标仍为fixture，新链路真实平台/设备/物理效果未验收。scan/codegraph缺工具，diagnose真实层仍UNEVALUABLE。

23:31线上只读核查：Gateway g94、Runtime API/worker g79镜像与Pod模板未变，全容器ready且重启0。没有部署、新注册、grant或设备动作，普通LifeLike实机听测也没有在本轮重做。**生产target_authorizer仍为None，任务入口保持关闭**；缺的是首个已接入目标及其真实权限核实/授权实现、证书与独立grant挂载、正式注册和受控原轮验收，不是再次登录既有后台。

详细合同及回滚：[Python任务入口](../.impo-devices/worktrees/ls26-lifelike-task/docs/LS26_TASK_HOST.md)、[发布/回滚](../.impo-devices/worktrees/ls26-lifelike-task/deploy/LS26_TASK_ROLLOUT.md)、[最终候选证据](../.impo-devices/releases/20261103-lifelike-task-final-233225/READY.json)。回滚先关准入、撤本次policy/registry并保持provider拒缓存调用，再回旧镜像；不全量覆盖Deployment、不删状态、不补发。

---

2026-11-03。用户已选择：LifeLike 继续负责对话，需要跨设备操作时调用 Impo，再把结果接回原轮回答。本文替代全量 final ASR → Impo owner 的运行方向，保留旧上行试验的代码、账本和实机证据。

## 目标接法

```mermaid
flowchart LR
    D[首台 LS26] --> G[原 Gateway / ASR / 判停]
    G --> L[LifeLike 原对话轮次
角色、记忆、编排]
    L -->|仅明确跨设备请求| T[受限 Impo 任务工具]
    T --> I[原 Gadget 的同一 Noise 链路]
    I -->|关联平台回复 / 可核验执行证据| T
    T -->|原 run / turn / action / generation| L
    L --> P[原 TTS / 播放 / 打断]
    P --> D
```

普通聊天不进入 Impo。LifeLike 始终持有主轮；工具桥不调用 TTS、speaker.say 或旧上行 /reply。不会把 Impo 工具放进盒子固件实际 MCP 能力目录。SDK、配对、专用 PVC 和历史防重放数据保持原样，不扩展其他设备实现。

## 已执行的运行切换

21:10 原全量上行试运行结束，CAS 停 g92、确认原 Pod 退出，再启动 g94：Gateway `LS26_UPLINK_ENABLED=false`，adapter `uplink.enabled=false`，Phase6 cutover / 原 grant 身份选择 / 上行表和取消墓碑保留。原 node 21:10:19 重新注册，两容器 ready、重启0；没有续发旧 grant，没有重发语音或播报。下一条新语音使用原 LifeLike Runtime；这次配置恢复不等于新的人工听测通过。

原产品 dev revision4 仍为 health-only；原 say grant 已20:25到期，上行 grant 21:10到期。桌面主动 say 尚未恢复授权，不能把恢复 LifeLike 主对话说成所有历史控制能力都已恢复。

## 独立委托合同

- `TaskContext.owner` 固定 `lifelike`；固定原账号/来源设备 scope、LifeLike session/run/turn/tool-call/action/execution/generation、当前 epochs/fence 和绝对截止时间。
- `TaskSpec` 仅允许经过核实和显式批准的目标、命令与参数。没有任意提示词、URL、代码或调用者自报归属。自然语言请求内容不能授予远端目标权限。
- 每个来源 scope/session/用户 turn 只有一个固定委托槽位。模型换 tool-call/action、重启或参数修订不能创建第二次远端操作；正文/目标/参数冲突明确拒绝。
- 先持久 intent，再提交；ACK 丢失、超时或断线进入 unknown，只查询原任务，不自动重发。使用独立 `task-bridge-v1.sqlite3` 和任务聊天状态，不覆盖全量上行账本。
- 原 run/turn/action/generation 仍然有效且权限再次核验后，才准备一次工具结果交接。LifeLike 被打断或取消后保留任务墓碑，迟到回复不进入新轮。
- 原平台注册会话和原身份进程锁复用；全量上行 worker 与任务桥不能并行占有同一任务聊天通道。

结果必须区分：

```json
{
  "submission_state": "accepted",
  "platform_replies": [{"source": "correlated_platform_text", "message_id": "...", "parent_id": "...", "text": "..."}],
  "tool_result": null,
  "execution_state": "unknown",
  "remote_turn_state": "unknown",
  "physical_observation": {"state": "not_observed"},
  "remote_cancel_confirmed": false
}
```

收到“已完成”等自然语言也不能提升为机器执行成功。原 ChatChannel 目前只核实提交ACK及parent关联的最终文本，没有验证到远端整轮终态、目标设备原始工具回执或远端取消合同。旧80字/320字节是直接播报限制，不当作新任务结果的成功条件。

## Runtime 正式工具接点

当前 test Runtime 与最新 `origin/dev_v2@25fec9a` 一致，原目录有其他任务的两处未提交修改，本轮不修改。新开发隔离在 `/Users/wyg/工程/lifelikecloud/.worktrees/ls26-impo-task`，分支 `codex/ls26-impo-task-20261103`。

既有 Runtime 原 MCP client 可在 tools/call 的 `_meta` 传递原 run/turn/action/execution/generation、tenant/product/device/session/connection_epoch；结果回原 ToolResult / 模型续轮，不需要 Gateway 伪造固件工具。

部署前检查发现三个实际缺口：

1. MCP `VisibleTools` 原先忽略 scope，发布策略没有精确 tenant/product/device 选择器。候选已新增 `scope_grants`：字段缺省维持旧工具；显式空/null/非法或重复 selector 拒绝该工具；精确三项匹配才可见且可执行。选择时的 `RequireScopedGrant` 贯穿执行，策略后来省略 grants 也不能降级为全局放行。
2. 客服 Main 会过滤一般工具。候选已新增默认关闭的精确 source-device/server/tool 配置，只追加已经过 scoped policy 授权的一项，保留知识等原工具；不打开整个目录或全局切换客服模式。配置前缀 `AGENT_RUNTIME_SUPPORT_MCP_TOOL_`，后缀 `ENABLED`、`SOURCE_DEVICE_ID`、`SERVER_ID`、`TOOL_NAME`。
3. 现有 MCP `_meta` 不包含绝对 deadline/timeout。候选已补最早有限截止时间与超时；HTTP取消只能终止本地等待，不代表 Impo 远端工具取消。

以上 Runtime 候选已完成 focused 包测试、全模块 vet 和独立会审，尚未部署。保持原 `device_route → receipt` 原轮续接；目前只播保守状态，尚未实现根据正式远端执行结果组织业务回答。新平台回复文本不会直接变成“设备完成”。

## 当前实现与验证范围

- `impo_devices/task_bridge.py`：独立持久去重、同轮槽位、未知不重发、取消及迟到回复抑制已实现。独立会审发现并修复了等待 ChatChannel 提交锁时取消仍可能晚发的竞争，使用真实 `ChatChannel.submit` 方法的离线竞争测试复核通过。
- `impo_devices/task_mcp.py`：纯 MCP `2025-11-25` JSON-RPC handler 已完成并独立会审。兼容真实 Runtime 的 signed-int64 / UnixNano ID；认证、原轮解析和回执验证均由真实 host 注入，缺省拒绝。响应与待确认交付凭据分离，HTTP发送不能自动确认原轮应用。没有启动 HTTP listener 或新 Noise 会话。
- Runtime 隔离工作树共15个源/测试文件，默认关闭的单来源工具路由与权限重验已独立会审通过。未修改原工作区中其他任务的文件。
- `make scan` 和 `make codegraph-sync` 因缺少 ast-grep / codegraph 退出127，不能记为通过。`REG-MCP-002` 仅 L1 fixture 通过；L2/L5 为 `UNEVALUABLE`，不是线上或实机验证。
- 当前 test Nacos registry/policy 已经通过既有受保护服务身份只读查询成功，registry有8个服务，尚无 Impo provider。该步骤不再缺用户登录；缺的是新 provider 的真实接线和发布。

候选冻结包含源/测试文件、原基线修改补丁、哈希和诊断报告；主进程再次执行五个 focused 包通过（命中测试缓存），不替代独立会审的非缓存运行。21:30/21:32的两份中间候选已保留并标记 superseded：末轮交叉会审发现 Runtime 实际使用 UnixNano 量级 JSON-RPC ID，需要 Python 精确兼容 int64；另把“Impo已返回”修正为“任务桥接工具返回状态”，避免本地 unknown 被误认成平台回复。最终制品以本页后续记录为准。

**最终离线候选**：`.impo-devices/releases/20261103-lifelike-impo-tool-reviewed-213507/READY.json`。包含固定 SDK 完整树核验通过的 Python 源码包、Runtime 15文件候选与补丁、精确源/包哈希、诊断及主进程最终测试记录。Python最终94项为离线回归；Runtime五包最终通过（support/application/cmd新运行，另外两包缓存），此前独立非缓存检查通过。最终文案调整后，主进程再次全模块 `go vet ./...` 通过，源码哈希与冻结包一致，记录于同目录 `FINAL_VERIFICATION.json`。不是发布或实机证据；原始私有状态、vendor、Reachy及线上注册表没有被这些制品改写。

## 已定位的真实接线缺口

现有 Gateway 的受保护 `GET /internal/integrations/v1/ls26/voice/context` 会返回5个 epochs 和 `readiness.external_input_fence`，但它只是当前设备快照，没有绑定原 `run/turn`。不能在工具调用时读取它，再把当前值当成原轮证明。

候选 Runtime MCP client 已透传 `connection_epoch` 的位置，但原 Gateway `phase6GatewayTurnCommand` 当前只填 `product_id` / `support_required`，尚未在该接点填真实 connection epoch。`GatewayTurn.Speech` 已有 audio epoch，Runtime也持久保存 `Run.Speech`，可作为下一步核对原轮身份的实际接点。原全量上行 `/authorize` 硬性要求 owner=impo 和旧上行开关，不能复用为 LifeLike 主轮授权。

因此仍需在原轮准入时固定真实连接/语音 fence，并经受保护服务核验；另需可核查的 Runtime 原 action 结果接收记录。不能用新回调的固定 True、HTTP200 或临时当前快照替代。

最小增量接线已明确：在 Gateway `phase6CanonicalRuntimePort.RunFinalTurn` 发送 command 前冻结独立 LifeLike lease；收到 `RuntimeAccepted` 后绑定 Runtime 实际生成的 run/turn/generation，不能绑定 Gateway 最初的临时 run。新 `/ls26/tasks/context` 和 `/ls26/tasks/authorize` 仅查此原 lease，并核验当前原 ctx、scope/fence 和独立任务授权位；重启失去原 live lease 时拒绝，不重建原任务。旧 Impo owner 表不改。

Runtime 的工具执行表、Action结果和 Main READY cursor已有持久记录。只读回执接口需要同时核验原 run/execution/generation、真实 `ToolRequestPayload.CallID` 和 READY continuation 中的对应结果；单独 Action 终态不足以证明已接回。原 `CompleteExternalAction` 是写入接口，不用于伪造同步工具确认。上述接线接口仍待实现和部署。

## 启用前必须完成

- Python任务边界、Runtime单设备可见性/执行校验和原结果续轮分别测试并独立会审。
- 核实当前 Gadget 会话真正可见的目标工具及账号授权范围，以及真实工具结果/读回合同。现有配对不直接授予访问其他 Gadget 的权限，消息经账号 Impo agent 处理；本地白名单和提示词不能当成远端权限证据。未证实新的平台专用 API 是唯一可行路线。
- 核实原 Runtime 原 run 的当前身份/epochs/fence 如何经受保护 resolver 提供给桥接器；不得用零值或调用者字段补造。
- 准备私网、受保护的真实 provider 与正式 Nacos registry/policy、Control能力发布；代码/本地fixture不当作注册成功。
- 只在上述合同可核实后启用：普通聊天仍走LifeLike；一次真实语音触发一个已授权的跨设备只读任务；原轮接回结果并发声。再验一次可逆操作、取消/迟到、重启不重放。

当前没有发布新工具、修改 Nacos、部署新 Runtime、添加目标权限或启动新的委托试运行。这里的“代码通过”均为本地离线验证；新链路的真实平台协议、设备执行和人工物理效果均未验收。
