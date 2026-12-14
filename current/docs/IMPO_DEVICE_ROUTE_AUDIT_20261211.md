# IMPO 已接入设备路由审计（2026-12-11）

本次为只读审计。带时间戳的现场快照为北京时间 **17:02:44–17:04:34**（私有 JSON 使用 UTC，精确时间见各文件 `at`）；历史日志另标日期。未修改设备配置、配对、网络、固件、共用源码或服务；未重启、打开串口、调用动作/播放、重放任务或操作桌面 IMPO。Reachy 的国内中转修复由主任务负责，本审计未接触其服务。

## 结论

- **实时证实绕过官方国内中继的对象：小新 ACK 云桥。** 17:02 和 17:03 两次读取均发现该 Pod 到 `104.21.12.79:443` 的 ESTABLISHED TCP；同期 IMPO 两个公网主机解析包含此 IP，国内中继解析为 `39.108.110.91`。部署代码和自身配对均指向 `gadgets.impo.ai`，没有国内传输适配，进程代理环境为空。这是实际公网 TCP 对端证据，不只是域名推断。未解密连接，不能仅凭 TCP 表区分同一入口上的每笔 API 与 WebSocket 请求，也没有据此定位 Cloudflare 的具体物理 PoP。
- **当前配置/代码仍有公网直连路径、但本轮设备侧实时未证实：LanderPi、小米电视、一加屏、X6 客厅盒子、HA 家庭事件网关。** 应列为修复/核查对象，不能把这一组都说成“此刻仍在境外连接”。
- **原生固件历史已证实使用国内中继：云宝、通用 Mini2/小聆、Watcher、球球、小蜘蛛、EchoEar 喵伴。** 小周有同系国内策略证据；本轮没有打开串口或取得这些 MCU 的实时 TCP/路由状态，不能保证现在没有回退。
- **有国内策略但当前 fallback 直连：本轮未实时证实任何一台。** 云宝旧版在 11 月 24 日有明确回退直连记录；随后修正 SNI 的固件已有国内注册/语音成功记录，不能把旧回退当成今天的状态。
- 小微、王道长旧云桥仍有 Running Pod，但两次快照均未见 ESTABLISHED TCP；它们对应的芯片后来分别见于小聆、小周固件记录。球球和小蜘蛛已改为原生固件，旧 Mac 网关不作为额外实体。星智 Cube 已恢复原小智固件，不算当前 IMPO 直连设备。

“公网直连”在本文指设备/桥接直接访问 IMPO 公网入口而绕过指定国内中继；**不等同于已测出 IP 的物理机房国家**。国内中继只是国内首跳及 TLS 字节转发，不代表全部 IMPO 服务和语音模型已迁至国内。

## 判定方式

官方路线：TCP `gadget.itoy.cn:9443`；业务 TLS 证书名/SNI/HTTP Host 为 `gw.itoy.cn`；地区查询 `https://gadget.itoy.cn:9443/where?name=gw.itoy.cn`。只改为 `gw.itoy.cn:443` 不算接入中继。

