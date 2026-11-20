# V2.7.2 Speaker Gain Release Implementation Plan

**Goal:** 固化已试听的喇叭数字增益 -2 dB，生成并归档 V2.1 软回采 2.7.2 固件、OTA 和完整 LPK，提交后推送。

**Architecture:** 沿用 2.7.1 固件及识别资源，只把应用默认喇叭数字增益从 -6 dB 提高到 -2 dB；模拟增益保持 0 dB。通过现有 PowerShell/CMake 和 make_package.py 构建打包。既有 2.7.1 未提交基线需核对归档哈希并提交，避免二进制依赖未归档源码。

**Tech Stack:** Kconfig、ARCS CMake、Python 包校验、Git。

1. 核对并测试 2.7.1 离线命令/资源基线，单独提交。
2. 修改 apps/arcs-mini/prj.conf 和 version，提交 2.7.2 增益配置，供版本头记录真实源码提交。
3. 执行 build.ps1，使用 build-aec-software、arcs_mini_v2_1、aec-software.conf，关闭临时上行采样。
4. 在 history-bin/v2.7.2/soft-aec 生成 BIN、OTA、完整七分区 LPK、版本头、有效配置和校验清单；验证分区边界、包内原始字节和哈希，确认不包含 KV 分区。
5. 提交归档并推送当前分支。记录真实构建/推送结果；本次不把会话卡住问题标为修复，不自动烧录设备。
