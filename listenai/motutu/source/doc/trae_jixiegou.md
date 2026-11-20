# motutu1.1 机械狗改动与调试记录

## 1. 背景

- 基于分支 `feature/xiaoche` 新建分支 `feature/motutu1.1`
- 目标对象从“小车连续旋转舵机底盘”切换为“4 路普通角度舵机机器狗”
- 连线沿用 `xiaoche` 的 4 路舵机输出
- 当前仍使用 `arcs-mini` 工程进行编译、烧录和 ADB shell 调试

## 2. 代码层主要改动

### 2.1 新增机器狗动作层

新增文件：

- `apps/arcs-mini/services/motutu_motion.h`
- `apps/arcs-mini/services/motutu_motion.c`

主要内容：

- 定义 4 个关节：
  - `lf` 左前
  - `rf` 右前
  - `lr` 左后
  - `rr` 右后
- 建立角度姿态结构 `motutu_pose_t`
- 提供基础动作接口：
  - `motutu_motion_init()`
  - `motutu_stand()`
  - `motutu_down()`
  - `motutu_forward()`
  - `motutu_backward()`
  - `motutu_turn_left()`
  - `motutu_turn_right()`
  - `motutu_flip()`
- 新增 `dog` shell 命令用于现场调试

### 2.2 扩展舵机控制接口

修改文件：

- `apps/arcs-mini/services/servo_bus.h`
- `apps/arcs-mini/services/servo_bus.c`

新增能力：

- `servo_set_pulse_us()`
- `servo_set_angle_deg()`

作用：

- 从原来偏小车“速度/连续旋转”调法，补充为适合机器狗的“绝对角度控制”
- 支持直接把指定舵机打到某个角度，例如 `90° / 100° / 80°`

### 2.3 把 motutu 初始化接入主流程

修改文件：

- `apps/arcs-mini/main.c`

作用：

- 启动时初始化机器狗动作模块
- 早期版本尝试过开机进入 `stand`
- 后续为便于机械结构调整，改为开机先回到统一中位

### 2.4 新增语音关键词控制

新增文件：

- `apps/arcs-mini/services/voice_motutu_control.h`
- `apps/arcs-mini/services/voice_motutu_control.c`

修改文件：

- `apps/arcs-mini/main.c`
- `apps/arcs-mini/voice_player.c`

实现内容：

- 恢复并新增机器狗本地 ASR 关键词匹配
- 支持动作关键词：
  - 站立
  - 趴下
  - 前进
  - 后退
  - 左转
  - 右转
  - 翻跟头
- 支持基础步数/速度词解析
- 本地动作命中后抑制一条云端兜底 TTS，避免播报“没有这个功能”

### 2.5 接入构建系统

修改文件：

- `apps/arcs-mini/services/CMakeLists.txt`

作用：

- 将 `motutu_motion.c`
- `voice_motutu_control.c`

加入应用构建

## 3. shell 调试命令

当前新增/使用过的调试命令包括：

### 3.1 机器狗动作命令

- `dog stand`
- `dog down`
- `dog walk <steps> <slow|normal|fast>`
- `dog back <steps> <slow|normal|fast>`
- `dog left <steps> <slow|normal|fast>`
- `dog right <steps> <slow|normal|fast>`
- `dog flip`

### 3.2 姿态与单关节调试命令

- `dog home`
- `dog pose <lf> <rf> <lr> <rr>`
- `dog joint <lf|rf|lr|rr|1|2|3|4> <deg>`
- `dog servo <1|2|3|4|lf|rf|lr|rr> <0-180>`
- `dog test <1|2|3|4|lf|rf|lr|rr>`

### 3.3 校准命令

- `dog calib show`
- `dog calib dir <joint> <1|-1>`
- `dog calib center <joint> <us>`
- `dog calib limit <joint> <min_us> <max_us>`
- `dog calib angle <joint> <min_deg> <max_deg>`

### 3.4 舵机层命令

- `servo abs <id> <0-180>`

## 4. 启动归位逻辑调整

用户反馈：

- 开机后四条腿初始角度不一致
- 不利于先调整机械结构

处理：

- 将启动后的默认舵机姿态改为统一回到 `90°`
- 后续又在动作结束后增加“自动回中位”

当前效果：

- 上电或动作结束后，四路舵机会尽量回到统一的 `90°` 中位
- 便于肉眼观察、调整机械装配和做单关节方向校验

## 5. 对单个舵机控制方向的现场测试结论

