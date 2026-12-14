# 小新 EC800M IMPO 实施记录

2026-12-10；本地协议原型 0.1.0。原后台不需要修改。

## 2026-12-11 现场进度（优先于下文早期记录）

**最新状态：**逐轮自动分流已由用户实机确认：IMPO 在线设备查询、无需再唤醒的相关追问、普通故事自动回到原小新。无需切整机模式。ACK 独立 ASR 和原音频/显示协议转发已上线。此后新增 v1 只读状态扩展，刷前完整备份、两次刷后精确读回及正常启动均通过，ACK 可读真实 FSM/网络播放字段。原始录音/本地 PCM 队列尚未覆盖，完整 idle 与主动执行器仍未完成。

退出卡住及退出后连接失败已在 exit2 修正，用户确认回到“待命中”且没有连接失败。随后 v2 录音/PCM 探针未通过启动验收，已精确回退至 v1 并禁用 v2 正向包；用户断电重启后确认屏幕、原生故事和 IMPO 设备查询语音/文字恢复。首次“应诺”调用仍发生名称漏识别，重问后成功，IMPO 回答偏慢。本轮仅改云端：服务调用位置按读音识别名称、MP3 合成传输、简短回答及首音分阶段计时；route1 实测首次调用答对，但首音约 17 秒；speech1 随后收到收音/转写不完整反馈，已撤回且默认关闭。当前 input1 增加音频长度与两边识别对照，180 项回归通过；云端健康，设备、原服务与 IMPO 随后已重连，需一次唤醒及普通语句定位，问题尚未解决。本轮不再刷机。后续细节以 `XIAOXIN_EC800M_AUTOMATIC_ROUTING.md` 与 `outputs/xiaoxin-20261210/` 为准。以下为较早现场记录。

主控原 A02 的 8 MB NOR 已独立备份两次且完全一致。固定 ACK/test 网关已部署，专用产品、配对和真实协议身份均已绑定。A02 配置入口补丁已经刷入；三次独立刷后读回一致，应用区和分区表逐字节匹配预期，应用 XOR 与 ptable CRC 均通过。对比早于中间重启的快照，NV/启动记录有 39 字节变化；这两个运行记录页不在刷写目标中，其余静态区一致。

原生模式首次重启后，用户已确认语音回答和屏幕均正常。切换 IMPO 后设备取得正确配置，但停在连接状态，用户无法唤醒；尚无实机 IMPO 语音成功。已切回原生并重启，云端确认重新取得 native 配置。公网 WSS 模拟 hello 成功不能替代设备连接验收。用户随后明确设备使用主控 4G、没有连接 Wi-Fi；因此排查改为蜂窝 Mongoose 路径。Mac 不承担任何桥接或转发；未启动的 LAN 桥准备代码已移除。

原生 WS 地址由原后台返回，原注册路径保留。模式在服务端 `/var/lib/impo/bootstrap/mode.json` 控制，下次启动生效。正常复位已验证 `AT+CFUN=1,1` 返回 OK 并重新取得配置；不必每次进入 ROM。主控镜像的完整恢复仍未经硬件验证，独立 Wi-Fi/外置配置 Flash 未备份。

大块 APP 包曾出现工具报告成功但实际传输 0 KB，故最终采用三个 4 KB 应用扇区和原布局 ptable。生成实现 `impo_devices/xiaoxin_firmware.py:sector_package`，只在 RAM 表中增加扇区别名；物理表不保留别名。实际补丁及回滚包位于私有目录 `/Users/wyg/Documents/Xiaoxin-Backups/20261211-preflash/`，不可公开设备专属镜像。当前检查：65 项通过、3 项既有测试跳过、7 个子测试通过。

## 已实现

