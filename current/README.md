# Impo 集成工程

> **方案状态更新（2026-12-14）：** 聆思盒子与 ESP32 最终采用原生直连，旧 Mac/USB/ACK 小微、王道长和球球/小蜘蛛桥接已暂时放弃。下文保留历史日志与实现，不代表当前推荐。以 [接入方式状态](../docs/CONNECTION_STATUS.md) 和 [设备索引](../docs/DEVICE_REPOSITORIES_20261214.md) 为入口。

新设备接入从[《IMPO 设备接入指南》](docs/IMPO%20设备接入指南.md)开始，按设备条件选择固件直连、Linux 服务、Android 应用、局域网或云端桥接，并查看实施步骤与实机验收方法。

2026-12-03 新接 EchoEar-2ST 已备份并更新为独立 Impo 0.1.2，命名喵伴，唤醒词“你好喵伴”。触摸配对、YXCJ连接和Online已确认；声学唤醒及一轮语音回复输出有日志，首轮连接校验失败原因仍待查，现场听感及长稳待验。详见 [EchoEar 接入记录](docs/ECHOEAR_IMPO_ACCEPTANCE.md)。

2026-11-25 Reachy基础能力已重新上线核对：保留bridge15的30条真实命令，Dev清单revision5新增三项四机协作指引，共10场景，官方预览及独立完整读回一致，production未改。与小周/小聆/云宝的分工是瑞奇看与动作、盒子说话及显示；新增的是使用指引，完整寻宝/小剧场/答题现场流程仍需联调，没有新增后台互聊或同步演奏。说明及证据见[Reachy使用说明](REACHY_MOBILE.md)。

2026-11-23 小微已迁入现有ACK云端独立服务，原Mac桥退役；当前个人配对、故事与账本保留；后续仅更新CP修复公网控制计时，正式停止回执和会话关闭已通过。正式短句和真实语音查询已有用户听测确认，部署与边界见[小微云端接入](docs/XIAOWEI_CLOUD.md)。下方Mac/LAN依赖为历史阶段。

2026-11-23 小微已通过“手机移除旧 Family 配对＋重新绑定个人”回到个人 Gadgets，桌面显示 Connected / 0.9.0，注册、订阅和网络心跳恢复。物理盒子、网络唤醒、故事与账本保留，Family 旧聊天未迁移；新节点与备份见[小微当前归属](docs/XIAOWEI_NETWORK.md)。

2026-11-20 小微已部署 0.9.0 网络唤醒，Family 正式调用在独立供电、ADB 无设备时取得 HTTPS 唤醒回执和云端 TTS start，随后恢复空闲。原身份/配对保留，开发清单 revision 2 已独立核对；喇叭听感待确认。无须 Mac USB，但服务仍需 Mac 开机和局域网，未迁云。客户端迟到接受与后续测试共生成两笔请求，未继续补播。详见[网络唤醒与设备范围](docs/XIAOWEI_NETWORK.md)。

2026-11-19 已修复瑞奇“实际转动拍照却回报未执行”的部分结果丢失：11:32三图已独立核对，保护在回位阶段中断。Reachy bridge15与Dev revision4保留错误中的照片/运动证据，拍照、识别、回位分开报告；待机环境VAD不再冒充控制占用。原生服务和配对保持，新语音回执待复验，见[当前证据](docs/WANGDAOZHANG_CAPABILITIES.md)。

2026-11-19 王道长来源默认“办公室有没有人”已切换为瑞奇三方向找人；Dev revision7和ACK委托规则同步，明确单张或正前方时仍只拍一张。固件保持0.3.6，无需重刷。此前仅凭错误文字认定零图不可靠，见上方纠正。

2026-11-19 当前王道长0.3.6已部署：设备任务快速受理、后台交付，旧结果带原任务描述。两条不同的真实设备查询分别生成任务并返回；原始看人指令与最终听感仍待现场复验。CP独立读回、非CP相等、ACK1/1通过；124项基础检查（2跳过）、0.3.6专项35项和ACK41项通过。日常仍不依赖Mac/USB，详见[当前能力和验收边界](docs/WANGDAOZHANG_CAPABILITIES.md)。以下为先前时点。

