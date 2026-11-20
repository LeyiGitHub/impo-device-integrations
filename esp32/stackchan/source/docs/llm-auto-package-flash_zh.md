# 大模型自动打包与烧录标准流程

本文给大模型或自动化助手参考，用于在本仓库中区分 `esp-vocat` 与 `echoear-2st` 两套板子的打包配置和烧录流程。

本文刻意不绑定某一台电脑的绝对路径。执行者应先进入自己的仓库根目录，并加载本机 ESP-IDF 环境。

## 目标选择

先根据用户说法选择目标：

| 用户说法 | release board | 配置文件 | 板型宏 |
| --- | --- | --- | --- |
| vocat、喵伴、ESP-VoCat | `esp-vocat` | `main/boards/esp-vocat/config.json` | `CONFIG_BOARD_TYPE_ESP_VOCAT=y` |
| 2st、EchoEar 2ST、ST 板子 | `echoear-2st` | `main/boards/echoear-2st/config.json` | `CONFIG_BOARD_TYPE_ECHOEAR_2ST=y` |

不要用 `esp-vocat` 包烧 2ST，也不要用 `echoear-2st` 包烧 VoCat。两者唤醒词配置相似，但板级 GPIO、屏幕、触摸、音频初始化不同。

## 环境准备

进入仓库根目录：

```bash
cd <xiaozhi-esp32-customized 仓库路径>
```

加载本机 ESP-IDF 环境。常见方式如下，按本机实际安装路径选择其一：

```bash
source "$IDF_PATH/export.sh"
```

或：

```bash
source "$HOME/esp/esp-idf/export.sh"
```

或：

```bash
source "$HOME/.espressif/esp-idf/export.sh"
```

加载后确认工具可用：

```bash
idf.py --version
python3 --version
python3 -m esptool version
```

如果 `python3 -m esptool` 不可用，可以尝试：

```bash
esptool.py version
```

后文默认使用：

- `idf.py`：来自当前 shell 的 ESP-IDF 环境
- `python3 -m esptool`：来自当前 shell 的 Python 环境
- `ESPPORT`：目标设备串口，由执行者设置

## 串口选择

不要在文档中写死串口。先列出本机串口：

macOS:

```bash
ls /dev/cu.*
```

Linux:

```bash
ls /dev/ttyACM* /dev/ttyUSB* 2>/dev/null
```

设置串口变量：

```bash
export ESPPORT=<你的 ESP32-S3 串口>
```

例如 macOS 常见为 `/dev/cu.usbmodem*`，Linux 常见为 `/dev/ttyACM0` 或 `/dev/ttyUSB0`。

确认芯片：

```bash
python3 -m esptool --port "$ESPPORT" chip_id
```

预期芯片为 `ESP32-S3`。

## 自动执行前检查

执行任何打包或烧录前，先记录源码状态：

```bash
git branch --show-current
git rev-parse --short HEAD
git status --short
python3 scripts/release.py --list-boards | rg "^(esp-vocat|echoear-2st):"
```

预期至少能看到：

```text
esp-vocat: esp-vocat
echoear-2st: echoear-2st
```

如果 `git status --short` 不为空，不要擅自回滚。只记录当前改动，并确认这些改动是否属于当前任务。

## 标准打包命令

### 打包 VoCat

```bash
python3 scripts/release.py esp-vocat
```

### 打包 2ST

```bash
python3 scripts/release.py echoear-2st
```

`scripts/release.py` 会读取对应 `config.json`，把 `sdkconfig_append` 写入最终 `sdkconfig`，然后构建并生成 release zip。

## 避免旧配置污染

当出现以下情况时，先清理默认构建目录再打包：

- 刚从 `esp-vocat` 切到 `echoear-2st`，或反过来
- 构建日志显示了错误板型
- 唤醒词、UI、屏幕方向、触摸、音频表现和目标板不一致
- release zip 已存在导致脚本直接跳过

清理命令：

```bash
rm -rf build
rm -f sdkconfig sdkconfig.old
rm -f releases/v*_esp-vocat.zip releases/v*_echoear-2st.zip
```

然后重新执行目标板的打包命令。

## 打包后校验

打包完成后，先确认最终配置：

```bash
rg -n "BOARD_TYPE|FLASH_EXPRESSION_ASSETS|USE_CUSTOM_WAKE_WORD|CUSTOM_WAKE_WORD|SR_MN|SR_WN" \
  sdkconfig \
  build/config/sdkconfig.h
```

2ST 的关键预期：

```text
CONFIG_BOARD_TYPE_ECHOEAR_2ST=y
CONFIG_FLASH_EXPRESSION_ASSETS=y
CONFIG_USE_CUSTOM_WAKE_WORD=y
CONFIG_CUSTOM_WAKE_WORD="xiao tu dou"
CONFIG_CUSTOM_WAKE_WORD_DISPLAY="小土豆"
CONFIG_USE_DEVICE_AEC=y
CONFIG_SR_MN_CN_MULTINET7_QUANT=y
```

