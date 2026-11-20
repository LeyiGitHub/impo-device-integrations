# IMPO 设备接入与跨设备协作

本仓库整理我们已经完成的 IMPO 设备接入开发：ESP32 原生移植、共用桥接与任务框架、聆思原生语音扩展，以及 Reachy Mini 的动作、视觉和故事协作。每个方向分别提供源码入口、接入流程、运行方法和验证范围。

工程快照：**2026-11-19**；仓库整理：**2026-11-20**。历史现场验证按各自版本保留，详细状态见 [已完成工作与验证范围](docs/status.md)。

## 从哪里开始

| 你要了解的内容 | 阅读入口 | 主要源码 |
| --- | --- | --- |
| ESP32 如何直接接入 IMPO | [ESP32 接入](esp32/README.md) | Cube 板级移植、Wi-Fi / 蜂窝补丁、Stackchan 定制工程 |
| 桥接层如何注册、接收命令和委托任务 | [桥接层](bridge/README.md) | `bridge/impo_devices/`、配置示例与测试 |
| 聆思如何保留原生对话并接入 IMPO | [聆思接入](listenai/README.md) | 原生工具 / HTTPS 端侧扩展、小微 WSS relay、摩突突审查基线 |
| Reachy 如何接入及与其他设备协作 | [Reachy 接入](reachy/README.md) | `bridge/reachy_*.py`、机器人部署工具及能力清单 |
| SDK、固件、镜像与完整依赖在哪里 | [SDK 与版本附件](sdk/README.md) | 固定版官方 SDK、下游补丁、Release 完整资源 |

## 整体结构

```mermaid
flowchart LR
  E[ESP32 原生固件] -->|官方 Gadget Link| I[IMPO]
  L[聆思原生对话与端侧工具] -->|HTTPS 主动出站| B[网络桥接服务]
  X[小微 LSChat] -->|WSS relay| B
  B -->|加密 Link 与任务订阅| I
  R[Reachy Gadget] -->|加密 Link| I
  N[Reachy 原生语音运行时] -->|本机 Unix socket| R
  B --- J[身份、能力、任务账本、故事与结果关联]
```

这是几条已经存在的接入路径。小微 WSS relay、聆思 HTTPS 网络版与 ESP32 原生固件分别有自己的依赖和运行方式，按对应 README 选择。

## 在本机阅读和检查

```sh
git clone https://github.com/LeyiGitHub/impo-device-integrations.git
cd impo-device-integrations
python3 tools/verify_repository.py
python3.12 -m venv .venv
. .venv/bin/activate
python -m pip install -r bridge/requirements-impo-test.txt
python tools/run_core_tests.py
```

本机核心检查使用临时账本和替身服务，不需要连接硬件。设备运行、配对与构建步骤见各方向 README。[快速开始](docs/getting-started.md) 介绍运行配置与依赖还原。

## 目录说明

```text
bridge/       共用 Python 运行时、设备适配、Reachy 模块、配置与测试
esp32/        ESP32 接入说明、Cube SDK 补丁、Stackchan 定制源码
listenai/     聆思端侧扩展、官方应用基线、摩突突源码与审查入口
reachy/       Reachy 接入、部署与跨设备协作说明
sdk/          固定版官方 IMPO SDK 与离线 SDK 准备说明
cloud/        LifeLike Gateway 源码参考
artifacts/    Release 资产索引、容器构建上下文与固件元数据
docs/         架构、验证范围、来源、测试及历史记录索引
tools/        完整性检查、资源还原、SDK 准备与本机检查工具
```

`bridge/` 保留原应用目录结构，使跨模块导入、端侧测试和机器人部署脚本可继续找到原文件；各硬件目录负责说明入口与平台专用材料，避免复制多套共用运行时。

## 下载完整工程材料

[Release v2026.11.20](https://github.com/LeyiGitHub/impo-device-integrations/releases/tag/v2026.11.20) 包含完整原始归档、两份 ARCS SDK、ESP-IDF 缓存，以及本仓库源码快照。大型生成资源和二进制按 [资产清单](artifacts/README.md) 管理，下载后可用还原工具补齐；各文件附 SHA256。

上游 SDK 与我们的改动分别记录。第三方许可与版权见 [THIRD_PARTY.md](THIRD_PARTY.md)；仓库没有统一变更原项目许可。协作约定见 [CONTRIBUTING.md](CONTRIBUTING.md)。
