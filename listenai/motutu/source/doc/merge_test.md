# mtt1.1 合并镜像下载与测试说明

适用仓库：`D:\work\mhzw\arcs-mini\smart-car`；分支 `mtt1.1`；板型 `arcs_mini_v2_1`（无屏、无摄像头）。日期：2026-09-04。本文是测试操作说明与本次实际结果记录，不把未执行项目写成通过。

**最新状态：用户反馈对话变慢后，已恢复原对话相关代码并重新编译，但尚未烧录恢复版。** 第 1、9 节保留首次合并镜像的历史下载/读数记录；恢复版包名和测试方法见第 10 节。不要将 `build-mtt1.1/arcs-mini.bin` 的当前文件与第 1 节旧 SHA256 混淆。

## 1. 本次下载范围与执行记录

- 目标：唯一在线设备，ChipID `6b3bc01b1634cfbd`，ADB serial `FFBBCCDDEE001122`；下载前 transport_id=27，进入 recovery 后为 28。transport_id 每次插拔/重启可能改变，不应长期硬编码。
- 下载包：`D:\work\mhzw\arcs-mini\smart-car\build-mtt1.1\mtt1.1-app-tone.lpk`。
- LPK SHA256：`C7F057E3E87D602EEBD34092A4D1FA8891A4F5CF6DC0F0BE413D345B7742F2CE`，写入前验证包 SHA256、内部镜像 MD5、两项分区地址与实际 `res/arcs-mini/partition_table.json` 一致。
- 下载器只写下面两项，不写 boot/AP/wake_word/emoji/respak/KV，也未发送清空配置命令。注意首次启动日志出现 EasyFlash 扇区头校验失败及自动格式化提示，因此不能承诺固件启动时配置区完全未变化；联网状态见第 9 节。

| 分区 | Flash 偏移 | 文件 | 大小 | SHA256 |
| --- | --- | --- | --- | --- |
| app（CP） | 0x600000 | `build-mtt1.1/arcs-mini.bin` | 2672952 字节 | 71B0E6830F66456124DFEC3E6AEAE8AA21972A3D285261B55C4283A6404C75F2 |
| tone | 0x100000 | `res/arcs-mini/tone.bin` | 376832 字节 | D01022D04E6FD5387EA2A608B3915F2C542ACE8F49720C47D5281BF72843266E |

本次执行状态：**app + tone 传输完成，已重启进入新固件并核对同一 ChipID；外设验收未全部通过**（2026-09-04 11:58，Asia/Shanghai）。app 下发 2672952 字节、tone 下发 376832 字节均返回成功。随后 `adb reboot` 报 `error: closed`，首次脚本因此停止，原始失败证据保留在 `doc/merge_test_download.json` / `.log`。确认设备仍在 BOOT 后，进入其交互 shell，先查 help 确认存在 reboot，再执行 `reboot`（未追加 hard），设备回到普通 ADB，transport_id=29；未重新写镜像。

后续补充结果以本文第 9 节和 `doc/merge_test_followup.json` 为准。已确认 `v2hw` 存在且板型正确，不能只看未变的 2.6.1 版本号。此次没有做 Flash 全量回读校验，也没有听测声音或执行腿动作。

## 2. 测试前准备与接线

1. 先断电接线、确认舵机插头的电源/地/信号极性；禁止带电插拔。本次按用户要求只使用 GPIO 对应，不要求 FPC 丝印记录，具体见 `merge.md` 第 9 节。
2. 以狗自身方向定义腿位：左前 CH0/PA04、右前 CH1/PA05、左后 CH2/PA06、右后 CH3/PA07。底层 PWM 是 channel 4–7，而不是 0–3。
3. **运动工作台的 CH2/CH3 后腿标签与冻结固件相反。未统一前只认 CH/GPIO，禁用自动生成步态及按 UI 左右标签进行联动。** 不把 HOME 数值/ACK 当作实物接线证明。
4. 下载与第一轮只读检查时，优先断开舵机电源或拆开传动负载；电池/USB 保持稳定，不触发 PA13。不要让多个程序同时占用设备 shell。
5. 运动试验前将机身固定在安全支架上、四腿离桌、清空运动空间，人员远离关节，准备物理断电。先验证供电、GPIO 腿序、机械限位和急停，再接触地面动作。
6. 没有电池/电压不足、I2C/IMU 错误、HOME 未标定、接线不明时，只做只读测试；不执行四路 HOME、扫动或翻滚。量产单通道测试门槛为新鲜 VBAT≥3300mV；大动作另受固件 Type-C/IMU 门控。

