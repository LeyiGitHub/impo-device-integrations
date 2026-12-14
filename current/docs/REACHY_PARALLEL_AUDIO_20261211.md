# 瑞奇动作与音频并行、下载超时修复

2026-12-11 已部署 `reachy-bridge-22`，IMPO开发产品revision14，51条命令、16个场景。保存返回与独立GET逐字段一致，production未变。机器人 `homelink-c7e273` / 硬件 `5bfd120f0ecde5f5`，仍使用JH-AI-304 / 172.16.9.79。

## 根因

动作与音频原先共用过宽的busy判断：`NativeCapabilities._busy`把任何舞蹈/运动当作音频冲突，既会拒绝舞蹈中起播，也会在播放期间因新动作而中断音频。桥接的`IdleGuard`同时把本接口自己的音频当作独立动作阻塞。硬件不是只有一套可用资源；应保留一个电机写入器和一个音频输出所有者，分别判断占用。

截图提到的“30秒TimeoutError”不能直接当成所有命令的统一上限。读到的原生失败音频 `c99393f1ed82472ba59c136669f4c2d7`，从created到failed实际45.700秒，items_completed=0，physical_playback_verified=false，reason=TimeoutError；对应原下载器`ClientTimeout(total=45)`。历史另有约45秒的同类失败。没有保存当时的下载进度或原URL，无法据此细分那一次是连接、响应头、读停顿还是全程慢传输，也不把它精确归因于某个公网节点。此前音频接口已采用后台任务，返回queued不等于开始播放或播放完成。

## 实施

- `NativeCapabilities._busy(audio_only=True)`将无声动作/舞蹈与本接口音频分开。起播、持续播放、暂停和继续都不因无声动作占用而拒绝；同类任务、原生对话/故事、外部音频、游戏、编辑、声纹采集继续互斥。
- 原生状态增加`impo_resources`，桥接只在原生确认本接口音频可兼容运动时放行；不凭speaker_playing字段推断音频所有权。`reachy.voice status`暴露资源与播放状态。一个动作仍不能覆盖另一个动作。
- 新增`speaker.prepare_url`静默准备。start快速返回preparation_id，下载和解码校验在后台执行，ready后显式传入同一URL和preparation_id给`speaker.play_url`。后台准备本身不播放、不开收音、不运动。
- 下载使用单个总预算90秒，连接预算8秒，读空闲预算15秒；重定向共用总预算，不自动重试。失败分别标注连接或响应头、读空闲、总预算、HTTP状态、大小限制和网络错误，保留阶段/耗时/收字节数，不把原URL、签名参数、响应正文写入错误。
- 准备缓存单文件最多32MiB，最多两份，有效期30分钟。校验格式、长度、URL摘要和文件摘要；缓存不就绪、过期或损坏时拒绝，明确指定缓存时不回退公网下载。任务重启后未完成状态为unknown，不自动恢复。清理在查询、下一次准备及启动时进行。
- 播放状态增加阶段时间、输出提交时间和结束时间；已受理、下载、播放器提交、物理输出完成分别报告。暂停/继续/停止保留原playback_id，停止音频不停止舞蹈。
- 原生命令也接入派发记录，能够关联收到命令和结果写入socket的耗时；socket写入仍不等于服务端确认。不延长所有命令超时来掩盖网络问题。

准备好的资源仍依赖原URL最初可达。公网被阻断、服务器异常或资源地址过期会如实失败；缓存让演出阶段不再临时依赖下载，不保证任意公网地址都可达。并行执行也不等于节拍或同毫秒起播同步。

## 使用

可以对IMPO说：

> 让瑞奇一边跳轻柔摇摆舞，一边播放这个音频链接。先把音频准备好，再分别确认音频和舞蹈完成。

