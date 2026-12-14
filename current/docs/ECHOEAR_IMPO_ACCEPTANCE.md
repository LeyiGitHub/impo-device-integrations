# EchoEar-2ST Impo 接入记录（2026-12-03）

目标 MAC `3c:dc:75:f9:96:58`，串口 `/dev/cu.usbmodem1101`，USB `303a:1001`。原启动日志确认 `echoear-2st` / xiaozhi 2.2.6 / ESP-IDF 5.5.2。用户选择设备直连。

- 原始整机 16 MiB 备份已完成，独立 ROM digest 校验通过。stub/460800 首次读取在约 299 KiB 断流，切换 ROM/115200 后完成。私有备份在 `.impo-devices/echoear/evidence/before-full-flash-rom.bin`，恢复须全片恢复，不仅恢复 app。
- ESP-IDF 6.0.1 目标构建通过；SDK 固定 `90d1fbd5939f00eadd3f867d9cf7c15f779a7065`。应用 3,084,288 字节，4MiB 分区剩余约 26.46%。Secure Boot、Flash/NVS 加密、eFuse 配对认证、自动 OTA、LAN tunnel 均关闭；开发软件签名开启，不写 eFuse。
- 初轮主机检查因 PATH 缺少 CMake 和新增本板 product 注册分支的静态契约预期失败；补齐环境并更新该契约后，运行261项，260项通过，1项跳过。原样日志 `tests.log` 和修正后 `tests-fixed.log` 均保留。
- 独立产品 `6eec17ec-e9cc-4c44-967a-b7caab290207` / Xiaozhi EchoEar 2ST，dev revision 1，全字段独立 GET 匹配本地 manifest。未发布 production。网络故障后先 GET 确认，再继续；没有重复创建产品。
- 首次写入 bootloader、分区表、新空 NVS、otadata 与 0.1.0 app，完成各段写入校验和随后独立 ROM digest 校验。已刷入 app SHA256 `0157a6b282557344b462c79c4794a25cbe337d05bc923e8f6b7ed683673f366b`。后续复现构建改变构建时间戳和签名，因此当前 build 目录二进制 hash 不代表已刷入镜像；私有 `build-verified.json`、首次启动编译时间 14:30:35 和独立校验日志标记实机版本。
- 首次启动：`homelink-f99658` / `ImpoGadget-F99658`，板名 EchoEar-2ST，固件 0.1.0，8MiB PSRAM。ST77916 初始化、CST816S ID181、360×360 UI、ES8311 和 ES7210 MIC1/MIC2 两通道 16kHz 均成功；音频自检有非零采样。20秒观察窗口无 panic/重启循环。

当前仍为 **未配对**：日志 `setup=advertising wifi=down ws=down`。需要本人手机 Impo → Gadgets → 添加设备，选择 `ImpoGadget-F99658`，物理确认并配置 Wi-Fi。首次启动只证明驱动和配对入口，不证明已加入账号、在线或实际出声。原小智唤醒词未移植，目前按键语音。

待验：手机账号配对、Wi-Fi/Impo Online、实际屏幕/触摸体验、按键语音完整问答、App 文字触发播报、停止与重新连接、Mac断开后独立供电新问答。长稳和音质仍待验证。完整原始日志仅在私有目录保留。

源码、复现构建与恢复说明见 [firmware/echoear](../firmware/echoear/README.md)。

## 2026-12-03 Wi-Fi 补充

用户反馈 SDK 界面无法联网，授权使用 Mac 保存的 YXCJ 或 JH-AI-303。初始只读状态为 JH-AI-303/failed、无IP、未配对；未确定该失败根因。通过 macOS Keychain 在进程内读取 YXCJ 密码，沿用设备现有 wifi.ssid/wifi.pass/wifi.connect 控制台接口逐步确认；密码不显示、不写证据文件。YXCJ 成功 DHCP，独立状态读回 connected，IP 192.168.31.251，RSSI -49dBm。未重刷、未复位、未修改配对。Impo 仍为 Ready to pair / paired=false，Wi-Fi 成功不代表账号绑定或语音验收。

