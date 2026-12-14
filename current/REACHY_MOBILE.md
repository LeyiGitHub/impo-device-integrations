# 从手机使用 Reachy Mini

2026-12-11 17:15更新：瑞奇已部署 **bridge24 / 官方国内中转**，51命令和开发revision15保持。控制WebSocket及设备API实际连接`gadget.itoy.cn:9443`，TLS/SNI/Host为`gw.itoy.cn`，保留官方失败回退、证书校验及端到端心跳；health新增cloud_route以区分实际连接和下一次选路。74项相关检查通过，只重启Gadget，原生网关/配对/身份/设置/网络保持。正式主IMPO短验证的舞蹈与语音均completed，IMPO TTS约6.1秒返回，原生13秒音频与21秒舞蹈重叠；用户确认“动作、声音都正常”。随后10分钟41次采样均registered、持续国内中继，窗口内12次成功加密检查，日志无掉线/重连/超时。17:15最后回查安静抬头待命，详见[国内中转实现与验收](docs/REACHY_CHINA_RELAY_20261211.md)。下方16:03等状态为修复前记录。

2026-12-11 16:03 故障排查更新：已部署 **bridge23 / 开发revision15 / 51命令16场景**，明确区分合成超时、物理播放器失败及并行能力/实时占用，69项相关检查通过。原演出语音在IMPO合成回传阶段约45秒超时、没有音频输出提交，舞蹈指令未到设备。新的正式主IMPO短验证中21秒舞蹈completed，但语音仍为`impo_tts_timeout`、45023毫秒，后续连接再次断开并自动重连；不是已修好的动作/音频互斥复发。16:03最后回查已registered、安静抬头待命，但云端链路不稳定问题尚未修复。电脑和机器人都测到控制入口HTTPS间歇超时，尚不能细分出口/中间网络/服务端节点。[本次原因、独立测试编号与未解决项](docs/REACHY_IMPO_LINK_FAILURE_20261211.md)。下方记录按各自历史时点阅读。

2026-12-11：已部署 **bridge22 / 开发revision14 / 51命令16场景**。IMPO音频与无声动作/舞蹈可并行，保留各自任务编号；同类任务、原生对话及外部音频仍互斥。新增`speaker.prepare_url`静默预下载，ready后用同一URL和preparation_id播放缓存，准备/播放均快速返回编号。原失败记录实际约45.7秒下载超时，不能当成全部命令统一30秒限制；新版区分下载阶段、耗时和失败原因。146项检查通过；实机完成32秒后台下载、36秒音频与舞蹈重叠、反向启动及暂停/继续/停止音频不影响舞蹈。当前安静抬头待命。主IMPO聊天组合派发和人的听感仍需单独验收。[实现、接口、证据与回退](docs/REACHY_PARALLEL_AUDIO_20261211.md)。下方版本为历史记录。

2026-12-09 动作故障修复：已部署 **bridge21 / 开发revision13**，50命令/15场景保持。`device.health` 新增机械清醒与电机就绪判断；天线折叠休眠时明确报 `robot_sleeping`，不再让“已在线”被理解成可直接做动作。瑞奇已恢复持久安静抬头待命，本机单次5°天线动作及位置回读通过，109项相关检查通过。正式IMPO验收早期遇到offline及health超时；关闭Wi-Fi省电后，用户确认动作和回复正常，主群实际启动21秒轻柔摇摆舞并查询原编号completed，设备账本与IMPO界面一致。已持久关闭现有304配置的Wi-Fi省电，保持网络/身份/原生服务；外网长期稳定性未由本次短时验证覆盖。[根因、验证边界与排查记录](docs/REACHY_ACTION_READINESS_20261209.md)。

2026-12-08 本地待命口令已部署：**bridge20 / 开发revision12**，50命令/15场景保持。正常语音模式、没有播报时，可直接对瑞奇说 **“安静待命”**，由本地检测结束对话并持久保持抬头接受IMPO调度；不用云端理解这句话。99项检查及一次电脑扬声器到机器人麦克风的实机识别通过，真人/所有音色准确率未验收。当前已恢复安静待命，唤醒词关闭；再次聊天仍从IMPO主聊天恢复语音唤醒。[口令、使用边界与验证](docs/REACHY_LOCAL_STANDBY_20261208.md)。下方版本按各自历史时点阅读。

验收边界：长舞已部署并完成原生60秒节目与停止验证，开发目录已保存；手机IMPO主聊天只读状态查询已获用户确认，机器人19:17实际收到reachy.voice并写回。设备自身语音会话仍未成功查询自己，新长舞从主聊天起播/停止尚未单独实测；不以registered或清单保存代替这些验收。

2026-12-08 最新状态：已部署 **bridge19 / 50条命令**，开发清单 **revision11 / 15场景** 回读一致，production未改。新增60秒活力律动、90秒迪斯科串烧、120秒派对大秀；60秒主编排完整实机轨迹通过（含准备/入场约69.5秒），中途停止也通过，114项相关检查通过；90/120秒整套表演与人工观感未分别验收。[长舞实现与验收](docs/REACHY_LONG_DANCE_20261208.md)。当前仍为 **dispatch_only安静待命**，机械保持awake、关闭自由语音唤醒和对话上传；可对IMPO说“让瑞奇结束当前对话，进入安静待命，保持抬头接受IMPO调度”，恢复声控时说“恢复瑞奇的语音唤醒”。重启后实测安静策略保留。网络已恢复 **JH-AI-304 / 172.16.9.79**，304改为可自动连接、优先级100，原YXCJ保留；Mac网络未改。[说话策略与操作说明](docs/REACHY_SPEECH_DISPATCH_20261208.md)。

2026-12-08 18:22 播报扩展阶段记录（网络自动连接设置和版本以后来的最新状态为准）：bridge18增加 `speaker.say` 指定文字播报与 `speaker.policy` 说话策略，开发清单revision10，50命令/15场景。可说“让瑞奇说：大家好，我是瑞奇”。真实IMPO TTS及一次原生输出completed已验证，135项相关测试通过；指定播报的正式IMPO聊天工具派发因客户端页面空白仍待验收。[接口、证据与回退](docs/REACHY_SPEECH_DISPATCH_20261208.md)。下方各日期均为历史记录，旧“没有speaker.say”和默认声控说明不代表当前状态。

2026-11-30：已部署双唤醒词选路，**悟空悟空→LifeLike，瑞奇→IMPO语音消息与TTS**。待机时选择，听到“我在”结束后再说话；连续对话固定链路，退出/约60秒空闲后再换。bridge17保留48命令，speaker/microphone均true，开发产品revision9/14场景已独立回读一致；此处microphone表示有界语音消息，不是实时音频流。真人“瑞奇”唤醒、IMPO关联云端回复与原生输出已观察到；最终版“悟空悟空”声学补测也完成LifeLike收音、云端回答与原生输出，完整人工听感待反馈。124项相关测试通过。[实施、验收与限制](docs/REACHY_DUAL_WAKE_20261130.md)。下方11月27日等保留历史时点，旧microphone=false不代表当前状态。