2026-11-19 王道长0.3.5：修复长任务的语音工具占槽。先回传受理状态并释放原工具，ACK在后台等待同一任务结果；新独立指令可继续委托，不凭旧对话断言忙碌。原结果查询返回状态快照；迟到结果缓存保留，新输入可取消迟到播报但不删除结果。排队也计入90秒总时限，并受原请求剩余有效时间限制；未知不重发动作。 目标固件与ACK已更新、独立读回通过，124项本机检查（2跳过）、ACK41项通过；真实连续语音回归待补。详情见[当前能力](docs/WANGDAOZHANG_CAPABILITIES.md)。

王道长当前0.3.4已部署：修复官方语音会话先结束导致结果回传后无声，补充有新输入取消保护的原生TTS结果读回。20:00真实声学只读查询已完成，盒子播放器实际播放约10秒；人工听感和长任务动作/口播待验。详情及先前失败记录见[当前证据](docs/WANGDAOZHANG_CAPABILITIES.md)。

王道长0.3.3补充修正正在验收：0.3.2复测抓到模型在原委托未结束时提前查结果，旧实现报busy并诱发“没送出”误报。只读查询现加入同一任务等待，结果按各自调用ID返回，不重做动作。用户最新唤醒词为“王道长”。[当前证据](docs/WANGDAOZHANG_CAPABILITIES.md)区分代码回归和现场口播。

王道长0.3.2修正长任务回传：三方向找手机实际约66秒返回，旧20秒等待导致提前结束；现接入最多等95秒、端侧110秒，超时只表示结果未确认，不重发动作。ACK与盒子更新、CP独立校验通过，现场长任务口播待复验。故事插话在切到可打断模式后已获用户确认。详见[当前能力](docs/WANGDAOZHANG_CAPABILITIES.md)。

王道长盒子当前0.3.1已部署到ACK，新增无需任务编号的原生“查询上次结果”工具；13项IMPO命令、8个场景保持。故事听感和暂停/继续/完成已验，语音拍照后台成功但0.3.0结果口播有误，新版本现场回归待反馈。详见[当前能力与实测边界](docs/WANGDAOZHANG_CAPABILITIES.md)。

2026-11-18 Reachy找物/找人扩展：`reachy-bridge-14`已部署，30命令/7场景、Dev revision3已独立读回。新增`reachy.search`，默认身体左45°/中/右45°各拍一张并尝试回原朝向；空闲时可机械抬头，不开启语音。18:07正式IMPO三图找人、打开三图及回位实机验收通过；指定物品正/反例另验。IMPO读取并实际打开同一轮三张缓存后识别目标；不做人脸身份识别，不承诺全屋覆盖，忙碌/故障拒绝、未知不重发。用法与验收边界见[Reachy手机使用](REACHY_MOBILE.md)。

2026-11-18 0.3.0能力扩展：王道长盒子保留“小周小周”原生对话，13项命令、8个场景已部署ACK并写入Dev清单revision6，独立GET核对。用户确认普通聊天、云端故事出声和原生读取对应故事；正式暂停、继续及3/3段完成已核对。盒子真实语音拍照任务已生成新图、实际打开并判断画面有人，但首轮语音把pending误报失败；已部署明确等待提示和原task_id查询参数，原任务追问听测待反馈。Reachy来源文字会话现能发现5台并读取王道长真实健康，真实麦克风双向互控尚未全部验收。116项本机检查（114通过、2跳过）、ACK专项33项通过。日常无需Mac/USB，0.3.0独立供电冷启动仍未复验。详见[当前能力与验收边界](docs/WANGDAOZHANG_CAPABILITIES.md)。以下保留此前时点记录。

