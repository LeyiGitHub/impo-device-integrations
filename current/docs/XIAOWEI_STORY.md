# 小微聆思盒子：轻量故事发布与上下文续讲

2026-11-20 当前为小微 0.9.0：待机控制已改为认证 HTTPS，不再要求 USB；Family 独立供电短句测试取得设备唤醒回执和云端 TTS start，实际听感待确认。故事语义和会话保护保持，本轮没有新增故事听测。服务仍依赖 Mac 和 LAN，详见[网络唤醒与实机边界](XIAOWEI_NETWORK.md)。下方 11 月 17 日版本及 USB 测试为历史记录。

2026-11-17当前：小微0.8.0、共用核心1.2.0已部署，dev清单0.8.0 rev1独立读回。`speaker.say`默认拒绝活跃会话，只有明确`interrupt=true`才结束旧会话；loaded_story与新发布稿分开；被新语音取消的旧回应不再投递，但已提交任务的结果可在同一来源/控制会话按已知task_id只读查询。双端同稿已正式IMPO读回验证，小微原有《一双草鞋的长征》version2保持；此版本未做新的故事/插问听测；已用原盒子USB开启短测，active=1时普通speaker.say返回active_conversation_requires_explicit_interrupt且not_dispatched=true，拒绝前后active保持，最后stop回active=0；此为本地控制器保护验证，未证明云端故事中插播。下文0.3.0/0.4.0保留功能演进和历史现场验收。当前三方方案与验收见[协作说明](IMPO_REACHY_XIAOWEI_COLLABORATION.md)。

接入服务 `0.3.0` 在原通用设备委托上增加故事发布和读取，`0.4.0` 增加待机唤醒、播放控制及短句播报。复用现有进程、配对及音频链路，没有新增独立服务，也没有故事播放位置数据库。Impo 准备并发布故事，小微云在同一会话中讲述、处理插话、回答情节问题及续讲。允许自然重述，不承诺精确到字或秒；会话结束或重连后不保证恢复位置。

## 场景使用时需要明确的边界

| 场景 | 当前行为与方案要求 |
| --- | --- |
| 确认正文照读 | 现有提示允许自然讲述，内容摘要只证明已发布稿一致；逐字照读尚需单独的确定性文本播放路径，不把转述冒充照读 |
| 两端讲同一稿 | Reachy、小微分别发布并回读`content_sha256`；version是本地序号。发布不播放，两台都回读一致才说双端成功 |
| 插问后继续 | 在同一连接内依故事与对话上下文继续，允许衔接重述；先专项验证停止旧声音、问题答复、明确继续，不声称知道实际听到的字 |
| 正在讲时发布新稿 | 磁盘改为新稿，当前连接仍可能使用旧稿；不会自动切换。`story.play`从头加载最新稿，使用前要区分用户是重讲旧稿还是换稿 |
| 暂停与结束 | pause保留会话，resume依赖该会话；stop结束会话。断线后不能自动将“继续”转换成从头播放 |
| 故事中插播通知 | `speaker.say`默认拒绝活跃会话；明确interrupt=true才结束旧会话并丢失上下文。活动保护已实现，无损插播与共享输出仲裁未实现 |
| 换Reachy接着讲 | 尚无共享进度与自动交接。目标需有同稿，并由用户明确情节锚点；设备只存最新稿，旧稿交接需要另补不可变稿件存储 |
| 两端角色演绎 | 双端同稿发布不等于轮流演绎；需分角色脚本、发言权、逐段回执、关联停止和失败处理 |

“今天的故事”“当前发布稿”“当前连接已加载稿”“当前正在播的输出”分别描述不同状态。现有`story.status`只返回当前发布稿，`story.playback_status`也不提供可靠段落游标；产品不能把这几种状态合成一个“已同步”。

## 使用

1. 在 Impo 中规划正文或大纲，确认内容。
2. 明确说：“把我们确认的故事发布到小微聆思盒子，暂时不播放，发布后查询已发布版本。”Impo 动态查询当前 Gadgets，选择这只盒子的 `story.publish`，然后可用 `story.status` 核对。
3. 唤醒盒子：“小聆小聆”，再说：“讲今天准备的故事。”小微通过 `impo_story_get()` 读取后讲述。
4. 直接插话询问情节，说“现在讲到哪里了”或“继续讲”。这些由小微当前故事与会话上下文处理，不为每个问题提交 Impo Agent 任务。

