# iPhone 位置证据与一次寻机通知

2026-11-26：按用户要求，已退役并删除本机 `impo-ha` Home Assistant 虚拟机、专用 Lima 安装缓存和登录自启动项。本机手机定位/响铃实验服务已停用；删除前未发现 `mobile_app` 手机绑定。配置、账号及恢复所需的部署元数据已校验备份，私有目录为 `.impo-devices/backups/home-assistant-retired-20261126/`。以下运行准备和验收记录保留为历史；重新启用前需恢复服务并重新核验手机绑定。

此模块是独立的 Home Assistant 官方 iOS Companion 能力提供者，不依赖 LifeLike。它不代表 Impo 已内置手机工具，也不证明当前账号已获准从 Gadget 调用 iPhone 原生工具。项目仍需通过已验证的 Impo 命令入口绑定本模块，并进行完整实机验收。

实现：`impo_devices/phone.py`，仅用 Python 标准库。手机提供者验证全部是**模拟测试**，未发送真实推送，未取得 iPhone 定位或发声验收结果。官方 HA 镜像已下载，实际容器启动受本机 Docker 故障阻塞，详见运行准备记录。

## 绑定和配置

先在已有 Home Assistant 中接入官方 iOS Companion，核对手机所有者和具体安装实例。通过 HA 实体页确认 `device_tracker.<绑定手机>`，通过开发者工具“动作”确认唯一的 `notify.mobile_app_<绑定手机>`。不要根据名字猜测，不要改用全部手机通知服务。使用个人账号的正式长期访问令牌，以环境变量或运行器的秘密存储注入；不放进仓库、manifest、命令参数或日志。

```python
from impo_devices.phone import PhoneConfig, PhoneProvider

config = PhoneConfig(
    base_url="https://ha.example.invalid",  # 替换为已验证的真实 HTTPS 源站
    tracker_entity_id="device_tracker.replace_with_verified_iphone",
    notify_service="notify.mobile_app_replace_with_verified_iphone",
    token_env="REPLACE_WITH_PRIVATE_CREDENTIAL",
    journal_path="/absolute/private/runtime/phone.sqlite3",
    refresh_wait_seconds=10,
    poll_interval_seconds=1,
    timeout_seconds=5,
    stale_after_seconds=300,
    alert_volume=0.8,
)
provider = PhoneProvider(config)
evidence = provider.locate()  # 默认只读取绑定手机的既有记录
```

`PhoneProvider` 也接受上述字段组成的字典。`PhoneConfig` 不可变；目标、通知服务、URL、音量只能由部署配置绑定，不能由工具调用者指定。远端 URL 必须 HTTPS，始终校验证书，不提供关闭验证选项；仅允许回环 HTTP 用于本机服务或模拟测试。拒绝 URL 账号密码、路径、query、fragment 和重定向，避免凭据发送给其他源站。HA 的反向代理应提供独立源站根路径，不能依靠 HTTP 跳转修正配置。回环 URL 仅是本机连接方式，**不构成 iPhone 蜂窝网络可达性证据**。

SQLite 去重文件必须为绝对 `.db` / `.sqlite3` 路径，拒绝 `..` 和符号链接，文件权限 0600。macOS 临时路径如包含 `/var` 符号链接应先在部署配置解析为真实路径。将整个运行目录设为当前服务用户私有，磁盘和备份需要保留此文件；不要删库后把同一 ID 当新请求重新发送。journal 只保存 ID、不可逆请求指纹、时间、状态和错误类别，不保存令牌、坐标或原始 HA 响应。多个进程须共享同一绑定手机的 journal。

## 位置证据语义

`locate(refresh=False, wait_seconds=None, *, request_id=None, deadline=None)` 返回结构化字典。返回值可以含精确坐标，只应短暂交给授权请求方。命令行展示和诊断日志默认删除 `coordinates`，持久化日志也应删除 `area_or_place`、采样属性值等位置数据。不要把返回值直接完整打印到共享终端或日志。

| 字段 | 含义 |
| --- | --- |
| `source`、`tracker_entity_id` | 提供者和绑定实体来源 |
| `area_or_place` | HA 状态原值，例如 `home`；不是当前在线或具体房间证明 |
| `coordinates`、`accuracy_m` | HA 实际提供且范围合法的坐标和精度，缺失则 null |
| `sampling_at` | 经安装环境证实语义的手机采样属性；默认 null |
| `phone_reported_at` | 经证实语义的手机上报属性；默认 null |
| `server_state_updated_at` | HA 原始 `last_updated`；不是 GPS 采样时间 |
| `server_state_changed_at` | HA 原始 `last_changed`；不是 GPS 采样时间 |
| `server_state_reported_at` | HA 原始 `last_reported`，如存在；不是手机采样或手机上报时间 |
| `queried_at` | 适配器本次读取完成时间 |
| `freshness` | 基于采样时间判断；采样未知或未来时间则 unknown |
| `refresh` | 刷新通知提交、等待和观察结果；不宣称通知与新状态的因果关系 |
| `phone_online`、`room` | 固定为 unknown / null，不从 `home` 或 GPS 推断 |

