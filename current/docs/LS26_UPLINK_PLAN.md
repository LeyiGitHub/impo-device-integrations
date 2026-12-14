# LS26 设备语音到 Impo 实施方案

2026-11-03 21:14 方向已更新：用户选择 LifeLike 保留主对话、仅跨设备操作委托 Impo；全量ASR转发试运行已结束并关闭g94。后续按[LifeLike主对话与Impo任务工具](LS26_LIFELIKE_IMPO_TOOL.md)继续，下文保留为旧全量上行方案与证据，不再作为当前运行目标。

日期：2026-11-03（Asia/Shanghai）。状态：两位独立 agent 已通过 P1 方案与本地边界代码会审，P1 实现及离线验证完成；P2 线上接线与启用仍有明确门槛。未启用线上上行。见 [会审记录](LS26_UPLINK_REVIEW.md)。

实施增量：P2 的 Gateway/worker/runtime 代码已落地，正式路径、默认关闭配置、持久恢复和试运行限制见 [实施记录](LS26_UPLINK_IMPLEMENTATION.md)。以下阶段描述保留为原方案；以实施记录和会审结论区分已完成代码与尚未完成的线上/物理验收。

目标：用户对首台 LS26 说话，经过现有 LifeLike 语音识别，把获准的最终输入送给原账号的 Impo；由 Impo 调用账号已授权且在该会话可用的设备工具，并把关联回复送回这台盒子。继续使用现有网络 Gateway、原 Gadget 身份和专用持久卷，不要求 Mac 或 USB 参与运行。

## 已有基础与真实缺口

- 原 Gadget 的 `ChatChannel` 已通过同一 Noise 会话上的手工文本 submit/subscribe 真实协议验证；`TurnReducer` 已有 parent/message 关联、持久去重和取消墓碑。见 [聊天协议](CHAT_TRANSPORT.md)。
- 网络 `speaker.say` 已通过设备回执和人工听测。它是独立输出，不能直接当作某轮 ASR 的回复通道；当前限制 80 字/320 UTF-8 字节。见 [播报验收](LS26_SPEECH_ACCEPTANCE.md)。
- Gateway 有最终 ASR、语义 EOU、人声/唤醒证明、单轮协调及播放 fence。缺少把这些准入结果正式交给 Impo 的持久事件出口和 owner 分支。
- 配对凭据仅代表原 Gadget；不能拿它直控其他 Gadget。跨设备操作交给 Impo 自身的账号工具权限。当前 Gadget 会话能否看到目标工具必须做真实协议验收；不实现 `device.route`、盗用目标配对或扩展第二台设备适配器。
- 没有已验证的 Gadget 服务端整轮结束/远程 Agent 取消合同。停止盒子播放、忽略迟到回复和撤销已经提交到 Impo 的设备操作是不同能力。

## 选定链路

```mermaid
sequenceDiagram
    participant U as 用户与 LS26
    participant G as LifeLike Gateway
    participant A as 原 Gadget 云端适配器
    participant I as Impo
    participant D as 其他已授权设备
    U->>G: 现有唤醒与音频
    G->>G: 最终 ASR 与语义 EOU 准入
    G->>G: 冻结本轮 owner 与取消 fence
    G->>A: 持久 accepted_final 事件
    A->>A: 验证实时归属并持久化提交 intent
    A->>I: 同一 Noise 会话 chat/stream 一次
    I-->>A: 提交 ACK 与 parent ID
    opt 该会话确有目标工具权限
        I->>D: 已授权设备命令
        D-->>I: 实际结果
    end
    I-->>A: chat/subscribe 关联最终文本
    A->>G: 同轮回复与稳定 delivery ID
    G->>U: 唯一 TTS 与播放协调器
    U-->>G: 关联 started/completed 或 cancelled
```

LifeLike 负责识别、设备会话和音频播放；Impo 负责本轮语义回答与工具编排。每轮 owner 只能为 `lifelike` 或 `impo`，必须在任一 Agent 派发前冻结。选择 Impo 后，即使提交超时或授权到期，也不得自动把同一轮交给 LifeLike 重做。

