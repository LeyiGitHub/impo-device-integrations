# AIUI 连续对话待机收尾修复

## 边界

- 输入：V2 Gateway 已建立连接的 Arcs Mini；唤醒后零 PCM，以及回答结束后静默。
- 输出：有界监听窗口，超时发布逻辑会话结束；原 Control/Media 连接可再次唤醒。
- 文件：`internal/httpapi/session.go`、`agent_events.go`、`phase6_gateway.go`、`followup_gate.go` 及专项测试。
- 不做：修改唤醒灵敏度、模型、Runtime、固件、数据库；不移除旧音频隔离。

## 现场证据与原因

2026-09-21，设备 `f17c0a1a3037d2ad`，会话 `sess_1789973294606502000_6`：
15:01:51 收到 `aiui.start`，之后观察到音频帧计数为 0；ADB `uplink status`
返回 `configured=raw active=idle`，设备却持续收到 `capture_active=true`、
`phase=FOLLOWUP_READY`、`idle_window_owner=gateway` 的心跳投影。
这证明状态未收尾，不证明采音未启动的底层原因已经解决。

代码缺口：

1. `start` 取消旧计时，却没有为零首帧场景挂上空闲计时。
2. Canonical Run 完结保留关联 ID；旧计时把 ID 非空当成仍有工作。
3. 普通 Canonical 完结没有重新挂计时，只有媒体恢复路径挂计时。
4. 无服务端交互配置时，已有 AIUI `fullduplex_timeout` 被忽略。
5. 未开启分阶段 follow-up 策略时，真实音频活动也应刷新已配置的空闲计时。

## 协议兼容

不新增消息或字段，落实既有 `start.params.fullduplex_timeout`（单位秒）：
接受十进制整数字符串或 JSON 整数，范围 1–86400；缺失、零、负值、小数及越界值
不覆盖现有值。服务端正式交互配置始终优先，包括明确的 0（禁用）。
`device_idle_window` 协商给设备的计时权保持不变，Gateway 不重复退出。

Canonical 超时复用既有 `finish` 和 `SESSION_ENDED` 状态投影，而非只停止采音、
让心跳再把 UI 拉回监听。关联 ID 保留供审计；工作是否结束由 Canonical 生命周期判断。
正在运行的模型/工具、待判句、物理播放受到保护；旧 epoch 超时不能结束新唤醒。
静音 PCM 和状态心跳不刷新空闲窗口。

## 验证

```sh
go test ./internal/httpapi -run 'TestPhase6Idle|TestAIUIIdle|TestDeviceIdle|TestFollowupIdle' -count=1
go test -race ./internal/httpapi -run 'TestPhase6Idle|TestAIUIIdle|TestDeviceIdle|TestPhase6Continuous|TestPhase6Overlapping' -count=1
AGENT_CONTRACTS_ROOT=../agent-split-temp/agent-contracts ARCS_MINI_ROOT=../arcs_mini_official go test ./...
```

专项覆盖：零首帧自动结束、同连接再唤醒、旧 epoch 隔离、正常完结/回答期间换采音段、
迟到完结隔离、活动 Run/待判句/播放/设备计时权保护、超时解析与配置优先级、真实活动与心跳区分。

安全与隐私：不读取凭据到报告、不新增音频采集或数据库字段；使用连接认证的设备身份。
真机验收以部署后新会话的收尾日志和设备画面为准，不以单测代替。

## 本次执行记录

- Gateway 全量测试通过；上述专项 race 测试通过；`go vet ./internal/httpapi` 与构建通过。
- 本地仅替换 Gateway，PID 5359；Runtime PID 3439 未变，未更新 LLM Gateway 或固件。
- 新设备会话 `sess_1789976275137167000_6`：15:38:52 的 `aiui.start`
  显示 `followup_idle_ms=180000`、`idle_window_owner=gateway`，随后持续收到 PCM。
- 保留设备原配置 180 秒，不因验收缩短。现场第一轮出现额外识别文本、semantic recall
  取消及一次终态事务超时，不能将这轮声学链路标为全通过；15:39:35 后续轮次正常完成。
- 15:40–15:41 仍持续出现识别文本、新回复和 semantic recall；另有终态/表面事务超时。
  现场尚未形成完整的 180 秒静默窗口，自动回待机保留为待确认；不把这些异常解释为已修复。
