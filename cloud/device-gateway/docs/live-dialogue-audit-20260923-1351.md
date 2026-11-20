# 2026-09-23 多轮实机日志复核

复核范围：13:44:18～13:50:56 的本地 Gateway、Easy-Turn 和 Runtime 日志。Gateway PID 39950，已加载 11:58 的修复。

结论：本批次的主动打断、旧音频取消、新回复播放链路已有设备回执验证；整条链路仍存在追问判定、choice 状态和收尾错误，不能判定全部正常。此轮仅分析日志、读取代码和记录证据，没有修改运行逻辑或重启服务。

## 打断与新回复

| 场景 | Gateway 发出停止 | 设备旧流 cancelled 回执 | 回执间隔 | 新回复 |
| --- | --- | --- | --- | --- |
| 问菩萨是干嘛的 | 13:46:34.669619 | 13:46:34.727447 | 57.8 ms | 13:46:38.717365 设备 started |
| 问“这个封单的材质是什么呢？” | 13:46:53.184092 | 13:46:53.261567 | 77.5 ms | FastDecide 判 SILENT，未生成 TTS；点名重问后 13:47:09.442927 started |
| 问“有多俊俏的？” | 13:50:24.332876 | 13:50:24.446247 | 113.4 ms | 13:50:26.501446 设备 started |

以上间隔是服务器写出停止命令到收到设备取消回执，不是用户开始说话到声学停播的总时延。4 次 Easy-Turn true 均匹配原窗口所有者并发出 urgent stop；另一次 13:45:51 的 true 发生在旧回复最后一段 13:45:49.773069 completed 之后，不能把它算作第 4 次实播中断成功。

未见新 Run 被 `phase6 playback rejected: interrupted_run` 拒绝，未见 urgent stop 写失败。6 条 `interrupted_run_delivery_dropped` 均属于已打断的旧 Run（播放代次 9、11、18），是旧流及余下故事段落被拦截，不是新答案丢失。检测上下文的 16 次 reset 均收到确认。

## 判定和收尾缺口

1. **有效追问漏答**：13:46:53.822 受理“这个封单的材质是什么呢？”，请求 choice=SPEAK，FastDecide 的 `model_score` 返回 SILENT（约 145 ms），随后 TTS=0。上下文前一段正在解释定风丹；这更符合承接上一段的追问。13:47:07 点名悟空重问被 KWS 放行并成功播放。因此未回答发生在响应判定层，不能归因于本次停播或播放队列。该完整问题不应加入语气词白名单；应作为上下文追问分类回归案例。没有复核原始音频，不能从日志确定用户原话的转写准确性。
2. **choice 未记录 KWS/唤醒直通结果**：`phase6_response_decision.go:245` 仅在 FAST_DECIDE_OK 分支更新 lastFastDecideChoice。13:44:23 自我介绍由 DEVICE_WAKE_COMMAND 放行为 SPEAK，13:44:52 的“嗯”请求没有 choice，走 model_score；13:45:33、13:46:05、13:48:38 等 KWS 放行 SPEAK 后，下一次普通请求仍带较早的 SILENT。需要保存当前轮最终有效判定，覆盖唤醒直通分支并保留轮次/上下文保护；语气词继承仍由 FastDecide 实施。
3. **Easy-Turn 仍有一次真实推理超时**：13:44:51.526 `inference_deadline`，约 2002.8 ms；之后恢复，后续 4 次 true 正常发出。本批次不是持续卡死，但不能认定 CPU 推理时延问题已消除。
4. **已静默旧 Run 的重复取消**：3 次 `generation mismatch`，分别对应已被 response_decision_silent 取消的 Run（13:45:09、13:45:51、13:46:54）。下个输入又取消这些旧 Run，使用的 Runtime 代次不再匹配。本批次新问题仍正常继续，应修复重复取消/代次状态处理，不能把这些警告视为新问题失败。
5. **休眠成功，终态处理报错**：13:50:54.367 `self.reachy.rest` 收到 COMPLETED；13:50:55.439 第一段确认语音 completed，随后 CONVERSATION_ENDED 停收音并结束会话。但仍在处理的后续 TTS 被取消，最终报 `phase6 terminal already recorded`。实际休眠动作成功，Gateway 的幂等收尾和正常取消状态归类仍有问题。
6. **唤醒事件上报重试**：13:44:18～13:44:48，单个 device.wake event 被 Runtime 以 Unavailable 拒绝 177 次；不是 177 个不同唤醒。语音受理依靠独立的本地唤醒准入仍成功。这条应用事件上报链路的拒绝原因和退避策略尚需单独确认。

