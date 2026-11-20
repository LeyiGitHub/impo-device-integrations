# mtt1.1 功能迁移方案与执行记录

## 1. 范围与基线（执行前记录，2026-09-04）

- 目标仓库：`D:\work\mhzw\arcs-mini\smart-car`。
- 当前分支：`feature/aliyun-lingxin-integration`；HEAD：`b544bd4a`；本地比已记录的 upstream 超前 2 个提交。
- 来源：`D:\work\mhzw\arcs-mini\mtt1.1-zs`，`workspace/v2.0`。来源只读，不合并其 Git 历史。
- 目标分支：在当前 HEAD 上创建并切换 `mtt1.1`，不得覆盖同名已有分支。
- 已查看 readme.txt 指定的 START_HERE.md、CURRENT_PROGRESS.md、MTT1.2_RELEASE.md、ARCHITECTURE.md。历史进度以 2026-09-02 Revision 2 冻结摘要和当前源码为准。
- 已按目标仓库 AGENTS.md 读取 device 技能，外设迁移遵守实际板级 pinmux、Kconfig 和驱动接口。
- 目标为无屏、无摄像头 `arcs_mini_v2_1`、`apps/arcs-mini`；不得改写其他板型的默认硬件行为。

## 2. Git 与现有修改保护

当前工作区已有语音生命周期、action_list 音量操作、OTA、量产工具和打包脚本修改，另有 dist、设备 Excel、data、Python 缓存和嵌套 worktree。均属于用户已有内容。

执行顺序：

1. 先写本方案，再执行当前分支的普通 git push（不 force）。这只推送已有提交，不代表未提交修改已经远端备份。
2. 推送失败时记录原因，不在尚未完成基线推送的情况下擅自跳过顺序。
3. 推送成功后 `git switch -c mtt1.1`，保留全部原有未提交修改，不清理、不 reset、不覆盖。
4. 迁移前对涉及的原文件保留本地基线；新增与已有改动分别核查。不得将 dist、设备台账、凭据、缓存或嵌套 worktree 批量加入提交。
5. 不重配线上云端应用、不写设备私密 KV、不自动刷机或运行实体大幅动作。

## 3. 功能迁移矩阵

| 项目 | 来源/入口 | 合并策略 | 验收 |
| --- | --- | --- | --- |
| 开关机音及流程 | tone 资源、tone_player、powerup/power_manager、voice_platform | 迁移开机 106 / 关机 107 及关联音频索引，保留目标语音/OTA逻辑；等播完再断电、插 USB 取消关机 | 资源索引和包一致；冷启动、离线提示顺序、关机播完/插线取消待实机 |
| 外设驱动与调用 | service_v2_actuators/sensors/nfc_peer/shell、board、TDOA | 按差异迁移 NFC、IMU、PA09/PA13、双麦声源定位、WS2812、四路 PWM；保留现有可复用层 | 配置、接口、初始化顺序、状态解析、错误反馈；硬件在线另验 |
| 云端全指令 | service_voice_action、service_v2_gait、lingxin_server、voice_msg | 引入完整 code/alias 表、有限周期、STOP 和去抖；保留目标已有音量指令；同一动作只进入一个运动执行器 | 遍历来源全部 code；明确 TURN_LEFT/BACKWARD/RUN_FORWARD/DOG_FLIP_ONCE/DOG_TENNIS_SERVE 等映射 |
| 看门狗 | main、actuators、SDK LISA WDT | 整机 WDT0 主循环喂狗；舵机租约超时只关 PWM；二者不可互相替代 | WDT 契约、配置和喂狗位置；主循环卡死复位待硬件 |
| 量产外设状态 | tools/v2_test_bench.py、NFC/TDOA/运动工作台及测试 | 迁移测试能力与界面到现有 test_tool 源码的“外设状态”；保留下载/灵芯配置/ChipID/LPK 页面，更新打包资源并重建 exe | Python 单元/解析/路由测试、打包验证；测试状态区分通过/失败/未测/需人工确认 |
| 离线网页配网 | netcfg_portal、v2hw netcfg、network 事件 | 合并无网热点、扫描、提交、保存、联网退出门户和状态查询；不得记录 Wi-Fi 密码 | 断网/无保存 AP、失败重试、成功连网、页面与 shell 状态；实机另验 |
| 完整对话比较 | wakeup、voice_platform、lingxin_server、audio adapter、protocol_manager | 逐项比较唤醒、ASR、action_list、TTS、打断、退出、重连；优先保留目标已修复的全双工/task_id 生命周期 | 记录保留/迁移/不采用和理由，避免整文件回退 |

## 4. 实现约束

### 4.1 动作控制

- 新 gait 是 V2.1 产品动作的统一入口；检查并消除与现有 car/motutu/servo 后端同时驱动相同 PWM 的风险。
- CH0..CH3 永远是物理 PA04..PA07，翻面不得重排；正常 HOME `[2100,900,2050,870]`。
- PA13 触摸是右前腿六蹬，不是翻滚或网球发球。
- 单翻固定一个 180° 半圈，连续翻固定两个；移动周期最多 20，0 不表示无限动作。
- 维护 HOME、IMU 静止/分面、电池 >=3300 mV、Type-C 门控、队列独占和失败关闭 PWM。
- 保留两段后腿预收 700+400 ms、前腿/后腿分组回 HOME 500+500 ms；不采用历史 2250/700 位置。
- 状态中的脉宽只能证明命令下发，不能证明实体舵机已到位；冒烟 UI 不得误报实体动作通过。

