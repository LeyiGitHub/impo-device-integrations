# 瑞奇演出无声、未起舞：2026-12-11 排查记录

本文时间均为北京时间（UTC+8）；私有原始日志使用UTC。原演出和随后一次独立短验证分别记录，不以新任务的成功替代原任务结果。

**17:07修复更新：瑞奇bridge24已接入官方国内中转，设备API及WebSocket均核对实际TCP线路。新的正式主IMPO短验证语音、舞蹈均completed，TTS约6.1秒返回、音频与舞蹈重叠13秒；用户确认动作与声音正常。实现和连续观察见[国内中转验收](REACHY_CHINA_RELAY_20261211.md)。本文其余段落保留排查各时点，旧“尚未切路/尚未修复”不代表此更新后的状态。**

**16:39补充更正：用户指出的官方国内中转已找到。此前“未发现可直接替换并验证的备用入口”源于检索不完整，不能据此认为IMPO没有国内中转。TCP中继为`gadget.itoy.cn:9443`，业务TLS/SNI/Host为`gw.itoy.cn`；瑞奇尚未接入，见文末。**

## 已确认的原因

原演出未出声：`speaker.say`已到机器人并快速返回queued，但随后在IMPO语音合成链路等待回传约45秒后失败。没有音频提交给原生播放器。原演出的舞蹈指令没有出现在机器人派发账本中；不能把云端调用超时理解为设备已经起舞。

同期出现WebSocket保活、VM目录读取、TLS握手和加密通道检查超时，桥接多次重新注册。机器人保持机械awake和dispatch_only，Wi-Fi省电已关闭。先前的关闭省电措施未消除这次云端波动。

本次不是已修复的动作/音频互斥问题。支持并行的能力仍在，但并行不能保证指令必达，也不能使云端合成返回成功。

## 原演出：15:39:45

| 项目 | 证据 |
| --- | --- |
| `speaker.say` invoke ID | `22413ef2-1f93-4b7f-9119-0f9b0215f77a` |
| 到达机器人 | 15:39:45.186；约87毫秒后queued回执写入socket（不等于云端确认） |
| playback ID | `23b3f65fea1f4eb1b74f5b41ad8a9805` |
| 合成开始/结束 | 15:39:45.271 / 15:40:30.303 |
| 原播放账本 | failed，旧版reason=ValueError，failure_stage=synthesizing，items_completed=0，physical_playback_verified=false |
| 关联TTS request ID | `e1fa67be-8c4e-4465-a089-63c9b63d1127` |
| TTS工作进程账本 | unknown，reason=TimeoutError；表示本地未取得远端终态，不证明远端没有处理 |
| 舞蹈 | 机器人未收到本次舞蹈调用；没有本次轨迹或完成回执 |

旧账本保持原样，未把ValueError追写成新的错误码。上一次更早完成的routine_playful不是本场舞蹈。

## 本次已部署的修正

`reachy-bridge-23`，开发产品revision15，51条命令/16个场景；保存后独立GET逐字段核对，production未变。

- 合成等待失败明确返回`impo_tts_timeout`、阶段、耗时和request_id；传输错误另行标注。保留远端unknown，不自动重试或补播。错误不带台词、URL或任意异常正文。
- 将静态能力`parallel_motion_audio_supported=true`与运行时占用`current_owned_audio_motion_compatible`分开。旧`parallel_motion_audio`保留为运行时字段；空闲时false不表示不支持并行。
- 明确`playback_failures`只统计物理播放器故障，不包含合成或下载失败。不能因该计数为0而否认合成失败。
- 更新`speaker.playback_status`的命令说明，避免IMPO把上述字段误读为互斥或“没有失败”。

69项相关检查通过，涵盖合成超时、传输错误脱敏、无音频提交/不重试，以及静态能力和运行时状态的区分。安装前核对基线文件散列，只替换4个文件并重启原生网关和Gadget；保留配对、身份、设置、SDK/daemon、网络、音量和安静待命策略。

机器人备份：`/home/pollen/.local/share/impo-reachy/gadget/.bridge/backups/tts-status-20261211T075521Z`。回退需在空闲时按备份清单恢复两个服务的对应文件；不回滚播放账本。

## 新的正式IMPO短验证：R1211

