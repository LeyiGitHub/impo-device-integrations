# 四轮麦克纳姆舵机小车 三层接口文档

四轮连续旋转 PWM 舵机 + 麦克纳姆轮小车。自底向上分三层封装，最上层通过
语音关键字（或云端 MCP 工具）驱动。开环控制（无编码器/陀螺仪），距离与角度
靠实测速度标定 + 定时自动停车实现。

## 硬件与接线

| 舵机 ID | 轮位 | 引脚 | PWM 通道(func12) |
|---------|------|------|------------------|
| 1 | 左前 FL | PA04 | gpt_pwm_4 (CH4) |
| 2 | 右前 FR | PA05 | gpt_pwm_5 (CH5) |
| 3 | 左后 RL | PA06 | gpt_pwm_6 (CH6) |
| 4 | 右后 RR | PA07 | gpt_pwm_7 (CH7) |

- 舵机为**连续旋转 PWM 舵机**：50Hz PWM，**1500us=停**，**1500→500us=顺时针**（越小越快），
  **1500→2500us=逆时针**（越大越快）。
- **左右轮镜像安装**：同一脉宽方向下左右轮物理转向相反，L2 内部用方向符号表处理。
- 舵机电源用**外部供电**，与开发板 **GND 共地**。接线色对照见 `lianxian.txt`。

## 架构分层

```
语音关键字(voice_car_control) / MCP工具(ls.car_move)   ← L3 意图/交互层
        │  调用
   car_motion (麦轮混控 car_drive + 定距/定角, 两档速度)  ← L2 小车原子运动层
        │  调用
   servo_bus (servo_set_speed/stop ...)                ← L1 舵机抽象层
        │  分发(Kconfig 二选一)
   servo_backend_pwm  /  servo_backend_bus              ← L1 后端(PWM/串口)
```

换舵机类型（PWM↔串口）只需改 Kconfig，L2/L3 无感知。

---

## L1 舵机层 `servo_bus.h`

```c
int  servo_bus_init(void);                       // 初始化(选后端 + 使能四轮)
int  servo_set_speed(uint8_t id, int16_t dps);   // 设舵机 id(1-4) 转速
int  servo_broadcast_speed(int16_t dps);         // 四轮同速
int  servo_stop(uint8_t id);                     // 停单个
int  servo_stop_all(void);                       // 停全部
int  servo_enable_torque(uint8_t id);            // 开扭矩(串口舵机; PWM 空操作)
int  servo_enable_motor_mode(uint8_t id);        // 电机模式(串口舵机; PWM 空操作)
```

**参数取值**

- `id`：舵机编号，**取值 1~4**（对应 FL/FR/RL/RR）。
- `dps`：转速，单位度/秒。**取值范围 −1000 ~ +1000**（满量程），线性映射到脉宽
  500~2500us。**正=逆时针(脉宽>1500)、负=顺时针(脉宽<1500)、0=停**。
  超出 ±1000 由后端截断。
- 返回值：**0 成功，非 0 失败**。

### 后端抽象 `servo_backend.h`（Kconfig 二选一，L2/L3 不直接用）

```c
int         servo_backend_init(void);
int         servo_backend_set_speed(uint8_t id, int16_t dps);
int         servo_backend_set_pulse_us(uint8_t id, uint32_t pulse_us); // 调试:直接输出脉宽
int         servo_backend_stop(uint8_t id);
int         servo_backend_stop_all(void);
const char *servo_backend_name(void);
```

- `CONFIG_CAR_SERVO_PWM`（默认）→ `servo_backend_pwm.c`：PA04-07 四路 PWM。
- `CONFIG_CAR_SERVO_BUS` → `servo_backend_bus.c`：UART1 半双工高德诚协议。
- `pulse_us`：调试用，**取值 500~2500us**（1500=停）。

---

## L2 小车原子运动层 `car_motion.h`

### 速度档

```c
typedef enum {
    CAR_SPEED_LOW  = 0,   // 低速: 脉宽偏离中位小, dps=400
    CAR_SPEED_HIGH = 1,   // 高速: 脉宽偏离中位大, dps=1000
} car_speed_t;
```