## 3. 如何重新下载

1. 退出/停止“外设状态”的所有监控、网页和运动工作台，关闭其他 ADB shell。保持只有目标设备在线，或明确选中目标 transport/ChipID。
2. 打开 `D:\work\mhzw\arcs-mini\smart-car\dist\LifelikeCoreMassTool\LifelikeCoreMassTool.exe`；程序需要同目录 `_internal`，不能只复制 EXE。
3. 在“下载”页选择上述 `mtt1.1-app-tone.lpk`，选择 ADB 目标；核对清单仅 app@0x600000 与 tone@0x100000，勾选两项再开始。
4. 等待进入 BOOT/recovery、两个镜像全部下发、设备重启回普通 ADB。过程中不要拔线或切换电源；失败后停止，不盲目重写 boot/AP。
5. 下载后刷新设备列表，重新读取 ChipID，必须与下载前相同；运行下节只读检查。传输成功不等于 Flash 全量回读校验，亦不等于所有外设通过。

不要使用现有 OTA 包代替此 LPK：当前 OTA 包不包含 tone，新开关机音可能缺失。不要误烧默认 `build/arcs-mini.bin`，本次镜像来自 `build-mtt1.1`。

## 4. 第一轮：启动和只读烟测

建议先在“外设状态”选择设备→“启动摘要监控”或“打开网页工作台”；先不解锁舵机。命令行替代方法是在仓库目录运行以下枚举命令，然后以**本次实际 transport_id**进入交互 shell：

```powershell
$env:ADB_LIBUSB = '0'
.\tools\adb\adb.exe devices -l
# 将下面的 <实际ID> 替换为枚举得到的整数；不要直接照抄旧值 27/28。
.\tools\adb\adb.exe -t <实际ID> shell
```

进入 shell 后逐条执行，不要用一个命令字符串拼接多个操作：

```text
device get_device_id
version
v2hw status
v2hw power
v2hw servo state
v2hw gait status
v2hw interaction status
v2hw touch all
v2hw mpu
v2hw nfc peer status
v2hw nfc info
tdoa status
v2hw netcfg status
```

| 检查 | 通过依据 | 不通过/不足以通过 |
| --- | --- | --- |
| 新固件启动 | 同一 ChipID；v2hw 存在；board=arcs_mini_v2_1；运行稳定 | 只有 ADB 上线、版本号相同、仍 Command not Found |
| PWM 默认状态 | 未触发动作时 enabled mask=0、gait 不忙 | 任一路无指令上电、动作队列忙或自动复位 |
| IMU | status=0、who=0x68，倾斜后读数有变化 | 超时/固定异常数据/身份不符；单次正常不是姿态验收 |
| NFC 芯片 | PN532 info status=0、芯片/固件信息可读 | 只能代表芯片通信，不代表实卡/天线互认通过 |
| 触摸 | PA09/PA13 分别可读，点触后电平各自改变 | 仅一个静态电平；点 PA13 可能触发动作，应先隔离舵机电源 |
| 供电 | 电压、电池状态合理且连续稳定 | no-battery、unknown、低于测试门槛、明显跳变 |
| TDOA | 左右声源分别刺激后有有效读数且相对方向正确 | 静音 valid=0 正常，不能据此判传感器坏；单次角度不是完整通过 |
| 配网 | 返回门户、Wi-Fi 状态；与当前是否有网一致 | 不打开/关闭热点也能读状态；Wi-Fi 未连接不能算联网通过 |

