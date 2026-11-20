# 2026-08-31 Lingxin 对接与调试交接

## 1. 今日任务目的

今天的主要目标有 4 个：

1. 继续推进阿里灵芯（Lingxin）语音链路在当前 ARCS-MINI 固件上的最小闭环。
2. 定位“唤醒词有反应，但后续说话没有回复”的根因。
3. 定位“没有开机/关机提示音”的原因。
4. 在不破坏当前工程整体可编译性的前提下，尽量降低运行时卡死和会话崩溃风险。


## 2. 当前结论摘要

截至今天结束，已经能明确确认这些结论：

1. **Lingxin SDK 初始化本身是成功的。**
   - 设备端日志可到 `init:voice_chat_init_ok`。

2. **唤醒后的本地录音链路是工作的。**
   - 已多次看到：
     - `recorder open ok`
     - `record sender sent=...`
     - `record frames=...`
   - 说明不是“唤醒后麦克风没开”。

3. **之前会话崩溃的一个硬故障已经修掉。**
   - 之前串口异常点落在 FreeRTOS：
     - `uxListRemove`
     - `prvCheckTasksWaitingTermination`
   - 根因高度怀疑是 Lingxin 录音发送线程的双重回收/双重销毁。
   - 已在 `recorder_manager.c` 做修复，刷回设备后，`lingxin start` 不再立刻把系统打崩。

4. **当前主阻塞点已经从“系统异常”收敛为“会话状态残留”。**
   - 新一轮 `lingxin start` 时，状态机经常还残留在上一轮的 `State_Terminate`。
   - 结果是：
     - 新会话还没真正完成建联/启动
     - 就先被旧 terminate 流程拖进去收口
   - 这也是目前“唤醒后无回复”的最可疑根因。

5. **还没有拿到“语音成功 post 到后台”和“TTS 正常回包”的硬证据。**
   - 当前只能确认本地采音和 SDK 内部发送线程在跑。
   - 但尚未稳定看到：
     - `ws connected`
     - `start_task` 成功完成
     - 二进制音频持续成功发往 websocket
     - 收到 mp3 音频块
     - mp3 解码后进入播放器

6. **下行 TTS 格式从代码配置上看是 MP3。**
   - 设备侧再把 MP3 解码成 PCM 播放。


## 3. 参考资料

### 3.1 用户提供/对接相关资料

- 灵芯帮助文档：
  - `https://eagent.edu-aliyun.com/console/device/#/help/adaptation_sdk`
  - `https://eagent.edu-aliyun.com/console/device/#/help/adaption_list`
  - `https://eagent.edu-aliyun.com/console/device/#/help/overview`
  - `https://eagent.edu-aliyun.com/console/device/#/help/charge_and_pickup`
  - `https://eagent.edu-aliyun.com/console/device/#/help/tenant_config`
  - `https://eagent.edu-aliyun.com/console/device/#/help/independent_development_agent`
  - `https://eagent.edu-aliyun.com/console/device/#/help/device_config`
  - `https://eagent.edu-aliyun.com/console/device/#/help/console_manual`
  - `https://eagent.edu-aliyun.com/console/device/#/help/sdk_doc_lexin`
  - `https://eagent.edu-aliyun.com/console/device/#/help/apipure_auth`

### 3.2 仓库内重点参考文件

- 项目总说明：
  - `AGENTS.md`
- Lingxin 服务实现：
  - `src/server/lingxin_server/lingxin_server.c`
  - `src/server/lingxin_server/adapter/lingxin_audio_adapter.c`
  - `src/server/lingxin_server/adapter/lingxin_websocket_adapter.c`
