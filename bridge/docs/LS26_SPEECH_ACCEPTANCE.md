# 首台 LS26 精确播报验收

## 15:19 “欢迎回家”实机播放及听测通过，ENDED证明独立匹配

用户在此前单次发送交接后确认：**“正常说‘欢迎回家’”**（逐字原答见人工证据）。新g88实际取得两组不同的health→say调用，两条say的原ActionID独立GET均为 `completed / device_playback_completed`；同一文本SHA `6c816b52536c518ad90a94ab79713d16f51214f01b27e04958b8681b1512157b`，TTS完成、PCM/EOS写出、设备started/completed均为true。两次各自的真实getter均读回音量20，没有设置音量。

| 新say invoke | 原ActionID | 完成时间（CST）/playback generation |
| --- | --- | --- |
| `16a29590-9abb-4021-a0fa-ede4b5d31b4d` | `impo-action-8285da8d869d3b399b56e42e6a8c7ce66c837deabfa5fe33` | 15:19:11.093 / 7 |
| `c554edc5-62b9-49ca-8c2c-ed5eb88990a4` | `impo-action-8a0a99a5a9cc83be74fd7b4202b7cf6ebbdb7d1ddea76688` | 15:19:37.077 / 8 |

两条操作均属原LS26、session `sess_1793689573818649086_6258`、audio2/media1、connection1、session/coordinator generation2，各有独立的project request/run/output/delivery。root和观察器没有点击Send、终端播报或补发旧welcome；用户后续真实Impo操作窗口内实际出现的是**两条不同invoke，不是一次派发**。其来源、点击次数及用户听到次数尚未确认；人工回答只证明正常听到原句，不强行归到其中某一条。单一用户指令仅产生一次派发这一要求仍未验收，不能把两条不同ID称为同ID重放。

15:22:04仅做一次新的受保护voice/context GET：scope匹配、online/say_supported=true、busy=false，显式readiness为ENDED、standalone_admissible=true，capture/awaiting/started均false、canonical0/retired2/fence7、debug/quiet=false。其opaque `voice_context_version=b5ca28098d4ff01cb6c0ae2db4fe28e7ad0198f6df501ee171656b0f4b468206` 与两条completed原操作**完全相同**，会话和六项epoch也相同。g88证明绑定逻辑state/mode/fence，故已取得独立的ENDED准入匹配证据；不是虚构operation上的模式字段，也不修改15:09实际ACTIVE的历史观测。未重开ASR/canonical epoch。

分层结论：真实Impo新调用和原ID设备播放完成通过；ENDED独立准入证明匹配通过；用户正常听到“欢迎回家”的现场效果通过。此前14:29的welcome仍为预检未派发，原“连接成功”通过也保留。原core submitted/side accepted提交快照均未改写。独立供电/拔线、Mac关机、iPhone、网络音量setter、完整设备ASR往返和长期续权仍不在本次通过范围，试运行grant仍至今晚20:25。

证据：[两条原操作及协议校验](../.impo-devices/evidence/ls26-user-impo-welcome-home-protocol-result-20261103T072102Z.json)、[独立ENDED模式证明](../.impo-devices/evidence/ls26-user-welcome-postcompletion-mode-proof-20261103T072204Z.json)、[用户原答与关联归档](../.impo-devices/evidence/ls26-user-welcome-human-confirmation-20261103.json)。三份均0600；原始协议和模式快照保留不变。

## 15:09 恢复在线，普通播报可验；ENDED回归仍未满足

用户回复“已结束，可以听测”后，新Pod原node于15:06:29完成真实注册。15:08及15:09:36独立只读检查：scope匹配、online/say_supported=true、busy=false、debug/quiet=false、播放能力齐全；welcome之后没有新say。但云端实际仍为ACTIVE，capture_active/audio_awaiting=true、standalone_admissible=false，故只能验普通ACTIVE精确播报，不能声称已进入ENDED或已通过结束会话后的独立输出回归。证据：[发送前实际门槛](../.impo-devices/evidence/ls26-prompt03-presend-readonly-gate-20261103T070808Z.json)。

