# Gateway 语音与设备完整链路

## 1. 责任边界

`device-gateway` 负责设备连接、PCM 上行、Speech Identity 流、typed FinalTurn、Runtime Surface/TTS intent、Speech Synthesis、物理播放和设备效果终态。Agent Run 完成、TTS 合成完成、设备接收 ACK 和物理播放完成是四个独立事实，不能互相替代。

Gateway 不负责 Agent 推理、Prompt、Memory 或 Activity 业务状态，也不修改 `agent-service-dev`。

Gateway 将 canonical protobuf 生成物作为受校验的 wire snapshot 保存在 `api/gen`，版本和 SHA-256 记录于 `api/gen/phase6-contracts.lock`。因此项目和 Docker 构建不依赖本机兄弟目录；升级合同必须显式更新 snapshot、lock 和合同测试。

## 2. 实际主链

```text
设备 PCM
  -> Gateway 按 audio_epoch/connection_epoch 建 Speech Identity 流
  -> Speech Identity 返回 final ASR + semantic EOU + identity evidence
  -> Gateway 只提交一个不含 PCM 的 typed GatewayTurn
  -> Runtime 返回 SurfaceEvent / TtsSynthesisRequest / DeviceEffectCommand
  -> Gateway 调用真实 Speech Synthesis gRPC，必须收到非空 PCM
  -> PCM 进入设备播放队列，先记录 PLAYBACK_ACCEPTED
  -> 设备回传 STARTED/COMPLETED/FAILED/CANCELLED/TIMED_OUT
  -> Gateway 在 MySQL 记录物理终态并写 Runtime terminal Outbox
  -> Outbox 至少一次提交 SubmitPlaybackTerminal/SubmitDeviceEffectTerminal
```

Speech Identity final 拥有对应 `audio_epoch`。旧 ASR final 在 shadow 模式只保留旧链对照，不再重复提交 Phase6；cutover 模式直接隔离旧 final。

## 3. 终态与证据

| 阶段 | 可记录状态 | 完成证据 |
| --- | --- | --- |
| Agent | `COMPLETED/FAILED/...` | Runtime Agent terminal |
| TTS | `COMPLETED/FAILED/...` | Speech Synthesis 返回非空 PCM 和显式 `completed`；零音频或仅以 EOF 结束不得成功 |
| Playback | `ACCEPTED` 后进入最终状态 | 设备播放反馈；入队或 ACK 不是最终成功 |
| Device Effect | 最终状态 | 真实 MCP `tools/call` 结果；fire-and-forget 不是成功 |
| Runtime terminal delivery | `PENDING/SUBMITTED` | canonical Runtime 接受 terminal；失败保留 Outbox 重试 |

回调必须匹配已有 `delivery_id/command_id`、`generation` 和当前 `connection_epoch`。旧连接、无 accepted 前序或冲突的重复终态会被隔离。

## 4. 持久化

Phase6 启用时必须提供真实 MySQL DSN，不存在生产内存降级。主要表：

- `device_gateway_phase6_connection_fences`：会话连接代际 fencing。
- `device_gateway_phase6_terminals`：Agent/TTS/Playback/Device Effect 独立事实。
- `device_gateway_phase6_device_commands`：物理命令幂等预留。
- `device_gateway_phase6_surface_events`：可恢复 Surface 事件。
- `device_gateway_phase6_runtime_surface_checkpoints`：Runtime Surface 拉取水位。
- `device_gateway_phase6_runtime_terminal_outbox`：物理终态到 Runtime 的可恢复投递。

迁移文件有版本和 SHA-256 校验；已执行迁移被修改时进程拒绝启动。

## 5. 配置

```text
DEVICE_GATEWAY_PHASE6_MODE=shadow|cutover
DEVICE_GATEWAY_PHASE6_MYSQL_DSN=user:password@tcp(mysql:3306)/device_gateway?parseTime=true&loc=UTC
DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_ADDRESS=speech-identity:19093
DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS=speech-synthesis:19094
DEVICE_GATEWAY_PHASE6_GATEWAY_INSTANCE_ID=device-gateway-pod-name
```

显式唤醒设备的续聊可通过 `DEVICE_GATEWAY_CONTINUOUS_DIALOGUE_DEVICE_IDS` 按设备启用，默认关闭。与 `DEVICE_GATEWAY_WAKE_REQUIRED_DEVICE_IDS` 配合后，第一次问题仍需硬件或有效称呼唤醒；同一逻辑会话保持采集时可直接追问。连接代次变化、会话结束、静默退出和采集关闭会使续聊授权失效。播放中提交新问题还必须满足原有 Easy-Turn 人声打断条件，普通回声和 partial 不得抢占回答。

设备保留的媒体断链快照仅接收固定数字字段，写入 `device_gateway.media.disconnect_diagnostic`；不转存任意扩展文本、URL 或音频，也不据此改变播放准入。

生产或 cutover 必须使用 TLS、mTLS 或由 mesh 终止安全连接。`/readyz` 会检查 MySQL、Runtime canonical API、Speech Identity 和 Speech Synthesis，readiness 只代表依赖可调用，不代表真实设备已经播放。

## 6. 验证

```bash
GOWORK=off go test ./...
GOWORK=off go test -race ./internal/phase6 ./internal/httpapi
DEVICE_GATEWAY_TEST_MYSQL_DSN='user:password@tcp(127.0.0.1:3306)/device_gateway_phase6_test?parseTime=true&loc=UTC' \
  GOWORK=off go test ./internal/phase6 -run TestMySQLStorePersistsTerminalFenceCommandAndSurfaceAcrossReopen -count=1 -v
```

真实业务 E2E 还必须连接部署中的 Speech Identity、Runtime、Speech Synthesis 和实际设备，核对同一 `trace_id/run_id/turn_id/delivery_id` 下的非空 PCM、设备物理回执及 Runtime terminal。任一外部依赖或设备缺失时，该部分只能标记为 `UNEVALUABLE`，不能用 fixture、健康检查、ACK 或 MySQL 记录冒充通过。
