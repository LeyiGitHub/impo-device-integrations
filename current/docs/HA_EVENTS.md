# HA 家庭事件接入 IMPO

2026-12-07：先在个人 Gadgets 测试，后续由用户决定 move to Family。

## 2026-12-10：修复重启后网关未启动

盒子本次启动约为 2026-12-09 13:45；HA Core 和 Supervisor 正常运行，但 `local_impo_ha_events`、`local_impo_camera_stream` 均在该次启动前后退出，Supervisor 的实际 boot 均为 manual。两项服务已改为 boot=auto 并启动，部署模板同步改为 auto。保留原配对、群组归属和摄像头房间映射；`events_forwarding_enabled=false` 继续控制自动人员通知，应用自启不代表恢复通知。没有重启盒子验证，需区分选项读回与跨重启实测。

修复后已独立读回两项服务 `state=started`、`boot=auto`，网关成功轮换令牌并重新注册；用户确认“美景科技”群组已显示在线。收尾测试的客厅小米 2 取图仍返回 `camera_stream_or_decode_failed_no_retry`，不能宣称全部摄像头功能已恢复。随后电脑位于 `192.168.5.x`，暂时不能访问盒子，取图原因待连接 YXCJ 后继续核查。

## 早期部署记录：人员事件转发保持暂停，按需取图进行中

用户随后授权按需取图。网关已更新到程序 0.2.0，`events_forwarding_enabled=false` 持久化，控制链路已启动，人员事件订阅和自动发送不启动。已成功关闭原网关开机自启（boot=manual），因此此前“未能关闭自启”的限制现已解决。取图服务已安装，等待用户登录小米账号；详见 [按需取图进度](HA_CAMERA.md)。

### 先前的停止操作

用户截图已确认网关专属对话中可见真实观测和 IMPO 回复，并显示“已朗读”；尚不代表个人首页主聊天或系统推送。截图的 18:22:33 和 18:23:12 是不同时间的检测上报。当前每 30 秒允许再次通知的策略不能把持续人员检测合成一波，因此会连续提醒。

用户选择“先保持暂停”。已执行 `ha apps stop local_impo_ha_events`，返回成功；没有修改提醒频率，没有恢复应用。随后电脑切至 `172.16.10.253`，无法再访问 HA，所以停止后的状态读回和关闭开机自启均未完成；此前的 boot=auto 设置未被改动。不要未经用户要求重新启动。再次恢复前需确认提醒合并策略及开机启动设置。

只读账本审计遇到 SQLite database is locked，没有取得完整审计结果；勿将截图和原始代码分析说成已经完成数据库审计。暂停证据见私有 `paused-state.json`。

## 18:14 后的可见性核查

用户报告 IMPO 没有显示主动事件。检查发现程序 0.1.0 把消息发往额外指定的 session `d52e32eb-ca09-4fa9-9987-9dc76dfd0975`，未验证它与 App 会话列表的映射。此前人员事件 accepted 和最近事件查询成功，都不能证明 App 主聊天收到了通知。

0.1.1 移除额外 session_id，18:14:57 的明确连通性测试返回 HTTP 200 和 message_id `531c809f-0e4b-4078-906b-3604694b7141`。这仍是提交回执，不是用户看到消息的证据。旧 SDK 的注释把默认目标称为 main chat；当前官方客户端为每个 Gadget 提供自己的 Conversation，所以不能据旧注释声称已投递到个人首页主聊天。

0.1.2 将代码和状态中的投递目标表述修正为 `personal_gadget_default_conversation`，使用默认 Gadget 会话，并保存 `/data/last-delivery.json` 的目标、HTTP 状态、回复摘要。测试消息与人员事件分开，不写入人员事件账本，结果未知时不自动重发。应用包装版本仍为 0.1.0，本轮为离线程序修补；原镜像保留在 `local/aarch64-addon-impo_ha_events:before-mainchat`，不修改配对或 Supervisor 安装记录。

18:22 读回已部署的程序 0.1.2，HA 和 IMPO 均连接；源文件 SHA-256 为 `2d42356891d9c4f09d9d3c74b3a3335d9872481f5aedf7ff76c278f8980d0e83`，与工作区一致。私有 `default-conversation-runtime.json` 保存运行状态和事件账本。新的真实人员事件继续取得接受回执，仍不把这些回执当作 App 可见性证明。

当前核验入口：**个人 Gadgets → HA 家庭事件网关 → 对话 / Conversation**；没有对话时点击 Open conversation。用户截图现已确认这个入口可见；随后因连续提醒按用户要求暂停。个人首页主聊天、手机推送和语音提醒都未验收，不应继续称其为已实现的主聊天通知。