第一期的“今天准备的故事”指**当前最近一次发布的故事**，没有日历排期或每日自动过期。只保存一份当前发布内容。新发布替换磁盘上的版本；已经读取故事的连接继续使用原版本，新连接读取最新版本。发布不主动播放，也不切换正在讲述的故事。发布缺失时工具明确返回 `no_story`，要求小微如实说明。

## 从 Impo 主动起播和控制（0.4.0 引入，0.9.0 网络控制）

用户已选择“待机时也能从 Impo 直接启动播放”。0.9.0 使用盒子主动连接 Mac broker 的认证 HTTPS 通道读取状态和接收有限 start/stop，校验芯片、启动及命令有效期。0.4.0 的 USB/ADB 唤醒为此前实现。音频和故事仍走原有 WSS 链路。Impo Agent 只调用注册好的 Gadget 命令，没有任意 ADB、shell、文件或设备配置能力。

在 Impo 中可以说：“让小微讲已发布的故事”“暂停小微的故事”“让小微继续讲”“停止小微”“让小微打个招呼”。故事发布仍是独立动作，不必为起播重新发布或改写已存内容。

| 新命令 | 行为与回执范围 |
|---|---|
| `story.play()` | HTTPS 唤醒待机盒子，等待已认证小微连接，加载当前发布版本，通过官方 `input_text` 请求从头讲述；观察关联的 STT 与 TTS start |
| `story.pause()` | 通过官方 `abort` 中止当前云端播报，保留当前连接和上下文；观察云端 stop 回执，不等于精确采样位置暂停 |
| `story.resume()` | 在同一连接、已加载故事的前提下，通过 `input_text` 请求按上下文继续；上下文不存在时失败，不自动从头播放 |
| `story.stop()` / `speaker.stop()` | 对固定目标发送认证 HTTPS stop，读回 inactive/disconnected，结束收音和当前小微会话；之后可重新 `story.play` |
| `story.playback_status()` / `speaker.status()` | 只读设备认证心跳状态、当前中继连接、最近云端 TTS 状态；可用 `operation_id` 查询对应命令回执，不返回精确情节位置 |
| `speaker.say(text, interrupt=false)` | 最多80字符。当前版本默认拒绝活跃会话；仅明确interrupt=true才先结束旧会话。待机唤醒后在hello中传官方welcome_message，直接TTS、不经模型改写；不会覆盖发布故事。显式替换会丢失旧续讲上下文 |

```mermaid
sequenceDiagram
    actor U as 用户 / Impo
    participant G as Impo Agent 与 Gateway
    participant R as Mac 接入服务
    participant B as 聆思盒子
    participant X as 小微云
    U->>G: 让小微讲准备好的故事
    G->>R: 已配对 Noise：story.play，保留原 invoke ID
    B->>R: HTTPS：认证芯片、本次启动及心跳
    R-->>B: 心跳响应携带新鲜 start 命令
    B->>R: 连接原有 WSS 接入地址并进行设备认证
    R->>X: 连接固定官方 WSS，转发 hello 和音频
    R->>X: 官方 input_text + 独立 client_input_id
    X-->>R: 关联 STT、impo_story_get、TTS start 和音频
    R-->>X: 当前发布故事
    R-->>B: 原样转发 TTS 与音频
    R-->>G: 已唤醒、云端已开始下发；物理出声未由主机独立证明
    G-->>U: 命令回执
    Note over R,X: 暂停走 abort；继续走同一会话 input_text；结束会话走 HTTPS stop
```

所有副作用命令在发送前记录原始 invoke ID 到本机 `playback-operations.sqlite3`。相同 ID 不重复执行，未知结果不自动重放；该账本是命令回执记录，不是故事播放位置或问答历史。短句正文只在本轮内存和授权的小微会话中处理，账本只存长度和摘要。播放控制产生的文本轮次不允许再次调用通用设备委托；随后用户真实语音轮次仍可正常请求 Impo 设备任务。

暂停的回执是 `cloud_abort_sent` / `cloud_stop_observed`。它不发送 `input_text`，因此不存在等待“文字输入受理”的步骤；不要把旧回执里 `input_accepted: false` 解释为暂停失败。所有云端事件仍只证明云端控制和数据下发，实际听感由现场反馈单独记录。

