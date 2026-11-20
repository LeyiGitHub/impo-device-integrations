# 阿里灵芯（Lingxin）语音对话无回复问题 —— 调试记录

## 背景 / 症状

唤醒后可以录音（本地录音管线正常，麦克风阵列、tdoa 定向、录音帧写入队列都工作正常），
也有"网络连接成功"提示（说明设备联网本身没问题），但对话**从来没有任何云端回复**：
不播放 TTS、不出现 `text_output`、状态机也从未观察到进入正常的"上传完成 → 下载播放"流程。

用户要求：把连接阿里灵芯的整个流程调试一遍，可以参考 `D:\work\mhzw\arcs-mini\arcs` 的代码作为对照。

**当前状态：尚未修复。** 本文档记录已经确认的事实、排除的假设，以及下一步该做什么，供其他 AI /
后续排查者继续。

## 关键代码位置

- SDK（第三方，一般不要改，除非确认是 vendor bug）：
  `third_party/AI2T_LingXinEngine/`
  - `src/voice_chat/protocol_manager.c` —— websocket 事件分发 `onWebSocketEvent()`，
    服务端业务事件分发 `dealEventFromServer()`（`task_started` / `task_stage_end` /
    `task_terminated` / `task_ended` / `text_output` / `error` / `vad_end` / `vad_exit` /
    `system_event` / `response_data` / `request_ended`）。
  - `src/voice_chat/chat_state_machine.c` —— 核心状态机，`ChatState` 枚举与转移表见下。
  - `src/voice_chat/recorder_manager.c` —— 本地录音 → 发送队列 → 发送线程。关键函数
    `lingxin_process_record_data()` / `set_send_flag()` / `module_record_start_send()`。
  - `src/voice_chat/state_upload_module_manager/chat_upload_manager.c` —— 把
    `ChatEventType`（`CHAT_EVENT_ON_AI_READY` 等）跟"真正把录音发给云端"的调用
    `voiceChatSendAudio()` 串起来。
  - `inc/func/chat_api.h` —— `ChatLifeCycleEvent`（EXIT=0, SCHEDULE_EMIT=1, TEXT_OUT=2,
    PLAY_END=3, CHAT_PHASE_CHANGE=4, ERROR=5）和 `ChatPhaseCode`（STANDBY=0, STARTING=1,
    INPUTING=2, THINKING=3, OUTPUTING=4, INTERRUPTING=5, EXITING=6）。
  - `src/inc/lingxin_common.h` —— SDK 自带默认连接常量：`REQUEST_URL`
    (`eagent.edu-aliyun.com`)、`REQUEST_PORT 80`、`WEBSOCKET_CHAT_PATH
    "gw/ws/open/api/v1/agentChat"`。**注意：这些默认值在本项目里基本被下面的适配层覆盖了，
    不是实际生效的值。**

- 我们自己的适配层（可以改）：
  `src/server/lingxin_server/`
  - `adapter/lingxin_websocket_adapter.c` —— 把 SDK 的 `WebsocketClient`/`initWebsocket`/
    `startWebsocket`/`websocketSendText`/`websocketSendBinary`/`closeWebsocket` 桥接到
    平台自己的 `lisa_websocket`（`lisa_ws_init` / `lisa_ws_connect` / `lisa_ws_send_text`
    / `lisa_ws_send_binary` / `lisa_ws_cleanup`）。这里**强制** `port=443`、
    `scheme="wss"`、`path=LINGXIN_CHAT_WS_PATH="/gw/ws/open/api/v1/agentChat"`，host 用
    `lingxin_server_config_cloud_host()`（运行时配置，例如 `eagent.edu-aliyun.com`），
    只有该值为空时才会退回用 SDK 传进来的 `config->host`。也就是说 SDK 自带的 80 端口常量
    对实际连接不生效。
  - `adapter/lingxin_trace.c` —— 一个 1024 字节的环形/追加式 trace buffer，
    `lingxin_trace_set(step)` 会同时打 LOGI 日志并追加进 buffer，`lingxin trace` shell
    命令读取整条 buffer。**`lingxin trace` 命令输出经过 `shellPrint`，超过约 128 字节会被
    截断**（已知 bug，见下方"已知坑"），所以只看命令输出可能拿到被截断的假信息，最好直接
    grep LOGI 日志里的 `[Lingxin][trace]` 行，那是完整的。
  - `lingxin_server.c` —— `lingxin_server_ws_probe_start()`：一个独立的裸 websocket
    探测路径（`lingxin probe` 命令用的），自己手搓 `lisa_ws_request_t` 和签名/header，
    不走 SDK 的 `initWebsocket()`/`startWebsocket()`。**跟真正聊天用的连接路径不是同一套
    代码**，之前观察到 probe 路径会 `ws_connect_ok → disconnected`，但这不能直接证明聊天
    路径也是这样，需要分别验证。

