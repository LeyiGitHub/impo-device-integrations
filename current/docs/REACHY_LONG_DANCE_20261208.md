# Reachy 长舞蹈实现与验收

2026-12-08。已部署bridge19及终点稳定检查修正，114项相关检查通过，四种段落在设备SDK中已完成全50Hz轨迹、当前朝向IK和节目速度限制校验。60秒节目完整原生实机轨迹与中途停止均通过；开发清单revision11已独立GET逐字段核对一致，保留50条命令、15场景，production未改。扩展已有 `reachy.dance`，没有另建运动写入器。

**手机IMPO主聊天的只读状态查询已验收，设备语音会话仍未成功查询自己。新长舞的正式云端起播/停止未单独试跳；云端目录、只读派发和原生实机轨迹分别记录，不将其合并称为所有表演端到端验收。** 具体证据见文末。

## 新增三套节目

| move | 名称 | 主编排时长 | 段落 |
| --- | --- | --- | --- |
| `energy_60` | 活力律动 | 60秒 | 4段 |
| `disco_90` | 迪斯科串烧 | 90秒 | 6段 |
| `showtime_120` | 派对大秀 | 120秒 | 8段 |

段落使用官方库现有的歪头、摇摆、复合旋转和天线动作，节奏80BPM；完整段落各15秒，含平滑入场、动作间过渡和中性结尾。节目通过不同顺序串接，长节目仅repeat=1；原六种舞蹈及桥接repeat1–2保留。时长为主编排时间，准备、测量和入场会增加实际总耗时。未添加音乐或承诺与音频精确同步。

可对IMPO说：“让瑞奇跳60秒活力律动。”“让瑞奇跳90秒迪斯科串烧。”“让瑞奇表演两分钟派对大秀。”“查看瑞奇舞蹈进度。”“让瑞奇停止跳舞。”旧会话若未加载新名称，需要重新读取瑞奇能力。正式聊天派发与原生环回验收分别记录，不能以清单保存代替现场执行。

调用示例：`reachy.dance {"action":"start","move":"energy_60","repeat":1}`。status和stop沿用原接口：`{"action":"status"}` / `{"action":"stop"}`。回执新增dance_id、segments_completed、segments_total、segment_index、active_segment及起止时间。started/running只代表开始；所有段落实际成功才completed。某段失败或取消后不再启动后续段落，不重试。

## 保留的约束

- 每个独立录制片段仍不超过原生30秒限制；不扩大姿态包络、不降低IK或URDF关节余量。源幅度不自动缩小，完整轨迹在当前身体朝向校验，并保留运行时校验。
- 继续由原生DanceService和唯一MotionController控制；不启动第二个SDK/电机写入器，不使用无限循环。
- 机械必须已awake且原生控制器空闲；dispatch_only安静调度兼容，不需要开启自由对话或收音。
- stop取消当前原生舞蹈及剩余段落，是软件取消入口；不等于机械急停，也不会停止其他播放器。
- 新增节目速度策略：头部转动≤120°/s、平移≤0.18m/s、天线≤220°/s、身体≤45°/s。这是节目选材限制，不宣称为硬件最大速度。已验证四种片段的实际峰值分别不超过113.3°/s、0.1256m/s、188.44°/s，身体不主动旋转；保留原有IK、关节余量和目标验证。
- 最初选入的yeah_nod/neck_recoil等瞬态组合在速度分析中出现约750°/s、0.75m/s的跳变，部署前已替换。速度拒绝使用独立异常，且舞蹈准备子进程对新段落禁止回落到跳过该检查的旧路径。

## 源文件与离线复现

- `reachy_dance_catalogue.py`：两端共用节目名称、段落与时长。
- `deploy/reachy-long-dance/dance.py`：候选原生舞蹈服务，保留旧舞蹈并增加有限节目调度、进度与取消。
- `deploy/reachy-long-dance/baseline.json` / `native.patch`：原生文件的精确基线与可评审差异，包含仅针对天线稳定回读的motion.py修正。
- `scripts/prepare_reachy_long_dance.py BASELINE NEW_OUTPUT`：仅校验基线、生成并编译候选；不连接设备、不部署。
- `reachy_extras.py`、`reachy_gadget.py`、`config/reachy.manifest.json`：bridge19目录与参数。
- `tests/test_reachy_dance_programmes.py`：完整分段成功才完成、取消后不发后续、失败保留部分进度、拒绝长舞重复、原短舞兼容、合成片段平滑衔接。其运动所有者为模拟对象，不证明实机运行。

