# 文字插话与取消后的立即接纳

## 范围与协议

输入：开发环境 Debug Token、已认证且在线的显式 session_id、非空 text。
输出：旧轮次被隔离，新文字获得 client_turn_id；不等待旧模型流收尾。
文件：调试路由、debug_agent.go、debug_agent_exit.go、Session 文字占位及回归测试。
不改 Runtime、固件、数据库、语音识别或唤醒逻辑，不放宽旧批次校验。

新增 `POST /debug/agent/interrupt`，请求 `{"session_id":"...","text":"..."}`。
与 turn 一样严格拒绝未知字段、多段 JSON；必须显式指定会话，不采用 latest-session 回退。
设备身份来自认证连接而不是请求体。非 canonical 模式返回 503，不回退到不支持的旧实现。
成功返回 202 `{status:"accepted",session_id,client_turn_id}`，不是物理停止、播放完成或远程取消完成回执。
缺少 session_id 返回 400 `session_id_required`；其余认证/会话/输入错误复用原调试入口。

独立入口表示用户主动替换当前问题：先走既有紧急播放停止/批次隔离，再以 USER_BARGE_IN 原因复用语音入口的 scoped supersession，提交新文字。
它不发送 CONVERSATION_ENDED、不关闭 Control/Media、不伪造 EasyTurn/ASR 结果、不改变纯文字开关。
原 `/debug/agent/turn` 仍在旧请求活动时返回 409 `agent turn is busy`。

`/debug/agent/exit` 同样使用 scoped retirement，原因仍为 CONVERSATION_ENDED：
先冻结旧 Runtime 身份并隔离迟到输出，释放当前接纳所有权，再结束逻辑对话。
已排队但尚未开始的文字请求也按 client_turn_id 隔离。旧协程收尾仅能释放自己持有的文字占位。
重复退出不会重新取消已退休的旧 Runtime 批次。远程取消异步进行，失败可通过
`device_gateway.phase6.superseded_cancel.failed`（含 run_id/reason）排查，不能把 HTTP 200 当作远程成功回执。

## 验收

```sh
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts go test ./...
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts go test -race ./internal/httpapi -run 'TestDebug|TestPhase6.*(Recall|Superseded|Interrupt)' -count=1
```

回归覆盖认证、显式目标、严格 JSON、普通发送仍忙拒绝、文字插话取代排队请求、立即接纳、旧协程完成不污染新轮次、重复退出和纯文字开关保持。
真机须在一次部署后的同一连接内完成：长回复 → 文字插话 → 全部新音频段完成 → 退出 → 立即下一问。
核对旧批次丢弃、新批次设备 completed，以及设备 UI 回到 STANDBY；不以 TTS_AUDIO_COMPLETED 代替播放完成。
文字链路不覆盖真人收音、ASR、唤醒词及听感。

安全：仅开发调试接口，继续要求 Debug Token；本机页面要求 Host、Origin、CSRF 和 request_id 去重。不记录凭据；无数据库修改。

## 2026-09-21 最终版本本地验收（UTC+8）

- 本地 Gateway PID 21755，二进制 `/private/tmp/multimodal-v2-build.L8gLO2/device-gateway-text-interrupt-final-20260921`。
  控制台 PID 21302；Runtime、LLM Gateway 未重启，固件未修改。
- 设备 f17c0a1a3037d2ad；部署后同一连接 `sess_1789984812128264000_8`，验收期间未断开或重启。
- 18:00:24 发送十二句故事；18:00:32 正文 started 后文字插话获得 202。
  USER_BARGE_IN 停止发出于 18:00:32.513，旧正文 cancelled 回执于 18:00:32.865（约 352ms）。
- 新问题 `agent_turn_1789984832513598000_754`（七加八）：两个 delivery 均 completed。
- 18:00:37 退出后立即提交 `agent_turn_1789984837811623000_1033`（九加六），202，两个 delivery 均 completed。
- 18:00:44 在第二次长回复开始后退出，连续再退出一次，随后立即提交
  `agent_turn_1789984844674013000_1410`（三加四），202，两个 delivery 均 completed。
- 只读核对本地隔离 Runtime 库以上三个 run：输出为 15、15、7，没有续讲旧故事；未查询共享开发库。
- 18:00:49 最终退出；ADB 观察到 SPEAKING→STANDBY；18:00:56 在线且 text_only=true，驱动暂停录音。
- 全量 `go test ./...`、相关 race 测试、控制台 35 项测试、JS 语法检查通过。
  页面已刷新并确认“打断并发送”随非空输入启用，纯文字开关仍开启。

取消去重：已知旧 Run 由退休时捕获身份的异步任务唯一负责取消；迟到流仅在此前未知 Run 身份时补发取消，避免双方竞相推进 Runtime generation。
该逻辑同时有“已知 Run 不重复取消”和“未知迟到 Run 仍取消且不覆盖新 owner”的测试。
最终轮未再出现 generation mismatch 或新批次 stale 丢弃。

证据文件：`/private/tmp/arcs-text-interrupt-acceptance-20260921-180024.json`。
复现脚本：`python3 /private/tmp/arcs-text-interrupt-acceptance-20260921.py`。
脚本要求目标在线且纯文字模式开启，实际播放并最终退出，输出带时间戳的新证据文件，不自动重试 POST。

### 剩余边界（未声称全部异常清零）

18:00:44.400 旧 delivery `synthesis_9a5dbffc7ae6a1f4492ae39e` 的 cancelled 回执记录出现
`phase6 scope is incomplete: playback terminal has no accepted delivery`。
发生在刚开始播放就退出的接纳/取消归档竞态；设备停止和后续全部新播放通过。
TODO：补齐这个旧播放取消回执的归档边界，不放行旧音频、不重发旧回答。
被主动取消的旧请求还会记录 `final_asr.failed: context canceled`，应与新回答失败区分。
本轮不覆盖真人听感、语音检测、ASR 和唤醒词；“重新进入”由文字触发。