- Shell 命令：`src/shell/cmd/lingxin.c`
  - `lingxin init` / `lingxin chat`（当前 shell 线程同步跑）/ `lingxin start`（起子线程跑）
    / `lingxin probe` / `lingxin stop` / `lingxin end` / `lingxin status` / `lingxin trace`。

## ChatState 状态机转移表（从 `chat_state_machine.c` 注释整理）

```
Idle              → Welcome, Upload_Init, NoVoice_Start
Welcome           → Upload_Init, Exit
Upload_Init       → Upload_Transfer, Terminate, Exit
Upload_Transfer   → Download_Init, Task_Complete, Terminate, Exit
Download_Init     → Download_Play, Terminate, Exit
Download_Play     → Task_Complete, Download_End, Terminate, Exit
Download_End      → Task_Complete, Exit
Task_Complete     → Idle, Upload_Init, Terminate, Exit
Terminate         → Upload_Init, Upload_Transfer, Terminate, Exit, NoVoice_Start
Exit              → Idle, Exit
NoVoice_Start     → Terminate, Exit, State_Download_Init
NoVoice_Terminate → NoVoice_Start, Exit, Terminate
```

`get_chat_phase_state()` 把 `State_Terminate` / `State_NoVoice_Terminate` 映射为
`CHAT_PHASE_INTERRUPTING`（对应观察到的 `phase=5`）。

## 录音发送的门控机制（确认过的关键链路）

1. `lingxin_process_record_data()`：不管什么状态，**始终**把录音数据塞进
   `send_cbuf`（环形缓冲区）。
2. 但是只有 `send_flag == 1` 时才会 `post` 唤醒发送线程的信号量：
   ```c
   if (send_flag) {
       lingxin_semaphore_set_value(send_r_sem, 0);
       lingxin_semaphore_post(send_r_sem);
   }
   ```
3. `send_flag` 由 `set_send_flag()` 计算：`send_flag = recorder_ready && server_ready`。
4. `server_ready` **只有**在 `module_record_start_send()` 里被置 1，而
   `module_record_start_send()` **只有**在 `chat_upload_manager.c` 的
   `onChatEvent()` 收到 `CHAT_EVENT_ON_AI_READY` 时才会被调用。
5. `CHAT_EVENT_ON_AI_READY` 是在 `protocol_manager.c` 的 `dealEventFromServer()` 里，
   收到服务端 `"task_started"` 事件时才会 `notify_all_listeners(CHAT_EVENT_ON_AI_READY, ...)`。
6. 真正把录音发出去的调用 `voiceChatSendAudio()`，只在
   `sent_start_callback`（`module_record_start_send()` 注册的回调）里被调用。

**结论**：如果 websocket 没连上，或者连上了但服务端没有回 `"task_started"`，那么
`CHAT_EVENT_ON_AI_READY` 永远不会触发 → `server_ready` 永远是 0 → `send_flag` 永远是 0 →
录音会被本地一直缓冲进 `send_cbuf`，但**从来不会真正发送到云端**。这跟症状完全吻合：
本地录音一直在跑（sent 计数器一直涨，drop=0），但云端从来没收到东西，所以永远没有回复。

