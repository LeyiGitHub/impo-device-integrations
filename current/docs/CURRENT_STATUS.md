# 当前接续状态

> **阅读前先确认方案状态：** 本文包含旧聆思 / ESP32 桥接方案及历史日志；相关设备最终采用原生 IMPO 直连，旧 Mac/USB/ACK 业务桥接已暂时放弃。以 [接入方式状态](../../docs/CONNECTION_STATUS.md) 为准；本文保留其他设备与历史验收范围。

2026-11-27 12:57 正式 IMPO 控制 Reachy 播放通过：仅一次 speaker.play_effect(dance1)，同一 playback_id 的正式状态及机器人独立只读账本均为 completed、physical_playback_verified=true、1/1，耗时1178ms；确认唯一新增 invoke、未补播、未调整音量，结束standby且无收音/播放/错误。人工听感未确认；完整证据见[Reachy说明](../REACHY_MOBILE.md)及 `.bridge/reachy-impo-play-20261127/`。下方12:53只读验收的“未正式播放”限制现已由本次短音效测试补齐，其他格式、长列表和多机场景仍需分别验证。

2026-11-27 正式 IMPO 只读验收补充：新会话实际发现瑞奇 online=true、bridge16、48命令，扬声器能力标志已更新为 true（camera=true、microphone=false）。正式 speaker.catalogue 和 reachy.sensors(kind=imu) 各一次均成功；不是凭本地清单推断平台可见。原生环回播放验证与正式只读验收分开保留，完整 IMPO 播放及多机流程未在本轮重演。[本次会话](https://impo.ai/app/tasks/47c66cb3-59b3-4652-b802-774dbbbe3677)。

2026-11-27 Reachy 原生能力补齐：机器人桥接已更新为 **reachy-bridge-16 / 48 命令**，新增 12 条音频播放/目录/状态/原任务控制，以及感知、游戏、行为、对话、配套网页和闹钟六类命令。原生唯一 Player 输出，正式 invoke ID 传至环回适配器并持久去重，任务编号限定播放控制；不复用故事模拟 TTS。原 30 命令、配对、身份、SDK、daemon 和设置保留，按 SHA 基线仅更新本次文件，没有覆盖两份与本地不同的共用核心。一次原生环回实机音频下载、暂停6.2秒、继续、物理 completed 及去重通过，七类只读查询和 IMU 实读通过；不是正式 IMPO 聊天派发或人工听感验收。小游戏运动、闹钟真实触发、网页效果及完整多机场景未逐项验收。云端开发清单 48 命令/13 场景，production不改；最终独立回读与证据见[Reachy说明](../REACHY_MOBILE.md)及 `.bridge/reachy-capabilities-20261127/`。尚无通用speaker.say、音乐检索或实时音视频流；人体持续存在检测仍未实现。下方旧状态保留各自时点。

2026-11-26 旧 EchoEar 编译环境清理：按用户要求，已删除 `/Users/wyg/Documents/Codex/2026-10-16/d/work/xiaozhi-9658/` 下的 `esp-idf-5.5.2/` 和 `idf-tools/`，回收约 1.55 GB；保留 `build-python/` Python 3.12.14 虚拟环境及全部已装依赖，串口、烧录、CMake、Ninja 导入和 `pip check` 均通过。8,766 项保留文件校验未变，工程源码和固件备份保留；后续编译 EchoEar 或运行依赖旧 SDK 的脚本时需先恢复 SDK/工具链。重装版本资料和清理证据位于 `.impo-devices/backups/echoear-sdk-retired-20261126/`。

2026-11-26 重复 SDK 清理：已将两份内容及权限完全相同的聆思 0.1.8 SDK 合并，保留实体 `.impo-devices/firmware-sources/wangdaozhang-native/arcs-sdk`，原路径 `.impo-devices/firmware-sources/listenai-sdk-0.1.8-clean` 改为指向该实体的兼容链接。29,650 项源码/资源校验一致；原 SDK 提交 `6197f3a03cd6` 的版本元数据保留，Git 对象与王道长仓库共享存储。聆思 0.1.6 仍独立保留，两版本校验通过；15 项现有固件/构建文件散列未变。本次未重新构建或刷写设备。共享 SDK 的实体所在工程不能独立删除，迁移前须同步调整链接；清理证据见 `.impo-devices/backups/sdk-dedup-20261126/`。

2026-11-26 本机 Home Assistant 退役：用户要求回收磁盘，已备份并校验配置及账号数据，停止并删除 `impo-ha` 虚拟机、专用 Lima 安装缓存及登录自启动项。私有恢复备份位于 `.impo-devices/backups/home-assistant-retired-20261126/`；手机定位/响铃实验服务已停用，删除前尚无 `mobile_app` 手机绑定。下文 Home Assistant 部署成功的记录属于历史状态，详见 [手机模块](PHONE.md)。

11月25日18:41收尾实证：正式新主会话可见5台，瑞奇/小周/小聆/云宝在线；瑞奇真实health通过，bridge15/30命令、registered/running/enabled、守望关闭。小周speaker.status只读通过，idle/on/音量20，未做小周health或物理动作。三个新增场景在产品Dev revision5独立读回一致，但目录instructions=null，聊天侧加载未验；旧瑞奇专属会话仍只见自己，未取得跨设备访问成功。18:37–39连接短暂中断后自动恢复，未重新配对或重启服务。完整四机玩法尚未实测；见[本次验收与限制](../REACHY_MOBILE.md)。

2026-11-25 Reachy开机与基础注册：原节点已自动刷新令牌并恢复Connected，bridge15、30条能力保留。Dev revision5已预览、保存并独立GET全字段核对，共10场景；新增四机寻宝与观察、故事动作小剧场、问答与动作反馈三个指引。未改机器人代码、配对、原生语音或production；未启动物理场景。云宝当前9命令、小周19、小聆20，依实际目录选角色，不假设统一TTS/播放回执/显示能力。详见[Reachy记录](../REACHY_MOBILE.md)。

2026-11-23 云宝（f17c0a1a033ed4ad）对齐王道长：云端配置名与别名已改，独立新分支完成13项下行代码，Gateway受保护自有播放停止与适配器已部署ACK generation112、保留原Impo身份/配对/账本；Python及Linux voice/race/vet验证通过。固件仍2.5.1-、只读KV音量80、Wi-Fi与媒体已连，未刷机或派发新的设备动作。**完整对齐未完成**：当前硬件认证使用云宝产品 canonical dbpi_eb3d8609484448efbf33667cd5c37cb8，旧集成仍指历史客服记录；旧mj001对当前正式记录归属核验403，未推断所有者、未转移绑定。旧context的online=false不能证明盒子云端离线；13项正式清单未发布、实机/听测未通过，LifeLike原轮语音委托和故事读取也尚未启用。已请求当前管理账号、Mac解锁及一次普通问答反馈。详见[云宝能力与接入缺口](YUNBAO_CAPABILITIES.md)。以下保留原时点。

2026-11-23 王道长朗读`<story_get></story_get>`的问题暂未复现，用户反馈已好使。本次只读核对到11:50真实故事读取：当前《一个红皮球》第3版与ACK回执一致，结果已交回原生设备；USB物理身份、原生云连接和空闲状态正常，仍为同一boot/扩展0.3.6。未重启、未改固件、配置或故事。故障当轮原生日志缺失，具体原因与长期复发仍未确定，不能标作永久修复。详见[故事工具核对](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-23 小微已实施ACK云端迁移：独立 `test/impo-xiaowei`，复用现有ALB和节点，原个人配对/故事/三份数据库保留，Mac服务停用、禁自启且冻结配置拒绝启动。公网认证、官方云hello、正式health/story读回、单次短句与真实语音查询已有回执及用户听测。迁移后独立供电新boot与起播已验证；首次停止过期保留失败，随后仅更新CP将计时移至TLS完成后，2秒期限不变。CP独立读回、非CP核验通过，新正式停止取得control_changed及device_session_closed=true；修复后独立供电语音复验待确认。详见[小微云端接入与验收](XIAOWEI_CLOUD.md)。

2026-11-23 10:37王道长→IMPO→瑞奇设备查询复验已通过：ACK1/1及新boot鉴权心跳正常，一次新原生语音查询收到瑞奇在线/已注册/控制开启/bridge15的结果，盒子原生结果补播有PLAYING与终止事件。本轮没有运动、拍照或重测物理控制；该结果听感未单独确认。详见[查询证据](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-23 小微已重新绑定个人 Gadgets：用户明确同意替换配对并在手机移除 Family 旧设备，服务观察到 unpaired、401/撤销并删除旧凭据；新个人配对已生成、原 LaunchAgent 在设备空闲时切换并恢复。桌面个人设备页显示 Connected、0.9.0、正确产品，新节点 `impo-xiaowei-ae66d0e5a0014b858d69fb80d18ab65c`、pairing `23a7efef-a36e-8c00-bb0a-08735ff821ef`。物理芯片仍为 `f17c0a1a5628d2ad`，网络唤醒心跳、注册、订阅正常；固件/服务配置未改，原故事与任务/播放账本保留，旧传输会话归档，Family 旧聊天未迁移。配对前完整私有备份和意图/切换/注册证据位于 `.bridge/xiaowei-return-personal-20261123/`。当前桌面初期未加载 Family 入口、网页直连超时；经已有本地代理可用 API 完成新配对，未更改系统代理或设备网络。详情见[小微归属与网络条件](XIAOWEI_NETWORK.md)。

2026-11-23 王道长原生对话已恢复，用户确认有唤醒音且能正常回答。故障现场为提示音执行器阻塞：唤醒和聆思云会话成功，但提示音未出队，收音一直等待提示音完成；音量50、云state0。保留日志后做一次软重启并恢复可打断模式0，未更新固件/资源/绑定。两轮普通问答有ASR及TTS播放/结束证据，最终native_busy=false，USB采集已关闭。具体底层竞态与长期复发仍未证明；本轮未重测IMPO/Reachy。详见[故障与恢复边界](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-20 小微 0.9.0 已增加认证 HTTPS 待机唤醒，当前配置没有 USB 回退。用户独立供电后 ADB 列表为空、新 boot 心跳持续，Family 两笔正式短句分别取得设备 start 回执及 cloud_tts_started，最后回到空闲；原先客户端挂起请求迟到接受，所以共有两笔独立测试，不能称端到端单次派发验收，未继续补播。喇叭听感待确认。原身份/配对/故事保留；Dev 0.9.0 revision 2、11 命令/4 场景独立 GET 核对，production 未改。CP 独立读回一致、非 CP 不变；469 项测试运行成功（2 跳过）及固件构建、C ASAN/UBSAN 通过。小微仍依赖 Mac 开机和 LAN；瑞奇/王道长既有网络路径不依赖 Mac。详情见[网络唤醒说明](XIAOWEI_NETWORK.md)。下方保留此前时点。

2026-11-19 Reachy结果回传修正：用户报告实际运动，已独立核对11:32同一reachy.search调用、三张缓存原图及运动反馈，三图已拍完，保护在回位阶段中断。平台“未执行/没有照片”的回答错误，旧子进程失败回执丢掉部分结果。bridge15已部署，保留失败时的照片和运动证据、分别报告拍照与回位、明确具体blockers；待机原始VAD不再当作会话占用，真实控制保护保留。Dev revision4、30命令/7场景，production未改；本机79+CLI专项1、Linux77项通过。原生服务/身份/配对保持，本轮未重放或补拍；新语音回执待复验。详见[核对与边界](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-19 王道长默认找人已改为三方向：用户确认0.3.6正常回答，但旧来源场景强制单张。Dev revision7与两份清单已同步，ACK原生来源提示也优先已注册多方向能力；13命令/8场景不变，无需刷固件。明确一张/正前方/不转动保留单张；未知不降级补拍。自然语音已选三方向；当时仅凭错误文字认定未取得三图不可靠，后续11:32三图已独立查实，详见[当前能力](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-19 当前王道长0.3.6已上线：快速受理后后台交付结果，旧结果附原任务描述；端侧CP独立读回、非CP相等，ACK1/1。两条不同的真实语音查询分别生成新任务并返回，未运动/拍照。泛泛重复在线问题仍可能读刚才结果；原看人指令与最终听感待现场复验，不能声称照片或口播已验收。124项基础检查（2跳过）、0.3.6专项35项、ACK41项通过；模式当前0，跨重启保持仍未修复。详见[当前能力](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-19 王道长0.3.5：修复长任务的语音工具占槽。先回传受理状态并释放原工具，ACK在后台等待同一任务结果；新独立指令可继续委托，不凭旧对话断言忙碌。原结果查询返回状态快照；迟到结果缓存保留，新输入可取消迟到播报但不删除结果。排队也计入90秒总时限，并受原请求剩余有效时间限制；未知不重发动作。 目标固件与ACK已更新、独立读回通过，124项本机检查（2跳过）、ACK41项通过；真实连续语音回归待补。详情见[当前能力](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-18 20:05 王道长0.3.4长任务实测：真实Mac扬声器发起一次三方向找手机，ASR一致，单任务83.5秒后IMPO返回三图结果；随后盒子原生TTS取URL，20:04:59 PLAYING、20:05:20自然停止，ACK tts_stopped。旧等待窗口之外的真实回传及播放器路径已通过，人工听感待回，不把IMPO文字或停止状态当作听见/精准回位/独立图像验收。当前只待确认20:05这轮听感，无需重复动作；Mac音量恢复6，运行服务仍退役。详见[当前能力](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-18 王道长0.3.4：0.3.3无声的根因进一步确定为官方语音会话早于工具结果结束。保留长等待及查询合并，新增同语音活动的终态结果原生TTS读回；新输入取消、原生已回复不重复、空闲与30秒过期保护，不重做任务。ACK和CP均已更新，独立读回/非CP相等通过，官方云在线，模式恢复0。119项本机检查（2跳过）、提示专项35项（2跳过）、ACK36项通过。20:00实际Mac扬声器只读语音查瑞奇在线，18.4秒取最终回复，盒子原生TTS已取URL、实际PLAYING约10秒并停止；人工听感待回，长任务实际动作/口播待验。Mac音量已恢复6，Mac运行服务仍退役。用户唤醒词“王道长”。详见[当前能力](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-18 王道长0.3.3补充修正：0.3.2现场仍误说没送出。新日志确定原委托未完时模型并发调用task_result，被单槽实现返回busy错误，随后模型退出；ACK实际18.8秒已返回瑞奇控制权占用，本轮未执行。现增加只读查询加入原任务等待，分别回复原调用和查询调用，不创建新动作，不混入其他task_id。119项本机检查（2跳过）、ACK36项通过；新固件独立读回、非CP相等通过，官方云与ACK均在线，现场口播复验待反馈。模式重启后再次为1，已恢复0，跨重启保持仍待定位。用户已将唤醒词改回“王道长”；详见[当前能力](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-18 王道长0.3.2：用户确认故事可打断，并指认三方向找手机时误说没发出去。该任务ACK约65.7秒已收最终结果，旧接入只等20秒、端侧25秒，存在固件回传拒绝。已改为接入最多95秒、端侧110秒；未知不作未发送判断、不重发动作。CP独立读回及非CP相等通过，ACK新镜像1/1，119项本机检查（2跳过）、ACK36项通过。真实占用拒绝仍如实返回；更新后的长任务口播待现场回测。维护前交互模式又读到1，来源未明，恢复和开机后连接核对见[当前能力](WANGDAOZHANG_CAPABILITIES.md)。下方保留先前时点。

2026-11-18 王道长故事插话排查：实机原厂 `user.int_mode=1`（全双工不可打断），会在原生播报时停止收音。已空闲切换为0（全双工可打断），观察运行时应用完成并独立读回持久配置；未刷写、未重启ACK。真实故事中直接插话和情节回答待用户回测，不能用此前云端pause/resume验收替代。详见[当前能力](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-18 王道长0.3.1补充：无参数原生只读`task_result`已部署，查询同芯片同启动最近任务，不依赖模型记住编号、不重做动作。CP单次实际写入、独立读回、其他分区相等通过；ACK新镜像1/1、无ADB，Mac服务保持禁用。117项本机检查（2跳过）、ACK专项34项通过。首次官方SNTP失败后完整重启已恢复云状态0和鉴权心跳。0.3.0两种故事听感及暂停/继续/3段完成已通过；真实语音拍照后台成功，但首次回应和追问都误报失败，不能称语音闭环通过。0.3.1现场普通聊天及新照片结果回归已请求，待反馈。详见[王道长能力](WANGDAOZHANG_CAPABILITIES.md)。

2026-11-18 18:14 Reachy收尾：新增三角度找人已通过真实IMPO单次查找、三张缓存打开和回位实测，见[完整记录](../REACHY_MOBILE.md)。目录说明同步后曾短暂offline，18:14:06自动重注册，18:14:52加密通道检查通过；最终只读bridge14/30命令、native standby、posture_error=null、无收音/播放/守望。云连接间歇超时保留为风险，指定物品正反例、其他来源语音调用新能力尚未实测。没有重放未知请求或为重连补拍。

2026-11-18 Reachy三角度查找：`reachy-bridge-14`已安装并注册，30条命令/7场景；官方Dev manifest revision3已独立GET全字段核对，production未改。`reachy.search`明确区分身体三方向取景与旧转头环视，IMPO负责实际打开三张缓存后的视觉判断；不识别身份、无全屋不存在保证。新能力包含机械唤醒空闲机器人、原invoke持久去重、失败部分结果和不自动重拍。72项相关测试及108子测试通过，机器人Linux新增9项模拟硬件测试通过。18:07正式IMPO真实三图找人及回位通过：scan_id `1c8c1450d9b140a2bf7819d6374cf2a9`，身体+42.98°/−0.35°/−45.18°，三张原图均已实际打开并看到人，结束standby、不收音、不播放。首轮异常状态拒绝0图及中途health超时均保留，未放宽天线/动作检查；指定物品正反例、长期稳定性仍另验。完整用法及证据见[Reachy操作说明](../REACHY_MOBILE.md)。

2026-11-18 0.3.0能力扩展：王道长盒子保留“小周小周”原生对话，13项命令、8个场景已部署ACK并写入Dev清单revision6，独立GET核对。用户确认普通聊天、云端故事出声和原生读取对应故事；正式暂停、继续及3/3段完成已核对。盒子真实语音拍照任务已生成新图、实际打开并判断画面有人，但首轮语音把pending误报失败；已部署明确等待提示和原task_id查询参数，原任务追问听测待反馈。Reachy来源文字会话现能发现5台并读取王道长真实健康，真实麦克风双向互控尚未全部验收。116项本机检查（114通过、2跳过）、ACK专项33项通过。日常无需Mac/USB，0.3.0独立供电冷启动仍未复验。详见[当前能力与验收边界](WANGDAOZHANG_CAPABILITIES.md)。以下保留此前时点记录。

2026-11-18 17:03维护验收：设备与ACK均已更新0.2.5，CP独立读回一致、其他分区逐字节一致。正式IMPO健康请求`3e44d997-2444-47bb-bd12-471f0592e497`为completed，HTTPS回读芯片匹配、boot=`3903bcf40a2e2c46b4c65ff74b8c6d80`、音量/持久音量100、cloud_state=0；ACK持续收到该启动的0.2.5鉴权心跳。该版改用固件同步秒时钟，修复已确认的time() ABI/单位缺陷，并补充每连接证书日期校验。目标构建、本机104项检查（102通过、2跳过）及ACK Linux专项23项通过。此前0.2.4原生问答卡住在用户手动重启后已恢复，用户在更新前确认“现在几点”正常回答；诊断未复现卡住，不能据此宣称0.2.5解决其根因。已请求断开Mac、独立供电的冷启动与两轮只读语音复验，现场结果待回。云端播报听感仍未确认。Mac/USB运行服务保持退役。详情见[网络维护证据](WANGDAOZHANG_NETWORK.md)。以下验收均保留各自时点。

2026-11-18 ACK网络版验收：王道长盒子已迁到开发ACK `test/impo-wangdaozhang`，0.2.4、HTTPS主动出站、原配对/账本迁移，Dev清单revision5已独立GET核对。Mac原服务已停止、禁用并移出LaunchAgents，无USB回退。正式IMPO健康查询completed，source=listenai_native_https；用户将USB从电脑断开、独立供电后确认“点头正常，聊天正常”。对应ACK任务`wd-9ceb650001be484a938b9d7bca1e744b`为reply_received，原生回传submitted。目标报告轨迹完成、回位偏角12°超6°容差，不称精确回位通过。正式网络短句“网络连接正常。”请求`cdbdedb6-0393-457e-8f03-baf7614d0c72`受理，匹配boot的查询确认completed，用户反馈“没有听到或者没有注意到”，听感未确认。16:20新增长句复验及随后只读状态均在派发前失败，ACK账本具体原因network_device_offline；ACK实例与IMPO注册检查正常，用户随后确认当时断电、现已重新开机，未自动重试或排队补播；重新开机后16:24/16:25两笔新只读健康仍未收到心跳，均未发送播报；用户随后确认“现在几点？”识别文字可见但无回答、卡页且再唤醒无响应，此次重启原生问答失败；ACK持续无盒子鉴权心跳。正请求临时USB只读诊断日志，Mac/USB运行服务仍退役，根因未定。云端TTS及Linux网络/播放/任务专项18项通过；本机92项运行成功（90通过、2跳过）。原生角色/唤醒“小周”/“小周小周”保留用户接受的当前配置。盒子入口和Reachy不依赖Mac；小微自己的接入仍在Mac。当前ACK为单副本、独立节点本地持久卷，不声明跨节点高可用。详情见[网络部署与实测](WANGDAOZHANG_NETWORK.md)。下方USB/Mac依赖文字均为此前阶段记录。

2026-11-18王道长盒子本轮验收完成：IMPO显示名“王道长盒子”、办公室Wi-Fi、5项下行能力及保留官方对话的原生工具扩展已部署，页面Connected/0.2.3、Dev清单revision4。短句播报有固件completed及用户听到完整句子的确认；用户用当前“小周小周”唤醒，确认“在听”正常、追问后正确读出瑞奇在线，并进一步确认语音指令“让瑞奇点一下头”使Reachy实际点头。点头任务`wd-fc39be9191dc471c851ce8d8ba02a7a3`约19.6秒获得IMPO结果，原生回执submitted；用户没听到自行播报，并明确点头不要求额外播报，此项按实际动作验收。目标平台提示动作轨迹完成、回位偏角6.4°略超6°容差，不能称精确回位通过。自动连续结果播报仍有限制；需要状态时可追问原任务结果，未知动作不重放。当前桥接依赖本Mac、USB与办公室LAN；短句停止的实际中断、音量修改和其他目标设备未新增现场验证。小周角色/唤醒词保留用户接受的当前官方配置，原小微未改。86项定向测试运行成功（84通过、2跳过）。细节见[实测记录](USB_LS26_VALIDATION.md)。以下均为此前时点记录。

2026-11-18 15:36现场更新：用户确认0.2.3用“小周小周”唤醒后“在听”正常，查询瑞奇先说“我来处理一下”后静默，追问后正确读出“瑞奇在线”。真实语音→IMPO→原生结果播报已通过，但当前证据包含用户追问，不能称为单次指令自动完成。对应任务`wd-02fbe64413c14a508066056e4b5309ff`在约23.2秒收到IMPO结果。host单次等待现由诊断用2秒提高到最多20秒，仍为原生25秒期限预留4秒；独立IMPO任务90秒、同task_id只读查询和不重放动作保持。正常服务已重启，注册/订阅就绪；86项测试运行成功（2项跳过）。已请求一次现场“让瑞奇点一下头”验收，等待实际动作和自行播报反馈。以下为此前时点记录。

2026-11-18 15:31最新：王道长盒子扩展0.2.3已完成CP-only写入与独立读回，其他分区逐字节一致。已复现并修复工具回执超过实际LetterShell约340字节上限的问题；新分配12288字节，真实SDK解析器回归和实机长pending/780字节中文回执探针通过。原生“不进入在听”另捕获到WebSocket发送失败及会话启动超时；更新重启后，一次软件唤醒已成功启动会话，提示音结束后启用PCM上传，测试交互已停止。不能由这次软件检查推断长期网络稳定或实体语音往返已通过。正常LaunchAgent已恢复，IMPO注册/任务订阅就绪，页面版本0.2.3；正在等用户用当前“小周小周”唤醒查询瑞奇的现场反馈，再做运动验收。IMPO名保留王道长盒子，角色小周已由用户接受，Dev清单revision4，原小微未改。以下为各阶段历史记录。

2026-11-18 现场复验更正：0.2.2原生语音查询在IMPO取得reply_received，但用户仍听到查询失败，端到端结果回传未通过。官方资源检查实际下发“小周小周”，小程序角色也变为“小周”；用户明确接受暂保留小周，优先排查控制链路。IMPO显示名仍为王道长盒子。正在诊断官方云单次工具等待和USB控制台回显，不再将后台回复当作现场成功。下方为各阶段记录。

2026-11-18 最新：新盒子已改名“王道长盒子”，芯片 `f17c0a1a322ed2ad`，办公室网络 `JH-AI-303`。原厂3.0.2已完整独立备份两次，现为官方固定版本3.1.0及保留聆思对话的原生扩展。用户确认“王道长”唤醒、正常回答；IMPO短句请求 `5327a572-7b52-44e3-a403-a65a24f137f4` 已获得固件completed和用户听到完整句子的双重确认。Dev revision3包含健康、音量、短句播放、停止本次播放、播放状态5项能力。首次原生语音查询确实进入IMPO并实际得到瑞奇在线结果，但host在18秒强制结束等待，盒子误报未回应；0.2.2已修复任务等待并新增只读结果工具，85项定向测试通过（2跳过），CP-only写入、独立读回和其他分区相等已核验，正在重启后复验。原小微配置与服务未改。详情见[最新实测](USB_LS26_VALIDATION.md)。下方为此前历史状态。

2026-11-18 新办公室聆思盒子：芯片 `f17c0a1a322ed2ad`，保留原生固件 `3.0.2-5f2bb183`。办公室 Wi-Fi `JH-AI-303` 已配置并自动重连，当前地址仍可达；开机 OTA 等待曾阻塞官方云连接，已仅跳过一次并恢复原更新配置，观察到 `voice_cloud_connected`。用户已通过小聆 AI 绑定，并现场确认正确唤醒词“王道长”、正常唤醒与回答。独立 IMPO Gadget“办公室聆思盒子”已登记、dev清单已核对，真实健康调用曾成功；该 Gadget 的 IMPO 会话能看到5台设备并读取 Reachy 健康，但盒子原生语音到 IMPO 尚未接通。当前 USB 实体可见、ADB 接口不可用，因此本体健康/音量传输暂不可用。官方个人 MCP 文档所述入口在用户设备设置中未找到，当前开发者账号仅有另一产品的 `test1` 应用；没有迁移盒子的 PID/SID 或替换对话。配对辅助已准备，尚未绑定官方 MCP、未激活工具。原小微配置和服务保留。35项定向测试及证据边界见[新盒子记录](USB_LS26_VALIDATION.md)。

2026-11-17 实施更新：共用核心1.2.0、Reachy bridge-13（29命令/6场景）、小微0.8.0（11命令/4场景）已部署并独立读回dev清单。新增Reachy故事起播/暂停/续讲/停止/状态、快速受理与可查询输出终态、小微短句播报活动保护、同会话已知原任务结果留存和只读查询。正式IMPO将已有确认稿原样发布给此前无稿的Reachy，双端摘要一致，小微原稿未改。首次正式play因等待长输出而超时，已明确stop；修正后的本地真机云端链路play 0.132s、pause 0.116s、resume 0.066s、stop 0.061s通过，观察到音频与播放状态转换，最终恢复待机/关闭收音。513测试通过、2跳过、319子测试；Gateway专项/vet和Linux CGO部署通过，全量环境限制另记。IMPO桌面11:13起Can't reach Impo，官方更新后仍未恢复，网页需登录；新版正式invoke、自然语音及听感仍待验。11月16日Reachy源会话gadget_not_found尚无修复证据，今日源诊断未取得回复，不能据此新增确认ACL根因。完整现状/分期与回退见[三方协作](IMPO_REACHY_XIAOWEI_COLLABORATION.md)、[共用桥接](SHARED_BRIDGE.md)。下文为此前各时点历史记录。

2026-11-17 场景方案：已核对本地代码并完善6类联动、6类故事场景及A01—A12验收计划，见[三方协作说明](IMPO_REACHY_XIAOWEI_COLLABORATION.md)。新增明确边界：同稿不等于逐字照读；Reachy尚无对称故事起播/暂停/继续/结束接口；原生语音占用会阻止独立环视/表情，需运动所有权交接；新语音取消旧轮等待，需将任务执行与回应订阅分离；小微短句播报会结束故事会话；跨设备续讲需要旧稿保留、场景锚点及单主讲交接。单端故事可与IMPO会话范围修复并行。已同步小微故事说明和ChatGPT交接文本。本次仅修改设计文档，未更新线上清单/运行时、未操作设备，最近现场证据仍为11月16日。

2026-11-16 20:16：用户确认Reachy与小微均在电脑前，授权助手自行做必要现场测试；唤醒词分别为“悟空悟空”“小聆小聆”。已通过Mac扬声器进行真实麦克风声学测试。小微20:02识别查询并由IMPO成功读取Reachy健康，但新语音在结果回传前取消原任务，未确认该查询的关联播报完成；20:14再测唤醒/连接通过，预期查询未触发委托。Reachy两次合成唤醒未在观察窗口通过；既有语音启动接口开启后采音/上下行正常，但ASR并非预期查询，无新IMPO任务。两端均出现来源未明的新语音，不能把回应当作互控通过。未修改实现/凭据/配对；误用相机专用SSH入口造成的单张拍照另行如实记录，未发送IMPO。19:54已确认的Reachy会话目标范围阻塞仍待IMPO维护方修复。测试证据和逐项边界见[三方协作说明](IMPO_REACHY_XIAOWEI_COLLABORATION.md)。

2026-11-16 19:54：按官方开发文档补齐Reachy正式产品，Gadget已更新bridge-11并在原节点绑定Reachy Mini Collaboration（dev rev1，24命令/5场景），原身份与配对指纹保持。桌面产品、版本及说明已确认；本次相关30项/50子测试通过。产品补齐后Reachy会话复测仍只列自己，向在线小微查询device.health仍报gadget_not_found；19:40小微会话可列出4台且成功读取Reachy健康，问题集中在Reachy会话目标范围。用户确认不持有IMPO服务端，仅提供官方开发文档；该文档未提供修复会话目标范围的接口，仍需平台维护方定位。最新部署与复现见[三方协作说明](IMPO_REACHY_XIAOWEI_COLLABORATION.md)。

2026-11-16 19:36 最新：Reachy bridge-10、小微0.6.0已部署共用核心1.1.0，设备身份独立；Gateway 04cf7ba运行ACK test。Reachy真实语音已调用impo_delegate并两次取得关联IMPO回复，但用户未听到小微具体状态。对照只读诊断：主会话impo_list_gadgets返回4台设备，Reachy设备会话只返回自己；指定当前在线小微的正式device.health返回gadget_not_found。两端原配对fetch_vms的授权VM范围一致，不应重新配对。当前阻塞为IMPO会话的设备目录/目标解析范围不一致，具体服务端过滤或上下文错误仍需服务端源码/日志定位，不能称三方互控已完成。Reachy共24条下行命令、小微11条、故事发布/读取及可信原话委托已部署；原生双通道、本机绑定和两端加密注册正常。详见 [三方协作说明](IMPO_REACHY_XIAOWEI_COLLABORATION.md) 与 [共用桥接核心](SHARED_BRIDGE.md)。下文保留各时点历史，不代表当前部署。

16:44最新轮再次慢：connecting到TTS start7130ms，两次完整TLS共5763ms（约81%），均无缓存提供；与重启后闲置超过10分钟缓存窗口一致。TLS恢复机制已验证，但闲置后唤醒慢仍未解决；runtime-02已开启只读采集，未继续改写固件。详见TLS实验记录。

2026-11-06 小智现为原小微固件TLS优化实验2.5.3-tls1：已在独立源码副本启用目标Kconfig，并为直接mbedTLS的ModemTls实现有界RAM会话缓存；23项真实TLS专项及2项关开关测试通过，原源码副本同样存在的全量旧测失败已记录。仅应用区写入、设备Hash通过，原配置和双唤醒资源保留；原生WSS/hello/欢迎语流程已观察到，首次完整TLS握手3016ms。16:32后续新建连接已实机确认取令牌/WSS均恢复成功，TLS握手分别138/148ms（首次WSS完整握手3016ms）；connecting至hello响应3330ms。不同轮次旧样本8430ms仅作参考，真实首声未计时。随后两次USB丢失/启动计时归零，复位原因未捕获，重启后缓存清空回到完整握手；连续稳定性待验。当前没有重新接入Impo。用户源目录、其他设备未改。详见[TLS实验记录](XIAOZHI_TLS_SESSION.md)。

2026-11-06 小智已按用户要求恢复接入前原固件：原16MiB快照全量写回，写入Hash和独立整片ROM digest校验均通过；已观察到原xiaozhi程序及AFE/采音任务启动。当前不再运行Impo固件，原分区/配置/assets随快照恢复；恢复前Impo0.1.8完整Flash另行备份并ROM校验。原服务联网、屏幕和实际语音回复等待现场确认；不称为所有原功能实测完成。Impo开发代码与云端记录保留，其他设备未改。详见[原固件恢复结果](XIAOZHI_ORIGINAL_RESTORE.md)。下文为历史时点记录。

2026-11-06 用户要求恢复接入Impo之前的小智状态，替代继续修复4G的目标。已确认精确MAC、原16MiB快照SHA、安全状态；正在先备份当前Impo0.1.8完整Flash，随后恢复原xiaozhi2.5.3的完整快照（含原分区、配置和assets）。恢复完成前不称已回退，原Impo连续问答仍记录为未稳定验收。LS26/Reachy/摩突突不变；详见[原固件恢复记录](XIAOZHI_ORIGINAL_RESTORE.md)。

2026-11-05 小智当前运行0.1.8 TLS错误诊断版：app-only写入和Hash校验通过，原绑定、4G注册、独立会话订阅正常，Wi-Fi未关联；连续语音掉线仍未修复，等待两轮新输入复现以取得TLS alert编号。未重放旧请求，未改其他设备。

2026-11-05 15:14 小智4G复测：用户确认首轮实际出声，日志有真实录音输入ACK→回复音频→播放完成；随后新轮次无ACK并超时，接着两次TLS fatal alert掉线。原SDK自动重连及凭据刷新后可恢复注册，但连续问答仍不稳定，**未完成4G语音验收**。不重发未知接受结果的输入；正在补充TLS错误级诊断。详见[4G故障记录](XIAOZHI_CELLULAR.md)。

2026-11-05 小智4G：ML307 SIM注册、原生TCP及ESP严格TLS已实机通过；独立蜂窝固件0.1.7已app-only写入且哈希校验通过，读回原paired=true、Wi-Fi off/无IP、Impo Online，设备独立会话订阅已建立。0.1.6遗漏语音Wi-Fi门槛、0.1.7首刷USB中断及恢复均保留失败样本；当前配置备份08页/条目CRC有效，未回写旧NVS。同一轮明确输入ACK→真实device.health调用→完整文字返回已通过（cellular_ready=true、CSQ24、fw0.1.7）；4G实际语音等待新一轮按键听测，不能称为完整语音通过；Mac关机验收仍未完成。LS26/Reachy/摩突突未改动。详见 [4G适配与恢复记录](XIAOZHI_CELLULAR.md)。

2026-11-05 14:02 小智4G实测：RAM诊断读回ML307、SIM Ready、CEREG1、CSQ21–24、context1已激活有IP；原生AT TCP连通Impo443，ESP侧TLS证书链/域名校验通过（verify_flags0），无凭据HEAD返回404。当前串口PPP进入命令明确ERROR，主路线选择原生AT TCP+原SDK TLS/Noise。未写Flash/NVS或更改APN/SIM；设备返回原0.1.5，4G正式适配在独立 `codex/xiaozhi-cellular` worktree准备，尚未集成/构建/刷写/完成4G语音。见[4G核验与适配](XIAOZHI_CELLULAR.md)。

2026-11-05 13:39 小智真实问答复验失败：YXCJ短暂Online后PTT录到5.10秒语音，request `impo-9a9d77dd-3738a854` 上传阶段本地队列等待5004ms、该块accepted=0，显示LOST CONNECTION TO IMPO；约9.5秒后ws_send_binary失败并断线，结束时RX已空闲111秒。Wi-Fi始终up，未收到云端输入接受确认，整体接受状态不明，未自动重发。本地accepted=0不代表服务器明确拒绝整轮。不能把前述Online视为语音恢复或稳定可用；结合手机同网超时，下一步需另一可达Impo的2.4GHz网络作对照。为避免占用用户换网工具，已结束本轮被动串口采集；未改固件/凭据/绑定/其他设备。

2026-11-05 13:36 小智最新状态：在YXCJ上自行恢复Impo Online，连续三次USB读回connected、paired=true、Online（IP192.168.31.196），未再次换网、刷机或改凭据。此前手机同网超时/设备TLS失败保留为历史证据，不能据此认定当前持续阻断；恢复的具体时点和唯一原因未确认。暂缓换热点，已启动按键问答日志采集，等待用户实际回复听测与稳定性验收。

2026-11-05 小智更换网络：原 ImpoGadget-BA26F4 / 固件0.1.5 经 USB 配置后，已实机连接 YXCJ，获取 IP `192.168.31.196`，连续状态读回 connected、paired=true，原绑定保留，未刷机。Impo 仍为 Connecting；vm_api 出现 HTTP 401 与超时重试，服务在线与语音尚未复验，不归因于 Wi-Fi 密码错误。配置操作仅针对该小智，LS26/Reachy/摩突突未操作。详见 [小智换网记录](XIAOZHI_IMPO_PLAN.md)。

同日恢复调查：一次保留配置的重启后仍自动连接YXCJ，绑定保留；VM fetch的401触发官方刷新流程，随后HTTPS连接超时/EOF，尚未恢复Online。不同网络的Mac访问域名成功，不能替代YXCJ验证；等待用户iPhone仅用YXCJ测试该域名。未重新配对、未改凭据或固件。

同日用户确认iPhone按上述YXCJ同网条件访问Impo域名也一直加载/超时，支持网络访问路径异常；具体DNS/路由/过滤原因未定位。下一步需另一可达Impo的2.4GHz网络作对照，不重置绑定；真实服务在线和语音仍待恢复验证。

2026-11-04 用户补充实测：Reachy专属会话可以拍照。所附截图显示“瑞奇 Reachy Mini”、Connected、Today 8:46的拍照请求/回复及实际办公室照片缩略图。按用户实测与截图，专属会话拍照及图片展示已成功；这不是本助手新增派发，也不包含可独立复核的invoke/photo_id/sha256。11月3日晚的Offline、Main Chat health未知和本机LAN不可达保留为历史观察，不能继续据此把当前阻塞归因于Reachy离线。后续重点为Main Chat/源Gadget跨设备权限与路由、LifeLike任务入口授权及结果关联；尚不能认定其中某一项是唯一根因。不得因此要求重启/重配Reachy。详见[Reachy验收记录](../.impo-devices/worktrees/ls26-lifelike-task/docs/LS26_REACHY_PHOTO_ACCEPTANCE.md)。

2026-11-03 本轮Reachy拍照预检：用户已指定首个目标“瑞奇 Reachy Mini”，暂时无法现场操作。设备页Offline与列表模型回复online=true冲突；保存LAN地址超时、mDNS未解析。唯一device.health等待超过三分钟无结果，点击Stop但取消终态未确认；桌面刷新后空白、官方网页读取超时。**camera.capture为not_dispatched，无新图、无排队或重试。**没有更改Reachy实现/配对/状态或LifeLike部署。正式目标权限及原始图片回传合同仍未核实，完整LifeLike跨设备拍照未验收。详见[Reachy验收计划](../.impo-devices/worktrees/ls26-lifelike-task/docs/LS26_REACHY_PHOTO_ACCEPTANCE.md)。以下保留原时点状态。

2026-11-03 23:31 本轮按“保证原LifeLike可用、新分支开发、必要时回滚”继续收口。Gateway新分支`codex/ls26-lifelike-task-20261103`（`0287692`）、Runtime分支`codex/ls26-impo-task-20261103`（`cc7a187`）、Python独立副本分支`codex/ls26-lifelike-task-20261103`（`bbe90e3`）均已提交且工作树干净。已实现原轮冻结lease/独立任务grant、受保护原Action/READY回执核验、私网双向TLS HTTP host、同原Noise会话及崩溃/超时/去重接线；缺配置只关闭可选工具，保留普通路径。完整Python回归、Go focused/vet、Gateway冻结Linux amd64 CGO及新任务race、真实Go→Python mTLS→SDK Noise仿真通过，独立会审通过。**这些是源码和本地协议验证，新链路真实平台、设备执行及现场效果均未验收。**23:31只读核查线上Gateway g94、API/worker g79仍为原镜像/Pod模板，全容器ready、重启0；本轮没有部署、注册、签发grant或设备命令。真实`target_authorizer`仍不存在并硬性保持None，新入口继续关闭；仍需指定并核实首个已有Impo目标/能力、接正式目标授权、准备私有证书/独立grant挂载及正式注册。回滚须先关准入并撤本次policy/registry、provider拒缓存调用，再恢复原镜像；只渲染CAS补丁，不覆盖整份Deployment或清账本。详见[新分支发布/回滚说明](../.impo-devices/worktrees/ls26-lifelike-task/deploy/LS26_TASK_ROLLOUT.md)和[最终候选证据](../.impo-devices/releases/20261103-lifelike-task-final-233225/READY.json)。以下旧状态按时间保留。

2026-11-03 本轮新方向：**LifeLike 保留主对话，仅跨设备操作调用 Impo 任务工具，再接回原轮回答**。21:10 CAS停g92→原Pod消失→启动g94，Gateway与adapter全量上行开关均关闭，Phase6 cutover/原身份/PVC/三份0600上行账本保留（55条原轮记录），没有续期、重发或新播报。两容器ready、重启0，原node21:10:19已重新注册；下一新轮恢复原LifeLike路径，人工听测尚未重验。原manifest仍health-only，旧say与上行grant已分别20:25/21:10到期，不宣称桌面主动播报已恢复。独立TaskBridge、纯MCP协议handler及默认关闭的Runtime精确LS26工具隔离已完成本地候选；独立会审修复取消晚发竞争、执行时权限降级和真实UnixNano RPC ID兼容问题。运行注册表已用既有服务身份只读访问成功，无需用户重新登录；尚无Impo provider。真正剩余是原轮fence冻结/授权、HTTP host与原READY continuation回执接线，以及目标工具权限和原始结果合同；不能用当前设备快照或平台文本替代。新工具未注册、未部署或启用，不宣称跨设备实机通过。详见[LifeLike主对话与Impo任务工具](LS26_LIFELIKE_IMPO_TOOL.md)。下文全量ASR试验保留为历史证据。

2026-11-03 20:46 首次真实上行听测分项结果：真实ASR→原Gadget Impo ACK→关联回复→同轮TTS→独立设备completed→用户听到对应澄清回复已串联通过；**指定四字指令和其他设备控制尚未通过**。原指令“请只回答四个字：上行成功。”的ASR已偏差为“对我身后像啊加四个字上行成功。”，Impo返回“还是没听清。你是想让我说‘上行成功’这四个字吗？”，用户确认听到了相符的澄清。原run `run_28b7b37d207add5d`、parent/message与TTS delivery `synthesis_2ecc331e54c2a7729e522f1f`确定关联，设备20:42:01.893 completed；20:42:06才因新语音撤销旧owner，ledger cancelled不代表已完成声音失败。独立agent审查同结论。试运行期间实际收到多轮ASR，不将这次记为单次派发验收；已请安静环境仅说一次“请说你好”再报告听感，等待反馈。上行授权仍截至21:10:09，不自动续期。浏览器读取设备权限超时，没有更改平台权限；其他设备工具权限仍未证实。见[实机分项证据](../.impo-devices/evidence/ls26-uplink-real-hearing-partial-20261103-2046.json)。

2026-11-03 20:41 上行试运行已启用：用户确认盒子联网且可听测，正式账号唯一目标online通过后，以原grant身份/token、原scope创建30分钟上行权限（允许chat uplink，禁止独立say和volume setter），**20:40:09–21:10:09 CST**有效。停g90、旧Pod消失后，CAS启动g92；原Gadget20:40:19注册，三份独立上行账本已创建且权限0600。盒子20:40:37自动重连，20:40:59受保护context独立读回online=true、scope/node一致、control epoch1/media2、audio0、idle，原session `sess_1793709637801028035_245`。上行开关已true，来源仍health-only；开始前worker轮数0，没有终端手工文本或预播放。已请用户真实唤醒后只说一次“请只回答四个字：上行成功。”；目前等待实际ASR、Impo关联回复、设备回执和人工听感，不能称实机通过。详见[启用前听测证据](../.impo-devices/evidence/ls26-uplink-active-prehearing-20261103-2041.json)。

2026-11-03 20:35 上行部署准备已完成：用户已确认 30 分钟试运行。独立 MySQL 表已按固定目标执行一次 DDL，并由另一只读连接核验兼容；原 g88 停0、旧 Pod 消失后，新 Gateway/adapter 已启动为 **g90**，两容器 ready、重启0，原身份/配对/PVC保持。原产品 dev revision4 已正式 PUT 并独立读回为 health-only，桌面主动 say 暂停。预部署发现全局 response provider=disabled 会让上行全部拒绝，已补仅原目标启用时的局部 FastDecide 配置副本，专项/原生 CGO 测试与独立会审通过，其他设备配置不变。Gateway digest `8cb8f408230cb01d17fc93d083ce8b83492f7e6249eb4faa4f44d1f6563f95d6`，adapter `9de902d9822f12f7a87e96c24cf01ab578ada227bbbf85cad118a7cb6bfe196c`。正式账号查询原盒子仍离线，启用工具因此在任何写入前返回 `target_not_online_no_activation_no_new_grant`；**上行开关仍 false、未签发新的30分钟 grant、未开始计时、没有新语音/设备动作**。旧播报 grant 已20:25到期；现在需要盒子独立供电联网，准备好后再启用，不重复请求试运行批准。详见[实施记录](LS26_UPLINK_IMPLEMENTATION.md)及[本轮部署证据](../.impo-devices/evidence/ls26-uplink-staged-20261103-2035.json)。下文是历史时点记录。

2026-11-03 晚间 LS26 上行实施：真实 final ASR 准入后的持久 owner/outbox、原 Gadget 同一 Noise 会话 worker、持久回复交接及同轮 TTS 接线已实现，独立 agent 会审通过默认关闭的单设备试运行代码范围。Python/真实隔离 MySQL/ Linux amd64 CGO 的 LS26 定向验证通过，两个候选镜像已推送开发 ACR 并独立核对 digest；线上仍为 g88，未执行新 ASR→Impo 或物理动作。全量 httpapi 有旧小智计时测试失败，在上一发布源码同环境也复现，未修改该设备；详见 [实施记录](LS26_UPLINK_IMPLEMENTATION.md) 和 [候选发布证据](../.impo-devices/releases/20261103-ls26-uplink-p2-d6yamk59/RELEASE_READY.json)。首期上行需暂用来源 health-only 模式，避免工具 say 与语音回复双播；已集中请求用户选择是否进入 30 分钟上行试运行。正式上行 grant、独立表迁移/部署、目标工具权限及现场 ASR/听测仍未完成；旧 say grant 20:25 到期，不假设已续期。

20:04 云端只读检查：受保护 context HTTP200、原 scope/node 匹配，`online=false`、`say_supported=false`，last_seen 为18:18:13 CST；该时间不是精确掉线时刻。上行配置仍关闭，未发设备命令。现场验收前需盒子供电联网。见 [只读证据](../.impo-devices/releases/20261103-ls26-uplink-p2-d6yamk59/live-readonly-before-activation.json)。

2026-11-03 15:22 LS26后续实机收口：用户确认正常说出“欢迎回家”；g88下实际两组新health→say，say分别于15:19:11/37设备completed，TTS/PCM-EOS/started/completed及文本/目标关联通过，两次getter20、无音量设置。15:22独立context显式ENDED/standalone_admissible，opaque proof和会话/六epoch与两条原操作完全相同，ENDED准入匹配通过；15:09 ACTIVE观测保留。root从未Send，旧welcome未重放；不能记为一次派发，也不推断用户点击/听到次数，两请求来源待确认，单次派发要求未验收。协议、模式、用户原答三份0600归档，详见[最新LS26验收](LS26_SPEECH_ACCEPTANCE.md)。独立电源/Mac关机/iPhone/网络setter/完整ASR往返/长期续权仍待验收，grant今晚20:25到期。

2026-11-03 15:13 最新LS26：设备已恢复在线，原node于新g88 Pod注册；scope/播放能力通过、say_supported=true/busy=false。实际仍ACTIVE，未满足ENDED回归。root新03仅准备、未Send，原生Impo被切换到其他设备会话、独立网页输入控制不可用；15:13:34只读账本确认welcome后无新say/ActionID。已集中请用户在原LS26 Impo会话一次health成功后say“欢迎回家”，不重试不改音量，并报告听测；等待其实际发送后仅查新原ID。详见[最新验收与UI阻塞](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 15:00 只读收尾：g88运行binary/两Python源SHA与制品匹配，grant/pairing0600、原node及历史账本保持；目标仍online=false，adapter waiting，新Pod尚未注册Gadget，**当前不可试播**。无新增say/未重发welcome。已集中请求用户确认供电联网，并为结束对话后的新单次播报准备听测；账号/产品无新增操作，试运行grant仍20:25到期。见[运行核验](../.impo-devices/evidence/ls26-g88-runtime-readonly-validation-20261103T065900Z.json)。

2026-11-03 14:56 LS26后续修复已部署：ENDED逻辑对话可在真实授权、闲置和当前连接满足时承接新的独占播报，保持ENDED/ASR不重开；明确quiet/debug仍保护。适配器错误增加白名单原因、invoke及真实not_dispatched。Go最终回归/跨v7合同/race/vet、独立审查、nativeCGO/Opus及两个镜像原字节回读通过。g86停0→确认旧Pod消失→只换两镜像启1至g88；新Pod `device-gateway-58578bf6f5-f7fcb`，两容器ready0重启，原身份/PVC/grant/dev3/SDK保留。Gateway f93b48b6…、adapter ce02c0c0…。部署前目标online=false/最后见于14:42:45，当前等待设备重连；容器ready不代表可播。原welcome未重发，新的标记03现场验收尚未发送。旧“连接成功”完成和听测记录保留，新的ENDED路径仍未实机通过。详见 [LS26最新验收](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 14:33 后续故障：用户真实Impo单次播报“欢迎回家”于14:29被预检拒绝，invoke `74d92bbd-b8e8-47a7-a629-bcaa28d9e885`，unsupported_voice_contract/not_dispatched=true；无side say、ActionID、TTS/播放，未补发。当前只读context证实盒子在线、控制/媒体UP、caps齐全且busy=false，但逻辑会话ENDED导致session_not_active。失败时没有同等snapshot，不能精确回溯当时唯一原因。正在修复结束对话后的新授权external播报与失败信息回传；不得称为稳定可用。上一“连接成功”原Action独立再查仍completed，人工听测通过保留。详见 [最新播报验收与故障](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 最新实机结论：**真实桌面 Impo → 云端 → 首台 LS26 精确播报及人工听测通过。** 标记02先 health 真实读回20，再仅派发一次“连接成功”；say invoke `0816dda7-10ec-4d6c-8d3a-7948fcf92d45`，原 ActionID `impo-action-e0c48eef72b847fe30cf1ca20887d1cd9e91513255211f5b` 独立 GET 为 completed/device_playback_completed，设备于14:16:18.553完成。TTS、PCM/EOS和设备开始/完成均关联匹配；用户确认“听到了完整的‘连接成功’”。此前标记01预检未派发，物理播报没有重试；原账本提交快照未改写。Gateway generation86、原身份和v7沿用；控制不经过USB或Mac适配器，独立供电/拔线/Mac关机/iPhone仍未验收，网络音量setter仍关闭，完整ASR语音往返未接通。试运行grant今晚20:25到期，长期续权未实现；Go冻结工作区尚未合并dev_v2。完整关联与听测证据见 [首台 LS26 精确播报验收](LS26_SPEECH_ACCEPTANCE.md)。以下为各时点历史记录。

2026-11-03 14:15 修复后再次进入真实验收：Gateway generation86已换为冻结镜像 `93102acf…`，停0确认旧Pod退出后启1，原v7/PVC/grant/身份和历史保留。真实只读context在线、busy=false、say_supported=true，新增readiness为canonical0/真实capture0，原node于14:10:35注册通过；运行binary与发布SHA一致。用户再次明确“可以播报”，14:15仅从真实Impo原Gadget提交一次标记02（先health后精确“连接成功”），当前等待原请求结果；没有终端预播放或物理重试。首条01仍保留为未派发失败。最新证据见 [首台 LS26 精确播报验收](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 13:49 首次真实 Impo 验收结果：用户已完成官方 AI 授权；13:45:45 再核原消息未出现在对话、core/side无新增动作后，13:46仅通过原 Retry 续送同一保存body/clientMessageId，未新建消息。真实 health 已完成，设备 MCP 独立读回音量20。唯一 say invoke `06bfa3ae-1cc1-4e44-8b5d-96135d42a4c3` 在适配器预检返回 `unsupported_voice_contract` / `not_dispatched=true`，未创建 say ActionID、TTS/PCM或播放反馈。13:49新鲜只读 context 显示当前会话 online、audio1/media3、五caps均true、busy=false、voice_enabled=true，唯 say_supported=false；正在只读定位会话捕获状态与外部播报准入，未重发、未改epoch或重启盒子。不能称作设备拒绝或现场发声通过。

2026-11-03 13:44 LS26 阻断已定位：官方最新 Web 前端已新增账号级 AI processing consent，桌面已核实的0.1.115尚缺同一授权组件。Chrome 官方 `https://impo.ai/app/` 已真实显示“Allow AI processing?”披露，已请求用户本人审阅并选择 Allow；未替用户授权，Analytics 保持关闭。原 Retry 草稿保留；13:39:52 同一 Pod 的核心/网络账本仍无 say、预检后无新行，没有设备播放证据。恢复授权后先核实原消息/账本，未知不自动重发。详见 [首台 LS26 精确播报验收](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 13:38 LS26 真实 Impo 首次提交受阻：用户已解锁并准备听测。提交前云端核心/网络账本均无 say；在原 Gadget 对话仅点击一次 Send，客户端提示消息未确认及需允许向 AI providers 发送数据，未点击 Retry。13:35:40 再读账本仍无 say，亦无新的 health 登记；这只能证明尚未观察到适配器受理，不推定平台已明确拒绝。已通过官方入口更新客户端0.1.113→0.1.115，原 Retry 草稿仍在，未重发。正在定位正式 AI 数据授权入口；未改变可选 Analytics、未终端播放。实际发声、设备 started/completed 和现场听感均未验收。

2026-11-03 13:06 LS26 播报就绪：冷启动版本已上线 generation84，Gateway `8f3cd828…` / adapter v7 `e9b71514…`，先停0并确认旧身份退出、同一 PVC 未覆盖。真实盒子 audio_epoch0、cold_idle_supported/say_supported=true、busy=false，原 node 重注册通过；没有先做 ASR 或播放。正式产品 PUT 及独立 GET 已确认 dev revision3，仅含 health+say。Mac 锁屏，已请求用户手动解锁并听测，首个真实 Impo 播报仍未派发。试运行 grant 至今晚20:25；最新记录见 [首台 LS26 精确播报验收](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 12:55 LS26 迁移实证：Mac 原 LaunchAgent 已停止/禁自启，原身份、pairing、完整 LS26 历史经离线校验导入专用 PVC；Gateway generation82 与 v6 health-only sidecar 单实例运行，同一 node 已正式注册 Impo。原产品 dev revision2 仅 health。12:54 通过云端正式 MCP getter 独立读回真实音量20，无 USB fallback、无 setter/播放；这次是终端只读预检，不是 Impo invoke。Mac 当前锁屏，桌面 health/首句播报待现场。真实 cold-boot audio_epoch0 的 external-output 准入正在修正，尚无新声音。最新证据见 [首台 LS26 精确播报验收](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 12:29 LS26 播报增量：Gateway 精确 say 与适配器 v6 已实现、模拟验证并发布；Gateway generation80 已上线 ready1，实际 grant 文件权限与 health 核实通过，speech 暂关闭。专用 PVC Bound，操作表一次创建后由另一个只读进程核验 compatible。当前盒子重启后 USB 身份/联网已恢复、真实音量只读为20；没有新设置或播放。Mac 原 Gadget 尚未迁移，真实 Impo 播报、设备播放完成及人工听测均未通过。详见 [首台 LS26 精确播报验收](LS26_SPEECH_ACCEPTANCE.md)。其他设备进度沿用各自独立记录。

## 摩突突源码审查增量（2026-11-03）

用户现已提供私有 `hukeehong/smart-car` 的 `mtt1.1-itoy` 分支，覆盖此前“没有固件源码”的约束；云端源码及运行权限仍未确认。已固定提交 `48a611fe772db047d426b0b333bb4c9cbf49bd9e`，选择下载并核对 61 个文本文件，共 827253 字节，未下载编译产物/完整 SDK。源码私存 `.impo-devices/source-audits/motutu-mtt1.1-itoy-20261103/`。

代码锁定 V2.1、存在 LSChat/raw PCM 及设备信息/音量/音频 URL/播放控制/狗动作 MCP 实现。8080 网页服务的初始化在 V2.1 下跳过，不能当现成 LAN 入口；音量 getter 返回设备 RAM 软件值，播放 ACK 不等于出声，普通 PWM 姿态也不是实测反馈。优先规划复用自建 LSChat 服务的独立 Motutu 适配，仍需实物版本/身份及服务归属核验。完整依据见 [摩突突源码审查与下一步任务](../CHATGPT_MOTUTU_SOURCE_REVIEW_20261103.txt)。本轮仅源码读取和静态审查；未构建、刷机、配对、注册产品或控制实物，motutu 仍 disabled/unconfirmed/commands 空。LS26、Reachy、小智实现及私有状态保留。

## 新增 ESP32 小智（2026-11-03，独立推进）

**17:14恢复更新：revision4下小智自身纯文字请求也HTTP502，故障不局限于录音/ASR。临时恢复revision3内容为revision5后收到输入ACK；精简Reachy规则为revision6（派生指令5288→3766字符），官方预览、1/1下发和独立全字段读回通过，角色、原有3场景、7命令保留。停止会话中卡住的回复后，新设备文字诊断完整返回TEXT_OK；随后“四加五”真实按键输入收到ACK、关联回复与24kHz WAV，松键→首批PCM9.089秒，用户反馈“8秒左右；报错不在了”。本轮应答恢复，未改固件0.1.5、未重配对、未改LS26。配置内容/更新与502高度相关，但服务端具体字段或长度阈值未证实；Reachy照片交付仍未验收。**

**16:54故障：0.1.5设备语音输入连续4次返回HTTP502、空错误正文，普通“三加五”也复现，当前按键问答未恢复。设备Wi-Fi/注册Link仍在线，录音收尾正常，松键后0.776–0.832秒失败，未观察到输入ACK。App同一小智会话仍能生成文字回复；不能据此证明语音识别或音频路径正常。日志code=unavailable是固件占位值，不是服务端根因。尚无证据确定是否与revision4变更相关；本轮未回滚、重刷或重配对，未重投旧输入。服务端语音提交链路日志不可访问，需按request ID进一步定位，见[XIAOZHI_ACCEPTANCE.md](XIAOZHI_ACCEPTANCE.md)。**

**Reachy 协作规则更新：用户明确希望通过小智调用自己已接入的 Reachy。发现小智 dev revision3 的提示词含“仅本设备、禁止向 Reachy 发命令”，将防误串发约束扩得过严；已基于线上完整配置修正并推送 revision4，1/1 下发、独立全字段读回一致。保留角色、原有3个场景和7条命令，仅允许用户明确指定 Reachy 时使用平台实际授权的目标设备能力；不混用身份/会话，不触及 LS26 或摩突突。生产配置未变，本轮未刷写、未拍照或控制 Reachy。平台是否在小智会话提供跨设备工具、照片回传尚待实测；配置下发不算跨设备验收通过。**

**手机入口复测更新：用户在小智Gadget要求故事时仅App文字回复，设备未收到speaker.say，未进入打断验收。已将本产品dev manifest更新为revision3（1/1下发、独立全字段回读）：手机文字要求播报须调用一次speaker.say；按键回复继续固件自动播报且禁止重复调用。温暖/好奇角色保留，固件仍0.1.5，本轮未刷写。已请求显式播放上文并按键插问一次，实际播放与打断结果待反馈。**

**15:55更新：小智人设dev revision2已推送并独立拉回一致；0.1.5已完成目标构建、安全门禁、228通过/1 skipped和专项回归，NVS05读回/ROM校验后app-only写入hash通过，独立status确认0.1.5/paired/Online/70。用户真实按键听到“我叫小智，三加四等于七”，人设及本轮出声通过；用户估计文字约5秒、出声8秒多，设备松键→首批PCM10.533秒，二者独立记录。普通问答仍非实时；故事中打断的速度/稳定性复测待反馈。音色接口未找到受支持参数，本次TTS音色未改；既有噪声、故事断点、Mac关机验收仍待验。**

**15:34计时补测：按键问“二加三”用户约9秒听到“五”、约5秒看到文字（机器首批PCM8.979秒、首次文本约5.479秒）；手机小智独立会话发送短句到出声约14秒，设备收命令到WAV3.452秒。手工计时未校准反应误差；云端分段和声学硬件延迟未独立测出。已生成[链路图、分段分析与脱敏数据](XIAOZHI_LATENCY_ANALYSIS.md)。本轮未刷写，保留启动前置失败及短输入HTTP422。**

后续日志补充：14:33播放中按键后新输入收尾等待14.178秒，松键74.179秒时报NO REPLY FROM IMPO，未见该输入ACK；保留失败且不重投。此前一次打断成功不能代表稳定性通过。另两轮长回复首批音频软件时延22.380/17.976秒；故事停止位置与断点恢复尚未实现。详见验收记录后续样本。

**0.1.4实物反馈更新：用户确认讲故事时按住BOOT后旧故事停下、新问题得到语音回复、无混播；按键半双工打断一次通过。仍反馈回复很慢：runtime11中物理松键到首批解码音频37.343秒，其中16.267秒在录音收尾入发送队列日志之前；随后另一轮软件时延10.588秒。上述均非声学首次可听时延，云端与传输耗时尚未完全拆开。当前0.1.4/paired/Online/70，构建及228通过/1 skipped回归、app-only校验和NVS04备份保留。本轮只更新验收证据，未刷入新版本。自然语音打断/AEC/全双工未验证，噪声未判为解决；Mac关机新问答仍0/5。**


选择 **A：Impo 官方 ESP32 SDK + 精确板级适配**。真实 ROM/启动日志已确认 `xingzhi-cube-1.54tft-ml307`、ESP32-S3 rev0.2、16 MiB Flash / 8 MiB octal PSRAM，原固件 xiaozhi2.5.3。用户确认外壳无标记，厂商铭牌/PCB 修订和音频器件具体料号仍未知。完整 16 MiB 原固件已私有备份并经 ROM digest 校验通过；首次 Impo 写入及各段 hash 校验已通过，未全盘擦除、未写 eFuse，恢复写入未演练。

`firmware/xiaozhi/` 已加入独立板级代码、overlay、固定 SDK 集成 patch、PCM 检查、构建入口/依赖锁、配置门禁和独立 manifest。SDK 固定 `f5542944…`，隔离 clone 分支 `codex/xiaozhi-xingzhi-cube`，原 vendor 未改。正式 API 已创建产品 `4ba7fbe0-0595-42fa-a61e-b60a367e26ab`，dev revision1 推送后正式拉回全部字段/7 命令一致，未发布 production、未复制 LS26 身份/token。

**当前：PCM 主机检查通过；ESP-IDF6.0.1 目标构建及安全门禁通过（2,953,216 bytes，slot 余量约29.6%）；SDK 全主机套件共229项，228通过、1 skipped。新固件0.1.0首次启动正常，UI/16 kHz音频初始化和 BLE 广播成功，本人 iPhone 已从 Gadgets→添加 完成独立配对/自身Wi-Fi，正确 Custom 产品，屏幕实际正常，独立会话可打开；云端 health 通过，speaker.status 为 on/volume80。**

**实物失败：0.1.0 say 音频取得并解码，但用户完全未听到；短录音提交 HTTP403，官方保存队列自动重投也失败。当前0.1.2已构建并仅更新app，关闭本设备保存/自动重投、增加I²S/真实invoke及request日志和分块错误码诊断；完整主机回归228通过/1 skipped。0.1.2新health通过（有真实invoke ID），一次云端音量调用断连后未重发，独立USB读回50；13:36应用户请求单次重播本地3.67秒测试音，用户确认清晰出声，本地播放链路实物通过。重新采集得到3.88秒新录音，request `impo-dfc0bf43-71cb3124` 仍HTTP403/空错误正文，用户确认屏幕报错。按用户要求单次调至70并读回，重播内置英文语音，用户确认比50更响。0.1.3已构建、app-only恢复写入校验通过，独立status确认0.1.3/已配对/Online/70；语音改用已注册主Link后，13:47首次真实按键得到输入ack、关联回复及TTS，用户确认屏幕反馈且能听清，但有明显噪声；闭环有声、音质仍失败。软件首批音频8.651秒，不替代声学首音时延。首次更新因提前开启串口读者中断，失败保留；已增加占用检查，重新核对MAC后恢复成功。原镜像反汇编已额外确认原扬声器配置24kHz及准确引脚；当前双槽16kHz本地出声通过，云端完整语音及尾音/时延仍待验。真实完整按键问答0轮通过，Mac关机新问答0/5。** 只复用官方设备专属会话和云端语音，不增加 Mac 桥接或另一套 ASR/TTS。

本任务未修改 LS26 实现/配置/vendor、身份或凭据，未向 LS26 发送命令、改其产品或停用实例。核验发现其并行工作的代码、配置、文档和运行 link-state 更新，均保留。**LS26 接入继续；摩突突仍仅规划、禁用/未接入。** 详情见 [硬件盘点](XIAOZHI_DEVICE_INVENTORY.md)、[操作与恢复](XIAOZHI_IMPO_PLAN.md)、[验收记录](XIAOZHI_ACCEPTANCE.md)。下方为保留的 LS26 原接续记录。


2026-11-03 10:45 个人绑定增量：Consumer/Platform 新版本已发布，Platform 首次 JAR 权限打包问题已修复并经运行用户真实启动验证。10:31 使用 mj001 正式 SSO 仅提交一次 bind；两侧原 operation 独立查回 completed，Consumer authority 精确主体/scope、active+unique。两个临时首绑开关已关闭（Consumer generation22、Platform generation80，均 ready1）；重启后只读核验仍通过。10:41–10:42 ACK、正式 HTTPS 和 ACR 国内直连复查正常。Gateway v4 镜像已推送但未部署，网络适配器尚未迁移，未发新设备命令。细节与证据见 [LS26_PERSONAL_BINDING.md](LS26_PERSONAL_BINDING.md)，覆盖下文较早历史状态。

2026-11-03 ACK恢复及个人绑定复核后更新，Asia/Shanghai。工作区：`/Users/wyg/Documents/ChatGPT/Impo`。保留22:30前后USB/平台注册证据；本轮不重做USB设置或配对。新增实证见[ACK接续记录](ACK_RETRY_20261103.md)及下述个人绑定修正。

本轮用户另要求整理给ChatGPT的进度，并规划下一步摩突突接入：**聆思LS26接入仍在进行，摩突突仅做方案规划**。用户明确没有摩突突固件/云端代码；型号/代数、配网控制App或小程序询问后均答“未知”。摩突突provider未实现，配置继续disabled/unconfirmed/commands空；没有注册产品、配对或实机控制。完整交接任务见[ChatGPT摩突突规划文本](../CHATGPT_MOTUTU_PLANNING_20261103.txt)。这里汇总既有证据，本轮未新增云端/设备实测。

交接文本已完成并核对本地motutu仍禁用。浏览器自动提交未完成：已有硬件接入对话可通过原生Chrome窗口查看，但输入两次受用户窗口切换中断，独立IAB调用超时；本轮未调用发送，不声称ChatGPT已接收或完成方案。完整文本可直接粘贴到原“分析硬件接入方案”对话，提交状态另存私有evidence。

当前主线：LS26独立供电、自身网络、Mac关机仍可用。ACK访问已恢复，常在线amd64落点已确认；**Impo网络适配器尚未部署或切换**。mj001 正式个人绑定已完成；Consumer/Platform 新版本保留 managed-OTA 及解绑/转移保护。Gateway 跨库 authority 改为调用受保护 Consumer 服务，新镜像尚未部署，不能由绑定成功推定接线已经生效。专用持久卷、短期能力 grant、Gateway 操作表与安全切换仍待完成。实现见 [LS26_NETWORK.md](LS26_NETWORK.md)，切换/回滚见 [LS26_MIGRATION.md](../deploy/LS26_MIGRATION.md)。HA/iPhone不作为本轮前置。

## 最新个人绑定复核（覆盖此前“个人绑定不适用”的概括）

- 正式页面`https://gateway-test.dbpi.cloud/itoy/device-studio`仍存在，当前HTTPS预检200；源码有“绑定新设备”及手动输入device ID，入口未列入主导航。浏览器控制超时后已改用正式登录/API核实同一主体，并完成本轮一次正常绑定。
- Consumer正式绑定和SSO仍在：已有Platform会话经服务端验证后映射同一Consumer user_id；不能用历史demo登录或随意填user_id。Consumer/Gateway为同MySQL地址、不同数据库，不能从Gateway缺表推出Consumer不存在，也不能认为在Consumer绑定后Gateway原SQL就会可用。
- 目标仍在`CONSUMER_OTA_MANAGED_DEVICE_IDS`。此前旧代码直接423的结论已由窄首绑流程覆盖；只有完全无历史、OTA空闲和精确单目标策略成立后才允许首次绑定，名单及解绑/转移保护保留，不直写SQL或清屏障。
- 默认绑定代码没有customer_service/ai_toy产品过滤。本轮窄首绑仅写Consumer binding/guard/op和Platform cloud generation，不修改device master旧绑定字段、tenant/product、固件ownership_epoch/key或资源。独立查询已确认mj001唯一有效绑定；没有confirm_rebind或强制换绑。
- Consumer/Platform 两侧 completed 和 Consumer 实时 authority 均已真实验证；这不能代替Gateway接线、短期grant及设备在线/catalog/getter验证。未签发真实控制grant，未发送设备设置或播放命令。

## 验收边界

| 层级 | 当前结果 |
| --- | --- |
| 模拟验证 | 新网络provider、Gateway假设备合同、迁移、去重/未知/取消及发布包检查通过；实际Linux arm64也运行了源码模拟测试，不能替代现场效果 |
| 真实平台协议验证 | 正式独立Gadget配对/注册、桌面health、一次手工文本往返通过；mj001真实首绑及双端原operation/Consumer authority独立查回通过 |
| 设备设置及独立读回 | 真实桌面Impo首次写80→75，新提供者/新shell独立KV读回75；实机通过（设备KV范围） |
| 网络设备设置及读回 | 未通过；本轮没有向真实设备发网络setter或getter |
| 设备播放事件 | 未通过；网络say/stop及语音接线尚未实现/部署 |
| 现场物理效果 | 尚待用户听测；未验证实际响度、设备ASR/TTS/播放或iPhone定位/发声 |
| Mac关机运行 | 未通过；ACK落点/访问已确认，正式授权、专用存储和唯一实例切换未完成 |

## 可立即独立执行：已完成与证据

- 新 `lifelike_network.py` 已接入runtime：独立grant scope与真实context/catalog时间校验，稳定invoke→request→ActionID与原body SHA持久化，setter只派发一次；独立设备getter读回；超时/HTTP拒绝后查询原ID，区分本次HTTP未派发与原操作可能已执行。`network-result` CLI只查询原操作，不重发、不覆盖核心Journal。单设备网络模板默认disabled/health-only/writes=false。
- Gateway新增窄接口位于隔离工作区 `/Users/wyg/工程/lifelikecloud/.worktrees/ls26-network`，分支`codex/ls26-network`，基线`da182d6e`：可信context、音量设置/读取、原ActionID查询；独立短期grant、当前Registry及Consumer authority核验、MySQL commit-before-dispatch、跨副本稳定ID和Session/epoch/catalog/deadline检查。v4镜像已推送，Gateway尚未部署、未创建真实grant或公开internal/debug；个人绑定已由上节正式流程完成。
- 独立审查复现并修复两处假读回风险：通用MCP旧ActionID结果冒充新设备结果；重复JSON volume键选最后值。现有MCP核心增加原子reservation与完整绑定，新接口要求fresh dispatch；歧义JSON拒绝。原独立复现均已复测通过。审查报告私存 `ls26-network-independent-review-20261102.md`。
- `migration.py` 已实现并模拟验证：仅单LS26，停用声明+原run.lock，SQLite backup API/WAL一致性，严格19列网络side-ledger，原tokens/identity/unknown/去重/取消墓碑保留，导出副本本地取消活跃turn。禁止覆盖目标；不转移账号key、Reachy、HA或其他设备。不把单机锁称跨主机fencing。本轮没有导出真实状态或停用Mac实例。
- Linux固定依赖、单实例systemd、manifest切换和携带最新ledger/tokens的回滚步骤已准备。现有health+setter产品在首次health-only网络注册前须由管理端更新同一产品manifest；开写入再恢复一致能力。本轮未改线上manifest。发布包无凭据/状态/Mac venv，当前包 `.impo-devices/releases/ls26-linux-source-20261102-v2.tar` SHA256 `dccddd4710571e6bdd6c35d0e2b2f7d6a647e0101dd3d9d0f42bade233ac6d0c`，初版已标superseded。SDK48个文件均核对上游git blob，vendor未改。
- Python最终模拟套件147项通过。真实Ubuntu24.04.5/aarch64/Python3.12.3 guest首次51项源码模拟通过，最新网络provider19项增量复测通过（与首次17项网络重叠，不累加）；compileall通过。systemd原单元因目标解释器尚未部署而无法完整验证，仅QA副本替换现有解释器后语法通过。Linux固定依赖/Noise未验证，guest也仍运行在Mac，不是独立部署落点。
- 最新Python provider↔Go真实Routes↔假设备WebSocket的跨语言合同通过，模拟音量80→70，**不是实物**。Gateway专项、race、vet通过；全Go回归11个原有Xiaozhi/Opus用例因本机Opus不可用失败，原基线同环境重现同错，未修无关依赖。真实MySQL集成测试未运行：隔离测试镜像一次拉取超时，未创建DB/容器，不能算持久库实测通过。
- Gateway完整改动补丁 `.impo-devices/releases/gateway-ls26-network-20261102.patch`（5个修改、17个新增）已生成，SHA256 `0f2d7d0c2a4625aeba6fe9bb2bce64d54682f710f6d3e0bf8e60e6adbff3b6fd`；在原基线只读`git apply --check`通过，未应用/合并/部署。原Gateway、固件、Reachy和既有私有状态保留。

### ACK恢复后的历史增量（最新绑定及发布以本页顶部和个人绑定页为准）

- 当前`readyz=ok`，Gateway单副本ready/revision79；正式新接口404未部署。旧runtime-status的online标记伴随22:55旧last_seen，不能证明当前设备在线/catalog或音量。
- 固定只读SQL和当前库metadata已确认目标客服产品/租户，以及Consumer/Studio三表缺失；原绑定查询失败不等于零绑定。真实Platform actor仍需核实，当前verifier继续拒绝，不补绑定绕过。
- Gateway静默context探活已修复、Consumer核验增加active条件；新补丁`gateway-ls26-network-20261103-v2.patch`，SHA256 `49ab339abf2834e1c39e10bce3aaccd9308dd55a827c7eef92f86844ce77ee51`，原目录只读apply-check通过；旧补丁保留为历史。
- 真实隔离MySQL8.4.11/Linux arm64并发reserve/重连unknown不重放/碰撞/独立连接结果查询已通过；覆盖“真实MySQL未运行”的旧状态。仅tmpfs，不证明崩溃/掉电耐久性，无线上DB变更。
- 容器启动检查、固定amd64 Python3.12.14镜像与原固定依赖已实现并成功本地构建；启动检查拒绝缺身份/账本、错schema/scope/owner和链接，不创建新身份。源码包`ls26-linux-source-20261103-v5.tar`，SHA256 `db0f31621b2243961f4578b7a8db494ce1c7c604cb03fbf8af54ba4512b2b413`；包含50个白名单文件、不含凭据/state/Mac venv，vendor未改。v2/v3/v4均保留为历史制品。amd64镜像在1CPU/256Mi隔离环境通过离线QA；50m仿真180秒超时，不能作为可发布预算，不把本地构建当正式Noise或设备验收。
- 已准备保留原Gateway配置的战略侧车patch；00:12末检quota已有空间（CPU26250/28000m、Pod27/29）；按离线QA通过的1CPU/256Mi上限准备，不新增Pod、不改quota。50m超时、250m低限仿真未通过均保留证据；正式性能、独立PVC与发布窗口仍需核实；没有apply/推送镜像/迁移tokens/停旧Mac。
- say/stop/ASR只读审计明确现有admission、持久delivery、唯一owner与回执缺口；仍未实现/启用。完整增量证据索引见ACK接续记录。

以下为继承的USB/平台注册及HA准备记录，不代表网络迁移已经完成：

- 用户重启后USB/ADB恢复。唯一LS26的固件2.5.1-，芯片与USB序列号匹配。真实getter是设备固件 `kv get int user.volume` → `lisa_kv_get_int`，不是命令回显、本机缓存或请求参数。它是设备KV值，不是硬件增益测量。
- 唯一成功音量写请求 `usb-accept-053c43028b104d8aa6cc9d680a859da5`，21:25:54由真实桌面Impo的This computer入口执行；原始ACK `set volume success: 75`，新shell查询 `accept-readback-3204fa46af084eaaa8e6ab5d4f6538f6` 再读75。没有终端预写、自动恢复80或再次设置。更早失败请求明确 `not_dispatched=true`，已归档。
- 新产品 **LS26 USB**：`a6a6c96d-f18d-4ab8-9fd5-6e43ea6cfc43`，dev revision1，最低0.1.0，只有health/音量10–100。已从正式API拉回manifest与本地逐字段比对。账号key及独立tokens由用户批准后私存0600，未使用Reachy凭据。
- 当前线上流程依据官方developer skill `8577fb75388273fe3b954f8933923efce7737912`：账号key→`POST /pairings`→单设备tokens，不再使用旧公开合同的网页安装批准流程。新代码 `account_pairing.py`；官方SDK仍固定 `f554294432dc0af7c5aadbbfa916e5b212f5503c`，vendor未改。
- Gadget ID `4a7adfcc-0a74-8784-9872-1614ad4396b3`。21:57真实桌面health `b20ffc78-ddc6-47eb-b789-f73572f2553b` 读75。随后适配器真实进程重启、身份不变；22:30由LaunchAgent运行的新进程通过真实Impo再次读同芯片/KV75，请求 `f5d25953-d8ef-46dd-a12e-48da9ee5076a`。没有追加setter。
- 手工文本探针 `23ef8edf-dd20-4529-a0bc-2651ba7b5c3e` 已经真实Noise订阅/提交并收到 `IMPO_LS26_TEXT_OK`。输入明确为manual text；没有ASR、TTS或播放。桌面UI的“Spoken aloud”标签不能作为设备播放回执。
- Mac用户任务 `ai.impo.ls26-usb` 已running/registered。初次Documents日志遭System Policy拒绝，已改用 `~/Library/Logs/Impo` 修复，无Full Disk Access更改。手动启动备用入口 `scripts/run-ls26-gadget.sh`；不要同时运行两个适配器。
- 用户没有Linux主机，按其要求在Mac创建独立Lima2.2.1/VZ Linux VM `impo-ha`：Ubuntu24.04 arm64、2CPU/3GiB/16GiB，Engine29.1.3，Core2026.10.4固定arm64子镜像。HA容器healthy，账号首次设置已由用户完成。
- 用户批准Tailscale节点及Serve。私人HTTPS经真实VPN netstack自检HTTP200、TLS校验0，未启用Funnel。当前HA使用正式UI配置并确认唯一可信代理172.18.0.1/32，旧YAML尝试已撤回。HA专用token已批准私存，认证API200。实际域名见私有证据/用户已收到的手机步骤。
- HA登录任务显式设置正确LIMA_HOME及标准日志，实际启动命令对既有VM退出0；`scripts/ha-mac.sh status|start|stop`可维护。没有重置/清理Docker Desktop，原两个BuildKit保持运行。整机重启、休眠/离线恢复未验证。

证据在私有 `.impo-devices/evidence/` 与 `operations.sqlite3`；设置/读回详见USB_LS26_VALIDATION.md，平台文本详见CHAT_TRANSPORT.md，HA详见PHONE.md。源码与文档无真实key/token；没有commit，不reset/clean、不覆盖原untracked文件。Reachy实现和私有状态未改，第二/三台仍禁用。

## 需要一次用户现场操作

ACK访问已恢复，继续准备正式授权、独立远端服务与持久卷；暂不要求拔USB、关Mac或再测音量。就绪后集中操作：独立供电/自身网络；旧Mac实例停用后先测桌面Impo网络health，确认iPhone/另一观察客户端可用后才关Mac；一次音量设置与独立读回、精确“连接成功”播报和听测，以及服务/盒子重启、可用时单设备断网恢复。每一类结果单独记录。

以下历史听测/手机步骤仅保留待办，本轮不作为前置：

- 保持最后读回75，用盒子原有播放功能听测；如无法与原音量比较就记录无法比较，不自动复写制造对照。
- iPhone集中操作步骤已发给用户：同账号Tailscale连接，Companion以已准备的私人HTTPS登录、唯一名称Impo iPhone、位置与通知/关键通知权限，关闭Wi-Fi测试蜂窝；另在iPhone Impo只查USB聆思Gadget状态并保留invoke ID。尚待回复。截至最后检查，HA没有mobile_app通知服务，手机配置继续禁用，尚未定位或提交通知。
- 手机注册后先核对真实tracker和notify属于该唯一iPhone，再固定绑定；通知提交与用户实际听到分别记录，未知不重发。

## 需要账号或服务访问

- Impo开发者、HA账号、HA API与私人VPN服务的准备已完成；无需再让用户创建这些key或重复批准节点。
- 当前有效ACK kubeconfig已恢复，`readyz=ok`且可读test实际Deployment/Pod/节点/配额；此前超时为历史，不再要求重发入口或Impo凭据。
- SLS新证据更新旧0条结论：查询22:50:51–23:05:51，精确设备匹配19条，事件实际22:55:19–22:56:25，来自当前集群test中Gateway/Speech Identity，具有关联租户/产品/Session/epoch及唤醒、ASR、控制消费记录。它证明云端事件发生，不证明此刻在线、账号所有权或实时catalog。完整脱敏证据在`ls26-network-preflight-20261102.json`；未保存语音正文。
- ACK常在线amd64落点、基础Impo出口、mj001正式账号及唯一个人绑定均已核实。仍需短期设备能力grant、Gateway操作表/受保护接线、专用持久卷及唯一实例切换；不得复制跨库绑定表或仅配grant绕过Consumer实时authority。正式catalog/getter待新接口上线后独立验证。
- 语音只保留三个真实接线缺口：最终ASR事件出口、最终输入接纳后的单轮owner切换点、精确TTS/同一播放协调器及真实播放回执。实际源码位置见DEVICE_SERVICE_AUDIT.md。手工文本成功不替代这些缺口。

下一步准备Gateway操作表及受保护authority接线、短期grant与专用存储，再完成部署/真实catalog与getter/安全切换。条件齐全前保持当前LS26实例，不开第二个LS26实例、不导出真实tokens、不更新LS26线上manifest、不重跑已成功USB设置。TTS精确输出admission和同一播放器fence、最终ASR认证出口、单轮owner仍明确未接；不能用Mac扬声器、手工文本或模拟回执声称设备语音通过。
