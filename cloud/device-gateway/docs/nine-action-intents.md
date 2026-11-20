# 九类意图协议扩展

输入：认证连接的 presentation 广告、冻结 Run 能力和 SentenceExpression；输出：绑定原始音频句段的 schedule 和原有执行回执。
涉及：robot capability 解析、HTTP 能力快照、phase6 冻结/回执、canonical affective protobuf。
不做：重启部署、修改数据库/认证、启用官方录制、控制真机、解决已知播放批次同步问题。

- 接受 semantic-intents.v3 和 v4；v3 仍只有 AFFIRM/DISAGREE/INQUIRE/GREET，不能通过多报 token 越级开放扩展。
- v4 的 THANK/COMFORT/CELEBRATE 需设备实际声明，才加入 sentence-expression.v1 能力卡；Agent 同时据此裁剪提示词与输出。
- LISTEN/THINK 是本地阶段层意图，按 voice_state + VAD/播放状态触发，不能生成 AUDIO_STARTED cue。canonical enum 中保留目录值，不等于句段执行授权。
- 七类句段意图的显式 NOD/SHAKE_HEAD/TILT_HEAD 约束、屏幕/触角表情、TTL、owner、取消和回执机制不变。
- v4 冻结记录保存原始能力广告，即使没有表情 cue；v3 历史记录重建方式/指纹不变。
- 发布先 Agent/协议和 Gateway，再 Reachy 0.15.0；旧 Gateway 不认识 v4，不能先发布客户端。

验收：GOWORK=off go test ./...；GOWORK=off go vet ./...；TestExtendedIntentFreezeAndReceiptRoundTrip 覆盖七类句段中的扩展、阶段拒绝、缺少 token 拒绝、回执和旧冻结记录；TestExtendedSentenceCapabilityNegotiation 验证版本边界。
源码不包含设备身份/密钥或语音数据。自动测试不证明真机动作已通过。

本机验证时设置 `AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts` 后 Gateway 全测通过；未设置时两个既有字段形状测试会引用旧机器的 `/Users/admin/...` 路径而失败。go vet 通过。canonical 快照由仓库脚本生成并锁定 Agent 提交 e8707eb，校验和测试通过，speech 快照未更改。
