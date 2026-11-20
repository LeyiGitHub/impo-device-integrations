# 设备显示域设计

本文定义设备端统一的 `device_display` 领域，用于承载状态、表情和短文本等屏幕展示需求。该领域面向业务展示意图，而不是面向具体 LCD/OLED/表情引擎实现；服务端、App 或 MCP 工具可以提交统一的显示帧，固件端负责校验、仲裁、投影到实际显示硬件。

## 1. 背景

当前设备端存在多类显示入口：

- `tts/sentence_start` 显示助手文本。
- `stt` 显示用户文本。
- `llm` 设置表情。
- `alert` 同时设置状态、表情和文本。
- 部分移动桥接场景已经发送 `type: "display"` 的通用显示帧。

这些入口直接调用底层 `Display::SetStatus`、`Display::SetEmotion`、`Display::SetChatMessage` 等接口，缺少统一的区域划分、优先级、TTL、清除语义和能力声明。新增设备显示域的目标，是把“业务想展示什么”和“具体屏幕怎么画”分开。

## 2. 目标和边界

目标：

- 建立统一的显示区域模型：状态区、表情区、文字区。
- 建立统一的显示帧模型：来源、优先级、TTL、清除模式、区域内容。
- 支持主动插话申请：
  - 仅状态：显示 `light_bulb`，设备可投影为 `💡` 或等价图标。
  - 状态 + 文本：同时显示申请发言主题，如“提醒补充”。
- 支持主动插表情：展示可枚举的喜怒哀乐等表情集合。
- 为后续设备端确认、拒绝、超时等 display action event 预留事件模型。
- 通过设备影子上报显示能力，服务端可基于能力快速失败。
- 通过 MCP tool 暴露统一显示控制能力，和控制通道协议共用同一套领域服务。

非目标：

- 不替代语音会话协议中的音频、TTS、STT 语义。
- 不把短生命周期展示内容作为 device shadow `desired.settings` 持久配置。
- 不要求所有设备具备相同的显示布局；无屏设备或表情专用屏可以只声明部分区域。
- 第一版不强制支持用户在设备上确认/拒绝插话；该能力通过事件模型预留。

## 3. 参考模型

App 端已经实现了与本设计一致的领域模型：

- `DeviceDisplayFrame`
- `DeviceDisplayRegion`
- `DeviceDisplaySlot`
- `DeviceDisplayStatusContent`
- `DeviceDisplayExpressionContent`
- `DeviceDisplayTextContent`
- `DeviceDisplayCapabilities`

固件侧应尽量兼容 App 端当前 wire JSON，而不是另起一套协议。当前 App 端发送的展示消息形态如下：

```json
{
  "session_id": "session-xxx",
  "type": "display",
  "source": "group_chat",
  "priority": "high",
  "ttl_ms": 45000,
  "clear_mode": "replace_regions",
  "regions": {
    "status": {
      "key": "request_to_speak",
      "icon": "light_bulb",
      "label": "申请发言",
      "topic": "提醒补充"
    },
    "text": {
      "text": "提醒补充",
      "style": "body",
      "max_lines": 2,
      "topic": "提醒补充"
    }
  }
}
```

## 4. 核心概念

| 名称 | 含义 |
| --- | --- |
| `DeviceDisplayFrame` | 一次完整显示意图，包含来源、优先级、TTL、清除模式和多个区域内容。 |
| `DeviceDisplayRegion` | 显示区域。当前为 `status`、`expression`、`text`。 |
| `DeviceDisplaySlot` | 某个区域内的一份内容。一个区域一次只能提交一种内容。 |
| `status` | 状态类内容，适合展示业务状态、图标、短标签和可扩展 payload。 |
| `expression` | 表情类内容，使用可枚举表达集合。 |
| `text` | 文字类内容，适合展示短主题、提醒、字幕或补充说明。 |
| `priority` | 显示优先级，用于解决不同业务同时抢占同一区域的问题。 |
| `ttl_ms` | 显示有效期。超时后自动移除该帧占用的区域内容。 |
| `clear_mode` | 展示前的清理策略。 |
| `capabilities.display` | 设备显示能力表，用于服务端预校验和快速失败。 |

## 5. 显示区域

### 5.1 状态区

状态区用于展示短状态、业务自定义 key 和图标。

典型用途：