### 4.2 资源与 SDK

- 不复制来源预构建 app 替代目标代码构建，不覆盖冻结 boot、AP 或设备配置。
- tone 新增资源与资源索引/打包输入同步；必要时单独说明资源分区需要升级。
- 优先应用层迁移；确需 SDK 更改时先记录原因、影响和替代方案，读取对应 SDK AGENTS.md。
- 云端默认凭据必须为空，设备身份、Secret、Wi-Fi 密码不写文档、测试报告或提交。

### 4.3 量产测试

- 只读检查：连接、IMU 身份/读数、触摸输入、NFC 芯片/标签、供电、TDOA、网络/云端状态。
- 交互确认：触摸翻转、NFC 实卡、左右声源刺激、提示音听测、LED 观察。
- 执行器动作必须显式启动并经过安全门；STOP 随时可用，主机失联靠租约关 PWM。插 Type-C 的 USB 工装不自动发翻滚等危险动作。
- NFC 双设备测试需两台设备；没有第二台时标记未测，不伪造通过。
- 量产结果与设备 ID 关联，区分自动读数、人工确认和缺少硬件的未验证项。

## 5. 分阶段验证与交付

1. 基线：记录 push 结果、来源完整提交、目标分支和未提交修改状态。
2. 静态：逐项审查新增接口、初始化顺序、CMake/Kconfig、重复订阅、PWM 所有权、资源索引。
3. 自动测试：迁移来源相关 contract/解析测试，运行目标量产工具测试，增加合并边界回归。
4. 构建：使用独立输出目录构建 CP、检查最终 .config 无屏且驱动/WDT 生效；保留构建错误原文。
5. 工具：按现有 LifelikeCoreMassTool.spec/build_mass_tool.ps1 打包，保留旧发布件可恢复，验证新 exe 和依赖资源。
6. 差异报告：在本文补充每项实际修改、对话流程差异、测试结果、产物路径及待硬件验收项目。
7. 不将单元测试/编译成功写成实机已通过；来源 PA13/网球发球也仍有拔 Type-C 最终验收未完成项。

## 6. 执行记录

- [x] 执行前创建方案文档。
- [x] 当前分支已有提交 push 成功。
- [x] 基于当前分支创建并切换 mtt1.1。
- [x] 完成固件、外设、云指令、看门狗、配网合并。
- [x] 完成量产工具界面和测试项迁移与 EXE 打包。
- [x] 完成对话流程差异报告。
- [x] 自动测试/构建验证完成，列明未验证项。

### 2026-09-04：基线推送受阻

- 已执行普通 `git push origin feature/aliyun-lingxin-integration`，受限环境无法连接远端 443。
- 已按要求申请联网重试；自动安全审核拒绝执行，理由是需要用户明确授权将现有提交发送到该具体远端。
- 待确认目的地：`https://git.databerrypi.com/hukeehong/smart-car.git`（当前 origin）。
- 尚未完成 push，尚未创建或切换 mtt1.1，尚未修改任何业务源码或发布 EXE；仅新增本方案。
- 用户确认该目的地后，重试推送已有提交，再按上述顺序继续。未提交修改仍保留，不会因 git push 被上传。

### 2026-09-04：用户授权后重试与只读差异核查

- 用户明确授权同一 origin 后，联网重试已获放行；远端返回 `Failed to authenticate user` / `Authentication failed`，当前阻塞转为 Git 账号认证，不再是发送目的地授权。
- 已启动仅对本次命令生效的交互式 Git Credential Manager 重试（`credential.interactive=always`、`credential.useHttpPath=true`），等待用户完成系统认证；不读取或输出密码、令牌，不修改持久 Git 配置。
- 在认证完成且确认 push 成功前，不切分支、不迁移业务源码。
- 只读检查发现：目标 main 仍初始化 motutu 和本地 ASR 控制、开机站立；来源改为 gait/结构化云端动作/触摸/IMU 交互。迁移必须解决本地 ASR 吞掉云端 TTS及多路 PWM 控制权问题，不能只叠加 gait 初始化。
- 配网页来源的直接差异已定位：门户任务栈由 4096 增至 12288，避免 Wi-Fi 失败重试时解析栈溢出；配网成功关闭 softAP 后重新保证 STA 和 Wi-Fi 已启动。
- 目标量产包实际从 `test_tool/v2_test_bench.py` 加载页面，而来源实现位于 `tools/v2_test_bench.py`；迁移及打包必须覆盖实际运行入口，不能只向 tools 增加文件。
- tools 差异还含远程支持、打包及历史工具：不属于外设冒烟范围的远程支持/SSH 配置不迁移。

### 2026-09-04：认证完成、推送成功及分支创建

