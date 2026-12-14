# HA 家庭事件网关国内中继修复（2026-12-11）

## 结果

**代码与可部署维护包已完成；盒子不可达，尚未部署或完成设备运行验收。**

北京时间 17:18–17:23 左右，既有 HA 地址 `192.168.31.47` 的 SSH 22、网页 80、8123、4357 均超时；17:22 再测 80/22 仍超时。当前 Mac 对该地址经 en0 默认路由、网关 `172.16.8.1`，不是历史 YXCJ 的 192.168.31.x 局域网。不能据此断言 HA 离线、地址已变或服务故障。未切换 Wi-Fi、未操作桌面 IMPO、未连接新的控制会话。

历史可信记录指向 HAOS 18.3 / Core 2026.11.3、宿主机 `192.168.31.47`、应用 `local_impo_ha_events`，12-10 已恢复自动启动及在线；工作区当前程序为 0.3.3。**本轮未能核对盒子实际版本、镜像、现用配对、闲置状态、源文件基线或 socket，历史信息不当作本轮实测。**

## 改动

- `impo_devices/ha_events.py`：版本 0.3.4；每个 Noise 会话传入 `route.connect`，服务整个生命周期绑定 `device_api_transport(route)`，设备 API 与凭据刷新沿用 SDK 协议及现用凭据。未更换 node/product 或复制本机旧配对。
- `impo_devices/ha_route.py`：复用原有 `motutu_link.GatewayRoute` 和 API 适配器，只扩展 HA 状态观测。TCP 为 `gadget.itoy.cn:9443`，业务 TLS/SNI/HTTP Host 为 `gw.itoy.cn`；地区查询含 `name=gw.itoy.cn`，系统证书及主机名验证保持开启。
- `status.json` 新增 `impo_transport`：选择目标、TLS 策略、中继连续失败次数、路由缓存及直连回退剩余秒数。明确标记 `transport_selection_not_socket_peer`，不能拿状态选择替代实测 TCP peer。
- 保留官方地区与 fallback 语义：地区查询失败可直连；中继连续三次失败后直连十分钟。刷新 POST 的不确定失败不透明重发。
- 自动事件转发逻辑保持原有显式开关；现有记录为 `events_forwarding_enabled=false`，本轮未改任何运行设置或请求。未发送聊天、人员事件、历史任务、声音或动作；摄像头取流、蓝牙传感器、媒体 URL 路径未改。
- 新增自身测试和 `deploy/ha-events-app/route_preflight.py`、`ROUTE_DEPLOY.md`，用于恢复受信设备访问后的只读核验、闲置确认、离线构建、私有备份、单应用部署及回退。现有 Dockerfile/config 未改。

共用 `motutu_link.py`、`link.py`、vendor、Reachy、其他设备及服务均未修改。各次写入前检查目标基线或目标不存在；原有测试和部署配置哈希再次检查一致。

## 验证

执行：

```sh
.venv-impo/bin/python -m unittest tests.test_ha_route tests.test_ha_events tests.test_motutu_link tests.test_ha_camera tests.test_ha_tuya -q
```

**34 项通过**。覆盖真实 SDK fetch_vms/refresh 的请求与认证保留、TLS 主机名与国内 TCP 目标、WS 传输、失败不重放、三次失败和十分钟回退；HA 运行集成确认同一个选择器用于 Noise 和 API，退出后恢复 SDK 模块绑定；事件暂停、去重和原摄像头命令回归通过。均为离线受控测试，不使用真实设备凭据。

维护包独立展开后，逐文件 SHA-256 清单通过，使用既有测试虚拟环境导入打包的 `ha_events`/`ha_route` 成功。没有执行 Docker 构建，设备镜像及其 websockets 版本兼容性须现场核对。

## 待部署产物与阻塞

私有证据目录：`.bridge/route-fix-ha-20261211/`，目录 0700、文件 0600。

- `ha-route-0.3.4-20261211.tar.gz`：46 个源文件/部署说明/SDK 文件及清单，不含配对、令牌、设置和账本；SHA-256 `144508d494d6b37bdf13c725e40399b9036a98dafb7edda40e226c8582a2480a`。
- `baseline.private.json`：修改前工作区受管文件 SHA-256。
- `reachability.private.json`、`reachability-final.private.json`：两轮设备可达性及本机路由。
- `tests.private.log`、`package-smoke.private.log`、`package-manifest.private.json`：测试、包完整性与导入验证。

唯一前置阻塞是恢复到该盒子的受信可达路径，之后才能核对身份和现行版本、确认闲置、备份并部署单个应用。不需要再次请求可逆部署许可；不能在当前不可达状态宣称已部署。部署时必须保持 forwarding=false，且不得消费遗留 `connectivity-test.request`。预检发现该文件时停止维护、先核实来源。

现场验收仍需：实际 TCP 国内首跳、Noise 注册和正常加密健康检测、API 正常生命周期及刷新路由、回退状态、现用身份/账本保留、无历史回放及无自动通知。摄像头既有取图故障不在本轮路由修复中宣称解决；摄像头和 BLE 均不是额外 IMPO 直连节点。
