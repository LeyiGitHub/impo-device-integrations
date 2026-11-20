# Reachy Mini 如何接入 IMPO

现有主路径是 **机器人上常驻 Gadget 直连 IMPO**。动作、拍照与任务运行在机器人侧，日常使用无需 Mac 在线；Mac 本地 HTTP/SSH 桥是早期调试与维护入口。

## 源码入口

为保持模块导入与部署兼容，Reachy 源码与共用运行时一起位于 `bridge/`：

| 文件 | 功能 |
| --- | --- |
| [reachy_gadget.py](../bridge/reachy_gadget.py)、[reachy_link.py](../bridge/reachy_link.py) | 注册、配对、加密 Link、能力调用与结果 |
| [reachy_bridge.py](../bridge/reachy_bridge.py)、[reachy_motion.py](../bridge/reachy_motion.py) | 机器人连接、运动、所有权与保护 |
| [reachy_search.py](../bridge/reachy_search.py)、[reachy_extras.py](../bridge/reachy_extras.py) | 拍照、三方向查找、图片缓存、部分结果 |
| [reachy_story.py](../bridge/reachy_story.py)、[reachy_uplink.py](../bridge/reachy_uplink.py) | 故事控制、原生语音任务与原结果查询 |
| [setup_reachy_gadget.py](../bridge/setup_reachy_gadget.py)、[update_reachy_gadget_remote.py](../bridge/update_reachy_gadget_remote.py) | 初次部署、更新、用户服务与文件校验 |
| [reachy.manifest.json](../bridge/config/reachy.manifest.json) | 产品能力与场景描述 |

归档版本为 **reachy-bridge-15**，30 项命令、7 个场景。完整能力和现场使用见 [REACHY_MOBILE](../bridge/REACHY_MOBILE.md)。

## 接入过程

1. 确认机器人自身服务与控制接口可用，使用机器人的普通用户环境；准备独立 Gadget 目录和依赖。
2. 通过 Gadget 配对流程绑定 IMPO 账号，保留本机独立身份与状态；注册产品和能力清单。
3. 常驻服务调用官方机器人 API 执行动作、拍照与故事控制，向 IMPO 返回关联结果。
4. 原生语音协作由已有 LifeLike 客户端调用本机受限 Unix socket；可信轮次、原话和期限随任务一起传入。它不是任意本地程序的通用命令入口。

在 `bridge/` 中可先查看 CLI：

```sh
python reachy_gadget.py --help
python reachy_bridge.py --help
uv run --python 3.12 --with paramiko python setup_reachy_gadget.py --help
```

初次部署与已有服务更新是不同操作。部署工具使用自己的 SSH 登录，检查远端文件和 SDK 哈希，安装到独立 Gadget 目录及用户服务；具体参数与前置条件见脚本及 [历史部署说明](../bridge/docs/SHARED_BRIDGE.md)。

## 拍照与结果为什么分开报告

三方向查找先生成同一轮的三张缓存图片，再由 IMPO 实际打开图片进行视觉判断。拍到照片、模型结论、运动完成和返回原朝向分别记录；失败时保留已拍图与已完成部分，不因未知结果重拍或重做动作。

已有现场记录包括三图实际打开、一次完整三方向查找与回位、以及聆思真实语音触发点头。11 月 19 日一次三图任务在回位阶段被保护中断；bridge-15 修复了失败回执丢失部分成果的问题，修正后的新自然语音回传仍待复验。

原生机器人语音运行时的完整工程未全部归入本仓库；这里提供 Gadget 侧实现、接口约定与 [Gateway 源码参考](../cloud/device-gateway/)。运动到位精度与平台“完成”不合并为同一个验收结论。
