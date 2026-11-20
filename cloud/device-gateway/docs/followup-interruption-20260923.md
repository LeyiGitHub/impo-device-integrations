# 连续追问与迟到打断隔离

## 问题与目标

2026-09-23 11:21:40，本地 ASR 识别“什么石头啊。”，FastDecide 返回 `SPEAK`。新 Runtime 生成回复后，4 次语音投递均被 Gateway 以 `phase6 playback rejected: interrupted_run` 拒绝。

`92b1984` 将新输入从等待旧任务结束改为立即接管，但 Easy-Turn 仍将当前 `agentRunID` 当作播放打断目标。新任务已接管、旧播放窗口仍活跃时，稍晚到达的打断结果会误标新任务。对父提交 `89a0cc4` 和 `92b1984` 的隔离测试确认了这次输入时序的行为差异。

修复保留新追问立即接管：ASR/EOU 不等待旧 Runtime、取消请求、设备播放终态或 Easy-Turn 重置确认。

另一次 11:49 的故障表现为延迟停播：11:49:06.707 本地 CPU Easy-Turn 发起推理，11:49:08.708 超过 2 秒推理期限，随后 4 个任务因 `compute_slot_deadline` 超时，没有产生打断结果。11:49:09.364 Gateway 已受理“那个桃子是什么品种啊？”，但旧故事直到 11:49:15.398 才被 `STALE_PLAYBACK_GENERATION` 取消。旧故事的 Runtime 已于 11:48:50.671 完成，物理播放仍在继续。该次仍运行 9 月 22 日启动的旧 Gateway，尚未加载本文修复。

Easy-Turn 的本地日志证实推理及计算槽等待超时，不能据此确定底层 CPU 调度、换页或推理库中的具体原因。之后对正在运行的真实模型发送 `complete_real_1.wav` 和 `incomplete_real_1.wav`，均收到 `should_interrupt=true`，音频起始至信号分别为 1819.6 ms、857.4 ms；这是检测器验证，不是设备端停播验证。

## 行为变化

1. 新输入接管时，在同一状态锁内退休旧 Easy-Turn 窗口，并设置播放打断待确认状态，防止旧播放时长估计或设备反馈给新任务重新开启检测窗口。模型结束但设备仍在播放也走相同退休路径。
2. Easy-Turn 的结果需要同时匹配窗口 ID、Run ID、Run 代次、播放代次和收音轮次。校验和更新禁播标记在同一临界区完成，网络发送在锁外进行。
3. Easy-Turn 远端结果不携带本地 Run ID。接管时异步重置远端检测上下文；重置确认前只暂停该检测旁路发送新窗口 PCM，ASR、Runtime 和新回复播放不等待。
4. 新回复分配自己的设备播放代次并恢复打断检测；旧 Run 的禁播记录继续有效，迟到的旧 TTS/PCM 不能恢复播放。
5. Phase6 的 Easy-Turn 停止发送只使用带播放代次的 urgent stop，以及带流/交付 ID 的 PCM cancel。禁止退化为无任务归属的全局 MCP STOP、IAT 停止或合成静音，避免旧命令迟到时停止新回复。其他旧路径的兼容行为保持原状。设备若两种定向停止方式都不可用，会记录 `scoped_stop_unavailable`。
6. 已完成轮次的重复 ASR 在接管前去重，防止相同 endpoint 重放或清理错误的任务。
7. 接管已取消的旧执行时，若仍有物理播放或待投递音频，同一临界区立即推进播放代次并捕获旧流；锁外独立发送定向停止。它不等待 Runtime 取消 RPC、Easy-Turn 返回或新 TTS 产生。没有物理输出的语义修订只退休执行和检测窗口。

日志新增 `window_owner_matches`、`window_run_id`、`current_run_id`、`window_playback_generation`，便于核对打断归属。

## 验证

新增 `phase6_followup_interrupt_test.go`。其中最初的所有者错配用例以及“什么石头”连续追问用例在修改前失败、修改后通过。

| 场景 | 验证结果 |
| --- | --- |
| Run、Run 代次、播放代次、收音轮次变化后旧结果到达 | 不修改新任务禁播状态或播放代次。 |
| 连续两次追问，所有旧 Runtime 和远端取消均阻塞 | 每个新问题仍被立即受理，获得可播放输出；旧输出被拒绝。 |
| Runtime 已结束，但设备音频仍在播放 | 新问题仍安全接管。 |
| 接管与打断同时发生，100 次竞态交错 | 新任务始终可播放，旧任务无法恢复。 |
| 停止命令在新流建立后才发送 | WebSocket 收到原播放代次和原流 ID；新流未被清理。 |
| 定向停止能力不可用 | 不注入无代次静音。 |
| 旧远端结果在重置确认前到达 | 不被归属到新窗口；确认后新窗口恢复接收结果。 |
| Easy-Turn 无结果、远端取消阻塞、尚无新 TTS，分别覆盖 Runtime 未完成/已完成 | 接管立即发出旧播放的 urgent stop 和 PCM cancel；新回复使用更高播放代次。补充修复前两个分支均等待停止命令超时，补充修复后通过。 |

Gateway 全量竞态测试通过：

```sh
AGENT_CONTRACTS_ROOT=/Users/xumoli/AndroidStudioProjects/agent-split-temp/agent-contracts \
  GOWORK=off go test -race ./...
GOWORK=off go vet ./...
git diff --check
```

首次全量测试有两个契约测试因默认指向 `/Users/admin/...` 不存在而失败；通过测试已有的 `AGENT_CONTRACTS_ROOT` 配置指定本机契约目录后，所有包通过，没有修改契约检查。

辅助检查边界：`make scan` 因缺少 ast-grep 无法执行；`make codegraph-sync` 因缺少 CodeGraph 无法执行。根目录 `make diagnose CASE=REG-CANCEL-001 LAYERS=all` 已生成证据报告，真实端到端场景为 `UNEVALUABLE`，不能当作实机通过。

## 实机复测

2026-09-23 11:58:29 已编译并重新加载本地 Gateway，PID 从 78610 变为 39950，`/readyz` 返回 ready；11:58:30 控制与媒体连接重连，11:58:32 KWS ready。保留原环境文件，没有部署远端服务。备份与重载记录位于 `agent-split-temp/.local-run/v2/followup-interrupt-backup-20260923-1159/`。

构建产物 SHA-256：`6ee25a3de0c1f3578336b6986fc16a9f87670ef6d4f22929807fc7577ce341eb`。构建依据当前工作树 `a014745` 加未提交修改；Go 内嵌的 VCS revision 显示 `f05790a`，因此不能单独使用该字段判断本次修复是否加载，应结合产物摘要和重载记录。

待用户实机复测：在故事播放中追问“什么石头啊”或“那个桃子是什么品种啊”，随后继续追问；分别覆盖播放中和即将播完的时刻。

预期：两个追问均进入新的 Runtime；旧播放停止；新答案产生实际播放，不出现新 Run 的 `interrupted_run`。结合 ASR、FastDecide、Easy-Turn 新归属字段与设备播放回执核对。自动化使用模拟服务与本地 WebSocket，并不替代这一步实机验收。