若 NFC peer 正在运行，手动扫描与 selftest 前需在明确停止互认测试后执行 `v2hw nfc peer stop`；不要一边双板互认一边重复扫 I2C/NFC。读数解析失败时保留错误，不反复重启或清空 KV。

## 5. 第二轮：逐路舵机定位（现场人工执行）

本次下载不自动执行以下运动。完成断电接线确认、空载支撑、供电检查后再进行。

1. 停止其他运动控制。先发 `v2hw gait off`，确认 PWM 已关闭，再按 GPIO/CH 而不是工作台的后腿名定位。
2. 推荐量产综合工作台单舵机短测试：手动解锁，选 CH0–CH3，使用已确认的安全脉宽，短时 100–300ms；它会先检查电池并设置 5 秒租约。不要首次就扫全行程。
3. 命令行示例仅在**该舵机与机械零点已确认**时使用，逐条执行并在每次后确认 all-off；HOME 值不是未知装配的安全默认值：

```text
v2hw servo watchdog 1000
v2hw servo test 0 2100 150
v2hw servo all-off
```

4. 依次换为 `(通道,已标定HOME)`：`(1,900)`、`(2,2050)`、`(3,870)`。预期只动对应的一条腿；错腿、撞限位、卡住或异常电流立即物理断电，记失败，不靠软件换名掩盖接线问题。
5. 确认后将 FPC3–FPC6 实际对应 GPIO 写回接线表，并记录照片/原理图版次、操作员和日期。翻面后不要交换通道。

| 通道/GPIO | 冻结固件预期腿位 | 实际动的腿 | 实际 FPC 丝印 | 判定 |
| --- | --- | --- | --- | --- |
| CH0 / PA04 | 左前 FL | 待填 | 待填 | 未测 |
| CH1 / PA05 | 右前 FR | 待填 | 待填 | 未测 |
| CH2 / PA06 | 左后 RL | 待填 | 待填 | 未测 |
| CH3 / PA07 | 右后 RR | 待填 | 待填 | 未测 |

## 6. 功能验收清单

| 项目 | 操作与预期 | 初始状态 |
| --- | --- | --- |
| 开机音 106 | 冷启动听到一次开机音；无网提示排在后面，不重叠/死锁 | 未听测 |
| 关机音 107 | 电池供电、拔 Type-C 后长按，播完再断电；播音中插线应取消断电且之后音频可用 | 未测 |
| PA09/PA13 | 各自点触→对应电平/翻转计数改变；确认接线和门控后 PA13 右前腿六蹬并回 HOME | 未测 |
| IMU 交互 | 倾斜/翻面读数变化；108 倒置、109 晃动提示按事件触发，无连续误报 | 未测 |
| NFC 实卡 | 停止 peer；放入已知卡，多次读取 UID 一致，移走后不延用旧 UID 当新成功 | 未测 |
| NFC 双板 | 选两台不同 ChipID→“双板 NFC”；贴近反复识别、移开不误报，Target 能安全收尾 | 未测（需第二台） |
| 产品 peer | 固件白名单仅 Reader 1642ccbd / Target 1442ccbd；本次 1634cfbd 不在当前白名单，不用此项代替通用 NFC | 不适用当前设备的产品互认；通用 NFC 待测 |
| 声源定位 | 在安装的左右/前麦方向轮流说话、拍手；有效样本方向随刺激变化，安静时不误触发 | 未测 |
| RGB | 低亮度测试红/绿/蓝/关闭；观察颜色顺序与灯珠数量，结束 release 还原状态灯所有权 | 未测 |
| 基本动作 | 接线/零点确认后依次 stand、prone、单周期前/后/左/右及跑步；检查左右与实际一致 | 未测 |
| 翻滚/网球 | 完成安全条件且无 Type-C 束缚，单翻 1 个半圈、连续翻 2 个半圈、网球 1 次；中断立即卸力 | 未测；不能带 USB 强行绕过 |
| PWM 失联保护 | 固定空载装置，短动作后不再发送心跳；租约到期 PWM 全关；量产台锁定/退出应 all-off | 未测 |
| 整机 WDT | 长时间运行无误复位；真正超时复位需专用受控卡死测试固件/工装，不能通过看配置认定已通过 | 未测；不对当前业务固件随意注入故障 |
| 无网网页配网 | 无保存 AP/旧 AP 不可达约 60 秒→热点；三击可主动进入；手机连热点后扫描/提交，错误密码可重试，成功保存后恢复 STA | 未测；不为了测试擅自清空现有凭据 |

