# Emoji 直达设备表演协议与实现说明

> 后续协议调整见 [Emoji 设备本地选择协议 v2](emoji-device-local-v2.md)：新版不再上报或保存设备逐项 emoji 清单，以下 v1 清单协商描述仅用于旧版兼容。

## 1. 任务边界

- 输入：已认证连接的设备能力、Main 任意句段末尾的单个白名单 emoji、该句段真实音频身份、设备本地官方录制资源。
- 输出：同一个 emoji 随原音频句段下发；设备选择一个确定的官方条目，完整执行录制轨迹并报告 STARTED / COMPLETED / CANCELLED / FAILED。
- 不做：不部署、不操作真机、不升级 SDK / daemon、不播放官方音效、不修改鉴权/数据库结构、不改变独立情绪/声音风格判断、不开放 Main 触发睡眠/电量事件。
- 原有兼容代码仍可服务旧设备；新版 emoji 路径不经过 AFFIRM、CELEBRATE 或 action_constraint。
- 映射由 LifeLike 制定，不是官方 emoji 语义标准。官方仅提供命名与描述的录制动作。

## 2. 职责与调用链

Main 正文 + emoji → Runtime 清除 TTS 中的句尾标记并绑定句段 → Gateway 校验冻结能力和 Run 配额 → 真实音频出口冻结 schedule → Reachy 本地选择官方录制 → 三层仲裁唯一写入器 → 物理端点核对 → execution 回执。

| 模块 | 职责 | 不负责 |
|---|---|---|
| Runtime | 根据设备冻结的白名单提示 Main；任何一句可有标记；解析 Unicode / ZWJ；正文与标记绑定；保留情绪与声音风格 | 不选择官方文件，不输出动作意图 |
| Gateway | 校验版本、能力、禁止动作、有效期、一次 Run 一次配额；保留原 boot/session/generation/audio 身份；原 emoji 下发 | 不选择变体，不转换动作意图，不依据型号猜实现 |
| Reachy 机载应用 | 持有 53 emoji → 81 条目映射、固定版本资源与 SHA-256；按 cue 身份选一个；安全校验、全轨迹播放与回执 | 不因取消/重试换动作，不把多个候选连播 |

同组选择为 hash(mapping version, source revision, cue_id, emoji) 对候选列表取模。相同命令必定选择同一条目；不同 cue 可以选择不同条目。只在用途近似的已评审分组内选择，不把数字后缀当作强度。

## 3. 版本与字段

| 层 | 版本/字段 | 规则 |
|---|---|---|
| Runtime ↔ Gateway | emoji-expression.v1 / emoji-parser.v1 | 复用现有字段，不新增 protobuf 字段 |
| 新映射约定 | mapping:emoji-direct.v1 | 与历史 emoji-map.v1 互斥，歧义关闭动作 |
| 设备能力 | presentation-capabilities.v2 + capability_revision=emoji-performances.v1 | semantic_tokens.MOTION 只列出允许 Main 使用的 emoji，不列旧意图/动作约束 |
| 冻结句段能力卡 | sentence-expression.v1 / emoji_direct:emoji-direct.v1 + emoji:<字符> | 复用调度/音频绑定能力的外壳；不是意图词表 |
| 下行 schedule | schema_version=2，modality=MOTION，semantic_token=<原 emoji> | 字段名为历史线协议名，值不再是意图；没有 action_constraint；完整录制只允许一个 cue |
| 回执 | 既有 schema_version=4 | 沿用状态/身份/幂等/ACK 规则；选择的文件、资源版本、缩放比例另外记录在设备结构化阶段日志 |

Gateway 内部冻结 SentenceExpression 增加可空 Emoji、EmojiMapping 字段；空值省略以保持历史 JSON 指纹。它们是 Gateway 校验 emoji 元数据后产生的内部字段，不是允许 Runtime 绕过校验的输入。历史命令仅可核对与封口，不重放。

