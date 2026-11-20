# RGB 与机械狗动作指令

## RGB 状态

RGB 数据脚为 PA08，像素格式由底层统一按 WS2812 的 GRB 顺序发送。

优先级：晃晕临时特效 > speaking > listening > 插电充电状态 > idle 电量状态。

| 状态 | 效果 |
| --- | --- |
| 充电中且无对话 | 红色常亮 |
| 已充满且仍插电 | 绿色常亮 |
| 未充电且电量不高于 20% | 红色呼吸；升到 25% 才退出低电状态 |
| 普通 idle | 浅绿色呼吸 |
| listening | 浅蓝色呼吸 |
| 晃晕 | 红色闪烁 5 秒，再用 1.5 秒渐变回当前状态 |

speaking 表情颜色：`happy` 金黄、`sad` 深蓝、`angry` 红、`fearful` 紫、`surprised` 亮青、`disgusted` 黄绿、`neutral` 柔白。未知表情保持当前颜色；每次重新 listening 或结束会话都会重置为 neutral。

兼容的表情内容示例：

```json
[{"type":"angry"}]
```

## 新增动作指令

控制台“具体下发指令”使用下表的大写指令码。`params` 和 `parameters` 两种参数对象名称都兼容，参数名不区分大小写。

| 动作 | 指令码 | 参数与说明 |
| --- | --- | --- |
| 握手 | `DOG_HANDSHAKE` | 仅 `HAND` 可选：`LEFT`/`RIGHT`，不传默认右脚；前脚只抬到水平方向，在约 `1500us` 附近小幅摆动，不会举到头顶 |
| 打招呼 | `DOG_GREETING` | 无；右前脚在头部以下挥动三回合 |
| 挠痒痒 | `DOG_SCRATCH` | 无；复用原高抬右前脚动作 |
| 转圈圈 | `DOG_SPIN` | 仅 `DIRECTION` 可选：`LEFT`/`RIGHT`，不传则随机 |
| 坐下 | `DOG_SIT_DOWN` | 前腿保持站立支撑，后腿向身体前方收拢约45°，完成后保持坐姿 |
| 亲亲我 | `DOG_KISS` | 固定三回合左右亲昵摆动，完成后站立 |
| 跳舞 | `DOG_DANCE` | 固定约12秒、120 BPM机械舞：轻蹲弹动、对角踏步、前爪交替和臀部锁点；禁止双前爪同时悬空，收尾按“后腿恢复承重→四脚站立→稳定保压”强制回位；动作接受后同步播放 `110_robot_dance.mp3` |
| 跳跃 | `DOG_JUMP` | 无；先进入坐姿蓄力，后腿向后蹬、前腿向前蹬，再快速回到站立位 |
| 扭屁股 | `DOG_WIGGLE_BUTT` | 无；前腿保持站立支撑，后腿左右交替摆动三回合 |

示例：

```json
[{"action":"DOG_HANDSHAKE","params":{"HAND":"RIGHT"}}]
```

```json
[{"action":"DOG_SPIN","params":{"DIRECTION":"LEFT"}}]
```

`DOG_GREETING`、`DOG_SCRATCH`、`DOG_SIT_DOWN`、`DOG_KISS`、`DOG_DANCE`、`DOG_JUMP`、`DOG_WIGGLE_BUTT`
直接下发动作码即可，不需要 `params`。上述产品动作的次数、速度和时长均由
客户端采用已标定的固定安全值。为兼容后台已有配置，即使仍携带
`COUNT`、`SPEED` 或 `TIME` 也不会解析失败，但这些参数不再改变动作节奏。

## 既有移动参数

| 指令 | 参数 |
| --- | --- |
| `FORWARD`、`BACKWARD`、`RUN_FORWARD`、`RUN_BACKWARD` | `SPEED`、`DISTANCE`、`TIME`，也兼容 `COUNT`/`cycles` |
| `TURN_LEFT`、`TURN_RIGHT` | `SPEED`、`COUNT`、`ANGLE`、`TIME` |
| `STOP_MOVING` | 无 |