## 7. 云指令与完整对话

先做**不会驱动腿的映射检查**，它只说明指令被识别，不等于云端下发/实体动作通过：

```text
v2hw gait code TURN_LEFT
v2hw gait code BACKWARD
v2hw gait code DOG_FLIP_ONCE
v2hw gait code DOG_TENNIS_SERVE
v2hw gait code RUN_FORWARD
```

全部 47 个运动 code 和 8 个音量 code 清单在 `merge.md`。物理接线和保护确认后，使用设备真实已绑定云应用逐项下发；不要只用 `gait code` 替代整链路测试。

- 云端测试组：原生 action_list 数组、字符串化数组、parameters/params、运动与音量混合；非法 code/缺 action 不能执行；重复消息不能重复起步。
- 周期边界：cycles/COUNT/TIME 按来源换算，0 不能无限；单翻固定一次、连续翻固定两次、网球一次；SPEED/DISTANCE/ANGLE 未标定，不承诺精确距离/角度。
- 对话至少测：唤醒→ASR→回复→TTS→下一轮，播报中唤醒/说话，停止后重启、断网重连、过期消息和 task_id；旧录音/播放回调不进入新会话。
- 当前保留目标的全双工与原始录音回调链，来源使用 ACOMP 处理后 PCM；重点听是否有回声、回录、误打断，不能假定两者音频处理等效。
- 真实云端测试不修改/导出授权配置；记录只存脱敏事件与结果，勿附 Wi-Fi 密码、LicenseKey 或完整密钥。

## 8. 结果记录与放行

- 在“外设状态”以实际 ChipID 建立检测会话；默认“未测”，人工观察后才改通过/失败/不适用。切设备自动清空，同一设备复测点“新一轮检测”。
- 导出 JSON 到独立文件名，例如 `smoke-<ChipID>-<日期时间>.json`，保留操作员、硬件版次、镜像 SHA256、GPIO 与腿位接线确认、失败复现条件；不要覆盖上次记录。
- 阻断放行：GPIO/腿序不明或后腿映射冲突未解决、机械卡死/供电异常、任何保护失效、固件启动失败。其他未测项不得以本地主机单元测试通过替代。
- 本次已完成的编译/主机测试参见 merge.md；本次实际下载和只读检测结果在下面记录，其他项目仍维持“未测”。

## 9. 本次下载后只读检测结果

检查时间：2026-09-04 11:57–11:58（Asia/Shanghai），普通 ADB transport_id=29。

