# 对话轮次与流式上行核对（2026-09-20）

目标：唤醒回应后录音、连续对话、再次唤醒打断，输入与回复属于正确任务。板型 arcs_mini_v2_1，MIC1，软件 AEC，Cloud VAD 半双工，句末静音 600 ms。未恢复已撤销的 ASR/TTS 文本或音频录制功能。

## 代码中确认的问题及处理

| 边界 | 确认的问题 | 处理 |
| --- | --- | --- |
| 开始任务 | task_started 抢先到达后，又被调用栈写回未开始；等待计时器在发送后才启动 | 状态、等待标志和 watchdog 在发送前设置，不在返回后覆盖 ACK |
| 打断 | start_task 已发但 ACK 未到，被当作无需终止，在旧任务未结束时复用连接 | 对原 task 发送 terminate，等待确认；发送/建联异常走延迟回收，不伪造成功 |
| 结束上行/任务 | end_audio、end_task、terminate 的快速 ACK 可被发送后的状态写入覆盖 | 等待状态前置，失败只作用于原 recovery epoch |
| 播放结束 | 排队 PlayEnd 没有代际，可推进新轮，甚至在检查后被新唤醒抢占 | 事件携带 producer 捕获的 generation；PlayEnd 分发与换代互斥；阻塞关闭放在锁外 |
| 下行二进制 | 帧没有 task ID，旧任务音频可落入新任务窗口 | 只有当前 handler、已确认任务、audio_response_start/end 窗口且非终止阶段才接收 |
| 录音错误 | 初始化/关闭失败仍发送 InitEnd/CloseEnd/TerminateEnd 成功事件 | 失败进入当前轮延迟退出，不继续启动新轮 |
| ACK 前停止 | 等待 task_started 时，停止只设置 pending，仍继续采样 | 立即冻结采集，ACK 只恢复剩余数据发送；pending 与 ready 加同一把锁 |
| 溢出/发送失败 | capture 溢出后 sender 空转；网络拒收音频后继续发送后半句 | 失效 sender 退出，故障轮中止；不把残缺句子当作正常输入 |
| 上行积压 | clean capture 外还有 256 × 40 ms 的隐藏发送队列 | Cloud VAD 队列缩为 4 帧（160 ms）；冷建连前缀最多保留 16 秒，发送追上后收紧为 4 秒实时积压 |
| 空闲退出 | 本地 30 秒从 TTS 完成计时，只能看到最终 ASR，长讲话会被误杀 | Cloud VAD 模式不启用这条本地计时；保留协议 ACK/TTS 超时恢复 |

正常链路仍为 16 kHz 单声道 PCM，每 1280 字节（40 ms）发送一帧。`lingxin status` 增加只读 round/start_seq、ACK、收发帧计数，只有主动查询才输出，不打印对话内容。

## 验证

- `tools/test_lingxin_round_races.py`：执行生产函数，注入快速 ACK、延迟回调、检查后抢占、ACK 前停止、录音失败和发送失败；新增用例先在旧实现上出现断言失败，再通过修复。
- `tools/test_lingxin_clean_capture.py`：保留提示音/尾帧/跨唤醒隔离测试，新增 overflow 退出验证。
- 首版 53 项回归通过；冷启动补充 8 秒前缀保序用例，capture 子集 6 项通过，完整 54 项复验通过。
- 软件 AEC 冷启动修复构建通过：`build-aec-software/arcs-mini.bin`，2,610,344 字节，MD5 `e62d18e2a54324007de56c19ab426875`。
- 构建日志：`tmp/build-dialog-round-fix-soft.log`。保留原版本号 2.6.8，未覆盖 history-bin 归档，未提交或推送。

## 设备验证边界

上述是代码可达问题与确定性交错回归，不能证明用户之前每一次错答都由其中某一项造成。设备仍需测试：一次唤醒后连续三个不同问题、上传阶段再次唤醒、TTS 播放中打断、长讲话和网络恢复。

客户端发送计数表示传输层接受，不能替代服务端 ASR/LLM 输入核对；最终需结合用户实际听到的回答和后台记录。

### 首次设备联调

- 首版 CP 烧入并回读校验通过，MD5 `efe9d2062c7bffb82f6a58fcd1027ad6`。
- 用户确认首次“一加一等于几”无回复，再唤醒后三问均正确。日志确认首次 task 尚未发出，4 秒 capture 溢出；后续连续轮 epoch 3/4/5 各自有 ACK、上行和下行。不能把首次无回复计为通过。
- 用户确认故事播放中再次唤醒，问“十减三等于几”正确回答，未续播旧答案；日志显示新的 wake generation/round epoch。
- 因冷建连明确超过 4 秒，补充 16 秒启动保留区；开始发送并追上后仍收紧为 4 秒。新增模拟等待 8 秒的测试，在原实现断言失败，修改后完整前缀保序、实时积压上限测试通过。
- 证据：`tmp/dialog-round-live-20260920.log`、`tmp/dialog-round-interrupt-20260920.log`、`tmp/flash-dialog-round-fix-soft-20260920.log`。
- 冷启动修复版已重烧并通过回读校验，MD5 `e62d18e2a54324007de56c19ab426875`，记录为 `tmp/flash-dialog-round-cold-fix-soft-20260920.log`。
- 重烧后 ADB 反复重新枚举并进入 offline；用户确认设备正常开机、能响应唤醒。恢复 ADB 后仍保留轮次计数，不能仅据 USB 掉线判定整机重启。
- 冷启动首问“三加五等于几”有回复，但用户核对后台 ASR 为“加五等于几啊？”，设备答十，未通过句首识别验证。随后唤醒提示音后等 1 秒说同句、以及不再唤醒连续说同句均正确。日志 `tmp/dialog-round-cold-first-wake-20260920.log` 在唤醒时因 USB 中断而截断；后续 `tmp/dialog-round-cold-after-reply-20260920.log`、`tmp/dialog-round-asr-contrast-20260920.log` 仅有状态及计数，不能据此证明丢字发生在设备还是 AEC/ASR。
- 未进行长时间弱网/断网复测，暂不据短测宣称全部概率性问题消失。