## 0.1.1 触摸配对确认修复

用户确认机身只有一个开关键，按该键也未完成配对。0.1.0 的 SDK 确认逻辑仅监听 GPIO0 BOOT，屏幕 Press button 卡片没有触摸处理；没有证据说明机身开关键连接到哪个 GPIO，不继续要求用户操作不可见的 BOOT。

0.1.1 仅为 EchoEar 新增 Tap screen 配对提示与卡片短触事件。LVGL 回调只排队；输入任务复查当前处于确认状态，再调用 SDK 原有 `app_confirm_pairing_press` 路径，不绕过 BLE 当前会话验证。显示 BLE 配对码时卡片不可点击；请求过期、普通待机及已在线时点击不确认。实体按键原映射保持，未凭猜测改 GPIO。

实际 C 队列测试通过：无请求不生效、UI 不直接发送、重复点击合并、过期点击丢弃、失败不报告确认、已在线不触发。SDK 运行261项检查，260通过、1跳过。ESP-IDF 6.0.1 构建通过，应用 3,084,288 字节（4MiB分区余26.46%）。新镜像 SHA256 `787e095c7ac52117bd23be531d6696b4877f20ae678db38ed5158faa597066fe`，本机封存在私有 `releases/0.1.1/`。

更新前保存当前 NVS；另读取实际运行的0.1.0应用，与首次刷入并独立校验的 SHA256 一致。仅刷0x20000应用区，NVS/Wi-Fi/配对分区不写入。写入后的独立ROM摘要、NVS不变校验、首次启动与手机触摸结果按后续记录分别确认。

0.1.1 部署后：独立 ROM digest 验证应用匹配封存镜像；0x11000/0xC000 NVS 与更新前备份摘要一致。受控 USB 重置后读回版本0.1.1、板名EchoEar-2ST、360×360 UI及双通道音频 ready，未见 panic。随后独立状态确认 YXCJ/connected、IP192.168.31.251；配对尚在等待本人手机操作。已向用户说明改为触摸 Tap screen 卡片，实际点击和账号在线须继续观察。

## 配对成功与命名

用户确认已连接后，独立串口读回0.1.1、YXCJ connected、paired=true、Online；账号配对与在线已确认。用户选择名字“小喵”。设备控制台 `name=小喵` 返回 `name: ok`，按实现已持久保存显示名并触发重注册；status.name字段来自BLE广播名，仍为ImpoGadget-F99658，不能将该字段误当作显示名读回。云端人设及唤醒词进展继续分别记录。0.1.1尚未加载唤醒模型，不将取名视为唤醒已生效。

“小喵”云端人设已 preview、更新 dev revision2，并独立GET全字段匹配；仅修改自我介绍中的名称，命令/事件/场景与minFirmware保持。当前唤醒词在等待用户选择：已有模型“你好喵伴”，或确认定制“你好小喵/小喵小喵”。未更换固件或声称唤醒生效。

## 喵伴 / 你好喵伴（0.1.2）

用户最终选择“喵伴”，唤醒词“你好喵伴”。设备显示名控制台返回name: ok，随后从更新前NVS独立解析display_name=喵伴；云端人设dev revision3全字段读回匹配。首次唤醒候选应用a52adbe4与模型已写入并经独立ROM摘要校验，NVS保持；启动后WakeNet创建成功，但后续初始化返回ESP_ERR_NO_MEM，计数为0。设备仍可Online；该候选不能计为唤醒通过。

修正候选将LCD两块绘图缓冲由12行降为4行，释放约11.5KB内部RAM，并增加任务分配前的内部RAM与最大块日志。保留16KB独立内部任务栈、有界PSRAM采样队列及原SDK单一麦克风读者。实际是否完成初始化、连续推理和声学唤醒，以后续日志为准。

