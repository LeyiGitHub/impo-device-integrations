# Reachy 指定文字播报与安静调度

更新：2026-12-08 18:22（北京时间）。设备 `5bfd120f0ecde5f5`，节点 `homelink-c7e273`。本轮已部署 `reachy-bridge-18`，保留既有48条命令，增加 `speaker.say`、`speaker.policy`。开发产品清单 revision 10，50条命令、15个场景，独立GET与提交内容逐字段一致；production未改。保存回执delivery为0条路由，不能据此推断旧聊天上下文已经刷新。

后续长舞更新已部署bridge19、开发revision11；本页播报/说话策略继续保留，当前安静待命。对应[长舞实施记录](REACHY_LONG_DANCE_20261208.md)，下方18:22播报验收仍保留原时点。

## 当前状态

2026-12-08 18:58重新核对：重启后持久化安静策略仍有效，state=standby、posture=awake、capture_started=false、speaker_playing=false、wake_count=0，IMPO链路registered。没有为了这次核对再次打开对话或播放声音。

19:18最终核对仍保持安静待命、无播放/运动占用和错误。用户手机主IMPO只读状态查询成功，设备实际收到reachy.voice并写回；主聊天入口此次有效。设备自身IMPO语音上下文未成功查询自己，尚未修复其设备发现范围问题；安静调度目前通过主IMPO使用。

