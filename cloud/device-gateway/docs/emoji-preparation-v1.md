# Emoji 只读提前准备协议 v1

> 2026-09-27 后续设备策略修订（已部署，整体验收未通过）：Reachy将晚到准入250ms与起播前实际接管worker的续准备区分，后者最多到首次物理起播后1.2秒，且句末/换段/取消/失效优先；提前prepare本身无权取得此预算。Gateway无需改代码或wire字段，不延迟音频、不等待ACK，Arcs Mini策略不变。首轮已STARTED但终点及恢复失败，设备保留保护锁。详见同工作区 `reachy-mini-runtime/docs/emoji-start-window-v1.md`。以下“不放宽250ms”描述保留为前批历史边界，不能误读为新策略对所有路径仍一刀切250ms。

## 任务边界

- 输入：Runtime 输出已封口的 Main 句段及通过准入的 emoji；设备已鉴权并声明提前准备能力。
- 输出：TTS 合成调用前发送一次可丢弃的准备提示；正式 schedule、原媒体起播和 execution 回执保持原链路。
- 涉及：`internal/phase6/coordinator.go`、`sentence_preparation.go`、`types.go`、`internal/httpapi/phase6_sentence_preparation.go`、`internal/robot/presentation_capabilities.go`；Reachy 的协议解析、只读准备缓存及运动执行器。
- 协议变化：新增可选能力 `preparation_protocol`、Control `presentation/prepare`。不改 schedule 2、execution 4、command_id 语义、数据库或 Agent RPC。
- 验收：`go test ./internal/phase6 ./internal/httpapi ./internal/robot -count=1`、同包 `go test -race`、`go vet ./...`；Reachy 运行 `python -m pytest -q tests/test_presentation_preparation.py` 及全量回归。
- 不做：不放宽 250ms 启动窗口或机械门限，不延迟语音等待动作准备，不预先移动电机，不改变半幅说话摆动、模型/情绪判断或官方动作内容，不修复无关出口数据库故障。

## 发布时机与职责

Runtime 已在句段封口时输出 emoji，不需要新增模型调用或 Runtime 实现。Gateway 已有 `synthesizeAndPlay` 在合成前持有不可变的输出段、delivery 与 emoji；新增可选 `SentencePreparationPort` 在调用 `Synthesize` 前发送提示。

提示不分配设备播放代次，不创建 pendingTTS，不写绑定/命令/回执数据库。正式句段绑定、持久化责任、schedule 与原媒体写者继续只在现有路径产生。TTS 失败、空音频或取消时，提示不能转为动作。

发送使用当前鉴权 Session 的 tenant/device、原 ConnectionEpoch、当前逻辑 owner；不相信设备 payload 的 device_id。已 recall/interrupted 的 Run 不发送提示。Control 写者忙则跳过；一次写入上限 25ms，不重试、不等准备 ACK。真实网络写失败仍按现有 WebSocket 规则关闭可能损坏的连接，不能声称它对断线绝对无影响。

## 能力协商与消息

只向同时满足以下条件的设备发送：`presentation-capabilities.v2`、`capability_revision=emoji-performances.v2`、`preparation_protocol=emoji-preparation.v1`、现有双通道/voice_state 与 sentence egress 开关已开启。

```json
{
  "action": "presentation",
  "event": "prepare",
  "schema_version": 1,
  "device_boot_id": "reachy-example",
  "capability_revision": "emoji-performances.v2",
  "control_epoch": "7",
  "owner": {
    "logical_session_id": "session-example",
    "session_generation": "1",
    "coordinator_epoch": "1"
  },
  "cue_id": "motion_example",
  "delivery_id": "synthesis_example",
  "emoji": "😂",
  "ttl_ms": 3000
}
```