## 已做的验证 / 现场抓包结果

### 抓包方法

用管道方式给 adb shell 喂命令，能绕开单次 shell 命令输出截断的问题：

```bash
( printf 'lingxin chat\n'; sleep 25 ) | tools/adb/adb.exe shell > tmp/out.txt 2>&1
```

命令跑得久的话丢到后台（`run_in_background`）避免工具超时。

### 抓包 1（约 15s）：`tmp/adb_pipe_session.txt`

窗口太短，只看到命令派发和一次 `chat lifecycle event=4` / `phase=5`（INTERRUPTING），
没抓到任何回复相关证据。

### 抓包 2（约 28s，跑了 2 分多钟录音）：`tmp/adb_pipe_session_v2.txt`

- 有一段旧的、之前遗留的 recorder 被销毁（`frames=23838, sent=19071, drop=0`，正常清理，
  没有二次销毁问题——之前那次 FreeRTOS Idle task crash 的 double-destroy bug**已经在更早
  的会话里修复并刷机验证过了**，不是当前问题）。
- 之后新建 recorder，进入 `State_Terminate`（打断态），然后连续 2 分钟以上本地录音
  `frames=N` / `record sender sent=M, drop=0` 不断增长，**零丢帧**。
- 期间 tdoa 检测到过明显的人声峰值（`level_peak` 明显升高，`active` 计数上升），说明确实
  录到了真实说话内容。
- **全程没有任何回复侧证据**：没有 `chat_manager_websocket_connect_success`，没有
  `text_output`，没有播放器事件，`phase` 也一直卡在 5（INTERRUPTING）没有变化。

### 抓包 3（本轮新增，最关键）：`tmp/adb_pipe_trace_check.txt`

跑了 `lingxin chat`，25 秒后接着跑 `lingxin trace`。直接 grep LOGI 日志里完整的
`[Lingxin][trace]` 行（不经过会截断的 shellPrint），得到完整 trace 序列：

```
cmd:chat_enter
cmd:chat_before_thread_create
cmd:chat_thread_enter
cmd:chat_thread_created
cmd:chat_thread_after_delay
cmd:chat_start_call
lingxin_diag_20260519_1358
chat:begin
init:begin
life:event=4
life:phase=5
```

**这就停在这了**，此后 25 秒内录音一直在跑（frames 一路涨到 2400+，sent 涨到 1900+，
drop=0），但 trace 里再没有新增任何标记。也就是说：

- 从未看到 `chat:get_start_props` / `chat:disable_welcome_audio` / `chat:app_single_round`
  之后的任何步骤。
- **从未看到任何 `ws:*` 标记**（`ws:connected` / `ws:connecting` / `ws:disconnected` /
  `ws:error`，这些是 `lingxin_websocket_adapter.c` 里 `lingxin_ws_on_event()` 打的）。
  说明这次会话**根本没有走到尝试建立 websocket 连接那一步**，更不是"连上又断开"，而是
  卡在了状态机层面——一开始就被打断进了 `State_Terminate`（因为设备里已经有一个残留的、
  没跑完的旧会话，处于 `State_Upload_Transfer`，新的唤醒事件把它打断了，而不是启动新会话）。

日志里能看到这行确认了这个转移：
```
[chat_state_machine] State_Upload_Transfer 录音传输态 to State_Terminate 打断状态,
event: State_Event_Wakeup_Detected 唤醒事件
```

### 当前最强假设（未最终确认，但证据链完整）

