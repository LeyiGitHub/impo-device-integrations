# IMPO 设备接入工程

本仓库汇总设备接入源码、最终采用的方式和历史方案。**聆思盒子、ESP32 的最终方案是设备侧原生直连 IMPO；此前的 Mac / USB / ACK 业务桥接方案已暂时放弃，仅保留历史代码。**

先读 [接入方式与历史方案状态](docs/CONNECTION_STATUS.md)，再查看 [设备仓库与源码地址](docs/DEVICE_REPOSITORIES_20261214.md)。

## 当前源码入口

| 设备 | 源码 |
| --- | --- |
| 云宝、小聆、小周 | [ARCS 原生固件仓库](https://github.com/LeyiGitHub/impo-arcs-mini-firmware)；[本仓库开发快照](current/impo-arcs-mini-firmware/) |
| 球球 / 摩突突 | [原生固件移植](current/firmware/motutu-native/) |
| ESP32 小蜘蛛 | [原生固件仓库](https://github.com/LeyiGitHub/impo-esp32-spider/tree/main/firmware/native) |
| ESP32 Watcher | [原生 SDK 三分钟录音分支](https://github.com/LeyiGitHub/impo-gadget-sdk/tree/codex/watcher-ptt-3min-20261204) |
| ESP32 EchoEar / 喵伴 | [板级与原生语音适配](current/firmware/echoear/) |
| Reachy、LanderPi、Android 显示端、小新、HA | [完整索引](docs/DEVICE_REPOSITORIES_20261214.md)，按各自实现和验收记录阅读 |

原生设备自行完成配对、IMPO 会话、语音及命令收发。官方国内 TCP/TLS 中继属于 SDK 网络路由，不是已放弃的应用业务桥接层。

## 目录与历史方案

- `current/`：2026-12-14 归档的工作目录源码，包含原生实现和明确标注的历史模块。
- `bridge/`、`listenai/`、`esp32/`：2026-11-19 / 20 的工程材料与历史方案。旧聆思桥接启动命令仅供回溯，不是当前部署入口。
- `sdk/`、`artifacts/` 和 [v2026.11.20 Release](https://github.com/LeyiGitHub/impo-device-integrations/releases/tag/v2026.11.20)：固定依赖和历史资源。
- `docs/`：设备索引、方案状态及版本记录。

[聆思历史桥接说明](listenai/README.md)与[历史共用桥接说明](bridge/README.md)保留供研究。共用框架及仍在使用的其他设备适配器不因旧盒子方案退役而统一弃用。

设备最终采用直连，不代表全部声音、动作或长期稳定性已通过验收；按对应设备记录核对。StackChan 仅为源码参考，家庭日历未接入 IMPO。

本仓库已公开，可查看和克隆。设备身份、密钥、配对、整机备份和运行账本不入库。第三方版权及许可见 [THIRD_PARTY.md](THIRD_PARTY.md)。

```sh
git clone https://github.com/LeyiGitHub/impo-device-integrations.git
```
