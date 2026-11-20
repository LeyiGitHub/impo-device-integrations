# AEC 软回采与硬回采方案

## 1. 结论与当前默认值

AEC 参考信号在 `arcs_mini_v2_1` 板型采用**编译期二选一**，不在运行过程中动态切换。其他旧板型不启用这个 choice，继续保持原来的兼容路径。`arcs_mini_v2_1`
当前只接 mic1、mic2 未接，默认使用单麦软回采，最终数据布局为：

```text
ADC 左声道（MIC0） -> 人声麦克风 -> ACOMP mic1
播放器输出 PCM 副本 -> ACOMP ref1
ADC 右声道（MIC1） -> 未连接，不参与算法
AP AEC 单声道输出 -> 灵芯收音缓存 -> 云端 ASR
```

灵芯云端 VAD 半双工路径使用 AP 的 AEC 输出，取消原来的 audio0 原始左声道上传。
AP 输出保持原始增益，不再额外乘二，避免削顶。其他旧上传模式保留原有通路。

## 2. 两种方式的区别

| 项目 | 软回采 | 硬回采 |
| --- | --- | --- |
| AEC 参考来源 | 播放器已经输出的 PCM 副本 | 喇叭信号经板上模拟回路后进入 ADC 右声道 |
| ACOMP 输入 | MIC0 + playback soft-ref | MIC0 + ADC right hard-ref |
| ADC 右声道 | 可接第二个真实麦克风 | 必须接模拟回采，不能再当第二麦克风 |
| TDOA | 有两个真实麦克风时可打开 | 必须关闭 |
| 硬件要求 | R12/R13 不贴，R35/R36 按双麦方案贴装 | R12/R13 按硬回采方案贴装，右声道接喇叭反馈 |
| 优点 | 不依赖模拟回采幅度，双麦/TDOA 可保留 | 包含功放、喇叭和声学腔体影响，参考更接近真实回声 |
| 主要风险 | 播放 PCM 与实际声学回声的延迟、失真不完全一致 | 回采增益过大可能削顶，过小则 AEC 效果差 |

特别注意：`CONFIG_LISA_AUDIO_PLAY_ECHO_ENABLE` 表示驱动的 **DAC Echo DMA**，
不是模拟硬回采。它会占用 DMA 并与当前双声道 ADC 录音冲突；硬回采模式必须保持
为 `n`，并使用 `CONFIG_LISA_AUDIO_PLAY_ECHO_NONE=y`。

## 3. 宏配置

配置位置：`boards/arcs_mini_v2_1/overlay.conf`。

### 3.1 硬回采（备选，需实际连接模拟反馈）

```conf
CONFIG_AUDIO_AEC_REFERENCE_HARDWARE=y
CONFIG_LISA_AUDIO_PLAY_ECHO_NONE=y
CONFIG_LISA_AUDIO_PLAY_ECHO_ENABLE=n
CONFIG_LISA_AUDIO_PLAY_SOFT_ECHO=n
CONFIG_AUDIO_TDOA_ENABLE=n
```

`CONFIG_AUDIO_DEFAULT_REF_GAIN_A_DB` 和
`CONFIG_AUDIO_DEFAULT_REF_GAIN_D_DB` 控制 ADC 右声道回采增益。当前初值分别为
30 dB 和 0 dB，必须结合实机录音检查是否削顶后再校准。

### 3.2 软回采（当前启用，单麦）

```conf
CONFIG_ACOMP_WAKEUP_ALGORITHM_TYPE_SINGLE_MIC=y
CONFIG_ACOMP_WAKEUP_ALGORITHM_TYPE_DUAL_MIC=n
CONFIG_AUDIO_AEC_REFERENCE_SOFTWARE=y
CONFIG_LISA_AUDIO_PLAY_ECHO_NONE=n
CONFIG_LISA_AUDIO_PLAY_ECHO_ENABLE=n
CONFIG_LISA_AUDIO_PLAY_SOFT_ECHO=y
CONFIG_AUDIO_TDOA_ENABLE=n
```

只有 ADC 右声道确实焊接第二个真实麦克风时才能打开 TDOA；当前实机只焊接一个
麦克风，因此保持 `CONFIG_AUDIO_TDOA_ENABLE=n`。

Kconfig 的 `AUDIO_AEC_REFERENCE_MODE` 是互斥 choice，硬、软两个模式不能同时为
`y`。`app_wakeup.c` 还设置了编译期保护，硬回采误开 soft echo、DAC echo DMA、
TDOA 或双麦 ACOMP，软回采未开 soft echo，都会直接编译失败。

