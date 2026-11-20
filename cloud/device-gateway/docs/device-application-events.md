# 独立设备观察与应用事件上报

本协议用于已认证的 AIUI/Reachy 控制 WebSocket，Phase6 `cutover` 模式。
不走 ASR、判停、路由、Quick 或 Main，也不把设备事件伪装成用户话语。
设备只报告观察；Gateway 从认证会话填写 tenant/product/device、工作负载和连接围栏。
应用的动作和参数由发布的 `behavior_contract` 声明，不由设备或 Gateway 选择。

## 协商

设备 hello 的 `capabilities.device_application_events=true` 表示支持。
Gateway 在 connected hello 中返回 `device_application_events=true`；设备同时保存
`control_session_id` 和 `connection_epoch`，未协商或离线时不得声称上报成功。
未声明此能力的旧设备保持原协议和数字连接 token。

## 帧

以下为字段示例，时间戳必须替换为设备真实发生时间，不能直接重放示例：

```json
{
  "action": "device_event",
  "event_id": "dev_unique_uuid",
  "control_session_id": "hello_returned_session",
  "connection_epoch": 1,
  "sequence": 2,
  "event_type": "device.wake",
  "event_version": 1,
  "resource_key": "interaction",
  "attributes": {"source": "keyword"},
  "occurred_unix_ms": 1789564700000,
  "expires_unix_ms": 1789564730000,
  "resources": [{"resource_key": "interaction", "state": "listening"}]
}
```

`device_state` 使用相同观察字段，省略 event_type/event_version/resource_key/attributes。
每帧不超过 8 KiB，资源 1–16 个且 key 唯一，attributes 最多 16 项，单值最多 256 字节。
事件所属 resource_key 必须包含在完整资源快照中。未报告的资源视为未知，不从旧帧补全。
事件 TTL 最长 30 秒，sequence 在本连接递增；重试保持原 ID、sequence、发生/失效时间和帧体。
重连后不得把旧事件改成新连接身份重发。

`device.wake`/`interaction` 是当前 Reachy 的声明，不是 Runtime 的故事机特例。
其他产品可以声明不同的事件、资源和状态；应用策略必须匹配该产品的实际声明。
当前设备入口只接受独立用户/设备观察事件，不接受携带应用目标、任意工具或因果任务的执行回流事件。

## 提交与回执

Gateway 在独立、有界的每会话队列中串行处理观察（容量 16，RPC 总 deadline 4 秒）：

1. 验证连接、时间和帧界限；拒绝设备伪造的身份或额外字段。
2. 读取 Runtime 持久化设备状态，分配单调 source_revision；报告完整观察。
3. 观察提交成功后调用 `SubmitDeviceApplicationEvent`。
4. 只有 Runtime 明确返回 accepted，才返回 accepted ACK。

旧事件重试不覆盖同连接的更新观察。冲突、过期和旧连接失败关闭，不绕过状态围栏。
Runtime 使用 MySQL 去重、匹配资源所有权和已绑定应用规则，提交事件与任务后以 Redis 唤醒 Worker。
入口和独立 Worker 都需要开启 `AGENT_RUNTIME_APPLICATION_EVENTS_ENABLED=true`。

更新 canonical protobuf 后可执行
`bash scripts/sync-phase6-contracts.sh /path/to/agent-contracts`，再运行 Gateway 测试。
脚本校验 canonical 来源已提交，以 protoc 重建导入路径正确的 Go wire snapshots 和 checksum lock；
不会修改 canonical 源码或另行拥有的语音服务快照。

```json
{
  "action": "device_event_ack",
  "event_id": "dev_unique_uuid",
  "control_session_id": "hello_returned_session",
  "connection_epoch": 1,
  "accepted": true,
  "duplicate": false,
  "task_ids": ["matched_runtime_event_task"],
  "retryable": false
}
```

accepted 仅表示事件已持久化，**不表示应用暂停成功或音响已停止**。
task_ids 为空表示没有匹配的已绑定规则，不是自动暂停成功。
拒绝回执包含 reason_code；QUEUE_FULL/暂时不可用可重试，过期/旧连接/非法帧不可重新赋权重试。
应用动作结果通过 `GetApplicationEventTask` 和 Activity 的关联回执查询；物理效果另验设备 applied 回执。

## 接入验收

- 固件自己的输出播放时避免自身提示音触发 KWS；活跃会话仍可检测再次唤醒。
- 首次唤醒前的麦克风帧保持本地，不能因新增检测上传唤醒前音频。
- Reachy 状态心跳每 15 秒刷新 30 秒观察有效期；事件收件状态与心跳回执分开。
- 应用开始并取得资源所有权后，Runtime 从固定版本的 behavior_contract 自动绑定策略；结束/失去所有权后退役。
- 若当前发布协议没有 event_policies，不能把仅收到 wake 或 readiness 通过称为闭环。
- 分别记录设备发出 → Runtime 提交 → 匹配任务 → 应用动作关联回执 → 物理效果，不能合并成一个“成功”。

## 唤醒后的语音准入

通过当前鉴权 Control 连接验证且成功进入有界队列的 `device.wake@1`，
同时建立仅用于回应判断的一次性注意力凭证，不等待 Runtime 落库或应用暂停任务。
这不是工具授权；不会绕过 Main 的工具选择、能力授权和参数校验，也不改变事件 ACK 的持久化含义。

关键词唤醒可附带 `attributes: {"source":"keyword", "wake_word":"设备实际配置的关键词"}`。
这个可选字段使本地离线关键词在在线角色别名缺失/不同的时候仍能识别为独立呼语；
它不更改在线角色身份，也不能把含有请求正文的句子丢弃。
已验证的关键词称呼在当前鉴权连接内继续作为回应判断的别名：一次性凭证消费或过期
不应删除这个称呼。它同时进入 FastDecide 的 target_aliases，并使用已有显式呼语识别，
不延长注意力凭证、不会使无称呼的后续输入自动准入。旧连接称呼不能跨重连复用，
新连接要重新收到合法关键词事件；非关键词唤醒不清除本连接已知称呼。

独立唤醒词不会消耗凭证，随后第一条有效语音指令以 `DEVICE_WAKE_COMMAND` 准入。
有效期不得超出事件声明和 Gateway 的 30 秒协议上限；消费后保留事件 ID/sequence 防重放。
重连、过期、唤醒前排队的 ASR、旧音频代次及明确非主人的输入不能使用该凭证。
后续环境语音继续使用原回应判断，不永久关闭拒识，也不按故事名称或人设名字写特例。