- Lingxin 第三方 SDK：
  - `third_party/AI2T_LingXinEngine/src/voice_chat/chat_api.c`
  - `third_party/AI2T_LingXinEngine/src/voice_chat/chat_state_machine.c`
  - `third_party/AI2T_LingXinEngine/src/voice_chat/protocol_manager.c`
  - `third_party/AI2T_LingXinEngine/src/voice_chat/recorder_manager.c`
  - `third_party/AI2T_LingXinEngine/src/voice_chat/state_upload_module_manager/chat_upload_manager.c`
  - `third_party/AI2T_LingXinEngine/src/voice_chat/state_upload_module_manager/multimodal_upload.c`
- 当前调试记录：
  - `debug-voice-no-reply-freeze.md`
- 关键运行日志：
  - `tmp/voice-no-reply-freeze-com3-during-lingxin-start.txt`
  - `tmp/wake-word-chat-debug.txt`
  - `tmp/wake-word-chat-debug-diag.txt`
  - `tmp/adb-shell-lingxin-start-now.txt`
  - `tmp/adb-shell-lingxin-stop-start.txt`


## 4. 今天做了哪些修改

### 4.1 为了缩减 Lingxin 构建干扰，stub 掉 LSChat 旧云实现

修改文件：

- `src/server/lschat_server/CMakeLists.txt`
- `src/server/lschat_server/voice_cloud_stub.c`（新增）

做法：

- Lingxin 构建下不再编入旧 LSChat 云实现。
- 但保留 `wakeup` 和 `mcp` 子目录，避免头文件依赖断裂。

目的：

- 降低静态 SRAM 压力。
- 减少旧 `voice_cloud_*` 逻辑对 Lingxin 模式的干扰。


### 4.2 做无屏化/内存减负

主要涉及：

- `apps/arcs-mini/prj.conf`
- 若干 UI / server / feature 相关配置

目的：

- 让当前设备不再加载屏幕、LVGL、动画等不必要资源。
- 降低 SRAM 占用，减少卡死和 shell 脆弱性。

结果：

- SRAM 曾从接近 99% 降到约 79%~82% 区间。
- 但运行时小堆余量仍然偏小，仍会放大脆弱性。


### 4.3 给开机/关机提示音补了最小化取证日志

修改文件：

- `src/system/platform.c`
- `apps/arcs-mini/voice_player.c`
- `src/system/powerup.c`

做法：

- 记录 `voice_player_platform_init()` 成功/失败。
- 记录 boot hello tone 请求是否发出、`tone_player` 是否为空、`app_player_play()` 返回值。
- 记录关机音请求是否发出、是否被 `tone_player == NULL` 或 `tone_url == NULL` 跳过。

目的：

- 定位“为什么没有开关机声音”。

当前状态：

- 日志埋点已经进固件。
- 但还没有拿到一条足够干净、无早期丢失的启动日志来完整闭环这件事。


### 4.4 修复 Lingxin 录音发送线程的双重回收问题

核心修改文件：

- `third_party/AI2T_LingXinEngine/src/voice_chat/recorder_manager.c`

主要修改：

- 去掉线程自然退出后的二次 `lingxin_thread_destroy()`。
- 收敛 `send_r_sem` 的销毁所有权，避免 stop 路径和线程退出路径重复销毁。
- 保留停止回调，但不再让线程函数里显式删除自己。

根因依据：

- 崩溃地址反解落在：
  - `uxListRemove`
  - `prvCheckTasksWaitingTermination`
  - `prvIdleTask`
- 与 FreeRTOS 已删除任务回收链表损坏高度一致。

效果：

- 修复后，`lingxin start` 不再像之前那样直接触发系统异常。


### 4.5 给 Lingxin 会话链路补了更细的诊断日志

核心修改文件：

- `src/server/lingxin_server/lingxin_server.c`
- `third_party/AI2T_LingXinEngine/src/voice_chat/protocol_manager.c`

已补的诊断包括：

- Lingxin 诊断 build id：
  - `LINGXIN_DIAG_BUILD_ID`
- `chat begin / init / get_start_props / start_new_chat`
- `start_task` 发送前后日志
- websocket 连接成功日志
- 音频上行计数日志
- 下行音频块统计日志