- 主动插话申请：`key=request_to_speak`、`icon=light_bulb`、`label=申请发言`。
- 记录中：`key=group_recording`、`icon=note`、`label=记录`。
- 回答中：`key=group_answering`、`icon=speaking`、`label=回答`。
- 系统警告：`key=warning`、`icon=warning`。

字段：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `key` | string | 是 | 业务状态标识。服务端自定义，但建议稳定。 |
| `icon` | string | 否 | 图标枚举，默认 `custom`。 |
| `label` | string | 否 | 展示给用户的短文案。 |
| `topic` | string | 否 | 业务主题，可用于插话申请主题。 |
| `payload` | object | 否 | 字符串键值扩展字段，固件第一版可忽略。 |

状态图标枚举：

| 值 | 含义 | 推荐投影 |
| --- | --- | --- |
| `light_bulb` | 灵感、插话申请 | `💡` 或灯泡图标 |
| `listening` | 聆听 | 听音图标或“聆听” |
| `speaking` | 发言 | 说话图标或“发言” |
| `note` | 记录、笔记 | 笔记图标 |
| `summary` | 总结 | 摘要图标 |
| `recording` | 记录中 | 书写图标 |
| `writing` | 书写、记录 | 书写图标 |
| `warning` | 警告 | 警告图标 |
| `error` | 错误 | 错误图标 |
| `custom` | 自定义 | 使用 `label` 或 `key` |

固件端投影规则：

- 优先显示 `icon + label`。
- 若字体或主题不支持对应图标，退化为 `label`。
- 若 `label` 为空，退化为 `topic`。
- 若 `topic` 也为空，退化为 `key`。

EchoEar / emote 屏实现约束：

- 状态区不能复用 emote 内置 `status_icon`。内置对象会被 `emote_set_event_msg()` 管理，文字区展示 `chatMessage` 时会隐藏或覆盖它。
- 固件应使用显示域专用 overlay 对象，例如 `display_status_icon` / `display_status_label`，通过 `Display::SetDisplayStatus(icon, label, topic)` 独立刷新。
- EchoEar / emote 屏状态区只展示图标，不展示 `label/topic`，避免出现“回答”等业务状态文案占用顶部区域。
- EchoEar / emote 屏状态区 overlay 复用系统电量图标所在屏幕位置，不额外占用电量右侧空间；当前自定义状态图标目标尺寸为 `36x36`。
- EchoEar / emote 屏存在显示域状态或文字内容时，应临时隐藏系统电量、充电图标和时钟，并暂停内置状态栏时钟刷新；显示域状态和文字均清除后恢复系统电量和时钟。
- `light_bulb` 投影到 `icon_light_bulb` 资产；若资产缺失，固件可短期 fallback 到 `icon_tips`，但能力声明中仍应以稳定图标名 `light_bulb` 对外。
- `listening` 投影到 `icon_listening` 资产，不再复用 emote 内置 `icon_mic`。
- `speaking` 投影到 `icon_speaker` 资产，用于回答/发言状态。
- `note`、`summary`、`recording`、`writing` 投影到 `icon_writing` 资产，避免记录状态误用提醒/插话类图标。
- 清除状态区时调用 `Display::ClearDisplayStatus(fallback_status)`；emote 屏只隐藏显示域 overlay，不触发系统状态事件，避免影响文字区。
- 显示域文字区应通过 `Display::SetDisplayText(text)` / `ClearDisplayText()` 投影。EchoEar / emote 屏实现会直接更新 `toast_label` 并隐藏内置 `status_icon`，避免 `EMOTE_MGR_EVT_SPEAK` 自动带出喇叭图标。
- 当同一帧或显示栈中同时存在 `status` 和 `text` 时，状态区只显示图标，`label/topic` 交给文字区展示，避免状态文案和 `chatMessage` toast 重叠。

### 5.2 表情区

表情区用于展示设备表情或动画。协议上使用语义枚举，固件端再映射到实际表情资源。

字段：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `name` | string | 是 | 固件可直接使用的表情名。 |
| `semantic` | string | 否 | 上层领域语义，如 `curious`、`empathy`。 |
| `intensity` | string | 否 | 强度枚举，默认 `normal`。 |

基础表情枚举：

```text
neutral, happy, laughing, sad, angry, crying, loving, embarrassed,
surprised, thinking, sleepy, confused
```

