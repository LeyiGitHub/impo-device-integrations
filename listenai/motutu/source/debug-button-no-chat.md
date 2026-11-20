# Debug Session: button-no-chat
- **Status**: [OPEN]
- **Issue**: 镜像已下载到设备，但设备“没啥响应”，按键后没有进入对话链路。
- **Debug Server**: pending
- **Log File**: .dbg/trae-debug-log-button-no-chat.ndjson

## Reproduction Steps
1. 将最新镜像下载到设备。
2. 等待设备启动完成。
3. 单击按键，观察是否有提示音、日志、唤醒、录音、云对话行为。

## Hypotheses & Verification
| ID | Hypothesis | Likelihood | Effort | Evidence |
|----|------------|------------|--------|----------|
| A | 按键事件没有上报到 `VOICE_MSG_BUTTON_CHANGE`，输入链路断在按键驱动或消息总线前面 | High | Low | Pending |
| B | 按键事件有上报，但在 `main.c` 的按键分支里没有真正发出 Lingxin 唤醒消息 | High | Low | Pending |
| C | Lingxin 语音链路没有初始化成功，按键触发后因为云链路未就绪而立即失败 | High | Medium | Pending |
| D | 录音/播放器/音频设备初始化异常，导致按键后无法进入录音或无任何反馈 | Medium | Medium | Pending |
| E | 设备启动后卡在异常状态或频繁重连，表面上像“按键无响应” | Medium | Low | Pending |

## Log Evidence
- `tmp/run-log-button-no-chat.txt` 启动日志显示设备已完成基础初始化，ADB shell 可进入。
- 串口日志中 `app.datas` 记录：`voice_work_mode: 0x01`，当前默认是“语音唤醒开，按键唤醒位未开”。
- `adb shell "lingxin init"` 后 `lingxin trace` 显示：`init:voice_chat_init_ok`，说明 Lingxin 初始化成功，不是死在 SDK bring-up。
- `adb shell "lingxin start"` 后 `lingxin trace` 显示：`chat:begin|init:begin|chat:get_start_props|chat:disable_welcome_audio|chat:app_single...`，说明 shell 主动触发时能进入 Lingxin 聊天启动链路。
- 静态代码证据：
  - `apps/arcs-mini/main.c` 会在 `button_changed()` 入口先执行 `app_should_open_info_by_cloud_state()`。
  - `src/server/lschat_server/voice_cloud.c` 的 `voice_cloud_get_state()` 在未使用 LSChat 云链路时，会回落成 `VOICE_CLOUD_STATE_CONNECT_FAILED`。
  - 这会让 Lingxin 模式下的单击按键被旧云状态页拦截，进不到 `VOICE_MSG_WAKEUP_BUTTON_START`。

## Verification Conclusion
- 当前最可能根因已确认：**Lingxin 模式下，单击按键被旧 LSChat 的云状态拦截逻辑提前 return，导致无法进入对话。**
- 已做两类修改：
  1. 增加调试日志，记录按钮是否被重定向、是否真正发布 Lingxin wakeup start。
  2. 最小修复：Lingxin 模式下单击按键不再走旧云状态页重定向，优先进入语音唤醒。
- 新固件已编译通过：`build-v2_1/arcs-mini.bin`