官方客户端当前实现：[Gadgets.tsx](https://github.com/impoai/impo/blob/00e38313fd7b9999b0e853f8e859b86a9eff5b4c/web/src/Gadgets.tsx#L678)，将消息和事件展示在该 Gadget 绑定的 conversation.taskId 中。

## 已验证

- 网关作为 HA 本地应用 `local_impo_ha_events` 运行在盒子 `192.168.31.47`，设置为自动启动。电脑不承担事件转发；盒子直接连接 IMPO，未使用电脑代理。
- HAOS 18.3 / Core 2026.11.3；HA 网页实际端口为 80。
- 客厅摄像头为 `chuangmi.camera.039c01`，固件 `5.1.6_0606`。只订阅人员事件实体 `event.chuangmi_cn_1214270752_039c01_someone_appeared_e_8_2`；不转发画面变动或其他设备事件。
- 个人产品 `HA 家庭事件网关`，产品 ID `b5332294-328c-4703-ba04-aac239c2a421`，node `dcc08cb8-66e3-4f11-8463-04e3c3c17bba`。dev revision 1 已 GET 核对，未发布 production。
- 应用的 HA WebSocket 订阅及 IMPO Noise 注册均已实测。运行文件 SHA-256 与工作区一致：`f2f9c8160be9cc86b77469cb3dbcf672e7a82dc3ef2089718f2b4dc9892929f3`。
- 用户实际经过镜头后，HA 在 **17:47:33.716** 记录人员事件；网关在 **17:47:34.696** 得到 IMPO 接受回执，约 **0.98 秒**。这是 HA 记录到服务回执的时间，不是摄像头物理识别到手机通知的完整延时。
- 用户在个人 IMPO 查询后，盒子日志在 **17:51:29** 记录 `invoke home.events_recent`，1 ms 内成功。用户回报 IMPO 正确列出 17:47:33 的客厅人员事件、设备名称和 accepted 状态。
- 仅重启本应用后，HA 订阅和 IMPO 注册恢复。身份未变，原事件只有一条，发送完成时间未变，没有重放。

## 尚未验证

- IMPO 聊天列表中的主动消息展示、手机推送和语音播报；accepted 只表示服务接受，不能代替这些体验的确认。此次用户可见验收通过的是实际命令查询。
- 长时间在线稳定性：初次连接曾发生两次 ConnectionResetError；后续出现一次加密探测超时及 WebSocket ping 超时，应用自动重连并恢复查询。根因尚未确定，不能把 IPv4 连通探测当作根因证明。
- 电脑实际关机/离网后的持续运行测试、整机重启后的本应用恢复、其他设备和 Family 范围。

## 行为与限制

`impo_devices/ha_events.py` 通过独立 Gadget 的加密连接发送带设备来源的观测消息。0.1.0 使用指定的独立聊天 session；0.1.2 使用默认 Gadget 对话，实际界面可见性以上述核查为准。这不是原生 `link.event`；清单的 events 数组为空。只注册 `device.health` 和 `home.events_recent`，没有 shell、文件、拍照、视频流或家电控制命令。

应用使用获发的 `SUPERVISOR_TOKEN` 订阅 `ws://supervisor/core/websocket` 的 `state_changed`；该路径已真实验证。人员事件不表示身份识别或持续占用，时间按 HA 事件实体的记录时间解释。

SQLite 在发送前记录意图。重启后发送中的消息标为 unknown，不重放；排队事件 120 秒过期；同一实体相同时间戳去重；30 秒内后续人员事件记为 suppressed。无 old_state 的实体恢复消息、unknown/unavailable、仅属性变化、过期及非白名单消息不作为新人员事件上报。结果未知时不自动重发，以避免重复打扰。

## 运维

在 HA 的应用管理中找到 **IMPO 家庭事件网关**，可启动、停止和查看日志。停止此应用即可暂停转发，不影响米家及 HA 原有摄像头集成。

宿主机诊断命令：

```sh
docker exec hassio_cli ha apps info local_impo_ha_events
docker logs --tail 60 app_local_impo_ha_events
docker exec app_local_impo_ha_events cat /data/status.json
```

私有运行数据在盒子 `/mnt/data/supervisor/apps/data/local_impo_ha_events/`，包括专用配对、设置、事件账本和状态。不要打印、提交或公开配对凭据，不要用电脑上的旧 pairing.json 覆盖盒子轮换后的凭据。

本次代码和配对在此前的 HA 备份之后安装；后续需要恢复这项接入时，应创建包含本应用的新备份。恢复前先停止旧实例，避免同一身份同时连接。

## 构建和下载约束

用户的 YXCJ 网络是热点流量，需要下载前先提醒换网。用户已切换到非流量网络下载 Docker 官方 buildx v0.39.1 Linux arm64，并按官方 checksums 校验：`05c88e0f9152825e609a1cdb391faf14d5f94d23d071eaecb87bae69d98da8b8`；随后连回 HA 网络。临时文件传输 HTTP 服务已关闭。

原基础镜像旧摘要在仓库中无法获取，同名标签的远端内容也已变化，因此本次用盒子已存在的 Core 镜像 `bf26db49c6ab40630497eed403e44035d34ffc12493da18a9c173c10254d1898`，通过 `DOCKER_BUILDKIT=0 docker build --pull=false` 离线构建。应用运行镜像为 `5dd34e4da7fb5d5fff0d7dbb3800533d7b3de6064dd292ff2ea9a5e5877bbfba`。现已安装，无需重新构建。

Supervisor 的常规本地安装/重建会带 `--pull`，不要在热点上重试。初次构建工具下载曾卡住，仅重启过 Supervisor 容器以清理该次任务，未重启 HA Core、清空配置或重置摄像头。后续诊断只重启了本应用。

应用包不含私有配置，含 SDK LICENSE/NOTICE；`package-verification.json` 记录包校验及源文件一致性。开发者账户 API Key 没有传入盒子或镜像。

## 验证与证据

```sh
.venv-impo/bin/python -m unittest tests.test_ha_events -v
```

八项测试通过，覆盖跨重启去重、发送中崩溃、离线过期、恢复/属性变化/非白名单过滤、冷却记账、观测文本来源与时间语义、默认路由及私有回执，以及一次性明确标注的测试消息。

私有证据目录 `.impo-devices/ha-personal-gateway/` 包括：

- `product-readback.json`：产品和 dev 清单读回。
- `box-sdk-probe.json`：盒子正式 SDK API HTTP 200 / 1 default VM。
- `acceptance-before-restart.json`、`acceptance-after-restart.json`：同一事件、HA 状态、投递账本和身份对比。
- `runtime-acceptance.log`：真实 `home.events_recent` 下发和成功响应日志。
- `acceptance-result.json`：用户查询回报和本轮验收边界。