2026-11-18维护更新：盒子与ACK均已更新0.2.5。CP独立读回一致，其他分区逐字节一致；正式IMPO网络健康查询已完成并匹配新启动ID。0.2.4曾在重新上电后原生问答卡住，用户手动重启后、更新前已确认普通回答恢复；0.2.5修复已确认的联网时钟缺陷，但原生卡住根因尚未证实。独立供电冷启动与云端播报听感待现场复验，见[网络部署与维护证据](docs/WANGDAOZHANG_NETWORK.md)。

2026-11-18：王道长盒子已迁到ACK的0.2.4网络版，保留原生聆思对话，日常运行无需Mac或USB。用户已确认独立供电、USB断开后控制Reachy点头与普通聊天正常；正式网络健康和短句固件完成回执已取得。原Mac服务退役，原配对和账本迁移保留，详见[网络部署与验收](docs/WANGDAOZHANG_NETWORK.md)。

2026-11-17已实施：共用核心1.2.0、Reachy bridge-13（29条命令）、小微0.8.0已部署。补齐Reachy故事起播/暂停/继续/停止、受理与后续输出回执、小微活跃会话保护，以及同会话原任务结果只读查询。正式IMPO双端同稿摘要核对通过；修正后的Reachy本地真机控制链路通过并恢复待机。适配器513测试通过。IMPO客户端当前连接失败，新版正式起播、自然语音及听感尚待复验；Reachy来源跨设备范围仍无修复证据。[三方协作说明](docs/IMPO_REACHY_XIAOWEI_COLLABORATION.md)列明已完成、测试、IMPO缺口和后续P2/P3，[共用桥接核心](docs/SHARED_BRIDGE.md)记录部署与回退。以下历史时点保留。

2026-11-16：Reachy bridge-11与小微0.6.0已部署共用核心1.1.0，新增IMPO任务入口及故事发布/读取。Reachy已正式绑定产品，24项能力/5场景，原身份配对保留。真实语音委托已收到IMPO关联回复，但产品绑定后19:54复测仍只发现自己，对在线小微的查询返回gadget_not_found；主会话和小微会话可列出4台，小微会话查询Reachy健康通过。双向协作仍需IMPO维护方修复Reachy会话目标范围。复现、部署及下一步见[三方协作说明](docs/IMPO_REACHY_XIAOWEI_COLLABORATION.md)和[共用桥接核心](docs/SHARED_BRIDGE.md)。

新增接入代码位于 `impo_devices/`。首台 LS26 已完成原 Gadget 云端迁移：真实桌面 Impo 健康查询与设备音量读回、精确播报“连接成功”及g88修复后“欢迎回家”的独立设备回执和人工听测均已通过，后者取得独立ENDED准入证明匹配。后续实际出现两组不同health→say，来源尚未确认，单次派发要求未验收；不能推广为长期稳定。详见 [播报实机验收](docs/LS26_SPEECH_ACCEPTANCE.md)。USB 音量设置和设备 KV 独立读回是此前单独通过的能力；网络音量设置仍未启用。独立供电、Mac 关机、iPhone Impo 与完整设备语音往返尚未验收；当前播报试运行授权至2026-11-03 20:25 CST。摩突突已取得 `mtt1.1-itoy` 固件分支并完成重点源码审查，尚未实机接入，配置保持禁用；现有 LSChat/PCM 路径、V2.1 板型与验收缺口见 [摩突突源码审查与规划依据](CHATGPT_MOTUTU_SOURCE_REVIEW_20261103.txt)。[此前规划交接](CHATGPT_MOTUTU_PLANNING_20261103.txt)保留为提供源码前的历史材料。最新情况见 [当前状态](docs/CURRENT_STATUS.md)，网络代码与迁移入口见 [LS26 网络接入](docs/LS26_NETWORK.md)。既有操作说明与验收证据分别见 [实施说明](docs/MULTI_DEVICE.md)、[验收记录](docs/ACCEPTANCE.md)。新增设备使用独立身份、配置与状态目录。

## 原有 Impo ↔ Reachy Mini

