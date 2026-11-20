# 本机真机文字调试页

## 2026-09-27 提前准备事件兼容修复

- 输入：新 Gateway 动作追踪的 `prepare_sent` / `prepare_not_sent`，以及独立聊天历史响应。
- 输出：准备事件正常展示；即便动作接口失败或长时间等待，聊天记录仍独立读取，错误分别显示，不将准备提示当成设备已执行或正式动作失败。
- 文件：`scripts/local-device-text/{server.py,app.js,test_server.py,test_app.cjs}` 与本文。
- 协议：只补充调试代理已有事件枚举白名单；保留会话/设备/租户校验及字段过滤，不改变设备协议、Gateway API 字段或数据库。
- 验收：`python3 -m unittest discover -s scripts/local-device-text -p test_server.py`、`node --test scripts/local-device-text/test_app.cjs`、`node --check scripts/local-device-text/app.js`。
- 不做：不重启 Gateway/Agent/机器人，不触发对话或电机，不新增跨连接历史查询。仅重启本地28084页面后端，浏览器需刷新加载新JS。

验证结果：45项Python测试、4项Node前端回归、JS语法检查和`git diff --check`通过。临时端口使用原环境只读检查真实接口后，仅将28084页面后端PID94696替换为10679；Gateway8555、Agent1332进程启动时间未变。浏览器确认Reachy当前连接显示4条聊天消息、12条动作链路事件，其中2条prepare_sent；动作STARTED/COMPLETED及STORED可见。未发送任何测试对话或设备控制。改动未提交/推送。

## 聊天记录与动作链路只读视图

页面按当前连接的聊天轮次显示用户消息、Agent 历史正文，并在每轮下方展开 Runtime 句段意图、Gateway schedule 是否写入 Control、未下发原因及设备执行回执。当前页提交的文字在 Agent 历史出现前只保留于页面内存并标记等待；刷新页面不会保留这部分临时消息。只有 `runtime_output` 的 `NONE` 才表示明确无动作意图；没有事件表示未知。Agent 历史正文不是物理播放证明，已写入 Control 不等于设备接纳，设备 `COMPLETED` 也不等于用户肉眼已看到。

Gateway 重启会清空未连接设备的内存 twin。固定文字调试设备的 twin 返回 `not_found` 时，页面将其显示为离线，仍可读取另一个已在线设备的只读聊天视图；鉴权失败及其他错误不会被当作离线吞掉。

可选启动参数 `--watch-device REACHY-YF-150926yf001s --watch-tenant tenant_dev` 会增加 Reachy 只读视图；原文字发送、音量、纯文字开关仍固定作用于 `--device` 指定的 Arcs Mini，不会作用到 Reachy。两个视图都通过固定目标的当前认证 Session 获取聊天和动作证据，浏览器不能提交目标设备 ID；重连后旧 Session 记录不会混入。Gateway 需支持受调试令牌保护的 `GET /debug/agent/presentation` 与 `GET /debug/agent/presentation-chat`，详见新版 Gateway 的 `docs/debug-presentation-trace.md`。后者只读查询 Runtime 已有聊天投影，不在本页面持久保存正文。历史暂不可用时页面单独提示，仍可看动作证据；不伪造无意图或成功。

验收：`python3 -B -m unittest discover -s scripts/local-device-text -p 'test_*.py'`、`node --check scripts/local-device-text/app.js`。不改变设备协议、数据库或动作决策；页面只在内存中展示当前连接最近聊天与事件，不持久保存正文、音频或凭据。

## 范围

- 输入：已认证且在线的真实设备、本地 dev Gateway、用户键入的文字或选择的音量（0–100 整数）。
- 输出：通过该设备当前会话创建 Agent 文本回合，原回复/TTS/多模态下行仍交给真机；音量操作独立使用设备 MCP 回执。
- 文件：`scripts/local-device-text/{server.py,index.html,app.js,style.css,test_server.py}` 与本文。
- 协议：复用既有 `GET /debug/twin/{tenant}/{device}`、`POST /debug/agent/turn`、`POST /debug/mcp/call`；不改设备/Gateway/Agent wire、ACK、数据库。新增接口仅属于独立 loopback 页面，见下文。
- 验收：Python 自动测试、Gateway 既有文本回合测试、浏览器手动提交与同轮播放/动作回执。
- 不做：不模拟 ASR/声纹通过、不覆盖唤醒与上行验收、不强行取消当前收音或播放、不改固件、不自动重发、不对公网开放。