- `impo_devices/xiaoxin_gateway.py`：小智 v1 WebSocket hello/listen/abort、单设备独占、独立设备认证、自动/手动断句、真实 Opus 转 WAV、IMPO 回复转 16 kHz/60 ms Opus、UTF-8 字幕分页、旧代次取消。
- `impo_devices/xiaoxin_service.py`：小新专用状态、独立配对入口、官方 SDK 加密连接与健康命令。语音复用现有 `ImpoVoiceWorker` 的 `/chat/stream` 音频提交及 `/tts`，不复制其他设备凭据。公网监听必须配置 TLS；默认仅监听本机。
- `firmware/xiaoxin/`：SDK 无关的 C99 模式切换模块和 A02 接线说明。保留原 URL，先停止/关闭/清队列，再启动新连接；旧回调须校验代次。

目前只注册 `device.health`，不宣称手机主动播报、音量/图片下行、全时待机唤醒已经实现。网关字幕为分页近似展示，不是字级同步。发送音频成功只记 written_to_socket，不记“现场播放完成”。

## 本地运行与测试

在 `/Users/wyg/Documents/ChatGPT/Impo`：

```sh
uv venv --python 3.12 .venv-xiaoxin
uv pip install --python .venv-xiaoxin/bin/python -r requirements-xiaoxin.txt pytest
.venv-xiaoxin/bin/python -m impo_devices.xiaoxin_service check
.venv-xiaoxin/bin/python -m pytest -q tests/test_xiaoxin_gateway.py tests/test_turns.py tests/test_chat.py tests/test_reachy_dual_voice.py
```

测试包括真实本地 WebSocket 收发、实际 Opus 编解码、连续两轮、重复 stop、鉴权失败、未连接 IMPO 时拒绝、错误音频参数、打断取消、连接更换、独占，以及主机编译运行 C 路由行为。IMPO 后端在新增端到端测试中是隔离 fixture，不是真实云端。已有 chat 测试另使用真实 Noise/envelope 模拟。

本次结果：46 passed、3 skipped、7 subtests passed。3 个跳过项属于已有 Reachy native 集成测试，需设置 `REACHY_NATIVE_RUNTIME`；小新专项 11 项均执行通过。依赖检查与真实 Opus 自检通过，Python 字节码编译通过。没有完成云端配对、固件全量构建或小新实体音频验收。

## 专用身份与运行入口

取得实际固件 `Device-Id` 后再初始化。它是协议设备标识，不以 USB 的 `0000` 序列号替代。以下占位符不能原样执行：

```sh
.venv-xiaoxin/bin/python -m impo_devices.xiaoxin_service init \
  --state-dir /PRIVATE_PATH/xiaoxin --device-id VERIFIED_DEVICE_ID
.venv-xiaoxin/bin/python -m impo_devices.xiaoxin_service pair \
  --state-dir /PRIVATE_PATH/xiaoxin --product-id XIAOXIN_PRODUCT_UUID
.venv-xiaoxin/bin/python -m impo_devices.xiaoxin_service run \
  --state-dir /PRIVATE_PATH/xiaoxin --host 0.0.0.0 --port 8769 \
  --cert /PRIVATE_PATH/fullchain.pem --key /PRIVATE_PATH/privkey.pem
```

配对使用当前账户的开发者密钥，交互输入不回显，或由 `IMPO_ACCOUNT_DEVELOPER_KEY` 仅注入配对进程。网关使用 `media-token.json` 中的另一枚随机设备令牌；它不等于开发者密钥，也不把 IMPO 令牌交给固件。新目录独立，已有 identity/pairing 不重建、不借用。产品须先通过正式开发者入口创建并配置准确能力；本次未创建产品或提交配对。

设备连接路径为 `/xiaoxin/v1/`，请求头携带真实 `Device-Id` 和 `Authorization: Bearer <独立设备令牌>`。原后台请求头和服务发现配置保持原样。服务没有开放 OTA 安装接口，也不会把设备改接到新的 OTA 地址。

## 外部材料检索与当前缺口

已检索本机 Downloads/Documents/工程中的相关文件名、原仓库分支及 Releases、移远官方资源页面、精确平台/客户版本号及公开 SDK 示例。