示例下行 cue：
```json
{"cue_id":"motion_<binding-hash>","modality":"MOTION","semantic_token":"🎉","intensity":"0.5","anchor":"AUDIO_STARTED","offset_ms":0,"sync_point":"START","timing_basis":"SENTENCE_BOUNDARY"}
```

intensity 保留线协议兼容，不直接缩放官方动作。录制执行采用原有完整轨迹预检选择的最大安全统一比例，并记录实际比例；不将轨迹替换成简化点头。

## 4. 节奏、资源与失败行为

- 仍仅 Main、任意一个句段可带标记；整个 Run（含工具续答）最多接纳一次；Quick 不触发。
- 只允许完整匹配白名单序列，如 😮‍💨；不因支持 😮 就接受未知 ZWJ/肤色组合。
- 原音频 AUDIO_STARTED 才允许首次电机写入；250 ms 起动窗口、最长等音频 3 秒、计划最长 15 秒保持不变。
- 先纯计算验证完整录制及从当前实测姿态进入首帧的路径；计算期间不回正、不运动、不播放音效。
- 如果进入时间 + 完整录制时间 + 两次端点核对预算无法放入原计划剩余时间，取消动作，语音继续。不会截短录制冒充完整动作。
- 使用既有录制轨迹通道的 Cartesian 包络及官方 IK/关节 2° 裕度，不改动旧小动作 5 mm 等限制，也不扩大既有录制阈值。
- 三层仲裁仍只有一个写入器；完整录制占用头、身体、触角，因此同句不再下发独立情绪触角 cue。情绪模型仍决定声音风格；无 emoji 的句段仍可表达情绪。
- 已开始的录制可跨过本句音频结束，直到完整终点或原计划期限。后续冲突表现按仲裁拒绝；插话、断线、待机、会话/批次失效立即取消后续写入。
- COMPLETED 需要完整时间轴末帧下发、端点实测近目标且稳定。只生成 TTS、只发送 schedule、只调用 SDK 都不算完成。
- 安全拒绝/超时不回退点头、不换另一个候选重试。物理执行失败保留原故障保护。

## 5. 资源与开放范围

官方数据集 pollen-robotics/reachy-mini-emotions-library，固定 revision 873ae49f0b89114b7e535eff0c1f7560d21d9357。81 个 JSON 轨迹纳入 wheel，附 SHA-256 和 Apache-2.0 / NOTICE；不含 OGG 及四个未列入官方 metadata 的额外轨迹。

53 组映射全部录入，其中 40 组作为 Main 随句白名单；6 组需产品开放，4 组属状态表现，1 组属独立表演，2 组属真实设备事件。后 13 组只完成目录/资源登记，**未新增其业务触发入口，也不由 Main 随意驱动**。资源已纳入不等于每个条目都通过真机物理验收。