## 启动

Gateway 必须是 `dev`，并在启动时设置非空随机 `DEVICE_GATEWAY_DEBUG_TOKEN`。该变量同时以私有环境变量交给页面后端；不要写入代码、命令历史、页面或提交记录。不应把调试 token 当成设备凭据，生产不得开启。

```sh
# 先在私有启动环境中配置与本地 Gateway 相同的 DEVICE_GATEWAY_DEBUG_TOKEN。
python3 scripts/local-device-text/server.py \
  --gateway http://127.0.0.1:28080 --port 28084 \
  --tenant tenant_dev --device f17c0a1a3037d2ad \
  --watch-device REACHY-YF-150926yf001s
```

访问 `http://127.0.0.1:28084/`（必须使用此 IP，而非 localhost 别名）。监听地址固定为 127.0.0.1，不能用参数改为公网；目标 tenant/device 仅由启动参数指定。页面填入测试短句后需显式点击发送；预设按钮不会发送。

页面每 5 秒只读刷新连接状态。文字回合跳过唤醒/麦克风/VAD/ASR，复用当前真机 Agent Runtime；仅可验证文本入口之后的推理、合成、调度和播放。设备处于持续收音或播报时，既有 Gateway busy 判定返回 409；等待设备回到待机，不通过该页面强制取消。

## 纯文字调试（新版 Gateway，2026-09-21）

页面增加“纯文字调试”开关，独立于音量静音。开启后由新版 Gateway 屏蔽当前设备语音输入、
识别和噪声插话；保留文字回复、声音、动作及回执。不是硬件麦克风静音，设备仍可能采集上传。
控制连接重连或 Gateway 重启默认关闭，页面从服务端读取状态，不把状态未知显示为关闭。
关闭后如果设备已待机，需再次正常唤醒。已开始的回复不会因开关开启而主动取消。

新增页面 `POST /api/input-mode`，仅接受 `{session_id,enabled}`（布尔），固定设备、
同源/CSRF、切换锁、调用前后连接校验与其他接口一致，不自动重试。
调用新版 `GET/POST /debug/agent/input-mode`；`GET /api/state` 增加 `text_only`，
布尔表示已确认，null 表示不可用/未知。旧 Gateway 无接口时不妨碍原文字、音量功能。
错误包括 `input_mode_in_progress`、`input_mode_changed`、`invalid_input_mode_response`，
不接受任意工具、目标设备、服务器地址。状态响应验证租户、设备和会话身份。

实现范围：本目录页面及 Python 后端；服务端改动位于平行仓库
`device-gateway-v2-multimodal` 的 `feature/multimodal-coordination-v2`，见其
`docs/debug-text-only-mode.md`。不改旧 Gateway Go 服务、Runtime、固件、设备 wire 或数据库。

## 音量和静音（操作说明）

连接或重连时读取一次音量，也可点击“读取音量”。拖动滑块不会发送请求，点击“应用音量”才下发，避免连续拖动造成命令排队和设备 KV 反复写入。独立的“静音”按钮请求 0%；只有设备成功回执中的实际值为 0 才显示“已静音”。不是浏览器标签静音，也不取消语音回合。

当前 LS26 注册的是 `ls.set_volume`（`intent:"set",value:"数字字符串",unit:"百分比"`）以及 `ls.get_device_info`（`fields:["volume"]`），不能套用虚拟设备的 `audio_speaker_*` 接口。读取只查询音量，不读取其他设备信息。显示的是设备服务层确认值，硬件播放器异步应用仍不等于声学实测。

**当前固件限制：** `service_volume.c` 默认最低音量是 10%，可由设备既有最低音量配置决定。请求 0 可能实际返回 10；页面明确提示“未静音”，不把请求值冒充回执值，也不偷偷修改最低音量 KV。完全静音是否可用须由真实回执和实机确认。本功能不改固件。