**设备上存在一个"残留会话没有被正确清理/复位"的问题**：上一次 `lingxin chat`
（或者正常唤醒触发的对话）结束后，状态机没有真正回到 `Idle`，而是停在
`Upload_Transfer` 或类似的中间态。下一次唤醒/`lingxin chat` 触发时，状态机把这次
新请求当成"打断旧会话"来处理（`State_Event_Wakeup_Detected` → `State_Terminate`），
而不是干净地从 `Idle` 开始走 `Upload_Init → Upload_Transfer → ... `。既然走的是打断分支，
真正建立新 websocket 连接、发起新一轮 `task_started` 握手的逻辑就被跳过了——
所以本地录音管线（跟状态机是解耦的，只要 recorder 初始化成功就会一直录）能正常工作，
但云端连接、`CHAT_EVENT_ON_AI_READY`、真正的音频发送全部没有发生。

这跟症状（"网络本身没问题、能录音、但永远没回复"）完全吻合，而且能解释为什么每次测试
现象都一样——因为每次测试前，设备上都已经有一个没清理干净的旧会话状态。

### 尝试复现/验证时的意外情况：设备从 ADB 掉线

为了验证"先 `lingxin stop` 清掉残留状态，再重新 `lingxin chat`"是否能让新会话干净地走
完整流程，执行了：

```bash
( printf 'lingxin stop\n'; sleep 2; printf 'lingxin status\n'; sleep 2;
  printf 'lingxin chat\n'; sleep 25; printf 'lingxin trace\n'; sleep 3 ) \
  | tools/adb/adb.exe shell > tmp/adb_pipe_clean_chat.txt 2>&1
```

结果：命令发出 `lingxin stop` 后设备就没有任何后续输出了，之后 `adb devices` 也再也看不到
设备（尝试了 kill-server/start-server、多次轮询等待，均未恢复）。

这跟之前调试文档 `debug-voice-no-reply-freeze.md` 里记录的 D/F 两条已确认问题相似
（并发 shell/抓日志会导致 `adb error: closed` 和设备重启；FreeRTOS Idle 任务链表损坏崩溃，
根因是 recorder 发送线程/信号量的二次销毁——**这条已经在更早的会话里修复并刷机验证过**）。
但这次是**单次**、**没有并发**的 `lingxin stop` 就直接把设备打挂，说明 `lingxin stop`
本身在"聊天正在进行中/处于打断态时"调用，可能还有一个**没有被之前那次修复覆盖到的
新的崩溃点**。这个板子用的 ADB 是设备自带的 USB ADB 栈（`tinyusb-appclass/adb` 或
`cherryusb-appclass/adb`，见 `arcs-sdk/components/*/adb/adb.c`），不是网络 adb，所以主机端
`adb kill-server`/`start-server` 完全无法让设备重新出现——只能等设备自己完成重启，或者需要
物理断电/重新插拔才能恢复。**当前设备处于掉线状态，人工介入后才能继续验证。**

## 已排除 / 已修复，不是当前问题的点

- FreeRTOS Idle 任务崩溃（recorder 发送线程/信号量 double-destroy）——已在更早会话修复
  并通过串口（`cskburn`）刷机验证，不是本次症状的原因。
- `TONE_ID_85`（`085_cloud_connecting_faild.mp3`）在正常云连接等待期间误播放——已诊断，
  但用户未批准/未实施修复，跟当前"无回复"问题是两个独立问题，暂不处理。
- 本地录音管线（麦克风 → tdoa → recorder → 发送队列 → `lingxin_process_record_data`）——
  经两次长时间抓包验证完全健康，零丢帧，不是瓶颈。
- 网络连通性本身——用户已确认收到"网络连接成功"提示，且本次抓包也没有看到任何网络层
  报错，问题不在网络本身，而在状态机/会话生命周期管理。

## 已知坑（排查时踩过，记录避免重复踩）

- `shellPrint()` 单次输出超过约 128 字节会截断，`lingxin trace` 命令的输出可能被截断成
  假信息。**永远优先 grep LOGI 日志里完整的 `[Lingxin][trace]` 行，不要只信命令输出。**