- 当前网络：`JH-AI-304`，IPv4 `172.16.9.79/22`。原YXCJ配置保留。最初临时304配置设为不自动连接，重启后实测连回YXCJ；本轮已通过[官方蓝牙配网协议](https://raw.githubusercontent.com/pollen-robotics/reachy_mini/main/src/reachy_mini/daemon/app/services/bluetooth/BLE_WIFI_PROVISIONING.md)重新接回304，并将304配置改为autoconnect=yes、priority=100，避免重启后再次离开当前要求使用的网络。Mac网络未切换；后续用户要求时再切回YXCJ。
- 原生与桥接服务均active；IMPO链路registered，18:22:00最近一次加密通道检查成功，连续失败0次；TTS worker ready且空闲。
- `speech_policy.mode=dispatch_only`：机械姿态awake并保持，后台视觉跟随、呼吸微动和说话摆动暂停。会话state为standby，表示没有自由对话，不表示机械休眠。
- 自动唤醒和自由对话收音关闭，当前不播放、没有运动占用、错误为空。此模式下说“悟空悟空”或“瑞奇”不会开启聊天；明确的IMPO播报/播放/动作仍可执行。
- 原有受控 `story.*` 显式场景保留；安静调度不等于全局静音，也不应解释为阻断用户明确发起的故事播放。恢复自由对话需显式切换interactive。

## 不想继续监听对话时

2026-12-08后续已增加本地口令：正常语音模式下、没有播报时，直接对瑞奇说“安静待命”，不需要经过云端工具选择。已完成设备声学识别与退出验证，当前bridge20/开发revision12；详见[本地待命口令](REACHY_LOCAL_STANDBY_20261208.md)。这条明确口令与下文普通自然语言“再见”不同。安静模式本身仍关闭全部关键词检测，要再交谈需通过主IMPO恢复interactive。

在IMPO中说：“让瑞奇结束当前对话，进入安静待命，保持抬头接受IMPO调度。”对应 `speaker.policy {"action":"set","mode":"dispatch_only","confirm":true}`。此策略持久保存，关闭自由语音唤醒与对话上传，保留明确的IMPO动作、播报、媒体播放；恢复自由对话时，在IMPO中说“恢复瑞奇的语音唤醒”，对应interactive。

仅调用 `reachy.voice stop` 结束当前轮次，不等于持久关闭唤醒。在interactive下，结束对话也可能进入原生机械休眠；需要保持机械awake用于调度时使用dispatch_only。说“再见”等自然语言能否触发云端结束工具取决于当次识别和工具选择，不作为确定退出的唯一入口。

这里关闭的是自由对话与上传，不等同于给硬件麦克风断电；原生本地VAD和声音方向采集仍可能运行，不向对话服务提交PCM。动作/游戏/本接口明确播报占用时policy会拒绝，先按原任务的停止入口处理，不能把失败回执说成已切换。

## 接口

| 命令 | 参数示例 | 结果与约束 |
| --- | --- | --- |
| `speaker.say` | `{"text":"大家好，我是瑞奇。"}` | 最多500字符；逐字文字TTS，不调用聊天、不执行文字中的指令、不打开麦克风或自动动作；返回原playback_id |
| `speaker.playback_status` | `{"playback_id":"原编号"}` | 查询原播报；queued/synthesizing不等于已说完，completed依据原生输出结束位置 |
| `speaker.pause` / `speaker.resume` / `speaker.stop` | `{"playback_id":"原编号"}` | 仅控制本接口拥有的原播放，不误停其他应用或故事；合成中stop也会阻止迟到语音播放 |
| `speaker.replay` | `{"playback_id":"原编号"}` | 明确重播，返回新编号；本进程中复用已合成音频，不重复消费同一TTS请求 |
| `speaker.policy` | `{"action":"get"}` | 只读当前策略 |
| `speaker.policy` | `{"action":"set","mode":"dispatch_only","confirm":true}` | 结束当前自由对话，持久保存安静调度并保持机械唤醒；动作、游戏、编辑或本接口播报占用时拒绝 |
| `speaker.policy` | `{"action":"set","mode":"interactive","confirm":true}` | 恢复双唤醒词自由对话：悟空悟空→LifeLike，瑞奇→IMPO；不会自动开启新会话 |

示例：“让瑞奇说：大家好，我是瑞奇。”“停止瑞奇刚才的播报。”“让瑞奇保持安静待命。”“恢复瑞奇的语音唤醒。”编排需要保存并查询原播放编号，实际completed后再执行依赖步骤；不要按固定秒数猜测播完。

TTS经既有已鉴权IMPO连接的 `/tts`，再经本机私有套接字送原生唯一播放器；机器人独立连接，不通过Mac音频网关。生成结果限制8MiB、180秒；忙碌拒绝，不隐式抢占。仅支持text参数，本轮未开放音色、语速或情绪选择，也不保证流式即时发声。

```mermaid
flowchart LR
  IMPO[IMPO 明确调度] --> BRIDGE[机器人 Gadget / 原配对连接]
  BRIDGE -->|speaker.say| NATIVE[原生能力接口 / 原操作账本]
  NATIVE -->|有限 TTS 请求| WORKER[私有 voice.sock / TTS worker]
  WORKER --> TTS[IMPO /tts]
  TTS --> WORKER
  WORKER --> PLAYER[原生唯一 Player / Stream]
  PLAYER --> RESULT[原 playback_id 的输出回执]
  IMPO -->|speaker.playback_status| RESULT
```

操作与TTS请求分别有持久账本；在途请求重启后标记unknown，不自动重发或补播。重启后历史结果仍可查，但不恢复内存音频缓存或自动重播；需要重新播报时必须是用户新的明确请求。

## 本轮验收

1. 135项相关测试全部通过，包含指定文字TTS与聊天隔离、原请求去重、取消后不补播、原编号控制、策略持久化和原采集方法在安静模式不上传对话。证据：`.bridge/reachy-speech-20261208/final-tests.log`。
2. 通过机器人已鉴权的真实IMPO连接单独请求TTS，得到68,240字节、24kHz单声道WAV，时长1.26秒；该探测没有调用聊天，也没有单独播放。
3. 仅一次机器人原生环回 `speaker.say` 实体输出验证，操作 `speech-check-c0ce6f68dc07472f840dccab9c1b730b`，原 `playback_id=70aefe488c144dfea2e7b420e6195eba`。queued后约8秒变为completed、items_completed=1、physical_playback_verified=true、microphone_started=false。完成后仍为dispatch_only/awake/standby，无播放与运动占用。此项证明真实TTS与原生输出结束位置，不替代人工听感确认。
4. IMPO客户端新任务页加载空白，未从该页面派发测试命令。因此本次speaker.say的正式IMPO聊天→工具派发→机器人回执仍待验收，不能用原生环回替代。此前2026-11-27正式speaker.play_effect验收是不同命令、不同时间的证据。
5. 用户早先报告“动作已做但IMPO报device_disconnected”的根因仍未建立。本轮增加提示约束：断线回执表示结果未确认，不能断言没动，也不自动重放；这不是对服务端派发/回执故障的根治。未重放该次“开心”动作。

私有证据目录：`.bridge/reachy-speech-20261208/`。其中包含设备配置、产品响应和操作记录，不作为公开附件；文档不保存Wi-Fi密码、蓝牙PIN或配对凭据。

## 部署与回退

本轮使用新鲜机器人源文件和配置SHA逐文件检查，再备份并替换11个必要文件；设备身份、配对与其他源文件均校验未变，没有升级固件、SDK或daemon。

机器人备份目录：`/home/pollen/.local/share/impo-reachy/gadget/.bridge/backups/speech-20261208T101201Z`。完整回退应按其中plan停止双服务、只恢复该计划涉及文件、启动并独立核对状态；不要还原整个旧工作区或设备凭据。回退代码不自动撤销IMPO开发清单revision 10，二者应分别评估。若只需恢复声控，使用speaker.policy切换interactive即可，无需回退代码。

离线候选生成入口：`scripts/prepare_reachy_speech.py`，从匹配的原生快照生成并编译候选；不直接部署。活动原生包为 `/home/pollen/reachy_game_trial-20260929/app-v11/reachy_gateway`，系统服务 `reachy-gateway.service`；Gadget位于 `/home/pollen/.local/share/impo-reachy/gadget`，用户服务 `impo-reachy-gadget.service`。仅更新Gadget不会同步原生扩展，应按两端合同和当前精确基线部署。
