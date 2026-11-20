# 重复取消与设备事件重试修复 / 2026-09-23

## 修复范围

本次沿用已工作的语音接管、播放代次和决策流程，只修复已定位的远端重复取消与事件重试问题。

### 1. 按 Run 和 Runtime generation 去重远端取消

- Session 保存最近 128 个已确认结束的执行身份；同一身份的并发取消共享进行中的 RPC。
- 只有取消 RPC 返回 accepted，或收到 RuntimeAccepted 后正常结束的 Runtime 流，才确认该身份已结束。当前 Runtime 在投递 RunTerminal 后结束流。
- 本地完成、合成的 ledger 终态、异常断流和失败取消不会被当作远端取消成功。
- 取消失败返回原错误，并允许下一次调用重新尝试；保留 generation 校验。
- 等待者取消不会撤销其他请求；旧 Run 的取消回包不会改变新 Run 的状态。
- 去重只覆盖远端取消 RPC。本地合成取消、残留 PCM 停播和旧代次隔离照常执行。
- 正常流结束时，记录 RuntimeAccepted 的实际 generation，不再固定写 1。

实现：`internal/httpapi/phase6_runtime_cancellation.go`、`phase6_gateway.go`、`session.go`。

### 2. 功能关闭不再诱发可重试 ACK

- Runtime 仅对 `SubmitDeviceApplicationEvent` 的 `ErrDependencyDisabled` 返回 `FailedPrecondition: application events disabled`，未修改全局错误映射、应用事件开关或普通对话接口。
- Gateway 向设备返回 `APPLICATION_EVENTS_DISABLED`、`retryable=false`。
- 兼容旧 Runtime：只在事件提交 RPC 中识别精确的 `Unavailable: dependency disabled`。其他 Unavailable、超时、限流仍可重试；状态上报阶段的错误不会误套这个兼容分支。
- 错误日志补充 reason、retryable 和错误详情；状态读取/上报错误增加阶段信息。
- 状态心跳和本地唤醒准入继续独立工作。

实现：Gateway `internal/httpapi/device_observation.go`；Runtime `agent-runtime-service/internal/transport/grpc/server_application_event.go`。

### 3. 设备端限制真实瞬时故障的重试

Reachy 顶层 `reachy_gateway/device_events.py`：

- 每个事件最多 5 次发送，包含首次。
- 退避上限依次为 0.5、1、2、4 秒，每次在上限的 80%～100% 之间随机抖动。
- 保留原 30 秒有效期；发送等待与 ACK 等待都受剩余有效期限制，单次 ACK 最长 5 秒。
- 所有重发保留 event_id、sequence、连接身份及原始 body。
- 成功或不可重试立即结束；到期或次数耗尽后释放队列，让后续事件继续。
- 重新绑定连接后不重发旧事件；退避期间的成功 ACK 不会引发额外发送。
- 已收到的成功 ACK 不会因本地发送超时被改写为失败；失败心跳不覆盖最后一条应用事件回执。

## 验证结果

| 范围 | 结果 |
| --- | --- |
| Gateway `go test -race ./...` | 934 个顶层测试通过，354 个子测试通过；15 个顶层测试跳过，无失败 |
| Runtime `go test -race ./...` | 967 个顶层测试通过，1313 个子测试通过；15 个顶层测试、10 个子测试跳过，无失败 |
| 两个 Go 模块 `go vet ./...` | 均通过 |
| Reachy 全量 `pytest -q` | 439 passed、3 skipped、6 subtests passed |
| Reachy 事件定向测试 | 16 passed |
| WebSocket ACK、残留停播、32 路并发取消场景 | `-race -count=10` 通过 |
| 三个仓库 `git diff --check` | 通过 |

场景覆盖静默后继续提问、正常结束后清理、Runtime 仍执行时接管、设备残留播放、旧结果迟到、连续打断、取消超时/拒绝/代次不匹配后重试、新旧 Run 并行、异常断流、功能关闭的新旧服务兼容、瞬时错误恢复、限次重试、丢 ACK、迟到 ACK、事件到期、重连、后续队列继续及心跳隔离。

测试使用本地模拟 HTTP/gRPC/WebSocket 和设备替身；不能替代真机声音、运动和真实模型质量验收。跳过项主要需要显式启用的 live、数据库或硬件依赖。`make diagnose CASE=REG-CANCEL-001 LAYERS=all` 生成了证据报告，但无有效业务回放证据，结果为 UNEVALUABLE，未计入通过。`make scan` 和 `make codegraph-sync` 分别因缺 ast-grep、CodeGraph 无法执行。

## 当前生效状态

- 本地 Gateway 已在 2026-09-23 14:25:34（北京时间）切换，PID 49419。
- 二进制 SHA256：`acc981f48cee454dc8be563ccefafd30cd85cce1a0cee1545b6712cb496375e2`。
- `/healthz` 与 `/readyz` 均通过；目标设备 `177fe112c53d21fd` 的控制和媒体连接在 14:25:37 自动恢复，后续状态心跳提交成功；观察窗口内没有新增 ERROR。
- Runtime 保持原进程 PID 73476；接口修改已落源码，未热切换。运行中的 Gateway 已兼容这个旧版 Runtime，因此修复当前功能关闭引起的重试不依赖 Runtime 重启。
- Reachy 退避补丁已在本地源码完成、测试通过，**尚未部署到机器人**。当前 LAN 发现目标 hardware_id `177fe112c53d21fd` 位于 `192.168.31.33`；直接 SSH 缺少已信任的主机记录，没有关闭校验或猜测凭据。已请求用户提供惯用 SSH 主机名/别名。
- 尚未进行本版本真实三轮对话和连续打断的听感验收。

## 回退与证据

证据目录：`/Users/xumoli/AndroidStudioProjects/agent-split-temp/.local-run/v2/cancel-event-fix-20260923/`。

- `rollback/device-gateway`：切换前可用二进制；SHA256 `6ee25a3de0c1f3578336b6986fc16a9f87670ef6d4f22929807fc7577ce341eb`。
- `reload.json`：新进程与激活记录。
- `gateway-tests.jsonl`、`runtime-tests.jsonl`、`reachy-tests.txt`、`reachy-event-tests.txt`、`repeated-scenarios.txt`：测试原始证据。
- 三个仓库的补丁与新增 Go 测试已保存于该目录；未提交 Git、未发布远端测试环境。

真机下一步验收：唤醒后正常问答至少三轮；一次 SILENT 后重新点名提问；长回复中连续打断两次；等待旧回复结束后立即追问；休眠再唤醒。核对即时停播、新回复可以播放、旧 Run 不重复取消，以及同一功能关闭事件仅收到一次不可重试拒绝。休眠时后续 TTS 与已写终态的冲突属于另一个已记录问题，本次没有扩大到终态账本改造，不宣称该问题已修复。
