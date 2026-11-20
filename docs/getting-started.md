# 快速开始

## 先读代码和跑本机检查

在仓库根目录使用 Python 3.12：

```sh
python3 tools/verify_repository.py
python3.12 -m venv .venv
. .venv/bin/activate
python -m pip install -r bridge/requirements-impo-test.txt
python tools/run_core_tests.py
```

这组核心检查与完整性检查不需要设备、账号 token 或云端服务。Python 源码集中于 `bridge/`，模块通过原目录结构导入，进入该目录后可运行 `python -m impo_devices --help`。

## 选择已有实现

- [ESP32](../esp32/README.md)：需要固定版 SDK、所选下游补丁与对应 ESP-IDF，构建依赖资源从 Release 还原。
- [聆思](../listenai/README.md)：端侧需要匹配官方应用基线与 ARCS SDK；服务端按配置运行。HTTPS 网络版与小微 WSS 路径分别准备。
- [Reachy](../reachy/README.md)：机器人侧 Gadget 与已有官方机器人服务协作；部署使用自己的 SSH 登录和独立配对。
- [桥接框架](../bridge/README.md)：从身份、能力、任务、结果与故事模块开始阅读。

## 准备配置

`bridge/config/` 的示例用于说明字段，默认保持禁用。复制为 `*.local.json` 后，填写对应设备的实际芯片标识、产品、账号引用、服务地址和独立凭据路径；状态目录置于持久存储。

每台设备保留自己的身份、配对与已消费任务账本，不能把另一台的状态当作模板复制。仓库未携带个人运行配置与配对 token。原工作站入口和历史文档可能带本机路径，按当前目录调整。

## 完整材料

先到 [artifacts](../artifacts/README.md) 下载需要的 Release 附件，按 [SDK 说明](../sdk/README.md) 还原。版本、哈希与实际验证范围见 [来源](source-provenance.md)、[状态](status.md) 和 [测试](testing.md)。