“你还接着讲笑话吧”之后补充“讲故事”于 13:50:05.101 触发 semantic_recall，旧请求取消，合并后的请求于 13:50:05.709 受理，13:50:07.409 发出第一帧新回复。这里的 context canceled 属于预期替换，未见旧笑话回复排队播放。

## 本批次输入

共 16 次受理（包含一次被补充替换的旧版本）：3 次 SILENT；13 次 SPEAK，其中一次被补充替换，其余 12 个 Run 均有新 PCM 和设备 started 回执。

| 受理时间 | 日志中的输入 | 携带 choice | 最终判定/来源 | Gateway 结果 |
| --- | --- | --- | --- | --- |
| 13:44:23.954 | 你做个自我介绍。 | — | SPEAK / DEVICE_WAKE_COMMAND | 完成；TTS 3 段 |
| 13:44:52.339 | 嗯。 | 未传 | SPEAK / model_score | 完成；TTS 3 段 |
| 13:45:09.564 | 之。 | SPEAK | SILENT / model_score | 完成；TTS 0 段 |
| 13:45:33.599 | 悟空，你会讲故事吗？ | — | SPEAK / KWS_WAKE | 完成；TTS 3 段 |
| 13:45:51.815 | 杨静，你吐槽的是吧？ | SILENT | SILENT / rule_gate | 完成；TTS 0 段 |
| 13:46:05.219 | 悟空你就再说。 | — | SPEAK / KWS_WAKE | 完成；TTS 4 段 |
| 13:46:36.721 | 您急不可耐你菩萨是干嘛的？ | SILENT | SPEAK / model_score | 完成；TTS 3 段 |
| 13:46:53.822 | 这个封单的材质是什么呢？ | SPEAK | SILENT / model_score | 完成；TTS 0 段 |
| 13:47:07.008 | 悟空你说一下刚才你说的那个定风单是什么材质啊？ | — | SPEAK / KWS_WAKE | 完成；TTS 3 段 |
| 13:47:57.716 | 悟空，你能看见我吗？ | — | SPEAK / KWS_WAKE | 完成；TTS 2 段 |
| 13:48:38.656 | 悟空，你帮我查一下，未来几天河南的天气，河南周口的天气。 | — | SPEAK / KWS_WAKE | 完成；TTS 3 段 |
| 13:49:18.214 | 你就查河南周口，你搜不到吗？还有重名吗？ | SILENT | SPEAK / model_score | 完成；TTS 5 段 |
| 13:50:04.798 | 你还接着讲笑话吧。 | SPEAK | SPEAK / model_score | 取消（后续补充替换） |
| 13:50:05.709 | 你还接着讲笑话吧讲故事。 | SPEAK | SPEAK / model_score | 完成；TTS 6 段 |
| 13:50:24.448 | 有多俊俏的？ | SPEAK | SPEAK / model_score | 完成；TTS 3 段 |
| 13:50:51.025 | 你休息吧。 | SPEAK | SPEAK / model_score | 重复终态错误（休眠已执行） |

## 证据位置

- Gateway：`logs/device-gateway.jsonl`。打断及取消回执在 188433～188456、189610～189685、201869～201965；材质问题判定在 189685～189721；choice 首次遗漏在 182454；休眠及收尾在 203792～203825。
- Easy-Turn：`/Users/xumoli/AndroidStudioProjects/easy-turn/.local-run/easy-turn-v2.err.log`，超时在 26829，后续 4 次打断结果在 26848、26890、26906、27010。
- Runtime：`agent-split-temp/.local-run/v2/runtime.log`，最后休眠 Run 的动作执行及终态在 158626～158653。

建议优先补齐最终 choice 状态和这条有效追问的回归案例，再修已取消 Run 的重复取消、休眠终态幂等；Easy-Turn 超时和唤醒事件重试独立跟踪。不要通过恢复排队或将完整追问归入语气词白名单绕过问题。
