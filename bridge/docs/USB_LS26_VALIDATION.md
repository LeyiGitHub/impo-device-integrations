# 已连接 LS26 的 USB 实机检查

2026-11-18 0.2.5维护写入：用户临时接回Mac并手动重新开机后，日志通道恢复；0.2.4的内存/线程未见异常，原生云已连接，用户问“现在几点”确认正常回答。随后仅写CP分区`0x600000`，0.2.5镜像3,316,900字节、SHA256 `bbd555f22fe0d296327be6333672911366221e0f03a57960c863cd0aaecb13e4`，一次写入成功、独立读回一致，CP分区以外逐字节一致。新启动收到原生云连接和ACK 0.2.5鉴权心跳，正式网络健康查询completed。USB仅用于此次维护，Mac运行服务未恢复。0.2.5独立供电冷启动、语音查询和云端听感待回，原生卡住根因未证实。见[最新网络记录](WANGDAOZHANG_NETWORK.md)。

2026-11-18后续改为ACK网络运行：0.2.4已通过CP独立读回、其他分区逐字节一致，用户现场确认USB断开、独立供电后“点头正常，聊天正常”。正式IMPO健康回执为listenai_native_https/https_outbound，云端Linux桥接保持原配对及账本，Mac旧服务已退役。最终CP首传中断、实读不匹配，恢复模式依据该实证修复一次后校验通过；两次写入与失败均保留私有记录。网络点头实际动作通过，目标平台报告12°回位误差超6°容差，不称精确回位通过。网络短句已获固件completed，人工听感另计。最新部署、依赖和测试边界见[ACK网络记录](WANGDAOZHANG_NETWORK.md)。下方USB方案与未完成描述均为历史时点。

2026-11-18最终现场验收：用户用“小周小周”唤醒说“让瑞奇点一下头”，明确确认瑞奇实际点头。任务`wd-fc39be9191dc471c851ce8d8ba02a7a3`创建于15:36:37.265，15:36:56.899取得IMPO结果（约19.6秒），对应原生call_id `5386d1a7-69dd-4e66-b134-ccb7199d258f`，15:36:57.445固件接受回传；这些回执与人工观察分开记录。平台回复称低头再抬起、轨迹约4秒完成，但回位偏角约6.4°，略超6°容差，因此实际点头通过，精确回位未通过。盒子没有自行播报；用户明确点头指令不要求额外播报，以实际动作完成为该项标准，不再重复动作。结合此前完整短句听感、正常收音、追问后正确播报在线状态，双向集成的本轮目标已验收。自动连续结果播报仍有限制，停止本次播放的实际中断、音量修改及其他目标设备未新增现场验证。当前Dev清单revision4，5项能力；IMPOConnected/0.2.3截图存于`outputs/wangdaozhang-20261118/impo-native-023.png`。运行依赖本Mac、USB和办公室LAN，86项测试运行成功（84通过、2跳过）。下方待验文字均为此前时点记录。

2026-11-18 15:36用户现场确认：0.2.3实体唤醒进入“在听”，查询瑞奇先说“我来处理一下”后静默；用户追问后盒子正确读出“瑞奇在线”。任务`wd-02fbe64413c14a508066056e4b5309ff`提交到IMPO回覆约23.2秒，同一task_id经只读结果工具回传，未重派查询。此项确认了原生语音→IMPO→盒子实际播报，但包含追问，首次指令自动完成仍待验。host已将诊断用2秒等待提高到最多20秒，按固件剩余25秒期限预留4秒，IMPO独立任务90秒不变；服务已恢复在线，86项测试运行成功（2项跳过）。已请用户仅说一次“让瑞奇点一下头”，本次实际运动和自行播报尚待反馈。

0.2.3部署结果更新（15:31）：CP镜像3,310,812字节，SHA256 `e8484708512c0b0420b048792bef354e76d2d938e9f013b5f4279329d63fcef9`，独立读回相同；其他分区逐字节一致。实机完整解析长pending回执和780字节中文回执探针，均明确返回call_not_current且未执行实际工具，耗时0.26/0.93秒。原生软件唤醒成功收到会话启动事件，提示音完成后出现voice pcm send enable及upload audio resumed，无本次会话启动/发送失败；12秒测试交互已停止。正常IMPO桥接已恢复，实体唤醒、源语音结果回传与Reachy运动仍等用户现场复验。86项定向测试通过，2项跳过；其中包含真实SDK LetterShell输入解析回归。下方编译中、未写入等为此前时点记录。

