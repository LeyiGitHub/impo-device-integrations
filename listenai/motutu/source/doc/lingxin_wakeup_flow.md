# Lingxin 唤醒后对话调用链与当前卡点

## 1. 目标

本文档说明两件事：

1. 唤醒词命中后，代码到底经过了哪些文件、哪些接口。
2. 当前调试时，整条链路最可能卡在哪一步，以及已经补了哪些关键日志。


## 2. 正常调用链

### 2.1 唤醒算法命中，发布业务消息

文件：

- `src/server/lschat_server/wakeup/app_wakeup.c`

关键接口：

- `wakeup_event_handler()`

正常路径：

1. 唤醒算法结果回调进入 `wakeup_event_handler()`
2. `app_algo_command_extract()` 解析出关键词
3. 如果是唤醒词，发布：
   - `voice_msg_pub(VOICE_MSG_WAKEUP_KEYWORD, keyword, ...)`

本次新增日志：

- `publish VOICE_MSG_WAKEUP_KEYWORD keyword=%s`


### 2.2 业务层接住唤醒词，准备启动 Lingxin 对话

文件：

- `src/category/comm/msgs/voice_wakeup_msg.c`

关键接口：

- `voice_wakeup_keyword()`
- `start_lingxin_chat_async()`
- `lingxin_start_thread()`
- `start_lingxin_chat()`

正常路径：

1. `voice_wakeup_keyword()` 收到 `VOICE_MSG_WAKEUP_KEYWORD`
2. 检查：
   - `voice_work_mode`
   - `app_voice_interaction_blocked()`
   - `voice_wakeup_should_open_info()`
3. 如果允许进入对话：
   - `service_image_waiting_cancel()`
   - `interrupt_photo_flow("voice wakeup")`
   - `start_lingxin_chat_async("keyword")`
4. `start_lingxin_chat_async()` 创建线程 `lingxin.start`
5. 线程入口 `lingxin_start_thread()` 延时 1 秒后调用 `start_lingxin_chat()`
6. `start_lingxin_chat()` 最终调用：
   - `lingxin_server_chat_start()`

本次新增日志：

- `[Lingxin] keyword wakeup accepted, start async chat`
- `[Lingxin] schedule async start thread, reason=%s`
- `[Lingxin] async start thread created, reason=%s`
- `[Lingxin] async start thread enter`
- `[Lingxin] async start thread call start_lingxin_chat`
- `[Lingxin] start chat precheck ok: bearer=%d connected=%d can_wakeup=%d voice_mode=0x%02x`
- `[Lingxin] async start thread exit`


### 2.3 进入 Lingxin server 层，准备启动新一轮 chat

文件：

- `src/server/lingxin_server/lingxin_server.c`

关键接口：

- `lingxin_server_chat_start()`
- `lingxin_server_init()`

正常路径：

1. `lingxin_server_chat_start()` 先确保 `lingxin_server_init()` 完成
2. 获取默认启动参数：
   - `get_start_new_chat_default_props()`
3. 设置：
   - `disable_welcome_audio = true`
   - `single_round = false`
4. 调用：
   - `start_new_chat(&props)`

本次新增日志：

- `[Lingxin] chat start snapshot: inited=%d chat_running=%d sdk_handler=%d ai_responding=%d sm_state=%d`
- trace:
  - `chat:sm_state=<n>`


### 2.4 进入 SDK chat API，向状态机发唤醒事件

文件：

- `third_party/AI2T_LingXinEngine/src/voice_chat/chat_api.c`

关键接口：

- `start_new_chat()`
- `inner_start_new_chat()`
- `state_machine_run_event(State_Event_Wakeup_Detected)`

正常路径：

1. `inner_start_new_chat()` 更新当前会话上下文：
   - `task_id`
   - `single_round`
   - `disable_welcome_audio`
   - `global_task`
2. 然后真正把唤醒事件送给状态机：
   - `state_machine_run_event(State_Event_Wakeup_Detected)`

本次新增日志：

- `chat_api_start_new_chat_snapshot`
- `chat:api_start_new_chat_enter`
- `chat_api_start_new_chat_after_event`


### 2.5 状态机决定是“新开一轮”还是“打断旧会话”

文件：

- `third_party/AI2T_LingXinEngine/src/voice_chat/chat_state_machine.c`

关键接口：

- `state_machine_run_event_with_payload()`
- `turn_to()`

关键分叉：

#### 分叉 A：当前是 `State_Idle`

正常会走：

