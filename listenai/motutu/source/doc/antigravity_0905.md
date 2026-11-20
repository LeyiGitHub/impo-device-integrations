# 2026-09-05 灵心全双工语音对话无回应排查与修复方案

> 日期：2026-09-05  
> 适用工程：ARCS-MINI `apps/arcs-mini`，板型 `arcs_mini`  
> 参考协议：[阿里云灵心平台 - 语音进语音出应用全双工 API](https://eagent.edu-aliyun.com/console/device/#/help/api_device_without_sdk_voice_in_voice_out_app_full_duplex_api)

---

## 1. 现象与核心矛盾

### 现象
唤醒词（如“小周小周”、“小球圈圈”）成功命中后，设备播报唤醒响应或进入等待，但用户随后说话时，设备没有任何回应。

### 核心协议流程对照
官方全双工协议时序：
```text
1 请求websocket建连
2 确认websocket建连
3 发送start_task事件 (task=chat_full_duplex)
4 服务端发送确认事件task_started
loop（包含5-16）
  loop[设备音频持续传输] （包含5-8）
     5 发送音频流01
     6 发送音频流...
    alt[识别到ASR结果]
     7 服务端发送 asr_ended 事件
    alt[如果触发打断]
     8 服务端发送 task_interrupted 事件
     9 服务端执行 agent flow 指令识别
    10 服务端执行 tts
  loop（包含11-15）
    11 服务端向客户端推送音频流01
    12 服务端向客户端推送音频流02
    13 服务端推送识别结果 text_output
    14 服务端向客户端推送音频流03
    15 服务端向客户端推送音频流...
16 服务端发送 task_ended 确认结束
```

### 关键认知校准
1. **持续音频流**：在 `task_started` 后，本地录音应持续不断地上送到云端 WebSocket，不需要本地 VAD 提前掐断上行。
2. **云端负责断句**：一句话是否结束，完全由云端 ASR/VAD 模型判定；一旦判定成句，服务端立即下发 `asr_ended` 并开始下发 TTS 音频分片。
3. **打断事件是条件分支**：时序中第 8 步的 `task_interrupted` 是 `alt[如果触发打断]` 分支（只在用户打断正在播报的 AI 时才发送）。在普通的正常对话问答中，**服务端绝不发送 `task_interrupted`**！

---

## 2. 根因剖析

### 2.1 状态机拒收 TTS 下行音频
在 `third_party/AI2T_LingXinEngine/src/voice_chat/chat_state_machine.c`：
```c
void state_machine_receive_mp3_data(void *buf, int rlen)
{
  if (chat_current_state == State_Upload_Transfer && s_full_duplex_task_interrupted)
  {
    // 只有打断标志置位时才允许播放
    ...
  }
  ...
  lingxin_log_error("状态值不对,不可接受mp3数据，当前状态是 %s", get_chat_state_description(chat_current_state));
}
```
前期代码误将 `task_interrupted` 当成了每次问答服务端必发的前置信号。正常对话时该标志为 `false`，状态机一直保持在 `State_Upload_Transfer`，结果导致服务端下发的所有 TTS 音频分片被 100% 丢弃！

### 2.2 本地幅度 VAD 越权干预全双工
在 `src/server/lingxin_server/adapter/lingxin_audio_adapter.c` 中：
- 如果本地人声音量稍小或未触发判定门限，累积到 30 秒时直接调用 `lingxin_chat_upload_manager_vad_exit()`，整场会话强行退出；
- 如果检测到人声后紧接着检测到静音，会调用 `stop_chat_record()`，向云端发送 `end_audio` 并关闭本地录音，破坏了全双工音频持续上行。

### 2.3 `asr_ended` 未同步端侧状态
在 `protocol_manager.c` 中，收到 `asr_ended` 仅仅打日志，端侧状态机未被唤醒准备承接下行。

---

## 3. 修复方案实施细节

### 3.1 `chat_state_machine.c`
- **文件**：`third_party/AI2T_LingXinEngine/src/voice_chat/chat_state_machine.c`
- **改动**：
  1. 移除 `state_machine_receive_mp3_data()` 中的 `&& s_full_duplex_task_interrupted` 检查：全双工模式在 `State_Upload_Transfer` 下只要收到 MP3 音频帧，立即初始化并行播放管理器 `playback_manager_init(download_type)` 并喂入数据，支持边录边播。
  2. 在 `state_machine_notify_task_interrupted()` 中补充真正的打断处理：当服务端判定用户打断并下发 `task_interrupted` 时，立即调用 `playback_manager_terminate()` 停止扬声器播报。

### 3.2 `protocol_manager.c`
- **文件**：`third_party/AI2T_LingXinEngine/src/voice_chat/protocol_manager.c`
- **改动**：
  - 移除收到 `task_interrupted` 时调用 `notify_all_listeners(CHAT_EVENT_ON_VAD_END, "", 0)` 的错误逻辑（该调用原本会导致停录并向服务端发送 `end_audio`）。打断只停播，不停录。

### 3.3 `lingxin_audio_adapter.c`
- **文件**：`src/server/lingxin_server/adapter/lingxin_audio_adapter.c`
- **改动**：
  - 在全双工模式下，停用本地 `silence_after_speech` 调用 `stop_chat_record()` 停录与发 `end_audio` 的行为；
  - 仅保留 `!recorder->auto_end_speech_seen`（即完全未说话）在 30 秒到达时的看门狗退出保护；一旦说话，持续推送音频由云端 Cloud VAD 断句。

---

## 4. 固件编译与烧录结果

1. **编译命令**：
   ```powershell
   powershell -ExecutionPolicy Bypass -File .\build.ps1 -S .\apps\arcs-mini -DBOARD=arcs_mini
   ```
   **结果**：构建成功，生成 `build/arcs-mini.bin` (2,690,908 字节)。

2. **烧录方式**：
   - 串口烧录工具：`tools/cskburn/cskburn.exe`
   - 目标串口：`COM3`，波特率：`3000000`
   - 烧录命令：
     ```powershell
     tools\cskburn\cskburn.exe -C arcs -b 3000000 -s COM3 --verify-all 0x600000 build\arcs-mini.bin
     ```
   - 校验结果：
     `md5 (0x00600000-0x00890F5C): a5aff09c8b849b837632f0e687a97351`
     `Resetting... Finished`
   - 烧录状态：**成功完成**。

3. **设备启动提示**：
   由于通过串口烧录，设备复位后需要按键启动或重新插拔供电使设备重新上线。

---

## 5. 第二轮调试：断网重连播报与无 TTS 根因定位及修复

### 5.1 现场复现与矛盾现象
在上一轮固件烧录重启后，用户反馈：
> 唤醒后输入声音，设备老提示“网络连接已断开”，紧接着又提示“网络连接已成功”，始终不播放 TTS 音频。

### 5.2 核心根因剖析

#### 1. 静态 Wi-Fi Bootstrap 冲突导致 Wi-Fi 崩溃重置（Hypothesis E 确认）
- **触发逻辑**：
  在 `apps/arcs-mini/main.c` 的 `app_static_wifi_bootstrap_task` 中：
  系统在启动阶段一方面由 `sys_network_manager_init()` 调用 `sys_wifi_start(true)` 开启了底层 WiFi Manager 的后台自动连接线程（`wifi_mgr_auto_connect_start`）；
  另一方面，`app_static_wifi_bootstrap_task` 在调用 `sys_wifi_save_ap()` 写入静态热点凭据后，又紧接着调用了阻塞式的 `sys_network_connect_wifi()`（内部直接调用底层 `wifi_mgr_sta_connect()`）。
- **崩溃连锁反应**：
  由于底层的后台自动重连机制已经持有 Wi-Fi STA 并可能正在握手或已建链，此时并发调用的 `wifi_mgr_sta_connect()` 会出现资源竞争和超时（内部返回 `-116`）：
  `arcs_wifi_sta_connect return: -116` -> `static WiFi bootstrap connect request failed: -116`。
  底层驱动随即报告 `wifi disconnected, error_code:203`，直接把现有的 STA 链路强行掐断！
- **断网提示音触发**：
  Wi-Fi 跌落后，发布 `VOICE_MSG_SYSTEM_NETWORK_DISCONNECTED`，触发播放 `TONE_ID_60`（060_network_fail.mp3 / 065_net_error.mp3，“网络连接已断开”）。
- **WebSocket 中断与 TTS 丢失**：
  在用户说话期间，Wi-Fi 突然掉线导致已建立的 TLS WebSocket 遭遇致命网络错误（`status:1006`，`nopoll_conn_tls_receive connection error return -76`），语音会话被强制销毁重置。
- **随后重连成功**：
  底层 WiFi Manager 自动重连线程在 1-2 秒内重新捕获热点并分配 IP，发布 `VOICE_MSG_SYSTEM_NETWORK_CONNECTED`，触发播放 `TONE_ID_59`（059_network_suc.mp3，“网络连接已成功”）。
  但这使得刚刚被掐死的全双工语音会话无法恢复，服务端下发的 TTS 音频永远无法被端侧接收。

#### 2. Shell 调试日志截断与丢失
- 在 `src/shell/cmd/logbuf.c` 中，原逻辑分块大小 `LOGBUF_PRINT_CHUNK = 240`，而 letter-shell 的 `SHELL_PRINT_BUFFER` 仅有 128 字节，导致 `shellPrint` 格式化时每一块被截断丢失 113 字节；且紧密调用引发 USB/ADB 输出流瞬间丢包溢出。
- 在 `src/shell/cmd/lingxin.c` 中，`lingxin_cmd_trace` 用单次 `shellPrint` 输出最大 1024 字节的 trace，同样被 128 字节截断。

### 5.3 代码修复方案

1. **`apps/arcs-mini/main.c`**：
   - 彻底移除 `app_static_wifi_bootstrap_task` 中多余且引发竞争冲突的 `sys_network_connect_wifi()` 阻塞调用。
   - 在 `sys_wifi_save_ap()` 成功写入热点后，直接调用 `sys_wifi_start(true)` 确保 WiFi Manager 自动连接接管，彻底消除 `-116` 撞断现存 Wi-Fi 连接的严重 Bug。

2. **`src/shell/cmd/logbuf.c`**：
   - 包含 FreeRTOS 任务头文件，分块大小调整为 `LOGBUF_PRINT_CHUNK 64U`。
   - 绕过 `shellPrint` 缓冲区，直接使用 `shell->write` 写入，并在每个 chunk 间增加 `vTaskDelay(pdMS_TO_TICKS(1))`，确保 ADB 与串口均能稳定、无损地完整 dump 日志。

3. **`src/shell/cmd/lingxin.c`**：
   - `lingxin_cmd_trace` 改为按 64 字节循环使用 `shell->write` 输出完整 trace 历史，解决 trace 截断问题。

---

## 6. 第二轮编译与烧录结果

1. **编译命令**：
   ```powershell
   powershell -ExecutionPolicy Bypass -File .\build.ps1 -S .\apps\arcs-mini -DBOARD=arcs_mini
   ```
   **结果**：构建成功，生成 `build/arcs-mini.bin` (2,689,516 字节)，无编译或链接错误。

2. **烧录方式**：
   - 串口烧录工具：`tools/cskburn/cskburn.exe`
   - 目标串口：`COM3`，波特率：`3000000`
   - 烧录命令：
     ```powershell
     tools\cskburn\cskburn.exe -C arcs -b 3000000 -s COM3 --verify-all 0x600000 build\arcs-mini.bin
     ```
   - 校验结果：
     `md5 (0x00600000-0x008909EC): 9396b10ab65e0566e5fdf91e985562c2`
     `Resetting... Finished`
   - 烧录状态：**成功完成**。

3. **设备启动提示**：
   由于通过串口烧录，设备烧录后串口线 RTS/DTR 保持在复位或烧录待机状态，**请手动按一下设备的启动/复位按键，或重新插拔 USB 供电以启动设备**。