- `cue_id`：与正式冻结 MOTION cue 使用相同的 tenant/device/session/run/output_segment 哈希，保证同一官方变体；不因代次变化创造另一个变体。
- `delivery_id`：诊断关联，不是播放发生证据。准备提示没有 command_id/plan_id，不登记 execution ACK，也不能授权媒体。
- `ttl_ms`：1–3000 的整数，不超过当前 expression 剩余有效期；设备从接收时用本地单调时钟计时，约束准备任务和姿态/入场候选。重复 cue 不刷新租约。实现可以另存单槽纯轨迹数学结果，但不能用它保留过期姿态、旧入场路径或执行权；复用前必须通过正式计划门控、当前姿态和朝向校验。
- 其余身份字段沿用既有约束；消息不超过 8192 字节、拒绝重复键、未知字段及错误类型。
- 旧设备未声明支持时完全保持原行为。**部署顺序必须先 Gateway 后 Reachy**：旧 Gateway 严格解析能力字段，会拒绝带新字段的握手，不能先单独更新设备。回退先设备后 Gateway。

## 设备准备与执行

1. 校验已授权 context、boot、Control epoch、revision 与本地 emoji 支持；关闭/故障/失联不接纳。
2. 最多一个原生准备任务、一个姿态候选、一个纯轨迹数学结果；3秒窗口内最多8个不同 cue，重复或同 cue 冲突不更新，忙时丢弃不排队。新cue替换旧缓存，已有前台运动或安全锁时不准备。
3. 只加载设备本地校验过的官方条目，做原名义全轨迹 IK、读取当前姿态、朝向适配及全入场路径预检。无下载、无声音边带、无电机写入、不获取仲裁 claim、不暂停人脸跟随。
4. 正式 schedule 和对应媒体身份到达后，沿用原执行 worker。候选未完成可与同一计算串行衔接，避免复制 IK 线程；姿态候选过期则必须重算入场，不能续租。可复用仍匹配cue/context的纯轨迹数学结果；不存在/失败/不匹配才走原全量计算路径。音频不等待 worker。
5. 真正执行前仍等待新鲜姿态稳定、真实 AUDIO_STARTED、原取消/代次/寿命检查。只有与候选起点满足原 0.5°/0.5mm 稳定容差，才复用原入场路径。
6. 缓存轨迹保留原来已经验证的**绝对目标**，不偷偷旋转到新朝向。姿态候选过期或头/天线变化但身体朝向差≤0.5°时，可保留原绝对 clip，仅重算完整入场路径；身体朝向变化更大时重新做全轨迹 IK。纯轨迹缓存不含旧入场路径、实测头部姿态或执行租约。所有实际 waypoint 与终点仍走原安全检查。
7. 插话、取消、待机、context/Control 变化、Media 失联及显式停止清除两类缓存并使在途计算结果失效；不强行终止 native 线程后再无限启动新线程。停机等待已拥有的计算退出。无TTS/schedule时最多残留一个同上下文的纯数学槽，不生成动作、资源占用或回执。

正常媒体START不是插话：只推进接纳门限、取消旧代次计划，不无条件清空当前/后续cue的只读准备。显式STOP/cancel仍清空全部准备；旧cue即使留有数学结果，也必须通过正式计划身份与新播放门限，不能借缓存执行。

`prepare` 永远不能生成 STARTED/COMPLETED、动作 claim、提前电机动作或解除故障锁。TTS 没有起播时，候选自动失效，不能靠提示续命。

## 可观测性和验收

Gateway：`device_gateway.phase6.sentence_prepare_sent` 与调试 trace 的 `prepare_sent/prepare_not_sent`；Reachy：`PRESENTATION_PREPARED/PRESENTATION_PREPARATION_SKIPPED`、`official_preparation_cache_hit/official_entry_cache_hit`，关联 cue/delivery，不记录密钥、音频及用户正文。

离线必须覆盖：准备早于 Synthesize、空合成不播放、能力序列化 roundtrip、旧设备无提示、跨设备/epoch 拒绝、提示与正式 cue 一致、零电机写入/零回执、准备中取消不发布缓存、重复不续命、姿态变化重算、缓存过期、准备失败后正常执行、真实音频门控。