1. `lingxin_websocket_control_create()`
2. `start_new_chat_runtime_context()`
3. 如果关闭欢迎音：
   - `turn_to(State_Upload_Init, State_Event_Wakeup_Detected)`
4. 否则：
   - `turn_to(State_Welcome, State_Event_Wakeup_Detected)`

#### 分叉 B：当前不是 `State_Idle`

会被当成“打断旧会话”处理：

1. `end_current_chat_runtime_context()`
2. `start_new_chat_runtime_context()`
3. `turn_to(State_Terminate, State_Event_Wakeup_Detected)`

这一步非常关键。

如果设备没有回到 `Idle`，而是还残留在：

- `State_Upload_Transfer`
- `State_Terminate`
- `State_NoVoice_*`

那么新一轮唤醒就不会走“干净新开一轮”，而是直接进入“打断旧会话”分支。

本次新增日志：

- `wakeup_detected snapshot state=...`
- trace:
  - `sm:wakeup_detected`
  - `sm:wakeup_idle_branch`
  - `sm:wakeup_interrupt_branch`
  - `sm:wakeup_rejected_state`
  - `sm:wakeup_rejected_single_round`
  - `sm:wakeup_rejected_not_inited`


### 2.6 上传模块初始化，准备让录音真正发给云端

文件：

- `third_party/AI2T_LingXinEngine/src/voice_chat/state_upload_module_manager/chat_upload_manager.c`

关键接口：

- `record_init()`
- `on_record_init()`
- `send_start()`
- `voice_chat_continue()`

正常路径：

1. 状态机进入 `State_Upload_Init`
2. 通过 `upload_manager_init()` 选择上传模块
3. `chat_upload_manager.record_init()` 调用：
   - `module_record_start(on_record_init)`
4. `on_record_init()` 成功后，状态机收到：
   - `State_Event_Upload_InitEnd`
5. 状态机进入 `State_Upload_Transfer`
6. `upload_manager_start()` 最终调用 `send_start()`
7. `send_start()` 调：
   - `voice_chat_continue()`
8. `voice_chat_continue()` 组装参数后调：
   - `voice_chat_start_new(&voice_chat_continue_params)`

本次新增日志：

- trace:
  - `chat:record_init_ok`
  - `chat:record_init_fail`
  - `chat:record_stop_ok`
  - `chat:record_stop_fail`
  - `chat:record_terminate_ok`
  - `chat:record_terminate_fail`
  - `chat:upload_ai_ready`


### 2.7 protocol_manager 决定是新建 websocket 还是复用旧 handler

文件：

- `third_party/AI2T_LingXinEngine/src/voice_chat/protocol_manager.c`

关键接口：

- `voice_chat_start_new()`
- `voiceChatCreate()`
- `sendStartTask()`
- `voiceChatSendAudio()`

正常路径：

#### 第一次会话

1. `voice_chat_start_new()`
2. `globalHandler == NULL`
3. 走 `voiceChatCreate()`
4. 创建：
   - `VoiceChatHandler`
   - `WebsocketConfig`
   - `hook_websocket_init()`
   - `hook_websocket_start()`

#### 建联成功后

5. `onWebSocketEvent(ON_WEBSOCKET_CONNECTION_SUCCESS)`
6. 调 `sendStartTask()`
7. 服务端返回 `task_started`
8. `dealEventFromServer()` 发布：
   - `CHAT_EVENT_ON_AI_READY`

#### 真正打开上传门

9. `chat_upload_manager.onChatEvent(CHAT_EVENT_ON_AI_READY)`
10. 调 `module_record_start_send(sent_start_callback)`
11. `sent_start_callback()` 内部调用：
    - `voiceChatSendAudio(buf, len)`

这一步开始，录音才算真正从本地发到了 websocket。

本次新增日志：

- `chat_manager_start_new_snapshot`
- trace:
  - `chat:start_new_create_handler`
  - `chat:start_new_reuse_handler`
  - `chat:start_new_blocked_ai_responding`
- `chat_manager_ws_connected`
- `chat_manager_start_task_send`
- `chat_manager_send_audio_ok`
- `chat_manager_recv_audio_frame`


## 3. 当前最可能的错误点

结合已有日志和这次代码梳理，当前最像卡在这里：

### 3.1 不是唤醒词没发出来

前半段链路是明确存在的：

- 唤醒算法会发布 `VOICE_MSG_WAKEUP_KEYWORD`
- `voice_wakeup_keyword()` 会进
- `start_lingxin_chat_async()` 会创建线程
- `lingxin_server_chat_start()` 会被调用

