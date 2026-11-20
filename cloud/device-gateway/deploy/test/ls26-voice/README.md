# test 环境 LS26 语音配置

2026-10-10：跳过 FastDecide 回应判定，暂时使用 ASR＋AudioVAD 作为播放打断路径。仅修改 Device Gateway 的三个环境变量，复用原镜像；不修改 Runtime、数据库、固件或产品配置。

| 环境变量 | 当前配置 |
| --- | --- |
| `DEVICE_GATEWAY_RESPONSE_DECISION_PROVIDER` | `disabled` |
| `DEVICE_GATEWAY_EASY_TURN_V2_URL` | 空字符串 |
| `DEVICE_GATEWAY_AUDIO_VAD_URL` | `http://turn-detector-service.test.svc.cluster.local` |

FastDecide 跳过后，本层默认放行回应；ASR、唤醒/会话状态及 Runtime 仍决定最终是否有回复。原 `DEVICE_GATEWAY_FAST_DECIDE_ENDPOINT` 保持不变，恢复时无需重新填写。

原 Easy-Turn 服务 `ws://172.19.217.59:19621/easy-turn/v2/realtime` 连接超时。此配置启用已有的备用路径，并不代表 Easy-Turn 服务已经恢复。AudioVAD 使用 test 集群内 Turn Detector 的 Silero 模型，Gateway 会拼接 `/audio/vad/ws`，按 16 kHz 单声道 PCM 协议调用。

当前 V2 语音链路在 ASR 识别并接纳新输入后，通过 `supersedePhase6ForNewInput` 停止旧播报并处理新问题，保留播放代次隔离。AudioVAD 提供流式讲话检测及语音活动证据。此次实机日志的停止原因是 `NEW_SPEECH_SUPERSEDES_TURN`，不能据此宣称 Easy-Turn 模型的提前打断已恢复。原模型实时判定仍需要可访问的 Easy-Turn 服务。

Easy-Turn 地址非空时拥有其播放打断控制权。此配置清空失效地址并接入 AudioVAD；当前 ConfigMap 没有设置 `easy_turn_v2_url`。以后若在配置文件增加此值，环境变量空字符串不能覆盖它，需要同步移除配置文件值。

## 应用与恢复

以下命令从仓库根目录执行，明确限制到当前 ACK 集群的 `test` 命名空间。任何切换都会重启 Gateway，设备将短暂重连。

```bash
kubectl --kubeconfig /Users/wyg/.kube/lifelike-dev-ack.yaml --context 206120986962036105-c5e4af67ae52f413d8f875b0a354278e6 -n test patch deployment device-gateway --type=strategic --patch-file deploy/test/ls26-voice/skip-fastdecide-enable-audiovad.patch.json
kubectl --kubeconfig /Users/wyg/.kube/lifelike-dev-ack.yaml --context 206120986962036105-c5e4af67ae52f413d8f875b0a354278e6 -n test rollout status deployment/device-gateway --timeout=120s
```

- `restore-fastdecide.patch.json`：只恢复 FastDecide 判定，保留 AudioVAD 备用打断。
- `restore-easy-turn.patch.json`：只恢复原 Easy-Turn 地址并移除此次新增的 AudioVAD 地址，保留 FastDecide 跳过配置。
- `restore-original.patch.json`：完整恢复这三个变量的变更前状态。

恢复时，将应用命令的补丁文件替换为对应恢复文件，并检查 rollout。恢复 Easy-Turn 前，应从集群确认原服务已恢复或把补丁中的地址更新为经过验证的新地址；否则会回到原来的打断超时状态。恢复 FastDecide 前也应验证服务地址；服务不可用时原代码会等待判定超时后默认放行。

## 验证

配置验证：Gateway rollout 和 `/healthz` 成功；镜像及其余 Deployment 配置、ConfigMap 保持不变；完整恢复补丁通过服务端 dry-run，并还原三个变量的原始值。

真实 AudioVAD WebSocket 验证：静音未产生讲话判定，中文合成语音产生稳定讲话证据，返回字段匹配 Gateway 协议。相关 Gateway 配置及 ASR/VAD、播放窗口、接管与 FastDecide 失败放行回归通过。HTTP API 回归使用 `CGO_ENABLED=0`，不验证 Opus 编解码；线上继续使用原镜像。

实机验收需要另外确认正常完整回复，以及播报中说“停一下，我想了解售后服务”时停止旧播报并回答新问题。配置就绪及模型接口通过不能代替实机验收。

变更前完整对象快照、模型接口验证和实机日志保存在工作区 `.local-run/ls26-voice-config-20261010/`。完整对象及原始日志可能包含敏感内容，不提交到 Git。
