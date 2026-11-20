# arcs-mini 小车 MCP 工具接口文档

设备端通过 MCP（Model Context Protocol）向云端上报可调用的工具，云端大模型
（LLM）根据用户语音的意图选择工具、填参数，再下发到设备执行。本文档描述小车
运动控制工具 `ls.car_move`。

- 实现：`apps/arcs-mini/mcp-tools/mcp_tool_car.c`
- 机制：非 built-in 自定义工具，设备经 `tools/list` 上报，与已验证的 `ls.set_volume` 同一套。
- 与语音直控（`voice_car_control.c` 本地关键字匹配）并行：MCP 走"云端 LLM 理解意图→结构化调用"，
  能力已对齐（前进/后退/转向/原地转/横移/斜向 + 距离 + 角度）。

---

## 工具标识

| 工具名 | 说明 |
|--------|------|
| `ls.car_move` | 小车运动控制（主） |
| `ls.control_car` | 同一实现的别名，行为完全一致 |

---

## 参数总览

| 参数 | 类型 | 必填 | 取值 | 说明 |
|------|------|------|------|------|
| `action` | string | **是** | 见下方枚举 | 运动类型 |
| `speed` | string | 否 | `low` / `high` | 速度档，默认 `low` |
| `distance_cm` | number | 否 | >0 | 移动距离(厘米)，用于直线/横移/斜向 |
| `angle_deg` | number | 否 | >0 | 旋转角度(turn/spin) 或 斜向偏转角(diag，30/45/60) |

### action 枚举

| action | 含义 | 吃 distance_cm | 吃 angle_deg |
|--------|------|:----:|:----:|
| `forward` | 前进 | ✓ | — |
| `backward` | 后退 | ✓ | — |
| `turn_left` | 差速左转(边前进边偏航) | — | ✓(转角) |
| `turn_right` | 差速右转 | — | ✓(转角) |
| `spin_left` | 原地左转(逆时针) | — | ✓(转角) |
| `spin_right` | 原地右转 | — | ✓(转角) |
| `strafe_left` | 向左横移(车头不变) | ✓ | — |
| `strafe_right` | 向右横移 | ✓ | — |
| `diag_front_left` | 斜向左前 | ✓ | ✓(偏转角) |
| `diag_front_right` | 斜向右前 | ✓ | ✓(偏转角) |
| `diag_rear_left` | 斜向左后 | ✓ | ✓(偏转角) |
| `diag_rear_right` | 斜向右后 | ✓ | ✓(偏转角) |
| `stop` | 停止 | — | — |

**中文/英文别名**：`action` 会经服务端归一化，也兼容大量别名，例如
`前进/往前/go_forward`、`左前/左前方/front_left`、`原地左转/spin_left/rotate_left`、
`停车/stop/halt` 等。填英文枚举最稳妥。

### 参数语义细则

- **`speed`**：`high`=高速、`low`=低速（连续旋转舵机只有两档有效速度）。也兼容中文
  `高速/快`、`低速/慢` 及数字（>50 视为 high）。未指定默认 `low`。
- **`distance_cm`**：单位**厘米**。填了就走定距（到点自动停）；不填就持续运动直到收到 `stop`。
  仅对 `forward`/`backward`/`strafe_*`/`diag_*` 有效；turn/spin/stop 忽略。半米填 `50`。
- **`angle_deg`**：单位**度**，两种含义按 action 区分——
  - turn/spin：**旋转角度**，如"原地右转 90 度"→ `spin_right` + `angle_deg:90`。
  - diag_*：**斜向偏转角**，仅 `30/45/60` 有效（其它自动吸附到最近档），默认 45。
    `30`=更偏正前、`45`=标准对角、`60`=更偏正侧。

> 斜向距离指起点到终点的**斜线直线距离**，非横/纵投影。

---

## 返回值

工具返回 MCP 标准 content 结构，`text` 为中文执行反馈，`isError` 标识成败。

**成功**：
```json
{ "content": [ { "type": "text", "text": "正在向左前方移动" } ], "isError": false }
```

反馈文案：前进→"正在前进"、后退→"正在后退"、左转→"正在左转"、原地左转→
"正在原地左转"、左横移→"正在向左横移"、斜向左前→"正在向左前方移动"、停→"已停车" 等。

**失败**：
```json
{ "content": [ { "type": "text", "text": "..." } ], "isError": true }
```

| 错误文案 | 原因 |
|----------|------|
| `缺少 action 参数` | 未传 `action` 或类型不对 |
| `不支持的 action: xxx，请使用 ...` | action 无法归一化到已知动作 |
| `车辆控制未就绪，请检查舵机/PWM初始化日志` | L2 未 ready（舵机/PWM 未初始化） |
| `车辆控制执行失败，请检查底层驱动日志` | 底层下发失败（ret≠0） |

---

## 调用示例

**前进（持续，直到 stop）**
```json
{ "action": "forward" }
```

**高速后退 30 厘米**
```json
{ "action": "backward", "speed": "high", "distance_cm": 30 }
```

**原地右转 90 度**
```json
{ "action": "spin_right", "angle_deg": 90 }
```

**向左横移 20 厘米**
```json
{ "action": "strafe_left", "distance_cm": 20 }
```

**向左前方（30 度斜线）移动 25 厘米**
```json
{ "action": "diag_front_left", "distance_cm": 25, "angle_deg": 30 }
```

**斜向右后（默认 45 度）持续移动**
```json
{ "action": "diag_rear_right" }
```

**停车**
```json
{ "action": "stop" }
```

---

## 意图→参数映射参考（供 LLM prompt 理解）

| 用户说 | action | 附加参数 |
|--------|--------|----------|
| 往前开 / 前进 | `forward` | — |
| 前进一米 | `forward` | `distance_cm:100` |
| 快点倒车 | `backward` | `speed:high` |
| 右转 90 度 | `spin_right`（原地）或 `turn_right`（弧线） | `angle_deg:90` |
| 向左平移半米 | `strafe_left` | `distance_cm:50` |
| 往左前方走 | `diag_front_left` | — |
| 朝右后方挪 20 厘米 | `diag_rear_right` | `distance_cm:20` |
| 左前方 60 度走 30 厘米 | `diag_front_left` | `distance_cm:30, angle_deg:60` |
| 停 / 别动 | `stop` | — |

> "转"有歧义：车不动只转身→`spin_*`（原地）；边走边拐弯→`turn_*`（弧线）。
> 无明确"原地"时，多数场景可默认 `spin_*`（原地转）。

---

## 与其他层的关系

```
云端 LLM ──MCP──▶ ls.car_move (本工具, mcp_tool_car.c)  ┐
                                                        ├─▶ L2 car_motion (原子运动 + 定距/定角)
本地 ASR ─关键字─▶ voice_car_control.c                   ┘
```

- MCP 与语音直控是**两条并行入口**，最终都汇到 L2 `car_motion` 的同一批接口。
- L2 接口与标定详见 `xiaoche_car_api.md`；编译烧录与调试命令见 `adb.md`。

---

## 相关文件

| 项 | 路径 |
|----|------|
| MCP 工具实现 | `apps/arcs-mini/mcp-tools/mcp_tool_car.c` |
| L2 运动接口 | `apps/arcs-mini/services/car_motion.h/.c` |
| 语音直控 | `apps/arcs-mini/services/voice_car_control.c` |
| L2 接口文档 | `xiaoche_car_api.md` |
| 调试/烧录 | `adb.md` |