### 3.2 最可疑的是状态机没有从 `Idle` 干净开始

最新实际证据（来自 `tmp/` 里的原始日志 grep，而不是只看 `lingxin trace` 的单行回显）表明：

1. `chat:disable_welcome_audio`
2. `chat:app_single_round`
3. `chat:start_new_chat_call`
4. `chat:before_state_machine_event`
5. `life:event=4`
6. `life:phase=5`

这些点已经出现过。

这说明当前停点比之前更靠后：

- 不是卡在 `lingxin_server_init()`
- 不是卡在 `start_new_chat()` 入口
- 而是已经进入了 `state_machine_run_event(State_Event_Wakeup_Detected)` 前后

但又还没有稳定看到：

- `sm:wakeup_detected`
- `sm:wakeup_idle_branch`
- `sm:wakeup_interrupt_branch`
- `chat:after_state_machine_event`

所以当前最可疑的位置是：

**`state_machine_run_event(State_Event_Wakeup_Detected)` 内部，特别是 wakeup case 最前面的日志/分支判断附近。**

换句话说，当前并不能再简单下结论说“一定是旧会话残留导致直接进了 `State_Terminate`”；更准确的说法是：

**现象上已经看到了 `life:phase=5`（打断中），但还需要更靠前的 state machine trace 来证明它到底是正常走进了打断分支，还是在 wakeup case 前半段就被别的逻辑/异常截断了。**

另外，`build-v2_1-smdiag` 重新编译并刷机后，设备稳定上线后再次执行 `interact start`，`lingxin trace` 的开头已经出现：

- `chat:sm_state=3`

按 `ChatState` 枚举，`3` 对应 `State_Upload_Transfer`。这说明至少在这一次复现里：

- 新一轮唤醒启动时，状态机并不在 `Idle`
- 而是带着旧的上传态残留重新进入了 chat start

这条证据进一步加强了“旧会话没有完全收口，导致新唤醒被当成打断旧会话处理”的判断。


## 4. 这次新增日志后，应该重点看什么

下一次抓日志时，按下面顺序看：

### 4.1 先看前半段有没有通

关键字：

- `publish VOICE_MSG_WAKEUP_KEYWORD`
- `voice_wakeup_keyword`
- `[Lingxin] keyword wakeup accepted, start async chat`
- `[Lingxin] async start thread enter`
- `[Lingxin] async start thread call start_lingxin_chat`
- `[Lingxin] chat start requested`

如果这里都没有，问题在业务前半段。


### 4.2 再看状态机到底走了哪条分支

关键字：

- `wakeup_detected snapshot state=...`
- `sm:wakeup_idle_branch`
- `sm:wakeup_interrupt_branch`

判断：

- 如果是 `sm:wakeup_idle_branch`，说明本轮是干净起新会话。
- 如果是 `sm:wakeup_interrupt_branch`，说明它还在拿新唤醒打断旧会话。


### 4.3 再看 websocket 和 start_task 有没有真正发生

关键字：

- `chat:start_new_create_handler`
- `chat_manager_ws_connected`
- `chat_manager_start_task_send`
- `chat_manager_recv_event event: task_started`
- `chat:upload_ai_ready`
- `chat_manager_send_audio_ok`

判断：

- 如果 `chat_manager_ws_connected` 都没有，问题在 websocket 创建/状态机更前面。
- 如果 `ws connected` 有但 `task_started` 没有，问题在 start_task 或服务端握手。
- 如果 `task_started` 有但 `chat_manager_send_audio_ok` 没有，问题在 `AI_READY -> module_record_start_send()`。


### 4.4 最后看 mp3 / TTS

关键字：

- `chat_manager_recv_audio_frame`
- `response_data`
- `text_output`

只有上面的上传路径走通后，才有意义看这部分。


## 5. 当前一句话结论

目前已经能确认：

- 唤醒词到 `start_new_chat()` 之前的主链是通的；
- `start_new_chat()` 也已经真正调用到了；
- 当前真实卡点已经收缩到 `state_machine_run_event(State_Event_Wakeup_Detected)` 前后；
- 还没有拿到“进入 `sm:wakeup_idle_branch` / `sm:wakeup_interrupt_branch` / websocket 建联”的硬证据。

因此当前最准确的一句话结论是：

**问题已经缩到 Lingxin chat 状态机的唤醒事件处理层，下一步需要靠更靠前的 state machine trace 确认它是直接走进 `State_Terminate`，还是在 wakeup case 最前面就异常中断。**
