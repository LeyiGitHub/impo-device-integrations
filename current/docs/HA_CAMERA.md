# HA 摄像机云台找物与按需取图

## 房间映射与找物范围（2026-12-08）

| 房间 | 摄像头 | IMPO 取图选择 | 转动能力 |
| --- | --- | --- | --- |
| 门口 | 小米标准版 2K | `camera=standard_2k` | 固定镜头 |
| 客厅 | 小米智能摄像机 2 云台版 | `camera=xiaomi` | `camera.move` |
| 卧室 | 涂鸦 | `camera=tuya` | `tuya.move` |

HA 区域注册表、网关返回的位置和个人 dev 清单同步使用此映射。设备和实体 ID 保持原值，因此涂鸦实体 ID 中旧的 `ke_ting` 不再表示当前房间。标准版的 Xiaomi Home 设备与视频设备均属于门口。

指定房间找物只调用对应摄像头；全屋找物先依次查看三台当前画面，再按画面需要搜索可转动的客厅和卧室镜头，每台最多六步、每步重新取图确认。找到即停止额外移动。门口只查看固定视野；结果仅覆盖实际检查的视野，失败或盲区需说明。找物不启用人员自动提醒或持续录像。规则文件为 `config/manifests/ha-personal-three-cameras.json`。

## 小米云台部署与真机测试

2026-12-07，个人 HA 家庭事件网关程序 0.3.1 已部署，开发清单使用 `config/manifests/ha-personal-camera-ptz-tuya.json`。已独立读回 dev revision 1。原配对仍在线，人员事件自动转发为 false。HA 实体里的云台 binary_sensor 只读，常看位置列表为空。

小米设备 DID 为 `1214270752`，型号为 `chuangmi.camera.039c01`。网关通过 HA 内部取流应用对固定流 `ha_living_room` 发出单个 80 ms 云台指令。后端结束该指令时发送停止。镜头稳定后重新拍照，用实际画面判断运动结果。用户要求找物时，IMPO 最多移动六步，逐步取图，找到物品或画面重复时停止。普通拍照仍只取当前画面。