2026-11-18追加诊断：用户反馈唤醒提示后不进入收音。暂停新盒子桥接轮询后，真实读取云状态0、语音意图栈empty、无pending扩展调用；一次软件唤醒先出现原生WebSocket发送失败，再出现`session_voice_start_ex`三秒等待超时，已停止该测试交互。不能据云状态0判断会话可用。另以不存在的工具调用ID做无副作用回传探针：174字节线包立即得到call_not_current，446字节真实pending格式线包却被控制台拒绝，日志为Command is too long。实际SDK LetterShell将2048字节分配除以6（5条历史），单命令有效上限340字节。0.2.3将ADB shell分配改为12288字节，完整协议载荷上限1900；使用真实SDK解析器的回归测试确认旧值失败、新值成功。全量编译中，尚未写入或验证0.2.3实机。

## 2026-11-18 王道长盒子最新实测

目标芯片 `f17c0a1a322ed2ad`，IMPO显示名已改为“王道长盒子”。办公室网络 `JH-AI-303`，设备地址 `172.16.9.206`，Mac媒体地址 `172.16.10.70:8771`。原小微配置、服务和配对未改。独立服务 `ai.impo.ls26-office` 使用单个持久USB shell；运行依赖本Mac、USB和办公室局域网。

- 出厂3.0.2完整16MiB闪存已独立读两次，摘要相同，私有备份含凭据，禁止公开。采用固定官方 `mini-v3.1.0-r2` AP与扩展CP升级，非目标分区一致；首次3.1启动后官方OTA自行更新“王道长”唤醒词资源。用户最终更正为原生唤醒与回答正常，第一次静默后后续正常。
- Dev revision3已读回5项命令：`device.health`、`speaker.set_volume`、`speaker.say`、`speaker.stop`、`speaker.playback_status`。正式IMPO健康回读芯片匹配、固件 `3.1.0-76ce8f9b`、持久音量100；没有修改音量，未发布production。
- 首次播放仅受理，后续固件failed。修正标准WAV头、HTTP Range尾界兼容和USB持久传输后，用户授权再播一次。新请求 `5327a572-7b52-44e3-a403-a65a24f137f4` 实际由盒子下载媒体，14:31:03固件completed；用户确认听到完整“你好，我是王道长盒子”。成功重试不能改写首次失败。短句最多80字符，使用Mac Tingting音色；原生王道长角色仍走原服务。停止仅作用于本扩展拥有的播放，实际中断尚待验收；无故事、暂停、续播或任意URL接口。
- 原生语音“查询瑞奇机器人的在线状态”创建任务 `wd-93edac5f60be443f9a5d1170c4fa7090`，IMPO ACK成功，设备会话实际返回“瑞奇在线”；但host旧期限在18秒强制结束等待，盒子回复查询未成功。该失败不能证明Reachy离线。0.2.2新增 `impo_task_result`，短工具等待与90秒IMPO任务分离，pending使用同一任务ID继续查询。85项定向测试通过（2跳过），CP-only写入独立读回及其他分区相等已核验；结果回传和语音触发运动仍待重启后复验。
- 小微使用既有专用WSS relay；本盒子原厂固件没有该接口，用户小程序也未找到文档所述个人MCP入口。当前采用官方固件端侧MCP扩展加USB companion，复用共享IMPO任务核心，保留原ListenAI对话、PID/SID、角色和绑定。工具参数是聆思模型需求描述，不冒充逐字ASR。

下方11月18日早期断连/未实现描述及11月2日另一只盒子均为历史观察。

## 2026-11-18 新接入的办公室盒子

本节是另一台新设备，不覆盖下方旧盒子的身份、配对、云端配置或验收记录。

