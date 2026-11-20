# 设备影子机制设计

本文定义设备端与服务端之间的 `device_shadow` 业务 JSON 扩展，用于让服务端维护一份设备属性、运行状态和可写 Setting 能力的拷贝。服务端可以基于这份拷贝快速读取设备状态，并在写 Setting 前完成能力表预校验，从而提高用户请求的响应速度。

## 1. 目标和边界

设备影子机制的目标：

- 服务端维护设备端 `reported` 状态的近实时拷贝。
- 服务端写 Setting 时先写 `desired` 期望值，设备应用后回报 `desired_result`。
- 服务端基于 `capabilities.settings` 做快速失败，不支持或参数非法时不等待固件端。
- 固件端保留最终校验，防止服务端缓存过期、固件升级或硬件能力变化导致误写。

不属于设备影子机制的内容：

- 不替代现有 `listen`、`tts`、`stt`、`llm` 语音会话消息。
- 不替代 MCP 工具调用；MCP 仍用于低频工具调用、复杂能力调用和兼容路径。
- 不承载音频二进制数据。

## 2. 核心概念

| 名称 | 含义 |
| --- | --- |
| `reported` | 设备实际上报的当前状态和已生效 Setting。 |
| `desired` | 服务端期望设备应用的 Setting。 |
| `capabilities.settings` | 设备上报的可写 Setting 能力表，用于服务端预校验和快速失败。 |
| `reported_version` | 服务端和设备用于跟踪 `reported` 更新顺序的版本号。 |
| `desired_version` | 服务端用于跟踪 Setting 写入请求的版本号。 |
| `seq` | 设备上行报文单调递增序号，用于检测丢包和乱序。 |
| `stale` | 服务端缓存已过期，不能再当作实时状态使用。 |

## 3. 通道和握手

设备影子同步走 JSON 控制通道。MQTT 场景下复用现有 MQTT JSON 通道；WebSocket 场景下复用现有 WebSocket 文本通道。

当前固件实现中，ESP Mobile Bridge 会在空闲态尽量保持 WebSocket 控制通道；普通云端 WebSocket 仍复用现有音频/文本连接，设备影子会在通道可用时同步。若后续要求普通云端 WebSocket 严格做到控制通道常驻、音频通道独立开关，需要单独升级协议层。

MQTT 固件会在 MQTT 连接建立后发送带 `features.device_shadow=1` 的 `hello`。为兼容现有语音链路，服务端可以继续返回 `transport: "udp"` 和 `udp` 音频参数，并在同一个 `hello` 中附加 `shadow_config`；也可以返回仅用于控制面的 `transport: "mqtt"` 与 `shadow_config`。

握手时设备在 `hello.features` 中声明支持设备影子：

```json
{
  "type": "hello",
  "version": 1,
  "features": {
    "mcp": true,
    "device_shadow": 1
  },
  "transport": "websocket",
  "audio_params": {
    "format": "opus",
    "sample_rate": 16000,
    "channels": 1,
    "frame_duration": 60
  }
}
```

服务端返回 `shadow_config`，用于告诉设备心跳和过期策略：

```json
{
  "type": "hello",
  "transport": "websocket",
  "session_id": "session-xxx",
  "shadow_config": {
    "heartbeat_interval_ms": 30000,
    "stale_after_ms": 90000
  }
}
```

## 4. 通用报文外壳

所有设备影子报文使用统一外壳：

```json
{
  "type": "device_shadow",
  "schema_version": 1,
  "op": "snapshot",
  "session_id": "session-xxx",
  "message_id": "dev:boot123:42",
  "correlation_id": "srv:abc:7",
  "timestamp_ms": 1710000000000,
  "uptime_ms": 386120,
  "seq": 42
}
```

字段约定：

| 字段 | 方向 | 说明 |
| --- | --- | --- |
| `type` | 双向 | 固定为 `device_shadow`。 |
| `schema_version` | 双向 | 当前固定为 `1`。 |
| `op` | 双向 | 操作类型。 |
| `session_id` | 双向 | 复用现有会话 ID；控制通道未拿到 session 前可省略。 |
| `message_id` | 双向 | 发送方生成的唯一消息 ID。 |
| `correlation_id` | 双向 | 响应类报文引用原始 `message_id`。 |
| `timestamp_ms` | 双向 | 设备或服务端时间戳。设备时间未同步时可省略。 |
| `uptime_ms` | 设备上行 | 设备启动后的毫秒数。 |
| `seq` | 设备上行 | 设备上行单调递增序号。 |