当前手机/桌面Gadget版本为 **reachy-bridge-16**，运行在机器人上并直连Impo，共48条命令。包含原有限动作、舞蹈、三方向环视/查找、拍照、语音/跟随/音量、手动守望及故事；新增原生音频链接/列表/本地音频/音效和带任务编号的播放控制、感知状态、本地小游戏、行为/对话设置、配套网页显示及持久闹钟。新增能力的注册与实机验收边界见下方说明。守望默认关闭，是画面变化统计，不做人脸或人体识别。用户已明确接受定位误差，动作完成与到位精度分开报告；不再用2°误差阻断Gadget动作。使用方式及最新实机记录见 [REACHY_MOBILE.md](REACHY_MOBILE.md)。下文Mac本地CLI是早期路径，其旧2°暂停不用于新版Gadget。

通过 Impo Desktop 的电脑命令工具调用本地桥接程序，再由桥接程序调用 Reachy Mini 官方 HTTP API。Mac 端日常运行使用系统 Python 3、SSH 和 sips，不需要模型密钥、额外 Python 包或常驻服务。

已接通 Mac 桥接的动作和单次摄像头拍照。手机 Gadget 也已配对并完成手机端拍照、展示和描述的端到端验收，日常使用无需 Mac 在线；详见 [REACHY_MOBILE.md](REACHY_MOBILE.md)。图片理解由 Impo 看图模型完成，IMPO 原生音频链路和通用主动播报尚未接入；机器人已有独立 LifeLike 语音链路，当前状态见最新共用桥接说明。2026-10-23 已在机器人上更新 reachy-bridge-3，增加加密通道检查、断线恢复和最近一张照片的保存/取回；第3版已通过手机状态读取及新照片展示、描述复验。

## 连接机器人

- **Wireless**：机器人开机，与 Mac 位于可互访的局域网，确认其 IP；Reachy Mini Control 中能正常连接。
- **Lite**：接电源和 USB，在 Reachy Mini Control 中启动本机机器人服务。
- 动作测试前，在 Reachy Mini Control 中唤醒机器人，停止正在运行的机器人应用或远程控制会话。

在终端检查默认地址（只读）：

```sh
cd /Users/wyg/Documents/ChatGPT/Impo
/usr/bin/python3 reachy_bridge.py discover
```

保存已经验证可用的设备地址（将 IP 换成机器人真实地址）：

```sh
/usr/bin/python3 reachy_bridge.py --url http://192.168.1.25:8000 configure
```

Lite 使用 `http://127.0.0.1:8000`。`configure` 仅在机器人状态和相关接口读取成功后保存地址到 `reachy.local.json`。

如果 Wireless 不知道连在哪个 Wi-Fi，可用可选蓝牙诊断读取网络信息。把机器人开机放在 Mac 附近，运行：

```sh
uv run --python 3.12 --with bleak python reachy_ble_status.py
```

此诊断单独使用 `bleak`，不影响主桥接程序的零依赖运行方式。仅找到唯一的 Reachy 设备后才提示输入序列号最后 5 位作为 PIN（保留前导零），PIN 不保存。程序通过官方 BLE 接口认证并读取网络状态，不修改 Wi-Fi 配置。未发现设备时检查电源、距离、蓝牙权限，以及 Reachy Mini Control 的 Bluetooth Console 是否能找到设备。

## Impo 设置

1. 打开 Impo → Settings → This computer（界面名称可能是 Computer access）。
2. 将 `/Users/wyg/Documents/ChatGPT/Impo` 加入允许访问的文件夹。
3. 启用文件读取和命令执行，并恢复电脑访问。
4. 点击左侧 **Main Chat**，将同目录 `IMPO_SETUP_PROMPT.txt` 的内容粘贴到 Main Chat。当前版本的独立 Conversations 不携带本机 `deviceId`，没有电脑工具，不能用于这条桥接路径。
5. 在 macOS **系统设置 → 隐私与安全 → 本地网络** 中允许 **Impo** 访问局域网。这项系统权限与 Impo 内的文件、命令和屏幕权限分开控制。

