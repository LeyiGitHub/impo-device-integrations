# 接入方式与历史方案状态

更新：2026-12-14。按最终采用的实现标注；源码存在不等于该方案仍在使用。

## 最终采用的方式

聆思盒子和 ESP32 设备使用设备侧原生 IMPO 固件：设备自行联网、完成官方配对、注册、语音与命令收发。对应设备日常运行不依赖此前的 Mac USB / 局域网网关，也不依赖旧 ACK 小微 / 王道长云桥。

| 设备 | 当前实现入口 | 旧方案状态 |
| --- | --- | --- |
| 云宝、小聆、小周（含原小微/王道长盒子的历史身份） | [ARCS 原生固件仓库](https://github.com/LeyiGitHub/impo-arcs-mini-firmware)、[本仓库源码快照](../current/impo-arcs-mini-firmware/) | 原生聆思对话叠加 HTTPS/WSS 云桥、USB 桥接均为历史方案，已暂时放弃 |
| 球球 / 摩突突 | [原生 ARCS 移植](../current/firmware/motutu-native/) | Mac USB / 网关适配器退役，保留源码用于回溯 |
| ESP32 小蜘蛛 | [原生固件](https://github.com/LeyiGitHub/impo-esp32-spider/tree/main/firmware/native) | 原厂固件配 Mac 局域网网关为历史方案，已暂时放弃 |
| ESP32 Watcher | [原生 SDK 三分钟录音分支](https://github.com/LeyiGitHub/impo-gadget-sdk/tree/codex/watcher-ptt-3min-20261204) | 最终采用设备侧原生固件 |
| ESP32 EchoEar / 喵伴 | [板级、语音与配对移植](../current/firmware/echoear/) | 最终采用设备侧原生固件 |

这里的“直连”是设备自己运行 IMPO 客户端、无需我们旧应用桥接层；官方国内 TCP/TLS 透传入口仍属于原生 SDK 的网络路由，不能与旧 Mac/ACK 业务桥混为一谈。设备是否当前在线、现场声音/动作和长期稳定性仍以各设备验收记录为准。

## 历史代码怎么识别

以下目录/入口标为历史方案，仅供研究、对比和恢复设计，不作为新部署推荐，也不要与同一设备的原生直连固件同时启动：

- `listenai/native/`、`current/firmware/wangdaozhang/`、`current/firmware/xiaowei/`：旧聆思端侧扩展，保留原对话并连旧服务。
- `bridge/impo_devices/wangdaozhang_service.py`、`xiaowei_service.py` 及 `current/` 下对应模块：旧盒子桥接服务。
- `current/impo_devices/motutu_usb.py`、`motutu_link.py`：球球的旧 Mac 接入路径。
- `current/deploy/Dockerfile.wangdaozhang-network`、`Dockerfile.xiaowei-network` 及历史部署配置：旧桥接构建/部署参考。
- 小蜘蛛仓库 `gateway.py`：原厂固件的旧局域网网关。

`bridge/` 是 2026-11-19 历史工程快照，`current/` 是后续工作目录归档；两者都含历史代码，目录名不能替代本页的方案状态。共用协议、任务账本、Reachy/Linux 适配器等没有因此全部弃用。

## 其他项目的边界

小新 EC800M 云桥、HA 摄像机/传感器网关、Reachy/Linux 和 Android 显示端按各自实现判断；本次不将其统一改称 MCU 固件直连。星智 Cube 是历史原生实验，已恢复原固件；StackChan 仅有源码参考；家庭日历未接入 IMPO，均不列为当前直连设备。

历史源码与既有验收记录保留。此次只修正文档和代码注释，不启停服务、不重新配对、不刷写设备。
