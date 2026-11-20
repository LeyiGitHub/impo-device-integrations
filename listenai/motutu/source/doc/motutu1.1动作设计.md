# motutu1.1 动作设计

## 1. 当前分支与编译结果

- 基线分支：`feature/xiaoche`
- 新分支：`feature/motutu1.1`
- 编译命令：

```powershell
.\build.ps1 -S .\apps\arcs-mini -B build-motutu1.1 -DBOARD=arcs_mini
```

- 编译结果：成功
- 产物路径：`build-motutu1.1/arcs-mini.bin`

## 2. 当前 4 路舵机接线与控制现状

`feature/xiaoche` 这套控制已经把 4 路舵机固定映射到 `PA04~PA07`：

- ID1 -> `PA04`
- ID2 -> `PA05`
- ID3 -> `PA06`
- ID4 -> `PA07`

关键位置：

- 轮位/ID 映射：`apps/arcs-mini/services/car_motion.c`
- 后端抽象：`apps/arcs-mini/services/servo_backend.h`
- PWM 舵机后端：`apps/arcs-mini/services/servo_backend_pwm.c`
- 公共舵机接口：`apps/arcs-mini/services/servo_bus.c`
- 构建配置：`apps/arcs-mini/prj.conf`

当前构建配置已经选择 PWM 后端：

- `CONFIG_CAR_SERVO_PWM=y`
- `CONFIG_CAR_SERVO_BUS` 未开启

说明：

1. 现在底层已经不是串口总线舵机后端，而是 4 路独立 PWM。
2. 但上层 `car_motion` 仍然是按“小车连续旋转/电机模式”封装的。
3. `servo_backend_pwm.c` 已支持直接输出指定脉宽 `servo_backend_set_pulse_us()`，这正是切到普通位置舵机模式的关键基础。

## 3. motutu1.1 与 xiaoche 的核心差异

`xiaoche`：

- 4 个连续旋转舵机
- 控制目标是速度
- 接口是 `servo_set_speed(id, dps)`

`motutu1.1`：

- 4 个普通位置舵机
- 控制目标是角度/姿态
- 需要把“目标角度”转换成 PWM 脉宽

因此，`motutu1.1` 不能直接复用 `car_motion.c` 这套“前进=四轮速度混控”的模型，而应该新建一个“小狗关节动作层”。

## 4. 建议的 4 舵机关节定义

如果保持和小车一致的 4 路连线，建议把 4 个舵机定义为四条腿的单自由度髋关节：

- ID1 / `PA04` -> 左前腿
- ID2 / `PA05` -> 右前腿
- ID3 / `PA06` -> 左后腿
- ID4 / `PA07` -> 右后腿

每条腿只做一个主摆动自由度，优先实现：

- 前后摆腿
- 左右姿态偏移
- 起身/趴下
- 低速步态
- 简单翻滚/翻跟头动作

备注：

- 4 个舵机只能做非常基础的四足动作。
- 没有膝关节时，步态会更像“摆腿小狗”或“桌面玩具狗”，而不是稳定的全地形机器狗。

## 5. 建议新增的软件分层

建议不要继续扩展 `car_motion.c`，而是新增一套独立模块：

- `apps/arcs-mini/services/motutu_motion.h`
- `apps/arcs-mini/services/motutu_motion.c`

底层建议补两个接口：

```c
int servo_set_pulse_us(uint8_t id, uint32_t pulse_us);
int servo_set_angle_deg(uint8_t id, int16_t angle_deg);
```

其中：

- `servo_set_pulse_us()` 可以直接封装 `servo_backend_set_pulse_us()`
- `servo_set_angle_deg()` 负责把角度映射到脉宽

建议角度映射规则：

```c
500us   -> -90 deg
1500us  ->   0 deg
2500us  -> +90 deg
```

实际范围要按舵机机械极限和装配姿态单独校准，建议每个关节都保留：

- 中位脉宽
- 最小脉宽
- 最大脉宽
- 正反向符号

建议配置结构：

```c
typedef struct {
    uint8_t id;
    int8_t dir;
    uint16_t pulse_center_us;
    uint16_t pulse_min_us;
    uint16_t pulse_max_us;
    int16_t angle_min_deg;
    int16_t angle_max_deg;
} motutu_joint_cfg_t;
```

## 6. 动作控制建议

### 6.1 站立

先定义一个默认站立姿态：

- 左前腿：微前摆
- 右前腿：微前摆
- 左后腿：微后摆
- 右后腿：微后摆

示意：