`op` 枚举：

| `op` | 方向 | 作用 |
| --- | --- | --- |
| `snapshot` | 设备到服务端 | 全量同步身份、能力、状态和 Setting。 |
| `patch` | 设备到服务端 | 增量同步变化字段。 |
| `heartbeat` | 设备到服务端 | 维持在线状态，刷新缓存新鲜度。 |
| `desired` | 服务端到设备 | 下发期望 Setting。 |
| `desired_result` | 设备到服务端 | 回报 Setting 应用结果。 |
| `sync_request` | 服务端到设备 | 要求设备重新发送全量快照。 |
| `ack` | 双向 | 确认已接收关键报文。 |

## 5. 设备上行同步

### 5.1 全量 Snapshot

设备启动、重连、收到 `sync_request` 或服务端发现版本缺口时发送 `snapshot`。

```json
{
  "type": "device_shadow",
  "schema_version": 1,
  "op": "snapshot",
  "session_id": "session-xxx",
  "message_id": "dev:boot123:1",
  "seq": 1,
  "uptime_ms": 12000,
  "reported_version": 1,
  "identity": {
    "uuid": "device-uuid",
    "mac": "aa:bb:cc:dd:ee:ff",
    "board": {
      "type": "esp-vocat",
      "name": "ESP-VoCat"
    },
    "firmware": {
      "version": "2.2.6",
      "language": "zh-CN"
    }
  },
  "capabilities": {
    "device_shadow": 1,
    "settings": {
      "audio_speaker.volume": {
        "mcp_name": "self.audio_speaker.set_volume",
        "writable": true,
        "type": "integer",
        "min": 0,
        "max": 100
      },
      "screen.brightness": {
        "mcp_name": "self.screen.set_brightness",
        "writable": true,
        "type": "integer",
        "min": 0,
        "max": 100
      },
      "screen.theme": {
        "mcp_name": "self.screen.set_theme",
        "writable": true,
        "type": "string",
        "enum": ["light", "dark"]
      },
      "wake_word": {
        "mcp_name": "self.wake_word.set",
        "writable": true,
        "type": "object",
        "properties": {
          "text": {
            "type": "string"
          },
          "command": {
            "type": "string"
          },
          "threshold": {
            "type": "integer",
            "min": 1,
            "max": 99
          }
        },
        "required": ["text", "command"]
      }
    }
  },
  "reported": {
    "state": {
      "device": "idle",
      "audio_channel": "closed",
      "listening_mode": "auto",
      "voice_detected": false,
      "wake_word_running": true
    },
    "properties": {
      "battery": {
        "level": 86,
        "charging": true
      },
      "network": {
        "type": "wifi",
        "ssid": "Home",
        "signal": "strong",
        "rssi": -52
      },
      "chip": {
        "temperature": 42.5
      }
    },
    "settings": {
      "audio_speaker": {
        "volume": 70
      },
      "screen": {
        "brightness": 75,
        "theme": "dark"
      },
      "wake_word": {
        "text": "小土豆",
        "command": "xiao tu dou",
        "threshold": 20
      }
    }
  }
}
```

服务端收到后应保存：

- `identity`：设备身份和固件信息。
- `capabilities`：设备能力表，尤其是 `capabilities.settings`。
- `reported`：当前实际状态。
- `reported_version`、`seq`、服务端接收时间和过期时间。

### 5.2 增量 Patch

设备本地状态或 Setting 变化时发送 `patch`。合并规则使用 JSON Merge Patch：对象递归合并，缺失字段表示不变，`null` 表示清除字段，数组整体替换。

```json
{
  "type": "device_shadow",
  "schema_version": 1,
  "op": "patch",
  "session_id": "session-xxx",
  "message_id": "dev:boot123:18",
  "seq": 18,
  "uptime_ms": 988000,
  "reported_version": 6,
  "reason": "changed",
  "reported": {
    "state": {
      "device": "speaking",
      "audio_channel": "open"
    },
    "settings": {
      "audio_speaker": {
        "volume": 60
      }
    }
  }
}
```

### 5.3 Heartbeat

设备周期性发送轻量心跳，用于维持在线状态和刷新缓存新鲜度。心跳不要求携带全量字段。

