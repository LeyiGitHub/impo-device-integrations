# LanderPi IMPO 国内中继调整（2026-12-11）

**已部署，并确认控制连接和设备 API 经过国内中继。** 17:28:49 原地址 `172.16.9.36` 恢复可达，SSH 公钥与已保存密钥一致，随后读到同一 machine-id。此前超时与未发现的记录保留；不能据短时恢复确定先前不可达原因。

## 改动与部署

- `impo_devices/landerpi.py`：CameraService 为 Noise WebSocket 注入国内 connector，并在整个官方 SDK run 生命周期绑定设备 API 传输，覆盖首次 VM 查询与凭据刷新。
- 新增 `impo_devices/landerpi_route.py`，复用既有 `motutu_link.GatewayRoute`。TCP `gadget.itoy.cn:9443`，业务证书名/SNI/Host `gw.itoy.cn`，地区查询带 `name=gw.itoy.cn`。保留证书验证、地区选择、连续三次失败后十分钟直连回退；不重放不确定 POST。
- 新增不含凭据的 `route-noise.json`、`route-device-api.json`（0600），记录时间、结果、路由选择、失败次数、回退剩余时间；Noise 成功另记录实际 TCP peer。选择策略与实际对端分开标注。
- 18 项测试通过：LanderPi接线/生命周期、真实 SDK fetch/refresh 协议、TLS/Host/端点一致、失败不重投与回退、唤醒和追问恢复。只有既有 audioop 弃用提示。

部署前，线上 landerpi.py SHA256 与本轮写前基线一致；目标设备身份匹配，motion.status 报告 busy=false、grip_pending=false，本次启动无唤醒对话记录、未发现播放进程。受信设备 websockets 17.4 支持所需传输参数。按这些只读维护窗口证据执行部署，未把它称为完整硬件闲置验收。

17:30 左右，仅安装 landerpi.py、landerpi_route.py、既有 motutu_link.py 三份文件，导入检查通过，仅重启 `landerpi-impo`。**运动服务 PID 保持2030，未重启。** 没有修改固件、Wi-Fi、配对身份、产品/指令清单、动作/雷达/摄像头逻辑、本地ASR或媒体地址，未发声、执行动作或重放任务。

设备备份：`/var/backups/landerpi-route-20261211-alO2g6`，目录0700，含原源文件、服务单元和私有配对备份。配对文件随后由 SDK 正常轮换凭据，因此其文件哈希发生变化；node_id、noise_host、api_url_v2 与备份一致，未重新配对或恢复旧凭据。

## 实机验证

| 检查 | 结果与边界 |
|---|---|
| 控制连接 | 17:31:01 日志 `registered with the Impo`；实际进程 PID25575 的 TCP 为 `39.108.110.91:9443`，与 Noise peer 记录一致，无公网443控制长连接 |
| 设备API | 本机真实只读 fetch_vms 返回200，1条VM；捕获地区查询和API实际TCP均为 `39.108.110.91:9443`；没有建立第二控制会话 |
| 凭据刷新 | SDK启动生命周期内日志记录 device token rotated，与国内API适配作用域内的HTTP响应对应；没有强制轮换。没有对这次自动刷新单独抓包，实际TCP逐请求采样另由后续只读API证明 |
| 路由状态 | CN、official_china_relay、失败计数0、回退剩余0；地区策略仍允许后续失败回退，不能据本次成功保证永久使用中继 |
| 服务与源文件 | 两服务active，NRestarts=0；三份安装文件SHA256与部署包一致，link.py保留原哈希；motion进程未变 |
| 语音 | chat/TTS使用既有Noise会话；本地唤醒模型重新加载。没有真实问答、出声、收音完整性或延迟验收；此前启动日志有唤醒输入重试/采音overrun，未在本次路由修复中宣称解决 |

宿主无凭据探测也已通过官方 SDK User-Agent 的 /health 200；默认 Python UA 被 Cloudflare 返回403/1010，原样保存，未将其误当TLS失败。设备侧正式API正常。

## 证据与回滚

私有目录 `.bridge/route-fix-landerpi-20261211/`，目录0700，证据文件0600：

- `rediscovery/`：当前接口、mDNS、地址/SSH公钥重新发现、设备身份/基线及闲置依据；未向其他局域网主机提交登录凭据。
- `deploy.private.log`、`package-manifest.private.json`、`landerpi-china-route.tar.gz`：安装、精确源文件哈希、保留的可部署包。
- `live.private.json`、`stability.private.json`：独立设备读取、三次短时连接快照；短测不能替代长期稳定性。
- `api-live.private.json`：设备侧真实API状态与实际TCP。
- `tests.private.log`、`host-route-probe.private.json`：18项检查和宿主无凭据验证。

回滚时先核对现行代码未被后续任务更新并确认闲置，只停止 landerpi-impo，将备份中的原 landerpi.py 恢复；新添加的两个模块在确认不被后续代码引用时可移走，再启动该服务。**保留当前配对和账本，不用 pairing.before 恢复已轮换的旧凭据。** 不重启 motion、网络或整机。