本轮新标记03消息已备好，root没有点击Send/Return。原生Impo界面被其他操作切到别的设备，输入受user-changed保护中断；独立官方网页控制超时，原生Chrome虽然读到正确LS26页，输入动作又报noWindowsAvailable。15:13:34只读账本仍core say3/side say1，没有新say/ActionID，不能把草稿算提交。已集中请求用户在原Impo「USB聆思盒子」会话自行一次health→原样“欢迎回家”，失败/未知即停止、不重试不改音量；随后只按真实新原ID独立查询及人工听测。证据：[UI受阻记录](../.impo-devices/evidence/ls26-prompt03-ui-control-block-20261103.json)、[无新派发核对](../.impo-devices/evidence/ls26-ui-obstructed-no-agent-send-ledger-check-20261103T071334Z.json)。

## 14:56 修复版已部署，等待设备重连与新的现场验收

已修复一个直接核实的缺口：逻辑对话 `ENDED`，但授权、当前控制/媒体连接及闲置条件满足时，新 `speaker.say` 可取得独占的 external-output lease。对话仍保持ENDED，ASR/canonical audio epoch不推进，不伪装设备唤醒。GET保持只读，原16字段请求和19列操作表不变；内部授权标记不能由请求JSON提供。输入、换代、debug/quiet切换撤销旧许可，迟到回执不复活旧操作，旧ID仍只查原记录。明确静音限制继续保留。

适配器仅改两个运行文件，严格拒绝时保存白名单readiness诊断；错误文本携带安全原因、当前invoke ID、真实三值not_dispatched及实际存在的project/ActionID。未生成虚构ID或修改历史submitted/accepted快照。真实Impo对新错误文本的展示仍待实际调用验证。

最终源码、跨语言模拟、race/vet、独立审查、原生CGO/Opus隔离构建及镜像原字节回读均通过。最初的新quiet测试在连接后改配置产生fixture race，已改为服务启动前注入；旧失败证据保留，修正没有改动业务源。最终证据：[Go修复验证](../.impo-devices/evidence/ls26-ended-standalone-fix-20261103-v2-pglk71ch/verification.json)、[适配器最终诊断验证](../.impo-devices/evidence/ls26-voice-diagnostics-v3-20261103-7h60teux/validation.json)。这些属于模拟/制品验证，不是新的设备播放验收。

Gateway `sha256:f93b48b61b4fc38f386f3db68628d2fa5ad40b8535f0fe7e0ed585bcb232a83f`，adapter `sha256:ce02c0c0917eac8bd8dedeffac502a993e3b52bb2d3f469c9cd555390b43f2ba`。CAS按UID/RV/generation/spec先停0，确认原Pod消失且实际selector下无Pod，再只替换两镜像并启1；generation88，新Pod `device-gateway-58578bf6f5-f7fcb` / UID `a6bdb60b-bbcc-4e5f-8433-63840676446d`，两容器ready/restarts0。原产品dev revision3、身份、PVC、grant、config/env/mask与SDK均保留；Mac旧实例disabled/unloaded。Go冻结工作区尚未合并dev_v2。

部署前14:54只读context显示目标online=false，最后见到14:42:45；该时间不是下线时间，也不能解释14:29的welcome失败。15:00:27新Pod末次只读context仍online=false、scope匹配、session为空；适配器等待真实voice context，旧disconnected文件不算新注册，因此当前不可试播。运行binary和两Python源码SHA均与发布制品匹配，grant/pairing权限及原node核对通过；[新实例运行核验](../.impo-devices/evidence/ls26-g88-runtime-readonly-validation-20261103T065900Z.json)。不能以容器ready判定Gadget已注册或盒子可播。原welcome请求没有重发；标记03的新单次现场验收提示已备好但未发送。[部署记录](../.impo-devices/evidence/ls26-ended-v2-g88-deployment-20261103.json)、[部署前只读门槛](../.impo-devices/evidence/ls26-ended-v2-predeployment-readonly-gate-20261103T065439Z.json)。本轮新的ENDED播报仍未取得实机/听测通过。

## 14:29 后续“欢迎回家”失败：闲置后再次播报尚未通过

用户从真实Impo仅发起一次 `speaker.say(text="欢迎回家")`，14:29:52.991进入核心账本，14:29:58.361以 `unsupported / unsupported_voice_contract / not_dispatched=true` 返回。实际invoke为 `74d92bbd-b8e8-47a7-a629-bcaa28d9e885`；UI未展示ID，但后台可追查。没有创建network say、project request、Gateway ActionID或delivery，没有这次请求的TTS/PCM/设备播放。未补发、未换句子或入口。

