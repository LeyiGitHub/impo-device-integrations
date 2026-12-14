# 小微待机网络控制固件

> **历史固件扩展，已暂时放弃：** 此目录配合旧盒子桥接服务使用，最终采用 [ARCS 原生直连固件](https://github.com/LeyiGitHub/impo-arcs-mini-firmware)。下文为历史版本与验收记录，不是当前部署入口。见 [方案状态](../../../docs/CONNECTION_STATUS.md)。

此目录保存现有小微固件的待机控制模块及本次迁云修正，实际源码位于 `xiaoweisoul/firmware/apps/arcs-mini`。构建仍使用原 `arcs_mini` 板型和 `build-xiaowei` 配置，主语音、角色和唤醒资源不替换。

2026-11-23 修正：先完成根证书/主机名/日期验证及TLS握手，再读取设备单调tick、更新心跳JSON并发送；服务器回传命令绑定的issued_tick与同一实际发送tick核对。原2秒有效期、启动ID、seq、唯一ID及消费前去重全部保持。TLS失败不发送心跳、不接受命令；旧过期命令不重发。

该改动用于避免公网TLS准备阶段消耗控制有效期。真实C验证器的ASAN/UBSAN测试覆盖长握手后的新时间点、仍在2秒边界拒绝、错误启动/序号/动作/过期/重复；目标CP已构建、写入并独立读回一致，原Boot和非CP区域已核验。候选哈希见 `SOURCES.json`，是否已写入及实机停止结果以 [云端部署与验收](../../docs/XIAOWEI_CLOUD.md) 为准。