兼容扩展表情：

```text
funny, shocked, winking, cool, relaxed, delicious, kissy, confident, silly
```

强度枚举：

```text
subtle, normal, strong
```

固件端投影规则：

- `name` 存在且设备支持时，直接调用底层 `SetEmotion(name)`。
- `name` 不支持但 `semantic` 可映射时，映射到基础表情。
- `name` 和 `semantic` 均无法识别时，退化为 `neutral`。
- 第一版允许忽略 `intensity`；支持动画引擎的 board 可将其映射为动画时长、动效强度或资源变体。

长期完整资源方案：

- 表情能力必须区分“协议可接受的表情名”和“设备真实具备的独立视觉资源”。
- `supported_expressions` 表示固件可以解析和兼容的表情名；`distinct_expression_assets` 表示当前真实可区分的视觉资产集合。
- 若多个表情暂时复用同一个动画，必须在 `expression_alias_groups` 中声明别名分组，服务端不能把它理解为完整独立表情支持。
- 长期目标是为每个业务语义补齐独立动画资产，并将 `expression_asset_strategy` 从 `alias_compatible` 调整为 `complete_assets`。
- 资源补齐原则：
  - 开心族：`happy`、`laughing`、`loving`、`embarrassed`、`surprised`、`empathy` 应具备不同动画。
  - 思考族：`thinking`、`confused`、`curious`、`note`、`summary` 应具备不同动画。
  - 中性族：`neutral`、`listening` 应具备不同静默/聆听状态。
- 资产命名建议与表情名保持一致，例如 `laughing.eaf`、`loving.eaf`、`curious.eaf`，避免再通过多个表情名映射同一文件来掩盖资源缺口。
- 新资源验收标准：
  - `emote.json` 中每个目标表情映射到独立 EAF 文件。
  - 每个 EAF 文件在目标屏幕分辨率下完成视觉检查。
  - 能力声明中的 alias 分组同步缩小或移除。
  - 串口日志中 `SetEmotion(name)` 不应出现资源缺失 warning。

### 5.3 文字区

文字区用于短文本展示，如主动插话主题、当前字幕、提示说明。

字段：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `text` | string | 是 | 展示文本，不能为空。 |
| `style` | string | 否 | `body`、`caption`、`emphasis`，默认 `body`。 |
| `max_lines` | integer | 否 | 最大行数，默认 2。 |
| `topic` | string | 否 | 业务主题。 |

固件端投影规则：

- 文本超过 `capabilities.display.max_text_length` 时，服务端应先裁剪；固件端仍需兜底裁剪。
- `max_lines` 超过设备能力时，固件端按设备最大行数处理。
- 第一版通过 `Display::SetDisplayText(text)` 投影；具体屏幕可直接更新专用文字区域，也可退化为 `Display::SetChatMessage("system", text)`。
- 如果设备启用了聊天气泡布局，文字区内容应避免长期占用，建议配合 `ttl_ms`。

## 6. 显示帧协议

显示协议走现有 JSON 控制通道，消息 `type` 固定为 `display`。

### 6.1 展示帧

`action` 缺省或为 `show` 时表示展示帧。

```json
{
  "session_id": "session-xxx",
  "type": "display",
  "schema_version": 1,
  "action": "show",
  "message_id": "srv:display:1001",
  "source": "group_chat",
  "priority": "high",
  "ttl_ms": 45000,
  "clear_mode": "replace_regions",
  "regions": {
    "status": {
      "key": "request_to_speak",
      "icon": "light_bulb",
      "label": "申请发言",
      "topic": "提醒补充"
    },
    "text": {
      "text": "提醒补充",
      "style": "body",
      "max_lines": 2,
      "topic": "提醒补充"
    }
  }
}
```

字段约定：

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `type` | 是 | 固定为 `display`。 |
| `schema_version` | 否 | 当前为 `1`。缺省时按 `1` 处理。 |
| `action` | 否 | `show` 或 `clear`。缺省为 `show`，兼容 App 当前报文。 |
| `session_id` | 否 | 关联业务会话。 |
| `message_id` | 否 | 发送方生成的唯一 ID，用于事件关联。 |
| `source` | 否 | 展示来源，缺省 `unknown`。 |
| `priority` | 否 | 展示优先级，缺省 `normal`。 |
| `ttl_ms` | 否 | 有效期。缺省表示持续到被覆盖或清除。 |
| `clear_mode` | 否 | 清理策略，缺省 `replace_regions`。 |
| `regions` | 是 | 展示区域对象，至少包含一个区域。 |