连续旋转舵机实测非线性、只有约 2-3 级有效速度，故**不用 0-100 百分比，只有两档**。
档位→dps 在 `car_motion.c` 顶部：`DPS_LOW=400`、`DPS_HIGH=1000`。

### 统一麦轮混控（内部核心）

所有运动最终归结为一个混控函数 `car_drive(vy, vx, w)`，三个整车速度分量合成四轮转速：

| 分量 | 含义 | 正方向 |
|------|------|--------|
| `vy` | 前后 | 正=前进 |
| `vx` | 左右平移 | 正=向左 |
| `w`  | 自转 | 正=左自转(逆时针) |

```
FL = vy + vx + w      FR = -vy + vx + w
RL = vy + vx - w      RR = -vy + vx - w      (各轮截断到 ±1000)
```

各运动就是给不同分量赋值：前进=`(v,0,0)`；左平移=`(0,v,0)`；原地左转=`(0,0,v)`；
左转(弧线)=`(v,0,+w)`；左前斜向=`(vy,vx,0)`（按角度分解，见下）。

### 即时运动接口（立即执行，不自动停）

```c
int car_forward(car_speed_t speed);            // 前进
int car_backward(car_speed_t speed);           // 后退
int car_turn_left(car_speed_t speed);          // 左转(弧线: 前进+左偏航)
int car_turn_right(car_speed_t speed);         // 右转
int car_spin_left(car_speed_t speed);          // 原地左转(逆时针)
int car_spin_right(car_speed_t speed);         // 原地右转
int car_strafe_left(car_speed_t speed);        // 向左平移(横移)
int car_strafe_right(car_speed_t speed);       // 向右平移
int car_diag_front_left(car_speed_t speed);    // 斜向左前(=45°)
int car_diag_front_right(car_speed_t speed);   // 斜向右前
int car_diag_rear_left(car_speed_t speed);     // 斜向左后
int car_diag_rear_right(car_speed_t speed);    // 斜向右后
int car_stop(void);                            // 停止
```

**斜向带角度**（`angle_deg` 相对车头正前方偏转，**取值 30/45/60**，其它值按 45 处理）：

```c
int car_diag_front_left_angle(car_speed_t speed, uint16_t angle_deg);
int car_diag_front_right_angle(car_speed_t speed, uint16_t angle_deg);
int car_diag_rear_left_angle(car_speed_t speed, uint16_t angle_deg);
int car_diag_rear_right_angle(car_speed_t speed, uint16_t angle_deg);
```

- 角度语义：**30°=更偏正前**（前多侧少，斜线更"立"）；**45°=标准对角**（前侧各半）；
  **60°=更偏正侧**（侧多前少，接近平移）。
- 前分量 = `v·√2·cosθ`、侧分量 = `v·√2·sinθ`。45° 时两分量都= v（与旧行为一致）；
  **合速度幅值 √2·v 恒定、与角度无关**，故三档共用同一 diag 速度标定。

**参数取值**：`speed` ∈ {`CAR_SPEED_LOW`, `CAR_SPEED_HIGH`}；返回值 0 成功、非 0 失败。

### 定距 / 定角接口（开环定时，执行后自动到时停车）

```c
// 定距(直线距离, 单位 mm)
int car_forward_distance_mm(uint32_t distance_mm, car_speed_t speed);
int car_backward_distance_mm(uint32_t distance_mm, car_speed_t speed);
int car_strafe_left_distance_mm(uint32_t distance_mm, car_speed_t speed);
int car_strafe_right_distance_mm(uint32_t distance_mm, car_speed_t speed);
int car_diag_front_left_distance_mm(uint32_t distance_mm, car_speed_t speed);   // 45°
int car_diag_front_right_distance_mm(uint32_t distance_mm, car_speed_t speed);
int car_diag_rear_left_distance_mm(uint32_t distance_mm, car_speed_t speed);
int car_diag_rear_right_distance_mm(uint32_t distance_mm, car_speed_t speed);
// 斜向定距 + 角度(30/45/60)
int car_diag_front_left_distance_mm_angle(uint32_t distance_mm, car_speed_t speed, uint16_t angle_deg);
int car_diag_front_right_distance_mm_angle(uint32_t distance_mm, car_speed_t speed, uint16_t angle_deg);
int car_diag_rear_left_distance_mm_angle(uint32_t distance_mm, car_speed_t speed, uint16_t angle_deg);
int car_diag_rear_right_distance_mm_angle(uint32_t distance_mm, car_speed_t speed, uint16_t angle_deg);
// 定角(转过的角度, 单位度)
int car_turn_left_angle_deg(uint16_t angle_deg, car_speed_t speed);   // 弧线转弯
int car_turn_right_angle_deg(uint16_t angle_deg, car_speed_t speed);
int car_spin_left_angle_deg(uint16_t angle_deg, car_speed_t speed);   // 原地自转
int car_spin_right_angle_deg(uint16_t angle_deg, car_speed_t speed);
```