首期只启用精确配置的这一台设备；切换策略在轮次之间生效。默认 `lifelike`，未具备正式授权和事件出口时维持现状。首期接受一次最终 ASR，提交后到来的修订不作为新命令重复提交；需要重新确认时等待新的真实用户轮次。

## 三个接点与实现边界

### 最终输入与 owner

在 Gateway 现有最终输入准入之后、调用本轮 Runtime 之前选择 owner；不得在原始 `RecognizeEvent`、Dev Console 或日志处镜像文本。`processPhase6FinalASR` / `phase6FinalASRInput` 是审计入口，真正接入点须保留其下层尚未完成的人声、语义、版本和资源验证；不能仅在函数入口加早退绕过验证。

拟新增的受保护事件合同至少包括：可信 user/tenant/product/device/source node、Gateway session、connection/audio/media/session/coordinator epochs、client_turn_id、utterance_id、revision、最终文本、准入时间、绝对截止时间、冻结 owner 和 owner proof。事件由 Gateway 产生并持久化，所有字段均不是对外客户端自报即可获得的权限。身份从部署授权映射取得，收到事件后逐项比对，并在真正派发前再核实实时归属、会话和 fence。

候选内部对象中的 owner proof 必须解析到服务端原始冻结的 capture fence；不能从后来查询的 context 取新 fence 给旧输入授权。pre-ACK 尚无 Runtime run ID 时也必须独立持久取消，不能依赖原 Runtime 的 run ID 取消逻辑。

正式传输使用同 Pod 回环或已有私网受保护入口，独立能力授权，保持公网路由不变。事件是有界 outbox，可重复投递；适配器以稳定 turn ID 去重。owner 与 outbox 必须原子持久冻结，重启或配置变化不得让同一轮重新选择 LifeLike。事件 ACK 只代表适配器已持久接纳，不代表 Impo 接纳，更不代表其他设备执行。

具体准入必须保留 `ProcessPCM` 的 capability/FinalTurn Validate、`phase6CanonicalRuntimePort` 的 partner authorization，并等待 response decision 明确允许后才创建 Impo outbox。不能沿用“先提交 Runtime，再抑制输出”的异步模式，因为 Impo 可能已经触发其他设备副作用。

### Impo 提交与恢复

复用固定 SDK `f554294432dc0af7c5aadbbfa916e5b212f5503c` 和当前 `RestrictedSession`，先订阅再提交，不建立第二个在线身份。以可信 scope + Gateway session + client_turn_id 派生稳定 request ID；同轮不同 revision/body 冲突拒绝，不能通过换 event ID 逃逸去重。

新增独立上行账本，保留原核心、网络操作库和配对状态。先持久提交 intent，再调用 `ChatChannel.submit`。崩溃/断链/超时一律保留可能已提交状态，不自动重发、不换 ID；重启后原 parent 与取消墓碑继续隔离迟到回复。首条最终消息或静默超时不当作服务端整轮结束。

P1 只实现提交边界，不声称回复可恢复交付。现有 `TurnReducer` 先持久标记 emitted，随后回复仅进入 `ChatChannel` 内存队列，崩溃可能丢失；P2 上线前必须改成持久待交付/显式消费确认并消除跨文件窗口，再接 TTS。不得通过清除 emitted 重播修复。

上行录音不重复上传：首期利用现有最终 ASR 文本。日志只存关联 ID、阶段时间和文本散列；必要的正文仅存在私有持久状态，实施前明确保留上限及清理方式。不把新的设备来源输入并入之前用于故事测试的桌面长会话，使用稳定且显式的设备 chat session；实际会话归属在平台核验。

### 回复、打断与其他设备

只有 ACK parent 匹配且完整 ready 的最终消息可以进入回复待交付。消息 ID 去重；派发 TTS 前再次确认原轮仍拥有当前会话和捕获 fence。Gateway 将回复接入同一输出准入和播放协调器，显式关联 request/parent/message/turn/run/output/delivery；不能刷新 context 后把旧回复包装成新的独立 `speaker.say`。