`source` 枚举：

```text
group_chat, private_chat, liveness, system, tool, unknown
```

`priority` 枚举：

```text
low, normal, high, critical
```

`clear_mode` 枚举：

| 值 | 语义 |
| --- | --- |
| `replace_regions` | 只替换本帧包含的区域。 |
| `merge` | 合并本帧区域，不清理其他区域。第一版可等价于 `replace_regions`。 |
| `clear_all` | 展示前先清理所有显示区域，再展示本帧区域。 |

状态区的 `replace_regions` 采用栈友好的替换策略：仅替换同一 `message_id` 或同一 `status.key` 的旧状态项，不删除状态区内其他候选状态。这样短 TTL 状态到期后，可以回退到前一个仍有效的状态。若业务需要清空整个状态区，应使用 `action=clear` 且 `regions=["status"]`，或使用 `clear_all`。

### 6.2 清除区域

```json
{
  "session_id": "session-xxx",
  "type": "display",
  "schema_version": 1,
  "action": "clear",
  "message_id": "srv:display:1002",
  "source": "group_chat",
  "regions": ["status", "text", "expression"]
}
```

规则：

- `regions` 必须是非空数组。
- 未知区域忽略或返回 `unsupported_region`，具体取决于调用入口：
  - 控制通道可记录 warning 并忽略。
  - MCP tool 应返回失败。
- 清除后应重新渲染该区域的下一个有效候选内容；若没有候选内容，则恢复默认状态。

## 7. 仲裁和生命周期

设备显示服务维护每个区域的显示栈。

每个栈元素包含：

| 字段 | 说明 |
| --- | --- |
| `message_id` | 来源消息 ID。 |
| `session_id` | 业务会话。 |
| `source` | 展示来源。 |
| `priority` | 优先级。 |
| `created_at_ms` | 创建时间。 |
| `expires_at_ms` | 过期时间；无 TTL 时为空。 |
| `content` | 区域内容。 |

区域选择规则：

1. 移除已过期元素。
2. 选择优先级最高的元素。
3. 优先级相同时，选择创建时间最新的元素。
4. 渲染选中的元素。
5. 若没有元素，渲染区域默认值。

优先级数值：

| priority | 数值 |
| --- | --- |
| `low` | 10 |
| `normal` | 20 |
| `high` | 30 |
| `critical` | 40 |

默认区域值：

| 区域 | 默认值 |
| --- | --- |
| `status` | 当前设备状态或待机状态。 |
| `expression` | `neutral`。 |
| `text` | 清空文字区。 |

TTL 规则：

- `ttl_ms` 必须大于 0。
- `ttl_ms` 不存在时，内容持续到被更高或同等优先级内容覆盖，或被显式清除。
- TTL 到期后，设备应移除该帧占用的所有区域内容。
- 若 TTL 到期内容是当前 active 状态，设备应重新选择状态栈中的下一个有效候选；没有候选时才恢复默认状态。
- 若该帧带 `message_id`，设备可以发送 `display_event(timeout)`，但第一版不强制。

## 8. 能力声明

显示能力通过设备影子 `capabilities.display` 上报。它不属于 `capabilities.settings`，因此不会参与 Setting 写入流程。

示例：

