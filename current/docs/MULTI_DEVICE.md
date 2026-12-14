# Impo 多设备实施与启动

2026-11-02。新代码独立于既有 Reachy Mini。先保持现有入口可用；未改 Reachy 授权、设备条目、固件、服务和私有 `.bridge/` 状态。完整审计见 [Impo 协议](IMPO_PROTOCOL_AUDIT.md)、[实际设备服务](DEVICE_SERVICE_AUDIT.md)。实机进展单独见 [ACCEPTANCE.md](ACCEPTANCE.md)。

后续用户接上实际盒子后，已新增有限本地 USB 路线，直接读取真实芯片/固件和配置，当前 USB 配置已准备；见 [USB_LS26_VALIDATION.md](USB_LS26_VALIDATION.md)。它不依赖云管理 API。用户重启后 USB 已恢复，真实桌面 Impo 已完成80→75及新 shell 独立 KV 读回；现场声音变化待确认。以下 LifeLike 路线继续保留。

## 路线与当前交付

| 设备 | 候选路线 | 已确认 | 缺口 | 本次选择与依据 |
|---|---|---|---|---|
| Arcs Mini | A 官方 ARCS 固件、B 当前 LifeLike、C 轻网关 | 当前 Gateway `dev_v2` 源码；LS26 源码有音量/停止；测试网关严格 TLS 可达 | 当前真机 ID/账号/已安装固件/在线会话、受保护网关访问；无精确文本播报入口 | 先 B：复用现有连接，开发验证使用已存在的回环诊断 API；正式常驻仍需窄化的内部控制 API。避免先改未知板级固件 |
| ESP32-S3 | A/C；B 取决于现有固件 | 仅芯片系列来自用户说明 | 板型、PCB、Flash/PSRAM、音频、引脚、BSP、固件和恢复 | 资料齐后再选；没有选择烧录文件 |
| 摩突突 | B 当前服务优先核实，A/C 备选 | 用户说明使用聆思机芯/其他服务 | 实际型号、现有服务正式接口/凭据、能力目录 | 独立提供者；不要求迁移 LifeLike，不声明动作/屏幕能力 |
| 绑定 iPhone | Impo 原生或独立 HA | 当前公开原生工具绑定消息安装实例/前台；HA 官方 iOS 提供位置上报与关键通知合同 | HA 实例、真实实体和通知服务、手机权限及蜂窝可达性 | HA 独立提供者：原生合同不足以支持硬件任务远程锁屏定位/响铃 |

代码包含：正式无 BLE 授权、独立稳定节点、清晰设备/账号/别名映射、SDK Noise 控制连接、原始 invoke id 回传、SQLite 记录与去重、LifeLike 只读状态、显式开发模式音量/停止、手机证据查询/一次寻机通知、回复轮次 reducer 与同一 Noise 会话的订阅适配。只声明对应 route 实现的配置命令；`speaker.say` 未实现，不注册。无 shell、任意 URL、文件读写或 OTA 入口。

## 运行环境与配置

以下命令在 `/Users/wyg/Documents/ChatGPT/Impo` 执行。配置/授权/手机提供者与大部分测试只需 Python 标准库；加密 Impo 连接需要依赖。已验证 Python 3.12.13 与 `requirements-impo.txt` 固定版本。已有官方 Linux SDK 保持 `f554294432dc0af7c5aadbbfa916e5b212f5503c` 原样。

```sh
uv venv --python 3.12 .venv-impo
uv pip install --python .venv-impo/bin/python -r requirements-impo-test.txt
cp config/impo-devices.example.json impo-devices.local.json
.venv-impo/bin/python -m impo_devices doctor
```

模板全部 disabled、真实 ID 与凭据为空。缺少第二台资料不影响第一台运行：运行/健康检查只构造选中设备的提供者。`doctor` 只查本地配置，不证明服务/授权/真机在线；旧 link-state 只是上次观察。

按本人确认的信息设置 `owner_ref`（本地账号引用，不能作为平台认证替代）、真实 `physical_device_id`、产品 `product_id`、别名和对应 route。办公桌/卧室/车上只放 `aliases`，在确认实物后配置。重复别名会要求澄清；跨设备控制还要同账号和 `allowed_targets`。当前网络 runtime 只接受自身命令，跨设备 Controller 的路由校验仅本地测试，未宣称 Impo 原生互控成功。

`identity.json` 固定设备 ID、owner、实体、Impo 产品和随机 node_id，重启复用，损坏或映射更改报冲突。不要删除身份来解决配置问题。配对令牌只存新状态目录，文件 0600。既有 Reachy 状态及其子目录被拒用。

## 独立 Gadget 与产品（无 BLE）

