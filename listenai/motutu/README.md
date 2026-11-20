# 摩突突源码与接入审查

应用源码在 [source/](source/)，基线为 `hukeehong/smart-car` 的 `mtt1.1-itoy@48a611fe772db047d426b0b333bb4c9cbf49bd9e`，目标为 `arcs_mini_v2_1`。相应 ARCS SDK 在 Release，不能与聆思参考盒子的另一版 SDK 混用。

已完成固定版本源码整理、LSChat / 音频与控制协议审查、IMPO 接入设计。审查入口：

- [源码审查](../../bridge/CHATGPT_MOTUTU_SOURCE_REVIEW_20261103.txt)
- [LSChat G0/G1 分析](../../bridge/MOTUTU_LSCHAT_G0_G1_20261103.txt)

覆盖 16 kHz / 16 bit 单声道 PCM、设备信息、音量、狗动作、URL 播放和播放控制。已明确：动作受理不等于运动到位；URL 即时成功不等于出声或播放结束；软件音量不等于持久值与响度；播放终态和取消缺少完整远端任务关联；V2.1 默认启动不初始化源码中的 8080 网页服务。

上游 IMPO SDK 的 ARCS V2.1 实现在 [arcs/boards/arcs_mini_v2_1](../../sdk/impo-gadget-sdk/arcs/boards/arcs_mini_v2_1/)。这是上游资料；本项目的摩突突 provider 仍禁用，没有实时接通和完整验收结论。依赖还原见 [SDK 说明](../../sdk/README.md)。
