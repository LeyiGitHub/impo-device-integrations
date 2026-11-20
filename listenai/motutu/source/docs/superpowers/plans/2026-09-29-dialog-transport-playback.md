# 连续对话传输与播放修复 Implementation Plan

> **For agentic workers:** Use subagent-driven-development to implement and review each task.

**Goal:** 上传受阻有界恢复，长回答只在实际播放结束后续轮，旧回调和旧线程不能污染下一轮。

**Architecture:** 保留现有半双工协议和云端 VAD；上传采用可取消的有界背压等待。播放采用单份、有字节上限的待解码缓存，固定 generation/epoch，实际播放器完成事件决定续轮。

**Tech Stack:** C / FreeRTOS / LISA WebSocket + app_player / Python 驱动 RISC-V 模拟器测试。

**Spec:** 本次用户确认的优化方案；修改前已保存 Git `831c9a49`。现场依据见 `tmp/dialog-diagnosis-20260929.md` 与 `tmp/dialog-hang-20260929-120025.log`（仅状态日志）。

## Global Constraints

- 不录音、不保存 PCM/MP3、不恢复量产录音功能。
- 保持 task_id/epoch 隔离；不能丢掉半句话后继续提交。
- 默认仅编译 V2.1 软 AEC，交付 `build/arcs-mini.bin`；后续按用户明确要求烧录联调。
- 不改动作、资源、版本号，不处理无关工作区文件和历史包删除。
- 崩溃前日志未捕获，不能将重启后错误宣称为此次看门狗根因。

## Task 1: 上传背压与可观测性

Files: `arcs-sdk/components/lisa_websocket/lisa_websocket.c` 及头文件、`src/server/lingxin_server/adapter/lingxin_websocket_adapter.c`、`third_party/AI2T_LingXinEngine/src/voice_chat/protocol_manager.c`、`src/shell/cmd/lingxin.c`。

- [x] 故障注入测试：暂满后恢复、持续满超时、唤醒取消、断连；确认旧实现失败。
- [x] 区分暂满与硬错误，当前帧有界重试，不扩大队列、不静默丢帧。
- [x] `lingxin transport` 输出入队、实际发送进度、峰值和超时计数。
- [x] 检查音频结束 ACK 与已收到 TTS 的顺序，避免已成功进入下行仍等待上传 ACK。

## Task 2: 下行缓存、播放生命周期

Files: `src/server/lingxin_server/adapter/lingxin_audio_adapter.c`、SDK `components/app_player/app_player.c` / `app_player_internal.h`、回归测试。

- [x] 测试 PCM 短写/零写、取消、长回答超过 45 秒、旧回调、新轮清理失败。
- [x] 回调入队时保存 callback/user_data，云端回调固定绑定 generation。
- [x] PCM 短写保留尾部；每帧检查取消；writer 完成清理后才能标记退出。
- [x] 单份 MP3 队列按字节限制并回收已消费数据；取消整段重播降级。
- [x] 去掉按总时长强制 PlayEnd；无进展时终止本轮，不正常续轮。
- [x] 清理失败不释放或复用旧 worker 的内存。

## Task 3: VAD 提示与诊断

Files: `voice_player.c` 及头文件、shell、测试。

- [x] 增加请求、播放、跳过原因、取消/完成计数，默认无高频日志。
- [x] 保持仅当前有效云端 vad_end 触发一次提示音。

## Task 4: 验证和交付

- [x] 运行新增 runtime 回归测试与既有轮次、半双工、提示音、录音生命周期检查。
- [x] 独立审查取消/并发/缓存上限，修复后重跑相关测试。
- [x] 编译软 AEC、复制并校验 `build/arcs-mini.bin`，报告未实机验证的边界。
- [ ] 实机后续验收：10 轮、超过 1 分钟的回答、播放中打断、热点及宽带受阻恢复；需用户配合，尚不宣称通过。

## 实施记录

- 上行保留同一帧等待最长 1500 ms，每 20 ms 核对取消/epoch，队列容量未增加。
- 下行待解码音频总量上限 1536 KiB，消费即释放；不再额外保留完整 MP3，也不整段重播。PCM 短写续传，无进展终止当前轮。
- 播放看守按 PCM 写入推进刷新；正常续轮必须收到实际 COMPLETE。旧 worker 完全退出前不释放队列/预填；终止执行器在首次响应前预留，慢清理完成后补结束通知。
- response identity 与 playback generation 分离，支持同一回答中本地音乐/跳舞抑制后的 EOF 和完成事件。
- 新增 `lingxin transport`、`lingxin playback`、`lingxin cue`；修正运行计时器未开启时 `threads` 空输出。
- 2026-09-29：91 项相关回归通过。随后完成 SDK reset 并发修复，25 项定向复核通过；最后的播放归属测试 8 项通过。最终软 AEC 编译成功并校验复制至 build/arcs-mini.bin。实机验收尚未进行，没有烧录。

## 后续实机修复与验收（2026-09-29）

- 六轮普通对话由用户确认正常。长播复测暴露下载快于播放时队列积压，补1 MiB高水位有限节流；1536 KiB硬上限保留。实际播放超过100秒，队列有界且播放失败计数为零。
- SDK reset 区分已复位的 NONE 和尚不可复位的 READY，避免 NONE 被误判失败后反复创建清理任务；新任务须等待真实播放器收尾。
- 显式唤醒关闭旧连接并等待旧 EXIT 回调完成，再接续本次问题，避免长下行积压后等待 terminate ACK 超时。用户确认长故事打断后“十减三”正常回答。
- GET版本/设备码/电量使用专用文本查询入口，查询文本仅消费一次，随后切回连续语音。普通文本入口保持单轮。查询与显式唤醒均等待旧 EXIT 完成；自动连续轮不增加重连。用户确认查询后续聊已修复。
- 增加独立 `lingxin goodbye` 标量页，区分收到指令、退出投递、实际处理与会话EXIT；不记录语音或ASR/TTS内容。实机两次收到SAY_GOODBYE，投递/处理成功且无超时。
- 最终相关回归66项通过、2项因缺本机host编译器跳过；RISC-V模拟核心测试已运行。最终软AEC镜像3,085,784字节，SHA256 `7971CED9F11FE31E5EACB7A6C338EBDAAB43EED924F991744D5E233401C19FEB`，CP烧录MD5 `7307932c6f592d18c5191e3cdb6aa22b` 回读一致。
- 另一次版本播报中途出现驱动LINK_LOSS(203)，先于WebSocket失效；底层无线原因未定。用户要求暂停该项调查，不能声称网络稳定性全部通过，也未完成全部热点/宽带故障恢复验收。