真机另验：冷启动首轮与多轮、短句与长句中间 emoji、人脸跟随姿态变化、准备期间插话、待机再唤醒、断线重连、空/失败 TTS。记录提示发送/准备完成/真实起播/动作 STARTED/终点，结合播放器完成与人工观感。**离线通过不等于 CUE_LATE 已在真机消失；准备不足或持续姿态变化仍可合法跳过。**

本批已于2026-09-27按先 Gateway 后 Reachy 部署，健康检查通过；未提交、未推送。两轮动作仍 CUE_LATE，原因见下方真机结果。既有半幅说话摆动仍单独保留未提交。

### 本轮离线结果

- Gateway 三个受影响包完整回归通过；契约路径使用 `AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts`。首轮两项契约形状测试因默认指向另一台电脑而失败，设置现有路径参数后重跑，未跳过或修改断言。
- Gateway `go test -race ./internal/phase6 ./internal/httpapi ./internal/robot -run 'SentencePreparation|SentenceEgress|Emoji' -count=1` 通过；`go vet ./...` 通过。
- Reachy 全量：857 passed、3 skipped、6 subtests passed（142.56秒）。3项跳过为本机既有 Opus 依赖缺失，不是新增功能跳过。随后仅补充“身体朝向改变重算”测试，提前准备专项最终20例通过（3.27秒），没有改动 Reachy 产品代码。
- Agent 工作区要求的 `make scan` 因没有安装 `ast-grep` 未能运行；要求的 Go 技能未安装。本批最终没有改 Agent Go 源码，仅新增边界文档，不将该缺口冒充通过。
- 以上为开发阶段离线结果；后续部署与真机结果如下，不用离线通过代替实机结论。

### 2026-09-27 部署真机结果

Gateway PID88096→8555，Reachy PID7734→10713；Agent和daemon未变，原配置保留。机载完整861项、6子测试通过，无跳过；两轮真实模型/TTS对话、四段设备Opus播放completed，零丢帧/播放失败。但两个emoji动作均CANCELLED/CUE_LATE，无STARTED：只读准备完成后，提示到schedule分别等待5090ms/3174ms，超过当前3秒候选寿命，没有命中准备缓存。因此本批部署健康通过，动作验收未通过，尚需补齐准备生命周期与播放队列等待的协作。未放宽原门限，最终安全待机、输入过滤恢复。详见同工作区 `reachy-mini-runtime/docs/emoji-preparation-deployment-20260927.md`。

后续排队修订：上述设备缓存拆分已在源码实现，尚未部署重验。本修订不改消息字段、版本、Gateway产品代码或Agent，原3秒姿态候选和250ms执行窗口不变。新增设备日志 `official_geometry_cache_hit` / `official_heading_cache_hit` 用于区分数学结果复用和旧姿态候选命中；不能把命中日志当作动作完成。

排队修订离线结果：Reachy专项37项通过，全量875 passed、3 skipped（native libopus缺失）、6 subtests passed；首次沙箱本机端口权限失败经授权全量重跑通过。修订仍未部署、未提交、未推送，真实缓存命中和动作完成需另验。

最新状态（2026-09-27，覆盖上面开发阶段的“未部署”状态）：排队缓存修订首次真机仍失败，进一步定位正常媒体START调用interrupt清空准备。分离普通换段门限推进与显式取消后再次部署，仅Reachy应用更新，Gateway/Agent未变。机载881 passed、6 subtests passed，无跳过。两轮😂 laughing1/😌 serenity1均设备STARTED→COMPLETED且回执STORED，prepare→schedule 5569ms/2276ms分别覆盖过期几何与有效候选命中；四段Opus播放完成，本轮零CUE_LATE/播放失败/丢帧/安全故障，最终待机、输入过滤恢复。仅此两轮专项通过，非所有场景稳定性结论。详见 `reachy-mini-runtime/docs/emoji-queue-media-start-deployment-20260927.md`。本批仍未提交/推送。
