# IMPO 设备代码仓库汇总

核对日期：2026-12-14。GitHub 账号：LeyiGitHub。

综合仓库 https://github.com/LeyiGitHub/impo-device-integrations 为私有仓库，需要账号权限。
`current/` 是本次补传的当前源码，保持本地模块相对目录；原有 `bridge/`、`listenai/`、`esp32/` 和 v2026.11.20 Release 保留历史快照。独立设备仓库和分支见下表。

| 设备 / 方向 | 仓库及源码入口 | 说明 |
| --- | --- | --- |
| Reachy Mini / 瑞奇 | [综合仓库 current/](../current/)，入口 [reachy_gadget.py](../current/reachy_gadget.py)、[说明](../current/REACHY_MOBILE.md) | 已补传当前桥接、动作、语音、媒体与部署源码 |
| LanderPi 小车 | [landerpi-impo](https://github.com/LeyiGitHub/landerpi-impo)；[综合仓库适配器](../current/impo_devices/landerpi.py) | 独立仓库已存在，本次也归档共用工程中的适配代码 |
| ESP32 小蜘蛛 | [impo-esp32-spider](https://github.com/LeyiGitHub/impo-esp32-spider) | 原固件网关及原生固件，main 与 codex/spider-native 均已存在 |
| 云宝 / ARCS Mini | [impo-arcs-mini-firmware](https://github.com/LeyiGitHub/impo-arcs-mini-firmware) | 可复用 SDK、产品配置、板级及语音固件；[最新本地开发快照](../current/impo-arcs-mini-firmware/) 包含尚未提交的 Wi-Fi 工具，未作新增固件验收 |
| 小聆 / ARCS Mini2 | [同一 ARCS 固件仓库](https://github.com/LeyiGitHub/impo-arcs-mini-firmware)；[Mini2 SDK 分支](https://github.com/LeyiGitHub/impo-gadget-sdk/tree/codex/arcs-mini2-sdk-robin) | 区分底层 ListenAI 0.1.6 / 0.1.8，按设备 AP 选版 |
| SenseCAP Watcher | [impo-gadget-sdk 三分钟录音分支](https://github.com/LeyiGitHub/impo-gadget-sdk/tree/codex/watcher-ptt-3min-20261204)；[构建与移植入口](../current/firmware/watcher/) | 三分钟 PTT 分支已上传，保留旧 0.1.1 分支 |
| EchoEar-2ST / 喵伴 | [综合仓库 current/firmware/echoear/](../current/firmware/echoear/) | 本次补传板级、显示、触摸配对、唤醒及温湿度转发适配 |
| 摩突突 / 球球 | [原生移植](../current/firmware/motutu-native/)、[链路适配器](../current/impo_devices/motutu_link.py)；[原厂源码归档](../listenai/motutu/source/) | 本次补传原生准备脚本与动作/音乐模块；构建依赖固定 SDK 与原资源 |
| 王道长 / 小周 | [综合仓库 current/firmware/wangdaozhang/](../current/firmware/wangdaozhang/)、[云端服务](../current/impo_devices/wangdaozhang_service.py) | 保留原对话的端侧扩展与网络桥接 |
| 小微 | [综合仓库 current/firmware/xiaowei/](../current/firmware/xiaowei/)、[云端服务](../current/impo_devices/xiaowei_service.py) | 网络唤醒、云桥、故事和任务模块 |
| 小新 EC800M | [综合仓库 current/impo_devices/](../current/impo_devices/)，入口 [xiaoxin_duplex.py](../current/impo_devices/xiaoxin_duplex.py)、[固件适配模块](../current/firmware/xiaoxin/) | 本次补传云桥、双工音频和路由；固件适配模块不等于已刷写固件 |
| 小米电视 | [综合仓库 current/tv/](../current/tv/) | 本次补传 Android 应用、Go 直连层与配对工具 |
| OnePlus 家庭显示屏 | [同一 tv 工程](../current/tv/)、[实现说明](../current/docs/ONEPLUS_HOME_IMPLEMENTATION.md) | 与小米电视共享工程，独立配置及身份 |
| X6 / 客厅盒子 | [综合仓库 current/x6/](../current/x6/) | 本次补传 Android Gadget、显示层与工具源码 |
| Home Assistant / 摄像机 / 米家温湿度计 | [HA 适配器](../current/impo_devices/ha_camera.py)、[HA 自定义组件](../current/deploy/ha/)、[EchoEar MiBeacon 组件](../current/deploy/echoear_mibeacon/) | 摄像机为网关集成，厂商闭源固件不在仓库 |
| 家庭日历 | [综合仓库 current/impo_devices/family_calendar.py](../current/impo_devices/family_calendar.py)、[MCP](../current/impo_devices/calendar_mcp.py) | 服务集成代码，与设备共享工程 |
| LifeLike LS26 | [综合仓库 current/impo_devices/](../current/impo_devices/)，入口 [lifelike_network.py](../current/impo_devices/lifelike_network.py) | USB、网络、语音与任务适配 |
| 星智 Cube / ML307 小智 | [综合仓库 current/firmware/xiaozhi/](../current/firmware/xiaozhi/) | 历史接入与蜂窝实验代码；有恢复原固件记录，勿理解为当前在线 |

**仅作源码参考，未确认接入 IMPO：** [StackChan 定制源码](../esp32/stackchan/source/)。现有材料仅证明源码、官方演示固件和备份已保存；未找到 IMPO 配对、注册或控制闭环证据，不计入已接入设备。

源码入库与设备验收分开：本表证明代码位置和上传，不表示所有设备当前在线或已通过现场验收。实机边界见各设备 README 与 current/docs/。

本次归档含源码、补丁、配置示例、测试和必要的小型界面/模型资源。设备配对、密钥、Wi-Fi 凭据、整机备份、APK/固件镜像、工具链及运行账本不入库。凭据位置以占位符代替。部分构建脚本依赖本地固定 SDK、下载缓存或原厂资源，需要按各工程 README 准备；本次未重新构建全部固件/APK，也未刷写设备。
