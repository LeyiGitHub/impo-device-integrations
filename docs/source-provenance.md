# 来源与版本

| 目录 | 来源 / 基线 | 本仓库中的性质 |
| --- | --- | --- |
| `bridge/` | 2026-11-19 工作区文件快照 | 我们的共用框架、适配、部署、测试与历史记录；内含有来源记录的上游 Linux SDK |
| `esp32/stackchan/source/` | `5f250ec61465175bc8e91e795d15e52c12f0561f` | 已保留的定制 ESP32 工程 |
| `sdk/impo-gadget-sdk/` | `f554294432dc0af7c5aadbbfa916e5b212f5503c` | 官方 IMPO SDK 依赖资料 |
| `esp32/patches/` | 同一官方 SDK 基线 | 我们的 Cube Wi-Fi / 蜂窝增量与新增源码 |
| `listenai/motutu/source/` | `mtt1.1-itoy@48a611fe772db047d426b0b333bb4c9cbf49bd9e` | 摩突突审查基线及构建资料 |
| `listenai/reference-source/` | `76ce8f9bd6301ea4b379a25297c57fa02833393f` | 聆思官方参考基线 |
| `listenai/native/` | 端侧扩展 0.3.6 | 我们的原生工具/网络扩展；归档安装器支持无 Git 元数据快照 |
| `cloud/device-gateway/` | `dc24ac6898ea53e1bce35a46546139b7b714c6a9` | 固定版 Gateway 源码参考，非整个 SaaS |

各源码目录保留 `HANDOFF_SOURCE.json` 或原项目版本说明。未提交工作以文件哈希为依据，不虚构一个 Git 提交。

本仓库在已校验、已脱敏的主包上重组，没有重写硬件运行逻辑。原文件到新路径的映射、单文件哈希、放到 Release 的资源及工作站说明文件排除项见 [source-map.json](source-map.json)。`tools/verify_repository.py` 核对重组后的文件与链接。

较大的生成字体/图片数组、二进制库、SDK bundle、固件、容器等在 Release 完整主包中保留；`tools/restore_resources.py` 根据已记录哈希补齐。两份大型 ARCS SDK 与 ESP-IDF 缓存另作为版本附件，不进入 Git 历史。

个人运行状态、配对 token、开发者密钥、SID、Wi-Fi 密码、完整 Flash 备份与真实照片/录音不作为运行资料上传。参考 LS26 CP 二进制因含内置凭据而排除，保留脱敏源码。官方 SDK 自带的公开开发签名测试材料按来源保留，不能用于产品密钥。

历史归档的脱敏、排除与验证记录在 [verification/archive](verification/archive/)。本仓库未改变第三方代码的原许可，详见 [THIRD_PARTY.md](../THIRD_PARTY.md)。