成功静音后，“恢复声音”恢复本页面记录的最近非零确认音量。该记录只在内存，重连/刷新清除；若打开页面时已经是 0 且无旧音量，不猜测恢复值，用户需选择音量并应用。未知或离线状态不显示已静音。音量控制与文字提交分别串行，互不取消；失败不自动重发。

## 页面专用接口与安全边界

- `GET /api/state`：只返回固定设备的 tenant/device/session、在线布尔值、last_seen_at，以及本进程生成的页面 CSRF token。不会返回完整 Twin、用户对话或 Gateway debug token。
- `POST /api/turn`：只接受 `{text, session_id, request_id}`；文字最多 1500 字符、请求体最多 8192 bytes。发送前重新核对固定目标的在线身份和当前 session；旧 session 返回 409，不自动投向重连后的会话。Gateway 最终仍以认证后的 ConnectionContext 处理设备身份。
- `POST /api/volume/read`：只接受 `{session_id}`，通过固定 `ls.get_device_info` 读取音量；使用 POST 是因为上游 MCP 调用也需要同源与 CSRF 保护。
- `POST /api/volume`：只接受 `{volume, session_id, request_id}`；volume 必须是 0–100 整数（拒绝 bool/小数/字符串），固定调用 `ls.set_volume`。读写前后均核对固定目标当前在线 session；MCP 回执必须匹配 device/session 且为 `ack_success`，只解析既有音量 JSON 或精确文本格式。成功返回 200 + `{session_id,volume,muted}`，其中 volume 为回执值，muted 严格等于 volume==0；不是请求值回显。
- 音量请求单独锁和最近 128 项幂等结果缓存，不与文字 request_id 混用；不确定写结果为 `volume_unknown`，同 id 不重发。其他页面错误包括 `invalid_volume`、`invalid_volume_response`、`volume_in_progress`，重连/离线沿用已有错误。页面不得指定工具、参数或其他设备。每次 MCP 请求超时 8 秒，前后身份读取各 4 秒，页面超时 25 秒；超时不证明操作未执行。
- 成功为 202 + `{status:"accepted",session_id,client_turn_id}`，仅表示接纳，不表示 Agent 运行、播音或动作已完成。
- 错误沿用 HTTP 语义，页面错误包括 `device_busy`、`device_offline`、`session_changed`、`submission_in_progress`、`gateway_unreachable`、`gateway_auth_failed`、`agent_unavailable`、`submission_unknown` 等。它们不是新增的设备协议错误码。
- 只允许精确 Host，POST 必须同源 Origin + 页面 CSRF token + JSON；拒绝跨站 Fetch、重复长度、chunked 请求，CSP 禁止嵌入页面。不配置 CORS；防止外部网页借本机入口操控设备。可执行本机任意代码的进程不在此隔离边界内。
- Gateway 地址仅允许显式 IPv4 loopback HTTP，不走环境代理、不跟随重定向；浏览器不能自选上游、租户或设备。上游超时有界，错误不回显敏感正文。
- 单个页面进程串行提交，并缓存最近 128 个 request_id 的结果；相同 id+内容只返回原结果，换内容拒绝。可能已送达的网络错误记为 `submission_unknown`，相同 id 不会再次 POST。缓存非持久化，不是跨重启的 exactly-once 保证；页面本身没有自动重试，用户遇到结果不明应先核对设备或日志。
- 页面不存储对话、不记录请求文本或密钥；正常 Gateway/Agent 业务历史仍遵循既有策略。页面不是生产管理控制台。

## 验收与交接

```sh
python3 -m unittest discover -s scripts/local-device-text -p 'test_*.py' -v
node --check scripts/local-device-text/app.js
go test -race ./internal/httpapi -run '^TestDebugAgentTurn' -count=1
git diff --check
```

自动测试覆盖固定目标、在线/重连校验、busy、幂等与不确定结果、非法输入、并发拒绝、跨域/CSRF/Host、静态资源安全头、上游身份校验。真实设备验收需另外关联 `client_turn_id` 到 run/turn/delivery/plan/cue 和设备回执；不能以页面显示“已接纳”替代实机完成。