14:33:51的新鲜受保护只读context确认：同一目标scope匹配、online=true、control UP/epoch2、media UP/epoch9、五项播放能力齐全、busy=false；但逻辑语音会话 `ENDED`，因此 `say_supported=false / session_not_active`。这是当前可直接证明的阻塞；14:29失败时未保存同等snapshot，不能把后续状态或14:31短暂断链当作当时唯一原因。后续只读原“连接成功”ActionID仍为completed，所以下方首次实机及人工听测通过保留；**一次成功不等于闲置后可重复稳定使用**。

该现有external-output准入缺口后续已局部修复并部署，详见顶部；新的实机及听测仍待验收。证据：[欢迎回家只读诊断](../.impo-devices/evidence/ls26-welcome-home-unsupported-observation-20261103T063115Z.json)。

2026-11-03（Asia/Shanghai）最新结果：**真实桌面 Impo → 云端适配器/Gateway → 首台 LS26 的精确短句播报已实机通过，用户确认听到了完整的“连接成功”。** 保留原产品、配对、node 与操作历史，不新增设备身份。

## 14:16 播放完成及随后人工听测通过

真实桌面 Impo 在原“USB 聆思盒子”Gadget 会话发起标记02的单次验收；名称沿用原身份，控制实际已迁到云端。先只读 health，设备 MCP 真实读回音量 **20**；随后仅一次 `speaker.say(text="连接成功")`。没有终端预播放、USB fallback、Mac 扬声器播放或音量设置。此前标记01的 say 是预检 `not_dispatched=true`，没有产生声音操作。

- say invoke：`0816dda7-10ec-4d6c-8d3a-7948fcf92d45`；project request：`impo-request-ebf5a689f30379a9e7e7041692d06f69dba47e85febde5ea`。
- 原 ActionID：`impo-action-e0c48eef72b847fe30cf1ca20887d1cd9e91513255211f5b`；14:16:59 仅 GET 此原操作，独立查得 `completed / device_playback_completed`，完成时间 **14:16:18.553 CST**。
- 同一 delivery/session、audio0/media7/playback generation2 下，`synthesis_completed`、`local_stream_sent`（含匹配 EOS 写出）、`device_started`、`device_completed` 均为 true。文本 SHA 匹配原样“连接成功”。这次是冷闲 capture0；恢复后 capture1 的实机验收未单独执行。
- 用户随后明确确认：**“听到了完整的‘连接成功’”**。原始回答及操作关联单独归档，未把设备回执当成人工听测。

协议证据：[只读原操作与原始账本快照](../.impo-devices/evidence/ls26-ui-say-02-execution-20261103.json)；[用户听测确认](../.impo-devices/evidence/ls26-ui-say-02-human-confirmation-20261103.json)。观察器在听测回复前保存的 `human_hearing=not_yet_reported` 保留原样；后续人工确认存于独立文件。core 的 submitted、side 的 accepted 是提交时快照，不手改为 completed；最终结果由独立原 ActionID GET 证明。物理播报只派发一次，没有自动重发。

当前原 Gadget 的正式 dev revision3 仅有 `device.health` 和 `speaker.say`。状态查询、精确播报“连接成功”及修复后“欢迎回家”均已取得设备完成和人工听测证据，后者的ENDED模式匹配见顶部；不能推广为长期稳定或单次派发保证。精确播报限普通文本、最多80字符且不超过320 UTF-8字节。没有 `speaker.status`、stop 或已启用的网络音量 setter。完整设备 ASR→Impo→回复语音尚未接通。

本次试运行授权至 **2026-11-03 20:25 CST**；长期续权尚未实现。Mac 适配器已停用，控制链路没有 USB/ADB/Mac 桥接，但盒子可能仍由 Mac USB 取电；**独立供电、物理拔线、Mac 关机、iPhone Impo** 尚未验收。Gateway 修复源已冻结、发布及部署，隔离工作区尚未合并 `dev_v2`。

## 历史实施记录

### 14:15 修复版上线与单次真实验收（当时结果待查）