| Emoji | 用途 | 官方候选（每次仅一个） | 开放方式 |
|---|---|---|---|
| 👋 | 问候、欢迎 | welcoming1 / welcoming2 | 随句候选 |
| 🙏 | 感谢 | grateful1 / helpful2 | 随句候选 |
| 🤝 | 乐意帮助 | helpful1 | 随句候选 |
| 🤗 | 安慰、安抚 | calming1 | 随句候选 |
| 🥰 | 喜爱、亲近 | loving1 | 随句候选 |
| 😳 | 害羞 | shy1 | 随句候选 |
| 🫴 | 邀请靠近 | come1 | 随句候选 |
| 😊 | 轻松开心 | cheerful1 | 随句候选 |
| 😂 | 发笑 | laughing1 / laughing2 | 随句候选 |
| 🎉 | 庆祝好消息 | enthusiastic1 / enthusiastic2 / success2 | 随句候选 |
| 🤩 | 惊叹、赞赏 | amazed1 | 随句候选 |
| 🏆 | 做到了、任务成功 | proud3 / success1 | 随句候选 |
| 😎 | 自豪、满意 | proud1 / proud2 | 随句候选 |
| 😮‍💨 | 松一口气 | relief1 / relief2 | 随句候选 |
| 😌 | 恢复平静 | serenity1 | 随句候选 |
| 👍 | 肯定、赞同 | understanding2 / yes1 | 随句候选 |
| 👌 | 听懂了 | understanding1 | 随句候选 |
| 👎 | 不同意、不接受 | no1 / displeased2 | 随句候选 |
| 🙅 | 活泼地拒绝 | no_excited1 | 随句候选 |
| 😞 | 难过地拒绝 | no_sad1 | 随句候选 |
| 😓 | 无奈接受 | resigned1 / yes_sad1 | 随句候选 |
| 🤔 | 思考、找思路 | thoughtful1 / thoughtful2 | 随句候选 |
| 🧐 | 询问、追问 | inquiring1 / inquiring2 / inquiring3 | 随句候选 |
| 😕 | 困惑、不知怎么办 | confused1 / lost1 | 随句候选 |
| 🤨 | 没理解对方 | incomprehensible2 | 随句候选 |
| 🫤 | 没有明确判断 | uncertain1 | 随句候选 |
| 🤷 | 淡然、随缘 | indifferent1 | 随句候选 |
| 👀 | 环顾、关注周围 | curious1 | 随句候选 |
| 😮 | 惊讶 | surprised1 / surprised2 | 随句候选 |
| 😅 | 哎呀，出错了 | oops1 | 随句候选 |
| 🫢 | 突然想起、发现遗漏 | oops2 | 随句候选 |
| 😢 | 悲伤、难过 | sad1 / sad2 | 随句候选 |
| 😔 | 泄气、沮丧 | downcast1 | 随句候选 |
| 🥺 | 孤独、缺少陪伴 | lonely1 | 随句候选 |
| 😰 | 焦虑、担忧 | anxiety1 / scared1 | 随句候选 |
| 😨 | 害怕、受惊 | fear1 | 随句候选 |
| 😤 | 受挫、懊恼 | frustrated1 | 随句候选 |
| 😠 | 恼火、烦躁 | irritated1 / irritated2 | 随句候选 |
| 🙁 | 不满意 | displeased1 | 随句候选 |
| 😬 | 尴尬、不自在 | uncomfortable1 | 随句候选 |
| 😒 | 轻蔑、不屑 | contempt1 | 需产品明确开放 |
| 🤢 | 厌恶 | disgusted1 | 需产品明确开放 |
| 😡 | 强烈愤怒 | furious1 / rage1 | 需产品明确开放 |
| ☝️ | 制止、责备 | reprimand1 / reprimand2 / reprimand3 | 需产品明确开放 |
| 🚫 | 不想继续交流 | go_away1 | 需产品明确开放 |
| ⏳ | 催促、不耐烦 | impatient1 / impatient2 | 需产品明确开放 |
| 👂 | 专注倾听 | attentive1 / attentive2 | 状态表现候选 |
| 😑 | 无聊、缺少互动 | boredom1 / boredom2 | 状态表现候选 |
| 🥱 | 疲倦 | exhausted1 / tired1 | 状态表现候选 |
| 😴 | 困意、入睡表演 | sleep1 | 状态表现候选 |
| 💃 | 跳舞 | dance1 / dance2 / dance3 | 明确请求的独立表演 |
| 🪫 | 低电量关机表演 | dying1 | 真实设备事件 |
| ⚡ | 通电反馈 | electric1 | 真实设备事件 |

细分动作含义见同仓库 `docs/official-emoji-mapping-review-20260924.md`；生产目录为 `reachy_gateway/assets/official_emotions/catalog.json`。修改候选/含义或官方资源版本必须升级映射和设备 profile，不能在同一版本下改变重试选择结果。

## 6. 验收命令与范围

Reachy（仅离线，无物理设备连接）：
```sh
python -m pytest tests/test_emoji_performances.py tests/test_presentation.py tests/test_presentation_pose.py tests/test_presentation_handoff.py
```