- 上述“受阻/等待”是历史过程，现已解除：交互认证后普通 push 成功，远端 `feature/aliyun-lingxin-integration` 从 `a6adec4d` 更新至 `b544bd4a6c62926623e8a8878b0245ea72d9f2f3`。
- 已在同一 HEAD 上创建并切换 `mtt1.1`；未执行 force push、reset、清理或批量 add。
- 此次 push 仅包含原来已提交的两条提交，不包含原有未提交修改。本次迁移也仍处于新分支工作区，尚未新建提交或再次推送。
- 来源完整提交 `809328ac7c3dcbce617668575a846259cdba8587`，源码工作树未修改；原有 readme.txt 为未跟踪文件。
- 原目标相关文件本地备份：`C:\Users\marshall\Documents\Codex\2026-09-03\7-30-teams-plugin-teams-openai\work\mtt1.1-baseline`。本次不处理原有 OTA、授权 Excel、data、嵌套 .worktrees/dev-board 的无关内容。

## 7. 实际实现与边界

### 7.1 声音、关机与资源

- 新增 106 开机、107 关机、108 倒置、109 桌面晃动 MP3；开机音进入提示音队列，离线提示随后排队。
- 关机先进入提示音排他流程并同步等待结束，之后 power manager 再处理断电；USB 插入取消关机时恢复提示音接收和 PA 引用。
- 提示音仲裁增加终态通知、generation/fence、停止排空和异步转换任务；intent manager 使用可递归互斥锁，避免跨任务意图修改并发。
- SDK 只迁移 `components/app_player` 的 app_player/core/focus/internal 与 pa_manager 配套修复：回调静默检测、停止完成围栏、错误重入处理、可恢复 PA 引用。原因是只迁移应用层不能确保停止后的回调已退出，亦不能正确恢复被取消关机释放的 PA 引用。没有替换整个 SDK。
- `res/arcs-mini/tone.bin` 以迁移前已发布资源包为基础追加四个条目；校验原有 22 个条目的内容全部相同。不直接用来源 tone.bin，也不把目标音频目录与旧发布包原本存在的差异一起混入。
- 可重复增量打包脚本：`tools/merge_v2_tones.py --base <旧tone.bin> --assets res/arcs-mini/tone --output res/arcs-mini/tone.bin`。
- 新增资源必须随固件升级。现有分区表 OTA 标签不含 tone；已单独生成仅 app+tone 的 LPK，不改写 boot、AP 或 KV。

### 7.2 外设、动作与看门狗

- 实际共享总线为 I2C0 PB06/PB07，MPU6050 0x68 + PN532 0x24；同步 board/pinmux、Kconfig 和 overlay，移除原 Kconfig 对 I2C1 的强制 select。最终 .config 确认 I2C1 关闭。
- 迁移 sensors/actuators/NFC peer/shell，以及 gait、PA13 touch_action、IMU interaction、voice_action 的实现和初始化；注册 RGB calibration KV。双麦 TDOA 算法及音频录制驱动与来源对应实现一致，无需复制覆盖其已有实现；对话采集路径的差异见第 8 节。
- V2.1 不再初始化旧 motutu/local-ASR 动作和开机站立；旧 servo_bus 在 V2.1 拒绝初始化，避免被残留 car/dog/MCP/web 懒加载后夺取同一组 PWM。其他板型保留旧路径。
- PA13 是右前腿六蹬；IMU 翻面/晃动事件及对应提示音同步。动作保持来源的 HOME、分面、静止检测、有限次数、供电/Type-C 门控、异常关 PWM。源代码中的实体动作参数没有重新“调优”。
- source 与目标云端数据契约原本不一致：现统一将 action_list 数组（原生 JSON 或 JSON 字符串）拆成完整单元素消息，保留 parameters/params，最多接受 32 项；无效项拒绝，不丢参数。
- 新增 47 个运动 code/alias，并保留目标已有 8 个音量 code。两个订阅者互相识别并忽略对方指令，不重复控制运动、不把有效音量指令计成未知运动。
- TIME/COUNT/cycles 延续来源换算，上限 20，0 不透传为无限运动；单翻固定一次、连续翻固定两次，网球只挥一次。SPEED/DISTANCE/ANGLE 沿用来源“未标定，不承诺精确执行”的处理。
- 主循环启动 LISA WDT0，100 ms 循环内喂狗；legacy WATCHDOG_ENABLE 关闭。整机 WDT 与 PWM 租约是两类不同保护，不能互相替代。
- shell 参数上限提高到 16，覆盖 motion frame 的 14 参数协议。

### 7.3 量产工具

