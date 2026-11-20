# 句段音频写锁竞争修复

## 范围

- 输入：Media WebSocket 正被另一个合法 writer 占用，音频写入收到 `ws.ErrWriteBusy`。
- 输出：在原连接、原句段身份有效时有界重试同一帧；不重复递增音频序号、不重发已写出的帧。
- 文件：`internal/httpapi/phase6_sentence_egress.go`、`phase6_media_contention_test.go` 及本文。
- 协议/数据库：无变更，沿用现有批次、epoch、PCM/Opus 和 END 格式。
- 不做：不修改固件/Runtime、模型、证书、动作轨迹，不放宽旧音频隔离，不延长设备 15 秒流接收超时。不混入已有文档和未提交的说话摆动改动。

## 故障证据

2026-09-26 13:06:59（UTC+8），Reachy 识别“你给我讲个笑话。”。Run `run_ec3bdafee49a70c995c363e599b6cd1c` 的完整 Main 已生成；13:07:03.901 首段下发报 `websocket writer busy`，被当作 `ROBOT_PCM_STREAM_WRITE_FAILED` 隔离整轮后续音频。13:07:19.506 设备回执 FAILED / TimeoutError。未发现该中断点对应的用户插话取消。

## 处理规则

1. 只重试 `ErrWriteBusy`：该返回值来自 `TryLock` 失败，保证尚未写入任何字节。
2. 总等待预算 100ms，重试间隔不超过 2ms；每次 socket write 原有上限 25ms，且不能超过剩余预算。
3. 等待前释放逻辑会话、播放状态、Control、Media 锁。每次尝试重新验证原始连接指针、Control/Media epoch、会话 generation、协调 epoch、播放 generation、audio epoch、取消/失败 Run。
4. 插话或断线更换所有者时旧帧仍被拒绝。Session context 取消会立即唤醒等待。
5. 真正的 socket 错误/部分写入/网络超时不重试；持续繁忙超过预算仍走原有故障隔离。
6. 此补丁覆盖已开始的 PCM/Opus 数据帧和 END。schedule/START 的一次性派发规则不变，不盲目重试已可能发送的 schedule。
7. 仅发生竞争时记录 `device_gateway.phase6.media_write_contention`，含 run、delivery、重试数、耗时和结果；会话日志上下文保留 tenant/device/session/trace，不记录音频或凭据。

## 验收命令

```sh
GOWORK=off go test -race ./internal/httpapi ./internal/ws -run 'TestSentenceMediaContention|TestReceiptWrite|TestSentenceEgress|TestSentenceSameConnection|TestSentenceCancelRun' -count=1
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts GOWORK=off go test ./...
```

测试通过真实 WebSocket 的受控 Ping writer 确定性制造写锁占用，覆盖短暂竞争、PCM/END 单次发送、原发送链路不误隔离、持续繁忙、真实 socket 错误，以及等待期间插话、epoch 更换、失败 Run 和 context 取消。不用真机偶然未触发故障代替并发回归测试。

全量测试须显式指定本机协议仓库路径；已有测试默认 `/Users/admin/...` 不适用于此机器，不为本补丁修改该默认值。

## 本地验证与部署

- 上述句段/写锁专项 `-race` 通过；`TestSentenceMediaContention` 连续 `-count=10` 通过。
- 指定正确 `AGENT_CONTRACTS_ROOT` 后 `go test ./...` 全量通过；`go vet ./internal/httpapi ./internal/ws`、`git diff --check` 通过。
- 备用端口 28086 健康检查通过后，仅替换本地 Gateway 28080，PID 82742；原语音证书路径、地址及其他业务配置全部保留。Agent 和设备未重启。
- 二进制 SHA256：`059af4e5e4ec19a0055a0b56490e81bcca4fae7c4be1781f8ea9811567c41d2b`。
- 部署和回退文件位于本机私有持久目录 `/Users/me/lifelike-os/.local-runtime/gateway-media-contention-20260926/`；不提交环境变量/凭据。
- 真机复测证据：`/private/tmp/media-contention-verify-20260926.cvsSA2/`。文字入口只能验证真实下行播放，不能宣称覆盖麦克风唤醒/ASR。
- 实测 session `sess_1790400572044905000_5`，Run `run_69129fa585e2fe3a27172bea917ae3d3`：Quick + Main 共 4 条新增远端 Opus 播放均 completed；实际输出样本数分别为 127360、121600、82880、221440，下行增量 1,659,840 bytes。播放失败增量 0，解码丢帧增量 0，无姿态/presentation fault。
- 该真机样本未触发 writer busy；不能以一次正常播放宣称概率故障已由真机穷尽验证。繁忙分支和取消边界由受控竞争专项覆盖；用户真实语音唤醒复测仍待补。
- 结束后恢复 standby 和原 Gateway 输入模式 false。验证当时代码尚未提交/推送；既有说话摆动仍等待用户确认，不随本批音频修复提交。