- 单发 adb shell 命令拿到的日志窗口太短，看不到几十秒之后才会发生的事情。用管道喂多条
  命令 + `sleep` 拉长窗口的方式（见上面"抓包方法"）更可靠。跑得久就丢后台执行。
- 设备用的是 USB ADB（板子自带 USB ADB 协议栈实现，见
  `arcs-sdk/components/{tinyusb,cherryusb}-appclass/adb/adb.c`），不是网络 adb。设备崩溃/
  重启导致的掉线，主机端重启 adb server **完全没用**，只能等设备自己好或者物理断电重插。
- 并发跑多个 shell/抓日志会话，或者在聊天/打断态下调用 `lingxin stop`，都有一定概率
  直接把设备打挂掉线——排查时尽量单会话操作，操作前后都要留够设备恢复的等待时间。

## 本轮 Codex 修复（2026-09-01）

针对“录音持续增长但没有云端回复、状态机残留”的问题，本轮完成以下修复并已编译、烧录到设备：

1. `lingxin_websocket_adapter.c`：握手前收到 `DISCONNECTED/ERROR` 时上报 `ON_WEBSOCKET_CONNECTION_FAIL`，不再静默丢失失败事件。
2. `protocol_manager.c`：增加 WebSocket 连接状态跟踪；异步启动前安装 `selfPointer`；连接失败时清空响应/发送标志；未完成握手的 handler 主动释放，避免后续会话复用悬空对象。
3. `chat_state_machine.c`：WebSocket 连接失败错误优先进入退出清理，避免被默认的 `is_normal_exit=true` 逻辑吞掉。
4. `protocol_manager.c`：连接失败回调运行在 `ws_send` 工作线程，因此不再在该回调中同步进入 `State_Exit`；改为创建一次性的 `lx_ws_fail` 线程处理状态机退出，避免 `lisa_ws_cleanup()` 删除/释放当前回调线程。

构建验证：`build-v2_1` 增量 Ninja 构建成功，SRAM 82.16%、PSRAM 66.70%。

设备验证：ADB recovery 枚举不稳定，最终使用 COM3 串口将 `build-v2_1/arcs-mini.bin` 写入 `0x600000`，`--verify-all` MD5 校验成功（加入官方 `ai_app_code` 字段后的最新镜像 MD5：`90da81ccb7ab74d374b9404324e82098`）。通过 COM3 控制 RTS 复位只看到 boot 分区自身的显示初始化，boot 未跳转到 CP app，ADB 也未重新枚举；这不是灵芯业务代码日志，尚无法取得新的 `ws/task_started/TTS` 证据，需要物理断电重插恢复正常上电流程后继续验证。

### 参考官方文档后的协议核对（2026-09-01）

已通过阿里灵芯帮助中心核对当前 APP Voice-To-Voice WebSocket 规范：

- 地址为 `wss://eagent.edu-aliyun.com/gw/ws/open/api/v1/agentChat`，与适配器当前强制的 host/path 一致。
- 握手 header 必须包含 `app_id`、`sn`、毫秒 `timestamp`、HMAC-SHA1 + Base64 的 `signature`；签名原文按字典序为 `app_id=<urlencode>&sn=<urlencode>&timestamp=<urlencode>`，当前 `generateSignature()` 采用该顺序。
- 首帧必须是 `start_task`，服务端回 `task_started` 后才允许发送二进制音频；当前 `sendStartTask()` 仅在 `ON_WEBSOCKET_CONNECTION_SUCCESS` 发送，符合规范。
- `task_id` 生产规则为 `SN^会话id^轮次id`，会话/轮次必须持久化递增。当前应用已把会话计数持久化到 KV（`lingxin.chat.session_id`），每个新主题生成 `SN^N^1`；连续多轮需复用同一 task_id。
- 最新文档的应用字段为 `payload.ai_app_code`；SDK 原先仍发送旧兼容字段 `agent_code`。为消除协议版本差异，本轮已改为发送 `ai_app_code`。
- 官方错误码 `40000402` 表示设备端指令状态机乱序（例如尚在 `INIT` 就发送 `terminate_task`），后续真机日志需重点检查是否存在旧会话残留导致的乱序。