在四条腿都归到 `90°` 后，逐个测试了 `100°` 与 `80°` 相对 `90°` 的前后方向。

### 5.1 左前腿 `lf`

- `100°`：朝后约 `10°`
- `80°`：朝前约 `10°`

### 5.2 右前腿 `rf`

- `100°`：朝前约 `10°`
- `80°`：朝后约 `10°`

### 5.3 左后腿 `lr`

- `100°`：朝后约 `10°`
- `80°`：朝前约 `10°`

### 5.4 右后腿 `rr`

- `100°`：朝前约 `10°`
- `80°`：朝后约 `10°`

### 5.5 原子方向总结

最终确认：

- 左侧腿：**角度增大 -> 朝后**
- 右侧腿：**角度增大 -> 朝前**

这说明：

- 单腿控制链路是通的
- 左右侧方向是镜像关系
- 当前问题不在“单个舵机不能控制”，而在“动作编排不符合这套机构”

## 6. 前进动作调试过程

### 6.1 第一版现象

测试命令：

- `dog walk 14 normal`

现场反馈：

- 抬脚幅度太大
- 节拍太快
- 几乎不前进
- 动作结束不回位

### 6.2 第二版调整

修改点：

- 降低步态摆幅
  - `slow` 从 `18` 降到 `8`
  - `normal` 从 `26` 降到 `12`
  - `fast` 从 `34` 降到 `16`
- 放慢节拍
  - `slow` 从 `280ms` 调到 `420ms`
  - `normal` 从 `180ms` 调到 `320ms`
  - `fast` 从 `120ms` 调到 `220ms`
- `walk/back/left/right` 执行结束后自动回 `90°`

现场反馈：

- 摆腿没那么大、没那么快
- 能回到 `90°`
- 但会朝左大幅转向，仍然不前进

### 6.3 第三版调整

判断：

- 说明问题已不是“幅度太大”
- 而是原前进步态相位本身错误，前后腿互相对打，导致更像原地转向

修改点：

- 改写 `motutu_forward()` / `motutu_backward()` 相位
- 由“前后交叉对打”改为“整体向后划 / 整体回摆”

现场反馈：

- 还是没有前进
- 动作很生硬
- 像“机械舞”

### 6.4 第四版调整

修改点：

- 在 `motutu_play_sequence()` 中加入插值过渡
- 关键帧之间不再硬切换
- 新增“单腿慢推、整体快回”的试探式前进序列

目的：

- 先消除“生硬硬切”的观感
- 再观察在当前机构下是否存在哪怕轻微的前进趋势

## 7. 当前阶段性结论

### 7.1 已确认可用的部分

- 分支、构建、烧录链路正常
- 4 路舵机都能独立控制
- 能精确打到指定角度
- 能统一回到 `90°`
- 本地 shell 调试命令可用
- 本地语音关键词动作入口已接好

### 7.2 当前未解决的问题

- “前进”动作仍未形成有效位移
- 当前动作看起来更像节奏摆动，而不是实际步行
- 动作虽然已较前面平滑，但仍缺乏真实步态的推进逻辑

### 7.3 当前最重要的工程判断

从目前现场测试看，问题已经不再是软件最底层控制，而更像是**机构自由度本身不够**：

- 当前 4 路舵机基本都只在做“前后摆”
- 没有明显的“抬腿/落腿”自由度
- 没有抬腿时，腿在摆动过程中一直和地面接触
- 这样前摆和后摆很容易互相抵消，或者变成原地转向、抖动、机械舞

因此：

- 这套结构更适合做“姿态动作”
- 不一定适合做“真实前进步态”

## 8. 目前更适合落地的动作方向

在当前 4 自由度、且每条腿主要是单轴前后摆的前提下，更适合优先做：

- 站立
- 趴下
- 点头/摇摆
- 招手式节奏动作
- 左右扭动
- 翻滚/翻身类实验动作

不建议继续把大量时间压在“真实前进”上，除非：

- 重新确认机械结构是否其实还有抬腿自由度
- 或者增加新的舵机自由度

## 9. 如果要真正实现步行，建议的结构方向

如果后续目标是“机器狗稳定前进/后退/转弯”，建议至少满足下面一种条件：

### 方案 A：每条腿增加第二自由度

例如：

- 一个关节负责前后摆
- 一个关节负责抬腿/落腿

这样才能形成：

- 支撑相
- 摆动相

才能真正走起来

### 方案 B：改为轮足或滑足结构