音量自动测试额外覆盖读取/设值/0%/恢复、数值边界、同源与参数白名单、回执身份、限幅不误报静音、换会话拒绝和失败不重发。实机手动验收：先读取并记住原值，设一个较低音量并确认回执；静音后核对返回是否为 0，再恢复原值。不要为测试提高到最大音量。

停用时结束这个页面进程；如需同时关闭 Gateway 调试接口，在保留其他环境配置的前提下移除 debug token 并重启本地 Gateway。不要使用宽泛的 pkill，也不要影响其他实例。

## 2026-09-18 本机部署与实测

15 项 Python 测试、`TestDebugAgentTurn` Go race 回归及 `git diff --check` 通过。首次在受限环境中执行时，测试回环监听和 Go 缓存访问被沙箱拒绝；获准在本机执行后通过，不计为业务代码失败。测试补充验证 1500 个中文字符按 UTF-8 转发仍小于原 Gateway 请求体限制，认证头仅发往本地 Gateway。

保留 `/private/tmp/multimodal-device-gateway-motion-206fc94` 原二进制及其他进程环境，仅加入私有随机 debug token 后重启 Gateway；PID 7522。独立页面最终 PID 7629，地址 `http://127.0.0.1:28084/`，固定目标 `tenant_dev/f17c0a1a3037d2ad`。Agent、TTS 未重启，设备固件未修改。token 未落盘或交给浏览器；页面日志 `/private/tmp/lifelike-text-console-20260918.log` 仅包含启动信息。

浏览器已检查实际布局、连接身份、输入按钮和提交结果。11:58:39 仅点击一次发送固定测试文字，得到 `agent_turn_1789703919170082000_20`，对应 `run_46145f3d-71cd-4d9c-995d-110ad3d309bc` / `turn_58b76ccb-909b-48e2-9486-552ddb2db52a`、物理连接 `sess_1789703863947914000_6`。Quick 与一个正文交付收到 `PLAYBACK_STARTED` 和 `PLAYBACK_COMPLETED`，证明不是浏览器模拟播报；但另一交付在 11:58:50 以 `ROBOT_MEDIA_DISCONNECTED` 失败，Gateway 媒体写返回 i/o timeout。因此只确认文本入口和部分实际播放，**未宣称本轮全部语音或动作验收通过**。

随后设备被标记离线；最终刷新页面已显示“设备离线”并禁用发送。此次网络/设备运行异常未由页面变更修复，仍须独立排查。没有自动重发测试，也没有为恢复连接再重启设备或其他服务。

交接摘要：新增本机页面和有界认证代理；验收命令与实测结果见上；不改设备协议或数据库；安全影响是仅本地 dev Gateway 启用了带随机 token 的既有调试 API，页面自身仅回环监听，私有 token 保留在两个本地进程环境中。未 push 或创建 PR。

### 同日音量控制增量

22 项 Python 测试（含原有 15 项）通过，JavaScript 语法检查与 `git diff --check` 通过。只重启原页面 PID 7629，新 PID 8009，原地址返回 HTTP 200，固定身份和私有环境保留；Gateway/Agent/TTS 与固件未改动。当前真实设备仍离线，已在部署后确认音量写入返回 409 `device_offline`，未向设备发送测试控制。不宣称真机调音量或完全静音已验收；待重连按上述手动步骤核验。未进行浏览器交互测试。

本次变更：增加音量控件与仅支持既有 LS26 音量工具的本机代理；不改设备协议、数据库或最低音量配置。安全检查复用原 Host/Origin/CSRF/固定身份隔离，并增加音量整数边界、独立幂等缓存及回执身份验证。未 push 或创建 PR。

### 会话结束后的文字重入死锁修复

- 输入：设备仍在线，但第一轮已完成且逻辑会话已结束（ENDED），随后再次发送文字；同时检查共用接纳路径的 legacy transcript 和 ASR final。
- 输出：重新激活逻辑会话并接纳下一轮，沿用原 Control/Media/Runtime 连接；竞争提交最多接纳一个，采集中仍返回 busy。
- 文件：`internal/httpapi/{agent_runtime.go,agent_events.go,voice_session_coordinator.go,debug_agent_test.go}` 与本文。
- 协议：不改 message/payload、HTTP 状态码、ACK、session/generation 语义或数据库；仅修正内部锁边界。
- 不做：不绕过忙碌保护、不强制打断播放、不增加超时、不改 Agent/固件/音量或页面代理。