### 提示音结束的重复等待

- 检查发现 `on_tone_event(COMPLETED)` 先经 `voice_player_local_tone_event` 排空扬声器，后又在唤醒分支重复排空。底层 RUN 状态的 FLUSH 即使队列已空，仍等待一个缓冲周期加 10 ms；当前 16 kHz / 256 样本下额外请求等待 26 ms。这期间输入门仍关闭，抵达的 AEC 帧直接丢弃，扩大启动缓冲不能补回。
- 应用层返回并复用本回调的“已排空”状态，唤醒、本地指令、离线提示与关机复用首次等待；缺少 PLAYING 回调时保留一次排空兜底。未改 SDK、未删除 callbacks_idle 的旧回调隔离保护。
- 新增 `tools/test_lingxin_prompt_boundary.py` 执行真实生产回调：旧代码断言一次排空失败，修复后正常唤醒、离线、本地指令、关机、缺 PLAYING 场景均通过。完整对话与相关提示音测试合计 67 项通过。只读复查无阻塞项。
- 最新软件 AEC 编译并烧录回读校验通过，固件 MD5 `78928f4d069f980de7bebbaf0ecd87ad`，仍为 2.6.8；烧录日志 `tmp/flash-dialog-prompt-boundary-soft-20260920.log`。
- 去重版首次测试用户仍报告首问无回复，第二次两个问题正确；该次 USB 在首次唤醒时断开，恢复时已到后续任务，无法确定首问失败原因。因此去重并未证明消除间歇性首问无回复。
- 用同一固件重启，再做只问一句的隔离测试，并让采集程序断线后自动重连。用户确认首次有回复但 TTS 曾卡顿；`tmp/dialog-cold-isolated-20260920-2.log` 保留 gate_gen=1 / epoch=2 / start_seq=1，ACK、112 帧上行（143360 字节）、10 块下行及随后连续监听的证据。此次没有新增唤醒就收到首轮回复，但不能以单次成功覆盖先前失败。
- 同一日志随后又捕获 epoch=6 的网络发送失败、心跳超时和连接退出。网络异常已确认存在，但不能把此前所有首问/漏字/TTS 卡顿都归因为网络。未盲目扩大 TTS 缓冲或放宽超时。
- 用户把网络设备靠近后仍报告两问无回复；采集 `tmp/dialog-wifi-near-failure-20260920.log` 时又看到后续任务上行与45块回复音频，需进一步区分具体轮次及实际播放。注意 `wifi status` 的 RSSI 来自 `wifi_mgr_sta_get_connected_info` 返回的连接配置缓存，-74～-83 dBm 不是实时测量，不能据未变化的数值否定靠近效果，已向用户更正。

### 标量现场诊断

- 增加最近四个 capture generation 的帧数、接收时长、peak、幅度达到512的帧数、门控丢帧/采集拒收计数和最大积压。generation 不严格等同云端轮次；门控计数包含提示音，拒收计数包含停止后帧，不可单凭它们判定吞字。
- `lingxin status` 另查询播放代际、下行字节、解码PCM字节、已启动/抑制/失败/结束标志。全部为固定标量，无PCM或文本落盘、无逐帧打印；peak扫描在临界区外，临界区内仅计数和原有入队，查询复制144字节。
- 新增测试区分门控音频、接收静音与有效幅度，验证 -32768 幅值及保留上一代计数。完整68项回归、编译通过；只读复核无阻塞项。
- 已烧入诊断版 CP，2,611,128字节，MD5 `5ab7968f8a4cb198b77160c794e769f4`，回读一致。构建/烧录日志 `tmp/build-dialog-scalar-diagnostics-20260920.log`、`tmp/flash-dialog-scalar-diagnostics-20260920.log`。版本仍2.6.8，未改归档或提交。
- “十五减六等于几”单轮用户确认回答九。`tmp/dialog-scalar-live-20260920-2.log` 首次任务 epoch=2 / seq=1，capture接收5280ms，协议发送132帧=5280ms，peak=6112，13块下行/42715字节、85248字节解码PCM，播放标志started=1/suppressed=0/failed=0。仅证明这次采集、提交与播放链路有进展，不能证明之前概率故障消失。
- 诊断行触及shell单行128字节限制，已将capture计数拆成两行，编译通过（纯输出格式变化）；固件2,611,208字节，MD5 `f255b128bc2a2667fe1676833d4d58bf`。

### 六轮复杂连续对话（用户要求补充）

同一固件不中途改参数；首轮唤醒，后续正常答完直接说。无回复30秒或主动退出时记录轮次，再唤醒进入下一题。记录后台异常ASR、是否有回复、答的是当前题还是旧题、播放卡顿及“休息”发生位置。