用户已登录同一个 Impo 账号，已在[正式产品页](https://impo.ai/developers/products/a6a6c96d-f18d-4ab8-9fd5-6e43ea6cfc43)创建 **LS26 USB**，产品 ID `a6a6c96d-f18d-4ab8-9fd5-6e43ea6cfc43`。dev revision 1、最低固件0.1.0已保存，仅有 health 和音量10–100，无事件。manifest源为 `config/manifests/arcs-mini-usb.json`。本地配置已填正式产品ID，独立身份经两个新进程重新加载完全一致；这不是线上连接重启验收。开发 key 经用户当次批准已生成并私存（0600），已用正式 `/pairings` 创建独立 tokens，Reachy 未改动。桌面已显示 Connected · LS26 USB · Custom，实际 Gadget health 读回75。

门户当前提供账号级 API key：可管理产品/manifest/官方单元，并为开发程序创建配对令牌，无法在页面选择仅单产品范围。名称为 `Impo LS26 Mac integration`，已获批准并仅用于本产品配对；不将 key 放源码、命令参数、聊天或设备固件。

配置中 product_id 是新产品 ID。先填好实体信息并 enabled，再输出精确 manifest：

```sh
.venv-impo/bin/python -m impo_devices init arcs-mini
.venv-impo/bin/python -m impo_devices manifest arcs-mini > /tmp/arcs-mini.manifest.json
.venv-impo/bin/python -m impo_devices bind arcs-mini
```

本产品 dev revision 1 已在正式门户保存，最低固件 `0.1.0`。本轮发现当前门户的流程与此前公开 `impo` 合同快照不同：门户链接的[官方 developer skill](https://github.com/impoai/impo-developer-skills/tree/8577fb75388273fe3b954f8933923efce7737912/skills/impo-gadget-developer)使用账号 API key 调用 `POST /pairings`，无需额外浏览器安装批准。`bind` 已改用 `account_pairing.py`，隐藏输入或环境 `IMPO_API_KEY`；先持久化唯一 requestId，返回单设备 tokens 时绑定已有 node_id。已有 pairing 拒绝覆盖，不确定签发保留同一 requestId，不自动创建另一安装。旧 `authorize.py` 网页授权辅助器保留为历史合同实现，不作为当前默认流程。官方 SDK/vendor 没有修改。

真实配对请求 `9ddb78a2-51f7-4414-8425-628bd46f962b` 已成功。新 Gadget `4a7adfcc-0a74-8784-9872-1614ad4396b3` 的桌面查询 `b20ffc78-ddc6-47eb-b789-f73572f2553b` 返回固件2.5.1-、设备KV75；没有再次写音量。适配器真实进程重启后复用同一身份并重新注册；未测试整机重启。最初Mac LaunchAgent因System Policy拒读Documents内日志以78退出，失败配置已归档。随后把本项目日志改到标准 `~/Library/Logs/Impo`，以用户目录为工作目录、显式PYTHONPATH启动，预检通过；正式LaunchAgent已running/registered。22:30真实Impo新health `f5d25953-d8ef-46dd-a12e-48da9ee5076a` 再次实际读取同芯片/固件/KV75。没有授予Full Disk Access，未移动Reachy状态。

Impo 注册使用 `product_id`，Linux `model_id` 不代替产品，`device_family=homehub`；不用 `link`。Product 未设/manifest 不匹配、account 未绑定、Impo 通道断开、服务不通、真机不可达分别处理。官方服务可能显示 Connected 但 Not set up，不能据此算完成。

## Arcs Mini 开发闭环准备

目前已确认公开 `gateway-test.dbpi.cloud` 隐藏 `/internal` 和 `/debug`；旧 itoy-dev 域名 TLS 主机名不匹配。本代码不绕过证书校验、不把 debug 暴露公网。需要当前有效的私网访问或把**实际承载目标设备连接的同一 Gateway 实例**转到回环。不要启动空本地 Gateway 来伪装目标在线；多副本时必须到持有该会话的实例。

只读路线 `route:lifelike`，commands 只填 `device.health`。配置 `service.base_url` 为 HTTPS 或可信回环转发，`token_env:IMPO_LIFELIKE_TOKEN` 对应现有内部认证。

首个真实控制候选用 `route:lifelike_dev`，在上述基础增加：

```json
{
  "development_control": true,
  "base_url": "http://127.0.0.1:18080",
  "tenant_id": "REPLACE_WITH_CONFIRMED_TENANT",
  "product_id": "REPLACE_WITH_LIFELIKE_DEVICE_PRODUCT",
  "token_env": "IMPO_LIFELIKE_TOKEN",
  "debug_token_env": "IMPO_LIFELIKE_DEBUG_TOKEN",
  "status_max_age_seconds": 90,
  "request_timeout_seconds": 8
}
```

这里 service.product_id 是 LifeLike 的真实硬件产品，外层 product_id 是 Impo 新产品。两个凭据分别配置到私有环境文件；不要发在聊天中。只有当前真机目录确认 `ls.set_volume`/`ls.playback_control` 后，才将外层 commands 配为 `device.health,speaker.set_volume,speaker.stop` 并更新 manifest。每次动作仍会再次检查最新在线时间、租户/产品/设备/会话/工具。音量 10–100；低于固件已确认下限会失败，不偷偷改 KV 或夹取成别的值。

```sh
.venv-impo/bin/python -m impo_devices health arcs-mini
.venv-impo/bin/python -m impo_devices run arcs-mini
```

前台 Ctrl-C 停止。用真实桌面 Impo 和 iPhone 分别向该 Gadget 发“查询状态”“把音量设置到 30%”，在现场听测/读取真实音量。不要要求“连接成功”播报：当前没有实现精确 TTS 下发。每个 `link.invoke.id` 进入 SQLite，响应同时包含真实实体/请求 ID/截止时间和状态；真实 MCP ACK 最多是 device_received，停止 ACK 不等于声音已停。现场效果、started/completed 不能补猜。

```sh
.venv-impo/bin/python -m impo_devices result arcs-mini INVOKE_ID_FROM_REAL_IMPO
```

具有物理效果的请求不提供通用 CLI 发送入口；单元测试模拟不算客户端验收。网络结果未知不重试，旧 ID 不重放；新 ID 是新操作。去重仅承诺本机持久 ledger 的同 source/id 最多一次 dispatch。debug API 自行产生网关 action_id，无法提供端到端 exactly-once；设备 ACK 里两个 ID 同时保留。正式常驻要复用 Gateway MCP 核心增加带稳定 action_id/期限/实体隔离的窄内部 API，详见审计；本次未改线上路由。

## iPhone 与语音下一步

[PHONE.md](PHONE.md) 包含 HA 配置、官方关键通知格式和权限/锁屏/蜂窝验收矩阵。最近位置采样时间默认 unknown；HA state 时间不会变成 GPS 时间。通知只报告 submitted。坐标可在授权 Impo 工具响应中使用，持久诊断与 CLI 默认去除坐标及具体地点。不要把用户手机热点依赖当作独立可靠的车载寻机网络。

手机配置的 physical_device_id 必须等于现场确认的 tracker_entity_id；还要在 HA 注册页面确认 notify_service 属于同一台 iPhone。用户确认没有现成 Linux 主机，并要求先部署在 Mac；当前使用 `deploy/impo-ha.lima.yaml` 创建独立 arm64 Linux 虚拟机，沿用 `deploy/home-assistant.linux.compose.yaml`。既有 Docker Desktop 和两个 BuildKit 保留；旧 Desktop 启动失败是历史证据。服务、账号和可信 HTTPS/VPN 准备完成后，再集中配置 Companion 与权限。回环入口不能算手机蜂窝可达；实测状态见 `PHONE.md`。

`turns.py` 做协议消息关联；`chat.py` 已补齐 `/chat/subscribe`、有界 NDJSON 与同一会话一次性文本提交。本产品授权后，同一 Noise 会话的聊天提交/订阅已完成真实线上文本往返；接线 API 见 [CHAT_TRANSPORT.md](CHAT_TRANSPORT.md)。没有接入硬件 ASR、TTS 播放或切换现有 LifeLike Agent。现有源码未证实 Gadget agent-run 取消接口。P2 必须在正式 final ASR/EOU 后冻结单轮 owner，再接有认证的事件出口与唯一播放协调器；未知执行结果不能切另一 Agent 重做。缺这些接口时语音往返仍为未实现。

## 常在线部署、停止与恢复

当前 Mac 已用于真实USB和HA开发验证，不能承诺睡眠/离线时可用。生产位置待选择已有常开主机；不新增付费资源。Linux 用户级 systemd 模板见 `deploy/impo-device@.service.example`，替换实际仓库/venv/私有环境路径，再安装到该用户单元目录。每实例一个独立配对。示例：

```sh
systemctl --user daemon-reload
systemctl --user enable --now impo-device@arcs-mini
journalctl --user -u impo-device@arcs-mini -f
systemctl --user stop impo-device@arcs-mini
```

常驻前确认主机重启后用户服务能启动；涉及管理员 linger 权限由现场用户处理。服务重连只恢复连接，不重发 ledger 里的旧动作。不要删 operations.sqlite3/phone.sqlite3 来清掉未知操作。升级先停本项目单元、备份私有状态、更新代码/依赖、运行测试再启动；回退恢复代码和依赖，保留最新 ledger/身份。备份含令牌需同样私有存储。撤销绑定走官方门户本产品安装撤销，保持身份文件；重绑需先明确旧安装已撤销并私下归档 pairing，helper 不会自行覆盖。

## 验证命令

```sh
.venv-impo/bin/python -m unittest discover -s tests -v
.venv-impo/bin/python -m unittest discover -p 'test_reachy*.py' -q
.venv-impo/bin/python -m impo_devices --config config/impo-devices.example.json doctor
```

新测试用本地假 HTTP 和 SDK 内存假 VM，包含真实 Noise 握手/封帧；仍统一标记“仅模拟验证”。现有 Reachy 测试用于确认工作区兼容性，没有操作真机。
