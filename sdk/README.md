# SDK 与依赖版本

## 哪些属于上游，哪些是我们的实现

| 内容 | 来源 | 在哪里 |
| --- | --- | --- |
| 官方 IMPO Gadget SDK：ESP32 / Linux / ARCS | 上游固定版 `f554294432dc0af7c5aadbbfa916e5b212f5503c` | [impo-gadget-sdk/](impo-gadget-sdk/) |
| 桥接应用所用 Linux SDK 子集 | 原工程固定版，保留 `UPSTREAM.json` 与文件校验 | [bridge/vendor/impo_gadget_sdk](../bridge/vendor/impo_gadget_sdk/) |
| Cube Wi-Fi / 蜂窝适配 | 我们在官方 SDK 上的增量 | [esp32/patches](../esp32/patches/) |
| 设备与任务桥接框架 | 我们的 Python 实现 | [bridge/impo_devices](../bridge/impo_devices/) |
| 聆思原生工具与网络扩展 | 我们的端侧 C 实现 | [listenai/native](../listenai/native/) |
| 两份 ARCS SDK、ESP-IDF 缓存 | 对应工程的第三方依赖 | [Release 附件](../artifacts/README.md) |

这里固定版本用于复现历史开发，不表示“当前上游最新版”。完整来源见 [source-provenance](../docs/source-provenance.md)。

## 还原生成资源和离线 bundle

Git 中保留可阅读代码与小型资源；大型生成字体、图像数组、二进制库、固件和 SDK bundle 保留在完整原始主包中。从 Release 下载该主包后：

```sh
python3 tools/restore_resources.py --archive /path/to/IMPO-Hardware-DevKit-20261119.zip
```

工具核对整个归档的 SHA256，再按 [source-map.json](../docs/source-map.json) 还原缺失资源，逐文件核对大小和哈希；存在不同内容时停止，不覆盖改动。还原资源由 `.gitignore` 管理。完整原主包含历史容器和参考固件，工具也会按索引还原它们；不会自动运行或刷写。

还原后可从离线 bundle 准备 SDK：

```sh
python3 tools/prepare_impo_sdk.py --variant upstream --destination /path/to/new-sdk
python3 tools/prepare_impo_sdk.py --variant cube-wifi --destination /path/to/new-wifi-sdk
python3 tools/prepare_impo_sdk.py --variant cube-cellular --destination /path/to/new-cellular-sdk
```

每个目标必须是新目录。脚本核对基线后应用所选补丁，Wi-Fi 与蜂窝分别还原。

## ARCS SDK

下载两份对应版本的 ZIP，在仓库根目录按需执行：

```sh
unzip /path/to/ARCS-SDK-motutu-48a611fe.zip -d listenai/motutu/source
unzip /path/to/ARCS-SDK-ls26-76ce8f9b.zip -d listenai/reference-source
```

它们会在各应用目录下生成自己的 `arcs-sdk/`。两份不可混用；原资源包、算法 AP、工具链与产品配置分别匹配。参考盒子 SDK 构建必需的 `labs/zig/adapter` 已保留；大型 samples/demos 未收入这两份 SDK 核心归档。

## ESP-IDF 与主机环境

IMPO Cube 移植使用 ESP-IDF **6.0.1**。附带缓存解压后为 `esp-idf-6.0.1/`，未包含所有主机编译器、Python 环境和板型组件，仍需按主机平台安装工具链。Stackchan 定制工程的依赖要求为 **>= 5.5.2**，本次未重新验收其完整构建环境。

Python 桥接采用 3.12 与 `bridge/requirements-impo*.txt` 的固定依赖。ARCS 使用对应 Nuclei RISC-V GCC、CMake、Python 和算法资源。完整离线构建与新的全量固件重建不在本次归档验证结论中。
