# 小智原生 Impo 操作与恢复说明

本任务主路线为 A，硬件依据见 [盘点](XIAOZHI_DEVICE_INVENTORY.md)，逐项结果见 [验收记录](XIAOZHI_ACCEPTANCE.md)。这是正在实施的独立设备，不能把已写适配代码或已创建产品视为语音接入完成。

## 模块与运行方式

`按键/麦克风 → 板级 I²S → 官方 impo_voice / impo_chat_session → ESP32 Wi-Fi → Impo Gateway / 设备专属 standing task → 官方 TTS / 播放器 → 板级 I²S / 扬声器`。

设备自己保存配对、Wi-Fi、音量；Impo 云端持有该设备专属会话。Mac 只用于构建、首次刷写和诊断，目标拓扑没有 Mac 常驻桥接、Mac 热点或自建 ASR/TTS。实际 Mac 关机后的新问答仍须现场验收。

官方语音层实际使用 `MIC_RATE=16000`、`DICT_RATE=24000`，通过 resampler 转换；WAV/MP3 回复也按实际采样率/声道解码转换，板侧一帧一帧输出 16 kHz。不要把旧小智输出的 24 kHz 硬套进 Impo 的 16 kHz 播放循环。原参考是两个独立32-bit LEFT I²S接口；当前0.1.2诊断版本的TX将相同mono样本发到左右两个32-bit槽，RX仍为mono LEFT，转换为官方音频层的 16-bit stereo 缓冲；stereo 的两个槽复制同一个物理麦克风样本，不宣称双麦。

会话复用官方 request/message/parent/session generation、取消与回复过滤机制，不接工程现有 Python LS26 `TurnReducer` 或桌面主聊天。源码已检查父消息关联、取消后 generation 隔离及实际重采样，但网络断开、晚到结果、重复触发与停止的真实行为仍须按验收集复测。连接可重连；接受状态未知的语音和有副作用命令不能靠重新提交制造“成功”。实机暴露官方 SAVE_NOTES 会在 HTTP403 后重投旧录音，故增加 `IMPO_VOICE_SAVE_NOTES` 配置并仅在本设备关闭：离线或失败录音不排队，不会在重连后自动重投；其他板型默认行为保留。

## 目录与身份

- 可审阅源码：`firmware/xiaozhi/`。原根仓库没有首个 commit，不能建立普通 worktree；采用独立目录，官方 SDK 的隔离 clone 使用 `codex/xiaozhi-xingzhi-cube` 分支。
- 隔离 SDK：`.impo-devices/xiaozhi/impo-gadget-sdk`，固定 `f554294432dc0af7c5aadbbfa916e5b212f5503c`。不修改原 vendor。
- 私有工具/日志/原固件：`.impo-devices/xiaozhi/{tooling,evidence}`，不提交。
- 独立产品：`4ba7fbe0-0595-42fa-a61e-b60a367e26ab`，`Xiaozhi Xingzhi Cube 1.54`。已由正式开发者 API 创建，原 LS26 产品未更改。
- 账号级 key 只用于管理本人产品；它不是 LS26 device token，也不写入 ESP32。ESP32 必须由本人手机产生全新的独立配对。已由本人 iPhone 完成独立配对，Gadget pairing ID `b680b282-2529-492f-aac8-c9cce260b340`，node `homelink-ba26f4`；App 显示 `Xiaozhi Xingzhi Cube 1.54 · Custom`，独立会话可打开。
- custom product 的 owner 必须与手机配对账号一致。保留官方硬件派生 node 身份，不复制 LS26、Reachy、摩突突或桌面身份。
- `manifest.dev.json` 已推送为本产品 **dev revision 1**，随后正式 API 拉回，7 个命令和全部 manifest 字段与本地一致；未发布 production。只列 health、文字显示和已实现的 speaker 命令。音量参数是官方 **`percent` 0–100**，与工程 LS26 provider 的 `volume` 参数不同。

## 小智角色与语音设置（2026-11-03）

用户授权调整小智人设及声音、响应速度。仅本设备独立产品的 `manifest.dev.json` 已改为 dev revision 2：温暖、有好奇心、自然中文；普通问答直接回答、一至三句；故事默认约120–180汉字，用户明确长度优先。保留独立身份/设备路由、不重投未知输入、不把fetching当出声、不重复speaker.say等规则。新增两个scenarios，7条commands及events均与revision1一致。