- 实机芯片 `f17c0a1a322ed2ad`；固件 `3.0.2-5f2bb183`；USB/ADB 报告的出厂序列号为 `FFBBCCDDEE001124`，与芯片 ID 不同。`LS26USBProvider` 新增显式 `adb_serial` 作为传输定位，原 `usb_serial` 仍绑定芯片，每次操作先从实际 shell 核对芯片；重复传输序列号拒绝执行。安静控制台连接后发送空行以取得提示符，修复初始无提示符时的只读超时。
- 已用本机管理的办公室网络配置连接 `JH-AI-303`。设备实际记录 `EVENT_WIFI_GOT_IP` 和 DHCP 地址 `172.16.9.206/22`、网关 `172.16.8.1`，新 shell 的保存网络列表包含该 SSID，Mac 的 ICMP 探测收到应答。旧固件 `wifi connect` 曾立即返回 `-116`，后续 DHCP 证据才是联网成功依据，不单凭该返回值判断最终结果。没有清空原保存网络。
- 独立 IMPO 产品为 `Office LS26 Native Bridge`，ID `9a4c4f37-d8bb-4398-b585-4ba37f799d69`；独立节点 `impo-device-607e05a2a3b94434930c754bc12e57e2`，显示名“办公室聆思盒子”。开发清单 revision 1 已 preview、写入并独立 GET 核对，未发布 production。可审查清单见 [ls26-office.manifest.json](../config/ls26-office.manifest.json)。
- 当前仅开放 `device.health` 和 `speaker.set_volume`（10–100）。IMPO 实际调用健康查询 `120fb905-91f2-41c2-9e81-64c060d91bc2`，本地持久账本保存 completed、匹配芯片、固件和实际 KV 音量100。没有执行音量设置；该结果不证明实际发声或原生云对话正常。
- 在新盒子自己的 IMPO 设备会话中，实际目录返回5台设备；应用回复显示随后调用 Reachy 的正式 `device.health` 成功。这验证了该会话的跨设备目录与只读目标路径；没有验证新盒子语音输入、目标物理动作或语音播报。Reachy 目标原始工具回执未在本轮独立导出。
- 登录启动项为 `~/Library/LaunchAgents/ai.impo.ls26-office.plist`；独立配置、配对和状态在 `.impo-devices/ls26-office/`，日志在 `~/Library/Logs/Impo/ls26-office*.log`。依赖本 Mac 在线及 USB 连接。原小微服务仍注册、任务订阅就绪，没有重启或改配对。

**官方云连接事件已观察到，语音委托尚未完成。** 用户最新更正：唤醒词是“王道长”，已通过小聆 AI 小程序绑定此盒子；此前“小聆小聆”描述作废。服务来源仍为用户判断“应该是聆思官方服务”，实际连接日志及官方 HTTPS 认证另有独立证据。新固件实际没有 `xiaowei` shell 命令，小微的 token/WSS KV 均不存在；不能直接套用小微 WSS relay。联网后的 `CONNECT_FAILED` 已进一步定位为开机 OTA 门禁：普通软重启后，官方服务发现 `3.0.2 -> 3.1.0` 升级包，`ota_manager` 等待用户确认，尚未进入原生对话连接。

本轮先以设备实际 PID/SID 对官方 HTTPS 认证接口做一次签名认证，成功取得设备令牌，没有另开设备对话 WebSocket。随后在原值缺省的前提下，仅为一次启动临时写入 `user.disable_app_update=1`，正常软重启；12:39日志确认 `App OTA disabled, skip`、Wi-Fi自动取得原办公室地址，随后 `voice_cloud_connected`。完成后删除临时键，并在独立新 shell 再次确认该键缺省、固件仍为 `3.0.2-5f2bb183`、原音量100、`intent stack: [empty]`。没有改写固件、PID/SID或云端地址，没有永久关闭更新。HTTPS令牌和长连接成功不是实际唤醒、语音识别、回答和人工听感通过。