目的：

- 明确区分：
  - 是不是没连上 websocket
  - 是不是 `start_task` 没成功
  - 是不是二进制音频没发出去
  - 是不是 mp3 从后台没回来


## 5. 关键技术判断

### 5.1 上行音频格式

从代码看，Lingxin 上行音频是：

- `PCM`
- `16kHz`
- `16bit`
- `单声道`

对应代码点主要在：

- `src/server/lingxin_server/adapter/lingxin_audio_adapter.c`
- `third_party/AI2T_LingXinEngine/src/voice_chat/chat_api.c`
- `third_party/AI2T_LingXinEngine/src/voice_chat/state_upload_module_manager/multimodal_upload.c`


### 5.2 下行 TTS 音频格式

当前配置和实现显示：

- 后台下发的是 `mp3`
- 设备侧会先解码 `mp3 -> pcm`
- 再走本地播放器输出

这部分主看：

- `src/server/lingxin_server/adapter/lingxin_audio_adapter.c`


### 5.3 当前最像的主问题

当前最像的主问题不是“单纯没网”，也不是“麦克风没采到音”，而是：

1. 上一轮 Lingxin 会话退出不彻底；
2. 状态机残留在 `State_Terminate`；
3. 新一轮 `State_Event_Wakeup_Detected` 到来时，并没有从干净的 `Idle` 重新开始；
4. 结果在新一轮录音初始化后，又迅速走回 terminate 流程；
5. 导致还没真正完成新会话建联/稳定上传，就先被旧残留流程拖住。


## 6. 今天抓到的关键日志现象

### 6.1 会话崩溃阶段

早先最关键的崩溃现场：

- `terminate_task` begin 前后出现系统异常
- 串口 crash 最终反解到 FreeRTOS task 回收路径

这个阶段当前已经基本跨过去了。


### 6.2 当前最新现象

最新 `lingxin start` 抓到：

- shell 层：
  - `shell schedule async start thread`
  - `start scheduled`

- 随后 SDK/状态机里出现：
  - `recorder_thread_stop_success`
  - `recorder_thread_destroy_success`
  - `recorder_manager_run_stop_callback_fail`
  - 状态机仍处于 `State_Terminate`
  - `event: terminate_task, status: begin`

- 但本地录音线程依旧继续跑：
  - `record sender sent=100`
  - `record sender sent=200`
  - `record sender sent=300`
  - ...

进一步做 `lingxin stop -> lingxin start` 后，还能看到：

- `record sender sent=3200`

这说明：

- 录音发送线程/会话上下文并没有被完全清干净。
- 当前更像“旧 session 残留 + 新 session 重入冲突”。


## 7. 当前还没改好/没闭环的点

### 7.1 唤醒后无回复

还没有完全修好。

当前状态：

- 已经排除“最早直接系统异常崩溃”的那条主故障。
- 但仍未闭环“语音为什么没有真正上传到后台并拿到 TTS 回包”。

当前最可疑位置：

- `third_party/AI2T_LingXinEngine/src/voice_chat/chat_state_machine.c`
- `third_party/AI2T_LingXinEngine/src/voice_chat/chat_api.c`
- `third_party/AI2T_LingXinEngine/src/voice_chat/protocol_manager.c`

重点怀疑方向：

- 启动前未正确清掉上一轮 `State_Terminate`
- `isAIResponseding` / `waitTerminateOrEndSuccess` / runtime context 未正确复位
- 新会话被旧 terminate 流程抢走


### 7.2 开关机提示音

还没有闭环。

当前已做：

- 加了 `voice_player_platform_init`
- 加了 `boot hello tone request`
- 加了 `shutdown tone request`

当前缺口：

- 还没拿到一条足够完整、干净的启动早期日志去判断：
  - 是请求没发
  - 还是播放器没 ready
  - 还是 `app_player_play` 返回失败
  - 还是音频输出链路问题