stock `device_tracker` 并不保证提供 GPS 采样时间。默认不推断任何采样/上报时间；仅在取得该安装实例的实际协议或数据语义证据后，才可配置 `sampled_at_attribute` / `reported_at_attribute`。明确拒绝将 `last_changed`、`last_updated`、`last_reported` 等名称配置为手机采样属性。不能把每次重新查询产生的新 `queried_at` 用于刷新旧 GPS 数据的新鲜度。

调用 `locate(refresh=True, request_id="稳定且唯一的轮次调用ID")` 最多提交一次 `{"message": "request_location_update"}`，之后只读轮询，超时返回已读取记录。`wait_seconds` 仅控制通知提交后的轮询窗口（0–60 秒），每次 HTTP 操作另有 0.05–30 秒超时；整体调用另受 `deadline` 限制。通知超时/失败不会重发；轮询失败保留最后记录和失败类别。观察到更晚的 HA 状态时间仅返回 `newer_state_observed`，即使状态时间变新，缺少真实采样时间时新鲜度仍 unknown。没有状态变化则 `timed_out`；0 秒时 `submitted_without_wait`。iOS 可能不给后台刷新足够时间，失败是受支持的降级结果。

直接调用且省略 `request_id` 时会为每次刷新生成不同 ID，因此调用者不得把整个 `.locate(refresh=True)` 当作可透明重试的读操作。Controller 封装会传稳定 ID，重启或重复投递时不会再次发推送。相同 ID 换目标、动作或音量会报 `request_conflict`。

## 寻机通知与结果

`alert(request_id)` 使用官方关键通知 payload：

```json
{
  "title": "Impo 寻机",
  "message": "已请求一次寻机提示音",
  "data": {"push": {"sound": {"name": "default", "critical": 1, "volume": 0.8}}}
}
```

音量由 `alert_volume` 在 0–1 范围配置。iPhone 必须已允许普通和关键通知；关键通知的静音、Focus 行为以官方机制和实机观测为准。本实现不使用 iCloud / Find My 非公开接口，不收集 Apple 密码或 Cookie，不实现持续响铃。

HTTP 调用成功只返回 `status=submitted`，含义是“寻机通知请求已提交”。`delivery=unknown`、`sound=unknown`，`execution_completed=null`。任何网络错误、异常服务响应或崩溃都可能使发送结果不确定，返回/保留 unknown，并且不自动重试。SQLite 在发出请求前原子占用调用 ID，跨线程、进程和重启防止重复派发；这是最多一次网络派发保护，不是 exactly-once 手机发声保证。不同 ID 是不同用户请求。

官方 `received.md` 顶部有 Android 平台标识；`confirmation` / `mobile_app_notification_received` 不可当作 iPhone 送达回执。因此 iOS payload 不添加 `confirmation`，也不订阅 Android 事件宣称完成。即便未来另有送达事件，也必须与实际发声分开。

`execute(command, params, *, request_id, deadline)` 可供项目 Controller 调用。它只接受 `phone.locate` 的可选布尔 `refresh`，或无参数 `phone.alert`；账号、来源设备和访问目标的授权由 Controller 负责。只读查询的 `completed / completion_scope=provider_evidence_query` 表示提供者完成证据读取，不表示手机执行完成。Controller 持久化时必须脱敏位置，第一次返回可以短暂携带授权用户所需的原始证据。

## 运行环境准备