如果不增加自由度，也可以考虑：

- 腿端增加轮子
- 腿端增加单向滑动结构

把“前后摆”转化成可重复推进

### 方案 C：将目标调整为“动作玩具狗”

如果就是 4 舵机单轴结构，也可以把目标定义成：

- 会站
- 会趴
- 会摆动
- 会转体
- 会做表演动作

这样更符合当前硬件能力

## 10. 后续建议

建议优先级如下：

1. 先确认这套机械结构是否存在未利用的第二自由度
2. 如果没有，就把目标调整为“姿态/表演动作狗”
3. 基于当前已完成的原子能力，优先打磨：
   - `stand`
   - `down`
   - `swing`
   - `left/right body twist`
   - `flip/roll`
4. 如果必须要“前进”，优先改结构，而不是继续只靠软件调关键帧

## 11. 当前相关文件

本轮机器狗相关的关键文件如下：

- `apps/arcs-mini/services/motutu_motion.h`
- `apps/arcs-mini/services/motutu_motion.c`
- `apps/arcs-mini/services/servo_bus.h`
- `apps/arcs-mini/services/servo_bus.c`
- `apps/arcs-mini/services/voice_motutu_control.h`
- `apps/arcs-mini/services/voice_motutu_control.c`
- `apps/arcs-mini/services/CMakeLists.txt`
- `apps/arcs-mini/main.c`
- `apps/arcs-mini/voice_player.c`

## 12. 当前文档用途

本文档用于沉淀：

- 已做过的代码改动
- 已验证过的原子方向
- 已尝试过的步态调整
- 当前工程判断和后续路线

避免后续继续重复试错。

## 13. H5 控制页地址显示闭环

本轮继续补了“怎么找到设备 IP / 怎么打开 H5 控制页”的闭环，目标是让局域网控制页面真正可被用户发现和访问。

### 13.1 WiFi IP 缓存与读取

在 `src/system/sys_wifi.h` / `src/system/sys_wifi.c` 中补了：

- `sys_wifi_get_ip_addr()`
- `sys_wifi_get_ip_string()`

处理方式：

- DHCP 成功时缓存当前 IPv4 地址
- WiFi 断开、DHCP 失败、主动 stop 时清空缓存
- 静态 IP 场景下也会在连接成功后读取当前地址

这样后续 Web 服务、语音显示、屏幕 UI 都可以直接复用同一份 IP 数据。

### 13.2 info 页面支持纯文本信息展示

原先 `model_qrcode.h` 里虽然有 `model_qrcode_set_text()` 声明，但没有实现；同时 `info` 页默认偏向“二维码页”，不适合只显示文本地址。

这次补了：

- `apps-ui/apps/llm/models/model_qrcode.h`
- `apps-ui/apps/llm/models/model_qrcode.c`
- `apps-ui/apps/llm/presenters/info_presenter.c`
- `apps-ui/apps/llm/views/info_view.c`

关键点：

- 新增 `QR_STATUS_CUSTOM_INFO`
- 实现 `model_qrcode_set_text()`
- 让 `info` 页在“纯文本模式”下不再等待二维码重试
- 当没有二维码图片时，自动切换成文本布局，适合显示：
  - `Motutu 控制页`
  - `IP: x.x.x.x`
  - `http://x.x.x.x:8080`

### 13.3 Web 服务主动弹出控制页地址

在 `apps/arcs-mini/services/service_motutu_web.h` / `.c` 中补了：

- `service_motutu_web_get_control_url()`
- `service_motutu_web_show_control_page()`

作用：

- 根据当前 WiFi IP 生成控制页 URL
- 通过现有 `info` 页面把控制页地址弹到屏幕
- 若当前已经停留在 `info` 页面，会先刷新再重开，确保文本内容更新

### 13.4 语音关键词触发显示

在 `apps/arcs-mini/services/voice_motutu_control.c` 中加入了局域网控制页相关关键词，例如：

- `显示IP地址`
- `查看网络地址`
- `显示控制页`
- `打开控制页面`

识别命中后会：

1. 读取当前 WiFi IP
2. 生成 `http://设备IP:8080`
3. 在屏幕显示控制页地址
4. 吞掉下一条云端兜底 TTS，避免又播“功能不可使用”

### 13.5 当前使用方式

设备连上 WiFi 后，可以直接说：

- `显示IP地址`
- `查看网络地址`
- `打开控制页面`

屏幕上会显示类似：

- `IP: 192.168.1.23`
- `http://192.168.1.23:8080`

