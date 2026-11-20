# Trae 修改总结

## 1. 背景与目标

本轮修改围绕 `arcs-mini` 机器人车控链路展开，核心目标有 4 个：

1. 排查为什么音量 MCP 能正常调用，而车控 MCP 不能稳定被云端选中。
2. 在保留 MCP 能力的前提下，恢复并增强本地 ASR 关键词控车，先保证车能动。
3. 修复麦克纳姆轮平移/旋转/转向方向错乱、左转锁死、定距精度差等底层运动问题。
4. 修复本地车控成功后，云端仍播报“功能不可使用”，并导致 session 提前结束、设备进入 idle 的问题。

## 2. 问题定位结论

### 2.1 MCP 框架本身没有坏

- 服务端整体流程仍是标准 MCP 调用链：`initialize -> tools/list -> tools/call`
- 固件端也确实注册并上报了车控工具
- 设备日志确认工具清单里存在：
  - `ls.set_volume`
  - `ls.control_car`
  - `ls.car_move`

### 2.2 车控 MCP 不工作，主要不是“没注册”，而是“云端没选”

- 音量工具更容易被云端 Planner 命中
- 车控工具虽然存在，但云端对“让小车前进/左转/平移”等指令没有稳定下发 `tools/call`
- 因此本轮策略改为：
  - 保留并增强 MCP 车控能力
  - 同时恢复本地 ASR 关键词兜底，保证现场可用性

### 2.3 原有本地处理方案有两个体验问题

- 本地命中关键词后，动作虽然执行了，但云端仍会继续下发“功能不可使用”的兜底 TTS
- 之前通过 `VOICE_MSG_CLOUD_SESSION_FINISHED` 粗暴终止 session，虽然能拦住 TTS，但会让设备直接进入 idle，必须重新唤醒

## 3. 代码修改总览

本轮实际修改的主要文件如下：

- `apps/arcs-mini/main.c`
- `apps/arcs-mini/mcp-tools/mcp_tool_car.c`
- `apps/arcs-mini/services/car_motion.c`
- `apps/arcs-mini/services/car_motion.h`
- `apps/arcs-mini/services/voice_car_control.c`
- `apps/arcs-mini/services/voice_car_control.h`
- `apps/arcs-mini/voice_player.c`
- `src/server/lschat_server/mcp/mcp.c`

另外：

- `apps/arcs-mini/version` 在编译过程中有更新

## 4. 服务端 MCP 修改

文件：`src/server/lschat_server/mcp/mcp.c`

### 4.1 强化 `initialize.instructions`

在 `mcp_instructions_get()` 中补充了更明确的工具路由说明：

- 用户调节音量时，优先调用 `ls.set_volume`
- 用户要求控制小车/车子/车辆前进、后退、左转、右转、原地旋转、横移、停车时，必须优先调用 `ls.control_car` 或 `ls.car_move`
- 不允许只返回自然语言说明
- 车控默认速度使用 `low`，明确说“快速/高速”时用 `high`

### 4.2 修改目的

这部分不是修复底层执行，而是尽量提升云端模型“愿意选车控工具”的概率。

## 5. 固件端 MCP 车控工具修改

文件：`apps/arcs-mini/mcp-tools/mcp_tool_car.c`

### 5.1 增强 action 归一化

把中英文多种说法统一映射到标准动作：

- `forward`
- `backward`
- `turn_left`
- `turn_right`
- `spin_left`
- `spin_right`
- `strafe_left`
- `strafe_right`
- `stop`

支持的中文别名包括但不限于：

- 前进、往前、向前
- 后退、倒退、向后
- 左转、右转、拐左、拐右
- 原地左转、原地右转
- 向左平移、向右平移、左移、右移
- 停止、停车、停下

### 5.2 增强 speed 容错

`speed` 同时兼容：

- 英文：`low` / `high`
- 中文：低速 / 高速 / 慢 / 快
- 数字：大于 50 视为高速

### 5.3 强化工具描述

在 `tools/list` 返回的 schema 描述中，显式写入中文使用场景和动作区别：

- `turn_left/right` 表示差速转弯
- `spin_left/right` 表示原地旋转
- `strafe_left/right` 表示麦克纳姆横移

### 5.4 保证错误可见

- 增加 `car_motion_is_ready()` 检查
- 底层执行失败时返回错误，不再“假成功”

### 5.5 保留兼容别名

- 车控沿用/保留 `ls.car_move`
- 同时补充 `ls.control_car` 作为别名入口，降低云端选错的概率

## 6. 本地 ASR 关键词控车修改

文件：

- `apps/arcs-mini/services/voice_car_control.c`
- `apps/arcs-mini/services/voice_car_control.h`
- `apps/arcs-mini/main.c`

### 6.1 恢复本地关键词控车

在 `main.c` 中保留初始化：