取流应用采用 [xiaomi-onvif 的固定源码版本](https://github.com/SincereXIA/xiaomi-onvif/tree/d0e26d1633a98621c7e8650e56ca81f72bfa7e69)。构建使用 Go 1.27.0，`CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o go2rtc .`。部署的文件 SHA-256 为 `c54b8699c625281761a50f13817ab9ba2c6c9d9e6778f6159eb5db5ebd43e1cd`。沿用现有小米登录与 HA 内部 API/RTSP 地址。两个应用旧镜像分别保留为 `pre-ptz` 和 `pre-ptz-021`。

在同一台设备逐项对照左、右、上、下转动前后的 JPEG，固定支架、彩色墙面和桌面的位置随四个指令按预期变化。测试照片保存在私有工作区 `.impo-devices/ha-personal-gateway/ptz/`。19 项本地回归通过。

个人 IMPO 主聊天实测请求“找桌面左侧、黄色墙上的白色插座面板”。网关记录 6 次移动成功、7 次拍照成功。IMPO 指出插座位于网眼椅背左侧，交付原图和局部放大图。已在桌面 IMPO 图片查看器打开原图，核对目标及周围物品。结束后小米取流活动 producer 和 consumer 均为 0。摄像机仍朝向搜索目标。

## 早期单张取图部署记录

用户确认摄像头原来连接 JH-AI-303，现已重新加入 YXCJ。小米接口刷新后，目标 DID `1214270752`、MAC `B8:88:80:EF:E2:88` 保持一致，新地址为 `192.168.31.104`。已仅更新这个设备的固定流源，保留登录凭据、原网关配对和内部监听地址。

真实取图暴露出当前 HA 自带 FFmpeg 的 RTSP 输入不接受 `-rw_timeout`，已改为它支持的 `-timeout`，16 项本地测试通过，并用已有本地镜像离线构建部署。2026-12-07 19:49:36 北京时间收得一张 960×534、38,865 字节 JPEG，已私有传回并实际打开检查；无旧图回退。照片时间按网关收帧解释。

现有产品已新增 minFirmware `0.2.0` 的 dev 清单（该版本 revision 1），提供 `camera.status` 和 `camera.capture`。未发布 production，未改配对。运行状态读回 `impo_registered=true`、`events_forwarding_enabled=false`。取图后流只有配置占位，无实际 producer 媒体连接、consumer 或 FFmpeg 进程。

已请用户在个人 Gadgets → HA 家庭事件网关对话中要求“给我看一张客厅现在的照片”。后台已记录 19:54:28 的真实 `camera.capture` 调用，19:54:30 成功返回，耗时 2,841 ms。独立 API GET 核对新清单全部字段一致、旧 0.1.0 清单保留、production 为空。IMPO 图片附件是否可见仍待用户验收，不能把取图成功当作此步骤完成。

## 地址核查历史（已被上述结果更新）

用户澄清：HA 仍接原路由器，电脑连接这台路由器，摄像头网络未变，用户认为都在 YXCJ。小米接口中的 `172.16.10.189` 可能是历史地址，不能据此确认摄像头当前在办公网。此前建议移动 HA 过早；先保持接线，核对摄像头当前 DHCP 地址。

已发送一次只读 MIIO hello 到本地 `192.168.31.255:54321`，只检查目标 DID，没有收到回应。目标 MAC 为 `B8:88:80:EF:E2:88`，HA 邻居表也未命中；这不能证明摄像头不在同网，因为它可能不支持发现或未在邻居缓存中。已请用户在 YXCJ 路由器连接设备列表（按目标 MAC）或米家网络信息中读取当前 IP。不得扫描整个办公网络，也不应未经地址核实更改 HA 静态地址。

补充只读发现：在当前直接连接的 `192.168.31.0/24` 发送了 253 个标准 ARP 查询，仅匹配目标 MAC，不记录其他设备地址；未命中目标。mDNS `_miio._udp.local` 也未发现匹配的目标。未命中可能与设备不在此局域网、离线、无线隔离或 MAC 信息差异有关，不能单凭这些结果确认是哪一种。继续等待用户提供路由器当前 DHCP 地址；不改接线或 HA 网络配置。

## 登录后取图核查（2026-12-07）

- 用户已在 HA 取流页面登录成功，后台账号数量为 1。只选择 DID `1214270752`、型号 `chuangmi.camera.039c01`，固定流名 `ha_living_room` 已持久化。
- 初始配置采用单行 JSON（可作为 YAML 读取），但 go2rtc 登录保存将 `xiaomi:` 追加为 YAML，导致文件混合格式。已保留登录令牌，将配置归一为合法 YAML；内部监听地址保持不变。配置保存 HTTP 200，取流应用已重启。未在输出中打印登录令牌或完整源 URL。
- 实际一次取图失败，FFmpeg 未输出 JPEG。RTSP DESCRIBE 返回 404；底层 go2rtc 警告是 `streams: read udp4 0.0.0.0:<ephemeral>: i/o timeout`。这是媒体连接失败，不能把已登录、已配置或 API 200 当作图片成功。
- 摄像头由小米返回的地址是 `172.16.10.189`。HA 实际网卡 end0 仍为 `192.168.31.47/24`，默认网关 `192.168.31.1`；电脑为 `192.168.31.95`。目标 TCP 80/443/554/32200 的有限探测均超时（并不证明摄像头本来应开放这些端口）。
- 用户随后表示已将 HA 接到摄像头同网，但再次读回仍是上述地址，第二次媒体测试仍未得到 JPEG。已向用户确认实际接线及电脑 Wi-Fi，等待回复；不要据用户一句“已接好”宣称网络已验收。
- 原网关 node 已核对一致，`events_forwarding_enabled=false` 保持。没有推送 0.2.0 dev 清单，实际取图和 IMPO 图片展示仍未验收。
- `scripts/ha_terminal.py` 新增 `--host` / `IMPO_HA_HOST`，以便网络迁移后使用经核对的新地址；不得对未知 HA 实例执行配置写入，先核对专用 node ID。

## 初始部署进度（后续结果见顶部）

- 已下载 go2rtc v1.10.0 官方 `go2rtc_linux_arm64`，5,051,960 字节；SHA-256 与 GitHub release asset digest 一致：`60cf1bd3fa7fe6fbcbcba94fc61fc628a7576b14e4b485609b68160c86900b58`。下载前用户确认非流量网络，下载后用户确认连回 HA 网络。
- HA 上新建并安装 **IMPO 摄像头取流**，slug `local_impo_camera_stream`。静态 Go 二进制配合 HA 已有 CA 证书，从 scratch 构建，无基础镜像或依赖下载；包含上游 MIT License。
- 服务已启动，通过 HA Ingress 设置页面访问。API 仅绑定 HA 内部桥地址 `172.30.32.1:1986`，RTSP 为 `172.30.32.1:8556`；没有把管理 API 监听到家庭 LAN 的所有网卡。host_network 用于小米 P2P 摄像头连接。
- 原 **HA 家庭事件网关**已部署程序 0.2.0，保留原 node、配对、历史事件和产品。HA 应用包装版本仍为 0.1.0，采用本地修补镜像；原镜像保留 `before-mainchat` 标签。
- 已通过 Supervisor `/addons/local_impo_ha_events/options` 将原网关 boot 设置为 manual。CLI 此版本不支持 `ha apps options`；API `/apps/.../options` 也不存在，实际支持的是 `/addons/.../options`。
- 私有设置持久化 `events_forwarding_enabled=false`。新网关只启动 IMPO 控制链路，不启动 HA 人员事件订阅，也不消费历史人员事件队列；旧诊断请求文件已清除。已读回 IMPO 注册、程序 0.2.0、自动人员转发 false，以及 boot=manual。两项服务均为手动开机启动。
- 新增 `camera.status`、`camera.capture` 实现。当前 IMPO dev 清单仍为旧版 0.1.0；新版 0.2.0 清单已通过预览但**未推送**，因此尚未对用户开放取图命令。
- 截至最近读回：go2rtc API 正常、FFmpeg 可用、小米登录已完成、目标流已配置，但媒体连接未打通。**没有验证真实取图，也没有验证 IMPO 图片附件。**

## 先前的登录步骤（现已完成）

打开 [取流设置](http://192.168.31.47/hassio/ingress/local_impo_camera_stream)，或在 HA「设置 → 应用 → IMPO 摄像头取流 → 打开网页界面」进入；选 Add → Xiaomi，在该页填写小米账号、密码及必要验证码。不要把凭据发到聊天里。

用户只需先登录成功，不必添加其他摄像头。后台后续仅选择目标 DID `1214270752`、型号 `chuangmi.camera.039c01`，配置固定流名 `ha_living_room`。不要批量启用账号下的其他摄像头。

## 登录成功后继续

1. 通过 go2rtc `/api/xiaomi` 检查账号已存在，按 UI 相同协议 `GET /api/xiaomi?id=<account>&region=cn` 获取候选 sources；过滤 DID 和型号。不要输出带凭据的源 URL、原始配置或账户令牌。
2. 读取并保留 go2rtc 配置，给 `streams.ha_living_room` 写入匹配的那个源。UI 的 Temporary stream / `PUT /api/streams` 只产生临时流，不能代替持久化配置。可在 HA 内部通过 `/api/config` 读取、验证并写回配置，再正常重启该取流应用。需保留小米登录令牌和内部监听地址。
3. 在网关应用内部直接测试 `CameraSource('/data').capture()`，只有一个当前帧，无自动重试。检查 JPEG、尺寸、时间、hash，必要时通过 ttyd 的本地私有传输取回文件并实际看图。不要把家庭照片放入临时公开 HTTP 目录。
4. 确认真实帧成功后，将 `config/manifests/ha-personal-camera.json` 作为 **minFirmware=0.2.0 的新 dev 清单**推送到现有产品，独立 GET 读回。保留旧 0.1.0 清单，不发布 production，不更换配对。
5. 请用户在个人 Gadgets 的 **HA 家庭事件网关**对话中要求“给我看一张客厅现在的照片”。核对真实 `camera.capture` 下发、JPEG 返回、IMPO 实际打开图片并交付图片附件，以及用户界面可见。不能把工具成功或图片 hash 当作可见验收。
6. 检查图片请求前后 `events_forwarding_enabled` 仍为 false，没有新的自动人员消息；确认取图客户端退出后不再持续消费视频流。需要下载其他文件前再次提醒用户切换网络。

## 实现

`impo_devices/ha_camera.py` 仅允许固定 RTSP 源 `rtsp://172.30.32.1:8556/ha_living_room`，不接受调用者传入 URL、文件路径或 shell 参数。调用已有 FFmpeg，一次取一帧、最长 30 秒、长边不超过 960、JPEG 最多 512 KiB。失败时不返回旧图、不自动重试；并发请求拒绝。

返回格式复用项目现有 `camera.capture` 的 `format=jpeg-base64`、`data_base64`、尺寸和 hash。网关只保存照片元数据，不将 JPEG 存入历史缓存。时间按网关收到 JPEG 的时间解释，不代表已验证的摄像头快门时间。

IMPO 开发规范指出：拍照结果进入 agent 内部 `/workspace/observations/`，不会自动变为回复附件。新版场景要求实际 `read_file` 打开图片，并在用户要求看图时复制到 `/workspace/outputs/` 后交付可显示附件；不能只回复“已拍摄”、展示原始 base64 或内网地址。

## 本地验证

```sh
.venv-impo/bin/python -m unittest tests.test_ha_events tests.test_ha_camera -v
```

16 项通过。覆盖旧事件去重/不重放、暂停期间不发送历史排队事件、默认 Gadget 路由、截图输出格式和上限、失败不复用旧图、超时不重试、并发拒绝及无效截止时间。JPEG 单元夹具仅验证头部解析，不能代替 FFmpeg 实际编码与摄像头实测。

私有证据在 `.impo-devices/ha-personal-gateway/`：`snapshot-deployment.json`、`snapshot-prelogin-status.log`、`go2rtc-release-verification.json`、`camera-manifest-preview.json`、`product-before-camera.json`。配置、配对和图片不得提交到代码仓库。