通过官方开发者helper先拉回revision1、预览新指令、推送一次dev更新，再独立GET比对所有字段；平台delivery为routes=1、updated=1、failed=0。证据 `persona-before/preview/push-intent/push-response/readback-01.json`，只涉及产品4ba7fbe0-0595-42fa-a61e-b60a367e26ab。未发布production；既有设备会话中的实际角色回答仍须单独验证。

当前官方设备 `POST /tts` 请求仅包含text，manifest正式schema也未提供voice、style、rate等字段；在已核查接口里没有可用的设备音色/语速配置。文案口吻变化不算TTS音色已改变。需要Impo提供受支持的设备语音参数或服务端配置入口后，才能真实更换音色；不猜测参数，不另启收费TTS，也不改变I²S采样率来冒充调音色。

0.1.5的延迟修复：仅Cube的主Link使用可增量恢复的WS接收器，遇到TLS WANT立即返回，每次最多8次读取/8192字节，使取消和录音上传有调度机会；完整音频帧才交给Noise解析，保留15秒组帧deadline，重连清理半包。语音任务每轮最多发送一块便笺，允许处理END/CANCEL和回包；队列等待超过200ms只记录stream/字节数/耗时，不记录录音内容。仍沿用官方会话和message_done后TTS机制；这不是全双工、自然语音打断或端到端实时语音已经通过。实际写入和速度结果以验收记录为准。

回退本次改动时，角色配置与设备应用分开处理：角色原稿保存在私有 `persona-before-01.json` 的本产品dev manifest中；先重新pull确认没有更新的用户修改，保留现有commands/events，再preview并push恢复角色字段，生成新的dev revision，不删除产品或重新配对。应用回退使用已封存且曾验证的 `cube154-0.1.4-02/impo-gadget.bin`，按本文精确MAC、端口独占、备份及hash门禁，仅写0x20000；不写回旧分区表或清除NVS05。回退并未在实机执行。当前云端角色revision2与0.1.4应用也属于独立配置，不因回退应用自动恢复旧角色。


### 手机文字播放与按键回复的入口区别（dev revision3）

按键语音创建设备活动轮次，关联回复由固件自动请求TTS；空闲时收到手机会话的普通文字回复，不自动出声。手机要让设备讲故事/朗读/说话，需由Agent调用一次speaker.say；不能只在App输出故事文字。revision3补充了此规则和独立scenario，保留PTT禁止重复speaker.say、只操作本设备、未知接受状态不重试。手机显式只要文字时不播放。此调整属于产品指令，无须刷写0.1.5；云端preview/push/readback通过，实物结果按验收记录确认。

## 构建

官方支持 ESP-IDF **v6.0.1**，tag 对应 commit `8c19b156084a0753687347cca1f5355782893533`。当前原小智使用 v6.1 不能证明 Impo 可以用它构建；本机另有旧 5.5.2，也不拿它替代目标 IDF。下载、工具安装和编译结果以验收记录为准。

在工程根目录应用可重复的 board port：

```sh
python3 firmware/xiaozhi/install_port.py \
  --sdk .impo-devices/xiaozhi/impo-gadget-sdk
```

脚本校验固定 SDK HEAD；已有不同内容拒绝覆盖。集成 patch 另对本板短路摄像头依赖判断：当前 esp-idf-kconfig3.14 会省略未启用的内部 CAMERA_DVP，直接引用会让 component manager 反复要求重配。本板使用稳定 board ID 明确排除，无摄像头注册，也不改变其他 board 的原分支。它只应用本板的集成 patch、复制本板源码和 overlay，不接触硬件。`integration.patch` 更新 board 选择、源文件、LVGL 依赖规则、工具别名和 SDK 文档。

激活已验证的 IDF 6.0.1 后：

```sh
cd .impo-devices/xiaozhi/impo-gadget-sdk/esp32
tools/impo/board.sh build cube154
```