2ST 当前标准流程启用 `CONFIG_USE_DEVICE_AEC`。这块板子在 `config.h` 中声明了 `AUDIO_INPUT_REFERENCE=true`，播放期间需要依赖参考声道做设备端 AEC，否则连续对话时上行音频容易被设备自身播放声覆盖，导致手机侧 ASR 拿不到用户声音。
如果 `config.json` 中写了 `CONFIG_USE_DEVICE_AEC=y`，但最终 `sdkconfig` 或 `build/config/sdkconfig.h` 没有这一项，说明 Kconfig 依赖没有生效；需要确认 `main/Kconfig.projbuild` 的 `USE_DEVICE_AEC` 依赖列表包含 `BOARD_TYPE_ECHOEAR_2ST`。

VoCat 的关键预期：

```text
CONFIG_BOARD_TYPE_ESP_VOCAT=y
CONFIG_FLASH_EXPRESSION_ASSETS=y
CONFIG_USE_CUSTOM_WAKE_WORD=y
CONFIG_CUSTOM_WAKE_WORD="xiao tu dou"
CONFIG_CUSTOM_WAKE_WORD_DISPLAY="小土豆"
CONFIG_SR_MN_CN_MULTINET7_QUANT=y
```

再确认产物：

```bash
ls -lh build/bootloader/bootloader.bin \
  build/partition_table/partition-table.bin \
  build/ota_data_initial.bin \
  build/xiaozhi.bin \
  build/expression_assets.bin \
  build/merged-binary.bin

shasum -a 256 \
  build/xiaozhi.bin \
  build/expression_assets.bin \
  build/partition_table/partition-table.bin \
  build/merged-binary.bin
```

如果系统没有 `shasum`，用下面命令替代：

```bash
sha256sum \
  build/xiaozhi.bin \
  build/expression_assets.bin \
  build/partition_table/partition-table.bin \
  build/merged-binary.bin
```

如果 `build/expression_assets.bin` 不存在，不要烧录。2ST 和 VoCat 当前都依赖 expression assets 分区。

## 标准烧录命令

状态可疑时先擦整片 Flash：

```bash
python3 -m esptool --chip esp32s3 -p "$ESPPORT" -b 460800 --before usb_reset --after hard_reset erase_flash
```

推荐烧录分区产物，地址固定如下：

```bash
python3 -m esptool --chip esp32s3 -p "$ESPPORT" -b 460800 --before usb_reset --after hard_reset write_flash \
  --flash_mode dio --flash_size 16MB --flash_freq 80m \
  0x0 build/bootloader/bootloader.bin \
  0x8000 build/partition_table/partition-table.bin \
  0xd000 build/ota_data_initial.bin \
  0x20000 build/xiaozhi.bin \
  0x800000 build/expression_assets.bin
```

如果只拿到了 release zip，可解压后烧 `merged-binary.bin`：

```bash
mkdir -p /tmp/xiaozhi-release
unzip -o releases/v*_echoear-2st.zip -d /tmp/xiaozhi-release
python3 -m esptool --chip esp32s3 -p "$ESPPORT" -b 460800 --before usb_reset --after hard_reset write_flash \
  --flash_mode dio --flash_size 16MB --flash_freq 80m \
  0x0 /tmp/xiaozhi-release/merged-binary.bin
```

VoCat release zip 同理，只是 zip 名称匹配 `v*_esp-vocat.zip`。

如果 `python3 -m esptool` 不可用，将命令中的 `python3 -m esptool` 替换成 `esptool.py`。

## 烧录后日志校验

打开 monitor：

```bash
idf.py -p "$ESPPORT" monitor
```

2ST 应重点确认：

```text
Board: ... echoear-2st
CustomWakeWord
MN_COMMAND
xiao tu dou
小土豆
```

如果看到 `AfeWakeWord`、`wn9_`、`你好喵伴`，说明资源分区不是当前标准 MultiNet 资源，需要清理 build 后重新打包并完整烧录。

## 自动化注意事项

- 不要只烧 `xiaozhi.bin`，必须同时烧 `expression_assets.bin`。
- 不要在没有确认目标板的情况下自动选择 `esp-vocat`。
- 不要看到 release zip 已存在就认为本次已构建；`scripts/release.py` 可能会跳过已存在 zip。
- 不要回滚用户未提交改动；只记录并说明它们会影响构建产物。
- 若用户要求“清缓存重新烧”，执行顺序应为：清理 build/sdkconfig/release zip -> 打包 -> 校验配置 -> erase_flash -> write_flash -> monitor。
- 若本机路径、IDF 安装位置或串口与示例不同，以本机 `source export.sh` 后的工具和 `ESPPORT` 为准。
