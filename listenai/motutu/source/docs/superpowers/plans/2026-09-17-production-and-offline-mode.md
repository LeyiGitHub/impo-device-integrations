# 量产操作与联网离线模式实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox syntax for tracking.

**Goal:** 实现已确认的量产操作改版、运行期联网 / 离线切换、BLE 固件版本和本地版本播报。
**Architecture:** 量产工具独立交付；固件以单一交互 generation 隔离在线与离线，以运行期用户模式控制网络音频，不改 Wi-Fi 存储。BLE 协议仅加字段，版本播报复用本地播放器。
**Tech Stack:** Python / Tk / unittest，C / FreeRTOS / LISA，PowerShell，PyInstaller。
**Spec:** `doc/联网离线模式与量产优化方案.md`

## Global Constraints

- 每次开机默认联网模式。模式选择只保存在 RAM，不写 KV。
- 不删除热点，不改变 SDK 已有的热点排序和容量规则。
- 构建固定使用 `build`、`arcs_mini_v2_1` 和当前软件回采配置，保持应用版本 2.6.3。
- 现有分包协议及 `code`、`event`、`chip_id`、`sn` 字段不变。
- 在当前用户指定工作目录工作，不新建发布目录；保留已有未提交改动与操作员数据。
- 本轮不自动推送、烧录或提交混合工作树。评审使用按文件范围的工作树差异。

## Task 1: 量产界面与真实进度

**Files:** `test_tool/production_ui.py`, `production_flow.py`, `mass_tool_support.py`, `mass_production_tool.py`；新增或扩展 `test_pcb_production.py`, `test_mass_tool_support.py`, `test_production_progress.py`。
**Interfaces:** 底层 flash 函数已有 `progress: Callable[[dict], None] | None`。ProductionHardware 将此回调接到 flow / UI 队列，保留现有调用兼容性。事件包含文件索引、总数、文件名、地址、阶段；无法获取实际百分比时百分比为空。

- [ ] 先写回放 cskburn 原始输出的测试：写入第一文件、校验第一文件、第二文件、失败、中断、CR 分片及无进度输出。手工给定期望：校验前 completed=0；第一文件校验完成后 completed=1；进程失败不报告全部成功。
- [ ] 运行 `python -B -m unittest test_tool.test_production_progress`，记录预期失败；实现增量解析和回调。保持一次多分区 cskburn 会话，失败携带当前分区；禁止按时间估算。
- [ ] 写 Tk UI 行为测试，验证 COM 下拉刷新不依赖 ADB 连接、忙碌不能切换设备、授权候选和实际绑定记录区别显示、待确认结果不会由新板操作静默抹除。
- [ ] 改页签“量产操作”，集中按钮、进度与授权摘要；去掉强制“下一台”，在新下载前进行未完成保护和新流程初始化。
- [ ] 运行相关现有测试以及新增测试，记录命令 / 数量；交给独立评审。不打包、不碰 dist 数据。

## Task 2: 固件运行期模式、配网共存与本地版本

**Files:** `apps/arcs-mini/services/service_offline_action{,_policy}.{c,h}`, `voice_player.c`, `main.c`, `src/middleware/netcfg_portal/app_netcfg_portal.{c,h}`, `src/middleware/ble/app_ble_common.{c,h}`（仅配网忙碌门控）、相关 voice_msg / 本地音频定义。按职责新增小型纯策略 / 本地版本 token 模块，不改 SDK。
**Interfaces:** `bool service_offline_action_forced_offline(void)` 提供运行期选择；`bool service_offline_action_network_prompt_allowed(void)` 给网络提示发送端及播放端同一策略；现有 generation 接口仍为所有者凭据。新主语义“进入离线模式”“进入联网模式”“查询系统版本”，新增本地控制枚举，不挪动现有枚举数值。

- [ ] 扩展 host C 策略行为测试：默认在线、主动离线、重新初始化在线、30 秒窗口结束不改模式、在线普通动作不执行而模式控制可达、切换清队列 / generation 失效。
- [ ] 记录 RED，实现纯策略；离线命令识别在在线模式只接受控制白名单，正常动作不重复下发。
- [ ] 修改工作线程，不在 RPC 回调阻塞；切模式先关闭上传与停旧任务屏障，迟到网络 / TTS / 动作不覆盖新选择。保留睡眠、OTA、关机阻断。
- [ ] 配网改为只在短凭据 / 模式切换事务阻断动作，不在离线入口暂停广播 / 断手机 / 关闭 portal。为新忙碌策略编写测试并验证既有超时、取消测试。
- [ ] 联网控制复用现有连接流程并刷新探测；失败进入配网而不取消离线能力。网络语音发送及真正播放时同时检查运行期选择。显式离线不自动回在线。
- [ ] 本地版本 token 测试用字面期望：`2.6.3` -> 前缀、2、点、6、点、3；多位数字逐位；超长 / 非法输入受限。通过已有本地播放线程串行播放，按 generation 中断；不走云端 TTS。
- [ ] 生成并保留可复现本地语音脚本，MP3 位于 `res/arcs-mini/tone`，数字 / 点 / 前缀及模式确认音唯一编号。测试不假定仅 2.6.3。
- [ ] 更新离线文档，列出现有全部动作与新增控制的多组建议泛化词；明确需要重新导出聆思模型。
- [ ] 运行相关策略、对话、动作测试；独立评审后交主控统一编译。

## Task 3: BLE 固件版本

**Files:** `src/middleware/ble/app_ble_common.c` 身份 JSON、`配网/ble_provision.py`、`配网/test_ble_wifi_list.py` 及新增 host 序列化测试。
**Interfaces:** `device_info` / `wifi_connected` 增加 `firmware_version=PROJECT_VERSION_STR`；分包格式保持；Python 对缺失版本字段显示未提供。

- [ ] 先写真实身份 JSON 序列化 / 分片组包测试：原字段保持、版本值随输入变化、过长输出失败而不发送截断 JSON。记录 RED。
- [ ] 以现有 JSON / 通知链实现字段，检查容量和长度；Python 展示兼容旧设备。
- [ ] 运行 BLE 协议测试，独立评审。本任务与任务 2 共享 BLE 源文件时必须在任务 2 完成后编辑。

## Task 4: 构建、打包与交付验证

**Files:** 构建输出 `build/arcs-mini.bin`、`res/arcs-mini/tone.bin`；既有 `test_tool/build_mass_tool.ps1` 输出到 `dist/LifelikeCoreMassTool`；结果写回 spec 关联实施记录。

- [ ] 全量相关 Python / host C 测试，记录通过数与现有告警；不把静态代码检查称作实机测试。
- [ ] 执行 `.\build.ps1 -S .\apps\arcs-mini -B build -DBOARD=arcs_mini_v2_1`，检查 `.config` 板型 / AEC、tone 自动重打包及实际退出码。
- [ ] 读取打包脚本的保留数据逻辑；检查目标 EXE 是否运行，不强杀。使用现有原子替换打包方式，验证 packaged self-test。
- [ ] 汇总限定范围的差异供最终评审，处理重要问题，给出应用 / tone / EXE 的路径、大小、MD5、未完成实机项。
- [ ] 不下载到设备；新语音模型须用户生成后才能做真实口令验收。
