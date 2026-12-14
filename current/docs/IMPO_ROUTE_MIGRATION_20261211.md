# IMPO 公网直连设备国内中继迁移

2026-12-11 用户授权修复，并允许分成独立会话并行执行。统一路线为 TCP `gadget.itoy.cn:9443`、业务 TLS/SNI/Host `gw.itoy.cn`，控制 WebSocket 和设备 API/refresh 必须同时覆盖。保留各设备原配对、功能及任务账本，媒体来源另行判断。

| 工作项 | 会话 | 当前进度 | 结果文档 |
|---|---|---|---|
| 小新 EC800M ACK 云桥 | 小新 IMPO 国内中继修复 | 已部署并证实控制/API 经国内中继；157 项测试通过，现场语音待验 | [小新结果](IMPO_ROUTE_FIX_XIAOXIN_20261211.md) |
| 小米电视 / OnePlus 8 / X6 | 电视与客厅屏 IMPO 国内中继 | 中继传输实测通过、两个原签名 APK 就绪；三台 ADB 不可达，未安装 | [屏幕结果](IMPO_ROUTE_FIX_DISPLAYS_20261211.md) |
| HA 家庭事件网关 | HA 网关 IMPO 国内中继修复 | 34 项检查及维护包完成；盒子在其他局域网，未部署，通知仍暂停 | [HA 结果](IMPO_ROUTE_FIX_HA_20261211.md) |
| LanderPi | 本审计/汇总会话 | 已恢复受信连接并部署；控制实际 TCP、设备 API 均确认国内中继，18 项检查通过 | [LanderPi 结果](IMPO_ROUTE_FIX_LANDERPI_20261211.md) |
| Reachy | 原 Reachy 修复会话 | 原任务已完成国内控制/API、10 分钟观察及用户现场验证；本任务未重复操作 | [Reachy 结果](REACHY_CHINA_RELAY_20261211.md) |

原生云宝、小聆、小周、Watcher、球球、小蜘蛛、喵伴当前都有国内策略/历史证据，不盲目重刷；如后续只读复查证实某台处于公网 fallback，应按它的当前芯片和固件另行修复。旧小微/王道长及 Mac 网关按实体去重，不重新激活旧配对。

审计和当日入口复验见 [设备审计](IMPO_DEVICE_ROUTE_AUDIT_20261211.md)。本表为执行跟踪，不代表所有设备已部署或验收。
