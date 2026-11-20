# EchoEar 2ST 标准烧录与差异排查

本文记录 EchoEar 2ST 板子的标准构建、擦除、烧录和校验流程。重点是解释：即使分支代码一致，不同电脑烧录出来的唤醒词、UI、资源表现仍可能不一致的原因，以及如何把烧录过程收敛到可复现。

如果是给大模型或自动化助手执行打包/烧录，请优先参考 `docs/llm-auto-package-flash_zh.md`。

## 核心结论

2ST 的最终表现不只由 `xiaozhi.bin` 决定，还同时受下面几层影响：

- `sdkconfig` 与 `sdkconfig.defaults` 组合
- ESP-IDF、Python 环境、托管组件版本
- `expression_assets.bin` 资源分区
- partition table 与 flash 地址
- NVS 中保留的运行时状态
- 实际烧录命令使用的构建目录和产物路径

因此，分支代码一致只能排除源码差异；如果构建环境、构建目录、资源分区或 NVS 不一致，板子行为仍会不同。

## 可能差异点与后果

| 差异点 | 典型后果 | 排查方式 |
| --- | --- | --- |
| `expression_assets.bin` 不同 | 唤醒词不同；UI 表情、图标、字体或页面像旧版/草稿版 | 对比 `shasum -a 256 expression_assets.bin`；启动日志看 `CustomWakeWord`/`AfeWakeWord` |
| 只烧 `xiaozhi.bin`，没烧资源分区 | 程序逻辑是新的，但 UI/唤醒词/表情仍是旧的 | 确认 `write_flash` 包含 `0x800000 expression_assets.bin` |
| 没擦除 NVS | 运行时唤醒词、音量、绑定信息、配网状态保留旧值 | 状态异常时先 `erase_flash` 再完整烧录 |
| `sdkconfig.echoear-2st` 或 defaults 不同 | 板型、分区、资源类型、唤醒词引擎不同 | 对比 `sdkconfig.echoear-2st` 和 `build-echoear-2st/config/sdkconfig.h` |
| ESP-IDF 或 Python 工具不同 | 生成的二进制或资源包不同；构建脚本行为不同 | 固定 `IDF_PATH`、`IDF_PYTHON_ENV_PATH` 和 `PATH` |
| 构建目录缓存旧内容 | 源码一样但烧的是旧产物；资源没重新生成 | 删除 `build-echoear-2st` 后重建 |
| 临时构建树没有同步最新脚本 | 资源构建逻辑不同，例如仍使用默认 WakeNet 资源 | 确认 `scripts/build_expression_assets_with_wake_word.py` 存在且参与构建 |
| partition table 或 flash 地址不同 | 资源找不到、UI 异常、启动失败、OTA 分区错乱 | 固定使用 `partitions/v2/16m.csv` 和显式 `write_flash` 地址 |
| 烧录了不同目录里的产物 | 以为烧当前分支，实际烧了旧 temp build | 烧录前打印并记录产物路径和 hash |

## 当前标准配置

当前本机使用的 2ST 标准环境如下：

- 工作区：`/Users/wyg/vsProjects/xiaozhi-esp32-customized`
- 当前分支：`runtime-wake-word-expression-assets`
- 当前 HEAD：`a4a9757`
- 标准 release 配置：`main/boards/echoear-2st/config.json`
- 2ST 构建树：`/private/tmp/xiaozhi-from83-2st-build`
- 构建目录：`/private/tmp/xiaozhi-from83-2st-build/build-echoear-2st`
- 目标芯片：`ESP32-S3`
- 常用串口：`/dev/cu.usbmodem101`
- ESP-IDF：`/Users/wyg/.espressif/v5.5.4/esp-idf`
- Python 虚拟环境：`/Users/wyg/.espressif/tools/python/v5.5.4/venv`

当前 2ST 配置关键项：

```text
CONFIG_IDF_TARGET="esp32s3"
CONFIG_BOARD_TYPE_ECHOEAR_2ST=y
CONFIG_PARTITION_TABLE_CUSTOM=y
CONFIG_PARTITION_TABLE_FILENAME="partitions/v2/16m.csv"
CONFIG_FLASH_EXPRESSION_ASSETS=y
CONFIG_USE_CUSTOM_WAKE_WORD=y
CONFIG_CUSTOM_WAKE_WORD="xiao tu dou"
CONFIG_CUSTOM_WAKE_WORD_DISPLAY="小土豆"
CONFIG_CUSTOM_WAKE_WORD_THRESHOLD=20
CONFIG_SR_MN_CN_MULTINET7_QUANT=y
CONFIG_MMAP_FILE_NAME_LENGTH=32
```

如果走项目 release 脚本，2ST 与 VoCat 分别使用不同 board 配置：

```bash
python scripts/release.py esp-vocat
python scripts/release.py echoear-2st
```

其中：

