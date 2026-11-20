# Gadget 回复订阅适配

2026-11-03 增量：首台 LS26 的 P2 worker 已接入原 runtime，并新增独立 v2 持久回复 outbox；20:40–21:10限时试运行，已取得真实ASR、Impo关联回复、独立设备completed及用户听到对应澄清回复的分项证据，但指令识别准确性和跨设备权限仍未验收，见 [上行实施记录](LS26_UPLINK_IMPLEMENTATION.md)。下文普通 `TurnReducer` 示例和“尚未接线”段落保留为历史传输 API 说明，不是当前P2持久交付实现或最新接线状态。

`impo_devices/chat.py` 使用本工程固定官方 Linux SDK 的同一已认证 Noise 会话，补齐 `/chat/subscribe` 长响应。没有改 vendor；不另建第二个设备身份或执行器。实现已做实际 Noise XX、HTTP envelope、NDJSON 的假 VM 集成测试，本产品授权后已完成**真实平台协议验证（手工文本）**，不代表设备语音或播放通过。

## 接线边界

调用者先取得正式 final ASR/EOU，为这一轮冻结唯一 owner；仅当 owner 为 Impo 时提交最终文本。已有 LifeLike 连接可以继续承载设备通信，但不能同时为同一轮运行另一套回答/工具编排。当前缺正式 ASR 事件出口、owner 接口和精确播放通路，所以这份适配还没有挂入现有 LifeLike 语音链路。

调用者持有 `runtime.process_lock`，使用通过正式产品授权并注册成功的项目 `RestrictedSession`。`account_ref/node_id` 来自该部署的可信身份映射，`session_id` 使用固定的 SDK 合法侧会话 ID；不能从入站事件决定归属。每个 session 使用独立、持久且私有的 reducer 文件，重启原样复用。

```python
from impo_devices.chat import ChatChannel
from impo_devices.turns import TurnReducer

# registered_session 是同一进程中已经注册成功的 RestrictedSession。
turns = TurnReducer(
    account_ref=verified_account_ref,
    node_id=registered_session._device.node_id,
    session_id=stable_session_id,
    state_path=private_state_directory / "chat-turns.json",
)
channel = ChatChannel(registered_session, turns)
await channel.start(timeout=10)
try:
    await channel.submit(stable_request_id, final_asr_text, timeout=30)
    final_message = await channel.next_reply(timeout=30)
    # 交给同一播放协调器；收到文本不等于设备开始/完成播放。
    # 还可继续 next_reply，接收同一输入对应的多个不同最终消息 ID。
    # 业务明确关闭或取消时调用；不能凭首条最终消息或静默超时判整轮结束。
    channel.close_turn(stable_request_id)
finally:
    await channel.close()
```

示例是集成 API，不会自动驱动 ASR、TTS 或工具。回复含用户内容，不能直接写共享日志；状态文件保存必要的关联文本和去重 ID，使用已有 `save_private` 原子写入、0600 文件和0700目录。

## 已实现的限制和故障处理

- 先订阅成功，再发 `/chat/stream`；提交带绑定 node、显式 session、原始稳定 `x-request-id`。ACK 是 accepted，始终保留 `reply_completed=false`。
- 网络派发前持久化 intent。同 ID 即使在超时、断连、任务取消或进程重启后，也不能再次提交。返回 `SubmissionUnknown` 时不能换 ID 自动重试，不能转交另一 Agent 重做。
- 按 ACK parent 和最终 message ID 采纳。pre-ACK 回复仅缓冲；跨轮、无 parent、重复 ID 和仅有 delta 的文本不交给播放；相同文本的不同最终 ID 可分别产生记录。
- 逐行解析跨 Noise frame 的 UTF-8 NDJSON；单行512 KiB、ACK64 KiB、最终回复队列64条，等待大于0且不超过120秒。非法数据、流 reset、超限和断连都停止消费，不自动重连重发。
- `next_reply` 超时只表示本地等待结束，不是服务器轮次完成。没有经过核实的服务端整轮完成/Agent 取消端点。
- `cancel` 持久取消墓碑、清空该轮待交付文本，隔离迟到回复。退订 reset 只关闭本地订阅，不证明已经启动的远程工具被取消。
- reducer 的 emission 去重不保证设备 exactly-once 播放。后续播放协调器仍需使用同一 message ID、取消 fence 和真实播放回执；本文没有把它们实现或验收为已完成。

复现协议测试：`.venv-impo/bin/python -m unittest tests.test_chat tests.test_turns -q`。依据和固定官方源码链接见 [协议审计](IMPO_PROTOCOL_AUDIT.md#device-chat-submission-and-reply-subscription)。

## 2026-11-02 真实平台文本验证

固定SDK保持原样，本产品配对后，用同一 node/pairing 和同一 Noise 会话先成功订阅，再发送一条明确标为手工输入、禁止工具/播放的验收文本。request `23ef8edf-dd20-4529-a0bc-2651ba7b5c3e`，session `de27d1ee-808e-49f7-b0b0-9f29a5241c08`，ACK parent `73e11ef0-5d91-4836-8cbf-03629225aaff`，最终 message `7ee6e81a-c7b5-4245-ace2-d9156a683906`，正文 `IMPO_LS26_TEXT_OK`。经过现有 ChatChannel/TurnReducer 采纳并私存 `.impo-devices/evidence/chat-online-probe-20261102.json`。

最初探针在旧进程尚未释放锁时被阻止，未连接/未提交；保留原UUID，确认锁释放且无 turn intent 后才继续同一请求。成功后恢复普通受限适配器。没有增加音量写入，未接收设备ASR、未合成或播放音频，不能标为设备语音往返。

桌面Impo会把上述Gadget手工文本显示为“ Said to / Spoken aloud ”。本次传输明确为text，适配器没有ASR/TTS/播放接口或音频下发；这个UI标签不是设备语音或实际播放回执。