- `car_motion_init()`
- `voice_car_control_init()`

这样即使云端 MCP 仍未触发，设备也可以通过本地 ASR 直接控车。

### 6.2 从“增量触发”改为“整句触发”

本地 ASR 逻辑改为：

- 订阅 `VOICE_MSG_CLOUD_IAT_START/UPDATE/END`
- 在 `UPDATE` 阶段缓存整句文本
- 在 `IAT_END` 阶段统一匹配

这样可以避免在增量识别阶段被“前/左/右”等短词误触发。

### 6.3 增强关键词覆盖范围

新增/恢复了以下动作匹配：

- 停止：停车、停下、停止、刹车、别动
- 前进：前进、往前、向前、往前开、直行、出发
- 后退：后退、倒退、往后、向后、倒车
- 左转：左转弯、左转、向左转、往左转、拐左
- 右转：右转弯、右转、向右转、往右转、拐右
- 原地左转：原地左转、原地左、左自转、左旋转
- 原地右转：原地右转、原地右、右自转、右旋转
- 左横移：向左平移、左平移、向左横移、左横移、左移
- 右横移：向右平移、右平移、向右横移、右横移、右移

### 6.4 支持带数值和单位的指令

新增了对中文数字、阿拉伯数字、距离单位、角度单位的解析，支持例如：

- 前进一米
- 后退半米
- 左转九十度
- 右转 45 度
- 向左平移二十厘米
- 向右横移 0.5 米

### 6.5 数值解析能力

支持：

- 阿拉伯数字：`1`、`0.5`、`45`
- 中文数字：一、二、三、十、百、两、半、九十、二十
- 单位：
  - 距离：米、厘米、公分
  - 角度：度

## 7. 车运动底层重构

文件：

- `apps/arcs-mini/services/car_motion.c`
- `apps/arcs-mini/services/car_motion.h`

### 7.1 所有动作接口改为返回 `int`

原来部分动作更偏“直接下发，不关心结果”，现在统一改为返回值接口，便于：

- MCP 向上返回失败原因
- 本地 ASR 在失败时不误判为执行成功
- shell 调试命令精确打印返回值

### 7.2 增加就绪检查

新增 `car_motion_is_ready()`，用于在执行前确认：

- 舵机总线初始化完成
- PWM / servo 层可用

### 7.3 增加自动停车定时器

引入 FreeRTOS 软件定时器，在定距/定角动作执行后自动停车，支持开环控制。

### 7.4 增加定距/定角接口

新增接口包括：

- `car_forward_distance_mm()`
- `car_backward_distance_mm()`
- `car_strafe_left_distance_mm()`
- `car_strafe_right_distance_mm()`
- `car_turn_left_angle_deg()`
- `car_turn_right_angle_deg()`
- `car_spin_left_angle_deg()`
- `car_spin_right_angle_deg()`

### 7.5 从“理论轮径推导”切换到“经验速度模型”

由于实车与理论值偏差很大，原来按轮径和舵机速度直接估算距离/角度，误差非常明显。

现在改成可校准的经验参数：

- `linear_mm_per_s_low/high`
- `strafe_mm_per_s_low/high`
- `turn_deg_per_s_low/high`
- `spin_deg_per_s_low/high`
- `turn_inner_permille`

当前默认值基于轮径 `45mm` 和现场试车经验给出，后续仍需继续标定。

### 7.6 解决“左转时一侧锁死”

之前左/右转的实现接近“内侧不动、外侧高速”，容易出现一边锁死。

现在改为：

- 外侧轮更快
- 内侧轮保留非零速度

即通过 `turn_inner_permille` 控制内外轮速比例，实现更平滑的差速转弯。

### 7.7 增加横移布局可切换

为适配当前这台麦轮车实际装法，保留两套横移混控：

- `axle`
- `diag`

默认当前使用：

- `strafe_layout = axle`

### 7.8 增加原地旋转布局可切换

增加：

- `spin_layout = side`
- `spin_layout = diag`

默认当前使用：

- `spin_layout = diag`

### 7.9 根据板上反馈再次修正左右语义

在实车验证中发现早期的左右/旋转语义与实际车轮装法不一致，后续又做了二次修正：

- `car_turn_left()` 改为左侧更快、右侧更慢
- `car_turn_right()` 改为右侧更快、左侧更慢
- `car_spin_left()` / `car_spin_right()` 的轮速组合按当前车体装法重新交换

这一轮修正后，`spin_left` 的现场表现已经恢复正确。

## 8. shell 调试与校准能力增强

文件：`apps/arcs-mini/services/car_motion.c`

### 8.1 新增/增强 `car` shell 命令

支持以下调试命令：