现场时间线（2026-09-18）：13:40:09 第一轮播放完成，13:40:27 音量 MCP 成功回执，13:41:11 逻辑会话正常结束，13:43:14 第二次文字请求停在 ACTIVATE_SESSION，未向 Agent 发送 StartTurn。根因是 `startAgentTurn` 持有 `agentStateMu` 时，经 `coordinateTurnCollecting` 调用 `ensureLogicalVoiceSessionActive`，ENDED 分支又获取同一 mutex。音量不是必要触发条件；隔离诊断不调用音量也可复现。

修复将激活移到接纳锁外；激活完成后按既有统一顺序 `logicalSessionMu.RLock → agentStateMu.Lock` 获取锁并重新检查 ACTIVE，在同一边界内做忙碌检查、Coordinator 接纳和兼容状态预留。锁内只调用不负责激活的 `coordinateActiveTurnCollecting`，锁释放后才联系 Agent。两个语音调用方同步改用该边界，防止同类递归获取或与关闭/播放器发生逆序加锁。

新增回归验证完整首轮终态后进入 ENDED 再发送、8 路并发重入只接纳一次，以及逻辑 generation 递增但三条物理连接不变。原忙碌及同会话第二轮测试继续保留。

```sh
go test -race ./internal/httpapi -run '^TestDebugAgentTurn' -count=20 -timeout=90s
go test -race ./internal/httpapi ./internal/voicecoord -count=1 -timeout=180s
git diff --check
```

上述测试通过，包括关闭进行中（ENDING）仍返回 409。2026-09-18 本机部署二进制 `/private/tmp/multimodal-device-gateway-text-readmission-20260918`，SHA-256 `837b44798c7b7e9b7e57177336c8d669a6db8f355fb507d66648826b1c2da0be`；Gateway 新 PID 8802。原 PID 7522 的死锁也阻止优雅退出，等待 12 秒后重新核验 PID/二进制身份并定向终止，再启动新实例。环境配置及 debug token 原样保留且不落盘；页面 PID 8009、Agent、TTS 和固件未变更。

设备自动重连为 `sess_1789710683772791000_7`。首轮实测 `agent_turn_1789710728413048000_40` 完成三个音频交付并自然结束会话；紧接 ENDED 约 26ms 提交第二轮时，成功重激活但返回 409，未再死锁。这属于 `SESSION_CLOSE` 设置的既有 150ms 播放停止保护，不应通过放宽 busy 来隐藏。后续两轮实测应等保护自然结束再发送；实际成功回执另记。

### 同轮实测暴露的文字音频轮次缺失

解除死锁后，13:55:08 的 `agent_turn_1789710908590371000_142` 已成功到达 Agent，但其 TTS 仍为 audio_epoch=1，而 Gateway 新预留轮次为 2，故正确被 STALE_AUDIO_EPOCH 拦截，未播出；不能以 StartTurn 接纳当作修复完成。

追加修复输入为已接纳文字 Turn 的本地 audioEpoch，输出是带同轮 audio_epoch 和权威 playback_generation 的 TTS。Gateway 将预留时捕获的值写入 `StartTurn.attributes.gateway_text_audio_epoch`；Agent 严格验证后沿用到文本 Run，并发出既有播放栅栏事件（reason `GATEWAY_TEXT_TURN_ADMITTED`）。跨轮不再固定为 1，仍保留文本模式与旧音频保护；不伪造语音或修改固件。契约详见 [Gateway–Agent 多模态契约](../../agent-service/docs/gateway-agent-multimodal-contract-v1.md) 的直接文字输入音频关联条目。

涉及 Agent `internal/transport/{data_plane.go,run_launch.go,text_audio_epoch_test.go}` 及契约文档。新增的是既有 attributes map 的可选字段和既有 PlaybackInterrupt 的明确 reason_code；不改 protobuf schema 布局或数据库，所有该 final-text launch 调用方已核对。需先部署 Agent 再部署 Gateway；无此属性的旧客户端保持原行为。