- 实际运行入口改为 `tools/v2_test_bench.py`；保留原 `test_tool/v2_test_bench.py` 文件及用户已有改动。下载、灵芯配置、ChipID、LPK 页面保留。
- “外设状态”支持摘要、双触摸完整测试台、声源方向、双板 NFC 通用检测、运动工作台、样机互认/实卡测速及板端事件延迟页面；3D 模型、JS/CSS 和许可资产纳入发布包。
- 任意量产双板使用原始 PN532 Target+Scan；只查询现场选定的两台 transport，并验证实际 ChipID，连接或身份改变后要求重新选择。
- 产品 NFC peer 固件仍限 Reader `6b3bc01b1642ccbd`、Target `6b3bc01b1442ccbd`，没有擅自开放产品身份白名单。样机专用入口按这个实际固件限制校验并提示。来源 nfc_identity_monitor 的 encounter 去重/通知用途由互认页面事件覆盖；原脚本及测试也保留于 tools。普通量产不能靠修改 UI 的 ID 绕过固件。
- 各外设工作台串行切换，先停止旧后启动新，仅监听 127.0.0.1。NFC Target 等待设备侧有界窗口安全退出，避免强杀持锁 shell。独立 ADB/下载/配置操作前须先停止工作台。
- 量产适配层 `peripheral_safety.py` 为综合测试台原始单舵机/扫动加实时供电检查和 5 秒板端租约，锁定/退出发送 all-off；不自动喂此短测试租约，因此即使页面或主机失联也不会无限扫动。运动工作台保留 1000 ms 租约及自身浏览器/连接失联逻辑，外部电源 override 禁用。
- 完成 9 项人工验收清单，默认未测，切换 ChipID 清空，支持新一轮和 JSON 导出；记录不覆盖历史文件，不输出原始云端日志或设备授权信息。读数/ACK 绝不自动变成“功能通过”。
- 恢复目标已有热点配网状态/启动/停止功能到新测试台。V2.1 按来源网页配网路径，不显示无效的旧 BLE 启动按钮。
- 修正来源主机测试的 Windows process.kill 路径、录制回放测试等待最终帧的时序条件，补齐 4 个 JS 契约文件。长命令等待真正 ACK，不因中间日志后的短暂静默提前结束；无 ACK 的状态命令需返回有效结构化状态。
- 打包脚本采用独立暂存目录，EXE 无硬件自检通过才发布；不递归删除旧发布件，发布失败可恢复。原 data 与外置 Excel 保留；含设备授权信息的 Excel 不再嵌入二进制。

### 7.4 离线配网

- 无保存 AP 时启动门户；保存 AP 持续约 60 秒不可用时进入网页配网兜底。三击电源键可主动打开门户；V2.1 原多击配网入口也改走网页路径。
- 门户任务栈 4096→12288，配网成功关闭 softAP 后保证 STA/Wi-Fi 已重新启动。
- 热点扫描、保存、连接、DNS/HTTP 和 shell 状态沿用现有模块；本次没有设置真实 Wi-Fi 密码或触发设备配置。
- 按键触发仍保留目标 OTA 确认流程的优先级；来源简化启动/云配置流程没有覆盖目标已有逻辑。

## 8. 完整对话流程差异与首次合并选择（历史；最新回退见第 13 节）

| 环节 | 来源 mtt1.1-zs | 目标/合并结果 |
| --- | --- | --- |
| 会话启动与 task_id | StartNewChatProps 固定多轮，未采用目标的显式逐会话 task_id 构造 | 保留目标显式 chat_full_duplex、语音连续/文本单轮、每新会话 task_id，避免回退已推送的修复 |
| 持续会话再次唤醒 | app_wakeup 检测聊天运行中即忽略再次唤醒，避免提示音干扰录音 | 保留目标唤醒事件及 Lingxin 的状态感知处理；上传中保持当前 task 并等待服务端 interrupt。两者行为不完全相同，需实机重入回归 |
| 唤醒灵敏度 | 显式下发 level 0，并有 wakeup_sens 现场调节 | 未套用来源的更敏感默认值；保留当前目标阈值策略，避免未经麦克风实测改变误唤醒率 |
| 音频上行入口（重要差异） | app_wakeup 的 ACOMP 处理后 PCM 直接送 lingxin_audio_adapter_record_process_pcm | 目标 Lingxin adapter 注册 lisa_audio 原始录音回调，自身选择声道/组帧入队；app_wakeup 的旧 voice_cloud 上传在 Lingxin 构建为 stub。不是等效采集链，不能简单声称 AEC 行为已同步；本次按“比较流程”要求记录，不更换正在使用的录音链 |
| ASR 到动作 | 只接受云端 action_list，本地中文 match 仅供不动腿词表自检 | 同步此策略，关闭 V2.1 旧本地 ASR motutu 触发及其 TTS 抑制，保留云端音量处理 |
| action_list 载荷 | 单元素动作事件，主要面向 gait | 数组/字符串数组/单对象统一为单元素事件；运动与音量共享完整 parameters/params |
| 下行 TTS/播放结束 | 来源较精简的适配器和播放器逻辑 | 保留目标已修改的解码/录音队列生命周期、全双工 task_interrupted 去重、过期 task 过滤和结束处理，不整文件覆盖 |
| URL TTS/pushup 路径 | 来源预取达到阈值/重试后回退直接 URL | 保留目标已有下载稳定性等待、异步队列及有效 URL 检查；没有混入来源拍照复播变化 |
| 本地提示音/意图互斥 | 有仲裁器、终态围栏、关机排他及递归 intent 锁 | 同步这些为开关机及 IMU 提示音所需的修复；alarm/music/session/photo 各自的非本次范围逻辑保持目标 |
| 网络重连/配置/OTA | 来源启动及提示音逻辑与目标有差异 | 保留目标 Lingxin 配置获取、现有身份凭据、OTA 检查/用户确认和中断收口，只补网页离线兜底 |
| TDOA 与硬件采集 | 双麦定位使用原始双通道数据，板级数字回声配置 | 定位/驱动对应实现已存在，保留并同步实际 pinmux；它与聊天录音链的选择是独立问题 |