先支持短文本单次回复；超过现有安全边界明确拒绝，不静默截断或分段重播。流式分句、长故事续播、自动总结暂不作为首期实施项。

现有 `speaker.say` 的 external lease 拒绝仍活跃的语音 Turn，因此同轮回复须从 RuntimePort/output 进入 `ProcessPCM` 原 presentation/TTS 通路。还须处理 Impo 自行调用来源盒子的 `speaker.say` 与最终回复播报重复的问题：P2 必须取得可靠关联并选择唯一输出，或在平台会话权限层禁止来源盒子独立 say；仅靠 prompt 提示不作为保证。

用户开始新一轮/打断时，Gateway 立即按现有机制撤销旧播放 lease，适配器持久取消墓碑并隔离迟到文本。当前仅能保证本地输出抑制，不能声称 Impo 的远程工具已取消；工具结果未知时不自动重试。首期跨设备验收从只读状态查询开始，再对已授权的一个可逆动作做一次测试。若平台不提供目标工具，本轮标记权限缺口，不开发旁路控制。

## 分阶段实施与会审门槛

| 阶段 | 交付 | 进入下一阶段的条件 |
| --- | --- | --- |
| P0 | 方案及两位独立 agent 会审；修订阻断项 | 每位审查者明确通过可实施范围，不以条件通过代表全链路可发布 |
| P1 | 新增默认未挂载的上行边界模块：持久提交 intent、scope/turn/body 去重、显式取消、调用既有 ChatChannel；故障注入和真实 Noise 假 VM 集成测试 | 代码独立审查通过；不修改线上 runtime、manifest、vendor 或私有身份 |
| P2 | Gateway 正式 accepted-final outbox、单轮 owner 与绑定回复入口；适配器接入原注册会话 | 真实 owner/fence/取消与持久恢复测试；核对 dev_v2 最新基线及与既有 LS26 增量的差异；完整正式授权与发布包可审阅 |
| P3 | test 环境首台灰度；只读核验实际 source node、归属、会话和 grant | 平台文本往返及目标设备只读工具权限通过，原下行回归通过 |
| P4 | 用户真实发声 → 最终 ASR → Impo → 回复/目标动作 → 盒子听测 | 一次指令一次派发、实际设备结果、打断后旧回复不出声、重启不重放；独立供电与 Mac 关机另验 |

P1 已在 P0 通过后完成本地实施，新增 `impo_devices/uplink.py` 及其测试，原 runtime 未接线。P2 的接口是拟新增设计，不假称现有 HTTP 路由；任何上线启用须先完成真实 Gateway 接线、权限、基线和代码会审。现有试运行 grant 文档到期时间为 2026-11-03 20:25，不能假设覆盖新增上行能力或长期运行，发布前核实当前状态及新能力授权。

## 验证与耗时

模拟覆盖：重复/乱序/修订 final、跨账号/设备/session、陈旧 epoch、截止时间、提交前后崩溃、ACK 丢失、取消与 ACK 并发、迟到及无 parent 回复、正文冲突、账本容量和持久化失败。将本地状态、真实 Impo 协议、设备回执、人工物理效果分栏记录。

每轮记录用户音频结束、ASR final、EOU 接纳、outbox 持久、适配器收到、提交开始/ACK、首个关联最终回复、TTS 首 PCM、设备 started/completed。进程内时长使用单调时钟；跨服务保留 UTC 和时钟误差，现场第一声另记。Impo 内部队列/模型/工具计时未开放时保留缺口，不把提交 ACK 当回答完成，也不承诺固定响应秒数。

回滚：先禁止新 Impo owner，保留在途轮次及取消墓碑，停止上行消费；只在下一新轮恢复 LifeLike。不得重放未知请求或启动 Mac 旧库。原下行 health/say 按其既有授权和状态独立运行。
