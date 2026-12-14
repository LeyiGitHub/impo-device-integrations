# ESP32 如何接入 IMPO

> **方案状态（2026-12-14）：** ESP32 最终采用原生直连；小蜘蛛旧 Mac 网关已暂时放弃。当前入口为 [Watcher](../current/firmware/watcher/)、[EchoEar](../current/firmware/echoear/) 和 [小蜘蛛原生固件](https://github.com/LeyiGitHub/impo-esp32-spider/tree/main/firmware/native)。本页 Cube 为历史实验且设备已恢复原固件，StackChan 只有源码参考。见 [完整状态](../docs/CONNECTION_STATUS.md)。

已有工作分成两部分：**Cube 的原生 IMPO 移植**，以及 **Stackchan 定制工程中的硬件功能基础**。两者的验证范围分别记录。

## Cube：原生接入

基线为官方 IMPO Gadget SDK `f554294432dc0af7c5aadbbfa916e5b212f5503c`，目标为 Xingzhi Cube 1.54 TFT ML307（ESP32-S3）。适配代码在 [bridge/firmware/xiaozhi](../bridge/firmware/xiaozhi/)，可复现的完整 SDK 增量在 [patches/](patches/)。

已实现显示、按键、电源、I²S 麦克风/扬声器、PCM 转换、按住说话、BLE 配对、回复播放与按键打断；链路增量包括注册 Link 的接收缓冲、增量 WebSocket 读取及有界录音上传。蜂窝版本增加 ML307 AT/TCP 传输，仍属实验实现。

接入过程：

1. 还原固定版 SDK，再选择 Wi-Fi 或蜂窝补丁。两套补丁分别基于上游，不叠加。
2. 由板级文件提供屏幕、按键、电源和音频引脚及转换逻辑；在对应配置中选择板型与资源。
3. 通过官方配对流程建立本设备独立身份；注册运行时能力，并让产品 manifest 描述命令与场景。
4. 语音输入与回复通过设备注册会话关联；停止旧播放时同时处理迟到数据，避免旧音频复活。

### 还原与构建

先下载 Release 的完整工程主包，补齐离线 bundle：

```sh
python tools/restore_resources.py --archive /path/to/IMPO-Hardware-DevKit-20261119.zip
python tools/prepare_impo_sdk.py --variant cube-wifi --destination /path/to/new-cube-sdk
```

使用 ESP-IDF **6.0.1**，进入新 checkout 的 `esp32/`：

```sh
idf.py -B build-cube -DIDF_TARGET=esp32s3 -DPROJECT_VER=0.1.5 \
  '-DSDKCONFIG_DEFAULTS=sdkconfig.defaults;devices/sdkconfig.impo;devices/sdkconfig.impo-xingzhi-cube-154-ml307' build
```

蜂窝补丁使用 `--variant cube-cellular` 还原；诊断与限制见 [cellular/README](../bridge/firmware/xiaozhi/cellular/README.md)。补丁保留原实验的产品参数与精确设备门禁，移植到其他硬件时按实际设备配置。原 `build-local.sh` 含工作站路径，优先使用上面的还原与构建方法。

### 验证到哪一步

已有实物记录：独立配对、显示、健康读取、按键问答出声，以及一次停止旧故事后新问答出声且无混播。音质、时延、连续使用尚未全部验收，蜂窝连续问答仍有失败。归档镜像为历史 Wi-Fi 0.1.5；蜂窝改动是后续版本。详情见 [XIAOZHI_ACCEPTANCE](../bridge/docs/XIAOZHI_ACCEPTANCE.md)。

## Stackchan：板级开发基础

[stackchan/source](stackchan/source/) 固定到 `5f250ec61465175bc8e91e795d15e52c12f0561f`。主要入口是 `main/boards/m5stack-core-s3/m5stack_core_s3.cc` 及其配置。

源码已有显示/表情、I²S 采放音、摄像头、屏幕与背部触摸、身体供电、串口舵机、回中/转向/点头/摇头、MCP 动作工具，以及声效/表情/动作联动。官方 SDK 中的 CoreS3 基础板在 [board_m5stack_cores3.c](../sdk/impo-gadget-sdk/esp32/components/impo/boards/board_m5stack_cores3.c)。

定制工程的依赖清单要求 **IDF >= 5.5.2**；旧 README 的 5.4 提示较早。本仓库保留源码基础，未把它表述为已经完成并验收的 Stackchan 原生 IMPO 移植。舵机配置中的角度也不作为现场确认的机械范围。
