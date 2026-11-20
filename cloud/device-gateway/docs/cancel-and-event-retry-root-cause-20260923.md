# 重复取消与唤醒事件重试根因

2026-09-23。本轮只读取本地日志、运行进程配置和源码，未修改运行逻辑、设备配置或服务开关。

## 1. 三次重复取消

| 首次静默取消 | 下一轮再次取消 | 同一个旧 Run |
| --- | --- | --- |
| 13:45:09.933252 | 13:45:33.450078 | run_8671d6f25abd89035b27f78edaf7579e |
| 13:45:51.956715 | 13:46:02.612734 | run_b97ed93ee282ec7e95704f6378f17365 |
| 13:46:54.142558 | 13:47:01.516133 | run_caf2e01d59cb9a68e4d42f576bae451c |

第一次由 `finishPhase6Silent` 发起，理由为 `response_decision_silent`。Runtime `CancelRun` 提交 CANCELLED 并将 generation 从 1 推进到 2；真实 Runtime 日志中这三个 Run 的 `run.terminal` 均为 generation=2。

Gateway 的 `finishPhase6Turn` 将本地状态设为 `phase6TurnCompleted=true`，但保留 agentRunID 和 RuntimeAccepted 时的 generation=1。取消 RPC 返回的是 Ack（Version 为 StateVersion，不是新的 generation），当前适配器没有保存“该 Run 已确认取消”的事实。

上一轮修复为覆盖“Runtime 结束但设备还在播放”，把 `supersedePhase6ForNewInput` 扩大为 `inFlight || (completed && runID 非空)`。这个条件没有区分已经静默取消、没有音频的 Run。于是下一轮接管经 `detachPhase6Execution` 再发一遍取消，仍带 expected_generation=1。

Runtime 的 CancelRun 先校验 expected_generation，再检查 run.Terminal()；当前已是 generation=2，所以返回 generation mismatch，而不是幂等成功。三次失败均针对旧 Run，本批次没有证据显示它们取消了新 Run。

责任边界：扩大已完成任务接管条件是本轮停播修复加入的，遗漏了静默终态，是该补丁暴露/引入的重复取消路径；不是 FastDecide 重复判定造成的。

建议：保持播放残留清理和新输入立即接管，但把远端执行取消与本地播放清理分开。记录绑定 Run/代次的“已确认取消/终止”状态，静默取消成功后不再发送同一远端取消；Runtime 已完成但还有声音时，仅清理旧播放。保留 generation 校验，不通过无条件吞掉 mismatch 或去掉代次来规避。

代码证据：
- Gateway `internal/httpapi/phase6_response_decision.go:351`，静默取消入口。
- Gateway `internal/httpapi/phase6_gateway.go:183`，完成后仍保留旧身份；`:439`，捕获旧取消代次。
- Gateway `internal/httpapi/phase6_semantic_recall.go:157`，扩大接管条件；`:167`，发起远端取消。
- Runtime `agent-runtime-service/internal/application/service.go:2328`，先校验代次再检查终态；`internal/storage/mysql.go:1317`，取消推进代次。
- Runtime 日志 `.local-run/v2/runtime.log:157668`、`:157767`、`:157942`，三个 generation=2 的终态。

## 2. 177 次失败投递

事件 ID：`dev_13d9f8c11c2d40c0b6eab9b55bf5240e`，类型 `device.wake`。

- 第一次拒绝：13:44:18.349517。
- 最后一次拒绝：13:44:48.237164。
- 共 177 条失败调用日志，包含首次失败；时间跨度 29.887647 秒。
- 相邻拒绝平均间隔 169.8 ms，中位数 146.7 ms，最短 117.2 ms。

### 第一次为什么失败

核对运行进程 PID 73476（Runtime）：未设置 `AGENT_RUNTIME_APPLICATION_EVENTS_ENABLED`，启动环境文件也未设置。配置默认值为 false。Gateway PID 39950 的实际 TCP 连接指向该 Runtime 的 127.0.0.1:19083，排除了误查另一个未被使用的实例。运行二进制标记的基础版本 b5727d7 中，该默认值同样为 false。

`SubmitDeviceApplicationEvent` 在功能未启用时直接返回 `ErrDependencyDisabled`。gRPC `mapError` 把 `ErrDependencyDisabled` 与 `ErrDependencyUnavailable` 一并映射为 codes.Unavailable。

因此本地条件对应的是功能关闭，而非本轮对话的 Runtime 整体不可用。普通对话和 device_state 上报仍可成功：它们没有走这条应用事件开关检查。Gateway 当前日志只保留 code，丢掉了具体错误描述，增加了把配置问题误判成网络问题的风险。

### 为什么不断重试，为什么是 177

Gateway `runDeviceObservationWorker` 把 Unavailable/DeadlineExceeded/ResourceExhausted 统一返回为 retryable=true。它自己没有对同一 frame 做重试循环；重复投递来自设备端。

Reachy 当前顶层源码 `reachy_gateway/device_events.py:80`：

1. 每个事件创建时有效期固定为 30 秒。
2. 每次发送后最多等 5 秒 ACK。
3. 收到明确的失败 ACK 且 retryable=true 时，固定 sleep(0.1)，然后立即重发同一 event_id、sequence 和 body。
4. 没有按失败次数逐步增加等待，没有最大尝试次数；直到成功、不可重试、连接替换或 30 秒到期退出。

本次服务很快返回“可重试失败”，所以没有每轮等满 5 秒，而是 100 ms 加 RPC/网络耗时一轮，最终在约 30 秒内出现 177 次失败。177 是这次延迟和有效期共同产生的数量，不是配置中的重试上限。

Git 定位：设备循环来自 2026-09-17 的 `1ff0c36`（上报设备事件并恢复唤醒动作与本地网关兼容），本次没有修改该代码。

建议：
- 能力配置与握手一致：需要应用事件时补齐该功能的真实依赖并启用；未启用时明确告知不支持该类事件。不要仅为消除日志盲目打开开关。
- 功能关闭使用明确的不可重试错误，区别于临时依赖故障；Gateway 返回稳定 reason_code 和 retryable=false，并记录失败阶段及原始错误。
- 设备对真实瞬时故障使用有上限的指数退避、随机抖动、最大尝试次数，同时保留 30 秒总有效期和原事件身份。

代码证据：
- Runtime `internal/platform/config.go:284`，默认关闭。
- Runtime `internal/application/application_event.go:52`，未启用直接拒绝。
- Runtime `internal/transport/grpc/server.go:994`，disabled 与 unavailable 共用错误码。
- Gateway `internal/httpapi/device_observation.go:154`，Unavailable 被标记为可重试。
- Reachy `reachy_gateway/device_events.py:56`、`:80`，30 秒有效期与固定 100 ms 重试。

## 3. 与休眠重复终态的区别

“你休息吧”已得到 `self.reachy.rest` 成功 ACK 和首段语音 completed。CONVERSATION_ENDED 随后统一取消会话，仍在处理的后续 TTS 收到 context canceled，结果路径再写终态时与已有终态冲突。这与上面的同一个旧 Run 再发取消 RPC 不是同一种重复，应分别处理正常取消的状态归类和终态幂等。