- `leyy-xxyy` 仅 main 分支，Releases 无发布附件；公开基线 A01SV08，缺匹配 SDK 和恢复包。
- 精确 A02SV01_DTN 和 LTE01R06A17_C_SDK_A 搜索未找到可核验下载。
- 公开 `funshine/EC800M-GNSS-OPENCPU` 为其他项目和较早平台，不能作为本设备的匹配恢复包或 SDK 直接烧入。
- 移远官方论坛的 QuecOpen 资料答复要求通过当地 FAE/方案商获取，未公开发布可直接使用的匹配包。

参考：[原仓库构建说明](https://github.com/YuKeeH99/leyy-xxyy/blob/main/docs/build.md)、[官方 SDK 获取答复](https://forumschinese.quectel.com/t/topic/16605)、[公开旧平台示例](https://github.com/funshine/EC800M-GNSS-OPENCPU)。

尚缺：A02 对应产品源码、匹配 QuecOpen SDK/库与工具链、可核验恢复包、真实协议 Device-Id、专用产品/账户配对及部署地址/证书。没有读出或备份整片设备固件。本次没有进入下载模式、刷机、更改网络或原后台绑定。

下一步材料齐备后，先复现 A02 原 APP 构建，再接入路由 hook 和新模式入口，验证保留原生聊天/显示后，做 IMPO 实机语音往返、追问、打断、独立供电及回退验收。

2026-12-10 后续刷前检查：已现场保存当前主控/Wi-Fi 版本、音量和只读查询记录；通用文件导出 AT 接口返回 ERROR，尚未取得可回刷固件镜像。用户要求先备份原固件，当前禁止刷入；见[备份检查](XIAOXIN_EC800M_BACKUP.md)。


## 2026-12-11 主线更新

已从本机 A02 独立读回两份 8 MB 主 NOR，逐字节相同；详见 XIAOXIN_EC800M_BACKUP.md。改用保留原 A02 应用的连接配置入口补丁，绕过精确 SDK 的构建依赖。`xiaoxin_firmware.py` 校验真实分区表、应用头和逐字 XOR，只改变 OTA URL 数据/引用及长度校验；较长 URL 会相应更新 ptable 中的应用长度。只写 customer_app 和 ptable，不写平台、NV 或独立 Wi-Fi 芯片；原应用槽和原 ptable 回滚包已生成，尚未硬件恢复验证。

`xiaoxin_bootstrap.py` 提供配置分流：默认返回原生媒体地址，IMPO 模式返回独立媒体入口，切换于下次设备启动配置生效。原注册接口保留；自动更新版本固定为设备上报的当前版本。原 OTA 服务证书已过期，因此只为该固定上游显式配置叶证书 SHA256 固定策略，证书轮换会拒绝连接；新入口维持正常 TLS。

专用 IMPO 产品已创建、开发清单已保存、独立配对已完成；协议 Device-Id 等待修改后的原固件首次通过秘密配置路径上报后绑定，不复制其他设备的身份。用户已明确选择现有开发 ACK/test 部署，目标独立 impo-xiaoxin 和 /impo-xiaoxin/ 路径。当前 63 项测试通过、3 项既有设备测试跳过、7 个子测试通过；测试不是物理播放验收。

参考会话已独立核查同事上传的 A01/ESP32 发布资料：见 XIAOXIN_RELEASE_REFERENCE_20261210.md。主线不采用 A01 全包覆盖 A02。实际部署、刷入和声音/显示验收以各阶段实测收据为准。

## 4G 媒体兼容入口

用户确认实际通过 EC800M 的 4G 上网。公开蜂窝代码 `vn_websocket_cell.c` 调用 Mongoose；默认 `MG_TLS_NONE` 且事件回调没有初始化 TLS，故不能把 OTA 能 HTTPS 当作媒体也支持 WSS 的证明。A02 与公开 A01 不同，最终原因以实机 WS/WSS 对照连接结果为准。

ACK 上增加 `impo-xiaoxin-cellular-ws`，仅 HTTP 80 的 `/impo-xiaoxin/media/` 前缀直接转发到同一 Pod 的 HTTPS 后端；主 `impo-xiaoxin` 只绑定 HTTPS 443，order=1，避免与现有 order=2 的兜底路由冲突。HTTPS 健康入口返回 200；HTTP 配置入口仍返回 308；无有效令牌的媒体请求返回 404。现有其他服务的 Ingress 未修改。

服务默认仍要求 WSS；仅在私有 bootstrap 配置明确 `allow_legacy_cellular_ws=true` 时启用与原生一致的公网 WS 媒体兼容。此段音频和媒体路径是明文；HTTPS 配置及 IMPO 加密链路保留。原生注册和媒体链路可切回；不使用 Mac 代理。独立配对与 IMPO 身份凭据只在云端内部使用。当前镜像 `sha256:cd11133cf17d9ca48ec5781a3fa2b931d6fdf959453475b5ff880f731d9345d4`。66 项测试通过、3 项既有测试跳过、7 个子测试通过。

现场结果：2026-12-11 11:49（Asia/Shanghai），真实 4G 设备在 WS 兼容入口完成 hello，云端 `media-status=connected`、`gateway-status.media_connected=true`、`phase=ready`；IMPO link 保持 registered，通道检查成功。与此前 WSS 无媒体请求的对照结果一致。Mac 未运行任何数据桥接或转发。物理语音、显示和打断仍待实际试音，不能把 ready 当作现场播放成功。

## 首轮实机语音反馈

用户报告设备说“你好呀，我在这儿呢”。同轮云端语音操作状态 replied，回复 10 字，音频 88,880 字节，30 个 Opus 包写回，整轮约 15.8 秒（订阅 332 ms、提交确认 5034 ms、Agent 3763 ms、TTS 4858 ms，另含转码/播放发送）。已获得云端往返及用户实际听到声音的证据，未独立保存回复全文，不能声称逐字核对。屏幕显示、无再次唤醒追问及打断待验收。证据：outputs/xiaoxin-20261210/physical-voice-acceptance.json。

## 用户可用的模式切换与能力说明

新增 device.mode.get / device.mode.set(mode=native|impo)，已注册到独立云端服务。它只写入下一次启动配置，不自动重启、不修改原后台、不迁移原记忆。当前仍是 IMPO 模式，未替用户切换。用户在 IMPO 对小新说“切回原来的小新”，调用成功后断电重启，原唤醒词与原功能继续使用。想回 IMPO，在手机 IMPO 对小新说“切到 IMPO 模式”，然后重启。原生模式下不能靠原后台的语音调用新 IMPO 工具。

纠正“小新没有屏幕/喇叭”的能力说明：硬件有麦克风、扬声器、屏幕；本机工具数量不代表整个账户可用的 IMPO 能力数量。任意图片下发、音量工具、主动播报等尚未在本集成中开放，不据此否定对应硬件。公开固件 MCP 有音量及退出聊天能力，但与 A02 不同，尚未接入/实测，不提前注册。

运行镜像 sha256:c68a3be8867b3cf8ff53bcba9ce66deb5d45b18173df228d5b459c3ccdb3719e，69 项测试通过、3 项既有测试跳过、7 个子测试通过。开发清单 PUT 返回 200，但即时推送 delivery routes/updated 均为 0，因此执行本服务重新注册以加载新清单，不能把保存 200 当作已即时送达旧会话的证据。模式查询已在真实 Pod 执行，配置和最近启动均为 impo；实际语音调用切换及原生返回仍待用户操作验收。

## 最新要求：自动分流与空闲下行

用户已否定日常手动模式选择/重启。目标改为统一 ACK 接入、逐轮原生/IMPO 分流、独立只转写 ASR、常驻控制及设备真实空闲仲裁。Mac 不承担转发，原后台不修改。新要求和未完成项见 XIAOXIN_EC800M_AUTOMATIC_ROUTING.md；路由/空闲/持久下发队列核心已实现并测试，未部署。不得将当前单 IMPO 入口或旧 mode.* 工具视为目标完成。
