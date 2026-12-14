# HA 国内中继维护包

目标仅为 `local_impo_ha_events` / `app_local_impo_ha_events`。本包没有执行部署。
已有受信 HA 宿主机终端可用后，先核对盒子身份、当前应用镜像、源码哈希、版本和状态；勿以本机旧配对覆盖盒子。

1. 运行只读预检：`docker exec -i app_local_impo_ha_events python3 - < deploy/ha-events-app/route_preflight.py`。保存输出和 `docker inspect app_local_impo_ha_events` 到 0700 私有目录、0600 文件。预检应显示 forwarding=false、pending_connectivity_request=false。若不符，停止维护并核实，不消费测试请求、不通知、不回放。
2. 查看本应用近期日志并确认没有进行中的命令/拍照/播放；重新采集源码哈希，与维护开始时的基线比较。当前网络不可达，因此本包没有可用于盲部署的设备源码基线。
3. 备份当前镜像（按 image ID 加回退标签并 docker save）、本应用源文件及部署记录。用 `docker inspect` 确认实际镜像和 `/data` 绑定位置，不假定旧文档路径仍有效。备份含凭据，不得公开。
4. 在私有构建目录展开包，使用当前应用的本地镜像 ID 作为 BUILD_FROM：`DOCKER_BUILDKIT=0 docker build --pull=false --build-arg BUILD_FROM=<当前应用镜像ID> -f deploy/ha-events-app/Dockerfile -t impo-ha-route:20261211 .`。不下载基础镜像，不重启 Supervisor 或 HA Core。当前镜像兼容性需要现场确认，尤其 websockets 的 `proxy` 参数支持。
5. 构建成功后，仅停止本应用；再次确认没有其他维护者改动源码或镜像。应用停止后备份完整实际 `/data`，包括现用 pairing、settings、SQLite 和 WAL/SHM。校验备份归档可读取且有 SHA-256。保留产品绑定、原生功能与账本。
6. 按当前 Supervisor 安装记录将新镜像标记为本应用实际引用标签，仅启动本应用。不要使用会下载镜像的常规 rebuild，不启动第二个网关实例。保留原镜像标签以便回退。
7. 只读核验：源码 SHA-256 与包清单一致；版本 0.3.4、forwarding=false；原 node/product 与配对身份一致；Noise 注册成功；状态 `impo_transport` 与实际容器网络 socket 对端均对应国内中继。读取 `/proc/net/tcp{,6}` 或宿主机网络命名空间，国内首跳应是 gadget.itoy.cn 的当前解析地址、9443。状态路由选择本身不是实际 socket 证据。只读 `/identity` 健康检测可等待其自然发生，不发聊天或设备命令。
8. API 路由单列核验：本轮离线测试已覆盖 fetch_vms 和 refresh 的 URL/认证保留；现场应读取正常生命周期产生的 API 结果及 TCP 对端，勿手动强制刷新令牌或开启第二会话。若没有自然刷新证据，报告刷新运行态尚未验收。
9. 检查无人员通知、无历史消息重放、摄像头取流应用未改动。失败时仅停止本应用、恢复原镜像标签并启动原应用；使用已轮换的现用配对，不用旧备份覆盖新令牌。SQLite 恢复需独立评估，不能将已消费事件回退为待发送。

官方策略：TCP gadget.itoy.cn:9443，TLS/SNI/Host gw.itoy.cn；地区查询带 name=gw.itoy.cn。查询失败可能直连；三次中继失败后允许十分钟直连。状态报告回退剩余秒数和失败计数。媒体 URL 保持原处理路径，摄像头和 BLE 不是新增 IMPO 连接。