本机已有隔离工具时，可从工程根运行 `bash firmware/xiaozhi/build-local.sh`：固定 IDF/编译器和当前 `PROJECT_VER=0.1.5`，只构建并执行配置门禁，不访问串口。IDF 从官方 tag archive 解包；脚本用 Git ceiling 隔离父目录尚无 commit 的仓库，让 IDF 按 version.cmake 报版本，不伪造上游 Git commit。

目标目录为 `build-impo-xingzhi-cube-154-ml307/`；helper 会清理**这份隔离 SDK**的共享 managed components，不能把它指向既有 LS26 vendor。不要并行构建这份 clone 的其他板型。overlay 内产品 UUID 不是秘密；Wi-Fi、账号 key、device tokens 不进入 overlay 或 Git。

回工程根目录进行生成配置/镜像门禁：

```sh
python3 firmware/xiaozhi/verify_build.py \
  .impo-devices/xiaozhi/impo-gadget-sdk/esp32/build-impo-xingzhi-cube-154-ml307
```

门禁核对 S3、octal PSRAM、16 MiB Flash、正确 board/product、4 MiB app slot 余量，以及关闭 Secure Boot、Flash/NVS encryption、eFuse pairing、OTA 和 tunnel。SDK 开发签名仍可使用，它与启用硬件 Secure Boot 不同。门禁通过仅证明构建配置，不证明实物通过。

主机验证：

```sh
cc -std=c11 -Wall -Wextra -Werror -fsanitize=undefined,address \
  firmware/xiaozhi/test_cube_pcm.c -lm -o .impo-devices/xiaozhi/tooling/test_cube_pcm
.impo-devices/xiaozhi/tooling/test_cube_pcm
```

在 IDF/下载依赖就绪后，按 SDK 指令运行 `python3 -m unittest discover -s tests -p 'test_*.py'`。报告必须保留失败和 skipped 数，不能把主机 PCM 测试当作麦克风/声卡验收。

本次目标构建及配置门禁通过（`target-build-06.log`）。镜像 2,953,216 bytes，4 MiB app slot 余量约 29.6%；SHA256 `f4f7b3137a41b149e492aa0d9ce65956625f7e3b319240e6a2f248bdba16a927`。完整 SDK 主机套件最终共 229 项：228 通过、1 skipped。`dependencies.lock` 和 `requirements-idf.lock` 保存本次依赖版本；主机 CMake 实际使用 4.4.4，目标编译器为 esp-15.2.0_20251204。

## 写入前与恢复

本设备 ROM 读取和自动进入下载模式已实际成功；原 16 MiB 全片备份已用 ROM digest 校验。恢复写入尚未演练。若设备离线、标识不符、备份 checksum 不符、加密状态变化或目标构建未通过，停止写入相关步骤，继续其他可做工作。

首次迁移会覆盖当前小智/Xiaowei 固件行为。**原分区表在 0x8000，Impo 在 0x10000；不能套用 SDK“保留 NVS”的同固件升级说法。** 原配置/资源不能直接当作 Impo 配置使用；恢复应使用本设备完整 16 MiB 镜像，不能只刷 app。备份包含敏感配置，必须留在私有目录。

下列是检查与恢复命令说明。**本次已完成首次目标写入及写入 hash 校验**，未执行全盘擦除、未写 eFuse；恢复写入未演练。端口每次重新枚举；先对照私有 manifest 的 MAC，`303a:1001` 或某个 usbmodem 端口本身不够。示例中的端口须替换为当前精确匹配 MAC 的端口：

```sh
.impo-devices/xiaozhi/tooling/venv/bin/python -m esptool \
  -p /dev/cu.usbmodem1101 --no-stub read-mac
.impo-devices/xiaozhi/tooling/venv/bin/python -m esptool \
  -p /dev/cu.usbmodem1101 --no-stub get-security-info
shasum -a 256 .impo-devices/xiaozhi/evidence/original-flash-03.bin
```

恢复仅在确定要回到原固件时进行，预期 SHA256 为盘点文档所列值；无须单独全盘 erase，不执行任何 eFuse 命令：