原Dockerfile/native CGO/Opus amd64镜像已发布并逐字节独立读回：`sha256:93102acffc2d3a7953cb4c1fa83e3a767ef86e9781faec4d28b5b4e0a094d149`。新唯一tag未覆盖旧版本；本地隔离smoke为USERapp、networknone、read-only、health200、无grant的voice404/defaultoff。实际发布凭证在 `.impo-devices/releases/20261103-gateway-ls26-capture-zdai4squ/PUBLICATION_VERIFIED.json`。

根以UID/resourceVersion/generation CAS先将原generation84停0；确认旧Pod UID `177e7a67-000b-46b9-be18-91d5b17f6cfc` 已不存在、同selector无Pod后，原spec仅替换Gateway image并启1。现在generation86、单Pod `device-gateway-5d4d7b9c5d-htn2w` / UID `b5e0c08c-4e7b-4e88-b446-bf68db50c340`，两容器ready/restarts0。原Python v7、PVC、grant/env、SA mask、manifest和配对均保留；没有重新授权产品或新配对。

实测Gateway UID100/GID101、grant0600、运行binary SHA `cc411846a17046f79a1a24e3f178e24119ccab723a193f71c58e9ed08b9a1c6c` 与发布制品一致；sidecar pairing0600、SA目录为空。SDK link-state 在新Pod启动后14:10:35记录registered，原node匹配。14:10及14:15:22只读context均online/say_supported=true/busy=false、五cap齐全，当前capture0/canonical0；这证明当前冷闲就绪，不虚称已实测恢复后的capture1。旧say仍unsupported/not_dispatched，side say0；旧health原ActionID GET仍completed/20，非新设备采样。

用户再次明确“可以播报”后，14:15从真实桌面Impo原Gadget单次提交 `.impo-devices/acceptance/ls26-network-first-say-20261103-02.txt`，先一次只读health，再一次原样“连接成功”。消息已确认进入会话，等待关联invoke/ActionID/回执。当前没有再次Send/Retry、终端播放、USB fallback或音量设置；物理效果仍待真实回执和本人听测。

证据：`.impo-devices/evidence/ls26-capture-g86-deployment-20261103.json`、`ls26-capture-g86-real-readiness-20261103.json`、`ls26-capture-g86-runtime-and-registration-20261103.json`。

### 媒体恢复准入修复（冻结时记录；后续上线及验收见上文）

实际会话日志确认媒体连接中断并恢复；恢复源码会把真实 capture 从0推进到1，而 canonical ASR counter 只在正式 Turn 入场时推进。原外部播报把这两个计数相等作为前置，导致空闲会话被拒。已用真实 suspend/resume 函数复现旧发布源的失败，并以修复后完整模拟合成、唯一PCM、严格回执验证；另覆盖已退休 capture 的 fresh idle。线上当时尚无内部 snapshot 诊断，canonical0 的实际运行态仍是日志加确定源码路径推断，未当作直接读取事实。

修复仅让授权 external owner 独立冻结真实 `ExternalAudioEpoch` 与 `ExternalInputFence`，不推进 canonical ASR，不改变普通ASR的 stale 判定；所有准入、START、writer、END和回执继续要求同一live lease/owner/generation/socket/fence。新输入、退休、媒体或会话换代撤销旧owner；EOS后的迟到回执不能复活unknown，原ActionID不重放。受保护 context 增加无正文的 readiness/失败原因，未开放新公网调试入口。Python v7、原16字段wire、19列side ledger和SDK均未修改。

独立审查、专项/跨语言模拟及PCM race/vet通过；race使用只替换Opus依赖的既有overlay，原生CGO/Opus仍由原Dockerfile构建和隔离smoke单独验证。源码在原541文件白名单内仅13项相对8f3变化，其余字节不变；新冻结制品目录 `.impo-devices/releases/20261103-gateway-ls26-capture-zdai4squ`，完整baseline patch SHA `2734a28d0c08d32a9507ae77cd0f952d43ca0b05108e132f79626c6d4b7743d2`，manifest SHA `97c2582b62c487ede4f712e3b854e796077d3403b1dcdfb695715ecfc5a9fd7d`。dirty工作区尚未合并dev_v2；源码、构建发布、部署及物理验收分别记录。证据已归档 `.impo-devices/evidence/ls26-observed-capture-fix-20261103/`。此处不声称新版本已部署或盒子发声。

### 13:49 首次真实 Impo 调用结果（未派发的历史尝试）

