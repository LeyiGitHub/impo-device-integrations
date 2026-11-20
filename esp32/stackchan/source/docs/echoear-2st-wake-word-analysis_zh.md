# EchoEar 2ST 唤醒词排查记录

本文记录 EchoEar 2ST 当前固件中唤醒词相关的实际现象、代码路径和排查结论。重点是解释为什么配置里看到“小土豆”，但设备实际无法被“小土豆”唤醒，以及 PhoneClaw 的唤醒词同步为什么会失败。

## 当前结论

当前设备实际运行的唤醒词不是“小土豆”，而是固定 WakeNet 模型：

```text
你好喵伴
```

串口日志中的关键证据：

```text
AfeWakeWord: Model 0: wn9_nihaomiaoban_tts2
AFE_CONFIG: Set WakeNet Model: wn9_nihaomiaoban_tts2
WakeNet(... 你好喵伴 ...)
AFE Pipeline: ... WakeNet(wn9_nihaomiaoban_tts2,) -> [output]
```

这说明运行时选择的是 `AfeWakeWord`，不是 `CustomWakeWord`。

因此，喊“小土豆”无法唤醒是预期现象。当前应尝试喊：

```text
你好喵伴
```

## 为什么配置里有“小土豆”

当前构建配置里确实存在自定义唤醒词配置：

```text
CONFIG_USE_CUSTOM_WAKE_WORD=y
CONFIG_CUSTOM_WAKE_WORD="xiao tu dou"
CONFIG_CUSTOM_WAKE_WORD_DISPLAY="小土豆"
CONFIG_CUSTOM_WAKE_WORD_THRESHOLD=20
CONFIG_SR_MN_CN_MULTINET7_QUANT=y
```

这些配置表示固件编译时希望使用 ESP MultiNet 命令词识别，将 `xiao tu dou` 作为自定义唤醒命令。

但实际启动时，系统会加载资源分区里的 `srmodels.bin`。当前 `expression_assets.bin` 里的 `srmodels.bin` 带的是固定 WakeNet 模型 `wn9_nihaomiaoban_tts2`，所以最终运行模型被资源内容覆盖到了固定 WakeNet 路径。

## 代码路径

资源加载路径在 `main/assets.cc`：

```cpp
app.GetAudioService().SetModelsList(assets->models_list_);
```

唤醒词引擎选择路径在 `main/audio/audio_service.cc`：

```cpp
if (esp_srmodel_filter(models_list_, ESP_MN_PREFIX, NULL) != nullptr) {
    wake_word_ = std::make_unique<CustomWakeWord>();
} else if (esp_srmodel_filter(models_list_, ESP_WN_PREFIX, NULL) != nullptr) {
    wake_word_ = std::make_unique<AfeWakeWord>();
}
```

也就是说：

- 资源模型中有 MultiNet：走 `CustomWakeWord`
- 资源模型中只有 WakeNet：走 `AfeWakeWord`
- 当前日志显示走了 `AfeWakeWord`

## PhoneClaw 为什么无法修改

PhoneClaw 的唤醒词同步会通过 MCP 调用设备工具：

```text
self.wake_word.set
```

设备侧实现位于 `main/mcp_server.cc`，最终调用：

```cpp
app.GetAudioService().UpdateCustomWakeWord(command, text, threshold)
```

但 `UpdateCustomWakeWord()` 只支持当前引擎为 `CustomWakeWord` 的情况：

```cpp
auto custom_wake_word = dynamic_cast<CustomWakeWord*>(wake_word_.get());
if (custom_wake_word == nullptr) {
    ESP_LOGW(TAG, "Runtime custom wake word update is not supported by current wake word engine");
    return false;
}
```

当前设备实际是 `AfeWakeWord`，所以 PhoneClaw 同步会失败，并可能显示：

```text
Runtime custom wake word update failed
```

这不是 PhoneClaw 没把“小土豆”发出去，而是设备端当前运行的唤醒词引擎不支持运行时修改。

## “小土豆”生效需要什么

要让“小土豆”真正可用，需要确保设备最终运行 `CustomWakeWord`，并加载包含 MultiNet 的模型资源。

需要同时满足：