**参数取值**

- `distance_mm`：直线距离，单位 **mm**，`uint32_t`。斜向指起点到终点的**斜线直线距离**，
  非横/纵投影。0 表示不动。
- `angle_deg`（定角接口 turn/spin）：转过的角度，单位**度**，`uint16_t`。
- `angle_deg`（斜向接口 diag）：方向偏转角，**仅 30/45/60 有效**，其它按 45 处理。
- 换算原理：`时长(ms) = (distance_mm − coast) / 速度标定`；到时软定时器回调 `car_stop`。
  斜向 `coast=0`（实测无固定滑行，误差成比例，靠速度标定修正）。
- 开环无反馈，实测精度约 **±10%**（受地面阻力、启停爬坡影响）。

### 标定参数 `car_motion_calib_t` 与默认值

开环精度全靠这组实测标定值（`car_motion.c` 顶部 `*_DEFAULT` 宏）：

| 字段 | 默认值 | 含义 |
|------|--------|------|
| `wheel_diameter_mm` | 45 | 轮径(仅参考) |
| `linear_mm_per_s_low` / `_high` | 53 / 93 | 直行速度 mm/s |
| `strafe_mm_per_s_low` / `_high` | 48 / 75 | 平移速度 mm/s |
| `diag_mm_per_s_low` / `_high` | 68 / 76 | 斜向合速度 mm/s(实测标定) |
| `turn_deg_per_s_low` / `_high` | 15 / 37 | 弧线转弯角速度 °/s |
| `spin_deg_per_s_low` / `_high` | 50 / 125 | 原地自转角速度 °/s |
| `turn_inner_permille` | 300 | 弧线转弯偏航强度(千分比) |
| `strafe_yaw_permille` | 100 | 平移偏航前馈补偿(千分比) |
| `diag_yaw_permille` | 50 | 斜向偏航前馈补偿(千分比, 约平移一半) |
| `diag_coast_mm` | 0 | 斜向定距滑行补偿 mm |

运行期可用 setter（`car_motion_set_*`）或 shell `car cfg` 调整。**改动不持久，重启恢复
默认**；最终值需写回源码 `*_DEFAULT` 宏。

---

## L3 意图/交互层

### 语音关键字控车 `voice_car_control.h`

```c
void voice_car_control_init(void);   // 订阅云端 ASR 文本, 关键字匹配控车
```

- 订阅云端 ASR，缓存整句、在 `VOICE_MSG_CLOUD_IAT_END` 时统一匹配一次
  （避免增量识别阶段被"前/后/左/右"短词误触发）。
- **模糊匹配**：先判方向（左/右）+ 动作类别，组合出具体动作，不依赖整词。

**动作匹配（优先级从高到低）**

| 类别 | 关键字(任一命中) | 附加量 | 调用 |
|------|------------------|--------|------|
| 停止 | 停/停车/停下/停止/刹车/别动/不要动 | — | `car_stop` |
| 斜向 | 左前/右前/左后/右后 | 角度+距离 | `car_diag_*[_distance_mm]_angle` |
| 原地 | 原地/自转/旋转/转圈 + 左/右 | 角度 | `car_spin_*[_angle_deg]` |
| 平移 | 平移/横移/侧移/平行/螃蟹 + 左/右 | 距离 | `car_strafe_*[_distance_mm]` |
| 转弯 | 转/拐/偏 + 左/右 | 角度 | `car_turn_*[_angle_deg]` |
| 后退 | 后退/倒退/往后/向后/退后/倒车/后撤 | 距离 | `car_backward[_distance_mm]` |
| 前进 | 前进/往前/向前/前行/直行/直走/开动/出发/启动 | 距离 | `car_forward[_distance_mm]` |

