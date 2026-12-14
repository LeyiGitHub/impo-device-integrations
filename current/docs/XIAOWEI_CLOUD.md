# 小微 ACK 云端接入

2026-11-23：小微的 Impo 任务桥、WSS 中继、设备认证 token broker 和 HTTPS 待机控制已迁入现有开发 ACK 的 `test/impo-xiaowei`。沿用今天重新绑定的个人 Gadget、物理芯片、原故事和任务/播放账本；迁云沿用现有配对；随后仅更新CP，修正公网控制的计时起点。Mac 原服务已卸载、禁自启，旧 plist 移出 LaunchAgents，冻结配置拒绝启动。

## 当前链路

```mermaid
flowchart LR
    D[小微盒子] <-->|HTTPS / WSS| A[现有 ALB 公网入口]
    A <--> X[ACK 独立小微桥]
    X <-->|官方 WSS| C[小微云主对话]
    X <-->|独立 Gadget Noise 会话| I[Impo]
    I --> R[账户内已授权设备]
```

王道长和小微共用现有 ACK、节点、ALB/域名与基础镜像，各有独立 Deployment、进程、认证和持久状态。王道长 Deployment 未修改。小微普通问答仍由官方小微云负责，音频经小微桥透传，设备任务交给 Impo。

公网主机为 `gateway-test.dbpi.cloud`，全部使用 443：

| 路径 | 作用 |
|---|---|
| `/v1/device/session-token` | 固定来源和角色的设备认证 token broker |
| `/v1/device/control` | 固件兼容的固定 HTTPS 心跳及 start/stop 入口 |
| `/impo-xiaowei/session` | 设备认证 WSS 音频与工具中继 |
| `/impo-xiaowei/healthz` | 不含身份、凭据或设备状态的进程健康检查 |

只新增这四条精确路由。broker/control 校验芯片及逐设备 Bearer；WSS 只接受该 broker 实际签发且未过期的 token，并精确校验配置的公网 Origin。公网 Host/转发头不决定可信 Origin。设备校验 DigiCert Global Root G2 和公网主机名；ALB 到小微 Pod 使用 HTTPS。两段官方小微/Impo 出站验证保留。密钥不进入镜像。

## 部署与持久状态

- 镜像：`lifelikecloud-dev-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/impo-xiaowei@sha256:238ab0980a93e1046f688dbc73c487fc02c1989d4890afd71bf027310aef5355`，linux/amd64。
- 单副本 Recreate，request 100m CPU / 128Mi，limit 250m CPU / 512Mi。部署时使用现有配额剩余空间，没有调整其他服务；初次运行采样为 12m CPU / 28Mi，非容量或长期性能保证。
- 独立 PV/PVC `impo-xiaowei-state`，节点本地 hostPath、Retain；不是跨节点高可用存储。状态目录 `/var/lib/impo/state`，配置及后端 TLS 在 `/var/lib/impo`，UID/GID10001、目录0700、文件0600。
- 平台开发者管理 key 不进入 Pod；仅保存小微原有运行所需的上游凭据、设备认证及其 Impo 配对。
- 源码入口：`impo_devices/xiaowei_service.py`；模板：`deploy/xiaowei-network-k8s.example.json`；构建上下文仅由 `scripts/package_xiaowei_cloud.py` 白名单生成；未包含本地状态。

源身份为 `impo-xiaowei-ae66d0e5a0014b858d69fb80d18ab65c`，芯片 `f17c0a1a5628d2ad`。迁移先停 Mac、禁自启并取得原 run.lock，再用 SQLite backup 导出三份运行数据库，逐表核对行内容和文件哈希后导入；只有导入核验后才激活云端。账本中旧 unknown/cancelled 不恢复为待执行。原发布故事《一双草鞋的长征》version2及摘要保留。

## 已取得的证据

- 本机66项小微相关测试通过；Linux amd64、0.25 CPU预算下65项网络相关测试通过，排除一项依赖 Mac ADB 路径的旧 USB 测试。首次 Linux 检查的环境失败原样保留。
- 公网设备认证 broker、WSS→官方云真实 hello、24kHz/mono/60ms 回读通过；未认证 broker/control 分别拒绝401/403。
- 云端沿原个人 Gadget 注册、订阅通过；盒子新地址独立 KV 读回，CA提交收到设备确认；此配置切换阶段没有刷固件。
- 正式 Impo `device.health` 返回实际芯片、boot、近期鉴权心跳及 physical_online=true；`story.status` 读回原故事、版本和摘要。
- 正式一次 `speaker.say` 请求 `b4b7ea46-d264-4421-b6e5-42928026a2a4`，设备 HTTPS 控制请求 `b4d14b1b6b87491e9696bce557e70598`；设备匹配回执、cloud_tts_started和本机被动日志的实际PLAYING均取得，用户确认完整听到“小微云端迁移测试成功”。服务返回submitted，不冒充固件播放完成回执。
- 用户真实语音“查询瑞奇机器人的在线状态。”创建唯一任务 `xw-a4f60c013dd94e23aea7902e69aa21c8`，原关联平台回复和原轮工具结果回传均核对，用户确认听到查询回答。本助手没有派发瑞奇运动、拍照或开启语音；用户随后另有“扭头转向我”“往右转”的自然语音委托，平台返回澄清和右转描述，该两笔不计入本轮助手的动作精度验收。
- 用户已将小微从 Mac USB 断开并独立供电开机；ADB列表为空，新的boot `3b389a786a438d84d976d2004b14e147` 持续提供鉴权心跳，证明新地址和CA跨独立供电重启生效。正式冷启动短句 `c903dd50-2ec6-499f-b153-f69dae084e13` 取得匹配新boot的start回执与cloud_tts_started；该次听感没有另行确认。