1. 十五减六等于几（期望九）。
2. 为什么白天也能看到月亮，用两句话解释。
3. 十二个苹果，给三人每人两个，再买五个，剩几个（期望十一）。
4. 三个适合六岁孩子的雨天室内游戏，不用屏幕、不买道具，含玩法和注意事项。
5. 比较企鹅和鸵鸟的栖息地、移动方式、觅食方式。
6. 较长输入：六岁孩子公园半日游，九点出发十二点回家，喝水/休息/防晒，不太累，下雨改室内，输出两套时间方案和携带物品。

2026-09-20 15:45～15:46 实测未通过：前三题后台均有 ASR 和对应回答；用户说完第四题后听到“我要休息啦”，后台没有第四题 ASR。第五、六题未完成，不能记为六轮通过。

证据：`tmp/dialog-six-round-20260920-2.log`。同一次唤醒 gate_gen=1，四轮 epoch=2/3/4/5，start_seq=1/2/3/4。第四轮 capture generation=4，采集10240ms、协议发送256帧/327680字节，两者一致；gate_drop=0、最大采集积压160ms、peak=7673。幅度达到512的帧604/640，不等同于真实人声VAD，发送接口接收也不等同云端收到可识别人声。该轮收到10块/30619字节下行，解码61056字节PCM，符合退出播报长度。

第四轮约15:46:24开始录音，15:46:34结束；没有capture溢出、发送失败、播放watchdog强制PlayEnd记录。第三轮有一次pong超时警告但未断连。现有证据不支持把此次归因为本地门控、已确认的播放watchdog问题或网络断线；需区分长输入断句超时、音频内容异常与实际网络交付。

用户进一步确认：第四句刚说完就退出，整句约10秒或更长。下一步保持固件不变，将该长题放到重新唤醒的第一轮做对照，再验证短句连续超过四轮；测试尚未进行，因ADB持续offline等待用户重新插接。注意底层WebSocket还有150项发送队列，当前160ms最大积压仅指采集缓冲，不能用它证明网络队列没有积压。

当前固件MD5 `f255b128bc2a2667fe1676833d4d58bf`已烧录并回读校验，日志 `tmp/flash-dialog-scalar-format-20260920.log`。