### 7.3 运行时内存仍偏紧

虽然静态 SRAM 已明显比最初下降，但运行时小堆依然危险。

已知现象：

- shell 容易 `error: closed`
- 某些场景下会话不稳定

这会放大任何状态机和线程清理问题。


## 8. 建议 Claude Code 接手时优先做什么

建议按下面顺序接：

1. **优先修状态残留问题**
   - 重点检查：
     - `state_machine_run_event(State_Event_Wakeup_Detected)`
     - `State_Terminate -> State_Idle`
     - `exit_chat()`
     - `stop_chat_record()`
     - `end_current_chat_runtime_context()`
     - `start_new_chat_runtime_context()`
     - `isAIResponseding`
     - `waitTerminateOrEndSuccess`

2. **在启动前加一次更强的兜底清场**
   - 目标：
     - 如果当前仍在 terminate/exit/残留发送态，就不要直接 `start_new_chat`
     - 先把旧 session 真正收干净，再开新轮次

3. **继续确认 websocket 建联和音频二进制发送**
   - 重点关注本次已加的诊断日志：
     - `chat_manager_ws_connected`
     - `chat_manager_start_task_send`
     - `chat_manager_send_audio_ok`
     - `chat_manager_recv_audio_frame`

4. **等对话链路稳定后，再收开关机提示音**
   - 那部分目前有埋点，但不建议在 Lingxin 会话状态还乱的时候并行乱改。


## 9. 当前编译与烧录环境

### 9.1 操作系统

- Windows

### 9.2 仓库路径

- `D:\work\mhzw\arcs-mini\smart-car`

### 9.3 当前常用构建目录

- `build-v2_1`

### 9.4 当前常用构建命令

```powershell
.\build.ps1 -S .\apps\arcs-mini -B build-v2_1 -DBOARD=arcs_mini
```

### 9.5 工具链与环境

从本机实际构建输出可确认：

- `LISTENAI_TOOLS_PATH`
  - `C:\Users\marshall\.listenai\listenai-tools`
- `NUCLEI_TOOLCHAIN_PATH`
  - `C:\Users\marshall\.listenai\gcc`
- `ARCS_BASE`
  - `D:/work/mhzw/arcs-mini/smart-car/arcs-sdk`

### 9.6 当前常用烧录方式

#### ADB recovery 刷 app 分区

```powershell
.\adb_download.ps1 -S res\arcs-mini -B build-v2_1 app
```

如果 `adb reboot recovery` 不稳定，可先：

```powershell
adb shell "recovery"
```

待设备变成 `BOOT-*` 后再跑 `adb_download.ps1`。

#### 串口烧录 app 分区

```powershell
tools\cskburn\cskburn.exe -C arcs -b 3000000 -s COM3 --verify-all 0x600000 build-v2_1\arcs-mini.bin
```

### 9.7 当前资源占用

最近一次成功编译输出：

- `PSRAM: 66.70%`
- `FLASH: 31.87%`
- `SRAM: 82.16%`


## 10. 当前板子与设备信息

- Chip ID:
  - `6b3bc01b1242ccbd`
- 当前常见 ADB serial:
  - `FFBBCCDDEE001122`
- recovery / BOOT 模式设备名：
  - `BOOT-6b3bc01b1242ccbd`


## 11. 最后状态

### 已完成

- Lingxin 基本接入和构建打通
- LSChat 旧云实现 stub 化
- 无屏化减配
- 录音发送线程双重回收问题修复
- 多轮调试日志补充
- 多次重新编译和烧录

### 未完成

- 唤醒后完整对话闭环
- 后台音频上行/下行全量证据闭环
- 开关机提示音闭环

### 当前最重要的一句话

**当前最像的根因不是“音频没采到”或“单纯 TTS 没回来”，而是 Lingxin 旧会话退出不彻底，导致新会话启动时仍残留在 `State_Terminate`，从而阻断了正常的建联、上传与回包流程。**