Gateway：
```sh
AGENT_CONTRACTS_ROOT=<agent-split-temp>/agent-contracts GOWORK=off go test ./internal/phase6 ./internal/robot ./internal/httpapi
GOWORK=off go vet ./...
```

Runtime：
```sh
GOWORK=off go test ./internal/domain ./internal/application ./internal/transport/grpc ./internal/runtime/presentation
GOWORK=off go vet ./...
```

检查点：81 条目无遗漏/重复、53 分组与评审一致、40 跨端白名单一致、第二句标记、ZWJ 跨 chunk、未知/禁止/Quick/旧版本拒绝、同 Run 只一次、回放身份固定、不并发写触角、首帧不抢跑、完整终点、取消不报完成、长动作不延长计划。

真机部署后另验：任意句段表演与实际语音起点、物理完整轨迹、插话取消后基础生命恢复、待机再唤醒、重连隔离。不将离线替身的完成回执计为真机通过。

## 7. 部署/回退约束

先更新 Runtime 和 Gateway，再更新 Reachy 机载应用到 0.16.7；本轮未执行这些部署。新 Gateway 保留旧设备/旧映射兼容，但新 Reachy profile 不应先连接到尚未识别它的旧 Gateway。更换映射表候选或官方资源 revision 时必须升级版本并重建能力快照，不能改写已冻结命令。

回退时先恢复旧 Reachy 应用，再回退 Gateway/Runtime。任何回退都不续播历史计划，重新建立 boot/连接上下文。音色、人设、鉴权及数据库结构不在此次改动范围。

## 8. 本轮离线验收记录（2026-09-24）

| 验收项 | 结果与边界 |
|---|---|
| Reachy 全量自动化 | 682 passed、3 skipped、6 subtests passed；新专项 13 项均通过。3 项因本机 native libopus 不可用跳过，不将它们计为通过 |
| Gateway 全模块 | GOWORK=off go test ./... 通过；go vet ./... 通过；canonical contract 测试显式使用本地 agent-contracts 路径 |
| Gateway 竞态检查 | go test -race ./internal/phase6 ./internal/robot -run 'Emoji\|Sentence' 通过 |
| Runtime 全模块 | GOWORK=off go test ./... 通过；go vet ./... 通过 |
| 三端词表一致性 | 40 个 Main emoji 集合完全一致，包含跨 chunk 的 😮‍💨 |
| 官方原轨迹离线 IK | 81/81 完整预检通过；比例 1.0：43 条，0.8：21 条，0.6：14 条，0.4：3 条。只检查纯轨迹/关节，不证明本机实测进入路径或物理执行 |
| 安装包 | 0.16.7 wheel 构建通过；81 条轨迹、catalog、LICENSE、NOTICE 均在包内；逐一 SHA-256 校验通过，不含官方音频 |
| 外部诊断 | REG-DEVICE-001 的 L2/L4/L5 为 UNEVALUABLE：本轮不接真机/实时适配器，不计为整链路验收通过 |
| 工具限制 | make scan 缺 ast-grep、make codegraph-sync 缺 codegraph；指定 Go skill 本机不可用，未安装额外工具，不宣称这些门禁已通过 |
| 未执行 | 部署、真机动作/声音验收、推送远程；不改变在运行设备的行为 |

纯轨迹检查使用 MotionController(None)._prepare_recording(emoji_performances.load(name)) 遍历 catalog.assets；没有创建 ReachyMini() 连接。原有 15 秒计划有效期及 250 ms 起动窗口仍受运行态真实时序约束。即使资产纯计算通过，运行时仍可能因当前姿态、仲裁、时间预算或设备故障而取消。

建议后续真机样本：普通无 emoji 回复、第二句 🎉、🙏 同组不同 cue、😮‍💨、动作中插话、待机再唤醒、连接重建后拒绝旧计划。使用接收、真实播放开始、所选 recording、实际终点和终态回执联合验收。