手机或电脑接入同一局域网后，浏览器打开该地址即可访问内置 H5 动作编排页。

## 14. H5 关键帧编排器与 Rerobot 适配

这轮继续把原先“只提供 JSON 文本框”的 H5 页面，升级成了真正可用的动作编排器，目标是让用户在网页里直接做关键帧、看模型预览、生成动作草稿，并和外部编排工具做格式对接。

### 14.1 设备端 Web API 扩展

修改文件：

- `apps/arcs-mini/services/service_motutu_web.c`
- `apps/arcs-mini/services/motutu_motion.h`
- `apps/arcs-mini/services/motutu_motion.c`

新增/增强的接口：

- `GET /api/dog/status`
  - 返回 ready、port、当前 IP、控制页 URL、当前姿态
- `GET /api/dog/meta`
  - 返回 4 个关节的：
    - key
    - servo id
    - dir
    - 绝对角范围
    - 逻辑角范围
    - 脉宽中心/上下限
  - 同时返回：
    - 当前姿态
    - 支持模板列表
    - 支持格式列表
- `GET /api/dog/show_page`
  - 直接复用设备侧 `service_motutu_web_show_control_page()`
  - 让 H5 页里的按钮可以直接触发设备屏幕显示控制页地址
- `POST /api/dog/sequence`
  - 保留原能力，继续作为最终统一执行入口

### 14.2 新版 H5 页面能力

新增文件：

- `apps/arcs-mini/services/service_motutu_web_page.inc`

页面已从“文本框发 JSON”升级为下面几块：

1. **关键帧列表**
   - 新增/复制/删除/上移/下移帧
   - 直接查看每一帧的 LF/RF/LR/RR、过渡时长、停顿

2. **帧编辑器**
   - 每个关节支持：
     - range 滑条
     - number 输入框
   - 角度范围会根据设备当前校准自动更新

3. **机械狗模型预览**
   - 用 2D SVG 显示 4 条腿当前姿态
   - 当前帧切换时，模型同步变化
   - 可以直接看出某帧是“前摆”还是“后摆”

4. **模型 / 文本生成**
   - 支持按模板参数生成：
     - home
     - stand
     - down
     - nod
     - swing
     - walk
     - back
     - left
     - right
   - 支持输入自然语言草稿，例如：
     - `前进3步 慢速 小摆幅`
     - `点头两次后回中`
   - 当前实现是**本地规则生成器**
     - 模板 + 文本解析 + 设备校准映射
     - 不是直接让大模型裸控舵机

5. **Rerobot 适配导入导出**
   - 支持导出：
     - `Motutu JSON`
     - `Rerobot Adapter JSON`
   - 支持导入：
     - 当前设备原生 `a[]` 格式
     - `frames[]` 风格的 Rerobot 兼容格式
   - 导入时会自动归一化成设备可执行的统一关键帧结构

### 14.3 当前统一动作格式

设备最终执行的格式仍保持不变：

```json
{
  "a": [
    {
      "s": { "lf": 90, "rf": 90, "lr": 90, "rr": 90 },
      "v": 300,
      "d": 0
    }
  ],
  "d": 0
}
```

说明：

- `a`：关键帧数组
- `s`：四个关节的目标绝对角
- `v`：移动过渡时长（ms）
- `d`：帧后停顿（ms）
- 顶层 `d`：整段动作结束后的额外停顿

这样做的好处是：

- H5 自己生成也走它
- 未来接云端模型也走它
- Rerobot 导出也映射到它
- 设备端只维护一个执行协议

### 14.4 Rerobot 对接策略

当前这次实现的是**第一阶段适配层**，不是把设备运行时直接绑定到某个外部编排平台。

策略是：

1. 外部工具负责“编辑 / 导出”
2. H5 页负责“导入 / 映射 / 预览 / 二次修正”
3. 设备端只认统一关键帧 JSON

这样做的优点：

- 不依赖外部平台在线可用性
- 便于后续继续接更多工具
- 即使外部格式变化，也只需要改 H5 适配层

### 14.5 本轮验证结果

已完成：

- 固件编译通过
- `app` 分区已烧录成功
- `dog url` 可正常返回：
  - `http://192.168.31.140:8080`

尚未完全闭环：

- 主机侧直接访问该 HTTP 服务，在本次会话里未成功连通
- 现象更像是当前主机网络链路或端口转发链路未打通
- 但设备端 URL 生成与显示链路已确认存在