这是 Impo 自身的权限入口，需要在应用中完成。桥接程序不会修改 Impo 的权限配置；执行命令仍保留 Impo 原有的本机确认弹窗。此方案不需要键盘鼠标控制或屏幕共享权限。

如果同一条 `status` 命令从终端运行成功、从 Impo 运行却返回 `No route to host`，优先核对 Impo 的 macOS 本地网络权限。这个错误本身不能证明机器人关机或 Wi-Fi 不同；先允许访问，再由 Main Chat 重跑只读 `status`，成功后继续动作测试。

## 可用指令

在上述目录执行：

```sh
/usr/bin/python3 reachy_bridge.py status  # 只读设备状态
/usr/bin/python3 reachy_bridge.py last-result  # 读取本地最近一次动作记录，不连接机器人
/usr/bin/python3 reachy_bridge.py wake    # 明确要求时执行官方唤醒动作
/usr/bin/python3 reachy_bridge.py wiggle  # 天线摆动约 30° 后返回
/usr/bin/python3 reachy_bridge.py wave    # 左右天线轮流抬起约 35°，打招呼后返回
/usr/bin/python3 reachy_bridge.py alert   # 双天线抬起约 35°，警觉后返回
/usr/bin/python3 reachy_bridge.py photo   # 单次拍照，不控制电机
/usr/bin/python3 reachy_bridge.py stop    # 取消此桥接程序拥有的动作
```

头部新动作代码也已加入，但扩大动作的实机到位检查未通过。经用户明确授权执行官方唤醒后，12° 点头仍在回程留下约 4–5° 偏差，超过 2° 校验限值。因此当前设备的头部指令已暂停，调用会在发送运动请求前报错；天线和拍照仍可使用。诊断保存在 `.bridge/head_validation.json`，待检查连杆、线缆和关节到位情况并完成实机复验后再解除。下列为待验证的计划动作：

```sh
/usr/bin/python3 reachy_bridge.py nod      # 俯仰约 12° 后返回
/usr/bin/python3 reachy_bridge.py shake    # 左右摇头约 18° 后返回
/usr/bin/python3 reachy_bridge.py tilt     # 左右歪头约 12° 后返回
/usr/bin/python3 reachy_bridge.py curious  # 歪头、略抬头、单天线配合
/usr/bin/python3 reachy_bridge.py happy    # 头部和天线组合摆动
/usr/bin/python3 reachy_bridge.py wiggle --degrees 40
```

`nod`、`shake`、`tilt` 的 `--degrees` 接受 4–25 度，`wiggle` 接受 4–45 度；还会根据起始姿态检查绝对角度限制。计划幅度不等于实际完成幅度；必须以每段的位置回读为准。

动作保留原位置，检查电机状态、已有应用和运动任务，并在每一段结束后读取位置验证。天线轨迹仅发送 `target_antennas`，避免 daemon 1.10 的 `goto` 同时重发头部姿态。桥接程序不自动唤醒、不直接切换电机模式、不停止其他应用、不重试结果不明的动作。

`wake` 是单独的明确指令，调用官方唤醒轨迹，使机器人离开休眠姿态；点头和摆天线不会隐式执行它。

每条 Impo 命令都有独立的本机 Allow 确认；允许 status 不代表允许下一条 nod。等待后续确认期间，调用可能到期并报告 Execution stopped。保持 Impo 窗口在前台，逐条处理命令确认；结果不明时先检查，不能自动重试。

动作记录功能安装后，桥接程序会在发送动作前保存带时间和 run_id 的 `.bridge/last_result.json`，随后记录提交、位置验证和完成状态。`last-result` 只读取这份记录；必须核对时间，不能把以前一次的成功当作本次成功。2026-10-22 18:44 的中断发生在安装此记录功能之前，无法通过新记录追溯确认。