结论：外设和结构化动作已同步，但“完整对话行为完全一致”不是本次结果。特别是 ACOMP 后 PCM 与原始录音回调的上行差异、重复唤醒策略与灵敏度，应在真实设备上对比唤醒率、回声、播报时打断和连续多轮，未经验证不切换目标已修复的全双工链。

## 9. 全部运动指令码（47 项，大小写不敏感）

### 四只脚与舵机接口对应关系（2026-09-04 补充）

以下按**冻结固件/机械狗正常站立面的腿名**：狗自身朝前，左/右为狗自身的左/右（人在狗后方朝狗头看），不是面对狗头时观察者的左/右。翻面不改变物理接线或数组索引。

| 狗的腿位（冻结固件） | 业务舵机号 / 数组下标 | 板上 PWM 信号 GPIO | SoC 实际 PWM 通道 | 正常面 HOME 脉宽 |
| --- | --- | --- | --- | --- |
| 左前 FL | Servo 0 / CH0 / `[0]` | PA04（GPIOA_04） | PWM0 channel 4 | 2100 µs |
| 右前 FR | Servo 1 / CH1 / `[1]` | PA05（GPIOA_05） | PWM0 channel 5 | 900 µs |
| 左后 RL | Servo 2 / CH2 / `[2]` | PA06（GPIOA_06） | PWM0 channel 6 | 2050 µs |
| 右后 RR | Servo 3 / CH3 / `[3]` | PA07（GPIOA_07） | PWM0 channel 7 | 870 µs |

业务 CH0–CH3 **不是** SoC 的 PWM channel 0–3；不能拿逻辑编号直接当底层 PWM 通道。四路载波都是 50 Hz，HOME 数组为 `[2100,900,2050,870]`，不是四路统一 1500 µs。

按用户最新确认，本次只记录四条腿与 GPIO 的对应，不再追查或填写 FPC 丝印编号。接线前仍应断开电池和 USB，确认电源、地、信号脚极性。

**已发现且尚未修正的来源冲突（必须注意）：** `tools/quadruped_studio_assets/studio.js`、运动工作台文档和其腿映射测试把 CH2/PA06 标作 RR、CH3/PA07 标作 RL；来源冻结 `MTT1.2_RELEASE.md`、`CURRENT_PROGRESS.md` 和 `service_v2_gait.c` 则明确采用 CH2=原左后、CH3=原右后。本表按冻结固件记录，不能把工作台后腿标签当作接线验收依据。现有 JS 测试通过仅证明 UI 按自己的映射运行，**不证明它与冻结固件/实物一致**。

本次用户要求为接线说明、下载现有合并镜像和编写测试文档，未擅自交换后腿输出或改变已冻结的动作帧。实测先按 CH/GPIO 做逐路定位；确认前不使用运动工作台的自动步态生成、左右联动或大幅翻滚。此冲突需要后续明确实际装配标准后统一固件、UI 和测试。

证据位置：`boards/arcs_mini_v2_1/README.md` Expansion mapping；`pinmux.h` 的 SERVO_PWM4..7；`projects_data.json` 的 PWM CH4..7；`apps/arcs-mini/services/service_v2_actuators.c` 的 `s_servos[]`；`service_v2_gait.c` 的 HOME 定义和固定腿序说明。详细测试流程见 `doc/merge_test.md`。

### 指令码清单

| 动作 | 指令码/别名 |
| --- | --- |
| STAND | `DOG_STAND_UP`、`STAND_UP`、`STAND`、`GET_UP` |
| PRONE | `DOG_LIE_DOWN`、`LIE_DOWN`、`LIEDOWN`、`PRONE`、`CROUCH` |
| FORWARD | `DOG_MOVE_FORWARD`、`MOVE_FORWARD`、`GO_FORWARD`、`FORWARD` |
| RUN_FORWARD | `DOG_RUN_FORWARD`、`RUN_FORWARD`、`GO_FORWARD_FAST` |
| BACKWARD | `DOG_MOVE_BACKWARD`、`MOVE_BACKWARD`、`GO_BACKWARD`、`BACKWARD`、`BACK` |
| RUN_BACKWARD | `DOG_RUN_BACKWARD`、`RUN_BACKWARD`、`GO_BACKWARD_FAST` |
| TURN_LEFT | `DOG_TURN_LEFT`、`TURN_LEFT`、`ROTATE_LEFT`、`LEFT` |
| TURN_RIGHT | `DOG_TURN_RIGHT`、`TURN_RIGHT`、`ROTATE_RIGHT`、`RIGHT` |
| FULL_ROLL_LOOP | `DOG_FLIP_ONCE`、`DOG_FLIP`、`FLIP_ONCE`、`ROLL_ONCE`、`DOG_FLIP_CONTINUOUS`、`DOG_CONTINUOUS_FLIP`、`FLIP_CONTINUOUS`、`CONTINUOUS_FLIP`、`ROLL_DOUBLE` |
| TENNIS_SERVE | `DOG_TENNIS_SERVE`、`TENNIS_SERVE` |
| STOP | `DOG_STOP`、`STOP_MOVING`、`STOP`、`HALT` |