| 操作 | 命令示例 | 判断 |
| --- | --- | --- |
| 静默准备 | `speaker.prepare_url {"action":"start","url":"实际音频URL"}` | 返回preparation_id，只是受理 |
| 查询准备 | `speaker.prepare_url {"action":"status","preparation_id":"原编号"}` | ready才可从缓存播放；failed/unknown不自动重试 |
| 播放缓存 | `speaker.play_url {"url":"同一实际URL","preparation_id":"原编号"}` | 返回独立playback_id |
| 开始动作 | `reachy.dance {"action":"start","move":"routine_gentle","repeat":1}` | 不等音频completed才派发；另存dance_id |
| 查询完成 | `speaker.playback_status`带原playback_id；`reachy.dance action=status`核对本次dance_id | 分别核对终态，不以另一个完成推断整场完成 |
| 分别停止 | `speaker.stop`带原playback_id；`reachy.dance action=stop`前核对当前dance_id属于本次 | 只停止其中一个时保留另一个；整场停止需分别处理 |

原来的`speaker.say`、音频URL、列表、本地文件和短音效继续使用，IMPO音频可以与有限无声动作并行。不自动添加音乐或改变用户音量。

## 验证与边界

146项检查全部通过，无跳过，覆盖双向并行、同类占用、外部音频保护、暂停/继续/停止、原生TTS、重启不重播、实际HTTP慢读/总预算/HTTP错误、缓存过期/损坏/错URL和派发记录。

实机使用机器人原生唯一播放器/电机控制器，经loopback API派发，未启动第二个硬件控制器：

1. 准备命令33毫秒返回；刻意持续32.039秒的慢传输在30秒时仍preparing，32.219秒查询ready，1152044字节、36秒WAV。准备期间未发声。随后关闭测试URL服务器，两轮均使用准备缓存。
2. 先舞蹈后音频：舞蹈 `1e89c3c575ba499b86a2df47c28ddfd9`与播放 `61390ba4bdde4c9a90100fa78d8f55ab`实际运行状态重叠。21秒舞蹈completed；音频在舞蹈结束后仍播放，最后completed，physical_playback_verified=true，提交到结束36.133秒。原生输出诊断576000采样，max_pts_gap_ms=0。
3. 先音频后舞蹈：播放 `9fbde6cf1cf44f25b5d6f2cdac7cb94c`与舞蹈 `41c9e8c9790f4a52b6306c1234ffe053`重叠；暂停、继续、停止原音频后，同一舞蹈仍running，最后completed。音频正确为interrupted，未冒称播完。
4. 第一版验收脚本在舞蹈报告completed后的立即空闲断言退出，不能把该脚本rc=1改称通过。随后仅做只读补验，不重跑动作：连续3次姿态awake、motion_busy=false、speaker_playing=false；同一舞蹈completed、原音频interrupted。最终dispatch_only、收音关闭、IMPO registered、Wi-Fi省电仍off。

上述是本机原生完整执行及设备回读，尚未独立验证本次IMPO主聊天组合任务的工具选择和派发；也不代替人的听感、动作观感验收。原生输出完成不等于确认人已听到。

## 部署和回退

变更9个明确文件：原生`runtime.py`、`reachy_native.py`、`reachy_contract.py`、新增`reachy_media.py`；桥接`reachy_contract.py`、`reachy_gadget.py`、`reachy_extras.py`、`reachy_link.py`、`reachy_open.py`。只在设备清醒、空闲、没有播放或运动时安装；安装前逐文件散列校验，阻止覆盖并发修改，失败自动回退。

原生网关与Gadget各重启一次，配置/身份/配对散列保持，未改SDK、daemon、固件、Wi-Fi或音量，未覆盖共享`impo_devices/link.py`。保留原运动包络、动力学和终点位置验证。

机器人备份：`/home/pollen/.local/share/impo-reachy/gadget/.bridge/backups/parallel-audio-20261211T030627Z`，其plan.json逐项记录旧文件。回退应在空闲时停止两个服务，按该清单恢复旧文件并删除本次新增模块，再启动服务；数据库新增表保持向后兼容，不回滚原播放账本。

可审阅的离线构建器为`scripts/prepare_reachy_parallel.py`；本轮源码快照、补丁、清单预览/保存/独立回读、146项日志、原失败播放记录、部署结果、实机事件及最终只读补验均保存在私有`.bridge/reachy-parallel-20261210/`，日期目录沿用开始实施时的12月10日，实际部署完成为12月11日。