```sh
.impo-devices/xiaozhi/tooling/venv/bin/python -m esptool \
  --chip esp32s3 -p /dev/cu.usbmodem1101 -b 115200 --no-stub \
  write-flash --flash-mode keep --flash-freq keep --flash-size keep \
  0 .impo-devices/xiaozhi/evidence/original-flash-03.bin
.impo-devices/xiaozhi/tooling/venv/bin/python -m esptool \
  --chip esp32s3 -p /dev/cu.usbmodem1101 --no-stub verify-flash \
  0 .impo-devices/xiaozhi/evidence/original-flash-03.bin
```

写后捕获启动，确认回到 `xiaozhi 2.5.3`、相同 SKU、无 panic/重启循环，并核对原设置及听音。USB 自动下载此前已成功；如果不再能进入，不猜测实体按键位置或短接未知管脚，需要补充可定位的 BOOT/EN 资料后再操作。

目标写入包已从门禁通过的构建目录封存于私有 `releases/cube154-0.1.0-01/`，含 `flash_args`、4 个镜像及逐文件 SHA256。偏移为 bootloader `0x0`、分区表 `0x10000`、初始 OTA 数据 `0x1d000`、app `0x20000`。实际写入前重新核对 MAC `30:ed:a0:ba:26:f4`、ROM 安全状态、完整原备份和全部目标 SHA；ROM/no-stub/115200 单次写入成功，各段 hash 均通过。首次启动日志确认 impo-gadget0.1.0、IDF6.0.1、8 MiB PSRAM、240×240 UI、16 kHz 音频和 BLE 广播；尚未据此确认屏幕实物显示或实际出声。

## 配对、基础控制与真实问答

### 更换 Wi-Fi，保留既有绑定

已有Impo绑定时，可在Mac终端运行 `firmware/xiaozhi/configure-wifi.command`，交互输入新的2.4GHz SSID和密码。密码不回显、不作为shell参数或写入本机文件，勿在聊天中发送。工具仅打开MAC `30:ed:a0:ba:26:f4` 的USB串口，先读回paired状态，然后使用本版已核验的 `wifi.ssid`、`wifi.pass`、`wifi.connect` 命令，逐步读回确认，最后检查目标SSID连接与Impo Online。只读诊断用 `--status`。串口有其他读者时先关闭该读者，工具不会争抢串口或自动重发结果未知的写入。

不需要刷机或Reset pairing。菜单里的Wi-Fi项是开关，Reset pairing会同时忘记Wi-Fi和绑定，不能把它作为保留身份的换网步骤。2026-11-05实机只读确认固件0.1.5、paired=true、wifi=not_nearby、Link=Error；配置工具已在此设备读回状态，新的SSID/密码尚待用户在本机输入，未宣称换网完成。

2026-11-05 后续换网实测：用户授权连接 YXCJ，使用上述串口命令逐项确认后，首次出现握手超时204/连接失败205，固件曾自动回退尝试已保存网络；随后自动连接 YXCJ 成功，持续读回 connected、IP `192.168.31.196`、paired=true。Wi-Fi 换网已完成，未刷机、未清除绑定。Impo 尚停留 Connecting；观察到 vm_api 的 HTTP 401 以及请求超时/重试，尚未确认刷新凭据的最终结果，不能把 Wi-Fi 已连接写成 Impo 在线或语音恢复。未向设备发送问答/播报，未改 LS26 或其他设备；密码不写入本文。

后续恢复调查：精确 MAC 核验后通过 ROM read-mac/hard-reset 执行一次保留配置的重启（无 Flash 写入），设备自动连回 YXCJ，paired=true。启动后 VM fetch 返回401，官方逻辑进入 refresh-token 刷新；该请求持续出现 HTTPS 建连超时及 `MBEDTLS_ERR_SSL_CONN_EOF (-0x7280)`，尚未观察到刷新成功或最终拒绝。因此401不能单独证明绑定被撤销；未改凭据、未重新配对。Mac（不同网段172.16.10.x）对 `https://gadgets.impo.ai` 的独立无凭据请求收到HTTP404、TLS约1.06秒；不将不同网络的结果当成YXCJ可达证据。已请求用户以iPhone仅使用YXCJ测试同域名。脱敏设备诊断保存在私有 `evidence/network-recovery-20261105-01.jsonl`。