| 检查项 | 实际返回 | 结论 |
| --- | --- | --- |
| 设备身份 / 版本 | ChipID=6b3bc01b1634cfbd；2.6.1-b544bd4a | 与下载前芯片一致 |
| 新固件 / 板型 | board=arcs_mini_v2_1；actuators=ready；servo0..3=PA04..PA07 | 合并固件已启动，V2 命令可用 |
| PWM / gait | enabled=0x00、active=0、mode=idle；gait ready=yes、busy=no、last_error=0 | 检查时四路 PWM 关闭；未做机械运动验证 |
| 电池 / 舵机供电 | VBAT/servo pin2=0mV，battery=no-battery，返回 -5 | 不满足运动测试条件；需现场检查电池/供电，不自动驱动腿 |
| 触摸静态读取 | PA09、PA13 均 status=0、level=1 | 读取通过；实际点触翻转未测 |
| MPU6050 / IMU 交互 | mpu 返回 -3；interaction ready=no、status=-19、samples=0 | 未通过；需检查 MPU 供电/接线/总线，不据此直接认定芯片损坏 |
| NFC 芯片 | PN532 status=0、ic=0x32、fw=1.6、support=0x07 | 芯片通信通过；实卡/天线/双板未测 |
| NFC peer | status=-2（device not ready） | 当前设备不在产品互认白名单；不以此否定 PN532 通信结果 |
| TDOA | 返回状态和双麦电平；v=0、side=UNKNOWN | 无有效方向样本，尚未进行左右声音刺激验收 |
| 网络状态 | available/started/connected/saved_ap/internet 均 yes | 固件报告已联网；未测试离线门户提交、真实云对话 |
| 只读指令映射 | TURN_LEFT→turn_left；BACKWARD→backward；DOG_FLIP_ONCE→roll；DOG_TENNIS_SERVE→tennis_serve；RUN_FORWARD→run_forward | 5 个例子映射正确，代码确认此命令只查表不执行动作 |

启动日志另见 EasyFlash sector header check failed / format 提示（0x30f00000–0x30f05000），以及部分 KV 项缺失。下载器未写该区、未重置凭据；旧固件未采集同等启动日志，因此无法判定是否为本次升级新增，也不能把配置保留写成已完整验证。当前仍报告有保存 AP 且已联网。本次未为排查导出配置、密钥或密码。

本次结论：下载与新固件启动完成；供电、IMU 为运动验收阻断项，后腿 UI 标签冲突仍需统一。未运行舵机、翻滚、NFC 实卡、配网提交或真实云端动作测试。功能清单中的人工项目维持未测。

## 10. 原对话流程恢复版回归（已烧录，声学验收未完成）

恢复版：`build-mtt1.1/mtt1.1-dialogue-restored-app-tone.lpk`，SHA256 `2B7D8B25A043E29A115D9446170472C458605495A8EB376DF4950CBCEB4D4983`。包内 app@0x600000 为 2663296 字节；tone@0x100000 与上次相同。已经正确下载过 tone 的当前设备只需选择 app 更新，不改 boot/AP/KV。操作前重新枚举、核对 ChipID，不能照抄旧 transport_id；失败先保留错误、停止写入。

1. 保持同一 Wi-Fi、云应用、音量、说话距离和环境；先停止量产监控页面，避免额外 shell 负载。固定机身，不发运动指令；供电与 IMU 异常未解决前不测腿。
2. 语音连续说 20 轮普通问题（不包含动作词），每轮记录：是否识别到唤醒、ASR 是否完整、是否收到回复、说话结束至首次声音的等待秒数。记录回复成功数、延迟中位数和最大值，不以单次成功验收。
3. 再测 10 次回复播放中唤醒/打断，以及 10 次“停止会话后重新唤醒”。检查没有必须重复唤醒才开口、无旧回复串入新会话、无卡在等待状态。
4. 若仍漏回应，区分“没唤醒”“有唤醒无 ASR”“有 ASR 无服务端回复”“已收到 TTS 但没声音”；只采集脱敏事件与时间，不导出账号/密钥/完整原始云日志。
5. 按第 6 节复测开机 106、关机 107、关机中 USB 取消后能再次对话；IMU 恢复后测 108/109。因为已回退共享播放器实现，不能把它们视为自动通过。
6. 最后检查普通音量指令和云端动作分发仍能识别；物理动作必须等供电/IMU/腿序通过后再测。响应延迟与动作执行验收分别记录。