参照已核实的官方提交 [4e687209](https://github.com/impoai/impo-gadget-sdk/commit/4e687209d6ab968de443c6f0dbe68a251e1b08f3)、[0b83ffb7](https://github.com/impoai/impo-gadget-sdk/commit/0b83ffb70dfbd7e1986b1e7746259335af8030f0)、[ad0e6b75](https://github.com/impoai/impo-gadget-sdk/commit/ad0e6b7527501248631569516483e4845e2e5665)及本地 [CHINA_ROUTE.md](../impo-arcs-mini-firmware/docs/CHINA_ROUTE.md)。本轮没有重新访问 GitHub 或执行新的认证连接。

证据等级：**实时**＝本轮读取的进程/连接；**配置**＝代码/部署配置可证明下一次尝试的路线；**历史**＝有日期的旧设备日志/验收记录；**不可达**＝本轮无法读取设备，不外推离线或硬件故障。日志出现 `gadgets.impo.ai` 可能只是逻辑 URL，必须结合 `TLS connected to`、路由选择和回退记录判断。

## 设备与四类链路

下表的“语音随控制”指 `/chat/subscribe`、`/chat/stream`、`/tts` 等通过既有 Noise 会话承载；单独返回的音频 URL 归入资源下载，不能凭它判断控制路线。国内 ALB、局域网地址也只证明该一段的路径，不能代表其后的云桥出站。

| 实体 / 接入形态 | 业务控制 WebSocket | 设备 API / 凭据刷新 | 语音链路 | 媒体下载 | 等级、时间及证据 |
|---|---|---|---|---|---|
| 小新 EC800M，蜂窝设备→ACK 云桥 | 云桥公网直连；实时对端 `104.21.12.79:443` | 已部署 SDK `urllib` 默认公网请求，配对 API 为 `gadgets.impo.ai`；刷新请求未主动触发 | 设备→国内 ALB→云桥；IMPO chat/TTS 随公网 Noise；普通小新原后台及独立 ASR 为另外链路 | 本轮另见 `47.107.92.194:80`，没有仅凭地址认定其请求内容；原生/合成媒体按自身业务处理 | **实时+部署配置**，12-11 17:02–17:04；E1、E2；[实施记录](XIAOXIN_EC800M_IMPLEMENTATION.md) |
| LanderPi / WonderEcho Pro | `MotionSession` 没有 `GatewayRoute.connect`，默认公网 | Linux SDK 默认公网；未见设备 API 传输适配 | `ImpoVoiceWorker` 经同一 Noise，ASR 另见本地实现；没主动录音/合成 | 相机 ROS/本地 HTTP 与媒体播放分开；资源 URL 按原地址处理 | **配置+不可达**；12-11 SSH `172.16.9.36` 返回 Host is down；E3；`impo_devices/landerpi.py:159`、`landerpi_voice.py` |
| 小米电视，Android 直连 Go worker | `dialGateway` 对 IMPO DNS 的 IPv4 直接拨 TCP/443 | API、refresh 共用同一 `dialGateway` | 本机语音/播报及在线音频实现另行处理，本轮没验证运行态；不能推为 MCU 同款 chat 中继 | 图片/网页/视频按 URL；公网视频只是资源 | **配置+历史接入**；本轮 ADB 无连接设备；E4；`tv/direct/gateway.go:11`、`main.go:35,143` |
| OnePlus 8 客厅屏，外接小米显示器 | 同 Android/Go worker 公网路径 | 同上，独立配对 | 本机播放/语音输出，不以显示器品牌判断网络路线 | 视频/图片资源按 URL | **配置+历史接入**；12-03 接入记录，本轮 ADB 不可读；[记录](ONEPLUS_LIVING_ROOM.md)、E4 |
| X6 客厅盒子（独立于上述两台） | Python `secure_connect(url)` 默认公网，没有中继 host/port 覆盖 | `HTTPSConnection(HOST)`，HOST=`gadgets.impo.ai`，刷新同路径 | 当前记录以文字显示为主，无本轮语音验收 | 显示内容不代表外部媒体；无新增下载测试 | **配置+历史**；12-04 主聊天显示成功；`x6/gadget/src/main/python/x6_gadget.py:23,62,118,499`；[记录](X6_IMPO_COMMAND_BLOCKER_20261204.txt)、E4 |
| HA 家庭事件网关（摄像头和传感器共用接入节点） | `MonitoredLinkSession` 默认公网，无国内 connector | 绑定 SDK 默认 API 路径；本轮未读取盒子现行配对/进程 | 事件/按需取图通过网关；不是每个摄像头独立直连 IMPO | RTSP/局域网/摄像头取流与 IMPO 控制分开 | **配置+历史**；12-10 网关重注册；自动事件转发保持暂停；`impo_devices/ha_events.py:340`、[记录](HA_EVENTS.md)、E4 |
| 云宝，芯片尾号 `033ed4ad`，原生 ARCS | 历史明确 `gadget.itoy.cn:9443` + `gw.itoy.cn` 注册；本轮未读实时 | 国内策略覆盖 IMPO HTTP 传输；当前刷新是否实际走中继未实时采样 | 国内会话订阅 200、两轮语音历史通过 | 任意音频/图片 URL 不自动改为中继 | **历史实机+配置**，11-24；`CHINA_ROUTE.md`、`VALIDATION.md:66`；E4 |
| 小聆 / 通用 Mini2，芯片尾号 `5628d2ad`，节点尾号 `d22856` | 同系官方国内策略，历史设备经中继注册；后续 0.2.2 等升级不能替代今天连接证据 | 同系官方国内 HTTP 策略 | 历史国内语音；当前未知 | 图片/音频资源按各自 URL | **历史+配置**；`VALIDATION.md:39–51`、`COMPANION_CAPABILITIES.md:76–80`；E4 |
| 小周，芯片尾号 `322ed2ad` | 同系固件具国内策略；当前是否选中/回退未知 | 同系国内 HTTP 策略；不以构建通过代替设备刷新 | 原生 IMPO 语音；本轮未测 | 资源单列 | **配置+历史身份**；`COMPANION_CAPABILITIES.md:67–71`；0.2.4/网络重连记录仅作背景，E4 |
| Watcher 白色 ESP32 | 0.1.2 启动日志明确国内路线及 TLS 对端 | SDK 官方地区选择/API 传输策略 | 国内 Noise 上 chat/TTS；180 秒录音不在本轮测试 | 下载仍按 URL 的可匹配主机决定，不一概中转 | **历史实机+配置**，12-04 20:08 左右；E5 `upgrade-0.1.2-20261204/boot.log:216,230`；[固件记录](../firmware/watcher/README.md) |
| 球球 / 萌宠球球 / 摩突突，芯片尾号 `4e31d59d`，当前原生 ARCS | 12-07 原生日志 TLS 到国内入口；12-11 旧记录只证明当时原生 online，不证明当时 TCP | 原生 SDK 国内 HTTP 路线；Mac `motutu_link.py` 是退役方案，不能当成现行实现证据 | 原生 Noise，设备自身 Wi-Fi | 原机本地音乐不出网；外部资源另外判断 | **历史实机+配置**；E5、E6；[固件说明](../firmware/motutu-native/README.md) |
| ESP32 小蜘蛛，MAC 尾号 `e1:04:80` | 当前记录为原生 0.2.0 候选；原生日志明确 TLS 到国内入口 | 原生 SDK 官方国内 HTTP 路线 | 原生 Noise 国内路线历史通过 | 外部资源单独处理 | **历史实机+配置**；11-30 原生迁移记录、E7；旧网关停用，当前实时未知 |
| EchoEar-2ST / 喵伴，MAC 尾号 `f9:96:58` | 0.1.3 现场日志明确国内选择及 TLS 对端 | 固件启用官方 `CONFIG_IMPO_CHINA_RELAY` | 原生 chat/TTS，同会话历史问答 | BLE 温湿度转发至局域网 HA；不是温湿度计直连 IMPO | **历史实机+配置**；12-08 12:19 左右；E5 `sensor-pilot/final-live.log:209,226`；[记录](ECHOEAR_IMPO_ACCEPTANCE.md) |
| Reachy / 瑞奇 | 16:39 前历史证据为公网直连；**主任务正在改国内中转，本报告不宣布当前状态** | 原部署刷新/VM API 同为公网，主任务一并处理 | 原链路 TTS 超时；仅资源 URL 不足以定位控制故障 | 国内可访问音频准备与控制通道修复分开 | **同日历史，修复并行中**；[故障记录](REACHY_IMPO_LINK_FAILURE_20261211.md)，E4 快照；未连接机器人 |

## 实体去重、遗留节点和恢复设备

| 记录/节点 | 本次处置与依据 |
|---|---|
| 旧小微聆思云桥 `impo-xiaowei` | 部署配置的芯片为 `…5628d2ad`，与后来小聆实机 Recovery 对应。Pod Running，但 17:02/17:03 两份 TCP 表均无 ESTABLISHED；状态文件 `impo_registered=false/chat_subscribed=false` 且 mtime 陈旧。**是遗留直连代码，不是额外一台当前在线小微**。旧配对文件本轮未取到，不能假设它仍有效。 |
| 旧王道长 `impo-wangdaozhang` | 历史设备芯片 `…322ed2ad` 与后来小周相同。Pod Running，两次无 ESTABLISHED，部署仍为默认公网 connector；原生官方对话、国内 HTTPS exchange 与 IMPO 云桥出站必须分开。节点未停用，本轮未删除。 |
| 旧 USB 聆思 / LS26 office / LifeLike 桥 | 本地配置 `arcs-mini/ls26_usb` 不能作为新增实物；其与后续固件设备映射须按芯片补齐。`ai.impo.ls26-usb` 本轮 launchctl 未找到；旧王道长、小微资料与新原生固件资料存在时间覆盖，未把所有历史“在线”累加。 |
| 旧球球 Mac 网关 | 本地配置 `motutu.enabled=false`；`ai.impo.motutu-usb` 未加载；12-07 原生迁移留有 retired 配对/配置。网关虽然同时适配 WebSocket 和 API 中继，已不是当前工作链路。 |
| 旧小蜘蛛 Mac 网关 | plist 仍存在且有 `IMPO_CHINA_RELAY=1`，但 launchctl 未找到、没有对应运行进程；原生迁移文档明确停用。旧代码只适配 WS，API 仍可能经过本机 HTTPS 代理；此缺口仅在恢复旧网关时才重新生效。 |
| 星智 Cube / Xingzhi 1.54 ML307 | 早期 IMPO `gadgets.impo.ai:443` 直连有日志；[恢复记录](XIAOZHI_ORIGINAL_RESTORE.md:19)已确认整片恢复原 `xiaozhi 2.5.3` 并启动。保留云端历史 Gadget 不等于目前仍接 IMPO。未归到“小新 EC800M”。 |
| iPhone HA 定位实验 | 本地配置 disabled；旧 HA VM 于 11-26 退役，且无真实绑定/验收。排除当前 IMPO 设备，见 [记录](PHONE.md)。 |
| 摄像头、小米温湿度计、StackChan | 摄像头/温湿度计通过 HA 或喵伴汇聚，不逐个算 IMPO 控制直连。邻近 StackChan 目录只见固件/备份，未取得已接 IMPO 的证据，列待核实，不凭目录名新增实体。 |

## 国内策略与 fallback

1. 官方策略并非永久强制国内：地区查询失败可直连；大陆被选中后连续 3 次中继失败可临时直连 10 分钟。因此应同时记录 `selected_route`、实际 TCP peer、回退原因和到期时间。配置启用本身不是运行证明。
2. **云宝历史回退单列**：`VALIDATION.md:106` 记录旧 `0b83ffb7` 版本连续三次 TLS reset 后回退 `gadgets.impo.ai:443`、注册和语音成功。之后 `ad0e6b75` / `gw.itoy.cn` 版本在同文第 66 行已有国内注册和语音成功；旧回退不作为今日故障结论。
3. 本轮 MCU 未读实时，无法排除云宝/小聆/小周/Watcher/球球/小蜘蛛/喵伴目前 fallback。**实时 fallback 清单为空表示未取得证据，不表示已证明不存在。**

## 私有证据索引

全部位于 `.bridge/device-route-audit-20261211/`，目录 0700、文件 0600，不导出配对、令牌或原始日志。公开本文只保留必要的路由与设备尾号。`at` 是采集时间；历史文件的 mtime 只是文件时间，事件日期以原始日志/验收记录为准。

| 编号 | 文件与时间 | 内容与限制 |
|---|---|---|
| E1 | `ack-pods.private.json`、`impo-*-bridge.private.json`、`impo-*-detail.private.json`；12-11 17:02–17:03 | 只读 kubectl get/exec；部署代码路线、白名单配对字段、`/proc/net/tcp{,6}`。Pod Running 不等于设备在线。 |
| E2 | `impo-*-state.private.json`；17:04；`dns.private.json` 17:02:48 | 小新配对默认入口、部署源 SHA256；小微旧状态；同期 DNS 解析。没有主动刷新凭据或注册第二控制会话。 |
| E3 | `landerpi-live.private.log` | 既有受信 SSH 路径返回 Host is down；没有执行远端诊断成功；本机配置只作配置证据。 |
| E4 | `source-manifest.private.json`、`source-*`、`local-safe-configs.private.json` | 代码/文档快照及 SHA256，安全字段清单。包括 Reachy 16:39 故障记录快照，不覆盖主任务后续修改。 |
| E5 | `history-route-excerpts.private.json` | Watcher、喵伴、球球、星智旧日志路线关键词和行号；不把构建输出当实机结果。原日志仍在各私有设备目录，摘要没有复制凭据。 |
| E6 | `reference-diagnosis.json` | 12-11 球球旧只读诊断：原生 online、列表刷新后 connected；无 TCP 路线字段，因此不作实时国内证明。 |
| E7 | `spider-native-route.private.json`、`reference-HARDWARE_EVIDENCE.md` | `~/.local/share/impo-spider/native-migration/boot-*.bin` 的国内 TLS 记录与原生迁移说明。 |
| E8 | `mac-processes.private.json`、`mac-tcp.private.json`、`ai.impo.*.private.json` | 本机进程/连接及 launchctl 未找到旧服务；无 ADB 已连接设备（本轮只调用 devices -l，未配对/连接）。 |

## 待核实与修复优先级（本任务不部署）

1. **高：小新云桥**。同时补齐控制 WS 和设备 API/refresh 的国内 TCP 传输；保留原配对、TLS 验证、未知任务不重发。用进程 socket 对端、已认证注册、真实语音分阶段计时验证；不能把桥到国内 ALB 当作已修复 IMPO 出站。原小新后台、ASR 和媒体各自单测。
2. **高：Reachy 主任务**。避免两个任务改同一服务。验收应同时覆盖 WS、API、TTS 回传、fallback 状态；本报告只提供其他设备范围。
3. **中高：LanderPi、三类 Android 显示端、HA 网关**。先恢复只读可达性、核对实际运行版本/配对及 TCP peer，再按平台接入相同官方路线。Android Go 的 `dialGateway` 同时限制 WS/API，Python 的 API 也需单独适配，不能只换 `noise_host`。不为审计自动启动离线设备。
4. **中：原生 MCU 实时路线观测**。在下次正常维护窗口读取当前芯片、版本、实际 endpoint、地区缓存及 fallback 计时；不重启来制造“刚好走国内”的样本。尤其补齐小周当前 AP/固件和网络证据，以及云宝/小聆最新升级后实际路线。
5. **中：遗留云桥清理审查**。小微/王道长 Pod、旧 LS26 身份应按芯片与现用节点核对，确认没有使用者后再停用或归档。本轮不停止、不解除配对、不删除账本，避免把名称相同或芯片相同的历史节点误当新设备。
6. **低：媒体可达性**。单独登记资源来源、下载成功率/首包时间和缓存；只对国内访问失败资源处理国内可达来源。境外音频 URL 不计入“IMPO 控制直连清单”，也不能用一次下载成功替代控制/语音验收。

尚未完成的证据明确保留：MCU 当下路线、Android/HA/LanderPi 设备实时连接、Cloudflare 实际 PoP、每笔刷新/语音/媒体请求的 TCP 归属、历史 LS26 节点至实体的完整映射。报告是已发现设备和可读证据的审计，不是所有离线设备均已完成现场验收的声明。

## 17:10 追加：当前有效中继地址重新核实

用户指出旧入口可能被封后，重新从官方 GitHub main 读取 Kconfig 及提交历史，并在当前 Mac 网络执行无凭据、无 HTTP 代理的 socket 探测。全程使用系统 CA 和主机名验证，不操作任何设备或已有控制会话。

**当前有效组合仍为：TCP `gadget.itoy.cn:9443`，业务 TLS/SNI/HTTP Host `gw.itoy.cn`。**

官方 main 当前 SHA 为 `90d1fbd5939f00eadd3f867d9cf7c15f779a7065`；路由 Kconfig 最新修改仍为 `ad0e6b7527501248631569516483e4845e2e5665`，没有发现后续将 TCP 中继域名替换为 `gw.itoy.cn` 的改动。[当前官方配置](https://github.com/impoai/impo-gadget-sdk/blob/90d1fbd5939f00eadd3f867d9cf7c15f779a7065/esp32/components/impo_cloud_route/Kconfig)

官方 [ad0e6b75 提交说明](https://github.com/impoai/impo-gadget-sdk/commit/ad0e6b7527501248631569516483e4845e2e5665)解释：当时受阻的是透传连接中携带的 `gadgets.impo.ai` TLS 名称，因此改用 `gw.itoy.cn` 作为 TLS 和 Host；拨号入口仍为 `gadget.itoy.cn:9443`。这是官方对历史事件的解释，本轮只复验现象，没有独立证明运营商封禁原因。

| 本轮北京时间 17:10:05–17:10:18 实测 | 实际 TCP 对端 | 结果 |
|---|---|---|
| `/where?name=gw.itoy.cn`，查询 TLS 名称为 `gadget.itoy.cn` | `39.108.110.91:9443` | 2/2 HTTP 200，country=CN |
| 业务 `/health`，TLS/SNI/Host=`gw.itoy.cn` | `39.108.110.91:9443` | 3/3 HTTP 200，证书验证通过，总耗时约1.92–2.26秒 |
| 业务 `/v1/noise` 普通 GET，TLS/SNI/Host=`gw.itoy.cn` | `39.108.110.91:9443` | HTTP 426 Upgrade Required，符合非 WebSocket 升级请求；未认证、未注册 |
| 旧业务 TLS 名称 `gadgets.impo.ai` | `39.108.110.91:9443` | TCP 成功，TLS alert internal error；旧组合目前仍不可用 |
| 直接 `gw.itoy.cn:443` | `104.21.12.79:443` | HTTP 200；这次没有经过国内中继 TCP 首跳 |
| 直接 `gw.itoy.cn:9443` | 未成功建立 TCP | 超时，本轮不能作为有效中继入口 |
| `/where` 不带 `name` | `39.108.110.91:9443` | HTTP 200，但 country=other；旧地区查询可能使设备选择公网直连 |

因此六类设备后续只读复核应看：实际连接是否为 `gadget.itoy.cn:9443`、业务身份是否为 `gw.itoy.cn`、地区查询是否带 `name=gw.itoy.cn`、是否处于 fallback。日志或配对中的逻辑 `gadgets.impo.ai` 字样本身不代表使用旧的 TLS 身份。

本轮证实当前办公网络上入口与业务基础路径可用；没有证明每台 MCU 此刻已经使用该路线，也没有完成认证 Noise/语音或长期稳定性验收。私有复验依据在 `relay-recheck/official-current.private.json`、`relay-recheck/probe-results.private.json`、`relay-recheck/probe.py`，位于同一审计证据目录，权限 0600。

## 用户授权修复后的执行结果入口

本文上表保留17:02–17:10审计时点。随后用户授权将公网直连设备调整国内中继，最新进度集中在 [迁移跟踪](IMPO_ROUTE_MIGRATION_20261211.md)。小新已于17:22–17:24部署并独立验证控制与API的国内TCP首跳；Reachy原会话也已完成修复。显示设备、HA、LanderPi分别完成源改动及待安装/部署产物，可达性与设备验收限制见各自报告，不将源码完成计为设备迁移完成。

17:32 更新：LanderPi原地址恢复可达并通过SSH公钥与machine-id核验，现已部署并确认控制TCP及API走国内中继，详见 [LanderPi修复结果](IMPO_ROUTE_FIX_LANDERPI_20261211.md)。上表“配置+不可达”保留为初始审计时点。