- `main/boards/esp-vocat/config.json` 生成 VoCat 包，板型为 `CONFIG_BOARD_TYPE_ESP_VOCAT`
- `main/boards/echoear-2st/config.json` 生成 2ST 包，板型为 `CONFIG_BOARD_TYPE_ECHOEAR_2ST`

当前标准资源逻辑：

- `CONFIG_FLASH_EXPRESSION_ASSETS=y` 时生成 `expression_assets.bin`
- `CONFIG_USE_CUSTOM_WAKE_WORD=y` 时使用 `scripts/build_expression_assets_with_wake_word.py`
- 资源包里应包含 MultiNet 模型和唤醒命令 `xiao tu dou` / `小土豆`
- 启动日志应出现 `CustomWakeWord`、`MN_COMMAND` 或 `multinet` 相关内容
- 如果启动日志出现 `AfeWakeWord` 或 `wn9_...`，说明实际资源仍是固定 WakeNet，不是当前标准产物

当前已生成产物的 hash 示例：

```text
xiaozhi.bin:
a387608bcee52c1a1595e10b61022dbc6b6e84b1c653211d6eb37659c5cff17a

expression_assets.bin:
b71fbfc12c672f4c78835bf0b20d766765ff3fe9e7eccf0e1499a511d8e5a814

partition-table.bin:
4811619cacae08ef2e0e71b7220c6033a346ca5da7ca179082408c963ef530b5
```

这些 hash 只能代表本次构建产物。重新构建、切换工具链或修改配置后，hash 可能变化；团队协作时应以同一次发布包中的 hash 为准。

## 烧录前确认

先确认当前源码和串口：

```bash
cd /Users/wyg/vsProjects/xiaozhi-esp32-customized
git branch --show-current
git rev-parse --short HEAD
git status --short
/Users/wyg/.espressif/tools/python/v5.5.4/venv/bin/esptool.py --port /dev/cu.usbmodem101 chip_id
```

建议要求：

- `git branch --show-current` 为本次约定分支
- `git rev-parse --short HEAD` 为本次约定 commit
- `git status --short` 为空，或明确记录所有允许的本地改动
- `chip_id` 能识别到 `ESP32-S3`

如果 `/dev/cu.usbmodem101` 不存在，先查看串口：

```bash
ls /dev/cu.*
```

## 标准构建流程

进入 2ST 构建树：

```bash
cd /private/tmp/xiaozhi-from83-2st-build
```

如果怀疑构建缓存不干净，先删除构建目录：

```bash
rm -rf build-echoear-2st
```

使用固定 IDF 环境和 2ST 配置构建：

```bash
zsh -lc 'export IDF_PATH=/Users/wyg/.espressif/v5.5.4/esp-idf IDF_PYTHON_ENV_PATH=/Users/wyg/.espressif/tools/python/v5.5.4/venv IDF_PYTHON_CHECK_CONSTRAINTS=0; export PATH=/Users/wyg/.espressif/tools/python/v5.5.4/venv/bin:/Users/wyg/.espressif/v5.5.4/esp-idf/tools:/Users/wyg/.espressif/tools/xtensa-esp-elf/esp-14.2.0_20260121/xtensa-esp-elf/bin:/Users/wyg/.espressif/tools/xtensa-esp-elf-gdb/16.3_20250913/xtensa-esp-elf-gdb/bin:/Users/wyg/.espressif/tools/esp32ulp-elf/2.38_20240113/esp32ulp-elf/bin:/Users/wyg/.espressif/tools/cmake/3.30.2/bin:/Users/wyg/.espressif/tools/ninja/1.12.1:$PATH; cd /private/tmp/xiaozhi-from83-2st-build; idf.py -B build-echoear-2st -DSDKCONFIG=sdkconfig.echoear-2st -DSDKCONFIG_DEFAULTS="sdkconfig.defaults;sdkconfig.defaults.esp32s3;sdkconfig.echoear-2st.defaults" build'
```

构建成功后必须存在：

```text
build-echoear-2st/bootloader/bootloader.bin
build-echoear-2st/partition_table/partition-table.bin
build-echoear-2st/ota_data_initial.bin
build-echoear-2st/xiaozhi.bin
build-echoear-2st/expression_assets.bin
```

构建日志中应能看到类似内容：

```text
Runtime wake word expression assets build configured
Building expression assets with runtime wake word support
wake command: xiao tu dou (小土豆)
```

构建后记录产物 hash：

```bash
shasum -a 256 \
  build-echoear-2st/xiaozhi.bin \
  build-echoear-2st/expression_assets.bin \
  build-echoear-2st/partition_table/partition-table.bin
```

## 标准擦除流程

如果只是日常快速迭代，可以不擦整片 Flash；但只要出现以下情况，必须先擦除：

- 唤醒词与预期不同
- UI、表情或图标与预期不同
- 配对码、绑定、音量等状态异常
- 不确定上一次烧录是否完整
- 不同电脑烧录结果对不上

擦除整片 Flash：