## 4. 编译与确认

切换宏后应清理旧配置再编译，固定使用项目 `build` 目录和 V2.1 板型：

```powershell
.\build.ps1 -C -S .\apps\arcs-mini -B build -DBOARD=arcs_mini_v2_1
```

编译完成后检查最终生效配置，不要只看 overlay：

```powershell
rg "CONFIG_AUDIO_AEC_REFERENCE|CONFIG_LISA_AUDIO_PLAY_(ECHO_NONE|ECHO_ENABLE|SOFT_ECHO)|CONFIG_AUDIO_TDOA_ENABLE" build/.config
```

硬回采应看到 `CONFIG_AUDIO_AEC_REFERENCE_HARDWARE=y`、
`CONFIG_LISA_AUDIO_PLAY_ECHO_NONE=y`、`CONFIG_AUDIO_TDOA_ENABLE` 未启用；软回采则
应看到 `CONFIG_AUDIO_AEC_REFERENCE_SOFTWARE=y` 和
`CONFIG_LISA_AUDIO_PLAY_SOFT_ECHO=y`。

固定烧录产物为：`build/arcs-mini.bin`。烧录仍由使用者手动执行。

### 唤醒后首句收音修复

提示音播放期间关闭收音门控；DAC 排空后立即释放，不再固定丢弃后续 200 ms。
本地离线指令识别仍保留 200 ms 防串音保护。AEC 处理后的 PCM 从此时开始缓存，
即使云端任务或录音器尚未建立也能保留句首。缓存上限为 4 秒（128000 字节，PSRAM）。
发送等待云端就绪，队列满时重试原帧，不能覆盖前面的音频；新唤醒、重新录音会
更新编号，发送前丢弃旧编号音频。缓存溢出会整句作废并输出明确错误日志，避免
把缺失片段前后的音频拼成另一句话。4 秒是本地积压上限，不是云端 VAD 超时。

验证分两层：模拟器检查缓存顺序、换轮隔离、溢出及发送背压；实机仍需检查软回采
时序与回声残留。建议用“今天有什么网球新闻”分别在回应结束后立即、100/300/500 ms
说出，保留上行 PCM 和云端 ASR 对照，再验证连续唤醒、网络变慢及无输入退出后重唤醒。
目前没有该次误识别的 PCM，不能据文本确认“太折寿了”一定来自唤醒词。

### 4.1 分别编译软、硬回采版本（2.6.6 起）

使用独立的最终覆盖配置和构建目录，避免两种回采共用旧配置：

```powershell
.\build.ps1 -S .\apps\arcs-mini -B build-aec-software -DBOARD=arcs_mini_v2_1 '-DCONFIG_FILES=aec-software.conf'
.\build.ps1 -S .\apps\arcs-mini -B build-aec-hardware -DBOARD=arcs_mini_v2_1 '-DCONFIG_FILES=aec-hardware.conf'
```

两份覆盖文件位于 `apps/arcs-mini/`，板级默认配置仍为硬回采。
2.6.6 交付产物分别归档在 `history-bin/v2.6.6/soft-aec/` 和
`history-bin/v2.6.6/hard-aec/`，各包含应用 BIN、OTA 升级包、升级信息与校验记录。

两个版本均从真正进入休眠后计时，连续 20 分钟未使用则走正常关机流程。
有效唤醒刷新计时，再次休眠重新计满 20 分钟；OTA、播放或动作忙时暂缓关机。
关机请求取消时恢复唤醒能力，重新计时。完全关机后需使用电源键开机。

## 5. 串口确认与调试

启动时首先确认以下日志之一：

```text
AEC reference: hardware analog feedback
AEC reference: software playback PCM
```

硬回采同时应出现：

```text
ACOMP input: 2-channel (MIC0, ADC-right hard-ref)
```

软回采单麦 ACOMP 应出现：

```text
ACOMP input: 2-channel (MIC0, playback soft-ref)
```

软回采若反复打印 `soft echo unavailable/short`，说明播放器 PCM 参考没有正常到达；
硬回采不会读取 `event->echo_buffer`，应检查 ADC 右声道回采的幅值、极性和削顶情况。

建议实机验证顺序：静音底噪、近讲人声、只播放 TTS、播放 TTS 时说话打断。两种模式
使用同一组问句和相同音量，对比唤醒率、云端拾音、漏回声和打断成功率。切换硬件贴装
时必须同步切换宏；只改软件而不改 R12/R13、R35/R36 的贴装，会把第二麦克风误当
回采或把模拟回采误当第二麦克风。