## 尚未确认 / 下一步待办

## 本轮配网与 PC 侧 TTS 取证（2026-09-01）

- 发现当前板子的 Wi-Fi NVS 中 `wifi-info-count` / `wifi-kv-count` 均不存在，扫描结果虽能看到附近 AP，但没有保存凭据可自动连接。因此“网络未连接”首先是配网信息缺失，不是灵芯鉴权失败。
- 将电源键三击改为直接启动 SoftAP 网页配网门户。实机已验证：日志出现 `action=3`、`entering netcfg portal`、`web netcfg portal scheduled`，门户状态为 `active`，SSID 为设备 MAC 派生的 `ARCS-CC4212`，地址 `http://10.23.149.5`。
- 灵芯模式下忽略 `SHORT_UP` 按键事件，避免多击序列尚未判定时提前启动 PTT 云会话；单击和三击分别由应用层处理。
- 新增 `tools/capture_lingxin_tts.ps1`：通过 ADB 触发 `lingxin text <token>`，轮询临时 MP3、拉到 PC `tmp/lingxin_tts.mp3`，校验 `ID3`/MP3 帧头和 SHA-256，然后默认删除设备临时文件。设备侧的 `/NAND:/lingxin_tts.mp3` 只是 ADB 无法直接导出流数据时的短暂中转，不作为持久存储。
- 当前板子尚未配置真实 Wi-Fi，故本轮无法取得新的云端 TTS 文件；完成网页配网后运行：`powershell -ExecutionPolicy Bypass -File .\\tools\\capture_lingxin_tts.ps1 -Serial FFBBCCDDEE001122 -Text hello`。

1. **设备目前离线，需要人工检查/断电重插/等待自然恢复**，恢复后才能继续。
2. 确认"残留会话没清理"假设：设备重新可用后，先什么都不做，直接 `lingxin trace` 看看
   开机以来的历史 trace 里是不是本来就停在 `Upload_Transfer` 或类似非 Idle 状态；或者
   直接看 `lingxin status` 输出的当前状态。
3. 如果确认是残留会话问题，需要找到：
   - 上一次会话本该触发"回到 Idle"的收尾逻辑（`Task_Complete → Idle`，或者
     `Terminate`/`Exit` 收尾路径）在哪个条件下没有被触发/没有走完；
   - `lingxin stop` 触发崩溃的具体位置（栈回溯/日志），确认是不是同一处收尾逻辑里的
     另一个 bug（比如在打断态调用 stop 时，某个资源已经被部分释放或状态不一致，导致
     二次释放/空指针）。
4. 对照参考仓库 `D:\work\mhzw\arcs-mini\arcs` 里对应的会话生命周期管理/状态机收尾逻辑
   实现，看看那边是怎么处理"新唤醒打断旧会话"和"会话结束后确保回到 Idle"这两件事的，
   跟本仓库 `smart-car` 的实现对比出差异点。**这一步用户明确授权过，但至今没有真正执行
   对照，需要后续 AI 优先做。**
5. 确认根因后再修复，然后重新编译（`ninja -C build-v2_1`）、刷机（串口已拔线的情况下用
   ADB 恢复模式方式刷）、现场用 ADB 日志 + trace 验证语音真的能收到回复。

## 用户原始诉求（逐字）

> 还是不回应，但有网络连接成功提醒，你就把连接阿里灵芯的整个流程调试一遍啊，可以参考
> D:\work\mhzw\arcs-mini\arcs 的代码，请调试好啊！

> 还是没改好，把你进行的尝试写在doc/claude.md文件里面，我让其他ai看一下