```json
{
  "capabilities": {
    "device_shadow": 1,
    "settings": {
      "screen.brightness": {
        "mcp_name": "self.screen.set_brightness",
        "writable": true,
        "type": "integer",
        "min": 0,
        "max": 100
      }
    },
    "display": {
      "available": true,
      "layout": {
        "regions": ["status", "expression", "text"]
      },
      "supported_status_icons": [
        "light_bulb",
        "listening",
        "speaking",
        "note",
        "summary",
        "recording",
        "writing",
        "warning",
        "error",
        "custom"
      ],
      "supported_expressions": [
        "neutral",
        "happy",
        "laughing",
        "funny",
        "sad",
        "angry",
        "crying",
        "loving",
        "embarrassed",
        "surprised",
        "shocked",
        "thinking",
        "winking",
        "cool",
        "relaxed",
        "delicious",
        "kissy",
        "confident",
        "sleepy",
        "silly",
        "confused"
      ],
      "distinct_expression_assets": [
        "neutral",
        "happy",
        "sad",
        "angry",
        "crying",
        "shocked",
        "thinking",
        "winking",
        "sleepy"
      ],
      "expression_alias_groups": {
        "happy": ["happy", "laughing", "loving", "embarrassed", "surprised", "empathy"],
        "thinking": ["thinking", "confused", "curious", "note", "summary"],
        "neutral": ["neutral", "listening"]
      },
      "expression_asset_strategy": "alias_compatible",
      "supports_status_payload": true,
      "supports_text": true,
      "supports_ttl": true,
      "max_text_length": 72,
      "max_text_lines": 2,
      "supports_region_clear": true,
      "supports_independent_status": true,
      "supports_display_action_events": false,
      "mcp_tools": {
        "show": "self.display.show",
        "clear": "self.display.clear",
        "get_capabilities": "self.display.get_capabilities"
      }
    }
  }
}
```

服务端快速失败规则：

- `capabilities.display.available=false` 时，直接失败或选择其他展示面。
- 请求包含设备不支持的区域时，快速失败 `unsupported_region`。
- 请求包含设备不支持的表情时，可以快速失败，也可以按服务端策略映射到 `neutral`。
- 当 `expression_asset_strategy=alias_compatible` 时，服务端若业务要求“不同语义必须有不同视觉表现”，应基于 `expression_alias_groups` 快速失败或选择降级文案，而不是继续下发看起来相同的表情。
- 文本超长时，服务端优先裁剪；若业务不允许裁剪，则快速失败 `text_too_long`。
- 不支持 TTL 时，服务端不应发送短生命周期帧，或退化为显式 clear。

## 9. MCP 工具设计

MCP 工具与控制通道共用 `DeviceDisplayService`。

当前注册工具：

| MCP tool | 作用 |
| --- | --- |
| `self.display.show` | 展示一个显示帧。 |
| `self.display.clear` | 清除指定显示区域。 |
| `self.display.get_capabilities` | 获取当前显示能力。 |

由于当前固件 MCP `PropertyList` 主要支持 boolean、integer、string，当前实现采用 JSON 字符串参数，避免一次性改造 MCP schema 系统：

```json
{
  "name": "self.display.show",
  "arguments": {
    "frame_json": "{\"source\":\"group_chat\",\"priority\":\"high\",\"regions\":{\"status\":{\"key\":\"request_to_speak\",\"icon\":\"light_bulb\",\"label\":\"申请发言\"}}}"
  }
}
```

后续若 MCP `PropertyList` 支持 object/array，可升级为结构化参数：

```json
{
  "name": "self.display.show",
  "arguments": {
    "source": "group_chat",
    "priority": "high",
    "ttl_ms": 45000,
    "clear_mode": "replace_regions",
    "regions": {
      "status": {
        "key": "request_to_speak",
        "icon": "light_bulb",
        "label": "申请发言"
      }
    }
  }
}
```

MCP 调用失败码：

| 错误码 | 含义 |
| --- | --- |
| `display_unavailable` | 设备没有可用显示能力。 |
| `invalid_json` | JSON 字符串无法解析。 |
| `invalid_frame` | 显示帧结构非法。 |
| `unsupported_region` | 区域不支持。 |
| `unsupported_expression` | 表情不支持且无法映射。 |
| `text_too_long` | 文本超过设备能力限制。 |
| `internal_error` | 底层显示执行失败。 |

## 10. 固件分层设计

建议新增领域模块：

```text
main/device_display.h
main/device_display.cc
```

主要对象：

| 对象 | 责任 |
| --- | --- |
| `DeviceDisplayService` | 领域服务入口，负责 show、clear、TTL、优先级仲裁和渲染调度。 |
| `DeviceDisplayFrame` | 展示帧领域对象。 |
| `DeviceDisplaySlot` | 区域内容领域对象。 |
| `DeviceDisplayCapabilities` | 当前设备显示能力。 |
| `DeviceDisplayAdapter` | 将领域内容投影到底层 `Display`。第一版可内置在 service 中。 |
| `DeviceDisplayParser` | 从 `cJSON` 解析和校验显示帧。 |

模块关系：