**原停止失败与修复**：独立供电后的正式 `speaker.stop` 请求 `c8cf9ee0-6191-4f30-b200-d9b369e83668` 收到 `network_control_expired`，原账本仍为unknown，未重新排队、未重发。原固件在TLS建连前读取设备tick，TLS准备阶段会消耗2秒有效期。修复把tick更新及心跳序列化移至证书校验和TLS握手完成后，保留原2秒期限、boot/seq绑定和唯一ID去重；没有绕过过期拒绝。该机制由源码支持，但原失败没有逐阶段计时，不能证明唯一原因。

修复只写芯片 `f17c0a1a5628d2ad` 的 `app` 分区 `0x600000`，新CP 3,478,160字节，SHA256 `8eb52cab1ac62dd9561b71e2e707c17d16465ee03f1a6c68fe90cdaabdb1eebc`。独立USB读回与候选完全一致；`0x40000..0x600000` 和 `0xA00000..0x1000000` 写前写后实时读回逐字节相同。Boot1.1.9限制普通recovery从地址0读取，前256KiB采用历史完整备份并在写前、写后分别由设备SHA256核验，均为 `213837eabf4f5293473f7d8d9f953ce75fb513ab274cbb5621079a10b05d20e6`；没有把该段称为本次USB完整读回。原Boot、AP、资源、KV保留。首次USB状态超时和受保护区域读取失败均发生在写入前；随后只发送一次CP写入。通用 `adb reboot` 退出1，最终用Boot shell的 `reboot` 恢复正常应用启动。

修复后新boot `dd670bdc70941e7b283d75304b87dced` 恢复鉴权心跳。正式新播报 `de7f4511-735f-4a70-b8a9-d776e51e54d9` 取得cloud_tts_started；独立新停止 `8df109fa-9434-4e95-9846-f29b5d399ef9` 对应网络请求 `1680b07ed6e14b3c844aa7282f043185`，匹配该boot、control_changed=true、device_session_closed=true。随后心跳connected/active/uploading均为0，旧过期请求仍为unknown。该轮USB仅用于被动日志，正式控制经过Impo和ACK的HTTPS通道；修复后独立供电及真实语音复验尚待现场确认。

真实C验证器ASAN/UBSAN通过：覆盖长TLS准备后的新tick、2秒边界仍拒绝、tick回绕、错误boot/seq/动作及重复；原板型 `arcs_mini` 的CP增量构建通过。可审阅源码及哈希见 `firmware/xiaowei/`，实际构建源码在 `xiaoweisoul/firmware/apps/arcs-mini/`。

私有证据、备份、源/目标哈希、接口预检、最初失败及修正、设备配置切换日志位于 `.bridge/xiaowei-cloud-20261123/`。原CA完整大段Shell读回会截断：恢复文件采用此前已确认写入的备份，核对其原始哈希、当前KV长度与可读前803字节；没有把截断输出补齐后宣称完整实机读回。

## 更新与回滚

迁移后 ACK 上的身份令牌、任务及播放账本是最新权威；不得直接启用冻结的 Mac 副本。运行实例只有一个，未来升级先停接单、结束当前语音并确认任务已终结，显式停旧实例，再启动新版本。

回滚流程：先保存 ACK 最新状态并阻止新接入，移除 activation-approved 后将 Deployment 缩到0、确认进程退出；以等待激活的维护实例挂原PVC，导出停机后的最新配对、聊天状态和三个数据库并校验，再停止维护实例。把最新状态合并回Mac，恢复受限备份中的Mac配置、原URL和CA，确认云端未运行后才重新加载原LaunchAgent。新旧端不可同时注册同一身份，未知任务不重发。单纯回退代码也必须保留当前账本。原Mac配置备份为证据目录中的 `mac-service-config-before.private.json`，设备恢复值为 `device-settings-before.private.json`。

公网共享证书本次读回有效期截至2026-12-14 07:59:59（北京时间）；需在到期前通过现有域名证书维护流程续期。内部后端证书截至2027-11-23，私钥单独持久保存。当前仍为开发ACK/test和开发产品清单，不是production发布；单节点故障、长期稳定性、Mac实体关机和完整故事播放未在本轮验收。