114项相关回归在包含numpy/scipy/aiohttp/soundfile等依赖的Python3.12环境通过；设置 `REACHY_NATIVE_MOTION` 指向生成后的motion.py，四项终点测试实际执行该文件的_wait_near方法，验证静止天线量化可通过、真实天线运动仍阻断、头部/平移稳定要求未放宽、天线目标7°容差未放宽。首次使用依赖不全的旧虚拟环境运行存在缺包失败，修正验证环境后通过，未据此修改原TTS行为。

私有证据目录 `.bridge/reachy-dance-20261208/` 保存新鲜原生/桥接快照、源哈希、preview、两轮部署、完整IK与测试日志。最终生成候选为native-candidate-v5，完整IK结果为native-ik-validation-v5.private.json，114项回归为final-tests-v5-fixed.log。

## 连接恢复、部署与实机记录

最初旧304地址不可达，网段/mDNS/蓝牙和用户Control均找不到设备。用户恢复上线后，蓝牙实测已连回YXCJ/192.168.31.136；通过原配网认证恢复JH-AI-304/172.16.9.79，并将304配置改为autoconnect=yes/priority100，保留YXCJ，未切换Mac网络。SSH原主机密钥与硬件ID5bfd120f0ecde5f5均匹配。配置中dispatch_only重启后仍有效，未发生新语音唤醒。

两次源文件部署均检查精确SHA、空闲状态、身份/配置保持并备份，失败仅回退该批文件。先更新桥接3个文件和原生5个文件，再增量更新原生motion.py；未升级固件、SDK或daemon。备份目录分别为机器人Gadget的 `.bridge/backups/long-dance-20261208T110231Z` 和 `.bridge/backups/long-dance-20261208T110858Z`。完整回退按逆序恢复各计划，不还原整个旧工作区或凭据；网络调整单独记录。

首次原生环回试跳energy_60，dance_id=bc472eeff56e4c70a94b50f7982c22a5；第1段完成，第2段终点未通过稳定检查，立即停止后续，未自动重播。随后静止采样65帧/2.25秒，右天线回读跨度0.703°，头部相邻变化≤0.16°、平移≤0.122mm。_wait_near原先要求天线波动≤0.5°，而_settled_snapshot已经允许1°；统一为1°，保留目标7°及头部所有限制。该修改不绕过失败结果，也不更改原次回执。

修正后新试跳energy_60，dance_id=4a21476329f644d1b5186abb03364769，4/4段全部completed，含准备/入场实际69.46秒，末段原生返回完整录制输出且实际头/天线/身体接近终点。随后disco_90取消验证，dance_id=78ecbf4082814d44941549ad3ec78ccd，在首段运行14秒后明确stop，实际cancelled、0/6段完成，未启动后续。结束等待3秒后motion_busy=false，仍dispatch_only/awake/standby、capture_started=false、speaker_playing=false。

两次调用均通过机器人原生环回接口，不是IMPO聊天派发；记录为physical-test-v5-result.private.json。90/120秒整套现场表演及人工观感尚未分别确认，不以复用片段或模拟测试代替。云端真实语音消息上下文的只读目录/状态派发另行记录。

清单保存回执与独立GET一致：revision11、50命令/15场景，production保持原样。delivery为0条路由，不据此宣称旧会话目录已刷新；真实派发需看设备侧本次收包和结果日志。首次试跳失败和修正后的成功记录均保留，未覆盖原失败结果。

## 云端目录与派发仍有边界

使用原机器人配对连接，在reachy-impo-voice-v1上下文提交一次固定合成测试音频，要求“只查询瑞奇当前舞蹈状态和可用节目，不要跳舞或播放”。未打开新的麦克风采集，也未播放生成语音。请求47406727-6cef-4508-904a-4dec131797f8在21.75秒内收到关联回复，但回复称只看到小智/球球/LanderPi，找不到瑞奇，因此没有成功派发目标查询。同期链路registered、加密检查成功，last_command仍未出现查询调用，机器人保持原取消任务和安静待命。

这是语音会话未能完成目录发现/工具选择的证据；尚未取得云端原始list-gadgets返回，不单凭模型文字答复断言具体权限或服务端根因，也不把registered等同于用户主会话端到端可控制。桌面UI连接超时，未能从桌面派发；随后用户在手机主聊天做仅状态查询，明确反馈“返回瑞奇的实际状态”。机器人同期独立记录19:17:20.567收到reachy.voice、19:17:21.387写回结果，用户端确认收到，形成此次只读请求的闭环。最终19:18:15仍standby/dispatch_only/awake、无对话上传/播放/运动占用、错误为空。

主聊天本次没有重现设备语音会话的自发现失败；这不等于设备语音会话范围问题已修复。私有证据为cloud-readonly-intent.json、cloud-readonly-result.private.json及phone-main-chat-evidence.private.json。未为了测试重配IMPO身份或更换账户，也没有开始新的云端舞蹈。