```json
{
  "type": "device_shadow",
  "schema_version": 1,
  "op": "heartbeat",
  "session_id": "session-xxx",
  "message_id": "dev:boot123:31",
  "seq": 31,
  "uptime_ms": 1800000,
  "reported_version": 6,
  "heartbeat_interval_ms": 30000,
  "stale_after_ms": 90000,
  "state": {
    "device": "idle",
    "audio_channel": "closed"
  },
  "summary": {
    "battery": {
      "level": 84,
      "charging": true
    },
    "network": {
      "signal": "strong",
      "rssi": -55
    }
  }
}
```

服务端超过 `stale_after_ms` 未收到任何设备影子上行报文时，应将缓存标记为 `stale` 或 `offline`。

## 6. 生命周期流程

```mermaid
sequenceDiagram
    participant FW as "固件端"
    participant SV as "服务端"
    participant SH as "设备影子存储"
    participant Biz as "业务/智能体服务"

    FW->>FW: 启动、联网、激活完成
    FW->>SV: 建立或恢复 JSON 控制通道
    FW->>SV: hello(features.device_shadow=1)
    SV-->>FW: hello(session_id, shadow_config)

    FW->>SV: device_shadow snapshot(identity + capabilities + reported)
    SV->>SH: 创建或覆盖设备影子
    SV-->>FW: device_shadow ack(reported_version)

    loop 在线期间
        FW->>SV: device_shadow heartbeat(seq, reported_version, summary)
        SV->>SH: 刷新 online/fresh 状态

        FW->>SV: device_shadow patch(reported changed)
        SV->>SH: 合并 reported 增量
    end

    Biz->>SH: 读取设备属性或状态
    SH-->>Biz: 返回 reported + fresh/stale 标记
```

设备影子状态机：

```mermaid
stateDiagram-v2
    [*] --> Offline
    Offline --> Connecting: 控制通道建立中
    Connecting --> Syncing: hello 完成
    Syncing --> OnlineFresh: 收到 snapshot 并 ack

    OnlineFresh --> OnlineFresh: heartbeat / patch 正常
    OnlineFresh --> Stale: 超过 stale_after_ms 未收到上行
    Stale --> Syncing: 服务端发送 sync_request
    Syncing --> OnlineFresh: 收到 snapshot

    OnlineFresh --> Offline: 控制通道断开
    Stale --> Offline: 断开或超时
    Offline --> Connecting: 网络恢复 / 重连
```

## 7. 服务端读取设备状态

服务端读取属性时应直接读取设备影子存储。

读取结果必须携带新鲜度：

```json
{
  "freshness": "fresh",
  "received_at_ms": 1710000000123,
  "stale_after_ms": 90000,
  "reported_version": 6,
  "reported": {
    "properties": {
      "battery": {
        "level": 84,
        "charging": true
      }
    }
  }
}
```

读取规则：

- `fresh`：可以作为当前状态回答用户。
- `stale`：可以回答“上次在线时的状态”，不能表达为实时状态。
- `offline`：设备不在线；若无可用缓存，应返回无法获取。

## 8. 服务端写 Setting 与快速失败

服务端写 Setting 前必须读取 `capabilities.settings` 做预校验。明确不支持或参数非法时，服务端立即失败，不创建 `desired`，不下发设备。

### 8.1 写 Setting 决策流程

```mermaid
flowchart TD
    A["用户/业务请求写 Setting"] --> B["服务端读取设备影子"]
    B --> C{"设备影子是否存在？"}

    C -- "不存在" --> C1["返回无法确认设备能力，提示设备未同步"]
    C -- "存在" --> D{"能力表是否存在且未过期？"}

    D -- "不存在或已过期" --> D1{"设备是否在线？"}
    D1 -- "在线" --> D2["发送 sync_request 刷新能力表"]
    D2 --> B
    D1 -- "离线" --> D3["返回无法确认设备能力，或进入离线待确认策略"]

    D -- "存在且未过期" --> E{"Setting 路径是否支持写入？"}
    E -- "不支持" --> E1["快速失败：unsupported_path"]
    E -- "支持" --> F{"类型、值域、枚举是否合法？"}

    F -- "不合法" --> F1["快速失败：invalid_type / out_of_range / invalid_value"]
    F -- "合法" --> G{"设备是否在线？"}

    G -- "在线" --> H["写入 desired pending"]
    H --> I["下发 device_shadow desired"]
    I --> J["等待固件端 desired_result"]

    G -- "离线" --> K{"产品是否允许离线期望值？"}
    K -- "允许" --> K1["写入 desired pending_offline，设备上线后下发"]
    K -- "不允许" --> K2["返回设备离线，暂不能应用"]
```

