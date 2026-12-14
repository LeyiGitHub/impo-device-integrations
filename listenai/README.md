# 聆思如何接入 IMPO

> **历史方案，已暂时放弃（2026-12-14）：** 本页 HTTPS/WSS 业务桥接为旧聆思盒子方案，不作为当前部署推荐。最终采用 [ARCS 原生直连固件](https://github.com/LeyiGitHub/impo-arcs-mini-firmware)，详见 [接入方式状态](../docs/CONNECTION_STATUS.md)。下文命令、版本和验收仅描述历史。

已经实现的主要方式是保留聆思原生聊天、角色和 TTS，在端侧增加受限工具，把需要跨设备协作的当前语音任务交给 IMPO。现有实现包含 HTTPS 网络版和较早的小微 WSS relay。

## 历史方案：HTTPS 网络版的已有实现

```mermaid
flowchart LR
  V[原生语音与 LSChat] --> N[原生委托 / 结果查询工具]
  N --> H[端侧 HTTPS 出站连接]
  H --> A[ACK 或独立主机上的桥接服务]
  A --> I[IMPO 注册 Link 与任务订阅]
  I --> T[已授权目标设备]
  A -->|原任务结果| N
```

归档版本 **0.3.6**。端侧代码在 [native/](native/)，服务代码在 [bridge/impo_devices](../bridge/impo_devices/) 的 `wangdaozhang*.py`。设备主动连服务，日常运行架构无需 Mac 或 USB。

| 文件 | 作用 |
| --- | --- |
| `native/native_bridge.c` | 原生委托、原任务查询、结果读回与播放衔接 |
| `native/network_bridge.c` | HTTPS 出站通信、鉴权、心跳、命令与结果 |
| `native/network_clock.h`、`network_ca.h` | 同步秒时钟与证书校验所需接口/材料 |
| `native/install.py` | 校验应用基线并安装端侧模块，仅修改源码 |
| `bridge/impo_devices/wangdaozhang_network.py` | 网络传输、设备启动代次、命令与回执关联 |
| `bridge/impo_devices/wangdaozhang_service.py` | IMPO 注册、原生工具轮询、快速受理与后台结果交付 |

### 端侧基线和构建

参考应用在 [reference-source/](reference-source/)，固定到 `76ce8f9bd6301ea4b379a25297c57fa02833393f`。先按 [SDK 说明](../sdk/README.md) 还原生成资源和对应 ARCS SDK，然后从仓库根目录执行：

```sh
python3 listenai/native/install.py \
  --source listenai/reference-source \
  --network-host bridge.example.com \
  --media-origin https://bridge.example.com/impo-wangdaozhang/media
cd listenai/reference-source
./build.sh -S ./apps/arcs-mini -B build-impo -t mkhdr -DBOARD=arcs_mini
```

主机需要该基线对应的 Nuclei RISC-V 工具链、CMake、Python 与算法资源。安装器保留基线、播放所有权、同步时钟接口检查；它支持没有独立 `.git` 的固定版源码快照，不执行刷写。

### 服务配置和运行

以 [devices.wangdaozhang-native.example.json](../bridge/config/devices.wangdaozhang-native.example.json) 为模板，填写设备、产品、服务地址及独立凭据路径，配置持久状态目录和设备配对；示例默认禁用。端侧与服务端的网络鉴权须按 [网络实现说明](../bridge/docs/WANGDAOZHANG_NETWORK.md) 匹配，运行凭据不在仓库中。

```sh
cd bridge
python -m impo_devices.wangdaozhang_service --config /path/to/devices.local.json
```

已有 Linux amd64 服务镜像在 Release 主包中，构建上下文在 [artifacts/container](../artifacts/container/)。部署示例在 [bridge/deploy](../bridge/deploy/)，公共基础镜像构建入口为 `Dockerfile.portable`。

### 任务语义与验证

原生工具先取得受理状态，后台等待同一任务结果；后续查询读取原 task_id。新输入可以取消迟到播报，但结果继续缓存。受理成功、目标执行、播放器完成与用户听见分别处理。

已有现场记录：普通聊天、语音委托 Reachy 点头、状态查询、新照片，以及故事出声、暂停、继续和 3/3 段完成。当前版本的完整冷启动、连续语音和部分长结果最终听感仍未全部复验，详见 [能力与验证](../bridge/docs/WANGDAOZHANG_CAPABILITIES.md)。

## 小微 WSS relay

较早的小微路径参考版本 **0.8.0**，保留原云音频、聊天、角色与 TTS，将已鉴权的当前轮最终文本转换为 IMPO 任务。源码为 `bridge/impo_devices/xiaowei_relay.py`、`xiaowei_tasks.py`、`xiaowei_service.py`，说明见 [XIAOWEI_IMPO](../bridge/docs/XIAOWEI_IMPO.md)。

这条路径仍依赖原 Mac / USB / WSS 环境，与上面的 HTTPS 网络版分别配置。

## 摩突突：源码与接入审查

[motutu/README](motutu/README.md) 说明固定版应用、配套 SDK、协议审查与已识别的接口语义。完成范围是源码审查和接入设计；其 IMPO provider 仍禁用，不能与已联调的聆思参考盒子混为一项完成能力。