```mermaid
flowchart TD
    A["控制通道 type=display"] --> B["Application JSON Router"]
    B --> C["DeviceDisplayService"]

    D["MCP self.display.show / clear"] --> C
    E["Device Shadow capabilities.display"] --> C

    C --> F["解析与校验"]
    F --> G["优先级 + TTL 仲裁"]
    G --> H["Display Adapter"]
    H --> I["Display::SetDisplayStatus / ClearDisplayStatus"]
    H --> J["Display::SetEmotion"]
    H --> K["Display::SetDisplayText / ClearDisplayText"]

    C --> L["display_event 可选上报"]
```

## 11. 与现有入口的关系

第一阶段只新增 `type: "display"` 入口，不迁移旧入口，避免影响现有语音链路。

第二阶段再逐步迁移：

| 现有入口 | 迁移方式 |
| --- | --- |
| `llm.emotion` | 转为 `DeviceDisplayFrame(regions.expression)`。 |
| `tts.sentence_start` | 转为 `DeviceDisplayFrame(regions.text, source=system/private_chat)`。 |
| `stt.text` | 转为 `DeviceDisplayFrame(regions.text, source=system/private_chat)`。 |
| `alert` | 转为 status + expression + text 的 `critical` 显示帧。 |
| liveness 表情 | 转为 `source=liveness` 的 expression 帧。 |

迁移完成后，所有显示写入都经过同一个优先级和 TTL 仲裁层。

## 12. 交互流程

### 12.1 主动插话申请：仅状态

```mermaid
sequenceDiagram
    participant App as "App/服务端"
    participant FW as "固件控制通道"
    participant DS as "DeviceDisplayService"
    participant DP as "Display"

    App->>FW: display frame(status: request_to_speak, icon=light_bulb, ttl=45000)
    FW->>DS: Show(frame)
    DS->>DS: 校验区域、图标、TTL、优先级
    DS->>DP: SetDisplayStatus(light_bulb, "申请发言")
    DS->>DS: 启动 TTL 计时
    DS-->>DP: TTL 到期后 ClearDisplayStatus()
```

### 12.2 主动插话申请：状态 + 主题

```mermaid
sequenceDiagram
    participant App as "App/服务端"
    participant FW as "固件控制通道"
    participant DS as "DeviceDisplayService"
    participant DP as "Display"

    App->>FW: display frame(status + text: 提醒补充)
    FW->>DS: Show(frame)
    DS->>DS: clear_mode=replace_regions
    DS->>DP: SetDisplayText("提醒补充")
    DS->>DP: SetDisplayStatus(light_bulb)
    DS-->>DP: TTL 到期后清理 status/text 或恢复栈中候选内容
```

### 12.3 主动插表情

```mermaid
sequenceDiagram
    participant App as "App/服务端"
    participant FW as "固件控制通道"
    participant DS as "DeviceDisplayService"
    participant DP as "Display"

    App->>FW: display frame(expression: happy, ttl=3000, priority=low)
    FW->>DS: Show(frame)
    DS->>DS: 表情枚举校验和映射
    DS->>DP: SetEmotion("happy")
    DS-->>DP: TTL 到期后恢复 expression 默认值或栈中候选内容
```

### 12.4 清除群聊显示

```mermaid
sequenceDiagram
    participant App as "App/服务端"
    participant FW as "固件控制通道"
    participant DS as "DeviceDisplayService"
    participant DP as "Display"

    App->>FW: display clear(regions=status,text,expression)
    FW->>DS: Clear(regions, source=group_chat)
    DS->>DS: 移除匹配区域的候选内容
    DS->>DP: 重新渲染区域默认值
```

## 13. 校验规则

固件端必须做兜底校验：

- `type` 必须为 `display`。
- `regions` 展示帧必须是对象，清除帧必须是数组。
- 展示帧至少包含一个区域。
- 每个区域内容必须匹配区域类型。
- `ttl_ms` 存在时必须大于 0。
- `priority` 不识别时按 `normal` 处理，或在 MCP 调用中返回失败。
- `clear_mode` 不识别时按 `replace_regions` 处理，或在 MCP 调用中返回失败。
- `text.text` 不能为空。
- `text.max_lines` 必须大于 0。
- `expression.name` 不支持时应退化或失败，具体取决于入口策略。

控制通道策略：

