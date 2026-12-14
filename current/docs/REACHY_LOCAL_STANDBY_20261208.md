# Reachy 本地语音口令：安静待命

2026-12-08，已部署bridge20，50条命令/15场景保持；开发清单revision12经独立GET逐字段比对一致，production未改。新增的是本地语音入口，不是额外的IMPO命令。

## 使用

正常语音模式下，等瑞奇说完、没有在播放时，直接说 **“安静待命”**。不用手机，也不必先再叫一次瑞奇。识别成功后，本机结束当前对话、取消本地云端等待、清除未提交语音片段，持久切换dispatch_only，保持机械awake并关闭背景跟随/呼吸/说话摆动，继续接受IMPO调度。

安静待命后，两个唤醒词“悟空悟空”“瑞奇”均不响应，也不继续关键词检测或对话音频上传；当前已处于这一状态。再次交谈时，在IMPO主聊天说“恢复瑞奇的语音唤醒”，对应speaker.policy set interactive；原两条唤醒路线保留。

此口令不是播报中语音打断或机械急停。播报时沿用原来的防扬声器自触发保护，不执行关键词检测；明确媒体任务、前台动作、游戏、编排、声纹采集占用时，口令策略会拒绝，不抢占其他任务。状态可通过reachy.voice status中的speech_policy.local_standby查看，last_result为entered/blocked/failed/already_active，不能把blocked/failed说成已待命。

这里关闭的是自由对话和上传，不等于硬件麦克风断电；原生本地声音方向/VAD仍可能采集。已经流式发送的LifeLike先前音频无法撤回，已下发的远端工具任务也不保证撤销；本次只消费识别帧、结束本地会话并丢弃迟到回复，不补播、不重新提交。

## 实现

- 继续使用已有WakeDetector和离线ONNX模型，仅在keywords.txt的原两行后增加 `ān j ìng d ài m ìng @安静待命`。encoder/decoder/joiner、tokens.txt和全局score2.0/threshold0.25/trailing_blanks2均未改变。
- Runtime.capture先将识别结果交给reachy_dispatch_mode.handle_keyword，命中后continue，避免再进入wake或将该帧当作新问题发送云端。该入口在interactive待唤醒和活动对话中均可用；dispatch_only仍提前跳过KWS。
- 复用已有说话策略切换与Runtime.sleep，统一关闭两条语音路线的本地等待/输出、清除缓冲并保持awake。存储写入失败也会先在RAM中保持安静并结束对话，但记录failed，不宣称已持久化。
- scripts/prepare_reachy_local_standby.py检查精确runtime基线、原词表和安装的拼音token，仅离线生成并编译候选；不部署。deploy/reachy-local-standby/native.patch与baseline.json用于评审与复现。

两端共用reachy_dispatch_mode.py；桥接只更新版本、使用说明和共用状态，未增加云端授权、重配身份或改动其他设备。

## 验证

1. 99项相关检查通过，包含实际候选Runtime.capture/sleep方法的两条路线退出测试、云端等待取消、语音缓冲清除、不转投新聊天、原唤醒词不被控制入口消费、动作/游戏/编排/声纹/媒体占用保护、保存失败仍停止对话，以及quiet模式不再检测关键词/上传对话。
2. 安装模型的离线样本：Tingting和Meijia的“安静待命”命中；Eddy和Reed的合成样本漏检。6条普通负例未误识别待命口令；Tingting的原两个唤醒词仍命中，Eddy的“悟空悟空”也漏检。不能将这组样本称为所有音色/真人准确率验收。
3. 曾按[官方关键词格式](https://k2-fsa.github.io/sherpa/onnx/kws/index.html)比较新词的独立score/threshold，未改善这些漏检，因此没有采用调参；保留原全局值。纯解码诊断中相应合成样本也未得到正确拼音，记录作为模型输入限制，不单凭此断言真实用户声音会失败。
4. 实机声学：测试进程临时切到interactive本地待唤醒，无新云端对话；电脑扬声器以20%音量只播放一次Tingting口令。机器人实际麦克风/关键词链路命中，last_result=entered（Unix毫秒1796730291915），切回dispatch_only并保持awake；结束state=standby、capture_started=false、speaker_playing=false、motion_busy=false。此项是电脑扬声器样本，不是用户真人口令听测。
5. 声学测试由机器人上的有界后台进程负责结束时恢复quiet；全部设置的JSON语义与测试前一致，电脑音量恢复6%、未静音，输入音量65%未改。

私有证据：`.bridge/reachy-local-standby-20261208/`，包括final-tests.log、模型样本/对照结果、acoustic-result.private.json、部署计划与产品清单回读。不将真实账户配置、配对凭据或其他私有响应作为公开附件。

## 部署与回退

已逐文件校验SHA、机器人硬件ID和空闲状态，更新6个必要文件：原生runtime/helper/keywords，桥接gadget/extras/helper。部署后确认registered、worker ready、dispatch_only/awake和原长舞目录仍存在；配置、身份、配对及其他源文件校验保持。未升级固件、SDK、daemon或模型。

备份：`/home/pollen/.local/share/impo-reachy/gadget/.bridge/backups/local-standby-20261208T114313Z`。整体回退需按其中plan停止双服务，只恢复这6个文件，再启动并复核；只回退helper而保留Runtime对新函数的调用会不一致。回退代码不自动回退开发清单revision12，二者分别评估。保持当前安静待命无需回退；要恢复正常语音仅用现有speaker.policy interactive。