```shell
car cfg show
car cfg layout axle|diag
car cfg spin_layout side|diag
car cfg wheel <mm>
car cfg linear_low|linear_high <mmps>
car cfg strafe_low|strafe_high <mmps>
car cfg turn_inner <permille>
car cfg turn_low|turn_high|spin_low|spin_high <value>

car fwd|back|left|right|spinl|spinr|strafel|strafer [low|high]
car fwdmm|backmm|strafelmm|strafermm <mm> [low|high]
car turnldeg|turnrdeg|spinldeg|spinrdeg <deg> [low|high]
car stop
```

### 8.2 作用

这些命令用于现场验证：

- 单动作方向是否正确
- 横移/旋转布局是否匹配当前车体
- 距离和角度参数是否需要重标定

## 9. TTS 抑制与 session 行为修复

文件：

- `apps/arcs-mini/services/voice_car_control.c`
- `apps/arcs-mini/services/voice_car_control.h`
- `apps/arcs-mini/voice_player.c`

### 9.1 放弃“执行后直接结束 session”的旧方案

旧方案是在本地关键词命中后直接发送：

- `VOICE_MSG_CLOUD_SESSION_FINISHED`

问题是：

- 能拦住云端兜底 TTS
- 但会提前结束整轮会话
- 设备进入 idle，必须重新唤醒

### 9.2 改为“一次性吞掉下一条云端 TTS”

新的处理方式：

1. 本地车控成功执行后，在 `voice_car_control.c` 里设置一次性 suppress 标记
2. `voice_player.c` 收到 `VOICE_MSG_CLOUD_TTS_URL` 时先检查这个标记
3. 如果标记存在，则直接吞掉本轮云端 TTS，并主动发布 `VOICE_MSG_PLAYER_TTS_STOPED`
4. 不再结束整个 session

### 9.3 预期收益

- 本地车控执行后，不再听到“功能不可使用”
- 不再因为拦截 TTS 而把整轮语音 session 提前打断
- 用户执行完一个动作后，不需要重新唤醒设备

## 10. 编译、烧录与联调过程

### 10.1 编译

本轮修改后已完成多次编译，主要用于跟进实车方向修正。

### 10.2 烧录

使用 ADB 烧录 `app` 分区为主。

过程中发现 `adb_download.ps1` 在切换 recovery 时，存在固定问题：

- `adb.exe : error: closed`

因此实际采用的更稳定流程是：

1. 手动让设备进入 recovery
2. 再执行 `adb_download.ps1 -S res\arcs-mini app`

### 10.3 运行日志

已多次通过 ADB shell 抓日志确认：

- 设备正常在线
- MCP 工具已上报
- shell 调试命令可执行

## 11. 当前板上验证结果

截至当前，对最新固件的现场验证结果如下。

### 11.1 已验证通过/基本通过

- `car spinldeg 45 low`
  - 用户反馈：已表现为原地左转
  - 结论：`spin_left` 当前语义已经修正正确

### 11.2 已改善，但仍建议继续确认

- `car turnldeg 45 low`
  - 用户反馈：左边斜 30 度前进，左右两边轮胎都向前，左边转速比右边快
  - 结论：已经不再出现“一侧锁死”旧问题，当前更接近“左弧线转弯”
  - 是否完全符合用户预期，还需要继续现场确认

### 11.3 还未完成最终验证

- “前进一米 / 后退一米 / 横移一米 / 左转九十度” 的精度标定
- 本地关键词命中后，云端“功能不可使用”TTS 是否已被稳定吞掉
- 执行动作后，设备是否还会提前进入 idle

## 12. 当前剩余待办

后续建议按下面顺序继续联调：

1. 语音验证 `前进一米`
   - 看是否执行本地动作
   - 看是否还会播“没有这个功能”
   - 看动作后是否仍进入 idle
2. 标定直行距离
   - 根据实车表现调 `linear_low/high`
3. 标定横移距离
   - 根据实车表现调 `strafe_low/high`
4. 标定转向/旋转角速度
   - 调 `turn_low/high`
   - 调 `spin_low/high`
   - 必要时继续调 `turn_inner`
5. 如平移方向仍异常，继续在 `axle/diag` 布局之间切换并观察

## 13. 本轮修改的总体结论

本轮已经完成了“先恢复可用，再逐步校准”的核心闭环：

- 车控 MCP 能力保留
- 服务端 prompt / instructions 已增强
- 固件端车控工具描述、容错、别名已增强
- 本地 ASR 关键词控车已恢复并扩展到定距/定角
- 底层车运动已重构为可校准的开环控制
- 左转锁死问题已修正
- 原地左旋方向已在板上验证通过
- 云端兜底 TTS 改为一次性抑制，避免直接结束 session

仍未完全收口的部分，主要集中在：

- 定距/定角精度标定
- 左转弧线是否完全符合预期
- 本地车控后的 TTS 抑制和 idle 行为是否全部稳定