**当前部署（2026-11-02）：** 用户确认没有已有 Linux 主机，并要求先用 Mac。已按[官方 Container 要求](https://www.home-assistant.io/installation/linux/)在 Mac 的独立 Linux 虚拟机运行，不依赖 Docker Desktop：Lima2.2.1/VZ，Ubuntu24.04 aarch64，2CPU/3GiB/16GiB稀疏磁盘，Docker Engine29.1.3、Compose2.40.3。Lima官方归档及Ubuntu镜像均校验固定SHA256。主机个人目录未挂载进VM，HA数据在VM的 `/var/lib/impo-home-assistant`（0700）。既有Desktop及两个BuildKit未改动。

正式 arm64 子镜像固定为 `sha256:5881590fca108a6e6b5eb9fff1718baeddda9d6dd5b52d1594e3386fe33b4d66`，Core2026.10.4；容器已 healthy，本机8123与私人VPN HTTPS均返回200，TLS验证0。用户已完成HA账号/首次设置及Tailscale节点/Serve批准。Tailscale1.104.4安装在Linux VM，以userspace方式运行，只提供tailnet内HTTPS反代到VM回环8123；没有Funnel、子网路由、exit node或Tailscale SSH。实际域名仅保存在私有证据中。VM内回环SOCKS1055用于真实TLS自检，不转发到Mac或公网；自检不替代iPhone蜂窝测试。

当前HA版本从2026.8起在[设置→系统→网络](https://www.home-assistant.io/integrations/http/)管理HTTP。曾追加的旧式YAML虽然语法检查通过，但实际HTTPS返回400，已仅移除该新增段并保留原配置备份。改用官方UI启用X-Forwarded-For，可信代理精确为实际Docker网关 `172.18.0.1/32`；保存重启后已点击确认永久保留，实际HTTPS200。不能给整个私网段/任意代理信任，也不关闭证书验证。

维护命令：`scripts/ha-mac.sh status|start|stop`，只针对本项目VM。Linux Compose已存VM `/opt/impo-ha/compose.yaml`。Lima已配置登录启动，显式LIMA_HOME及标准Library日志；启动命令在既有VM运行时实际退出0，无服务中断。整台Mac注销/重启、休眠及离线恢复尚未实测。用户正在按已准备的HTTPS入口进行Companion登录、权限和蜂窝检查；当前不能标为iPhone定位或响铃通过。HA专用长期token已当次批准并私存0600，`GET /api/`实际200；当前mobile_app通知服务列表为空，尚需真实唯一tracker/notify绑定；令牌不得贴聊天，位置不得写共享日志。

`deploy/home-assistant-images.json`保存已核实的amd64/arm64子镜像，amd64仍未在目标主机部署。下面Desktop失败段与Linux命令保留为历史/后续迁移依据，不是当前HA未启动的结论。

### 此前 Docker Desktop 失败记录（已改用独立VM）

优先复用已有常在线 HA。本次未发现已有 HA；已实际下载官方 arm64 镜像，标签版本为 Core `2026.10.4`，`deploy/home-assistant.compose.yaml` 固定到实际下载的 digest：

```text
ghcr.io/home-assistant/home-assistant@sha256:23f4dfbb69ce76315dbc4de7915504f1c2dcecd7ca2648113a493a385972e133
```

Docker Desktop `4.87.0 (236836)` / Engine `29.7.2` 能查询和拉取，但实际 `compose up` 的容器长时间停留 `created`、Pid=0、StartedAt=0，8123未监听。为区分 HA 配置与容器引擎问题，又用无网络、无挂载的 `/bin/true` 分别试官方 HA 镜像和本机已有的 BuildKit 镜像，两者启动均在15秒内未完成。具体原因尚未定位，不能说 HA 服务通过。已终止挂起的 compose 客户端并清理本次新建容器；镜像和空私有数据目录保留。原有两个 BuildKit 容器继续运行，没有重启整个 Docker 服务。未创建 HA 用户、令牌或手机绑定，没有购买域名、服务器或订阅。

以下命令用于**已核实且已有登录权限的 Linux 主机**，不是 Mac Docker 的重试步骤；镜像和平台必须按主机实际架构选择：

```sh
uname -sm
docker version --format '{{.Server.Version}}'
# 示例仅适用于 uname 返回 Linux x86_64；aarch64 使用 images.json 的 arm64 子镜像。
export HA_PLATFORM=linux/amd64
export HA_IMAGE=ghcr.io/home-assistant/home-assistant@sha256:21935614df6d9f24f680a1ef749f0570d2d6b7936c606c0a44253ae875865c04
export HA_CONFIG_DIR="$HOME/impo-home-assistant"
mkdir -p "$HA_CONFIG_DIR"
chmod 700 "$HA_CONFIG_DIR"
docker compose -p impo-phone -f deploy/home-assistant.linux.compose.yaml config -q
timeout 180s docker compose -p impo-phone -f deploy/home-assistant.linux.compose.yaml up -d --wait --wait-timeout 150
docker compose -p impo-phone -f deploy/home-assistant.linux.compose.yaml ps
# 服务可访问仅证明 HA 前端；尚不证明账号、手机绑定或蜂窝网络。
curl --fail --max-time 5 http://127.0.0.1:8123/
# 停止并保留用户数据
docker compose -p impo-phone -f deploy/home-assistant.linux.compose.yaml down
```

初始用户与密码由用户本人通过 HA onboarding 设置。不要使用示例密码或在聊天中传令牌；此处尚无可交付的手机实体和通知服务。已有 Linux 常开主机可复用以下结构，并固定相应平台的待验证镜像：

```yaml
services:
  homeassistant:
    image: ghcr.io/home-assistant/home-assistant:<verified-version-or-digest>
    restart: unless-stopped
    environment:
      TZ: Asia/Shanghai
    volumes:
      - ./ha-config:/config
    ports:
      - "127.0.0.1:8123:8123"
```

此草稿只在主机回环暴露 8123；随后应使用现有、有效证书的 HTTPS 反向代理或已经验证的 VPN 路径。自行选择证书和公网暴露方案后仍要分别验证：适配器 → HA、iPhone Wi-Fi → HA、iPhone 蜂窝 → HA、HA → 官方推送通道。仅访问 `localhost`、局域网地址或 web dashboard 成功均不等于手机后台回报可达。Mac Docker Desktop 的网络行为不能直接替代 Linux 主机部署验证。

## 模拟验证与实机验收

```sh
/usr/bin/python3 -m unittest discover -s tests -p test_phone.py -v
```

测试使用本地假 HA，覆盖位置时间缺失/过期、刷新一次/超时、状态变新却 GPS 新鲜度未知、iOS payload、通知提交与发声分离、并发/重启/崩溃去重、碰撞、错误目标与参数、deadline、私密 journal、网络超时和安全错误。**模拟通过不等于手机实机验收通过。**

真实验收前统一准备：HA 版本和 URL、绑定实体/通知服务、令牌注入方式、iPhone 型号/iOS/Companion/Impo 版本、定位 Always 与 Precise、后台刷新、通知和关键通知权限；记录手机当前网络和 HA 外网可达性。每项填写实际定位证据、刷新状态、提交状态和现场听测结果：

| 场景 | 位置证据/刷新 | 提交状态 | 现场实际发声 | 当前状态 |
| --- | --- | --- | --- | --- |
| 锁屏、后台、Wi-Fi | 待测 | 待测 | 待测 | 未实机验收 |
| 锁屏、后台、蜂窝 | 待测 | 待测 | 待测 | 未实机验收 |
| 静音 | 待测 | 待测 | 待测 | 未实机验收 |
| Focus / 勿扰 | 待测 | 待测 | 待测 | 未实机验收 |
| 断网或关机 | 应如实降级，不能声称在线 | 待测 | 待测 | 未实机验收 |
| 关键通知权限关闭 | 待测 | 待测 | 待测 | 未实机验收 |
| 用户划掉 Companion | 待测 | 待测 | 待测 | 未实机验收 |
| 真实硬件语音 → Impo → 手机 → 原硬件反馈 | 待测 | 待测 | 待测 | 未实机验收 |

同一稳定 ID 重发、网络结果不确定和服务重启后重发也要记录没有新通知被主动派发，不能通过换 ID 掩盖重试。现场确认声音仅针对具体这次测试，不得升级为未来所有 submitted 都实际发声的保证。

## 官方依据

以下链接均在 **2026-11-02** 在线核对，官方文档可能继续变更；部署时同时记录实际 HA 和 Companion 版本。这里只摘要与实现有关的事实：

- [官方 REST API](https://contributors.home-assistant.io/core/internals/rest-api/)：Bearer 认证、绑定实体 GET、notify service POST；服务响应不是手机物理执行证据。
- [官方请求位置更新](https://companion.home-assistant.io/docs/notifications/notification-commands/#request-location-updates)：iOS `request_location_update`，后台时间有限，可能失败。
- [官方 commands.md 原文](https://github.com/home-assistant/companion.home-assistant/blob/master/docs/notifications/commands.md)：命令表的 iOS 平台适用性。
- [官方手机位置](https://companion.home-assistant.io/docs/core/location/)：位置上报触发来源和系统后台条件。
- [官方关键通知](https://companion.home-assistant.io/docs/notifications/critical-notifications/)：`push.sound.name/critical/volume` 结构。
- [官方 received.md 原文](https://github.com/home-assistant/companion.home-assistant/blob/master/docs/notifications/received.md)：Android 图标限定 `confirmation` 回执的适用平台。
- [官方 Companion 初始化和权限](https://companion.home-assistant.io/docs/getting_started/)：iOS 定位、通知和关键通知授权。
