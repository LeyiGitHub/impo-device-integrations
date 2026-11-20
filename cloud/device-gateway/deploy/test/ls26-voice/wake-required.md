# LS26 每轮明确唤醒准入

目标环境：当前 ACK 的 `test`；初始设备范围仅 `f17c0a1a033ed4ad`。默认关闭。

`DEVICE_GATEWAY_WAKE_REQUIRED_DEVICE_IDS` 是逗号分隔的设备 ID 清单。只作用于 V2 AIUI 语音准入；其它设备、浏览器文本聊天不启用。保持 FastDecide `disabled`、Easy-Turn 地址为空及现有 AudioVAD 地址。

关键词或按键真实唤醒由 LS26 在 Control 上发送 `wake_attention`，含当前 `control_session_id`、`connection_epoch`、递增 `sequence`、唯一 `id`、`source`（keyword/button）、`wake_word` 和 `occurred_unix_ms`。Gateway 校验连接、时间、重放，最多授予 30 秒且单次消费。此通知独立于 Runtime 业务事件，不触发业务工具。

普通 START、VAD、控制/媒体重连不会授予唤醒。固件自动重开会话的 `wake_source` 为 NULL；只在真实唤醒处理器赋值。云端开始上行音频前先排队发送通知。当地唤醒词已经在 ASR 中时，保留严格前缀呼叫兜底；中间提及或泛称不作为唤醒。单独呼叫唤醒词不创建 Runtime 问题。

每次唤醒授权一个逻辑问题。首个 partial 绑定准入，同一问题在首次音频输出前的 ASR 修订、EOU 分句可继续；分句集合最多 16 个 ID。背景 partial/final/correction 在输入预算、语义回溯、Runtime 请求、旧播放 STOP 前被拦住。回答已经发声后，下一问题需新唤醒。

“停一下”等完整停止命令由已有控制路径直接停止播放，无语音确认；停止会撤销未使用的唤醒资格。新唤醒＋新问题会接管旧播放。新问题的 partial 不受旧回答的输出提交状态阻挡。

目标设备的完整停止命令也覆盖云端生成已完成、设备仍播放缓存音频的尾段；即使旧播放窗口已关闭，也发送带 generation 的停止并清理排队音频。问题已提交后，新 utterance ID 需要再次唤醒；只有尚未提交的 EOU 暂存分句可以合并。

## 发布顺序

1. 从已提交的干净 Gateway dev_v2 构建 Linux AMD64 镜像（CGO＋libopus），只用 kubectl set image 更新 test/device-gateway 的 gateway 容器，保持 ConfigMap、Secret 和其余 env。
2. 编译配套 LS26 固件，仅写目标设备 App `/RAW/NAND/600000`；准备上一版 App 回滚。
3. 确认新固件能上报真实唤醒后，战略补丁应用 `enable-wake-required.patch.json`。这是独立的 Deployment env 配置变更，会重启 Gateway。没有 ConfigMap/Secret 变更。
4. 验证背景不回答/不打断、明确唤醒正常答、一问一轮、单独停止、新唤醒接管及重连不授权。

## 开关与回滚

```bash
kubectl --kubeconfig /Users/wyg/.kube/lifelike-dev-ack.yaml --context 206120986962036105-c5e4af67ae52f413d8f875b0a354278e6 -n test patch deployment device-gateway --type=strategic --patch-file deploy/test/ls26-voice/disable-wake-required.patch.json
```

开关关闭只恢复原语音准入，不恢复 FastDecide 或失效的 Easy-Turn 服务。整体回滚时，先关闭开关，再恢复发布前的 Gateway 镜像；需要固件回滚时只恢复上一版 App。实际镜像、固件 SHA256、日志及部署对象快照记录在私有 `.local-run/ls26-wake-gate-20261010/`，不要提交原始日志和敏感快照。

## 验证范围

单元及回归验证背景语音不创建问题、不取消旧播放，唤醒单次/过期/重放/重连隔离，ASR 分句修订，新唤醒期间旧输出隔离，停止撤销资格及其它设备不受影响。源码通过不等于实机验收；实机结果另记录于私有结果文件。