音量保留 8 项（原大小写策略）：`INCREASE_VOLUME_BY`、`INCREASE_VOLUM_BY`、`DECREASE_VOLUME_BY`、`DECREASE_VOLUM_BY`、`CHANGE_VOLUME_TO`、`MAX_VOLUME`、`MUTE`、`UNMUTE`。

## 10. 验证记录

- 固件：独立 `build-mtt1.1` 构建成功，最终配置 WDT=y、I2C0=y、I2C1=n、display/camera/USB audio 关闭，双麦 TDOA 开启。
- 链接占用：PSRAM 64.94%、SRAM 81.61%、WIFI_RAM 93.58%，未溢出；Wi-Fi 静态区余量较小，仍需长时间网络/对话稳定性测试，不能以链接通过代替运行时内存验证。
- 主机自动测试：264 项（量产支持/适配/保护、统一测试台、NFC、TDOA、运动、安全动作与 WDT 契约）通过；另 3 项迁移边界/资源检查通过；真实 Tk 五页控件测试 1 项通过，合计 268 项 Python 测试。
- JavaScript：IMU 安装方向、物理腿映射、3D 轴向、朝向策略 4 个测试脚本通过。
- 音频：新增 4 条与 MP3 文件逐字节一致；原发布包 22 条音频逐项 SHA256 未变化。
- EXE：实际 `--self-test` 返回 ok=true，6 个运行工具模块/3D 页面资产/ADB/烧录器/Tcl-Tk 依赖可加载，hardware_accessed=false。另运行真实 Tk 控件测试，设备发现全部用测试桩，不访问硬件。
- 初次 Tcl/Tk 检查失败已定位为受限执行环境；相同解释器在正常 Windows 环境可初始化 8.6.12，打包与 EXE 自检均在此环境执行，没有修改系统 Tcl 安装。
- 软件交付阶段 git diff --check 通过。该阶段未刷机，源目录、原嵌套 worktree、boot/AP/KV 均未写入；没有驱动电机、访问真实云端对话或导入授权配置。后续用户授权的下载记录见下节补充。
- 构建保留已有未识别 Kconfig 配置项警告；本次新增与最终关键配置已逐项检查。没有声称全工程零警告或其他板型已经回归。

## 11. 实机验收（功能项目待测；下载后只读检查已执行）

2026-09-04 补充：按用户要求向 ChipID `6b3bc01b1634cfbd` 下载本次 app+tone LPK，两项传输成功。`adb reboot` 报错后确认 BOOT shell 支持 reboot，改用交互 shell `reboot`，现已回到普通 ADB（transport_id=29），V2 板型/命令/芯片身份验证成功。PWM 默认关闭，PN532 与触摸静态读取成功；VBAT=0mV/no-battery、MPU 返回 -3、IMU interaction 未就绪，因此未执行运动。启动另有 EasyFlash 自动格式化提示，不能把配置完整保留作为已验证结论。完整结果、异常及测试步骤记录在 `doc/merge_test.md`，原始下载失败与后续恢复分别保留证据，不覆盖历史记录。

以下均为待测，不是本次自动测试的“通过项”：

1. 冷启动 106→离线提示顺序，长按 107 播完断电，播放中插 Type-C 取消关机后 PA/提示音/对话恢复。
2. 共用 I2C 长时间读 MPU/PN532、PA09/PA13 翻转、实卡读取和双板天线靠近/移开；新板不能以白名单样机 peer 测试代替通用 NFC 检验。
3. 左/右声源刺激、静音无方向误报、聊天录音回声/丢帧。比较来源 ACOMP 上行与当前原始录音上行，而不是假定相同。
4. 满足机械固定、VBAT、IMU、HOME 和 Type-C 门控后的四通道动作；单翻一次、连续翻两次、网球一次、PA13 六蹬。来源自身 PA13/网球最后拔线验收亦未完成。
5. 工作台锁定/关闭、拔 USB、主机异常时 PWM 自动关闭；主循环故意卡死时整机 WDT 复位（需要受控测试固件/工装）。
6. 无凭据、旧 AP 不可达、错误密码、成功保存连接及热点退出；配网过程中 OTA/按键/语音竞争。
7. 真实云端连续多轮、播报时唤醒、服务端 interrupt、停止后重启、断网重连与 OTA 确认，不出现 task_id 复用或旧回调串入新会话。

## 12. 产物与恢复