从[现有主IMPO任务](https://impo.ai/app/tasks/c1dfe514-7ecb-4333-b7ea-383b6a3496ea)进行一次独立、有限的验证。前置只读检查通过后，要求并行派发一次短句和一次routine_gentle；未重放原演出，未改变音量或操作其他设备，超时未重试。

| 项目 | 本次新编号及结果 |
| --- | --- |
| 短句 | “瑞奇链路测试。请根据现场动作和声音确认结果。” |
| say invoke ID | `b3859480-d55a-4dc7-8e33-89c7b9f156ee`；15:58:04.767到达，queued回执约105毫秒 |
| playback ID | `7746af11421d412caaa478f429ba56cb` |
| 语音终态 | failed；reason=impo_tts_timeout；failure_stage=synthesizing；45023毫秒；cause=TimeoutError；remote_state=unknown；无音频输出提交 |
| TTS request ID | `960d5887-0684-47f0-a80e-34ee213ae032` |
| dance invoke ID | `9456eae0-c56a-42e6-a288-b7603b4de5af`；15:58:07.649到达 |
| dance ID | `66de5391787140fc899f8202182fa5f3` |
| 舞蹈终态 | completed；15:58:16.162开始，15:58:37.314结束；21秒主体，1/1段，937帧，原生轨迹/终点检查完成 |
| 后续连接 | 主IMPO状态查询再次超时；15:59:54设备进入awaiting_registration，16:00:17重新注册 |

这是正式主IMPO派发和设备侧真实执行回读。舞蹈的现场观感尚未由人确认；本次没有语音输出，不能称为正式主IMPO“有声并行演出”验收通过。此前原生环回有声并行验证另见[并行实现与实机证据](REACHY_PARALLEL_AUDIO_20261211.md)。

## 网络证据与尚未解决的部分

机器人仍在JH-AI-304 / 172.16.9.79/22，Wi-Fi信号78%、省电off；电脑为172.16.10.253/22，两者使用172.16.8.1网关。没有切换网络或修改路由。

对官方控制入口`gadgets.impo.ai:443`两个当时解析的IPv4地址进行少量对照探测：机器人4次中3次在约4秒预算内超时，1次约3.48秒成功；电脑4次中2次超时，2次约2.05/3.67秒成功。这是短预算HTTPS握手/响应探测，不能推断所有请求都一定失败；但与实际WebSocket/TLS/目录超时一起，支持共享云端通信路径存在间歇问题。尚不能区分办公室出口、运营商/中间链路或服务端入口节点。

官方SDK的[默认连接主机](https://github.com/impoai/impo-gadget-sdk/blob/main/linux/src/impogadget/service.py)仍为`gadgets.impo.ai`。本次没有发现可直接替换并验证的备用入口，没有固定IP、更换身份或改动配对。

16:03:47最后一次只读回查：link=registered，最近加密检查16:03:22成功、连续失败0；机械awake、dispatch_only、motion_busy=false、speaker_playing=false。这只证明当时重新连通，不能当成长期稳定性修复。

后续应对照另一条稳定网络出口测试，或由IMPO维护方按上述两组TTS request ID及UTC时间追踪服务端日志。在完成对照前，不把延长超时、重复下发或短时registered称为故障已解决。正式演出应提前准备音频、验证缓存ready，再使用独立播放/动作编号核对完成；准备资源也需要可用的通信路径，不能解决控制通道掉线。

## 证据位置

私有证据目录：`.bridge/reachy-show-failure-20261211/`。包含原播放账本、关联TTS账本、派发日志、网络探测、69项检查、部署备份/散列记录、产品保存与独立回读、新验证终态和最后只读快照。原始私有文件不作为公开附件分发。

## 16:15追加定位：公网TLS和长连接路径

应用户要求进一步定位断线位置。本轮只读探测，没有重启、切网、发声、动作或重新建立第二条已认证控制连接。使用系统socket直接连接，并执行证书校验，不使用环境HTTP代理。电脑和机器人分别独立探测，记录TCP、TLS、HTTP响应头三个阶段。

| 对照 | 结果 | 能说明什么 |
| --- | --- | --- |
| 瑞奇到网关172.16.8.1 | 20/20成功，0%丢包，平均11.166毫秒 | 短时局域网路径可用；不覆盖全部历史时段 |
| 瑞奇到电脑 | 20/20成功，平均44.580毫秒，最大389.925毫秒 | 局域网有短时抖动，未发现本轮丢包；不足以解释持续数十秒失联 |
| Wi-Fi | JH-AI-304，-39dBm，5GHz | 本轮信号较强；不是长期无线质量保证 |
| 百度/阿里云HTTPS | 两台设备合计8/8完成，约0.098–0.693秒 | 国内对照网站在测试窗口正常 |
| IMPO两主机HTTPS | 两台设备合计16/16完成TCP连接；其中6次TLS超时（TLS阶段预算6秒） | 故障可在HTTP业务请求发送前独立复现 |
| `gadgets.impo.ai`单独统计 | 电脑6次中2次TLS超时；瑞奇6次中1次TLS超时 | 不局限于IMPO网页主站；控制入口也有握手失败 |
| `/v1/noise`非升级GET | 瑞奇两个入口IP均返回426 Upgrade Required | 可达时入口能回应预期升级要求；不等于已认证WebSocket/VM健康 |
| 已有Gadget TCP连接 | RTT约393毫秒、累计21次重传；同期原生网关另两条443连接RTT约59–62毫秒 | 控制连接有传输层重传/较高时延；不能直接定位哪个中间设备或服务器丢包 |

关键断线原文为`sent 1011 (internal error) keepalive ping timeout; no close frame received`（15:59:29.740）。结合实际部署的ping_interval=20、ping_timeout=60，含义是客户端未及时收到心跳回复，最终由客户端关闭；没有收到服务端明确关闭帧。`1011`在这里不是“服务端返回内部错误”的证据。官方[WebSocket故障说明](https://websockets.readthedocs.io/en/stable/faq/connection.html#what-does-connectionclosederror-sent-1011-internal-error-keepalive-ping-timeout-no-close-frame-received-mean)也将该日志解释为心跳超时，可能来自网络质量或对端处理延迟。

本轮未见401/403、解除配对、控制流被VM明确关闭或进程崩溃的相应记录。加密检查首次失败时，监控记录为1/3且明确保留连接，随后是WebSocket心跳机制断开；不能把这次断线归因为自定义监控“检查失败一次就主动重连”。原生网关ActiveState=active、NRestarts=0。NetworkManager/内核日志查询返回无条目，这只是未取得对应事件，不能据此证明所有历史Wi-Fi时段都无异常。

当前判断：**优先排查办公室出口到IMPO公网入口（含Cloudflare节点）的传输路径，已经有独立于机器人业务代码的失败证据。** 不能仅凭45秒TTS等待断言TTS业务服务故障，也不能把这个判断升级为“IMPO云端程序已确认有bug”。TLS超时发生在VM业务访问之前，但办公室出口/运营商中间链路和公网TLS入口本身仍无法仅靠同一网络的两台客户端完全分离。

最后读取的连接状态在16:15:35完成加密检查、registered，最近重新注册16:00:17；这说明波动期间会恢复，不是持续离线。要完成归因，下一项有区分力的证据是另一条独立网络出口的同阶段对照，或由IMPO维护方结合请求编号及入口节点日志核对。关闭心跳或继续延长所有超时不能修复已经复现的TLS握手失败。

追加私有证据：`network-stages-mac.private.json`、`network-stages-robot.private.json`、`network-stages-details.private.json`、`channel-audit.private.json`；只读探测脚本为`network_stages.py`和`diagnose-channel.py`。

## 16:39官方国内中转记录与可达性复核

用户指出IMPO GitHub中已有国内中转提交，且聆思SDK已使用。本轮通过GitHub重新读取原始提交，并核对本地聆思实现，确认此前只检查Linux默认入口而遗漏了已有路线。

| 官方提交 | 行为 |
| --- | --- |
| [4e687209](https://github.com/impoai/impo-gadget-sdk/commit/4e687209d6ab968de443c6f0dbe68a251e1b08f3) | 引入深圳中继`gadget.itoy.cn:9443`；按国家选择路线，连接连续失败后临时回退直连 |
| [0b83ffb7](https://github.com/impoai/impo-gadget-sdk/commit/0b83ffb70dfbd7e1986b1e7746259335af8030f0) | 中继改为TLS字节透传，不解密业务连接 |
| [ad0e6b75](https://github.com/impoai/impo-gadget-sdk/commit/ad0e6b7527501248631569516483e4845e2e5665) | 业务TLS证书名、SNI和Host使用`gw.itoy.cn`，地区查询改为`/where?name=gw.itoy.cn`；不能继续用旧SNI或仅改域名 |

官方这组提交主要修改ESP32路由及调用方，Linux桥接不会自动继承。聆思适配见[国内连接说明](../impo-arcs-mini-firmware/docs/CHINA_ROUTE.md:3)，其中11月24日已记录云宝经国内中继注册和两轮语音验收；球球的Python网关也已有[GatewayRoute实现](../impo_devices/motutu_link.py:24)。这些历史实现不等于瑞奇已经接入。

瑞奇当前`ReachyService._session`未提供国内`GatewayRoute.connect`，仍沿用`CheckedLinkSession → MonitoredLinkSession → tolerant_connect`直连；VM目录读取/凭据刷新同样没有装入国内设备API传输适配。应同时处理WebSocket和设备API传输，不改配对身份，不重放未知命令。

16:39两台设备均仅做无凭据GET对照，保持证书链和主机名校验：

- `/where?name=gw.itoy.cn`：电脑、瑞奇均200/CN；TCP连接`gadget.itoy.cn:9443`，当时解析为39.108.110.91。
- 经过中继，TLS/SNI/Host为`gw.itoy.cn`，`/health`：电脑3/3、瑞奇3/3均200。瑞奇耗时约0.902、3.070、0.926秒。
- 同一路线的`/v1/noise`普通GET：两台设备均426 Upgrade Required；没有尝试认证、配对或替换当前控制连接。
- 直接访问`gw.itoy.cn:443`：电脑在HTTP响应阶段超时；瑞奇约6.460秒成功，返回的Cloudflare节点后缀仍为LAX。**仅把noise_host改为gw.itoy.cn并不代表使用国内中继。** 经中继本轮响应后缀为AMS，说明国内入口继续把加密字节转发到境外Cloudflare，并非把全部业务服务迁到国内。

本轮确认官方路线存在、当前基础可达，以及瑞奇没有采用该路线；尚未验证瑞奇经过国内中继的已认证Noise会话、主IMPO指令、TTS返回及长期稳定性。没有部署路线改动、重启瑞奇或发起动作/播放。

追加私有证据：`official-relay-mac.private.json`、`official-relay-robot.private.json`；脚本`probe-official-relay.py`。