| 项目 | 当前结果 |
| --- | --- |
| 原对话处理 / SDK 回退静态核对 | 通过；与动作、声音资源、WDT 等合计 17 项主机检查通过 |
| 恢复版编译与 LPK 内容校验 | 通过 |
| 恢复版实机烧录 | 已完成，设备 6b3bc01b1634cfbd；见 dialogue_restore_download.json |
| 连续 20 轮回应率 / 延迟 | 未测 |
| 播放中打断 / 停止后再唤醒 | 未测 |
| 开关机声音 / USB 取消后恢复 | 待恢复版实测 |

### 10.1 恢复版后续真实测试记录

2026-09-04 已只写入恢复版 app，下载后核对 ChipID 一致。`dialogue_restore_text_probe.json` 的文字入口“你好，请简短介绍你自己”获得真实云端回复：首音频帧约 3246 ms，209 个音频帧解码为 240768 字节 PCM，解码失败数 0。45 秒窗口未捕获 PLAY_END，用户未确认扬声器实际听感；不能将此计为完整声学通过或连续对话通过。`dialogue_restore_voice_probe.json` 未捕获新的唤醒事件。该设备不是后续 d59d 板。

## 11. d59d 板唤醒优先排查

以 `wakeup_diag_download.json` 确认是否下载成功，未成功不得声称运行了新诊断代码。诊断镜像包名和 SHA256 见 merge.md 第 14 节。

1. 保持舵机电源断开，核对唯一连接设备 ChipID `63180b1a4533d59d`。一次只能打开一个 ADB shell；量产工具的监控先关闭。
2. `v2hw netcfg status` 确认 connected/internet。现有 result=1 表示未找到保存的 AP，不是已证实密码错。需现场恢复可用 Wi-Fi 后才测云端回复，不在聊天或日志里提供密码。
3. 诊断版上线后，前后分别执行 `wakeup_diag status`：对设备说 3 次“小聆小聆”，每次间隔 5 秒，再单击一次。记录有无提示音、输入/提交/关键词计数和 work_mode。
4. input 不增长查录音/回调；input 增长但 submitted 不增长查 ACOMP 通道；提交增长但关键词不增长，检查实际资源词、声音电平和识别结果，必要时短暂 `wakeup_diag level 1` 对照，之后恢复原状态或重启，不能一上来将门限调到最敏感。
5. keywords 增长但不启动云端，查 work_mode、can_wakeup、网络和 start 返回值；文字入口成功而语音不成功时，继续查录音上传和服务端 ASR。
6. 联网后完成 20 轮普通语音问答、10 次播放中打断，记录成功率与首声延迟；文字入口首音频帧到达不能替代这项验收。

本轮在旧固件上退出了配网但仍未联网，尚不能判断正常语音回应率。2026-09-04 15:13 左右开始的下载，在等待 BOOT 设备 120 秒后超时停止；`wakeup_diag_download.json` 为 failed、written=[]，实际未写入任何分区。设备没有重新枚举，须现场断电重新连接再确认设备，不盲刷其他分区。新诊断版尚未运行。

### 11.1 设备重新上线后的追加证据

旧固件以 transport 6 重新上线，ChipID 仍为 d59d，Wi-Fi 一度 connected/internet=yes。文字入口测试刚启动云端流程约 2.3 秒即出现 `error:203`，SDK 定义为 `WIFI_ERROR_STA_LINK_LOSS`，会话退出，没有取得本轮回复音频。之后以现有 `interact start` 注入关键词事件，日志明确接受关键词，证明事件处理和语音唤醒模式开关并非完全禁用；这只是软件注入，不代表麦克风识别成功。该轮再次出现 203 断链，TDOA 的双麦 mean/peak 均为 0，两个模拟增益均为 30 dB、数字增益 0 dB。

以上可以确认两次对话受网络断链影响，但尚未确认断链原因，也未确认零音频来源。此后重试诊断下载，独立记录为 `wakeup_diag_download_retry.json`，不得覆盖首次失败证据。三个脱敏观察文件保存在本任务 work 目录：`wakeup_device_returned.json`、`d59d_online_text.json`、`d59d_injected_keyword.json`。