```bash
zsh -lc 'cd /private/tmp/xiaozhi-from83-2st-build/build-echoear-2st && /Users/wyg/.espressif/tools/python/v5.5.4/venv/bin/python -m esptool --chip esp32s3 -p /dev/cu.usbmodem101 -b 460800 --before usb_reset --after hard_reset erase_flash'
```

擦除后板子会重启，串口可能短暂消失。等待设备回来：

```bash
zsh -lc 'for i in {1..30}; do /Users/wyg/.espressif/tools/python/v5.5.4/venv/bin/esptool.py --port /dev/cu.usbmodem101 chip_id >/tmp/echoear-chipid.log 2>&1 && cat /tmp/echoear-chipid.log && exit 0; sleep 2; done; cat /tmp/echoear-chipid.log; exit 1'
```

## 标准烧录流程

推荐使用显式 `write_flash`，固定每个分区地址，避免 `idf.py flash` 使用错误配置或错误构建目录：

```bash
zsh -lc "cd /private/tmp/xiaozhi-from83-2st-build/build-echoear-2st && /Users/wyg/.espressif/tools/python/v5.5.4/venv/bin/python -m esptool --chip esp32s3 -p /dev/cu.usbmodem101 -b 460800 --before usb_reset --after hard_reset write_flash --flash_mode dio --flash_size 16MB --flash_freq 80m 0x0 bootloader/bootloader.bin 0x8000 partition_table/partition-table.bin 0xd000 ota_data_initial.bin 0x20000 xiaozhi.bin 0x800000 expression_assets.bin"
```

固定地址说明：

- `0x0`：`bootloader/bootloader.bin`
- `0x8000`：`partition_table/partition-table.bin`
- `0xd000`：`ota_data_initial.bin`
- `0x20000`：`xiaozhi.bin`
- `0x800000`：`expression_assets.bin`

Flash 参数固定为：

```text
--flash_mode dio
--flash_size 16MB
--flash_freq 80m
```

烧录完成后应看到：

```text
Hash of data verified.
Leaving...
Hard resetting via RTS pin...
```

## 启动日志确认

烧录完成后打开 monitor：

```bash
zsh -lc 'cd /private/tmp/xiaozhi-from83-2st-build && export IDF_PATH=/Users/wyg/.espressif/v5.5.4/esp-idf IDF_PYTHON_ENV_PATH=/Users/wyg/.espressif/tools/python/v5.5.4/venv IDF_PYTHON_CHECK_CONSTRAINTS=0; export PATH=/Users/wyg/.espressif/tools/python/v5.5.4/venv/bin:/Users/wyg/.espressif/v5.5.4/esp-idf/tools:/Users/wyg/.espressif/tools/xtensa-esp-elf/esp-14.2.0_20260121/xtensa-esp-elf/bin:/Users/wyg/.espressif/tools/xtensa-esp-elf-gdb/16.3_20250913/xtensa-esp-elf-gdb/bin:/Users/wyg/.espressif/tools/esp32ulp-elf/2.38_20240113/esp32ulp-elf/bin:/Users/wyg/.espressif/tools/cmake/3.30.2/bin:/Users/wyg/.espressif/tools/ninja/1.12.1:$PATH; idf.py -B build-echoear-2st -p /dev/cu.usbmodem101 monitor'
```

如果命令报 `Monitor requires standard input to be attached to TTY`，需要在带 TTY 的终端里运行。

基础硬件日志建议确认：

```text
Board: ... SKU=echoear-2st
I2C device found at 0x15
I2C device found at 0x18
I2C device found at 0x40
CST816S: IC id: 181
Touch controller initialized
```

运行时唤醒词标准日志建议确认：

```text
CustomWakeWord
MN_COMMAND
xiao tu dou
小土豆
```

如果看到下面内容，说明当前设备实际还是固定 WakeNet 资源，不是标准 MultiNet 资源：

```text
AfeWakeWord
wn9_
你好喵伴
```

## 团队协作建议

最稳的方式不是每个人本机构建，而是统一产出一个烧录包。烧录包至少包含：

```text
bootloader.bin
partition-table.bin
ota_data_initial.bin
xiaozhi.bin
expression_assets.bin
flash_args.txt
build-info.txt
```

`build-info.txt` 建议记录：

```text
git branch
git commit
git status --short
ESP-IDF path and version
SDKCONFIG / SDKCONFIG_DEFAULTS
shasum -a 256 for all .bin files
build time
```

团队成员烧录时只使用同一套 `.bin` 和同一个 `flash_args.txt`。这样可以避免“分支一样但本机构建产物不同”的问题。

## 推荐顺序

日常开发：

```text
确认分支和改动 -> build -> 记录 hash -> write_flash -> monitor 验证日志
```

结果不一致或状态可疑：

```text
确认分支和改动 -> rm -rf build-echoear-2st -> build -> 记录 hash -> erase_flash -> 等待 chip_id 恢复 -> write_flash -> monitor 验证日志
```

团队发布：

```text
固定机器/CI 构建 -> 产出烧录包和 hash -> 其他人只烧同一套产物 -> monitor 验证关键日志
```