```text
LF = +10
RF = +10
LR = -10
RR = -10
```

作用：

- 让机身重心居中
- 给前进/后退留出摆动空间

### 6.2 前进

4 舵机的小狗不适合做复杂 trot/gallop，建议第一版用交替摆腿步态：

相位 A：

- 左前、右后前摆
- 右前、左后后摆

相位 B：

- 左前、右后后摆
- 右前、左后前摆

示意：

```text
phase A: LF=+25 RF=-25 LR=-25 RR=+25
phase B: LF=-25 RF=+25 LR=+25 RR=-25
```

通过定时在 A/B 两个姿态之间切换，就能形成一个非常基础的前进步态。

### 6.3 后退

后退就是把前进相位反过来：

```text
phase A: LF=-25 RF=+25 LR=+25 RR=-25
phase B: LF=+25 RF=-25 LR=-25 RR=+25
```

### 6.4 左转弯

左转不建议像小车那样“左右轮差速”，而建议做不对称步态：

- 左侧腿摆幅变小
- 右侧腿摆幅变大

示意：

```text
phase A: LF=+10 RF=-30 LR=-10 RR=+30
phase B: LF=-10 RF=+30 LR=+10 RR=-30
```

这样整体会向左偏转。

### 6.5 右转弯

与左转镜像：

```text
phase A: LF=+30 RF=-10 LR=-30 RR=+10
phase B: LF=-30 RF=+10 LR=+30 RR=-10
```

### 6.6 原地抖动/摇尾替代动作

虽然没有尾巴舵机，但可以做“交互动作”：

- 左右交替摆身
- 前后点头
- 快速蹬腿

这类动作实现简单，也很适合作为语音反馈或情绪动作。

### 6.7 翻跟头

4 舵机纯一自由度结构下，翻跟头不一定能稳定实现，但可以尝试两类动作：

#### 方案 A：前扑翻滚

步骤：

1. 四腿先收拢到蓄力姿态
2. 前腿快速前摆、后腿快速后摆
3. 借助机身惯性完成前滚

这个方案强依赖：

- 机身重心
- 舵机扭矩
- 地面摩擦
- 电池重量分布

#### 方案 B：侧翻

步骤：

1. 一侧两条腿快速朝同方向大角度摆动
2. 另一侧反向配合
3. 通过重心偏移实现翻侧

对 4 舵机小机器狗来说，侧翻往往比完整前空翻更现实。

结论：

- “翻跟头”可以尝试
- 但更适合作为实验动作，不应当第一版就当作稳定能力

## 7. 推荐的动作实现方式

建议把动作拆成“关键帧 + 时间”：

```c
typedef struct {
    int16_t lf_deg;
    int16_t rf_deg;
    int16_t lr_deg;
    int16_t rr_deg;
    uint16_t hold_ms;
} motutu_pose_t;
```

然后由一个统一执行器按顺序播放：

```c
int motutu_play_pose(const motutu_pose_t *pose);
int motutu_play_sequence(const motutu_pose_t *seq, uint16_t count, bool loop);
```

这样：

- 站立是单帧
- 前进/后退/转弯是循环两帧或四帧
- 翻滚是一次性多帧动作组

## 8. 第一版建议优先级

建议按下面顺序推进：

1. 先把 4 个舵机的角度控制打通
2. 做关节中位/方向校准
3. 做 `stand`
4. 做 `sit/down`
5. 做 `walk_forward`
6. 做 `walk_backward`
7. 做 `turn_left` / `turn_right`
8. 最后再尝试 `flip`

## 9. 建议新增的 shell 调试命令

建议新增一个 `dog` 调试命令，而不是继续复用 `car`：

```text
dog stand
dog down
dog pose <lf> <rf> <lr> <rr>
dog walk
dog back
dog left
dog right
dog flip
dog stop
```

其中最关键的是：

```text
dog pose <lf> <rf> <lr> <rr>
```

它能让现场调姿态非常直接，是后续所有动作组调试的基础。

## 10. 实施结论

基于当前 `feature/motutu1.1` 分支：

1. 硬件连线可以继续沿用 `xiaoche` 的 `PA04~PA07`
2. 底层 PWM 输出能力已经具备
3. 但上层必须从“速度控制”切换到“角度/姿态控制”
4. 最合适的做法是新增 `motutu_motion` 模块，按关键帧动作组驱动 4 个舵机
5. 前进、后退、左转、右转都可以实现
6. 翻跟头可以尝试，但成功率会强依赖机械结构和重心，建议放到后面专项调试