- 固件配置启用 `CONFIG_USE_CUSTOM_WAKE_WORD`
- 资源分区里的 `srmodels.bin` 包含 MultiNet 模型
- 启动日志出现 `CustomWakeWord` 相关日志，而不是 `AfeWakeWord`
- `self.wake_word.get` 返回 `runtime_update_supported: true`

理想启动日志应能看到类似：

```text
CustomWakeWord: ...
MN_COMMAND: ...
```

而不是：

```text
AfeWakeWord: Model 0: wn9_nihaomiaoban_tts2
```

## 排查命令

查看当前构建配置：

```bash
rg -n "CUSTOM_WAKE_WORD|USE_CUSTOM_WAKE_WORD|USE_AFE_WAKE_WORD|SR_MN|SR_WN" \
  /private/tmp/xiaozhi-from83-2st-build/sdkconfig.echoear-2st \
  /private/tmp/xiaozhi-from83-2st-build/build-echoear-2st/config/sdkconfig.h
```

查看设备实际启动模型：

```bash
zsh -lc 'cd /private/tmp/xiaozhi-from83-2st-build && export IDF_PATH=/Users/wyg/.espressif/v5.5.4/esp-idf IDF_PYTHON_ENV_PATH=/Users/wyg/.espressif/tools/python/v5.5.4/venv IDF_PYTHON_CHECK_CONSTRAINTS=0; export PATH=/Users/wyg/.espressif/tools/python/v5.5.4/venv/bin:/Users/wyg/.espressif/v5.5.4/esp-idf/tools:/Users/wyg/.espressif/tools/xtensa-esp-elf/esp-14.2.0_20260121/xtensa-esp-elf/bin:/Users/wyg/.espressif/tools/xtensa-esp-elf-gdb/16.3_20250913/xtensa-esp-elf-gdb/bin:/Users/wyg/.espressif/tools/esp32ulp-elf/2.38_20240113/esp32ulp-elf/bin:/Users/wyg/.espressif/tools/cmake/3.30.2/bin:/Users/wyg/.espressif/tools/ninja/1.12.1:$PATH; idf.py -B build-echoear-2st -p /dev/cu.usbmodem101 monitor'
```

重点搜索：

```text
AfeWakeWord
CustomWakeWord
WakeNet
MN_COMMAND
wn9_
```

## 后续修复方向

短期验证：

1. 先按当前日志测试 `你好喵伴` 是否能唤醒。
2. 用 PhoneClaw 同步前，先通过 `self.wake_word.get` 判断设备是否支持运行时更新。
3. PhoneClaw UI 可以在 `runtime_update_supported=false` 时提示“当前固件不支持运行时修改唤醒词”。

固件修复：

1. 重新生成带 MultiNet 的 `srmodels.bin`，并打入 `expression_assets.bin`。
2. 确认启动日志进入 `CustomWakeWord`。
3. 再测试 `小土豆` 和 PhoneClaw 唤醒词同步。

如果需要保留固定 WakeNet 的稳定唤醒能力，则不能依赖 PhoneClaw 运行时改词；固定 WakeNet 的唤醒词取决于模型本身，需要换模型或重新生成资源。

## 运行时唤醒词分支修复方案

分支 `runtime-wake-word-expression-assets` 中的修复方向：

1. `CONFIG_FLASH_EXPRESSION_ASSETS` 与 `CONFIG_USE_CUSTOM_WAKE_WORD` 同时开启时，不再直接使用 `esp_emote_assets` 默认的固定 WakeNet 资源。
2. 新增 `scripts/build_expression_assets_with_wake_word.py`，生成带 MultiNet 的 `expression_assets.bin`。
3. 生成的 `index.json` 会包含：

```json
{
  "srmodels": "srmodels.bin",
  "multinet_model": {
    "language": "cn",
    "duration": 3000,
    "threshold": 0.2,
    "commands": [
      {
        "command": "xiao tu dou",
        "text": "小土豆",
        "action": "wake"
      }
    ]
  }
}
```

4. 中文本地命令改为拼音命令，避免 MultiNet 注册时出现 `invalid command`。

验证重点：

```text
CustomWakeWord
MN_COMMAND
runtime_update_supported: true
```

如果启动日志仍出现下面内容，说明实际烧录的资源仍是固定 WakeNet：

```text
AfeWakeWord: Model 0: wn9_nihaomiaoban_tts2
```