用户已完成官方 AI 数据授权。13:45:45 再次只读核实当前 core/side 没有任何预检时间之后的新行、原验收消息尚未进入可见对话；13:46 通过官方原 Retry 续送同一保存body/clientMessageId，未清草稿或新建消息。消息随后实际进入原 LS26 对话。

- health invoke：`029bd6f7-1b28-4ae6-9406-14256a45352a`；project request `impo-request-90f1fd8008992970fb762c97ee0f49eaca79c514585b673b`；ActionID `impo-action-93cbb5cdebd1f72bc4df0895d5b483af3159b59dc4d3b40e`。真实设备 getter 完成读回20，随后只 GET 原 ActionID 独立确认 completed；没有设置音量。
- say invoke：`06bfa3ae-1cc1-4e44-8b5d-96135d42a4c3`，文本 SHA 与“连接成功”完全匹配。core status=`unsupported`、reason=`unsupported_voice_contract`、`not_dispatched=true`；side 无 say，因预检失败尚未创建 project request / ActionID / delivery。没有 TTS、PCM、设备 started/completed 或人工听到的证据。
- 13:49 新鲜只读 voice/context：同一在线 session `sess_1793684374435251224_23910`，audio_epoch1、media_epoch3、session/coordinator generation3，voice_enabled=true、busy=false，五cap全true、限额与类型正确，唯一失败为 say_supported=false。此前13:05冷启动0的就绪观测不能代替当前会话准入；正在核对动态条件，不放宽保护、不伪造epoch、不重启设备造就绪。

证据：`.impo-devices/evidence/ls26-original-ui-retry-result-20261103.json`、`ls26-fresh-voice-contract-after-first-impo-20261103.json`。桌面最终回复称“设备侧拒绝”，此处更正为**适配器在保护入口预检未派发**；未触达设备播放。后续未再次调用 say 或发送验收消息。

### 13:38 真实 Impo 提交记录（覆盖下文待解锁状态）

用户已解锁并准备听测。13:34:59 只读核对当前云端核心 journal / network ledger，`speaker.say` 均0行。原 Gadget 页面实际显示 Connected、linux；在其对话只点击一次 Send，随后 UI 提示 `Couldn’t confirm your message. Retry sends it once.` 和 `Allow Impo to send your data to its AI providers before you use this.`，未点击 Retry。13:35:40 再只读核对，两表 say 仍0行，预检后也无新增 health/say；没有可用原 ActionID。仅证明未观察到适配器登记，不把平台提交未知改写为明确 not_dispatched。

通过官方 Restart to update 更新0.1.113→0.1.115，原 Retry/禁用草稿仍在；没有重发。已查看 General、Account、Your agent、Help；General 仅显示可选 Google Analytics，保持关闭，不能代替 AI 数据处理授权。正在只读定位正式入口，没有修改 consent 或绕过平台。证据：`.impo-devices/evidence/ls26-first-say-ui-consent-block-20261103.json`。授权解决后仍须先核实原消息及账本有无延迟到达，再决定下一步；结果未知不补发。

13:44 已定位正式入口：最新官方 Web 前端与桌面包不同，Web `Settings → General → AI data sharing` 有账号级授权组件，登录后未授权账号先显示“Allow AI processing?”及 Allow / Not now。Chrome 已实际打开 `https://impo.ai/app/` 并通过截图读取此披露；没有替用户点击 Allow，已集中请求本人审阅确认。官方说明为 `https://impo.ai/privacy/#ai`，该授权跨设备生效，范围不只本次播报文本。桌面 Help 已独立确认实际版本0.1.115/build115。

13:39:52 第三次只读观察，同一 Pod UID，core20行/health15/say0，side1行/health1/say0，05:34:59Z 后新行均空。原消息仍未进入可见对话。公开客户端代码的 Retry 会复用原 body/clientMessageId，但这不证明设备幂等，也不授权自动重放；仍保留原草稿，未点击 Retry。独立证据为 `.impo-devices/evidence/ls26-ui-send-ledger-observations-20261103.json` 和 `ls26-impo-ai-consent-diagnosis-20261103.md`。

## 已独立完成