- 最终可执行程序：`dist/LifelikeCoreMassTool/LifelikeCoreMassTool.exe`，需连同同目录 `_internal` 发布，不能只复制单个 EXE。
- 初始旧发布包（迁移前原版）：`dist/LifelikeCoreMassTool.pre-mtt1.1-20260904-103924-99602094`。第二次发布前的中间版本备份：`dist/LifelikeCoreMassTool.pre-mtt1.1-20260904-104843-5b15bfc6`。没有删除旧发布件。
- CP：`build-mtt1.1/arcs-mini.bin`；声音包：`res/arcs-mini/tone.bin`。
- 建议工装验收用包：`build-mtt1.1/mtt1.1-app-tone.lpk`，仅 app@0x600000 与 tone@0x100000；已校验 LPK manifest/大小/校验值。
- 自动生成的 combined.hex / OTA 也在 build-mtt1.1，但 OTA 仅含原分区配置的 AP+app、不含新增 tone；不要把它当作完整声音升级包。未上传 OTA，未改版本号（目标原值 2.6.1 保留）。
- 当前所有迁移改动仍未提交，原用户修改仍保留。复核后应按文件范围提交；不要把许可证 Excel、data、dist 备份、缓存或嵌套 worktree 批量加入 Git。

### 最终 SHA256

| 产物 | SHA256 |
| --- | --- |
| build-mtt1.1/arcs-mini.bin | 71B0E6830F66456124DFEC3E6AEAE8AA21972A3D285261B55C4283A6404C75F2 |
| res/arcs-mini/tone.bin | D01022D04E6FD5387EA2A608B3915F2C542ACE8F49720C47D5281BF72843266E |
| build-mtt1.1/mtt1.1-app-tone.lpk | C7F057E3E87D602EEBD34092A4D1FA8891A4F5CF6DC0F0BE413D345B7742F2CE |
| dist/LifelikeCoreMassTool/LifelikeCoreMassTool.exe | DB91BA642EECC7DC90F8C3CCA75E75166095F26AD9DE12FD36AEDF695FC68D0A |

EXE 自检证据：`build/pyinstaller-LifelikeCoreMassTool-20260904-104843-5b15bfc6/package-self-test.json`。构建/测试日志保存在本任务目录 `work/mtt-build-delivery.log`、`work/mtt-tests-release-final.log`、`work/mass-package-final.log`；日志不等于硬件验收报告。

## 13. 按用户要求恢复原对话流程（2026-09-04，当前代码状态）

用户反馈首次合并镜像响应变慢、偶发不回应，明确原要求只对比来源对话差异，不迁移其对话流程。首次合并虽然没有替换录音上行和 task_id 主链路，但确实迁移了提示音仲裁、意图锁、播放器停止/结束围栏；这些属于会影响对话的共用链路，不能称为“对话相关代码完全未改”。本节覆盖第 7、8、10、12 节中相关的首次合并实现和构建产物描述；历史下载记录保留，不将其改写为恢复版已烧录。

### 13.1 回退基准与实际范围

- 基准为合并前备份 `work/mtt1.1-baseline`。已核对 voice_player.c、voice_intent_mgr.c 与当时提交 `b544bd4a6c62926623e8a8878b0245ea72d9f2f3` 一致。没有对整个工作区执行 reset，也没有丢弃用户原有未提交改动。
- 恢复原 `voice_player.c` 的普通对话事件处理、唤醒提示选择、TTS 接收/结束、异步 URL 播放、pushup 下载等待、音乐与闹钟处理；保留原来的简单提示音队列。删除首次合并新增的 tone.next 任务、操作互斥锁、generation/回调排空围栏及停止错误去重设置。
- `voice_intent_mgr.c` 完整恢复原实现，移除首次合并引入的递归互斥锁与意图钩子顺序变化。
- SDK 的 `app_player.c/.h`、`app_player_core.c/.h`、`app_player_focus.c`、`app_player_internal.h` 共 6 个文件完整恢复合并前版本。播放器 stop、事件与焦点处理不再套用来源修改。
- 只保留开机 106、关机 107 和 IMU 提示音入口所需的局部适配：关机等待仅发生在明确的关机请求内，有 4 秒排空、6 秒播放上限和 USB 取消检查；正常对话不进入此等待。普通 tone/TTS 回调不增加阻塞等待。
- PA manager 的可恢复引用令牌保留用于关机被 USB 取消时恢复功放，未恢复旧的不可恢复关机释放方式；普通聊天不使用该令牌操作。开关机流程需重新实测，不能沿用上一版结果。
- 外设驱动、GPIO/腿序、云端动作分发、看门狗、网页配网和量产 UI 保留。旧 motutu 控制器仍不在 V2.1 初始化，避免与新 gait 同时控制 PWM；恢复原对话处理并不等于恢复旧运动控制器。
- Lingxin 会话服务与原提交相比仅保留 action_list 分发增量；录音 adapter、task_id、全双工、唤醒识别、灵敏度、原有 OTA/授权修改未在本轮替换为来源实现。

### 13.2 验证与尚未确认的结论