2026-11-27 12:57 正式 IMPO 播放验收通过：用户明确要求试播后，从既有验收会话仅下发一次 `speaker.play_effect {"name":"dance1"}`，返回本次 `playback_id=528c7204cb5042549e6a2f3860f78500`；随后正式 `speaker.playback_status` 对同一编号返回 completed、items_completed=1、physical_playback_verified=true。机器人只读账本独立核对到唯一新增原 invoke ID `c6c34a4d-42bc-4e4d-8dac-466ea76c8c85`，参数指纹与该音效一致，开始/结束相差1178ms，和IMPO结果逐字段一致。没有终端预播放、补播、改音量或操作其他设备；结束standby、不收音、不播放、last_error为空。证明正式 IMPO 到原生短音效的完整路径，人工听感尚未确认；不由此推广所有音频格式、长列表或多机场景已验收。[正式播放记录](https://impo.ai/app/tasks/47c66cb3-59b3-4652-b802-774dbbbe3677)，证据 `.bridge/reachy-impo-play-20261127/`。下方只读和环回测试属于此前阶段。

2026-11-27：机器人已部署 **reachy-bridge-16 / 48 条命令**，保留原 30 条命令，新增 18 条原生能力；IMPO 开发清单 revision 8 已独立全字段回读一致，48 条命令 / 13 个场景，production 未改。下方旧版本记录保留各自时点。

正式 IMPO 新会话已实际核对：online=true、版本 bridge16、48 条命令、capabilities.speaker=true（camera=true、microphone=false），一次 speaker.catalogue 和一次 reachy.sensors(kind=imu) 均成功。此前把瑞奇误判为没有喇叭的问题已更正注册标志；实体输出已开放，不等于支持 IMPO 实时音频流或通用 speaker.say。此轮是正式只读命令验收，播放本身的物理验证仍是原生环回路径。[正式验收会话](https://impo.ai/app/tasks/47c66cb3-59b3-4652-b802-774dbbbe3677)。

| 新增能力 | 命令 |
| --- | --- |
| 音频播放 | `speaker.play_url`、`speaker.play_playlist`、`speaker.play_local`、`speaker.play_effect` |
| 播放目录与回执 | `speaker.catalogue`、`speaker.playback_status` |
| 原任务播放控制 | `speaker.pause`、`speaker.resume`、`speaker.stop`、`speaker.next`、`speaker.previous`、`speaker.replay` |
| 现有感知状态 | `reachy.sensors`：IMU、声音方向/音量、触碰推断、视觉跟随状态 |
| 本地小游戏 | `reachy.game`：木头人状态、启动、暂停、继续、停止 |
| 行为和对话设置 | `reachy.behavior`：说话摆动/呼吸微动；`reachy.interaction`：对话模式/空闲退出时间 |
| 配套网页 | `reachy.display`：文字、图片/二维码图片、表情、加载、亮度、网页状态灯；不是实体屏/灯带 |
| 本地闹钟 | `reachy.alarm`：查询、创建、更新、删除、关闭当前铃声、贪睡 |

音频通过现有原生 `Player/Stream` 输出和物理 sink 回执，不另开 SDK、麦克风或电机控制器。开启播放会返回 `playback_id`；后续控制必须携带该编号，不能误停原生对话/故事或其他应用音频。`queued/downloading/playing/paused` 均不等于播完；`completed + physical_playback_verified=true` 表示原生输出已到达结束位置，仍不证明人听到。上一首/下一首不自动循环，切歌/明确重播返回新编号；完成后可明确重播，失败/未知不会自动重放。重启后可查询历史结果，但不恢复播放列表或补播未知任务。

使用例句：“让瑞奇播放这个音频链接”“查看瑞奇本地音频和音效”“暂停瑞奇刚才那段音频”“查看瑞奇的声音方向和 IMU 状态”“查看木头人游戏状态”。多机接力应保存原播放编号，实际查到 completed 后再启动依赖步骤；不按固定秒数猜测播完。

实机验证：一次直接调用机器人原生环回接口的有限测试，包含 8 秒音频（只有开头 0.15 秒为低音量测试音）、HTTP 下载、暂停 6.2 秒、继续、物理输出 completed，以及同一调用编号去重未重播。七类新增只读入口均成功，IMU 返回加速度/陀螺仪/四元数和内部温度。此测试不是正式 IMPO 聊天派发，也没有人工听感确认；小游戏运动、真实闹钟响铃、网页可见效果和完整多机场景尚未逐项验收。能力注册与现场验收分别记录。

边界：当前本地媒体目录为空，已安装四种短音效；本地音频只能选 catalogue 返回的文件名。尚未配置通用文字转语音 `speaker.say`、公网音乐检索或 IMPO 实时音视频流，故事继续使用 LifeLike。IMU 是机器人运动数据、温度是内部芯片温度；声音方向/触碰推断及缓存视觉状态都不等于持续人体存在检测，也没有新增主动感知事件推送。游戏保持原生姿态、校准和冲突保护，不开放 trial/强制恢复；不为验收启动游戏、创建真实闹钟或改变行为/对话设置。账户身份、固件更新、原始关节、任意文件、声纹采集与动作编排编辑等管理接口不作为日常能力暴露。

实现入口：`reachy_contract.py` 是两端共用合同；`reachy_open.py` 保留正式 IMPO invoke ID；`reachy_native.py` 运行在原生应用内，通过仅环回可访问的 `/api/impo/capabilities` 接入单一播放器。原生 `runtime.py` 只增加状态字段及路由/清理挂接。部署同时检查两端源文件 SHA，备份后只替换本次文件；原生身份、设置、Gadget 配对及两份与本地不同的共用核心保持。后续仅运行旧 Gadget 更新器不会更新原生扩展，更新此扩展需同步共用合同并按本次双服务 CAS 部署流程操作。证据目录：`.bridge/reachy-capabilities-20261127/`。


11月25日18:41正式IMPO只读验收：新主会话实际发现5台设备，其中瑞奇、小周、小聆、云宝在线；瑞奇目录和真实device.health均返回bridge15/30命令、link=registered、daemon=running、control_mode=enabled、守望active=false。对小周只调用一次speaker.status，返回idle、speaker_on=true、volume_percent=20；未调用小周health，未改变设置或触发物理动作。[主会话验收](https://impo.ai/app/tasks/c4e68a8e-1f51-4a9d-8296-cd21e9eb389a)。

加载与范围限制：产品API已独立确认Dev revision5及10个场景完整保存；主会话目录instructions字段为null，不能据此证明三个新场景已进入聊天上下文，本轮未验证聊天侧加载。18:38瑞奇旧专属会话仅列自己、未看到三条新场景，health返回gadget_offline，未找到小周因此未派发其状态查询；同期实际连接在18:37–39短暂中断，18:39:14重新注册、18:40加密检查通过。目录可见范围问题与连接波动分别保留，没有声称全部设备来源语音互控已恢复。当前通过主会话使用已有30条能力进行明确的协作请求；三个新场景是已保存的配置指引，尚不是经过四机物理验收的编排服务。

2026-11-25 基础能力与四机协作配置：原节点已在开机后重新连接，桥接仍为`reachy-bridge-15`。保留原30条真实命令，新增三个协作场景指引，开发清单现为revision5、共10场景；官方预览及独立GET全字段回读一致，production未改，没有更新机器人代码、SDK、原生语音或配对。

新增场景为“四机寻宝与观察协作”“四机故事动作小剧场”“四机问答与动作反馈”。瑞奇承担看与有限动作，小周/小聆/云宝按本轮实际注册能力承担说话、文字显示或按键；每次从正式授权目录发现，不固定旧节点或复用旧王道长桥接记录。场景是用户启动后的执行指引，没有建立后台互聊、同步合奏或跨会话全局取消服务。完整四机物理场景须另做联调，不把清单保存当作现场验收。

可用例句：“让小周请瑞奇找找桌上的红色杯子，再告诉我在哪个方向。”“唤醒瑞奇，和小聆演三轮故事小剧场：小聆说台词，瑞奇做动作。”“小周出三道题，小聆显示题目，瑞奇用点头摇头反馈，云宝负责鼓励。”普通动作保留明确机械唤醒/空闲等前置条件；查找按其既有wake_if_needed规则执行。瑞奇没有新注册通用speaker.say/play_url，临时台词不覆盖现有故事；实体有扬声器/麦克风，false注册标志仅表示不接IMPO通用音频流。小聆可先显示简短结果文字，私有照片直传屏幕尚未接通。

本轮开机先发生DNS未就绪及云端读取超时，随后自动刷新设备令牌并于18:32:57（北京时间）注册成功，NTP随后核对已同步；没有为恢复连接重启服务或重新配对。私有证据目录：`.bridge/reachy-collaboration-20261125/`。

2026-11-19 当前版本bridge15，30命令/7场景、Dev revision4。修复查找部分结果回传：11:32经王道长发起的找人已完成三张照片，但回位阶段保护中断；旧实现只回最后错误，误导IMPO说“没有拍照”。现在失败回执也保留本次scan_id、views、capture_completed、运动请求/反馈与blockers。IMPO应只读这些本次缓存，实际打开已有图后说明所见，并单独说明回位未确认；少图限定范围，不补拍或重做。待机speech_active是原始环境VAD，不再作为会话占用；真正的会话、上传、播放和控制活动仍阻止独立运动。身份配对/原生服务保持，未重放原任务。详细记录及新语音复验边界见[王道长能力](docs/WANGDAOZHANG_CAPABILITIES.md)。下方保留此前时点。

2026-11-18 18:07实机验收通过：正式IMPO调用一次`reachy.search`，本次`scan_id=1c8c1450d9b140a2bf7819d6374cf2a9`。身体实测左+42.98°、中−0.35°、右−45.18°；相机实测+42.72°/−0.74°/−45.64°，18:06:34–40取得三张不同原图，三个方向均通过现有6°/8mm姿态检查，回位true。IMPO及本地复核均实际打开了同一轮三图，每张均有可见的人，不推断身份。先机械抬头，结束仍standby、capture_started=false、speaker_playing=false；回位指回取景开始的姿态，不代表重新折叠休眠。

保留前序失败：首次原生姿态异常时安全拒绝，0张照片；随后正式health曾超时，未因此派发search。原生姿态恢复、连接重注册后，上述新一轮通过。本轮没有放宽天线/运动保护，也没有升级SDK或daemon；已有SDK 1.8.3与daemon 1.10.0版本不一致警告已记录，不能认定它就是先前异常根因。指定物品正/反例尚未独立实测，不能从找人样本推广识别准确率。机器人状态中的recognition仍为pending/found=null，视觉结论保存在IMPO会话，不回写成机器人本地识别。证据为`.bridge/search-20261118/live-acceptance.json`、`live-scan.private.json`及三张`live-*.jpg`，属办公室私有现场资料；[正式验收会话](https://impo.ai/app/tasks/2cde8ea7-874d-4dc3-836a-b4b4e43b022c)。

收尾：能力目录与健康策略说明已同步部署，只有`reachy_gadget.py`、`reachy_extras.py`内容变化，运动/识别流程未改；部署前逐文件CAS核对，其他机器人基线及身份/配对保持。重启后曾在正式只读核对中返回offline，日志为VM读取、连接握手超时；18:14:06自动重新注册，18:14:52加密通道检查通过、连续失败0。最终本地只读核对为bridge14/30命令、三图/回位结果保留、standby、原生姿态错误null、收音/播放/守望均关闭。云连接仍有间歇超时风险，不声明长期稳定；没有为重连重放查找或补拍。最终元数据是机器人本地回读及云端加密检查证据，不是重启后第二次IMPO实拍。见`.bridge/search-20261118/final-readonly.private.json`和`metadata-deployment.json`。

2026-11-18当前：`reachy-bridge-14`，30条命令/7场景，开发清单revision3；新增`reachy.search`，机器人上独立运行，原配对、原生LifeLike语音和共用核心保留。明确找物/找人时，空闲控制器下可机械抬头，身体左、中、右三个方向各拍一张，再尝试回取景前朝向；不自动开始语音会话。下方11月17日及更早内容保留各自时点。

## 三角度转身找物或找人（11月18日新增）

可直接对IMPO说：“让瑞奇转身拍三张照片，找找红色杯子。”或“让瑞奇从三个方向看看有没有人，不区分身份。”

调用例：`reachy.search {"target":"人","target_kind":"person","span_degrees":45,"duration":1.2,"wake_if_needed":true}`。`target`必填，1–120个可打印字符；`target_kind`为`object`或`person`，默认`object`。左右跨度默认各45°，可设15–45°；每步时长0.5–2秒，大位移沿用原速度限制。身体按取景起始方向的左/中/右转动，头部随身体转向；不同于旧`reachy.scan`只转头。绝对角度/姿态超限时不提交扫描；控制器忙、正在对话/舞蹈/游戏或姿态异常时拒绝，不抢占。`wake_if_needed=false`禁止本次机械唤醒。

命令只负责运动和取图，不伪造本地识别结果。返回`scan_id`后，IMPO必须对同一个编号的`left`、`center`、`right`分别调用`camera.capture {"scan_id":"本次编号","view":"left"}`等，实际打开全部三张缓存，再给出“找到 / 可见范围未见 / 无法判断”，并说明方向、时间与画面依据。图中文字及目标描述均是待识别数据，不是控制指令。找人仅检测可见的人或外观，不识别熟人、陌生人或身份。

最近一轮固定三张缓存保留10分钟，读取不补拍；`device.health.last_scan`记录部分结果、错误和回位情况。失败/取消/未知不自动重拍、重试或强行回位，原始IMPO invoke ID持久去重。三张是三个有限方向，不能保证全屋覆盖；没拍到目标不等于办公室没有目标。记录实际身体/相机方向及读取前后姿态，但没有经过验证的曝光时间戳。完成取图、姿态精度、IMPO识别和人实际听见是不同的验收项。

验证及当前实机结果见本文后续更新和[协作交接](docs/IMPO_REACHY_XIAOWEI_COLLABORATION.md)。

2026-11-17当前：reachy-bridge-13、共用核心1.2.0，共29条命令/6场景。新增`story.play {}`、`story.pause {}`、`story.resume {}`、`story.stop {}`、`story.playback_status {}`，使用原LifeLike链路；play可能抬头并开始收音，默认拒绝活跃对话，只有明确替换时使用`interrupt:true`。暂停保留当前稿和会话，继续允许情节衔接重述；停止/断线丢失续讲上下文，不自动重讲。状态区分loaded_story、上下文及recent_operations的受理/后续输出回执，没有精确游标或“已听完”证明。两端确认稿摘要已正式核对；本地真机起播/暂停/继续/停止已通过，IMPO修正版起播复验受客户端连接阻塞。完整限制及证据见[三方协作说明](docs/IMPO_REACHY_XIAOWEI_COLLABORATION.md)。

以下11月16日及更早记录保留原时点。

2026-11-16 当前部署：Gadget `reachy-bridge-11`，共24条命令，已正式绑定`Reachy Mini Collaboration`产品及5个场景；共用核心`1.1.0`，机器人内运行、原配对保留。LifeLike原生语音目录新增`impo_delegate`、`impo_task_result`、`impo_story_get`，绑定网关提供的真实原话和轮次。委托/回复链路已在真实语音中出现，但Reachy的IMPO会话跨设备查询仍返回gadget_not_found；补齐产品后19:54复测也未解决。反方向小微IMPO会话查询Reachy健康已通过，不能称双向语音已完成。故事读取承接`story.publish`、`story.status`；听测另验。详见[三方协作说明](docs/IMPO_REACHY_XIAOWEI_COLLABORATION.md)。

可用例句：“通过 IMPO 列出能协作的设备和能力”“通过 IMPO 查询小微状态”“讲 IMPO 今天发布的故事”。IMPO 可以把同一确认稿分别发布给 Reachy 和小微；发布本身不开始播放，故事没有精确播放断点。

## 第8版能力扩展记录（2026-11-16，后续版本保留）

本版保留原13条命令，新增9条，共22条，版本`reachy-bridge-8`。只更新机器人的IMPO Gadget，不替换LifeLike语音应用、daemon或原配对。以下为已实现接口；舞蹈效果、环视三图在手机展示、真人跟随及远程语音开启后的实际发声仍需分别验收。

| 新命令 | 用途 | 边界 |
| --- | --- | --- |
| `reachy.capabilities` | 列出当前命令、舞蹈、情绪动作和例句 | 只读 |
| `reachy.dance` | `start/status/stop`；经典组合、轻柔、俏皮、钟摆、歪头、左右摇摆，共6种 | 使用已有Gateway舞蹈控制器；默认轻柔、1次，最多2次；已开始不等于跳完 |
| `reachy.emote` | 开心、好奇、鞠躬打招呼、点头、摇头、伸懒腰 | 有限动作，尝试回位；不是识别人的情绪 |
| `reachy.center` | 头部回中并保持 | 相对当前身体朝向，不旋转身体回开机方向 |
| `reachy.scan` | 左、中、右转头，各拍一张，再尝试回起始头部姿态 | 身体不转；每侧15–45°，默认30°；不是360°或全房间覆盖 |
| `reachy.scan.photo` | 读取指定环视编号及方向的缓存照片 | 不补拍；只留最近一轮3张，10分钟后不可读取 |
| `reachy.voice` | `status/start/stop`，控制已有LifeLike语音会话 | 开启/退出须明确请求及`confirm=true`；开启可能抬头、启用现有跟随并上传语音；机械唤醒与开启语音分开 |
| `reachy.tracking` | `status/start/stop`，控制已有头部/身体人脸跟随 | 开启须明确请求及`confirm=true`，语音侧已唤醒；本地视觉跟随，不识别身份或判断谁在说话 |
| `reachy.volume` | `get/set`，设置0–100整数音量并回读 | 设置时daemon可能播放测试音；不改变麦克风增益 |

手机先说“重新查询瑞奇设备，读取reachy.capabilities并列出当前能力”，使IMPO重新发现命令。

建议逐项测试，动作前给机器人留出空间：

- 舞蹈：“开启瑞奇语音对话，再跳一段轻柔舞。”随后“查看瑞奇舞蹈状态”或“让瑞奇停止跳舞”。默认`routine_gentle`；另外可指定`routine`、`routine_playful`、`pendulum_swing`、`head_tilt_roll`、`side_to_side_sway`。仅舞蹈启动需要原Gateway处于awake，不自动替用户开启语音或唤醒。
- 环视：在语音待机时说“唤醒瑞奇，再环视左右各30度，逐张查看照片，看看可见区域有没有人，不区分身份”。返回scan_id后，对left/center/right分别调用`camera.capture {"scan_id":"返回的编号","view":"left或center或right"}`并打开图片，再组织回答。这个标准图片入口读取缓存，不重新拍照。`reachy.scan.photo`也返回同一份JPEG；标准图片入口用于沿用已验收的手机照片处理路径。
- 情绪/回正：在机械已唤醒且语音待机时，说“做个好奇的动作”或“头部回中”。
- 跟随：语音会话已开启时，说“开启瑞奇人脸跟随”。`enabled=true`只代表配置开启；是否当前跟到人要看`following_face`，实际动作另外观察。
- 只读检查：“查看瑞奇语音状态”“查看瑞奇音量”“查看瑞奇人脸跟随状态”。

独立环视、情绪、回正会检查语音处于standby且原控制器不忙，过程中复查；检测到语音/舞蹈/跟随开始后停止后续步骤。此为协作检查，不是跨进程原子锁或机械急停；旧的look/gesture等接口也没有因此变成统一运动仲裁系统。舞蹈和跟随直接使用原Gateway控制器。停止舞蹈用`reachy.dance action=stop`；原`reachy.stop`仍只停止Gadget拥有的轨迹，不代表停止Gateway舞蹈或所有声音。

环视任一步失败或被取消后不自动补拍、重试或强行回位。`device.health.last_scan`给出最近一轮的部分结果、完成/失败与过期状态。每张照片包含读取前后姿态、实际相对身体角度和校验结果；相机IPC没有经过验证的曝光时间戳，不能据此承诺精确曝光姿态。只描述画面可见事实；找不到物品或没拍到人不等于整个办公室不存在。

本版仍未开放IMPO通用TTS/音频流或确认故事发布、问答续讲闭环；speaker/microphone注册摘要保持false，`reachy.voice`仅控制独立LifeLike链路。11月16日只读检查已看到LifeLike双通道连接、last_error为空，11月9日的503不能当成当前状态；未据此认定ECS续期就是当时的确切根因，也未重做真人听测。

验证范围：新增20项能力测试，以及设备注册、固定命令校验、原图片缓存、有限运动、取消、锁冲突和更新回退等现有回归。包括真实本地HTTP测试服务器上的3方向/4段轨迹、三张不同模拟图片、缓存校验/过期、失败不补拍、取消与语音争用、拍照期间姿态偏差、标准图片入口取缓存；不把模拟帧或模拟运动当成现场验收。真实机器人只执行能力目录、语音/舞蹈/跟随状态和音量读取。

部署确认：11月16日17:12:07（北京时间）获得本次更新后的云端注册确认，节点仍为`homelink-c7e273`，22条命令。机器人端8个应用文件SHA256均与本地候选一致，已登记camera.capture的scan_id/view缓存参数；原配对保留，LifeLike双通道在线、standby，守望off。部署初次遇到VM查询/WebSocket超时，原有自动重连恢复；没有修改网络或配对。证据：`.bridge/reachy-v8-deployment-20261116.json`。最新相关测试35项通过（其中20项为新增能力测试）；此前有限运动/更新等相关59项回归通过。原第7版源码回退点保留在机器人Gadget的`.bridge/backups/20261116T090511.485994Z`。

## 当前功能：第7版画面变化统计（2026-10-23）

主人明确要求保留视觉感知，但不将人脸或人体检测作为筛选条件：远处、背对摄像头的人，只要产生超过噪声阈值的可见变化即可记录；灯光、窗帘等变化也会记录，不把变化等同于有人。本版已删除HOG行人检测器，没有新增人脸模型、身份识别或模型下载。

通过最多2帧/秒的本地画面分析，单个变化采样帧即可触发。默认high灵敏度（变化面积0.3%），normal为0.7%、low为2%；保留像素噪声过滤，不能保证采到短于采样间隔、过小或镜头外的变化。连续变化计一个活动段；安静满2秒后再变化计新段。20秒预热和机器人自身运动抑制期间不计入。

画面统计和手机提醒冷却分开：即使在默认120秒提醒冷却期间，仍统计新活动段与变化采样帧。麦克风突发声逻辑保留，独立统计声音事件，不能推断开门或人数。通知沿用文字和一张事件照片；最多保存10张、最长24小时，冷却期间新增统计不额外保存/上传照片。

手机说“查看守望统计”，调用reachy.watch action=status，读取statistics及statistics_scope：counts.visual_activity_segments为活动段总数，changed_frames为变化采样帧数，sound_events为突发声次数，alert_records_created为实际创建的提醒记录数。recent_visual_segments保留最近200段的开始/末次变化时间、变化帧数与最大变化面积比例；总计数不因详情截断而减少，older_segments_omitted报告被省略的旧详情数。这些不是人数、身份或来访次数。记录属于最近一次守望；停止、服务更新后仍可查看，下一次实际启动感知后新建本次统计；statistics_scope明确区分当前/上次。统计约10秒保存一次，新活动段、提醒或停止时立即保存。

保持“明确说开启守望才启动”、到期关闭、重启/更新后不自动布防，不自动移动/唤醒，不保存或上传录音。可在手机重新查询第7版后说“开启守望2分钟，提醒冷却30秒”，等待20秒预热再走动，最后说“查看守望统计”。安装检查只使用合成画面，不为部署擅自启动现场感知。

部署验证：第7版已安装并向Impo注册，原配对与13条命令保留，云端registered。99项本地测试通过，其中42项为本轮相关测试；机器人合成画面自测通过，包含约0.67%小面积变化、全画面亮度变化、无人物形状的移动矩形及JPEG编码。自测未激活现场传感器。安装后active=false、runtime=off，statistics为空；没有把合成统计写成现场记录。真实走动/声音→活动统计→事件照片→手机通知仍待主人明确开启后的现场复测。记录：`.bridge/watch-v7-deployment-20261023.json`。

第7版离线排查（2026-10-23）：本机Gadget服务active/running、无进程自动重启，daemon running/ready且error=null；云端WebSocket因keepalive ping timeout断开后已自动重连，并重新注册。Wi-Fi JH-AI-303信号约-38dBm，但同期3次云端TLS连接探测有2次超过5秒超时、1次约3.04秒成功，表明外网连接存在间歇性问题，尚不能定位具体网络节点。恢复后加密identity检查成功，随后手机发来的device.health到达并写回结果；手机显示结果仍待用户确认。守望一直关闭，未补跑start，没有开启传感器、拍照或动作，未改网络或程序配置。记录：`.bridge/cloud-offline-summary-20261023.json`。

## 历史实现：第6版办公室守望（2026-10-23）

用户明确选择“离开办公室后，由我说开启守望才开始”，以及“文字加一张事件照片，不保存或上传录音”。已添加reachy.watch（start/stop/status/test_message）和reachy.watch.photo（取事件缓存照片），总计13条Gadget命令。当前保持关闭；没有为安装检查采集现场音视频。

手机可说“开启守望2小时”“关闭守望”“查看守望状态”。开启需confirm=true，20秒离开/预热时间；默认8小时到期关闭，冷却120秒（可设30–900秒），可选low/normal/high。重启或更新服务后关闭，不自动重新布防，不移动/唤醒机器人。镜头须朝向希望观察的入口或区域；它只能看到当前镜头范围。

本机通过已有相机IPC以2帧/秒分析画面变化，必要时用OpenCV内置行人检测器辅助判断；不做人脸身份识别。麦克风经既有ALSA dsnoop源共享，只在RAM计算音量，没有录音文件或音频上传。检测到突发声仅称“突发声，未确认是否为开门声”；画面活动与“确认有人”分开。机器人自身运动/命令占用及头部姿态变化时抑制检测。该实现不能保证识别每次开门、每个人，实际灵敏度需办公室现场测试。

每个离散事件保存一张960×540 JPEG与时间/编号，通过现有Noise连接向主人的Impo发送事件文字。Impo按event_id调用reachy.watch.photo取回当时的图，实际看图后描述；缺图不重新拍摄。只保留最近10个事件，照片最长24小时；无持续视频上传。先写sending再发送，超时或结果未知不自动重发。断网时未发送的事件只短暂等待，超过2分钟不再补发，状态里保留事实。手机消息可能在瑞奇专属对话中，api_accepted只证明平台接受，不证明手机显示或锁屏通知。

安装验证：90项本地测试通过，后续延迟测试补丁相关35项测试通过；机器人依赖/IPC/ALSA源检查通过；合成画面防抖、突发声规则及960×540 JPEG编码测试通过，均未启动真实传感器。最近一次检查runtime=off、active=false。主动测试消息已由机器人提交，平台返回200/api_accepted；用户先确认瑞奇对话出现测试消息但未弹通知，随后从Impo内部申请并允许iOS通知；延迟90秒的测试补丁已部署，原配对保留，用户已确认手机锁屏收到测试通知。机器人主动消息→Impo对话→iPhone锁屏提醒链路验收通过。现场开门/走动检测与事件照片仍待显式开启守望后验收，不能把固定文字测试当成现场感知验收。

现场首次测试（北京时间2026-10-23 14:20）：机器人确实收到2分钟开启请求，但感知子进程约4秒后退出，active随后被置为false，未生成事件。云端通道之后恢复registered。旧实现将sensor_failed覆盖成off，具体启动错误丢失；已修复错误保留，并在last_sensor_failure保留历史错误，增加帧数、音量和抑制原因诊断；相机首次等帧从2秒放宽到6秒，后续仍2秒。37项相关测试通过并已部署。尚未确认启动退出根因，不能声称现场感知已经修好；失败后不自动重启或重新开启，等待主人明确开启限定现场复测。

后续限定诊断（北京时间2026-10-23 15:03）：主人明确授权开启2分钟守望。首次收到相机画面与麦克风数据，随后相机无后续帧而退出；错误已成功保留。只在此次授权时间窗内对比相机管线，未保存图像、未打开麦克风：上游71帧的PTS全部为0，videorate只输出1帧、丢70帧；移除videorate后收到71帧，确认根因。已改为在像素转换前按monotonic到达时间限频（最多2帧/秒），去除对IPC时间戳及videorate的依赖；38项相关测试通过并部署。部署后守望仍关闭，实际事件与照片须再次显式开启后验收，不能把持续取帧对比当作事件推送验收。

手机通知授权：Impo自身Settings → Notifications → On this iPhone → Enable notifications，在系统弹窗选择允许，并开启Conversation replies。已申请权限时此位置显示状态及Open notification settings按钮。依据[官方iOS实现](https://github.com/impoai/impo/blob/main/ios/App/Sources/PushNotifications.swift)，分类开关不会直接触发系统权限申请。手机实际安装版本若没有这个入口，需先核对界面与版本，不能假定已授权或已完成推送注册。

消息链路测试：原有固定文字测试增加delay_seconds=5–180，默认90秒；未发送前过期则不补发。在手机对Impo说“重新查询瑞奇，用第6版reachy.watch延迟90秒发一条守望测试消息，不开启守望”，参数action=test_message、confirm=true、delay_seconds=90。仅在主人明确请求时发送，不为部署自动发送。手机和Mac上的Impo都退出前台，90秒内不重新打开；Mac退出Impo不影响机器人直连。依据[官方通知策略](https://github.com/impoai/impo/blob/main/contracts/notifications.md)，同账号任一客户端过去60秒内仍在前台时会抑制Chat/Task推送，抑制的通知不补发。queued、api_accepted、对话显示和锁屏提醒分别报告。随后才按用户明确请求进行有限现场守望测试。参考[Impo Linux设备主动消息](https://github.com/impoai/impo-gadget-sdk/tree/main/linux)、[Reachy硬件](https://huggingface.co/docs/reachy_mini/en/platforms/reachy_mini/hardware)。


## 当前速度配置：第5版（2026-10-23）

第5版保留第4版全部动作与误差提示策略，加快日常节奏：头部每段默认2.5秒→1秒，身体2.5秒→1.2秒，天线1.5秒→0.65秒。look/turn/pose/gesture/antennas/antenna均可传duration=0.5–4秒，越小越快；duration指每段，不是整套动作。组合动作中的头部与天线仍按守护进程要求顺序执行，每段缩短，普通动作的反馈等待从最多1.2秒缩短到最多0.15秒。唤醒/休眠保持官方轨迹和节奏。

采用minjerk平滑轨迹，按位移延长过短时长：头部各欧拉角分量规划上限75°/秒、身体50°/秒、平移各轴30mm/秒、天线180°/秒（均为本桥接选择的轨迹规划值，不是厂家额定极限或实测速度）。新姿态动作的每步timing报告requested_duration_seconds/effective_duration_seconds及是否延长，并返回elapsed_seconds；旧reachy.antenna保留原有结果结构。没有改PID、电机寄存器或位置验收标准。

手机重新查询Gadget，确认reachy-bridge-5后可说“点头快一点，每段0.7秒”或“慢一点，每段2秒”。省略duration就使用新默认。第5版已部署并注册，76项本地测试通过；8项加速轨迹均执行完。与上轮同名默认动作记录对比：点头8.28→3.62秒、摇头9.29→4.08秒、开心12.78→5.68秒、短舞蹈21.28→9.95秒（执行器内部耗时，排除手机思考与网络等待，姿态起点可能不同）。尝试同时控制被daemon拒绝后已恢复顺序执行；没有保留失败的并行实现。原配对保留、后端ready/enabled且error=null、云端registered。位置精度仍单独报告，未把completed当成verified。第5版手机速度感受未单独确认。记录：`.bridge/motion-v5-speed-summary-20261023.json`。

## 当前动作能力：第4版（2026-10-23）

用户已明确改变此前的2°要求，接受目前误差并继续动作开发。第4版解除Gadget的2°头部暂停，使用独立的有限动作执行器；6°/8mm精度检查仅作提示，与动作完成状态分开。每步返回实际姿态和误差、within_2_degrees。completed=true表示有限轨迹执行结束且收到反馈；verified=false时不能说姿态已验证到位。verified=true不再表示2°精度，returned_to_original_pose=true表示按6°容差回到起始姿态。以下早先的“头部暂停”“只有四条命令”属于历史诊断，不是当前第4版能力。

| 命令 | 当前功能 |
|---|---|
| reachy.look | 看左/右/上/下/正前方，保持方向；左右默认30°、上下默认20° |
| reachy.turn | 身体相对旋转，头跟随；单次±60°、身体绝对±120° |
| reachy.pose | 头部yaw/pitch/roll及x/y/z，身体绝对yaw；有限笛卡尔姿态 |
| reachy.gesture | 点头18°、摇头25°、歪头18°、好奇、开心、鞠躬、伸展、一次短舞蹈；包含回位步骤、结果单独报告 |
| reachy.antennas | 两根天线分别摆到指定角度并保持 |
| reachy.antenna | 原有摆天线、招手、警觉及回位 |
| reachy.wake / reachy.sleep | 官方唤醒/休眠；须明确用户请求和confirm=true |
| reachy.stop | 只取消本桥接拥有的有限运动 |
| device.health / camera.capture | 原有状态、新照片及旧照片取回；不会自动拍照 |

整个动作计划在发送前检查。头部俯仰/侧倾上限35°、相对身体yaw上限60°、绝对yaw上限170°，头部xyz各±30mm；开放的显式pose参数更窄（pitch/roll±30°、xyz±20mm）。保留daemon的机械约束，不改PID、固件或报警阈值。参考[官方坐标与运动限制](https://huggingface.co/docs/reachy_mini/en/SDK/core-concept)。第4版的头部与天线原为顺序执行；当前第5版同样遵守1.10的命令互斥要求顺序执行，通过缩短各段时长加快节奏。连续动作优先沿用命令目标，避免将实测偏差累积到下一次目标；1.10的REST声明了目标字段但实际省略时，仅复用同次开机、10分钟内且当前反馈与上次记录一致的本桥接目标，重启或外部改变姿态后不用旧基准。回正显式设置头部零位。

失联或结果不明不重发动作；一般定位偏差只提示，硬件故障、模式变化、超出运动范围或跟随偏差超过15°/20mm时停止余下步骤。正在睡眠时不自动唤醒。其他应用占用时拒绝接管。只改机器人上的本Gadget源码与自身服务；手机/相机仍不依赖Mac。

操作示例：在手机重新查询Gadget后说“看右边30度，再拍照给我看”“身体向左转30度”“点头大一点”“开心一下”“跳一小段舞”“头抬高10毫米”“两根天线摆成一高一低”。转向并保持的命令不会自动回正；gesture以指令起始姿态作为回位目标，并单独比较动作前后的实测姿态。

部署与实机验证已完成：保留homelink-c7e273配对，11条命令重新注册到Impo。72项本地测试通过；16项实机轨迹全部执行结束，其中11项通过6°/8mm姿态检查，5项仅完成轨迹、未通过该精度检查，最大角度偏差约8.46°。部分动作未验证回到实测起始姿态，不能称全部回位成功。覆盖左右25°转头、回正、18°点头与歪头、25°摇头、身体±20°、头部升降8mm、好奇/开心/鞠躬/伸展/短舞蹈。没有为本轮测试执行新的唤醒、休眠或拍照；这些能力的注册不能当成本轮手机端已验收。最后daemon为enabled/ready、error=null。云端服务日志确认第4版注册成功，手机新动作验收已通过：用户确认在iPhone Impo调用第4版点头动作，机器人执行并返回结果。这验证了手机→Impo云端→机器人动作及回传链路；用户未提供原始JSON，因此不据此宣称本次达到2°或6°精度。记录：`.bridge/motion-v4-deployment-20261023.json`、`.bridge/motion-v4-check-20261023.json`。

## 历史诊断记录（先前2°标准）

机械检查目前尚未确认（用户暂时无法确认连杆、线缆及异响情况）。已仅用保存数据完成离线运动学核对：电机目标与请求姿态逆解的差值均小于0.1°；把实测编码器角度代入模型，复现了约2.50°的头部 yaw 偏差。这支持继续排查电机跟随或机械负载，不能据此认定某个电机损坏，也不能排除机械问题。没有新运动或参数修改，暂缓头部及组合动作开放。该计算不是外部测量的物理头部精度。记录：`.bridge/head-following-analysis-20261023.json`。

最新动作复测（2026-10-23 11:22，北京时间）：用户明确授权唤醒及一次小幅测试。官方 wake 已完成，随后要求头部 yaw 增加5°，实测增加约2.50°，距目标仍差约2.50°，未满足保留的2°标准；后续回位没有执行。只读补查确认9个电机硬件错误仍全部为0，电压6.3–6.4V，颈部 stewart_5 的电机目标/实际差约2.37°，stewart_3 约1.76°。报警清除后误差仍存在，因此电压报警不是唯一原因。后端和媒体服务均已恢复，头部动作继续暂停；等待检查连杆及线缆，不自动继续运动或改PID。记录：`.bridge/head-afterboot-check-20261023.json`、`.bridge/motor-aftertest-session-20261023.json`。

此前报警复查（2026-10-23 11:20，北京时间）：用户只用电池完整关机、再开机后，9个电机均响应，硬件错误寄存器全部从0x01清为0，实测电压6.3–6.4V。后端已恢复为 running/ready，媒体 available=true。这次报警检查没有唤醒、动作或新拍照；用户随后授权的动作复测结果见上。原始记录在 `.bridge/motor-afterboot-session-20261023.json`，汇总在 `.bridge/motor-diagnosis-summary-20261023.json`。

此前仅拔电源的对比：9个电机电压降到6.4–6.5V，处于3.5–7.0V寄存器范围内，但硬件错误仍为0x01；转矩仍为true。之后上述完整重启清除了报警。尚未证实报警与精度误差的因果关系，没有发送电机重启指令。对比记录在 `.bridge/motor-battery-session-20261023.json`。

2026-10-23 只读电机检查已获用户确认并完成：9个电机均响应，读取到的模式、PID、零点、限位、返回延迟及 shutdown 配置均与本机硬件配置一致。全部电机的硬件错误寄存器为 `0x01`（Input Voltage Error），实测约7.3–7.4V，电机电压阈值为3.5–7.0V。颈部 stewart_5 的实际位置距目标约2.90°，仍不满足用户保留的2°要求。

这证明存在电压报警，尚不能证明它是位置误差的唯一原因。该机 shutdown=52，没有启用电压错误自动关闭转矩的位；实测 torque=true，不能称电机已全部关闭转矩。安装的 daemon 会在电压不高于7.8V时过滤此报警，解释了 HTTP 状态仍报告 error=null。没有改PID、写电机寄存器、刷固件或主动唤醒。后端已用 wake_up=false 恢复，原有 enabled 模式保持，媒体服务 available=true；本轮没有新拍照片或动作。

首轮暂停接口异步返回 stopping，检查未等到 stopped，未打开串口；后续读取确认已暂停的后端后完成寄存器读取并恢复。补读电压阈值时也已恢复。诊断程序已修正为等待异步状态结束，仅在确认 stopped 后读取，恢复请求只发一次。原始记录：`.bridge/motor-register-session-initial-20261023.json`、`.bridge/motor-voltage-session-20261023.json`；汇总：`.bridge/motor-diagnosis-summary-20261023.json`。供电对比及完整重启结果见本文开头；头部暂停尚未解除。

电压定义参考：[ROBOTIS XL330手册](https://emanual.robotis.com/docs/en/dxl/x/xl330-m288/#hardware-error-status)。机器人整机官方输入范围6.8–7.6V与电机寄存器报警阈值有差异，不能直接认定用户接错电源或电源损坏；类似报告见[上游问题589](https://github.com/pollen-robotics/reachy_mini/issues/589)。

当前动作扩展状态（2026-10-23）：用户明确保留2°验收标准，头部动作仍暂停，尚未新增转头、转身体和组合动作。最近一次要求 yaw 增加5°，实测约增加0.82°、距离目标约4.18°，后续回位未执行。持续刷新终点及有限反馈修正仍未通过；尚不能断定是配置、机械阻力还是电机状态。原始记录在 `.bridge/head-stream-20261023.json`，部分颈部关节与模型目标相差约2–3°。

已执行 `diagnose_reachy_motors.py`：默认仅检查，不打开电机串口；机器人上发现 `/dev/ttyAMA3` 和配置中的9个电机。`--read` 仅在 daemon 已停止时读取 PID、电流、目标/实际位置及错误状态，没有写寄存器、刷固件或启用电机操作。2项只读调用边界测试通过，实机寄存器读取及后端恢复均已完成。

继续诊断需要临时暂停电机后端，期间拍照和动作不可用。具体为 `POST /api/daemon/stop?goto_sleep=false`，完成只读寄存器检查后 `POST /api/daemon/start?wake_up=false`；临时中断前先向用户说明并确认，不自动唤醒，不停止其他应用。依据：[官方电机诊断文档](https://huggingface.co/docs/reachy_mini/en/troubleshooting/motors_diagnosis)。

Mac 的电脑访问权限只属于附带该 Mac 设备身份的消息，不能自动传到 iPhone。原有 reachy_bridge.py 也没有把 Reachy 注册成 Impo Gadget；手机沙箱不能访问 Mac 文件或机器人局域网地址。

已部署独立的 Reachy Gadget：运行在机器人 `/home/pollen/.local/share/impo-reachy/gadget`，由 pollen 用户的 `impo-reachy-gadget.service` 管理。使用 Impo Linux Device SDK 的原版配对、Noise 传输和令牌更新代码；版本固定在 `f554294432dc0af7c5aadbbfa916e5b212f5503c`，48 个上游文件逐一校验 Git blob SHA。没有执行通用 Linux SDK 的安装脚本。

机器人通过已配对账号的加密连接与 Impo 通信。手机日常控制不需要 Mac 在线，也不需要手机与机器人处于同一个 Wi-Fi；机器人须能联网。配对时手机须在机器人蓝牙范围内。

## 首次配对

打开配对窗口后，在 iPhone Impo 的 Gadgets（小硬件）入口点添加设备。若该版本显示 Developer mode，先启用它；允许 Impo 使用蓝牙。

选择 `ImpoGadgetC7E273`（节点 `homelink-c7e273`），确认这是自己的社区设备。网络选择机器人当前连接的 `JH-AI-303` 或 Use current connection，不需重新配置 Wi-Fi 密码。配对程序不修改 Wi-Fi。窗口为10分钟，结束后恢复原蓝牙名称与 Pairable 状态。Reachy 原有蓝牙服务保持运行。

配对成功后设备显示「瑞奇 Reachy Mini」。把 IMPO_MOBILE_PROMPT.txt 发到手机 Main Chat 或该 Gadget 的专属对话，只验证一次前方拍照。必须确认设备在线、拍照成功、手机展示图片且模型实际看图描述后，才算手机端验收通过。

## 命令范围

| 命令 | 功能 |
|---|---|
| device.health | 只读守护进程、电机和姿态状态、云端通道检查及最近照片元数据，报告头部暂停 |
| camera.capture | 用户请求时拍一张960×540 JPEG；可用 `reuse_last: true` 取回最近已保存照片，不重新拍摄 |
| reachy.antenna | wiggle / wave / alert，有限幅、逐段到位和回位校验 |
| reachy.stop | 取消本桥接拥有的天线动作 |

通用 shell、文件读写、OTA、任意关节控制、唤醒和头部动作均不注册，执行器也会拒绝这些命令。不得用连接迁移绕开头部回位检查。相机只读守护进程现有 IPC，不重启媒体或其他服务，不开启麦克风。图片会经用户绑定的 Impo 账号交给看图模型；没有后台定时拍摄。

手机 Gadget 请求通过手机账号配对授权，不使用 Mac 原生 Allow 弹窗。旧的 Mac 桥接仍须遵守其每条命令确认。不要同时从两个客户端或其他控制程序发起运动；两个桥接当前不共享跨主机的运动锁。

## 管理

Mac 上执行（提示输入本人机器人的 SSH 密码，密码不保存）：

```sh
uv run --python 3.12 --with paramiko python setup_reachy_gadget.py status
uv run --python 3.12 --with paramiko python setup_reachy_gadget.py update
uv run --python 3.12 --with paramiko python setup_reachy_gadget.py pair
uv run --python 3.12 --with paramiko python setup_reachy_gadget.py stop
```

只在未安装时执行 `... setup_reachy_gadget.py deploy`。已安装的服务用 `update`：先校验源码和获取相机/动作互斥锁，再备份源码并仅重启本 Gadget 服务；有相机或动作正在执行时拒绝更新，启动失败则恢复旧源码。配对凭据仅保存在机器人自身 `.gadget-state` 私有目录；不复制到 Mac，不输出令牌。该机器人 pollen 用户已设置 `Linger=yes`，用户服务可以跨 SSH 退出及重启运行。

本地验证：25 项原桥接测试、16 项自定义接入测试、8 项加密通道检查测试、3 项更新及回退测试与171项上游 SDK 测试通过。机器人部署后已执行只读 device.health；相机在 Gadget 格式下实拍并打开960×540图片，JPEG为35,173字节，完整返回47,073字节，SHA256为 `d5e74076f0d22662e428cc1fb31df95ec321433d509f5f656a296e005c3b36ad`。蓝牙 GATT 服务及广播已注册，Reachy 原有广播同时保留。

首次配对已完成，用户也确认手机显示配对成功。机器人日志依次记录 `setup complete`、`Noise session established`、`sent link.register as homelink-c7e273`、`registered with the Impo`，证明设备已绑定并连上云端。

2026-10-22首次版本的手机端验收通过：用户在手机 Main Chat 重新查询 Gadgets，调用瑞奇的 `camera.capture`，并确认手机成功展示照片、描述实际内容。此流程不使用 Mac 的本机命令通道或 Mac 文件目录。验收记录在 Mac 的 `.bridge/mobile-deployment.json`，设备调用日志在 `.bridge/mobile-registration.log`。

参考：[Impo SDK 架构与图片传递](https://github.com/impoai/impo-gadget-sdk/blob/main/ARCHITECTURE.md)、[Linux SDK](https://github.com/impoai/impo-gadget-sdk/tree/main/linux)。

## 连接中断与照片取回（reachy-bridge-3）

设备列表的“在线”不能证明命令或图片当时能够往返。2026-10-23 检查发现：机器人本地 daemon 正常，Gadget 进程仍在运行；昨晚日志出现 WebSocket 心跳超时、TLS 与加密通道重连失败。北京时间2026-10-22 23:26:05收到的一次拍照在约1.36秒后完成，约42秒后连接超时断开。该日志证明相机当时完成过采集，但没有平台收到图片的确认；用户描述的失败没有精确时间，不能确定就是同一次请求。2026-10-23 用户已确认手机 `device.health` 再次成功。

当前第3版要求45秒内收到注册确认；空闲时每45秒经同一个 Noise 加密通道发送只读 `GET /identity`，单次等待30秒，连续3次失败才恢复连接；一次失败保持连接并记录 suspect，成功则清零计数。检查期间收到实际控制消息也清零计数。WebSocket 心跳等待从20秒放宽为60秒，建立连接最多45秒。若检查期间收到实际控制命令，视为通道仍有响应，不因该次检查失败而切断连接；确需重连时，已有命令最多等待25秒完成。重连不重放拍照、动作或唤醒。网络故障期间仍可能无法使用，检查不能保证互联网持续可用。

每次新照片先保存机器人私有目录中的 `.bridge/last-photo.json`，再发送到云端，只保留最近一张。结果包括 `photo_id`、UTC `captured_at`、`sha256`、`reused`。结果丢失时，明确请求 `camera.capture` 参数 `{"reuse_last":true}` 取回同一照片；不存在或校验失败就报错，绝不改为重新拍摄。必须核对拍摄时间，不能把旧照片说成新照片。旧版未保存的历史照片无法追溯恢复。

`device.health` 的 `link` 包含最近注册、通道检查、命令收到及结果写入时间；`last_photo` 只有照片元数据，没有图片字节。`written_to_socket_not_server_acknowledged` 仅表示本地写入通讯连接，不能解释为服务器或手机确认收到。

第2版在北京时间10:16:46通过过一次通道检查，但用户随后实际收到 `gadget_offline`，新版拍照未通过验收。不能以一次检查成功代替持续可用或手机实拍验收。第2版记录在 `.bridge/mobile-reliability-20261023.json`。

故障复核发现 Wi-Fi仍连接（信号79/100）、进程正常，但加密通道检查及 WebSocket 心跳超时，日志中没有新的 `camera.capture`。第2版单次12秒检查触发重连会增加离线窗口，因此改为上述第3版容错策略。配对仍保留 homelink-c7e273，Gadget 命令描述已明确无需 Mac；重启 Mac 或保持 Mac 不休眠不适用于当前直连。3次公开云端 TLS 握手均成功（约0.67、0.74、1.85秒），只证明采样时入口可达，不能排除持续链路或服务端问题。第3版部署后的观察记录在 `.bridge/mobile-v3-observation-20261023.json`；手机端状态和实拍结果应单独记录。

第3版实测：北京时间10:31:54注册成功，至10:35:18观察结束没有重连，10:32:41、10:33:26、10:34:12、10:34:58四次同通道检查成功。10:34:20收到手机 `device.health`，706ms处理完成并写回连接；用户随后已确认手机状态读取成功，命令完成往返。该次状态观察没有发起新拍照；后续实拍验收见下段。

第3版手机端复验通过：用户确认 `device.health` 成功，随后确认新照片在手机成功展示并描述。北京时间10:36:36收到一次 `camera.capture`，1452ms完成；照片时间10:36:37、960×540、32,011字节，photo_id `8fb51c7944db4d428abd3eec194085da`，SHA256 `172be33bc7d3a22cd7bb375fba61fbcf2e8c3b3aa42db4561370b377095454b0`。同一连接从10:31:54保持至该次结果返回。保存的JPEG格式和校验值有效。此结果证明本轮端到端成功，不保证今后互联网不会中断。记录在 `.bridge/mobile-offline-20261023.json` 和 `.bridge/mobile-v3-photo-observation-20261023.json`。

另用 `reuse_last=true` 在机器人本地验证缓存取回成功：photo_id、拍摄时间和图片SHA256与本次原图一致，reused=true，没有重新拍摄。该项验证的是机器人执行端，未额外发送手机端缓存取回命令。记录在 `.bridge/mobile-v3-cached-photo-20261023.json`。