用户反馈上述iPhone同网测试“一直加载、超时”。YXCJ下第二终端也不能正常访问该服务，支持该网络至Impo的访问路径异常，不再仅归因小智固件或凭据；尚未确定是DNS、路由、过滤或上游链路。下一验证为可访问Impo的另一2.4GHz网络（可用iPhone蜂窝个人热点并开启最大兼容性），通过既有USB工具换网后读回Online，再做一轮真实按键问答。未实施路由器/DNS修改，也未验证4G模块联网。

2026-11-05 13:36 最新读回：在用户上述反馈后再次读取，设备已自行恢复YXCJ/Impo Online；13:36:34、:39、:44三次状态均connected、paired=true、Online，IP仍为192.168.31.196，RSSI约-66至-68。未再换网、刷机或修改凭据，具体恢复时点/刷新成功回执未采集，不能确认唯一恢复原因；先前超时是历史故障，不能继续写成当前持续不可达。暂缓换热点，启动私有 `network-voice-retest-20261105-01.log` 被动采集，等待真实按键问答/听音复验；长期稳定性未验收。

13:38–13:39真实PTT复验失败，request `impo-9a9d77dd-3738a854`、stream18：recorded5.10s，上传本地队列8192字节等待5004ms后accepted=0，显示LOST CONNECTION TO IMPO；约9.5秒后ws_send_binary失败，session ending显示rx idle111s。期间Wi-Fi up、旧WS连接标志仍up，故Online仅是当时连接标志，未证明及时双向可用。本轮没有云端输入确认，整轮是否部分接受未知，不盲目重发。换另一网络验证前不推断唯一固件根因；官方现有keepalive为60秒空闲时ping，last_rx_us只记录到结束日志，可能存在失效连接发现不及时的问题，尚未修改或声称修复。已停止该被动采集以释放USB配置工具。

### 首次配对与验收

编译/写入/启动成功后，集中需要用户一次现场配合：

1. 设备接自身可用的 Wi-Fi。本人 iPhone Impo 的实际入口为 **Gadgets → 添加/Set up a gadget → ImpoGadget-BA26F4**；本次界面没有 Devices 或 Developer mode，已直接发现并完成加密 BLE 配对。SDK 文档的旧路径不可当作当前 UI 的前置条件。官方社区配对要求实际按键确认；本设备 button GPIO0 对应的实体键需现场核对，不能根据照片推断。账号必须是上述产品 owner；不索要聊天中的 token/Wi-Fi 密码。
2. 从本设备独立 Gadget 查询一次真实 `device.health`，保存 node/session/invoke；再显示 `IMPO CUBE TEST`，初始音量 25%，播放一次 beep/“连接成功”，分别记录机器状态和用户实际看见/听到。
3. 采用官方按住说话、松开提交的半双工。按键菜单沿用官方非触屏三键：BOOT 说话/菜单选择，Vol+ 打开菜单/向下，Vol− 向上。音量可从菜单及 `speaker.set_volume(percent)` 控制，实体按键功能改变应向用户说明。
4. 按验收文档做十轮。5 轮 Mac 关机问答必须在独立电源、设备自身 Wi-Fi 和手机无持续中转的条件下**新发起**；云端任务可由手机查看，听测/视频另行记录，Mac 恢复后补读关联日志。

不得把 `speaker.say=fetching`、`speaker.status=idle`、`link.result ok` 或 UI 的 Spoken aloud 标签写成实际播完。设备侧 generation/request/message 证据与人工出声/完整性证据分别记录。首期不宣称连续监听、AEC、全双工或自然语音打断。

## 首次现场失败与诊断更新

0.1.0 已真实配对、联网、显示正常，云端 device.health 正常、speaker.status 读到 speaker_on=true/volume80；health 的 usb_power=false 来自本板未实现供电检测，不能推断未插 USB。用户从其 Impo 主聊天自行发起的一次 speaker.say 已在设备解码 24 kHz mono WAV，但用户明确完全未听到，记为播放失败，非语音验收。另有约0.6/0.7秒短录音的 `/chat/stream` 返回 HTTP403，官方保存录音重投也失败。手机里的手工/手机录音会话不计为设备按键输入。