- 用户确认盒子已连接、重启并联网后，ADB 只读核对芯片 `f17c0a1a033ed4ad`、固件 `2.5.1-`、Wi-Fi 已连接；当前设备 KV 音量为 **20**。本轮未设置音量，不恢复历史值 75。受保护 Gateway runtime 查询也曾返回 online；这些均不是发声证据。
- 正式个人绑定已经完成；12:25 再次通过 Consumer 当前权威核对同一主体、租户、产品、设备的 active + unique 绑定。首绑临时开关保持关闭，没有重复 bind。
- Gateway 精确播报代码与 Python provider 已实现，模拟链路覆盖固定文本、TTS、PCM、严格设备反馈、重复请求不重放及未知结果按原 ActionID 查询。模拟设备反馈不能代替真实盒子。
- 发声版 Gateway 固定镜像已发布并按原字节核验：`sha256:4dfffed574e90934def1f13b63c0321ccdb8f0ada5a6ab73113af46de3e69cc1`；适配器 v6 为 `sha256:0d1800b6fde449a03dc08912a2a4d9d655da5f25e0b2a2bbba67fde50150291d`。均为已核对的 Linux amd64 制品。
- 专用 local PV/PVC `test/impo-ls26-state` 已 Bound，节点为已有常开 ACK 节点。原身份、单设备 pairing、完整 LS26 核心账本和轮次墓碑已离线导入，独立读取核实内容与源包完全一致；UID10001、目录0700/文件0600。Retain；节点磁盘损失仍需离机备份和人工恢复，PV 的 1Gi 声明不等于文件系统硬配额。
- 固定四列操作表 `device_gateway_ls26_operation` 在核对真实数据库目标后只执行一次创建，随后另一个只读进程返回 `compatible_no_change`。没有更改业务表、绑定表或数据库权限。
- 新建独立播报试运行 grant，限定原主体/设备/node、允许 say、禁止 volume set，12:25 起有效八小时；Gateway 只持 token hash，适配器 token 独立 Secret。账号 developer key 留在 Mac。
- Mac LaunchAgent `ai.impo.ls26-usb` 已停用并禁自启，原 PID36774 已退出，原连接与进程锁已释放。导入后已按 UID 前提删除临时 Kubernetes Secret/离线容器，没有重新配对。
- Gateway generation82 单 Pod（Gateway + v6 health-only sidecar）已运行，原 node 于12:51:59正式注册到 Impo。原产品 dev revision2 仅 health。sidecar SA 凭据目录已遮蔽并实测为空，Gateway 原 SA/业务挂载保留。
- 12:54 云端 provider 发起一次只读预检，实际 `ls.get_device_info(fields:["volume"])` 返回20；来源为 `device_mcp_reply`，完成范围 `read_only_device_volume_query`，无 USB fallback、未重试。这是正式设备读回，**不是桌面 Impo invoke，也不是音量设置或发声**。
- 冷启动版本已通过独立审查并上线为 Gateway generation84。Gateway 镜像 `sha256:8f3cd8288f8e500785e18834c30f7ec3663a3315eec508ec34bdb68f4c001c3d`；适配器 v7 镜像 `sha256:e9b7151493d70a0b7a51d4de913faf60bd84e54a08fe1595931abe53278d5125`。更新前已显式停0并确认旧 Pod/身份退出，使用同一 PVC，未覆盖或重建状态。
- 13:05 新实例真实 context：online=true、audio_epoch=0、`observed_capture_fence_v1`、cold_idle_supported=true、media_epoch=5、busy=false、五项播放能力均true、say_supported=true。同一原 node 已重新注册，pairing 仍0600、SA 遮蔽仍为空。没有先唤醒或发起 ASR，也没有播放。
- 冷启动0只用于受持久 grant/独占 external-output lease 保护的真实捕获 fence，不制造epoch1；正常 ASR/SentenceBinding 默认正值约束保持。真实 Speech Synthesis 服务源码合同经实际 handler + provider 驱动、本地上游 peer 验证，不依赖 ASR/chat；未调用线上付费 TTS 或设备播放。
- v7 重启后只查原12:54 health ActionID，仍为 completed/volume20；这是原记录持久性核验，不是新一次设备采样。

私有证据在 `.impo-devices/evidence/`：`ls26-usb-identity-network-after-restart-20261103.json`、`ls26-runtime-after-user-restart-20261103.json`、`ls26-consumer-authority-prespeech-20261103.json`、`ls26-operation-schema-created-20261103.json`、`ls26-operation-schema-independent-read-result-20261103.json`、`ls26-dedicated-local-storage-binding-20261103.json`。