- `tools/test_conversation_restore.py`：逐函数核对 18 个原普通播放/对话函数、完整核对意图栈和 6 个 SDK 文件；确认不再含新增的全局 tone 围栏/任务；确认 Lingxin 服务仅动作分发有差异。
- 与动作/音量/提示音资源/gait/WDT 契约合计 17 项主机检查通过。它们是静态/资源回归，不是实时语音测试。
- 使用现有 `build-mtt1.1` / `arcs_mini_v2_1` 配置重新构建成功，CP 为 2663296 字节；`git diff --check` 通过。没有重编译量产 EXE，因为本轮未改它的功能。
- 目前没有以同样网络、音量、距离做恢复前后的对话延迟采样，不能证明锁/围栏就是本次变慢的唯一根因，也不能声称偶发不回应已实机消除。
- **该阶段结束时尚未向设备烧录恢复版；后续已完成，见 merge_test.md 10.1**。上一轮 `merge_test_download.json` 和 `merge_test_followup.json` 描述的是首次合并镜像；两者不代表恢复版的验证结果。

### 13.3 恢复版产物与恢复点

| 产物 | SHA256 |
| --- | --- |
| `build-mtt1.1/arcs-mini.bin`（恢复版，2663296 字节） | F6FC3450A1BA214C5BDF25CAC75DF7B5C22AFBF40184EB9635C3C479D1AB3C08 |
| `build-mtt1.1/mtt1.1-dialogue-restored-app-tone.lpk`（新名称，仅 app+tone） | 2B7D8B25A043E29A115D9446170472C458605495A8EB376DF4950CBCEB4D4983 |
| `res/arcs-mini/tone.bin`（未改变） | D01022D04E6FD5387EA2A608B3915F2C542ACE8F49720C47D5281BF72843266E |

旧 `mtt1.1-app-tone.lpk` 未覆盖，仍保留首次合并镜像；不要将旧包当作恢复版。原构建目录中的 CP/combined/OTA 随本次构建更新，版本号依然为 2.6.1，因此必须用包名和 SHA256 区分。OTA 仍不包含 tone。

回退前相关源码备份保存在本任务 `work/conversation-before-restore`；编译日志为 `work/conversation-restore-build.log`。本轮没有 git commit/push，没有改动来源 mtt1.1-zs。恢复版的实机对话验收见 `doc/merge_test.md` 第 10 节。

## 14. 2026-09-04 优先排查唤醒与对话

用户最新要求优先解决唤醒与对话；暂停 NFC 和配网功能修改。NFC 的最终需求仍为设备碰一碰交友，卡模式网址只是临时信号测试，不改为永久网址卡产品。原理图已定位到 `D:\work\mhzw\pcba\LifelikeCord_QQ_V1.1_FM17660.eprj2`，芯片资料位于 `D:\work\mhzw\项目\供应商\nfc\复旦微`；尚未解读资料确认接口，不能继续把旧 PN532 探测失败当成新芯片硬件故障。

### 14.1 本轮顺序及边界

1. 已按要求先将现有提交 b544bd4a 推送到 origin/mtt1.1 并建立跟踪。此前未提交的合并/恢复及用户其他改动不在该次 push 内；未自动 commit 全部工作区。
2. 确认当前设备为 `63180b1a4533d59d`，与第 10 节恢复版测试的 `6b3bc01b1634cfbd` 不同，禁止混用测试结论。
3. 先分离网络、唤醒识别、事件开关、云端启动、音频播放各环节。保留原录音上传、全双工、播放器/intent 和对话时序，不重新导入 mtt1.1-zs 的对话实现。
4. 新增只读 `wakeup_diag status`：音频/算法初始化结果、送入/提交失败计数、识别/关键词/解析失败计数、模式及唤醒开关。只记录计数，不保存录音、凭据或完整云端内容。
5. 修复唤醒灵敏度 setter 的越界访问与遗漏返回值，只有底层设置成功才更新级别；可用 `wakeup_diag level 0..4` 做内存态对照试验。本轮未调增默认灵敏度，未改增益或上传源。
6. prepare/start/mode/timeout 失败立即报告，不继续假装完成初始化。后续由设备计数决定是否需要修复资源/模式/输入；不将上述代码健壮性修复冒充已证明的现场根因。

### 14.2 已确认事实

- 设备原状态：portal=active，started=no，connected=no，saved_ap=yes，result=1（FAIL_NO_AP）。云端对话在这个状态下无法正常启动。
- 执行现有 `v2hw netcfg stop` 后 portal=idle、started=yes，但仍 connected=no、result=1。没有清除或重写网络凭据。
- 55 秒观察窗口未捕获新的按键或唤醒事件，现场是否按时完成刺激尚未确认，不能据此断定算法必坏。
- 诊断版 CP 编译通过，2664680 字节；4 项新增定向检查和 5 项原对话边界回归通过。一次全目录 discovery 因无关 lerobot_motutu 缺 requests 失败，随后仅执行本次测试文件通过，并非全仓测试全部通过。
- 包 `build-mtt1.1/mtt1.1-wakeup-diag-app-tone.lpk` SHA256：`8c7485819ec575ef653bb66952ab7368aa46fb2045180410f5a0442616c1ed56`；只计划写 app@0x600000，不写包内 tone，也不写 AP/唤醒词/KV。最终下载状态以 `doc/wakeup_diag_download.json` 为准。