0.1.1 诊断构建已通过，SHA256 `222b2dc950e691082afaaea4c2af752b3a653db62756af857b22cfbe4c2892bc`；关闭自动保存重投、增加板级非零 PCM/I²S 错误、控制台初始化及语音 request ID 日志。先私有备份已配对 NVS（0x11000/0xc000），再仅更新 app0x20000，写入 hash 通过；等待启动/听测复核。首版镜像和全部失败日志保留。

0.1.2 历史镜像 SHA256 `e29061e56612b58267d6f36ed072d42fcf903b0573b28e9536b2ea2febc87f03`，完整主机回归228通过/1 skipped。仅app写入并校验通过，云端health确认版本0.1.2、正确node和产品。保存新配对NVS后更新，未重置配对。新增 `test_cube_speaker.py`、`test_cube_http_error.py` 是对实际生产函数的主机harness；`capture_serial.py` 只打开精确MAC进行被动捕获，输出私有0600日志，支持断开后精确设备重连。

0.1.2 的一次音量50写入遭遇云端device_disconnected，未重发；独立USB实际读回50后，已只触发一次本地内置MP3（3.67秒），不经过云端、不算按键问答，13:36按用户请求复播后确认清晰出声；随后70%复播用户确认更响且为英文语音。原镜像机器码确认原输出24kHz，当前双槽16kHz有真实本地出声证据，尾音/变速/真实首音时延仍须单独验证。原固件恢复和已配对Impo配置恢复分别使用原全片备份、最新私有NVS备份与对应封存包，禁止交叉当作同一分区布局。

## 0.1.3 注册连接复用诊断

0.1.2新按键录音3.88秒仍收到空正文HTTP403。源码核对发现完整UI模块另建Noise连接，注册发生在主Link；低内存官方模块已经使用 `impo_link_req_*`。0.1.3仅针对本Cube将完整UI语音的订阅、提交及TTS接到同一官方请求接口，等待主Link的注册ack，沿用原输入/回复关联、解码、状态机。不新增身份、凭据或主会话路由，不重交未知输入。该差异是修复假设，是否解决403以真实复测为准。

新增 `cube_link_rx.h`：Link回调只复制到有界PSRAM队列，语音任务处理回包；流slot使用generation cookie，取消后旧结果丢弃，队列溢出/分配失败使本次语音连接失败而非静默丢音。主Link仅Cube扩至64KiB接收scratch及6条请求流，发包限制8KiB；主连接维护keepalive/凭据和重连。新增 `test_cube_link_rx.py` 验证复制所有权、旧轮次、并发取消、断连、OOM及队列/字节上限，ASan/UBSan通过；HTTP错误harness复测通过。SDK完整回归228通过/1 skipped（第一次本轮运行漏配主机CMake导致7项环境错误，补齐PATH后229项重跑通过）。

当前封存应用0.1.3 SHA256 `9b864e7b74810b0dc22787e85be5a84eb9a117664eeff0434bc170a2602356b4`，2887680字节。更新前另备份paired NVS03。第一次写入受误开的串口读者干扰而部分中断，立即关闭读者、重新ROM核对MAC/安全状态，再单次写同一封存应用，hash通过。未写NVS/bootloader/分区表/eFuse，未全盘擦除。首次自动重置后未取得运行日志，追加一次受控 `esptool run` 后读回版本0.1.3、paired/Online/70，日志确认registered Link订阅启动。诊断重置不计冷启动验收。`capture_serial.py`现在发现其他进程占用目标端口时等待，不与ROM工具并发。

## 按键打断与会话边界

0.1.3存在speaker.say播放循环不处理按键的已证实缺陷。0.1.4修复的目标流程：故事播放→按住原说话键/BOOT→停止当前声音及其TTS流、旧回包失效→屏幕STOPPING PLAYBACK后LISTENING→说新问题→松键→设备独立Gadget会话处理并播放新回复。短按停止但不提交过短录音；不自动恢复旧故事。此为按键半双工切换，不能称自然语音打断/AEC/全双工已实现。

若故事是在桌面主聊天生成后通过speaker.say播放，它的文本上下文未必在设备的Gadget会话；设备按键仍进入自己的专属会话，不擅自写入或继承主聊天。要围绕故事连续追问，应从小智Gadget会话或设备按键发起故事。停止当前播放也不等同于取消另一个聊天中正在运行的整个云端Agent任务。