### 8.2 快速失败时序

```mermaid
sequenceDiagram
    participant User as "用户"
    participant Biz as "业务/智能体服务"
    participant SH as "设备影子存储"

    User->>Biz: 设置设备不支持的配置项
    Biz->>SH: 查询 capabilities.settings
    SH-->>Biz: 返回能力表
    Biz->>Biz: 路径不存在或 writable=false
    Biz-->>User: 立即失败：该设备不支持此设置

    Note over Biz,SH: 此流程不下发 desired，也不等待固件端响应
```

快速失败映射：

| 场景 | 服务端错误码 | 是否下发设备 |
| --- | --- | --- |
| Setting 路径不存在 | `unsupported_path` | 否 |
| `writable=false` | `unsupported_path` | 否 |
| 值类型不匹配 | `invalid_type` | 否 |
| 数值小于 `min` 或大于 `max` | `out_of_range` | 否 |
| 值不在 `enum` 中 | `invalid_value` | 否 |
| 能力表缺失或过期 | `capability_unknown` | 否，优先 `sync_request` |

### 8.3 Desired 下发

预校验通过后，服务端写入 `desired` 并下发设备。

```json
{
  "type": "device_shadow",
  "schema_version": 1,
  "op": "desired",
  "session_id": "session-xxx",
  "message_id": "srv:device-uuid:7",
  "desired_version": 7,
  "apply_mode": "atomic",
  "settings": {
    "audio_speaker": {
      "volume": 60
    },
    "screen": {
      "brightness": 50,
      "theme": "light"
    }
  }
}
```

写入规则：

- `desired_version` 由服务端按设备维度单调递增。
- `apply_mode` v1 固定为 `atomic`，任一字段验证失败则全部不应用。
- `schema_version` v1 必须为 `1`；固件端会拒绝非 v1 的 `desired`。
- `capabilities.settings` 中每个可写 capability 必须通过 `mcp_name` 指向一个本地 MCP tool；固件端实际应用 Setting 时调用该 MCP tool。
- 服务端只能写 `settings`，不能通过 `desired` 写 `identity`、`state` 或 `properties`。
- 设备已处理相同或更旧的 `desired_version` 时，返回 `ignored`。

### 8.4 Desired Result

设备处理 `desired` 后必须返回结果，并携带实际生效值。

```json
{
  "type": "device_shadow",
  "schema_version": 1,
  "op": "desired_result",
  "session_id": "session-xxx",
  "message_id": "dev:boot123:32",
  "correlation_id": "srv:device-uuid:7",
  "seq": 32,
  "uptime_ms": 1810000,
  "desired_version": 7,
  "reported_version": 7,
  "status": "applied",
  "reported": {
    "settings": {
      "audio_speaker": {
        "volume": 60
      },
      "screen": {
        "brightness": 50,
        "theme": "light"
      }
    }
  }
}
```

失败示例：

```json
{
  "type": "device_shadow",
  "schema_version": 1,
  "op": "desired_result",
  "message_id": "dev:boot123:33",
  "correlation_id": "srv:device-uuid:8",
  "seq": 33,
  "uptime_ms": 1820000,
  "desired_version": 8,
  "status": "rejected",
  "errors": [
    {
      "path": "screen.theme",
      "code": "invalid_value",
      "message": "theme is not registered"
    }
  ]
}
```

`status` 枚举：

| `status` | 含义 |
| --- | --- |
| `applied` | 已应用成功。 |
| `rejected` | 固件端拒绝应用。 |
| `ignored` | 请求版本过旧或重复，设备未重复执行。 |

错误码：

| 错误码 | 含义 |
| --- | --- |
| `unsupported_path` | 设备不支持该 Setting 路径。 |
| `invalid_type` | 类型不匹配。 |
| `out_of_range` | 数值超出范围。 |
| `invalid_value` | 值非法或不在枚举中。 |
| `stale_version` | `desired_version` 过旧。 |
| `busy` | 设备当前忙，暂不可应用。 |
| `internal_error` | 固件端内部错误。 |

### 8.5 正常写入时序