`SPEED` 范围为20–100，50对应原始节奏，数值越大动作越快。设备没有里程计和舵机位置反馈，因此 `DISTANCE` 暂按完整步态周期数解释；`ANGLE` 按“8周期约90°”换算，均属于开环近似值，需要按实机摩擦、地面和电量继续标定。

普通左转/右转没有明确 `ANGLE` 时至少执行8个周期，避免模型附带的
`COUNT=1`/`TIME=1` 让动作约1秒就结束。明确传入 `ANGLE` 时角度优先，例如
45°约4周期、90°约8周期。

`DOG_TENNIS_SERVE` 使用发球专用后腿蓄力帧 `[2100,900,2180,770]`、
`[2100,900,2230,720]`，比普通踢腿进一步下压；挥拍下落为60ms，右前脚用20ms快速回收，
同时后腿用60ms向后蹬，最后用120ms回到站立位。

例如：

```json
[{"action":"FORWARD","params":{"SPEED":50,"DISTANCE":6}}]
```

```json
[{"action":"TURN_LEFT","params":{"SPEED":50,"ANGLE":90}}]
```

## 触摸与 IMU

- PA09 左侧触摸：左前脚握手三回合。
- PA13 右侧触摸：保留原右前脚六次动作。
- 两路各自执行三采样去抖、开机稳定1秒后武装和1秒冷却。
- IMU 在3秒窗口内检测到至少三次方向交替的大幅度运动才触发“别晃了，我要晕了”和红灯特效。触发阈值为4800，回落到2200后才接受下一次脉冲，相邻脉冲至少间隔180ms。
- 四脚朝天稳定300ms后，在舵机执行器空闲且电源条件安全时，先回到站立脉宽 `{2100, 900, 2050, 870}`，再以±60us让对角腿同向缓慢小幅摆动三回合，同时播放提示语。如果队列瞬时忙，本次不锁死事件，空闲后会重试。

## 音乐资源与同步

- `106_power_on.mp3`：原创约5秒网球/运动风格开机音。
- `110_robot_dance.mp3`：原创约12秒、120 BPM机械舞音乐，前45个250ms半拍与舞蹈帧对齐，末尾和弦覆盖强制回位段。
- 舞蹈动作成功入队后会停止并丢弃本轮云端 TTS，只播放本地 `110_robot_dance.mp3`；
  后续到达的同轮 TTS 分片继续丢弃，直到下一次服务端 `audioInit` 自动恢复。
- 若本地 tone 播放器正忙则跳过舞蹈音乐，避免音乐延迟后与动作错位。
- 音频已合并进 `res/arcs-mini/tone.bin`。只更新 `build/arcs-mini.bin` 不会更新音乐，实机验证时必须同时更新 tone 分区，或使用包含全分区的 `build/arcs-mini_v2_1.combined.hex`。

## 串口日志关键字

- RGB：`v2.rgb-effect`，关注 `state=`、`emotion=`、`dizzy effect started`。
- 云端动作：`voice.action`，关注 `cloud -> ... (cycles=... speed=...)`。
- 舵机执行：`v2.gait`，关注 `queued`、`complete`、`failed`、`rejected`。
- IMU：`v2.imu_interaction`，关注 `table-shake detected`、`upside wiggle`。
- 触摸：`v2.touch_action`，关注 `PA09 transition`、`PA13 transition`。

主要代码入口：

- `apps/arcs-mini/services/service_v2_rgb_effect.c`
- `apps/arcs-mini/services/service_v2_rgb_effect_policy.c`
- `apps/arcs-mini/services/service_voice_action.c`
- `apps/arcs-mini/services/service_v2_gait.c`
- `apps/arcs-mini/services/service_v2_imu_interaction.c`
- `apps/arcs-mini/services/service_v2_touch_action.c`
- `src/server/lingxin_server/lingxin_server.c`