```sh
# agent-service
go test -race ./internal/transport -count=1 -timeout=180s
```

最终验证：Gateway `httpapi/voicecoord/agentbridge` 和 Agent `transport` 全量 race 测试通过；文字接口 20 次重复回归以及页面 22 项测试通过。最终二进制为 `/private/tmp/multimodal-agent-text-epoch-20260918`（SHA-256 `acfaaebe385a0ea4a7f864e96ed768f5e6ed7264abbfe247db566bf5c3ff2865`，PID 9534）和 `/private/tmp/multimodal-gateway-text-epoch-20260918`（SHA-256 `e67e2cd4f42bb4a417d461c51bd6d6edb8efc33734441858effadee07c9b953c`，PID 9540）。按 Agent → Gateway 顺序部署，私有环境原样保留；页面和 TTS 未重启，无刷机。

真机在同一物理连接 `sess_1789711362071123000_5` 上完成两轮：

- 第一轮 `agent_turn_1789711391526331000_32` / `run_bcff4deb-7e4d-444b-a968-a177069d777f`，所有两个已规划音频交付均收到设备 completed，随后等待 60 秒续聊窗口自然结束。
- 等停止保护结束后，第二轮 `agent_turn_1789711467453278000_82` / `run_ea0ebd33-1157-4e39-a29a-dd96c3deadde` 成功接纳；所有三个已规划音频交付均收到设备 completed，Response DONE，未断线、未重连、未自动重试。

Agent 修复提交 `be6833a2`。本次确认的是文字发送、跨逻辑会话重入及设备播放回执，不以此替代人耳确认或点头/动作验收。未改音量设置、未 push、未创建 PR。
# 2026-09-21：设备暂停录音与一键退出

新版纯文字开关要求固件提供 `ls.built_in.text_only`。开启顺序为 Gateway 语音过滤 → 设备暂停录音 → 双端回读；关闭顺序为设备恢复录音 → Gateway 放行。失败保留过滤且显示未确认，不冒称已停止收音。
MCP 结果要求 `enabled`、`capture_paused` 均为布尔且相同，scope 为 `device_recording`。旧固件不支持时不能显示“已开启”。设备重启清除暂停，Control 重连保留暂停；两端不一致可重新开启完成同步。

新增 `POST /api/exit`：固定当前设备 `session_id` + `request_id`，复用 Origin/CSRF 校验和提交锁，缓存重复请求结果，不自动重发未知结果。
仅转发固定 `ls.built_in.exit` 和 `/debug/agent/exit`，页面不能传任意工具名。退出不修改纯文字开关。界面明确区分服务端结束/设备接纳与物理待机确认。

文件：`scripts/local-device-text/{server.py,app.js,index.html,test_server.py}`。
验收：`python3 -m unittest discover -s scripts/local-device-text -p test_server.py`、`node --check scripts/local-device-text/app.js`。
不改 Runtime/LLM Gateway，无数据库变更，不保存对话、凭据或音频。
# 文字插话补充（2026-09-21）

“打断并发送”使用输入框内容替换旧问题；“发送给真机”仍不自动打断；“退出对话”才结束逻辑对话。
新增页面 API `POST /api/interrupt`，请求字段与 `/api/turn` 相同：`text,session_id,request_id`。
转发新版 Gateway `/debug/agent/interrupt`，旧播放以 USER_BARGE_IN 隔离，新文字仍走 canonical Runtime。
相同 request_id 重试不会再次打断；request_id 跨普通发送和插话复用返回冲突。未知结果不自动重发。
认证、固定设备、重连会话检查、CSRF 与普通发送一致，并共享发送/退出互斥锁。
HTTP 202 只表示接纳，不表示设备已经停止旧播放或播完新回答；纯文字插话不等于真实语音插话验收。
验收：在 `scripts/local-device-text` 执行 `python3 -m unittest test_server.py`。
本次 35 项测试与 JS 语法检查通过。2026-09-21 18:00 真机同一连接文字插话、退出后立即新问题及重复退出通过，三轮共 6 段设备播放 completed；不是语音唤醒验收。