```mermaid
sequenceDiagram
    participant User as "用户"
    participant Biz as "业务/智能体服务"
    participant SH as "设备影子存储"
    participant SV as "服务端连接层"
    participant FW as "固件端"

    User->>Biz: 设置音量为 60
    Biz->>SH: 查询 capabilities.settings
    SH-->>Biz: audio_speaker.volume 支持 integer 0..100
    Biz->>SH: 写入 desired_version=7, status=pending

    SV->>FW: device_shadow desired(desired_version=7, volume=60)
    FW->>FW: 再次校验并应用
    FW->>SV: desired_result(applied, reported volume=60)

    SV->>SH: 更新 desired=applied
    SV->>SH: 合并 reported.settings
    Biz-->>User: 设置已生效
```

### 8.6 固件端兜底拒绝

```mermaid
sequenceDiagram
    participant Biz as "业务/智能体服务"
    participant SH as "设备影子存储"
    participant SV as "服务端连接层"
    participant FW as "固件端"

    Biz->>SH: 预校验通过，写入 desired pending
    SV->>FW: device_shadow desired
    FW->>FW: 固件端发现当前不可应用或能力变化
    FW->>SV: desired_result(rejected, errors)
    SV->>SH: 标记 desired=failed
    SV->>SH: 记录错误，并触发 sync_request 或等待下次 snapshot
    SH-->>Biz: 返回固件端拒绝原因
```

固件端兜底拒绝后，服务端处理规则：

- `unsupported_path`：刷新设备能力表，避免继续误判。
- `invalid_type`、`out_of_range`、`invalid_value`：检查服务端预校验逻辑是否和能力表不一致。
- `busy`：保留或重试 pending desired，具体重试策略由服务端控制。
- `internal_error`：标记本次 desired 失败，并把错误暴露给业务层。

## 9. 重同步和异常恢复

服务端在以下情况发送 `sync_request`：

- 首次连接后没有收到 `snapshot`。
- `seq` 跳变或 `reported_version` 缺口。
- `capabilities.settings` 缺失或过期，但设备在线。
- 固件端返回 `unsupported_path`，说明服务端能力表可能过期。
- 运维或调试需要刷新设备全量状态。

```json
{
  "type": "device_shadow",
  "schema_version": 1,
  "op": "sync_request",
  "session_id": "session-xxx",
  "message_id": "srv:device-uuid:9",
  "scope": ["identity", "capabilities", "reported"]
}
```

```mermaid
sequenceDiagram
    participant SV as "服务端"
    participant SH as "设备影子存储"
    participant FW as "固件端"

    SV->>SH: 检测 seq 跳变、版本缺口或缓存缺失
    SV->>FW: device_shadow sync_request(scope=["identity","capabilities","reported"])
    FW->>SV: device_shadow snapshot(correlation_id=sync_request)
    SV->>SH: 用 snapshot 修复影子拷贝
    SV-->>FW: ack(reported_version)
```

## 10. 固件端职责

固件端需要实现：

- 在 `hello.features` 中声明 `device_shadow` 支持。
- 在启动、重连和收到 `sync_request` 时发送 `snapshot`。
- 在设备状态或固件可感知的 Setting 变化时发送 `patch`；电量、网络等摘要属性可通过 `heartbeat.summary` 或下一次 `snapshot` 刷新。
- 按服务端 `shadow_config` 或默认 30 秒发送 `heartbeat`。
- 对所有 `desired` 执行路径、类型、值域和运行态校验。
- 返回 `desired_result`，并在成功时携带实际生效的 `reported.settings`。
- 对重复或过旧 `desired_version` 返回 `ignored`，避免重复执行副作用。

## 11. 服务端职责

服务端需要实现：

- 持久化或缓存设备影子：`identity`、`capabilities`、`reported`、`desired`、版本号和新鲜度。
- 读取设备状态时返回 `fresh/stale/offline` 状态。
- 写 Setting 前基于 `capabilities.settings` 做快速失败。
- 预校验通过后再创建 `desired` 并下发设备。
- 以 `desired_result` 作为“已生效”的最终依据。
- 发现能力表过期、版本缺口或固件端 `unsupported_path` 时触发重同步。

## 12. v1 默认策略

- 心跳间隔：`30000 ms`。
- 过期阈值：`90000 ms`。
- Setting 写入模式：`atomic`。
- 能力表随 `snapshot` 全量上报。
- 服务端不允许在能力表缺失或过期时直接判定“不支持”。
- 离线设备是否允许保留 `desired pending_offline` 由产品策略决定。
