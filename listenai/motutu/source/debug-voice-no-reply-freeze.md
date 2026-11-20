# Debug Session: voice-no-reply-freeze
- **Status**: [OPEN]
- **Issue**: 设备仍无开关机提示音；唤醒词似乎有反应，但后续对话没有回复，需要确认当前运行状态、Lingxin 会话推进位置以及运行时内存/线程状态。
- **Debug Server**: not-used-for-embedded-adb-session
- **Log File**: tmp/voice-no-reply-freeze-runtime.txt

## Reproduction Steps
1. 设备正常启动，观察是否有开机提示音。
2. 触发唤醒词，观察是否进入完整对话。
3. 通过 ADB shell 抓取 `lingxin status`、`lingxin trace`、`heap`、`threads` 等运行态信息。
4. 必要时重启设备并抓取启动阶段日志，检查开机音与 Lingxin 初始化链路。

## Hypotheses & Verification
| ID | Hypothesis | Likelihood | Effort | Evidence |
|----|------------|------------|--------|----------|
| A | 开关机音请求发出过早，播放器未 ready 或播放目标未就绪，导致提示音没有真正入队 | High | Low | Pending |
| B | Lingxin 唤醒后已进入 `start_new_chat`，但录音链路 `audio0`/callback 未真正送数，导致后续无响应 | High | Low | Pending |
| C | Lingxin 录音正常，但卡在 TTS/播放链路，所以看起来像“只有唤醒没有回复” | Medium | Medium | Pending |
| D | 某个线程或消息路径阻塞，导致 shell 易断、会话不推进或设备软卡死 | High | Low | Pending |
| E | 静态内存已下降，但动态峰值仍接近边界，触发分配失败或资源竞争 | Medium | Low | Pending |

## Log Evidence
- `tmp/run-log-button-no-chat.txt` 显示 `adb shell` 会立即关闭：`adb shell task start` 后紧接着 `adb close` / `adb shell task exit`，说明当前运行态存在异常，无法稳定维持 shell。
- 现有历史日志 `debug-button-no-chat.md` 已确认：
  - `lingxin init` 可达到 `init:voice_chat_init_ok`
  - `lingxin start` 可达到 `chat:get_start_props` / `chat:start_new_chat`
  说明 Lingxin 不是死在最早的 SDK bring-up。
- 现有缓存日志 `tmp/boot-debug-after-serial-flash.txt`、`tmp/button-live-capture-postfix.txt` 只持续出现 `app_wakeup` / `wakeup_algo` 前端日志，没有看到 `voice_player_ready`、`boot hello tone queued`、`recorder open`、`record sender`、`playback` 等后续链路日志。
- 新增取证日志已加入：
  - `src/system/platform.c`：记录 `voice_player_platform_init` 成功/失败
  - `apps/arcs-mini/voice_player.c`：记录 boot hello tone 请求、`tone_player` 指针、`app_player_play` 返回值
  - `src/system/powerup.c`：记录关机音请求是否因为 `tone_player` 为空或播放失败被跳过
- 当前带日志镜像：`build-v2_1/arcs-mini.bin`
- 本轮运行态新证据：
  - `adb shell "device get_device_id"` 可正常返回：`Chip ID: 6b3bc01b1242ccbd`。
  - `adb shell "heap"` 返回两段堆信息，其中大堆（PSRAM）剩余约 `4114976 B`，小堆（SRAM）仅剩 `5548 B`，最小剩余 `5332 B`，说明**运行时 SRAM 余量极小**。
  - `adb shell "lingxin start"` 后立即出现：
    - `Lingxin enabled, initing=0, starting=1, chatting=0, probing=0`
    - `[Lingxin] record sender sent=700, drop=0, last_len=640`
    - `Lingxin trace: lingxin_diag_20260519_1358|chat:begin|init:begin|chat:get_start_props|chat:disable_welcome_audio|chat:app_single`
    说明录音与发送线程已经工作，Lingxin 至少推进到了聊天启动链路中段。
  - `adb shell "lingxin probe"` 后 trace 为：
    - `probe:begin|probe:ws_init_call|probe:ws_init_ok|probe:connecting|probe:ws_connect_ok|probe:disconnected`
    说明 websocket 能连上，但随后很快断开。
  - 设备在并发 shell/抓日志时再次出现 `adb error: closed`，且掉线后抓到的串口日志 `tmp/voice-no-reply-freeze-com3-after-drop.txt` 显示：
    - boot 重新启动
    - `lisa_display` / `panel.st7789p3` 初始化
    说明当前板子运行的仍是**带显示栈的固件**，不是已编好的 headless 版本。