当前从待机远程起播需要 Mac 运行及局域网可用，无须 USB。普通已唤醒聊天和原有语音启动故事仍走 WSS。所有正在上传的小微会话音频、STT/TTS 协议和回复都经过接入服务，但普通闲聊不逐句提交给 Impo Agent。待机唤醒词检测在设备本地；待机 HTTPS 心跳只交换状态，不因它持续上传环境音。

## 实际数据流

```mermaid
flowchart TB
    P[用户在 Impo 中规划、确认故事]
    I[Impo Agent]
    G[Impo Gadget Gateway]
    R[现有小微接入服务 0.9.0]
    F[(本机 published-story.json)]
    X[小微云：语音识别、会话理解、TTS]
    B[聆思盒子：收音、播音、打断]

    P -->|明确要求发布：标题、正文或大纲| I
    I -->|动态发现 Gadget、调用 story.publish| G
    G <-->|既有配对的 Noise 加密连接：命令与回执| R
    R -->|原子保存当前故事| F
    B <-->|实时音频和协议，HTTPS/WSS| R
    R <-->|固定官方 WSS，音频原样透传| X
    X -->|MCP：impo_story_get，无参数| R
    F -->|标题、正文、版本| R
    R -->|MCP 结果：本次连接固定故事版本| X
    X -->|同一会话中的情节问答和上下文续讲| X
```

```mermaid
sequenceDiagram
    actor Parent as 用户 / Impo
    participant Agent as Impo Agent
    participant Bridge as 接入服务 / 故事存储
    participant Cloud as 小微云
    participant Box as 聆思盒子

    Parent->>Agent: 确认故事，并明确要求发布给盒子
    Agent->>Agent: 动态查询 Gadget 与已注册能力
    Agent->>Bridge: 经 Gateway / Noise 调用 story.publish(title,content,content_kind)
    Bridge->>Bridge: 校验并原子保存 published-story.json
    Bridge-->>Agent: published、story_id、version、摘要；未开始播放
    Agent->>Bridge: story.status()
    Bridge-->>Agent: 当前发布版本信息；没有播放进度
    Agent-->>Parent: 发布结果

    Box->>Cloud: 唤醒后说“讲今天准备的故事”（音频经接入服务）
    Cloud->>Bridge: impo_story_get()，关联已认证连接和 STT 轮次
    Bridge-->>Cloud: 当前故事全文/大纲、版本；固定到本连接
    Cloud-->>Box: 基于故事生成讲述和 TTS（音频经接入服务）

    Box->>Cloud: 讲述中插话问情节
    Cloud-->>Box: 现有语音打断机制停止旧讲述，回答问题
    Box->>Cloud: 现在讲到哪了？继续讲
    Cloud-->>Box: 依据当前故事和对话概括情节、接着讲
    Note over Bridge,Cloud: 不提交新的 Impo 任务，不保存播放位置；进度是上下文推断
```

## 接口和状态

| 接口 | 调用方 | 输入 | 输出与作用 |
|---|---|---|---|
| `story.publish` | Impo，经 Gadget 原生命令 | `title`、`content`；可选 `content_kind: text / outline`，默认 `text` | 保存当前版本，返回元数据；`playback_started: false` |
| `story.status` | Impo，经 Gadget 原生命令 | 空对象 | 当前标题、版本、摘要、发布时间；`playback_tracked: false` |
| `impo_story_get` | 小微云，经当前连接 MCP | 无参数 | `story_ready` 和故事内容，或 `no_story`；不经 Impo Agent |

标题最多 80 字符；正文或大纲最多 3000 字符、12000 UTF-8 字节，超限拒绝，不静默截断。`story_id` 由标题、内容类型和内容的 SHA-256 派生，`version` 是当前存储的递增发布序号。同样内容重复发布不创建新版本。`story.status` 的摘要是内容校验摘要，不是情节总结。

原有 `impo_delegate()` / `impo_task_result(task_id)` 继续用于其他设备任务，仍由 Impo 动态发现设备，没有新增本地目标设备清单。

| 数据 | 所在位置 | 保留方式 |
|---|---|---|
| 故事规划、确认、发布对话 | 用户的 Impo 会话 | 按 Impo 原有对话机制 |
| 当前发布故事与版本 | `.impo-devices/xiaowei-mini2/published-story.json` | 本机磁盘，一份当前内容，文件 0600 / 目录 0700 |
| 本连接读取的故事版本 | 接入服务连接对象 + 小微云当前会话 | 接入服务仅连接内存，结束连接清除；小微云保留策略沿用其平台 |
| 插话问答、概括进度、续讲理解 | 小微云当前会话 | 接入服务不另存聊天历史或播放位置 |
| 语音音频 | 盒子 ↔ 接入服务 ↔ 小微云 | 接入服务原样转发，不录音落盘 |