## 历史切换门槛（截至13:06；后续完成结果见顶部）

12:29 真实部署检查：Gateway generation80、ready1、容器实际 UID100/GID101，grant 普通文件0600，`/healthz` 正常。早先 `printf | nc` 探测曾得到 control/context 与 voice/context HTTP503 `device_registry_unavailable`；**该判断已更正**：stdin EOF 提前关闭连接并取消 HTTP context，造成数据库查询误报，不是真实 registry 故障。保持 stdin 10秒后，同一已部署版本的两个 context 均返回200、完整scope匹配、五项播放能力均true；此次观测 media_epoch=3、busy=false。证据为 `.impo-devices/evidence/ls26-context-probe-stdin-open-20261103.json`。候选 identity resolver 补丁未发布，已撤出业务源；没有绕过归属校验。

历史 `audio_epoch=0` 准入缺口已由上述正式冷启动版本解决；speech 开关已打开。v7 在持有原身份锁时，只读等待设备实际重连与新鲜能力，之后才启动首次 SDK Service/Noise；每次新 Noise 注册也重验。不会因同 Pod 里适配器过早退出而阻断 Gateway 的设备重连。

当时Gateway、专用状态与原 Gadget 已完成上述单实例迁移。SDK 已注册真实实现的 health + say；原产品更新仅作用于此现有产品的 dev channel，不创建新配对。当时Mac锁屏，真实桌面 Impo health 和首句播报尚未执行，已集中请求用户手动解锁并在盒子旁听测；后续结果见顶部。

已根据真实云端 handshake 生成 health + say manifest，官方 PUT 已确认 dev revision3；首次独立 GET 遇 RemoteDisconnected，只补只读查询，不重复 PUT。随后独立 GET 已确认 dev revision3，命令恰为 `device.health` 与 `speaker.say`；证据为 `.impo-devices/evidence/ls26-voice-v7-manifest-independent-read-20261103.json`。当时计划待用户解锁并准备听测后，由真实 Impo 首次发起上述短句；后续已完成，见顶部。任何派发结果未知时只查原 ActionID，不自动补发，不切 USB 或另一条云路径重复执行。

运行授权为此次试运行 grant，2026-11-03 **20:25（Asia/Shanghai）**到期；长期自动续权尚未实现。首次保存冷0的 v2 参数证明后，v6 会拒绝新历史；回滚必须使用兼容 v7 的代码并保留云端最新 tokens、账本和墓碑，不能启旧 Mac 旧库。盒子仍可能通过 Mac USB 取电，物理独立供电/拔线/关机需另做现场验收。

## 验收分层

| 层级 | 当前结果 |
| --- | --- |
| 模拟协议、播放状态和去重验证 | 已通过；不是实机 |
| 正式个人绑定和归属协议 | 已通过 |
| 原 Gadget 云端迁移与真实 Impo health | 同一 node 注册通过；真实桌面 Impo health 与原 ActionID 独立查询通过 |
| 网络音量设置及独立设备读回 | 正式 getter 独立读回20；设置未测 |
| Impo 发起且真实设备返回关联播放完成 | **实机通过**；标记02及g88后续两条新welcome原ActionID独立GET completed，严格TTS/PCM/EOS/device started/completed关联匹配 |
| 用户亲耳听到“连接成功” | **现场物理效果通过**；用户确认听到了完整原句，人工证据单独归档 |
| ENDED独立准入及后续精确播报 | **设备播放及独立模式匹配通过**；两条welcome原proof与fresh ENDED/standalone context完全匹配，canonical0/retired2，不伪造op模式字段 |
| 用户正常听到“欢迎回家” | **现场物理效果通过**；用户原答归档，听到次数及每条invoke的听测归属不推断 |
| 一条用户指令只派发一次 | **未验收**；后续实际两组不同health→say，来源/点击次数未确认，root/observer无发送或重发 |
| 盒子独立供电、Mac 关机后仍可控制 | 未验收 |
| iPhone Impo 控制、完整设备语音往返 | 未验收；此次是桌面精确文本播报 |

本轮只补精确播报，不把手工文本往返、Mac 扬声器、TTS 成功或 PCM 发送完成当作盒子出声。最终 ASR 事件及完整语音单轮交接另行接线，不作为这次首句播报的前置。