官方公开的[个人 MCP 绑定入口](https://github.com/LISTENAI/ha-mcp-for-xiaoling)写作小聆 AI 小程序“设置 → 第三方服务绑定 → 个人 MCP 服务绑定”，可作为保留官方对话的候选扩展路径；但用户实际未看到该入口，尚待区分小程序全局设置与设备详情设置，不能据 README 判断当前账号已开放。已准备 `impo_devices.xiaoling_pairing` 配对辅助：私有终端输入短期配对码、严格核对原生产品/芯片、独立保存 connector 凭据，结果不明不重发，也不自动激活工具。当前没有实际交换配对码；公开参考实现是 Home Assistant connector，新的 `impo` connector 类型、真实云调用上下文和 IMPO 委托接线仍须在正式绑定后核实。

用户解锁 Mac 后，使用浏览器保存的账号登录官方开发者平台，当前账号仅列出 `test1` 应用，其产品 ID 为 `bc0c8997-7c83-48dc-82c7-364de7759dbb`，与盒子原生产品 `cf75e7a9-66b6-41e3-918a-141800aebb5b` 不同。未执行“快速接入”、换 PID/SID、发布应用或更改对话链路。此账号的应用配置不能作为原生产品的管理权限证明。用户随后实测确认“王道长”可以正常唤醒、正常回答，原生语音往返据用户现场反馈通过；这不包含 IMPO 委托或跨设备控制。用户先前查看的是盒子详情设置，目前仍未找到小程序全局设置入口，下一步需核对实际首页界面，而非继续假设 README 所述入口可用。

绑定后再次检查，办公室地址 ICMP 仍有响应，macOS USB 仍枚举同一出厂序列号，但 ADB 列表为空，主机日志显示 USB 读写错误 `e00002ed`。独立临时 ADB 服务也未发现可用接口，已停止临时服务；默认主机 ADB 服务按原 native backend 重启一次后仍未发现设备，没有重枚举、复位或重启盒子。13:06只读健康回执 `health-1794978361702438000` 为 `failed/adb_target_not_found`、`usb_enumerated=true`、`not_dispatched=true`。因此当前健康查询/音量能力的 USB 传输暂不可用；先前成功回执保持为历史实测，不能冒充当前可用。用户已确认的正常原生对话与该 USB 传输故障分开记录，不能把 IMPO 页面里的只读成功说成盒子语音控制 Reachy 已完成。

定向协议、播放兼容及新配对辅助测试35项通过，含出厂序列号与芯片分离、错芯片禁止写入、重复传输拒绝、安静控制台、配对错设备隔离和不确定签发禁止重试。真实 IMPO、USB、官方 HTTPS 认证及启动恢复证据保存在忽略且受限的 `.bridge/ls26-new-20261118/`，不含提交到仓库的凭据。

2026-11-02，Asia/Shanghai。此记录补充首轮审计；“USB 实机读取”与“Impo 发起物理控制”分别计。

**最新结果：用户重启后恢复；21:25:54 已完成真实桌面 Impo→This computer→这一台 LS26→80降至75→新 shell 独立 KV 读回75。设备设置及读回实机通过，现场物理声音变化待用户确认。下方连接失败为此前历史，不能当作当前状态。**

## 本次真实读取

macOS 实际枚举 `ListenAi / VoiceAssistant`，USB VID/PID `0483:0adb`，序列号与芯片 ID 相符（末四位 `d4ad`）。ADB 完整序列号只在本地私有配置与证据中保存。固件实际返回：

```text
version -> 2.5.1-
device get_device_id -> Chip ID ...d4ad; KV Device ID not set or failed to get
kv get string user.cloud.host -> gateway-test.dbpi.cloud
kv get string user.cloud.token_url -> https://gateway-test.dbpi.cloud/v1/auth/tokens
```

`device get_pid` 读到实际 KV 产品 ID；没有查询/输出 SID。云设备 ID 在 KV 未设置时，本地源码 `app_datas.c:210` 使用芯片 ID，但线上账号/租户和当前连接仍须由网关认证记录确认，不能仅由这项读取推导。

ADB 未出现在 PATH，但 **已安装**在 `/Users/wyg/Library/Android/sdk/platform-tools/adb`，实际版本 `37.0.1-15733141`。首轮“adb 未安装”的判断不完整，现更正为“PATH 未包含 adb，SDK 路径存在”。不需要用户安装 ADB。

实际 `help` 支持 `device/kv/version/wifi/interact/player_diag/media_diag` 等；没有发现精确文本播报命令。macOS Audio inventory 显示 ListenAi 四通道 16 kHz 输入，无盒子音频输出，因此不能把 Mac 扬声器 TTS 冒充盒子播报。

**此单项状态：实机通过（仅初次 USB 身份、版本和部分配置读取）。** 不代表控制或语音往返通过。原始脱敏观察保存在忽略目录 `.impo-devices/evidence/usb-inspection-20261102.json`，权限 0600，不提交。

## 新增有限 USB 路线

对于放在这台 Mac 旁的盒子，可先选路线 C 的最小本地 USB 适配，减少对云管理访问的依赖。`impo_devices/ls26_usb.py` 只实现：

- `device.health`：核对芯片 ID、版本、已有音量。
- `speaker.set_volume`：10–100 整数；确认原音量，调用固件音量服务，再读回持久值。ACK/readback 不证明实际声学音量。

提供者不会执行任意 shell、任意 KV、重启、恢复出厂、烧录或换云；不会随机选另一台在线设备。每次写之前核对实际 shell 芯片 ID。适配已接入同一个 Controller/SQLite 去重和截止时间；未知结果不重发。真正独立 Gadget 仍必须完成 Impo 正式产品/安装授权。

本地 `impo-devices.local.json` 的 arcs-mini 槽已经绑定本次检查到的芯片/USB 序列号，route 为 `ls26_usb`。`owner_ref=local-usb-owner` 仅表示用户授权控制本机所连硬件，不冒充已核实的云账号；Impo product_id 已填正式新产品 `a6a6c96d-f18d-4ab8-9fd5-6e43ea6cfc43`，但尚无安装授权。其他设备保持禁用。

```sh
cd /Users/wyg/Documents/ChatGPT/Impo
./scripts/health-ls26-usb.sh
# 本轮80→75已经由真实Impo执行并独立读回；不要再执行 setter。
.venv-impo/bin/python -m impo_devices result arcs-mini usb-accept-053c43028b104d8aa6cc9d680a859da5
```

没有自动恢复80。后续如用户另行要求调整，仍从真实 Impo 发起新请求，先核实实际原值；不能在结果未知时自动重做。API 目前不支持 USB speaker.say/stop，不注册它们。Mac 作为 USB 网关时必须在线，暂不能替代卧室/车载的独立常开接入。

## 已遇到的实际连接问题

连续 one-shot ADB 读取在部分命令后不再返回内容。新 USB 实现改用单个交互 shell、等待本命令回显后的正式响应、ETX 正常结束，避免先关闭 stdin 丢失异步回复。这个实现已通过真实管道模拟，但尚待设备恢复后验证是否足以解决当前固件的问题。

电脑端 ADB 先试 native backend（ADB_LIBUSB=0）后显示无序列号 offline；`reconnect offline` 未恢复；再试原 libusb backend（=1）仍无 ADB 目标。当时 macOS USB 仍枚举同一盒子。只读 CDC QUERY_STATUS 未收到响应，不能认为已通过；没有开始录音或发送升级/复位命令。

用户暂时无法拔插后，继续尝试主机端恢复。`scripts/reenumerate-ls26-macos.c` 按已核实的16位序列号和 VID/PID 精确匹配唯一盒子，只做普通 `USBDeviceOpen` 和 `USBDeviceReEnumerate(options=0)`；不使用 seize/capture/root，也不发送固件 reboot、烧录或改配置。依据为本机 Apple SDK `IOUSBLib.h` 的重枚举合同，及 [libusb Darwin 实现](https://github.com/libusb/libusb/blob/master/libusb/os/darwin_usb.c)。

实测普通打开和主机重枚举调用均返回 `0x00000000`。这个返回值没有变成设备恢复证明：随后 USB/CDC 均未重新出现，ADB 仍为空。最新真实健康查询 `health-1793620255621520000`（北京时间19:50:55）为 `usb_enumerated=false, adb_transport_ready=false, not_dispatched=true`。它只说明当前 Mac 看不到这个 USB 接口，不证明云连接状态。没有盲目循环重枚举。当前仍需后续现场恢复 USB/供电，用户已说明暂时不能操作，未再次催促。

**此前 USB 控制状态：被明确的外部条件阻塞。** 当时未执行音量写入，未烧录或更改现有绑定；本轮恢复与首次实际写入见下节。不是据空日志推断设备云端离线。

另用当前 `lifelike-dev-ack.yaml`（c5e4...，不是退役 c3...）测试 Kubernetes API，仍因当前网络超时不可达；只查 pods，没有读 secret/改部署。USB 路线不以恢复这个访问为前置。

## 真实 Impo 客户端尝试

旧桌面 `0.1.43 (43)` Main Chat 发起一次只读脚本请求，助手实际返回“设备工具列表为空”，没有执行脚本，未伪造 request_id。随后电脑设置页出现 Something went wrong，Reload 后仍为空白。

正常退出并重新打开 Impo 时，已下载的官方更新自动应用，实测安装版本变为 `0.1.113 (113)`，界面恢复。This computer 显示原有 Files/Commands 已打开、chosen folder 是本工作区、电脑访问 paused。恢复同一范围后，界面实际显示 `This computer is available to your agent`；没有新增文件夹、屏幕共享、键鼠或其他权限。

恢复后重新发起只读脚本请求，经原生 Allow 确认实际执行 `bash .../scripts/health-ls26-usb.sh`。真实客户端和 SQLite 同时记录 `health-1793618412077285000`（北京时间 19:20:12），`status=failed, reason=usb_not_found, not_dispatched=true`。这证明 Impo→本机有限适配→真实错误反馈已经跑过，不代表设备动作通过。这个历史错误名只指 ADB 列表缺少目标；macOS 仍见同一 USB 实体。后续代码已细化为 `adb_target_not_found`，并分列 OS `usb_enumerated`、`adb_transport_ready`，避免助手把 ADB 缺失误判成线材或物理设备不存在。

电脑工具连接恢复不等于 USB 硬件控制通过；iPhone 入口和 Gadget 安装授权也尚待验证。

## 此前本地验证（首次实机设置前）

8 项 USB 风险测试通过：错误芯片/目标、非法音量/注入参数、读取与写入区分、ACK 不冒充发声、超时后持久不重发、异步交互管道、正常关闭，以及 OS 枚举为空与查询失败的区分。包含 chat 订阅后新模块共100项测试通过（3.042s）；USB 控制新路径仍标“仅模拟验证”。

## 本轮恢复、设置与独立读回

用户报告重启后，本机只读查询21:07:50完成，序列号/芯片完全匹配，固件仍为 `2.5.1-`，设备持久音量80。源码 `src/shell/cmd/kv.c` 的 `kv_cmd_get` 对 int 调用 `lisa_kv_get_int`，真机输出 `flash get user.volume:80 success`。这是设备 KV 读取，不能冒充播放硬件增益 getter；没有虚构 `volume get` 等命令。

新增 `usb_acceptance.py` 和固定脚本 `scripts/accept-ls26-volume-once.sh`。私有计划固定配置摘要、芯片、期望写前值、最多降低5点、唯一请求ID与30分钟期限。执行时在同一设备 shell 写前再次读值，变化则 `not_dispatched`；Controller仍先落 intent，结果未知不重试。仅保存白名单命令的匹配响应，不保存杂散设备日志。完成后关闭原 shell，新建提供者/只读 shell，再核身份并读取 KV。

第一次真实 Impo 请求在电脑访问暂停时没有工具；恢复原有 Files/Commands 范围后，运行了请求 `usb-accept-c217a0700cf54d1badbde2101fb77228`，但21:17:29枚举缺失、明确未下发。之后本机健康查询读到80，真实 Impo 的只读环境诊断也确认USB/ADB可见、同一UID/平台/配置，没有永久权限差异的证据。未执行重启ADB、换后端或USB重枚举，未将此解释成云端离线。

核实旧请求 `failed + not_dispatched=true` 后，将旧计划/原始输出保留到 history，重新只读准备新计划；没有重放旧请求，也没有针对 unknown 换ID重试。新请求由真实桌面 Impo 前台执行一次，原生 Allow 确认，得到：

```text
request_id: usb-accept-053c43028b104d8aa6cc9d680a859da5
北京时间: 2026-11-02 21:25:54
device get_device_id -> 同一已绑定芯片
version -> 2.5.1-
kv get int user.volume -> flash get user.volume:80 success
kv set int user.volume 75 -> set volume success: 75
kv get int user.volume -> flash get user.volume:75 success
关闭原 shell，再开新只读 shell：
  再核芯片/版本
  kv get int user.volume -> flash get user.volume:75 success
independent_readback.request_id: accept-readback-3204fa46af084eaaa8e6ab5d4f6538f6
```

完整回执在 `.impo-devices/evidence/usb-accept-053c43028b104d8aa6cc9d680a859da5.json`（0600）；SQLite同时保存设置和独立读回。桌面 Impo 已返回同一请求、ACK与新shell读回。写入 `execution_completed=null`、`hardware_gain_observed=false`、`audible_effect=not_observed` 保留；只读查询自己的 completed 不升级成扬声器完成。

**验收分类：设备设置及独立 KV 读回实机通过；现场物理效果待人工听测；独立 Gadget、iPhone 和语音往返未验收。** 用户当前只需保持75并用设备原有播放能力听测，不再写音量。没有自动恢复80。新增guard/验收流程的103项本地验证仍单列为模拟验证。