发布只接受既有配对的 Gadget 命令；读取只在已经通过设备认证且有当前有效语音输入轮次的连接上执行。小微工具没有发布、修改内容或选择其他设备文件的参数。故事内容进入小微云用于讲述与问答；凭据和故事正文不写入接入服务事件日志。

## 0.3.0 首次故事验收

- 本地主测试集 351 项通过，其中新增故事测试覆盖发布/重启读取、重复发布、非法内容不覆盖、并发调用、版本固定、无 Impo Agent 连接时直接读取、语音新轮取消迟到工具结果、音频透传及清单一致性。
- `0.3.0` 开发清单已通过官方 API 写入并独立读回，revision 1；现有 LaunchAgent 已重启，服务重新注册且聊天订阅就绪；Impo 设备页显示 `0.3.0`。未发布生产清单。
- 在 Impo 新建联调会话，通过正式 Gadget 命令发布《小狐狸的蓝色灯笼（联调故事）》；本机独立读回版本 1、382 字符、`story-45b6d97418e80401`。不是通过直接写文件替代 Impo 发布。
- 主机通过设备认证 broker 获取短期令牌，经现有接入服务连接官方小微云；含故事工具与会话提示的 hello 已接受，返回 Opus / 24 kHz / mono / 60 ms。未打开麦克风，也未据此宣称盒子实际出声。
- 随后真实盒子建立连接，小微实际调用 `impo_story_get`，接入服务回传 `story_ready`；该次现场窗口只观察到一次故事读取结果，没有新的 Impo 通用委托结果。用户按“语音开始故事 → 插话问灯笼颜色 → 查询情节进度 → 继续讲”的步骤测试后反馈“无异常”。这属于本次流程的现场确认，未独立录制盒子音频，不扩展为精确进度、断线续讲或长期稳定性验收。

当前接入仍依赖这台 Mac 及局域网，运行与证书条件见 [XIAOWEI_IMPO.md](XIAOWEI_IMPO.md)。

## 0.4.0 播放控制验收

- 本地主测试集 366 项通过，新增覆盖待机起播关联、暂停/续讲同会话、短句直接欢迎语 TTS、原始 invoke ID 保留、重复/重启不重放、丢失上下文拒绝续讲、控制文本不得转交其他设备、用户语音优先、身份不匹配不操作等。
- 官方 API 已写入并独立读回 `0.4.0` 开发清单 revision 2，共11条已实现命令；生产清单未发布。继续复用原配对、原节点和原 LaunchAgent。
- 通过 Impo 正式 Gadget 命令调用 `speaker.say`，从待机建立新小微连接，经 `hello_welcome_tts` 观察到云端 TTS 开始。用户反馈“听到了，主动打招呼正常”。短句未改写当前故事文件。
- 通过 Impo 正式命令读取当前真实发布版本，再调用 `story.play`，关联到文字输入受理及 TTS start；随后 `story.pause` 观察到停止、`story.resume` 在同一连接受理并下发新 TTS。用户反馈“起播、暂停、继续均正常”。
- 另一次明确的新测试中，从待机 `story.play`，观察到受理和 TTS start 后立即调用 `story.stop`，取得 `control_changed=true`、active=0、connected=0、`device_session_closed=true`；随后通过原生 `speaker.status` 独立复查成功。测试最终让盒子回到待机。
- 本次测试中已发布故事仍是用户在主对话发布的《一双草鞋的长征》，版本2，`story-c7bf5f3df5a5288d`。未用联调故事覆盖用户后续发布内容。
- 期间出现过 Impo 接入/订阅的网络超时；按既有重连机制恢复。一次停止后的原生命令状态查询遇到 `device_disconnected`，没有自动重发该动作；随后本机只读 USB 查询成功，设备状态为 active=0、connected=0。不能据这些短测承诺长期网络稳定性。

现场反馈确认本次声音和流程，不是精确播放位置、逐字音频比对或长期压力测试；接口回执仍保留 `physical_execution_verified: false`，没有用云端 TTS 事件冒充独立物理录音。
