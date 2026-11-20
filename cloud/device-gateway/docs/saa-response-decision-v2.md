# V2 回答判定：SAA / FastDecide 可切换试验

## 本次边界

实现位于正在运行的 V2 Gateway 工作树，入口是 `phase6_*`，不是旧 AgentService 的兼容接口。Runtime 仍只接收语义判停后的完整文本。没有修改固件、ASR、EasyTurn、语义判停策略或设备状态机。

## 数据流

1. Gateway 收到 16 kHz 单声道 PCM16，同时送 Speech Identity 和有界 SAA 旁路队列。旁路网络失败、队列满不会阻塞主音频通道。
2. SAA 云端连接使用官方 broker；每 100 ms 发送音频。仅观察 prediction，不使用其 interrupt / turnReady 操作主对话。
3. 本轮完整文本被准许提交时，立即读取已收到且与 ASR 词时间范围重叠的 SAA 证据，不等新结果。语义拼句会合并同一流的音频范围；跨流或范围缺失则放行并记录原因。
4. 判定与 Runtime 提交并行。首次唤醒正文、开头称呼/别名命中直接放行。其余本轮以时长多数汇总 `display_class`：1 → SILENT，2 → SPEAK。0 是没有人声证据，不映射成业务 SILENT。证据不足、平票、预热、失效均 SPEAK。
5. RuntimeAccepted 返回真实 RunID 和 generation 后，Gateway 应用结果。SILENT 调用 canonical CancelRuntimeTurn，不转发本轮 TTS、表情及设备工具请求；正常记录取消终态，不更新收音/连接状态。取消失败则该轮失败关闭输出，不伪造成功，也不永久等待。
6. 沉默反馈走 V2 已有的有界 presentation 队列。仅设备明确上报 `ls.built_in.present_feedback` 和 `ACKNOWLEDGED_SILENCE` 能力时执行；不支持的设备记录降级，不硬编码 Reachy 动作。反馈失败不改变已记录的 Agent 终态。

该开关不是 Runtime 服务内部的所有云端副作用防火墙。Runtime 已经提交，因此服务端工具/记忆工作可能已开始；本次不重写 Runtime 的业务工具策略。

## 上下文

Gateway 独立保存最多 16 条判定上下文，包含已提交的完整用户句（包括 SILENT 句）和成功交付到输出处理器的助手文本；不替代 Runtime 的持久化聊天上下文。一个助手回答的多个音频文本段合成一条。该缓存随设备会话/唤醒上下文重新建立，重启不持久化。

SAA 本身只接收音频，不接收这 16 条文本。FastDecide 模式才发送 `target_speaker`、`target_aliases`、`turns`，不发送 api_version。FastDecide 超时 800 ms，失败放行；当前说话人缺失按临时 OWNER 策略处理。
FastDecide 模式还会在同一判定上下文内保存最近一次成功结果，并在下一次请求中作为可选 `choice` 发送。纯“嗯/啊/哦”及其标点、重复组合由 FastDecide 根据该 `choice` 继承结果；Gateway 不在上游跳过这类文本，带实际语义的短反馈仍走正常判定。

## 默认策略（2026-09-15）

V2 Gateway 现在默认启用 FastDecide，地址沿用 V1 默认配置：
`http://8.163.55.65:21783/context-turn-taking/v1/fast-decide`。
不需要新增环境变量。这两个参数以代码默认值为基础，环境变量可显式覆盖。
已有 `DEVICE_GATEWAY_RESPONSE_DECISION_PROVIDER=saa` 覆盖项须移除，才能采用新默认值。
提交源码后须构建并部署新镜像/二进制，再重启 Gateway；仅重启旧镜像不改变默认值。
仅处理回答判定，不修改 Reachy、Runtime、唤醒首轮/别名直接回答或调用失败放行的规则。

## 显式选择 SAA 和回滚

使用 V2 `.local-run/v2/gateway.env`（已被 Git 忽略），不要把密钥提交到代码：

```dotenv
DEVICE_GATEWAY_RESPONSE_DECISION_PROVIDER=saa
DEVICE_GATEWAY_SAA_BROKER=https://broker.attentionlabs.ai
SAA_API_KEY=<通过本地私有配置注入>
```

切回默认 FastDecide：移除 provider 和 endpoint 覆盖项，或显式设置 provider 为 `fastdecide`；默认使用上述 V1 地址。需要其他服务时再指定完整 endpoint。

设置 provider 为 `disabled` 可恢复接入前 V2 不做该回答判定的行为。默认不启用第三方音频传输；没有 Key 时启用 SAA 会在启动校验时报错，不静默忽略配置。

## 日志

```bash
tail -n 1000 -F /Users/xumoli/AndroidStudioProjects/agent-split-temp/.local-run/v2/gateway.log \
  | grep --line-buffered 'SAA_TRACE' \
  | grep --line-buffered '<device_id>'
```

- connected / warmup_complete：音频旁路连接、预热完成。
- prediction：逐段 0/1/2；不是最终回答开关。
- decision：最终 `should_speak`、reason、完整 text、evidence。
- RESPONSE_DECISION_TRACE：实际取消和禁止输出。
- FAST_DECIDE_TRACE：只在选择 FastDecide 时出现。

## 验证与限制（2026-09-14）

- Gateway 全量 Go tests、go vet 通过（契约目录使用 AGENT_CONTRACTS_ROOT 指定）。
- SAA / 回答判定相关测试 race 重复 10 次通过；包括 1000 轮无证据放行、缓存上限、16 条历史保留、首轮/别名、HTTP 失败、真实 gRPC 取消精确 generation、取消失败无音频。
- V2 包对官方云端合成中文音频实测通过：汇总 class=2，14 个有效样本中 12 个为 device，2 个为 human。
- 新连接实测预热约 14 秒，期间放行。
- 厂商 prediction 无音频时间戳，本版采用“已发送音频水位”估计对齐，不声称逐词精确，也不能据此保证多人切换的准确率。需真机对话验证。
- make scan / codegraph-sync 缺少本机 ast-grep / codegraph，未通过这些工具门禁。统一 diagnose 报告位于根工作区 agent-eval/.local-run/saa-v2-diagnosis.md；不等价于真机端到端验收。

本版是可切回的本地试验，不是所有机型、声学环境的正式效果验收。
