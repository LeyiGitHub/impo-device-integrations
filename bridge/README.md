# 桥接层：设备身份、能力、任务与结果

> **历史工程快照（2026-11-19）：** 本页的小微 / 王道长盒子桥接已暂时放弃，最终采用设备侧 ARCS 原生直连。下文旧桥接启动命令仅供回溯；共用框架和其他设备适配器不因此全部弃用。新部署先读 [接入方式状态](../docs/CONNECTION_STATUS.md)。

这里是我们的 Python 接入运行时。它复用固定版官方 IMPO Linux Gadget SDK，增加设备适配、持久任务、原生语音任务委托和跨设备协作。`impo_devices/sdk.py` 是 SDK 加载封装，未另外发布一个独立通用 SDK。

## 代码怎么分

| 模块 | 负责什么 |
| --- | --- |
| `impo_devices/config.py`、`account_pairing.py` | 配置、设备独立身份与账号配对 |
| `impo_devices/core.py`、`runtime.py` | 设备注册、能力路由、控制器与操作账本 |
| `impo_devices/link.py`、`chat.py`、`turns.py` | 加密链路、注册会话聊天、消息关联、轮次与取消 |
| `impo_devices/delegation*.py`、`task_bridge.py`、`task_mcp.py` | 原生语音委托、任务订阅、原任务结果查询 |
| `impo_devices/story.py` | 故事发布、读取、版本与摘要 |
| `impo_devices/wangdaozhang*.py` | 聆思原生工具、网络连接、播放与故事适配 |
| `impo_devices/xiaowei*.py` | 小微 WSS 透传、当前轮任务与结果 |
| `reachy_*.py` | Reachy Gadget、动作、取景、故事与本机任务入口 |
| `vendor/impo_gadget_sdk/` | 原应用所用的固定版 Linux SDK，保留来源与逐文件校验 |

## 一次任务如何完成

```mermaid
sequenceDiagram
  participant D as 原生语音工具
  participant B as 桥接服务
  participant J as 持久任务账本
  participant I as IMPO
  participant T as 目标设备
  D->>B: 已接受的最终原话、轮次、期限
  B->>J: 持久化原任务意图与去重信息
  B->>I: 同一任务提交
  B-->>D: 受理与 task_id
  I->>T: 已授权能力调用
  T-->>I: 执行结果或部分结果
  I-->>B: 关联结果
  B->>J: 保存原任务终态
  B-->>D: 原任务结果，或供后续只读查询
```

新输入可以取消旧轮等待或播报；已经开始的远端动作不保证因此取消。超时和断线后的未知状态保留为未知，不自动重做动作。查询结果读取原任务，不能变成再次派发。

## 本机检查

从仓库根目录安装 `bridge/requirements-impo-test.txt`，运行：

```sh
python tools/run_core_tests.py
cd bridge
python -m impo_devices --config config/devices.wangdaozhang-native.example.json doctor
```

`doctor` 只检查本地配置，不证明设备在线。示例保持禁用，复制到忽略的 `*.local.json` 后填写自己的设备与服务信息，再按对应平台说明启用。

运行入口：

```sh
# 在 bridge/ 中；配置须先完成独立身份、配对与网络准备
python -m impo_devices.wangdaozhang_service --config /path/to/devices.local.json
python -m impo_devices.xiaowei_service --config /path/to/devices.local.json
```

服务配置与环境差异见 [聆思 README](../listenai/README.md)。配置示例在 [config/](config/)，部署参考在 [deploy/](deploy/)。

历史协议与设计见 [docs/SHARED_BRIDGE.md](docs/SHARED_BRIDGE.md)、[docs/CHAT_TRANSPORT.md](docs/CHAT_TRANSPORT.md)。这些文档保留原工作站路径与各阶段事实；仓库总体状态以 [验证范围](../docs/status.md) 为准。