0.1.2 内存修正实机结果：应用 SHA256 `48de41d6b4950d6d2c396cda91b44804f81b08c9245e426d10ad26091317721e`，封存在 `releases/0.1.2-memory1/`；仅更新app，随后独立ROM验证app与最新NVS，NVS不变。启动模型初始化前内部RAM30275字节、最大块28672，16KB内部推理栈成功创建；`wn9_nihaomiaoban_tts2`、512样本、ready=true。圆屏UI、双通道音频、YXCJ与原配对恢复，Online。

声学试验1（Mac Tingting播放“你好喵伴”，随后“三加四等于几”）：t=38710ms识别，38712ms PTT down，42446ms自动PTT up，录音4.18秒。该轮在接收加密数据时出现 `inbound frame: UNAUTHENTICATED`，未取得chat提交ACK，随后连接恢复。源码表明它来自Noise/AES-GCM接收校验失败（PSA_ERROR_INVALID_SIGNATURE映射），不是已证实的账号/HTTP鉴权拒绝；根因未确定，不自动重投原问题。

声学试验2（独立新问题“你好喵伴，八减三等于几”）：t=203514ms识别、203516ms PTT down、205472ms自动PTT up；录音2.10秒。chat提交ACK的user message `94002020-700d-4a01-b9f1-a0b729e01b48`；回复 `f70cc58f-e6c5-4a2c-8a22-9f376cf4ff4c` 完成，11字符，随后/tts及音频输出。首次回复音频在录音结束后约7.56秒，输出1.18秒PCM，turn done。记录证明声学唤醒、录音端点、云端回复和设备输出链路走通；未采集扬声器的独立声学回录，回复具体内容与用户听感未独立确认。

最终独立状态：0.1.2、YXCJ connected、paired=true、Online、chat Connected；推理8346次尝试/8346次完成、队列丢弃0，同一启动运行。当前不是长期稳定验收；首轮Noise校验错误保留为待查事项。播放中唤醒/打断不支持，普通空闲可喊“你好喵伴”。

云端说明同步完成：新增minFirmware0.1.2的dev revision1，保留0.1.0人设与全部commands/events/scenarios；只在新版本说明“你好喵伴”唤醒、静音结束与播放中不识别的边界。preview、写入及独立GET全字段匹配，本地文件 `firmware/echoear/manifest.0.1.2.dev.json`。首次发布遇到TLS传输错误，先GET确认状态再继续，没有盲目重复发布。未发布production。

## 0.1.3 喵伴语音和小米蓝牙接收（2026-12-08）

这台 EchoEar-2ST 的应用分区经 ROM 写后校验，原有配对数据和唤醒模型保留。播放“你好喵伴”后，设备完成唤醒、录音和云端问答，整轮 13.7 秒，设备记录 4.34 秒回复音频。在回复期间，设备还转发了一次目标温湿度计的广播。扬声器听感及长期稳定性待现场确认。

HA 原生 Xiaomi BLE 已登记 `Temperature/Humidity Sensor 91E1 (LYWSD03MMC)`。12:27 从喵伴收到该设备的加密 MiBeacon 广播（帧控制字 0x5858，信号 −55 dBm），并打开小米账号或手动绑定密钥的认证菜单。采集路径为温湿度计 → 喵伴 → 局域网 → HA；Mac 仅用于测试。此时 HA 仍未生成有数值的温度或湿度实体。完成设备密钥认证后需复查两项实体的读数和更新时间。

米家扫码授权完成，HA 原生 Xiaomi BLE 使用这台温湿度计的绑定密钥验证通过。设备登记 ID 为 `e9b447884c5a4f6907e42cd5f4798221`。同一配置条目下实测温度 24.4 °C（北京时间 13:01:29）和相对湿度 34%（13:11:29），两项通过独立广播更新。