**速度关键字**（默认低速）：
- 高速：快/高速/快速/快点/加速/提速/再快/更快/飞快/全速/最快/冲 …
- 低速：慢/低速/慢速/慢点/减速/降速/再慢/更慢/龟速/最慢 …

**数量提取**：
- 距离：识别"米/厘米/公分"+ 中文或阿拉伯数字（如"20厘米""一米"）。
- 角度：识别"度"+ 数字。斜向角度会**吸附到最近的 30/45/60 档**（<38→30，38~52→45，>52→60）。

**示例**："左前 30 度移动 20 厘米" / "慢慢向左平移 15 公分" / "原地右转 90 度" / "快速前进一米"

### MCP 工具 `ls.car_move`（供云端大模型意图识别，`mcp_tool_car.c`）

- 参数 `action`（枚举，别名经归一化）：`forward` / `backward` / `turn_left` /
  `turn_right` / `spin_left` / `spin_right` / `strafe_left` / `strafe_right` / `stop`。
- 参数 `speed`：`"low"` / `"high"`，可选，默认 `low`。
- 每个 action 带中英文别名与中文 prompt，云端语义引擎据此选择填参。
- **注意**：MCP 工具目前**仅覆盖 8 个基础动作**，尚未暴露斜向/定距/定角
  （这些当前只在 L2 与语音层可用）。

---

## 调试 shell 命令

```
# L1 舵机直控
servo <id> <dps>            # 设舵机 id(1-4) 转速(±1000, 度/秒)
servo us <id> <脉宽us>      # 直接输出脉宽(500-2500, PWM后端调试)
servo stop                  # 停全部

# L2 即时动作(默认 low)
car fwd|back|left|right|spinl|spinr|strafel|strafer [low|high]
car fl|fr|bl|br [deg(30/45/60)] [low|high]        # 斜向, deg 默认45

# L2 定距(mm) / 定角(度)
car fwdmm|backmm|strafelmm|strafermm <mm> [low|high]
car flmm|frmm|blmm|brmm <mm> [deg(30/45/60)] [low|high]
car turnldeg|turnrdeg|spinldeg|spinrdeg <deg> [low|high]
car stop

# L2 标定(运行期临时, 重启复位)
car cfg show                                  # 打印全部标定值
car cfg wheel <mm>
car cfg linear_low|linear_high <mmps>
car cfg strafe_low|strafe_high <mmps>
car cfg diag_low|diag_high <mmps>
car cfg turn_low|turn_high|spin_low|spin_high <degps>
car cfg turn_inner|strafe_yaw|diag_yaw <permille>
car cfg diag_coast <mm>
car cfg layout axle|diag                      # 平移轮组布局
car cfg spin_layout side|diag                 # 原地转布局
```

**标定流程示例**（斜向速度）：`car flmm 200 low` → 量实际 mm → 按比例调
`car cfg diag_low <新值>` → 复测 → 确认后写回源码 `CAR_DIAG_MMPS_LOW_DEFAULT`。

## 配置切换（舵机类型）

`apps/arcs-mini/prj.conf`：
```
CONFIG_CAR_SERVO_PWM=y   # PWM 舵机(默认)
# CONFIG_CAR_SERVO_BUS=y # 串口总线舵机
```

## 相关文件

| 层 | 文件 |
|----|------|
| L1 抽象/分发 | `services/servo_bus.c` `servo_bus.h` `servo_backend.h` |
| L1 PWM 后端 | `services/servo_backend_pwm.c` |
| L1 串口后端 | `services/servo_backend_bus.c` |
| L2 小车运动 | `services/car_motion.c` `car_motion.h` |
| L3 语音关键字 | `services/voice_car_control.c` `voice_car_control.h` |
| L3 MCP 工具 | `mcp-tools/mcp_tool_car.c` |
| 接线对照 | `lianxian.txt` |