- 面向实时业务，尽量容错。
- 非关键字段非法时使用默认值。
- 结构性错误记录日志并丢弃该帧。

MCP 策略：

- 面向明确工具调用，严格返回失败。
- 错误信息应包含错误码和简短原因。

## 14. 与设备影子的关系

设备影子只负责同步 `capabilities.display`，不负责承载短生命周期显示帧。

原因：

- 展示帧通常有 TTL，不适合作为服务端期望状态长期保存。
- 插话申请、表情等内容更接近实时事件，不是设备 Setting。
- 如果通过 shadow desired 下发，容易和 Setting 写入成功/失败语义混淆。

服务端推荐流程：

1. 从设备影子读取 `capabilities.display`。
2. 对区域、表情、文本长度、TTL 支持做预校验。
3. 预校验通过后发送 `type:"display"` 或调用 MCP `self.display.show`。
4. 如果设备离线，直接失败或转给其他展示面，不写入 shadow desired。

## 15. 工程落地计划

第一阶段：基础显示域

- 新增 `DeviceDisplayService` 和领域模型。
- 实现 `type:"display"` 展示帧解析。
- 实现 `action:"clear"`。
- 投影到现有 `Display` 基类能力。
- 支持 status、expression、text 三个区域。
- 支持 TTL 和区域默认恢复。
- 对 emote 屏实现独立状态 overlay，补充 `icon_light_bulb` / `icon_writing` 资产。

第二阶段：能力声明和 MCP

- 在 device shadow snapshot 中补充 `capabilities.display`。
- 注册 `self.display.show`、`self.display.clear`、`self.display.get_capabilities`。
- MCP 调用复用 `DeviceDisplayService`。

第三阶段：旧入口迁移

- 将 `alert` 迁移为 `critical` 显示帧。
- 将 `llm emotion` 迁移为 expression 显示帧。
- 将 `tts/stt` 文本迁移为 text 显示帧。
- 将 liveness 表情迁移为 `source=liveness` 显示帧。

第四阶段：事件闭环

- 支持 `display_event` 上报：
  - `timeout`
  - `confirm`
  - `dismiss`
  - `tap`
  - `long_press`
- 若 board 有按键或触摸能力，可将用户动作映射为 display action event。

第五阶段：表情资源补齐

- 梳理 App/服务端需要的完整表情语义集合。
- 为每个语义补齐独立 EAF 资源和分辨率适配。
- 更新 `emote.json`，避免多个业务表情继续指向同一动画。
- 将能力声明中的 `expression_asset_strategy` 调整为 `complete_assets`。
- 移除或缩小 `expression_alias_groups`。

## 16. 测试计划

协议解析：

- `action` 缺省时按 `show` 处理。
- App 当前 `type:"display"` 报文可正常解析。
- `display clear` 可解析区域数组。
- 非法 JSON、空 regions、非法 TTL 被拒绝或丢弃。

能力校验：

- 无屏设备 `available=false`。
- 不支持 `text` 的设备快速失败或忽略文字区。
- 文本超长按能力裁剪或返回 `text_too_long`。
- 未知表情退化为 `neutral`。

仲裁：

- `high` 覆盖 `low`。
- 同优先级后到内容覆盖先到内容。
- TTL 到期后恢复低优先级候选内容。
- 状态区 `replace_regions` 只替换同一逻辑状态项，临时状态超时后应回退到前一个仍有效状态。
- `clear_all` 清空所有区域后再展示新内容。
- `clear(status,text)` 不影响 expression。

投影：

- 状态区 `light_bulb` 能显示为灯泡或等价文案。
- EchoEar 状态 overlay 与系统电量占同一位置，业务状态显示期间系统电量、充电图标和时钟隐藏，状态清除后恢复。
- `chatMessage` 展示时状态区 overlay 不被隐藏。
- 显示域文字区不会额外显示 emote 内置喇叭图标。
- TTL 到期后，显示域文字和状态图标应一起消失或恢复到栈中候选内容。
- 表情区调用 `SetEmotion`。
- 表情资源缺失时串口日志能输出资源缺失 warning。
- 文字区调用 `SetDisplayText(text)`。
- 清除文字区调用 `ClearDisplayText()`。

兼容：

- 旧 `tts/stt/llm/alert` 在第一阶段不受影响。
- 第二阶段迁移后，旧报文仍能被转换为显示帧。