`stop` 只请求取消此桥接程序提交的动作，不是硬件急停；直接使用 SDK 的其他控制程序可能绕过守护服务的应用锁，测试期间请避免同时控制机器人。发生通信中断时，机器人可能已经执行命令，先查看状态和实机再决定下一步。

## 拍照并理解画面

当前 Wireless 已安装相机专用 SSH 公钥：该密钥只能执行单帧采集脚本，禁止交互 shell、端口转发和 PTY。脚本订阅守护进程现有的 `/tmp/reachymini_camera_socket`，不重启服务、不释放其他程序的媒体、不碰电机和麦克风。

`photo` 保存原始 1280×720 JPEG 到 `.bridge/photos/<photo_id>/photo.jpg`，返回其路径、校验值、清单，以及适合 Impo 命令输出限制的小预览。大图的 base64 按 9000 字符分片，分片文件名写入 `manifest.json`。原图保持不变。照片仅在明确请求拍照时采集，保留在这个 Mac 目录。

在 Main Chat 粘贴 `IMPO_UPGRADE_PROMPT.txt`。Impo 应在 Mac 执行一次 `photo`，然后在自己的沙箱解码、核对 SHA256，并用看图工具实际打开图片再描述。沙箱只负责处理图片；机器人命令仍在 Mac 执行。需要识别小字时读取清单和原图分片，不必再拍照。若当前模型没有看图工具，必须明确说明并让用户上传原图，不能编造画面。

重新安装相机接入时运行 `uv run --python 3.12 --with paramiko python setup_reachy_camera.py`，输入本人机器人的 SSH 密码；运行时不保存或使用此密码。初次安装须先核对 SSH 主机指纹并保存专用 `camera_known_hosts`。更改机器人 IP 后须重新核对地址及主机密钥。

## 验证

```sh
/usr/bin/python3 -m unittest -v test_reachy_bridge.py
```

测试使用本机假守护服务，验证真实 HTTP 请求、只读边界、占用检测、动作回位检查、天线控制不发送头部目标、停止与结果不明时不重试，以及原图无损分片和预览输出大小。通过测试不代表已完成实机或 Impo 会话验收。

本次已通过 25 项本地测试，包括头部暂停时不发送运动请求。

2026-10-22 原版端到端验收：Impo Desktop Main Chat → 原生命令确认 → 本地桥接 → Wireless 机器人（daemon 1.10.0）。小幅点头和天线摆动均退出码 0，`ok=true`、`verified=true`、`returned_to_original_pose=true`，归档在 `.bridge/acceptance.json`。这不代表后续扩大头部动作已验收。

本次升级实机验收：30° 天线摆动、35° 天线打招呼和警觉均通过逐段到位及回位检查，归档在 `.bridge/antenna-upgrade-verification.json`；天线摆动前后头部变化约 0.01°。相机在 Mac 已采集并实际打开原图；Impo 在北京时间 19:22:55 也成功执行 `photo`，退出码 0，原图 SHA256 为 `dc2184f0e6f4d476f0d5b240387e30090432bb9f52ff2d7af95704a8c74a886b`。用户确认 Impo 已展示并描述实际画面，相机链路端到端验收通过。

已确认的使用条件：Mac 与机器人局域网可互访，Impo 的 macOS 本地网络权限开启，Impo 电脑访问已恢复且工作目录、文件读取和命令执行已授权。请从 Main Chat 发起；当前版本独立 Conversations 不携带本机 `deviceId`。每条命令分别处理本机 Allow 确认。当前设备地址保存在本机 `reachy.local.json`，不提交到 Git。使用时保持 Mac 和 Impo 在线。

双击 `启动 Impo 接入.command` 可以将接入指令复制到剪贴板并打开 Impo，然后点击左侧 **Main Chat**，在 Main Chat 中粘贴发送。此操作不修改 Impo 权限。

参考：[Reachy Mini 官方接口源码](https://github.com/pollen-robotics/reachy_mini/tree/main/src/reachy_mini/daemon/app/routers)、[Impo Desktop 工具协议](https://github.com/impoai/impo/blob/main/contracts/desktop.ts)。
