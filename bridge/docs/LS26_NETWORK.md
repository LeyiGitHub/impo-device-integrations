# 首台 LS26 网络控制与迁移

2026-11-03 15:22 最新实机结果：g88“欢迎回家”两条不同新say均设备播放completed，用户确认正常出声。原操作opaque proof与独立fresh ENDED/standalone准入状态及会话/epochs完全匹配，结束对话后的独立输出取得模式匹配和实机播放证据。实际两组health→say，单次派发要求仍未验收，来源/点击次数不推断；root/observer没有发送或重播。原身份/云端路径不变；独立供电/Mac关机/iPhone等仍另验，grant20:25到期。完整证据见[最新验收](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 15:13 最新：原设备已重连并完成g88新注册，实时scope匹配且普通say就绪，但逻辑状态仍ACTIVE，ENDED回归未通过。UI控制窗口冲突及浏览器输入不可用导致root新03尚未发送；只读账本确认没有新say。等待用户在真实Impo原LS26会话单次health→“欢迎回家”及听测，详情见[验收记录](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 14:56 修复版已上线g88：Gateway f93b48b6…/adapter ce02c0c0…，原身份/专用PVC/授权/SDK/dev revision3保留，仅换两镜像。ENDED闲置对话可为新的已授权精确播报建立独占external lease，不重开ASR；失败原因和invoke现保留在受限错误回传。源码/模拟/原生镜像及独立回读均已验证，新的ENDED实机仍待验收。部署前设备online=false、last_seen14:42:45，新Pod两容器ready但等待实际重连；没有补发welcome。详见[最新故障修复与验收](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 14:33 后续问题：首次精确播报和听测通过保留，但闲置后新的“欢迎回家”在适配器预检返回unsupported_voice_contract/not_dispatched，未创建播放操作。当前盒子在线、control/media均UP、能力齐全，逻辑会话ENDED阻止新external输出；正在局部修复，不重开ASR、不补发原请求。不能将单次成功视为闲置后稳定可用，见[最新故障与验收](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 最新结果：**原 Gadget 已在云端运行，真实桌面 Impo 精确播报“连接成功”及人工听测通过。** Gateway generation86 / adapter v7，dev revision3仅 health+say；14:16先真实读回音量20，随后单次 say，独立原 ActionID GET 为 completed/device_playback_completed，用户确认听到完整原句。Mac 原适配器保持停用，无 USB/ADB/Mac 运行桥接；独立供电、拔线、Mac关机、iPhone与完整ASR语音往返仍未验收。网络setter仍关闭；试运行grant今晚20:25到期，长期续权未实现。详见 [LS26_SPEECH_ACCEPTANCE.md](LS26_SPEECH_ACCEPTANCE.md)。下列带时间的增量保留历史过程，以本条及文末验收表为当前结论。

2026-11-03 13:06 增量：原 Gadget 已完成云端迁移并升级冷启动版本（generation84），真实 audio_epoch0 的 say_supported=true，不需先和盒子做一次语音对话。产品 dev revision3 的 health+say 已获 PUT 确认；Mac 锁屏，等待解锁后首次真实 Impo 调用和人工听测。尚无音量设置、播放或关机通过。v7 冷0历史不能退用v6；试运行 grant 至20:25，详见 [LS26_SPEECH_ACCEPTANCE.md](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 12:55 增量：原身份与完整 LS26 历史已迁入专用 PVC；Mac 原适配器停止且禁自启，云端原 node 已注册 Impo。Gateway generation82 / v6 health-only sidecar 运行，产品 dev revision2 仅 health；正式网络 getter 独立读回20，没有 setter、播放或 USB fallback。Mac 锁屏，真实 Impo UI 尚未重验。当前正补冷启动 audio_epoch0 的正式外部播放准入；发声、听测和 Mac 关机仍未通过。详见 [LS26_SPEECH_ACCEPTANCE.md](LS26_SPEECH_ACCEPTANCE.md)，覆盖下方较早“未迁移”的状态。

2026-11-03 12:29 增量：精确 `speaker.say` 已实现并完成模拟验证；发声版 Gateway 已部署为 generation80、ready1，专用 grant 文件实际 UID100:GID101/0600、health 正常，播报开关暂关闭。专用 PVC 已 Bound，真实操作表一次创建后经独立只读核验匹配。Mac 原 Gadget 尚未停用或迁移，没有新播放命令；设备当前只读音量为20。最新分层结果见 [LS26_SPEECH_ACCEPTANCE.md](LS26_SPEECH_ACCEPTANCE.md)，覆盖下文较早“say尚未实现/无专用PV/Gateway未部署”的状态。

2026-11-03 10:45 增量：Consumer/Platform 新版本已发布，mj001 正式首次绑定仅提交一次，两侧原 operation 与 Consumer 实时 authority 均独立核验完成；两个临时首绑开关已关闭，重启后仍通过。ACK、正式 HTTPS 与 ACR 国内直连复查正常。Gateway v4 镜像已推送但未部署，网络适配器尚未切换。事实及证据见 [LS26_PERSONAL_BINDING.md](LS26_PERSONAL_BINDING.md)；网络设备音量、发声与 Mac 关机运行仍未通过。

目标是盒子独立供电、使用自身网络，并在Mac关机后仍可从真实Impo查询、调音量及播放精确文本。现有USB音量80→75与设备KV读回仍是已完成的独立验收；本轮没有重复该动作。当前已通过云端网络health/真实音量getter和精确播报听测；网络setter和Mac关机验收仍待完成。

## 模块与运行位置

推荐数据流：Impo → 独立于Mac的Linux适配器 → 私网受保护Gateway → LS26现有网络连接。盒子网络、适配器和Gateway都不得依赖Mac的USB、ADB、SSH转发、热点或音频服务器。HA当前仍在Mac，属于另外一条未完成的手机能力，不作为本链路前置。

| 模块 | 作用和边界 |
| --- | --- |
| `lifelike_network.py` | 固定scope、可信实时context/能力验证、稳定请求与ActionID、一次POST、独立设备getter读回；不调用debug、USB或Agent公告 |
| `runtime.py` | 复用原身份、单设备tokens和Noise受限会话；网络scope中source_node来自原identity，不从入站请求决定 |
| Gateway窄接口 | 根据独立grant和实时平台绑定校验账号/设备，固定session/epoch/catalog/deadline；持久记录派发意图与结果 |
| `migration.py` | 源停用后做单设备一致性副本；保留SQLite/WAL已提交记录、unknown、原ActionID、回复去重与取消墓碑 |
| `release.py` | 无凭据Linux源码发布包；校验SDK48个记录文件，不打包Mac venv、Reachy、HA或设备状态 |
| Linux systemd单元 | 单设备、持久状态、显式启用标记；单机锁不能代替跨主机停机证明 |

Gateway必要改动在隔离工作区 `/Users/wyg/工程/lifelikecloud/.worktrees/ls26-network`，分支 `codex/ls26-network`，基线 `origin/dev_v2@da182d6ea2de2fac5ce85e9e367a4d03343de58a`。原Gateway和固件工作区保留，未刷机。具体服务器合同、SQL迁移与授权条件以该工作区的实现/说明为准。

## 音量子合同（播报合同见后文）

以下只列音量控制和读取的受保护入口，不代表完整网络能力清单；精确播报另走已部署的voice合同，见后文及[播报验收](LS26_SPEECH_ACCEPTANCE.md)。公网Ingress不增加路由：

- `GET /internal/integrations/v1/ls26/context`：当前授权scope、在线状态、Session、连接epoch、last_seen和实时工具目录。
- `POST /internal/integrations/v1/ls26/operations`：稳定请求/操作标识、固定Session/epoch/catalog和绝对截止时间；仅 `ls.set_volume` 与 `ls.get_device_info(fields:["volume"])`。
- `GET /internal/integrations/v1/ls26/operations/{action_id}`：读取原操作记录，不能重做。

账号、租户、产品、canonical device、固件robot device和Impo source node来自服务端授权配置，并与当前平台绑定核对；适配器不传入任意归属字段来获得权限。固定账号grant默认不允许写入；旧internal/debug token不能作为这条接口的授权。具体grant和数据库权限必须在受保护环境核实并开通，不能根据日志自动生成。

当前新增实时账号核验使用Consumer active绑定模型。2026-11-03先确认Gateway当前库缺Consumer/Studio表，随后确认Consumer实际使用另一数据库，且正式个人绑定/Platform SSO桥接仍存在；客服产品没有被绑定实现排除。因此原“个人绑定不适用/必须另走Platform”的概括过强，确切问题是现verifier使用了错误的同库假设。它在接到正确受保护归属来源前必须拒绝，不补表、复制数据或只填grant绕过。

旧实现按managed-OTA名单直接423的阻塞已由正式窄首绑流程解决：核实双端真实权限、无任何历史和OTA空闲后，仅对不可变精确策略开放一次首次绑定。10:31已正常绑定mj001，两侧completed及Consumer active+unique独立查回；10:45两个临时开关关闭并重启后仍通过。名单及解绑/转移保护保留，不强制换绑，不改固件epoch/key或device master旧绑定字段。Gateway v4已改为受保护Consumer authority调用，但尚未部署；绑定成功不能替代其context/grant/catalog验证。最新结论见[当前状态](CURRENT_STATUS.md)。

链路保存 `Impo invoke ID → project request ID → ActionID → scope/session/epoch/catalog/body digest`。setter和独立getter使用不同稳定ActionID，并共同关联原invoke。已准备/已派发请求超时后只查询原ActionID，不改变原body、deadline或Session，不建立新ID重做，不切USB。网络设备返回的音量和Gateway记录时间分别标明；旧USB值75不参与网络getter。

`query_operation`只读取已记录的原操作。CLI可用：

```sh
.venv-impo/bin/python -m impo_devices --config /PRIVATE/NETWORK/device.json doctor
.venv-impo/bin/python -m impo_devices --config /PRIVATE/NETWORK/device.json network-result arcs-mini ORIGINAL_IMPO_INVOKE_ID
```

第二条需要对应网络side-ledger和授权入口；不会POST、不会调用Controller重发，也不自动覆盖核心journal。它不是新一次设备采样。尚未配置的占位模板不运行真实health或写入。

## 部署与切换

配置模板 `config/devices.ls26-network.example.json` 默认 `enabled=false`、`writes_enabled=false`、仅health、空云scope。原产品/node/physical映射保留；canonical cloud ID另从受保护服务核实。不能用芯片ID回退、旧源码或SLS记录代替实时授权。

按 `deploy/LS26_MIGRATION.md` 准备新Linux环境和私有持久存储；新环境就绪前不停止现用Mac实例、不导出真实tokens、不启动第二实例。未来切换先停旧进程并禁自启，确认连接退出，再用SQLite backup API导出一致性包。账号级developer key不随运行状态迁移。回滚必须先停新实例，带回最新ledger、tokens及取消/去重状态；禁止直接启动旧Mac旧库。

迁移已完成：Mac源实例停止并禁自启，原身份/账本迁入专用PVC，云端单实例复用原配对。正式原产品 dev revision3 当前仅 `device.health` 与 `speaker.say`，PUT及独立GET均已核实；网络setter没有声明或启用。以后新增能力仍须先真实实现，再核对manifest与注册能力，不重复配对。

无凭据源码包命令（目标路径必须不存在）：

```sh
.venv-impo/bin/python -m impo_devices.release build --destination /PRIVATE/RELEASES/ls26-source-UNIQUE.tar
.venv-impo/bin/python -m impo_devices.release verify --archive /PRIVATE/RELEASES/ls26-source-UNIQUE.tar
```

包中无状态、凭据、测试或macOS二进制。SDK commit固定 `f554294432dc0af7c5aadbbfa916e5b212f5503c`；源码包SHA256用于传输完整性比对，不是来源签名。Linux运行环境重新安装固定依赖并验证，不能复制Mac venv。独立QA包测试不启动正式Gadget。

## 当前可访问性证据

2026-11-02 23:41用户要求重试后，当前`lifelike-dev-ack.yaml`与原context的readyz返回ok，ACK访问恢复，覆盖此前超时结论。实际test Gateway revision79/单副本ready，镜像标记基线da182d6e与隔离工作区一致；新窄接口404未部署。旧runtime-status online标记的last_seen仍为22:55，不能当当前设备在线、真实catalog或音量证明。未改证书、试退役配置或开放internal/debug。

当前开发中央SLS库查询22:50:51–23:05:51，精确硬件标识匹配19条，事件实际22:55:19–22:56:25，来源为该集群的test namespace。能关联租户/产品/Session/epoch，以及唤醒、语音流、最终ASR与控制消费事件。查询时的完整scope和时间范围存私有证据；未输出用户语音文本或凭据。它证明这些云端事件曾发生，不能证明当前在线状态、账号绑定、实时工具能力或Impo语音接线。SLS的SQL content字段未建分析索引，随后改用小样本搜索并在本地仅提取必要诊断字段；没有改变索引。

已确认ACK常在线amd64节点及既有test容器到Impo的基础DNS/TLS出口。初查test配额已满，00:12末检已有空间（Pod27/29、CPU26250/28000m）。当前优先评估同Gateway Pod回环侧车，保留原配置与业务策略；采用离线QA已通过的1CPU/256Mi上限作审阅预算，不提高配额。50m/250m仿真未通过，不作为可发布预算；正式Noise与原生目标性能仍待实测。专用PV不存在，需要准备获准使用的持久卷；不能复用其他业务盘或未经批准购买。参见[部署条件与两案影响](ls26-k8s-conditions.md)。正式授权/存储/可审阅发布窗口未就绪前，Mac实例保持原状态，不迁移tokens、不改线上manifest或双活。

新增`container_entrypoint.py`要求固定单设备、既有完整身份和账本、批准marker；只收紧自身UID10001自有state的权限，拒绝链接/错owner/schema/scope，不生成缺失身份/库。固定官方Python3.12.14 amd64镜像和Linux固定依赖已在无凭据context本地构建成功，安装制品SHA保存在镜像中。资源QA与正式Noise/设备验收分别记录。真实隔离MySQL8.4.11并发reservation/重连查询通过，未做云端磁盘或崩溃恢复验证。

## 精确播报与语音后续接线

`speaker.say` 已在网络provider、Gateway与原产品dev manifest接通，并由真实桌面Impo完成一次实机播报及听测。它复用授权外部output owner、稳定delivery ID、现有TTS/播放协调器和严格设备回执，分别记录受理、合成、PCM/EOS写出、设备开始及完成；独立GET原ActionID核实终态。stop和语音事件没有加入manifest。`application-announcements`会启动LifeLike Agent，不能拿来播放Impo精确回复；直接调用 `Synthesize` / `BeginStream` 也不能绕过真实run/output admission、捕获fence和同一播放协调器。

真实语音继续只补三个现有接点：正式最终ASR出口、最终输入接纳后的单轮lifelike/impo owner、关联后的Impo回复进入同一TTS/播放协调器。保留唤醒/人声/epoch/取消/去重和旧回复隔离，不能抓ASR日志当接口，不允许未知结果切另一个Agent重做。

## 验收状态与一次现场配合

| 验收层 | 本轮边界 |
| --- | --- |
| 模拟验证 | 新网络provider、迁移、源码包、Gateway假设备控制与权限/冲突/未知场景；具体命令与结果见私有证据/当前状态 |
| 真实平台协议 | 原身份云端注册、dev revision3 health+say及真实桌面Impo调用通过 |
| 网络设备设置与独立读回 | 真实MCP getter独立读回20；网络setter关闭、未验收 |
| 设备播放事件 | 通过；单次say的原ActionID独立GET completed，TTS/PCM/EOS/设备开始完成关联匹配 |
| 人工听测 | 通过；用户确认听到完整“连接成功” |
| Mac关机下通过 | 未验收；控制已迁云端，独立电源与iPhone入口尚待现场核实 |

剩余现场验收：将盒子接独立电源及自身网络，先只读检查原身份与health；确认iPhone/另一客户端可查现有Gadget，再关Mac，重新检查health并另行授权一次短句播报及听测。本次成功请求不重放。网络音量setter须另行完成启用条件，届时真实读写前值、小幅降低一次、用不同ActionID独立getter核实，不能用历史USB值选目标。服务/盒子重启和单设备断网恢复分别记录，不中断整网；任何结果未知只查询原ActionID，不自动重发。