官方文档于2026-09-20重新在浏览器核对：[语音输入语音输出（APP）](https://eagent.edu-aliyun.com/console/device/#/help/api_device_without_sdk_app_voice_in_voice_out)，2.3.1列出的max_sentence_silence范围200～6000ms，控制句尾静音；2.3.4说明未识别有效内容或未成功断句均可能vad_exit并播报休息。公开start_task表没有列出退出超时参数，未给定确切10秒限制；不能把观测到约10秒直接写成官方硬限制。

### 长题放到首次唤醒的对照（16:05）

- 用户重新连接后设备在线，计数从epoch=1/start_seq=0开始，仍为同一版固件。采集 `tmp/dialog-long-first-20260920b-1.log` 在首次唤醒时USB断开，自动重连后的 `-2.log` 保留epoch=2/start_seq=1现场。
- 用户报告完全没有回答，也没有休息播报。实际录音仅接收4160ms，发送接口接收104帧/133120字节，下行0块。最大采集积压2880ms；大量WebSocket pending=1288反复出现，说明网络写入受阻，不能把入队计数视为已送达云端。
- 设备记录 `chat_manager_end_audio_ack_timeout timeout_ms=5000`，随后故障退出。此例直接退出原因是end_audio确认超时，不能拿它证明“长句到10秒必然vad_exit”。由于VAD事件在当前固件属于关闭的debug日志，尚不能从此日志区分4.16秒停录来自vad_end还是vad_exit；后台ASR待用户确认。
- 用户关于持续讲话不应按无语音退出的质疑成立：必须检查云端实际可用语音及退出定义，不能将长句被截断合理化，也不能通过直接忽略vad_exit或重复旧PCM规避协议状态。

用户确认这次后台也未见ASR。为避免继续猜测，追加一次性VAD边界诊断：接受有效当前task的vad_end/vad_exit时，输出事件类型、已入队PCM字节、WebSocket队列条目和当前noPoll待写字节。查询只在本连接receive回调（WS工作线程）调用，不跨线程解引用noPoll；SDK新增只读查询，未改变队列、超时或传输策略。无音频/ASR/TTS内容记录，无逐帧日志。

诊断版软件AEC构建通过，相关轮次竞态/发送pending回归10项通过。CP固件2611640字节，MD5 `56fff3191cd7adbb695c4f65fd9ec3d8`，已烧入并回读一致（`tmp/build-dialog-vad-boundary-20260920.log`、`tmp/flash-dialog-vad-boundary-20260920.log`）。版本仍2.6.8，未覆盖归档。`tmp/dialog-vad-boundary-20260920-*.log`开始采集；计划先短句确认连接，再同连接长句，等待结果，不记为已修复。

### VAD边界诊断实测（16:19～16:20，未通过）

用户确认实际首句是“一加一等于几”，平台ASR却为英文“Thank you.”；长句完整说到“请分别说明玩法和注意事项”，平台ASR却只到“不买道具”。以下为同一份 `tmp/dialog-vad-boundary-20260920-2.log`：

| 轮次 | 观测到的云端事件 | 已入队PCM | 事件到达时发送积压 | 用户/后台结果 |
| --- | --- | --- | --- | --- |
| epoch2 / seq1 | vad_end | 151040字节 / 4.72秒 | 61条队列 + 1288待写字节 | 算术被识别成英文；积压约2.44秒音频，不可把入队当作已送达 |
| epoch3 / seq2 | vad_end | 284160字节 / 8.88秒 | queue=0 / pending=0 | 长句缺少用户确实说出的尾部；不能解释成10秒vad_exit |
| epoch4 / seq3 | vad_exit | 327680字节 / 10.24秒 | queue=0 / pending=0 | 长句回答结束后的自动监听退出，不能混同前一轮断句 |
| 再唤醒 epoch5 / seq4 | vad_end | 138240字节 / 4.32秒 | 13条队列 + 1288待写字节 | 用户只说“一加一等于几”，平台ASR却拼入上一条完整长句 |

最后一轮request_id=`R37e0c210b5c54337a5fa14ba6ebe2fa5`；上一长句request_id=`R05dc203ac4eb489fa2f50c4d0884234f`。用户明确这些来自灵芯平台标为ASR的记录，不是自研LLM接口拼出的文本。代码的语音start_task路径每次user_input=""，未发现本地把上一段ASR作为文本输入重新提交。

现有证据确认发送积压、提前断句、跨唤醒ASR拼接，但仍无法只靠字节数判断PCM内容是否重复，也不能把所有问题归因于600ms或云端固定10秒。已要求暂停语音测试保留现场；由于用户此前撤销录音功能，正在单独询问是否允许一次最长20秒、仅固定测试句、内存缓存后导出本地tmp的临时上行PCM采样。未经答复不采样、不恢复记录功能。

### 经用户授权的一次性上行 PCM 取证

用户明确同意本次最长20秒、仅固定测试句的临时采样。新增 apps/arcs-mini/uplink_sample.c，由 CMake 选项 ARCS_TEMP_UPLINK_SAMPLE 控制，默认OFF。诊断编译开启后仍需手动 arm，同次开机只允许一次；仅复制 WebSocket 接口成功接收的 PCM，附epoch和时间，不等同网络实际送达。总PCM不超过640000字节，首帧起20秒后拒绝再采集；开启后60秒未有首帧也拒绝采集。静态PSRAM，无音频文件写入设备闪存。停止后由USB导出，电脑按偏移、长度及FNV校验后保存tmp中的PCM/WAV及轮次元数据，再清零设备缓存。不恢复量产工具录音功能。

测试：新增边界测试先失败后通过，连同轮次竞态及WS策略共11项通过，诊断编译通过。已烧入CP并回读MD5一致：a8784cca5e2c748058272d5d18172404，2613064字节，版本2.6.8。日志tmp/build-uplink-sample-20260920.log、tmp/flash-uplink-sample-20260920.log。尚不是串轮修复。临时编译选项在build-aec-software缓存为ON，取证后必须显式OFF再构建正常镜像，不得将诊断镜像放入history-bin。

16:42:36开始tmp/uplink_sample_session.py，exec session22085，tmp/uplink-once-20260920-164236.log。已请用户只说一遍完整长题，等待ASR和回复结果。结束后需要检查导出文件，不能预先声称取得有效PCM或确认根因。

本次用户报告后台ASR完整到“请分配说明玩法和注意事项”，回复为三个游戏；未复现截尾或串轮，仅有局部识别错误。USB在16:43:25左右断开，采集日志此前一直为gate_gen=0；Windows仍显示VoiceAssistant正常但ADB持续offline。尚未读到RAM，不能将这次用户报告当作PCM已成功导出。已请用户保持电池供电只拔插USB，不重启、不再唤醒。

### 产品规则调整：8秒上限与上传结束提示音（首版解释有误，已由下节替代）

用户新要求并确认：提示音在本次录音上传结束后播放；每轮最长录音8秒，到上限等待服务端回答，不因本地录音时长触发休息。临时采样暂停；用户确认前次USB拔插发生重启，内存PCM导出为0字节，不能据此定位ASR串轮根因。

实现：clean capture每代最多接收128000个16kHz单声道样本，跨界帧裁到上限，随后冻结。提示音门控不计入时长，新录音代际重新计数。协议watchdog调用录音管理器，在record_close_mutex保护下领取当前代际的到期停止请求，正常排空再end_audio，复用成功停止回调，不触发本地vad_exit。冷连接task_started只标记就绪；待排空由watchdog恢复，避免在同时负责发送的WebSocket接收线程中等待排空死锁。

收到有效当前任务的首个audio_ended确认后，提交短提示音给现有voice事件线程，按protocol epoch和offline owner取消过期请求。提示音为80ms 1kHz带淡入淡出的PCM；播放器首次写入需超过8KiB才PREPARED，因此附静音尾部形成9216字节（总288ms），无需音效资源文件/额外解码器。云端TTS首次启动等待提示音完成，等待有1秒上限；唤醒/停止清理提示音请求。未改云端600ms句尾静音参数。

范围限制：超过8秒的后续内容不再录入。弱网下实际上传确认及回答仍可能晚于8秒；未证明修复此前ASR跨轮拼接，不承诺空输入或网络故障不再触发云端退出提示。

验证：边界裁剪、代际、停止排空、冷连接ACK不阻塞、提示音ACK幂等/打断、首写缓冲及提示音结束回调，完整71项测试通过（37.099秒）。独立审查发现并修复冷ACK排空死锁及过小音效首写会等10秒PREPARED的问题。软件AEC编译通过，ARCS_TEMP_UPLINK_SAMPLE明确OFF，nm确认无uplink_sample符号。固件2613144字节，MD5 cc3340730b530e08cf73805aa7c9e49e，仍2.6.8。tmp/build-dialog-limit-cue-final-20260920.log、tmp/test-dialog-limit-cue-final-20260920.log。烧录进行中，尚待设备验证。未提交、未覆盖history-bin。

### 用户纠正：人声起点后8秒、vad_end立即提示、休息循环（2026-09-20）

首版实际已烧录，但用户报告“提示音 / 我要休息了”循环。`tmp/dialog-limit-cue-live-20260920-1.log`显示每代静默也在8000ms截止；晚到的vad_exit在DownloadInit等状态被忽略，因此未设置context的退出标记，播完休息又自动监听。已先用`lingxin stop`停止循环。

用户明确规则：音频始终流式上传；本地真实人声VAD首次生效后才计算连续8秒（含句中停顿），监听前的静默不计入。服务端vad_end是提示音时机，不等audio_ended ACK。实现更正：

- 引入未改动的BSD WebRTC VAD核心（third_party/libfvad，来源/归档校验及许可随目录保存），16kHz、10ms、mode2；只有AP输出任务维护静态VAD实例，在临界区外处理16ms输入帧，generation切换重置。第一次阳性帧起累计128000样本，达到后精确裁剪冻结，后续不再执行VAD。没有VAD阳性也照常上传，统计accepted_samples不再控制限时。
- 同代clean recorder打开不能解除已经达到上限的冻结。停止仍由watchdog协调，task_started接收线程不排空。新增speech_ms标量便于比较监听时间和人声起点预算，不录音、不记ASR/TTS。
- 云端有效vad_end关闭upload后立即异步排提示音；本地截止在尾帧交给发送队列、end_audio提交后提示，均不等ACK。protocol按epoch原子领取一次性提示机会；vad_exit设置抑制，并在voice player保留取消epoch，入口和实际播放均拒绝晚排队请求。
- 晚到vad_exit在UploadTransfer、DownloadInit/Play/End、TaskComplete都更新退出上下文，禁止播完再自动开启监听；已发end_audio的晚VAD事件不重复关闭录音。

验证：完整74项回归通过（47.875s），另补云端提示先于停止回调且退出仅取消的运行测试，提示音4项通过；真实VAD模拟验证30秒零输入不截止、首次阳性后含静默到精确128000样本截止、新代清除旧状态。独立审查发现的取消后重排与跨轮bool去重竞争均已修正。编译成功，软件AEC+单MIC，临时采样OFF。

已烧入CP并回读MD5一致：`3fd51b9a8d5a31c5ee21f97ecd34f04c`，2618632字节，版本仍2.6.8。构建`tmp/build-dialog-speech-limit-final2-20260920.log`、回归`tmp/test-dialog-speech-limit-final-20260920.log`、烧录`tmp/flash-dialog-speech-limit-20260920.log`。未提交、未覆盖history-bin。真实语音、提示音延迟及不循环仍待用户联调，不能称ASR串轮根因已解决。

### 长句退出、只唤醒却回答上一句：任务隔离和8秒收尾复核

用户四步测试前几项正常，长句未说完即休息，随后只唤醒（没有重说长句）却回答了长句。`tmp/dialog-speech-limit-live2-20260920-1.log`：epoch6已接收8110ms、其中speech_ms=8000，17:51:10.999本地截止并提前end_audio；约1.47秒后vad_exit，发送队列当时为空。epoch7只唤醒后收到新的103块/332443字节下行，故并非简单重播旧本地MP3缓冲；尚无PCM内容证据，不能断言云端ASR是唯一根因。

官方流程为PCM→vad_end/vad_exit→end_audio。旧8秒路径只有10ms零补齐便end_audio，没有足够静音让云端断句。现在8秒只冻结麦克风，保留合法待发送PCM，追加按40ms帧速发送的纯零尾部（当前600ms静音配置+2帧=680ms），收到实际VAD才stop0/end_audio。本地有效VAD达到8秒即排一次提示，冷连接尚未发出PCM也允许提示；cue gate不丢弃冻结前的合法帧，生产端仍禁止录入提示音。5秒收尾超时从最后尾帧进入SDK队列开始（不表示网络已发完），采用单调tick、校验capture generation、按协议epoch恢复。尾部时长是否足以让真实云端断句仍待联调。

退出后下一次显式唤醒在Idle且新运行上下文创建前关闭旧连接，确认释放成功，再复核唤醒owner；失败不复用旧连接。连续对话仍使用各自新任务。

用户追加要求规范task_id、排查无vad_end/vad_exit声音，并降低speaker至60%。审查明确发现并修复：
- 缺/空/非法类型task_id原先可穿过过滤；旧handler的正确旧ID也可修改全局状态。现要求当前且未closing的handler、非空精确匹配task_id。二进制音频仍仅允许当前任务已声明的response窗口。
- 连续轮旧fallback generateUUID逐次以秒为随机种子可能重号。改为与主动唤醒共用SN^序号^1生成器，KV先预留32号、RAM逐一消费，重启跳过未用号，溢出拒绝。分配重入失败退出，避免并发重号。
- task_started仅在等ACK且未started时接受，成功码允许规范字符串或精确数字20000001；重复ACK不能重开上行。request_id不作身份拒收条件，官方示例不足以证明同task所有子事件恒定。
- audio_ended必须在end_audio之后且只接收一次；音频task_stage_end提前到达时保留pending到audio_ended，不能在发送end_audio时清除，否则任务不收敛。
- 终止后的同任务迟到事件不再复活状态。以上属于已复现的代码漏洞，尚不能声称就是用户新报告两次无声的唯一原因。
- v2_1产品PCM输出回调统一线性乘3/5，分256sample写DAC，不修改源PCM。软回采取得同样缩小后的参考，硬回采自然取实际输出。原模拟6dB/数字-12dB和用户音量档保持不变，物理PCM幅度为原60%。驱动返回前复制数据，栈缓冲可安全复用。首个开机音仍需实机检查。

新增任务ID/ACK/Idle重连、冻结尾部/取消/超时、60%幅度运行测试；修复前相关边界测试失败，修复后已通过。最终构建和完整回归记录在tmp/build-dialog-task-tail-final-20260920.log、tmp/test-dialog-task-tail-final-20260920.log。临时采样OFF、单MIC软件AEC、云端句尾静音600ms，版本仍2.6.8。烧录和真实语音结果另续，不覆盖history-bin、不提交。

### 首次烧录后的静默误触发（18:28）

任务隔离/尾部版已烧入并回读一致：328b4f9880fe9534d280c14bca409b94，2620048字节，日志tmp/flash-dialog-task-tail-20260920.log；完整81项回归通过。启动后采集tmp/dialog-task-tail-boot-20260920-1.log：epoch2，accepted_ms=8000、speech_ms=8000、tx=277760（8.68秒），尾部后5秒未收到VAD，18:28:14超时退出。用户确认只唤醒、没有说话，第10秒左右听到滴声。该声来自本地limit，不能描述为服务器vad_end；局部修复尚未通过实机验证。

进一步确认原检测器单个10ms阳性即永久开始计时，短于100ms声音后即使一直零输入也到8秒截止，已用实际libfvad复现失败测试。改为30帧滑动窗口至少20帧原始阳性（CalcVad16khz==1），不把>=3的hangover算证据；回溯到窗口最早阳性帧累计8秒，候选淘汰不重置core自适应。generation切换才整体重置。不增加收音/上传延迟。新增vad_positive/vad_checked/window_peak标量，没有PCM/ASR/TTS记录。真实VAD的瞬态+静音和持续语音测试、模拟19阳性+hangover/跨窗口20阳性/回溯精确8秒测试通过；仍需静默对照证明实际背景不会持续误判。

一次shell文本算术探测有10块云端下行，但当时旧gate/owner多次变化，播放器suppressed，不能算正常TTS端到端通过。已执行lingxin stop停止会话。后续以受控真实唤醒对照为准。

### 8 秒截止后的明确结束握手与停止回调归属

用户明确拒绝再次采样：只查状态日志，不采集或导出 PCM，不恢复 ASR/TTS 文本记录。构建 ARCS_TEMP_UPLINK_SAMPLE=OFF。

当前静默误触发仍未定位声音来源，不能认定所有 VAD 阳性都是人声。已确认“滴”可能来自 local_limit 或 cloud_vad_end，不能当作云端成功识别的证据。增加 input_boundary_cue source/epoch/task_id/tx_bytes、task_ready、upload_end_queued、upload_ack 标量日志以区别两个触发源。

上版的实机无回复路径确有协议收尾缺口：本地 8 秒冻结后送 680ms 零尾部，但不主动 end_audio，5 秒没等到 VAD 即退出。本次改为尾部交付后关闭 clean recorder、排空 SDK 发送队列、提交 end_audio，随后等待 audio_ended 和 TTS。发送队列入队不等于服务器接收，必须以 upload_ack 等实机记录确认。移除手动 end_audio 的兜底提示，滴声仅由实际云端 vad_end 或本地有效 VAD 的 8 秒截止触发。

复核发现并修复停止竞争：正常输入完成按 epoch+callback 领取一次；终止只对正在等待的请求去重，完成后同 epoch 可再次终止。每次停止另有递增 ticket，close/sender 完成只分发所属 epoch 且不晚于该 ticket 的回调快照，避免跨轮或同 epoch 重开录音后迟到的旧完成误消费新请求。立即取消 flag=1 不能被迟到的 drain 请求改回 flag=2。终止先标记 normal stop 已取消。

测试覆盖本地/云端先后到达、正常回调后再来 VAD、结束期间终止、等待锁时跨 epoch、回调内创建新轮、同 epoch 再次终止、旧完成晚于新终止登记、取消不可降为排空。最终构建/回归/烧录结果续记；尚未证明静默和长句实机表现已正常。

本轮最终软件构建成功，完整 84 项回归通过（46.671s，tmp/test-dialog-explicit-end-20260920.log）。镜像 build-aec-software/arcs-mini.bin，2621600字节，MD5 1f7a3020c04c9046a6461949b8b6a3e7。尚待烧录和受控静默/长句联调。

已烧入设备 FFBBCCDDEE001122（recovery BOOT-63180b1a3e1fd89d），CP /RAW/NAND/600000/2800a0 回读 MD5 与 1f7a3020c04c9046a6461949b8b6a3e7 一致，success=1/fail=0。记录 tmp/flash-dialog-explicit-end-20260920.log。设备重启在线，已启动仅状态采集 tmp/dialog-explicit-end-live-20260920-1.log，并请求一次静默25秒对照。静默与长句真实结果尚待用户反馈；未修改history-bin、未提交。

### 19:52 联合测试窗口

用户报告静默唤醒约12秒滴后无其他声音。此前5分钟采集已于19:44结束，未覆盖该次事件；19:49恢复时已发生多轮，用户确认期间继续唤醒/讲话，因此不能把新捕获的正常TTS归到原静默轮。历史cap1 accepted_ms=10140、speech_ms=8000与本地限时相符，但缺事件源记录，不作确定归因。

19:49新日志捕获了epoch7本地8秒截止、end_audio和audio_ended ACK、随后TTS下行；另有多个cloud_vad_end正常握手。19:50:21最后一轮出现websocket pong 3000ms超时后退出，不能说所有无回复均为本地VAD。记录 tmp/dialog-quiet-followup-20260920-1.log。

用户要求一次性配合静默、长句、多轮直到异常。已从19:52启动30分钟只读状态采集 tmp/dialog-joint-20260920-1952-1.log，初始Idle、epoch10/start_seq9。明确步骤：静默25秒无滴/最多一次休息；正常才长句听滴停说等30秒；正常才至少六题连续对话。任一异常停止、不补问不再次唤醒，保留现场。未采样。

联合测试实时阶段（待用户反馈对齐，不能按音频内容断言）：19:53:37采到启动后epoch1，说明期间发生重启，已询问是否手动。19:54~19:59出现task序号1478~1495共18轮，均见各自end_audio/ACK与下行；其中1478、1479、1494、1495先local_limit，约结束上传后10秒vad_exit，随后11块35803B下行（内容未记录，不能仅按长度称再见）。中间1480~1493共14轮见vad_end、ACK、TTS下行，1485先local_limit后成功vad_end，说明本地截止并非必然使云端失败。是否实际答对/卡顿、哪个是静默/长句仍待用户确认。

关键1479：19:54:35 local_limit滴；约19:54:35.877 end_audio；19:54:36 ACK；19:54:45 vad_exit，ws_queue=0、pending=0。1494：19:58:19 local_limit；19:58:20收尾；19:58:29 vad_exit。不能再把这两轮简单归因为没有发end_audio。摘要仅包含task_id/epoch/事件/字节计数，tmp/dialog-joint-20260920-1952-summary.json，无PCM/ASR/TTS文本。

### 重新核对官方原文：纠正提前 end_audio 的收尾方式

用户确认静默会滴、无回答后播报“我退下了，记得唤醒我”，长句超过8秒无有效回复。刚从官方帮助页面实际使用的 menu.json（prod/0.0.101）与OSS markdown读取原文，保存在 tmp/lingxin-official-voice-cloud-vad.md；链接 https://edu-optimus-public.oss-cn-hangzhou.aliyuncs.com/assets/smart-chip-docs/prod/0.0.101/docs/api_device_without_sdk_app_voice_in_voice_out.md 。文档同时含v1和v2，须严格区分：v2章节535起要求云端vad_end/vad_exit在先，客户端end_audio在后；图中还注明N秒（目前配置为15）内需ASR有效内容并断句，不能解释为任意时长无退出条件，亦不能将该示例15秒说成设备实测配置。

自然对照：失败1478/1479/1494/1495为local_limit→固定680ms零尾→end_audio→ACK→vad_exit；成功截止1485为local_limit→vad_end→end_audio→ACK→TTS。上版为避免没end_audio而主动提前结束是错误修正方向；ACK只确认结束指令，不证明ASR完成。根因证据支持纠正协议时序，仍不证明所有无回答和静默误判来自同一原因。

本轮：8秒仍冻结真实输入并保留已采集队列，之后持续按40ms节拍发送全零帧直到实际VAD；只实际vad_end发滴，不再让本地计时器伪装云端确认。冻结领取时起20秒无VAD则失败回收；VAD与timeout通过无跨轮重置的原子epoch槽仲裁终结权，timeout不伪造end_audio、不在持锁时回收。保留原任务/停止ticket隔离。临时采样OFF、不记录ASR/TTS、未改VAD阈值/麦克风路径；静默本地误判本身仍未修复，取消误滴不等于人声检测已正确。

红测真实生产sender只发17帧零而无法维持60帧，以及poll误发本地cue；修后15项针对测试通过，包含持续零流、无尾帧入队也超时、stale generation拒绝、云端VAD/timeout竞态。全回归、编译和烧录另续。

本轮收尾修正又补failure/start短锁：on_voice_chat_init_fail_for_epoch在handler生命周期锁内校验epoch、预留pending、清理本轮标量；voice_chat_start_new推进epoch前在同锁重新检查pending。避免旧timeout在新轮建立后清掉新状态。新增红测先复现、修后通过；独立复核未发现限定路径锁重入。最终86项回归47.124s通过，构建成功，软回采单MIC/采样OFF，版本2.6.8。新CP 2621520字节，MD5 20b4614d68a85ecf69d8294cca3cef7d；烧录日志 tmp/flash-dialog-cloud-boundary-20260920.log。等待回读和长句实测，不声明静默人声检测已修复。

20:24 CP烧入成功，/RAW/NAND/600000/280050回读MD5 20b4614d68a85ecf69d8294cca3cef7d一致，success1/fail0。启动在线Idle，20:24开始30分钟只状态采集 tmp/dialog-cloud-boundary-live-20260920-2024-*.log；已请求一次立即说超过8秒固定长句、30秒等待、不再唤醒的对照。尚待用户真实反馈。未覆盖history-bin、未提交。

长句对照用户回复“可以了”。核对同一epoch2/task ^1542^1：20:25:30记录record_limit_8000ms_freeze_then_silent_tail，cap1 speech_ms=8000；20:25:31收到真实cloud_vad_end并触发提示，随后upload_end_queued、upload_ack；20:25:35状态下行19块、PCM125568字节、playing=1/started=1/failed=0，之后累计71块。证明确实经过8秒截止路径后正常完成云端断句、结束握手和播放，并非绕过上限的短句。证据位于tmp/dialog-cloud-boundary-live-20260920-2024-2.log。随后自动连续监听epoch3仍命中本地8秒计时，最终cloud_vad_exit；没有本地limit提示音。该记录不证明静默人声误判已解决，也不代表所有网络/播放问题均已修复。

### 20:30 多轮后无回复：发送缓冲超时退出

用户随后报告多轮后无回复。持续状态日志覆盖完整现场：epoch15/task ^1555^1正常vad_end、end_audio、ACK、29块TTS并播放；20:30:07下一轮epoch16/task ^1556^1已task_ready，20:30:08开始pending=1288发送受阻，20:30:10出现一次pong超时，20:30:11 pending持续3013ms后send path failed，回调异步退出到Idle。该轮cap15 accepted_ms=4480/speech_ms=2990，tx_frames112/tx_bytes143360（发送计数不等于云端已接收），rx_chunks0，无8秒截止或vad_end事件。后续sm_state0/sending0稳定，因此继续直接说话不会上传；不能把旧play_gen29的29块TTS归给本轮。

20:32切换单一ADB只读采集，wifi status显示ready1/started1/connected1、RSSI -53dBm；这是故障后的瞬时状态，不证明故障时网络正常，也无证据归因为弱信号。源码lisa_websocket_pending_write_proc将pending超时复用pong_max_time_ms，当前配置3000ms；触发断开的是pending路径，非心跳累计5次。state_machine_receive_error对连接失败直接Exit，未自动恢复连续监听。请求用户只重新唤醒问“三加五等于几”验证新连接恢复，等待反馈。新日志tmp/dialog-network-failure-20260920-2033-1.log（实际20:32开始，文件名时间仅标签）。没有重启/刷机/改固件，没有采集音频。底层发送受阻原因仍未确定，不凭此次日志直接延长超时或重放旧音频。

### 本地上限改为12秒并烧录

用户确认重新唤醒可恢复，随后要求8秒上限提升为12秒。本地预算改为192000个16kHz采样，仍从合格人声起点回溯计时，开始后的停顿占预算。测试先用旧实现复现12秒断言失败，修改后18项针对回归通过，包含静默10秒后完整12秒预算、VAD去抖、跨轮重置、静音尾流和云端提示。600ms云端句尾参数和20秒收尾等待保持不变；本地规则不能保证云端在先静默10秒后仍接受完整12秒，静默误判风险也仍在。

用户又报告讲话中“我退下了”。20:42旧采集结束、20:49恢复，缺失该次事件边界，不能确诊；重新读取epoch48、cap47 speech_ms8000，确认旧8秒版确实到上限。后续epoch49见正常回复下行，但没有用户确认内容，不将其作为原异常已解决。用户要求先烧12秒测试，故保留现场日志后停止旧采集。

软件AEC单MIC、临时采样OFF，版本2.6.8；build-aec-software/arcs-mini.bin 2621520字节，MD5 52a77c311da9e1cd77750a07e9934acd。构建日志tmp/build-limit-12s-20260920.log；烧录tmp/flash-limit-12s-20260920.log，CP /RAW/NAND/600000/280050回读一致，success1/fail0。启动后开启30分钟只状态采集tmp/dialog-limit-12s-live-20260920-*.log。等待真实12秒与延迟开口对照；未覆盖history-bin、未提交此12秒改动。

### 12秒版连续对话后静默无退出播报

用户报告连续对话后未出声，也没有vad_exit播报。此次采集完整覆盖：20:56:26 epoch10/task ^1614^1正常vad_end及ACK，17块TTS播放完；20:56:32进入epoch11/task ^1615^1，task_ready成功。cap10在人声检测145帧中55帧阳性、window20后开始计时，20:56:45到12秒截止（accepted_ms13150/speech_ms12000）；符合用户静默反馈时的本地误触发，无法仅凭标量区分声学回声和背景噪声。

该轮无vad_end/vad_exit及TTS下行，之后仍以约32KB/s提交静音流。20:56:54发送pending1288且一次pong超时，20:56:57 pending3003ms未完成，send path failed后退出到Idle。tx625帧800000字节为提交计数，不等于全部到达云端；rx_chunks0，旧play_gen的17块不得归给此轮。未见12秒后20秒收尾超时触发，断线先发生。直接无声原因是未收到云端退出事件/音频、连接错误路径本地也没有提示，而非本轮退出TTS已到但播放器丢掉。不能确定云端未返回事件的底层原因，也不能将发送阻塞直接等同于Wi-Fi断开。本地静默误判与连接失败后无提示仍待修复；本次只保存状态，没有采样、改参数或重烧。


### 2.6.9 编译归档（暂停对话修复）

用户确认环境安静且设备无动作，随后明确要求先不修改对话流程，改为2.6.9软/硬AEC镜像及LPK。撤回尚未烧入的DC/幅度临时诊断，未实现自动恢复；静默误判与断线无提示仍待后续定位。保留已烧录的12秒上限，将正常轮次诊断从WARN降为DEBUG，保留真实失败告警。25项针对回归通过，两版编译成功，history-bin/v2.6.9按res/arcs-mini七分区资源打包并核对BIN/OTA/LPK内容、版本、地址和校验值。未烧录、未提交。