- 通过 `build-v2_1/arcs-mini.lst` 对 crash 地址反解后确认：
  - `0x30771734 -> uxListRemove`
  - `0x30773a28 -> prvCheckTasksWaitingTermination`
  - `0x30773a58 -> prvIdleTask`
  说明异常不是直接炸在 `protocol_manager.c` 文本日志那一行，而是**某个任务被删除/回收时破坏了 FreeRTOS 待回收任务链表**。
- 对 `third_party/AI2T_LingXinEngine/src/voice_chat/recorder_manager.c` 复核发现，录音发送线程存在明显的双重回收风险：
  - 外部 `stop_send_thread(0)` 在等待线程退出后又调用 `lingxin_thread_destroy(send_thread_pid)`
  - 但 `lisa_thread_create()` 的统一入口在业务线程函数返回后本身就会 `vTaskDelete(NULL)`
  - 同一条路径上 `send_r_sem` 还会被外部 stop 路径和线程退出路径双重销毁
  这与 `uxListRemove/prvCheckTasksWaitingTermination` 崩点高度吻合。
- 已实施修复：
  - `recorder_manager.c` 中移除发送线程正常退出后的二次 `lingxin_thread_destroy()`
  - 收敛 `send_r_sem` 的销毁所有权，避免 stop 路径与线程退出路径重复销毁
  - 保留 `wait_send_left` 场景下的停止回调，但不再在线程函数内显式删除自己
- 修复后重新编译 `build-v2_1` 成功，资源占用：
  - `SRAM 82.16%`
  - `PSRAM 66.70%`
  - `FLASH 31.86%`
- 已通过串口 `COM3` 使用：
  - `tools/cskburn/cskburn.exe -C arcs -b 3000000 -s COM3 --verify-all 0x600000 build-v2_1/arcs-mini.bin`
  成功把新 `app` 分区烧回设备。

## Verification Conclusion
- A: **Inconclusive**
  - 需要新镜像启动日志确认 `voice_player_platform_init` 是否失败，或 boot hello tone 是否真正入队/播放失败。
- B: **Inconclusive**
  - 旧证据表明 Lingxin 可进入 `start_new_chat`，本轮又看到 `record sender sent=700, drop=0`，说明录音/送流链路已工作；更像不是“麦没开”。
- C: **Inconclusive**
  - 目前还没有看到 TTS 回包或播放器事件；结合 websocket `ws_connect_ok` 后很快 `disconnected`，更怀疑云端会话未持续推进或回包后播放链路异常。
- D: **Confirmed**
  - 设备在当前固件下存在明显运行态异常：并发 shell/抓日志会触发 `adb error: closed`，随后设备甚至重新走 boot。
- E: **Confirmed**
  - 运行时 SRAM 小堆仅剩约 `5.5 KB`，余量过小；再结合串口证据确认当前板子还在跑带显示栈的固件，说明无屏减配尚未真正落到设备上。
- F: **Confirmed**
  - `terminate_task` 只是最后一条用户态日志；真正异常发生在 FreeRTOS Idle 回收已删除任务时，根因更像 Lingxin 录音发送线程的双重销毁/双重回收，而不是单纯 websocket 文本发送内容本身。
