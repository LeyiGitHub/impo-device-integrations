# 小微网络唤醒：0.9.0

2026-11-23 后续：小微的 broker、WSS 中继、Impo任务桥和HTTPS控制已迁入现有ACK的独立 `test/impo-xiaowei`，Mac原服务已停用并禁自启，沿用当前个人Gadget、故事及账本；随后仅更新CP修复公网控制计时，正式停止及会话关闭已通过。正式短句和真实语音查询已有用户听测确认；当前部署、独立供电核验及回滚见[小微云端接入](XIAOWEI_CLOUD.md)。下方Mac/LAN依赖均为迁云前的历史条件。

2026-11-23 当前归属为用户个人 Gadgets。平台不支持原 Family 配对直接迁回；用户确认接受重新配对，并在手机 Family 中移除了旧“小微聆思盒子”。旧服务收到 unpaired、令牌撤销及重新配对要求，已删除旧凭据。随后通过原开发者账户准备并启用新的个人配对，桌面个人设备页独立显示 Connected、0.9.0、正确产品。新节点为 `impo-xiaowei-ae66d0e5a0014b858d69fb80d18ab65c`，配对 ID `23a7efef-a36e-8c00-bb0a-08735ff821ef`；物理芯片不变。服务注册、任务订阅及设备认证心跳均恢复，最终空闲；固件、网络配置、故事正文及任务/播放账本保留，旧会话传输状态另行归档。Family 历史聊天没有迁入个人。私有备份和切换证据位于 `.bridge/xiaowei-return-personal-20261123/`。下方为 11 月 20 日网络升级时点。

11 月 23 日个人 Main Chat 另提交一次只读 `device.health` 验证，标记 `personal-repair-20261123`。平台已显示确认新节点并读取健康的过程文字，但持续等待未取得最终工具回执，已请求停止等待；远端取消未独立核实，没有重复查询或发出播音/唤醒/动作。本轮完成个人配对、UI Connected、服务注册/订阅及新鲜设备心跳核对，尚未新增控制命令端到端完成验收。

2026-11-20，小微聆思盒子 `f17c0a1a5628d2ad` 已增加待机网络控制。盒子主动通过已有设备认证 HTTPS broker 交换心跳和有限的 `start` / `stop` 命令，音频继续走原小微 WSS 与官方 TTS。当前配置为 `playback.wakeup=network_https`，没有 USB 回退。原 Gadget 身份、配对、任务账本、已发布故事和 Family 归属保留。Impo 开发清单为 0.9.0 revision 2，独立 GET 全字段核对，11 条命令、4 个场景；未发布 production。

## 使用和运行条件

在小微所属的 Family 会话中，可以说“让小微说一句你好”“让小微讲已发布的故事”“停止小微”。沿用已有 `speaker.say`、`story.play`、`speaker.stop` 等命令。短句最多 80 字，活动会话默认拒绝插播；明确要求替换当前会话才使用 `interrupt=true`。健康查询区分接入服务与设备认证心跳，Connected 标记本身不能证明盒子在线。

小微可以用独立电源，无须接 Mac USB。**接入服务仍在这台 Mac 上运行，因此 Mac 必须开机、不休眠，且局域网可达。** 这不是 ACK/云端迁移，也不支持断电开机。测试 CA 和服务证书到期时间仍为 2027-02-14 17:35:11（北京时间）。

## 实机证据与边界

用户确认“已独立供电”后，本机 ADB 列表为空；盒子冷启动产生新的认证 boot 心跳。正式 Family 测试在 18:06:04 和 18:08:49 各有一笔 `speaker.say`，均为 8 字“网络唤醒测试成功”，回执为 `submitted`，设备来源 `identified_device_https`、传输 `https_outbound`，匹配当前 boot，`control_changed=true`、`cloud_tts_started=true`。两笔分别约 3.2 秒和 2.8 秒取得回执。随后认证心跳为 active=0、connected=0、uploading=0。

最初客户端 Reconnecting 期间的测试后来也被接受；恢复客户端后又提交了一条，核对账本才确认共有两笔独立请求。每笔服务端没有重试，但本轮**不能作为客户端提交全程只执行一次的验收**，不再补播。喇叭实际听感等待用户确认；云端 TTS 与设备已进入会话不等于用户听到。故事起播/停止虽共用新适配器，本轮没有新增真实故事或原生语音回归，不把短句检查扩大为全能力或长期稳定性验收。

## 实现和保护

- 固件仅在小微构建中启用 `apps/arcs-mini/network_wakeup.c`，保留原生语音。复用已有认证、CA、token broker origin；校验实际芯片、证书链、主机名及有效期，无新开放端口或密钥。
- 命令绑定随机 boot 和设备 tick，2 秒有效期，有唯一 ID、顺序及去重校验。服务端发送前消耗命令，丢响应不重新排队；只重传执行结果。断线、重启、过期或未知结果不自动重做动作。
- 独立 HTTPS 工作线程只上报状态；没有命令时不打开语音会话。最近认证心跳不超过 5 秒才视为物理在线。
- Mac 入口 `impo_devices/xiaowei_network.py` 为原 HTTPS broker 增加固定 `/v1/device/control` 路由，沿用已有 Device-Id 和逐设备 Bearer 认证。健康结果保留 `audible_effect_verified=false`。

## 写入与检查

目标板 `arcs_mini`，仅写 CP 分区 `0x600000`。本次 CP 为 3,477,968 字节，SHA256 `6a4b7b6c0ddbe498e9c1569dcfe60ee19137a00ca2bea2bb956fbee3cf464b6b`。写前完整 16 MiB 备份与原构建 CP 核对，写后独立 CP 读回逐字节一致，完整 Flash 对比确认 CP 分区以外不变。没有更新 AP、Wi-Fi、CA、资源或 boot。

固件目标构建及真实 C 命令校验器 ASAN/UBSAN 检查通过。本机 469 项测试运行成功，其中 2 项跳过；覆盖身份、重启隔离、过期、丢响应不重发、匹配结果、停止状态及 HTTP 鉴权。完整备份、回执、构建/测试日志、清单预览及独立读回保存在私有 `.bridge/xiaowei-network-20261120/`。

## 已接入设备的网络唤醒范围

这里的“唤醒”指已供电联网设备从待机开始指定行为，不是远程接通断电设备的电源。

| Gadget | 已实现的网络入口 | 运行边界 |
|---|---|---|
| 瑞奇 Reachy Mini | `reachy.wake` 机械唤醒；`reachy.voice start` 原生语音；`story.play` 起播 | 桥在机器人上，不依赖 Mac/USB；机械唤醒和开启收音是不同操作 |
| 王道长盒子 | 原生 HTTPS ACK 通道，短句和故事从空闲起播 | 0.3.6，不依赖 Mac/USB；此前有独立供电实测，本轮未重新唤醒它 |
| 小微聆思盒子 | 本次 0.9.0 HTTPS 待机控制 | 无 USB 的设备回执和云端 TTS start 已取得；仍依赖 Mac/LAN，听感另验 |
| 旧“聆思盒子”（LS26 USB 产品） | 历史上已有 Gateway 网络精确播报 | 旧试运行授权到 11 月 3 日，需复核当前授权、服务与实体在线，不能列作当前可用 |
| odie（截图中的 Gadget） | 可用的网络唤醒尚未确认 | Family 显示 Custom / Not set up；此前控制超时，Connected 不能证明控制就绪 |

Family 页面本轮确认列出 odie、旧聆思盒子、小微。瑞奇和王道长若要由该 Family 调用，还需确认归属同一个 Family；网络能力不会自动改变平台会话权限。本轮没有移动其他 Gadget。
