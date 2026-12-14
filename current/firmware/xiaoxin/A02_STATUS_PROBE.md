# A02 只读状态扩展候选

2026-12-11。v1 已刷入并通过启动、ACK MCP 读取及原对话回归。后续 v2 录音/PCM 回调试验未通过正常启动验收，已撤回：应用已逐字节恢复为 v1，完整回退镜像精确读回通过；用户断电重启后已确认屏幕正常、原生故事和 IMPO 查询有语音及文字，ACK 确认 A02 身份、4G 媒体及 v1 状态恢复。`package_audio_state` 禁止再次生成该 v2 的正向写包，仅保留回退和离线诊断。

当前 A02 的 `self.get_device_status` 只报告音量。候选保留原 JSON 的 `type/text/audio_speaker.volume`，额外返回 `impo_state`：FSM、网络播放器状态、是否处于 LISTENING、两次读取是否一致。它不改音量、不发 RTOS 事件、不分配内存，也不改变原生工具名称。

ABI 来自本机 A02 独立 NOR 读回：原调用为 `sprintf(dst, fmt, volume)`，目标缓冲区为 1024 字节；GetInstance 为 `0x805162e5`，返回 Agent `0x7e420440`；FSM 字段偏移 680，网络播放字段偏移 880。公开 A01 的 C 只能辅助理解，不能替代这些 A02 指令证据。构建脚本固定检查整个源应用哈希及关键调用指令；其他版本拒绝生成。

`a02_status_shim.c` 以 Thumb/软浮点 ABI 独立编译，追加到现有应用尾部，只替换状态格式化函数的一个 literal，并更新原应用 XOR 校验、长度和分区表 CRC。打包器 `impo_devices/xiaoxin_status_patch.py` 固定检查源应用及 255 字节探针代码哈希，仅写 `0x632000`、`0x521000`、`0x512000` 三个应用页及 `0x16000` 分区表；对应回退包重建原完整镜像通过。平台、NV、独立唤醒芯片及 Wi-Fi 子模组不在写入范围。

`scripts/prepare_xiaoxin_status_probe.py` 接受私有完整读回、精确 SHA256、私有新输出目录和匹配 ARM 编译器路径。产物含设备资料，必须留在私有目录，不进入 Git、公共镜像或文档附件。`scripts/emulate_xiaoxin_status_probe.py` 对产物做离线验证：执行真实 8 字节 GetInstance，拦截原 sprintf；覆盖 84 组 FSM、播放器及音量边界组合。已验证栈对齐、返回值、R4–R11/SP 保持、只读字段范围，最大输出 169 字节。

现场刷前已新增完整 8 MB 备份，SHA256 `dfcaef84c87145b628d664119c0fbe914d9f0275073e1c50f7155fcf067ebd61`。两次独立刷后读回均精确匹配预期完整镜像，SHA256 `bbaf3850a21ffa993ed776b558e79aa4f46529ecf136440d0d67600906d06df1`；随后正常启动，仍报告 A02SV01。ACK 已读到 FSM=7/net_playing=1，以及 FSM=3/net_playing=0，证明追加代码已在实机执行。私有备份、写包、回退包、日志位于 `/Users/wyg/Documents/Xiaoxin-Backups/20261211-status-probe/`，不可公开镜像。

实机执行不证明全部音频/录音空闲。`local_audio_covered=false` 表示本地提示音和原始录音器尚未覆盖，不能包装成完整 idle=true。还需完善这些状态及待机常驻，才能接入等待空闲的主动控制。准备脚本默认 receipt 的 `ready_to_flash=false` 仅表示离线生成阶段，现场结果另记于 `outputs/xiaoxin-20261210/a02-status-flash.json`。

现场发现 A02 音频工作线程会用任何文本消息（包括 MCP）刷新播放超时。原服务结束时缺少 TTS stop，叠加每秒状态轮询，会让“讲话中”无法超时恢复。exit1 网关因此在 thinking/speaking 阶段暂停所有周期/采样查询，TTS stop 后至少留 350ms，原流 EOF 时明确发送 stop；明确退出请求直接调用原 `self.chat.exit`。不得把高频只读查询当作对设备行为完全没有影响。

原 A02 的退出回执还存在裸中文 result 的 JSON 格式错误。exit2 网关对与当前退出请求 ID 匹配的这一条固定文本做协议兼容，避免成功退出后因解析错误断开。此项没有再刷写固件。

v2 试验记录：744 字节 Thumb 扩展，原启动代码 BSS 清零、13 组状态检查、9 次驱动调用 ABI 模拟通过；实机未通过，说明这些模拟不能证明精确驱动 ABI、回调环境或 RAM 所有权。没有确认具体原因，不把 RAM 或回调中的某一项写成已证实根因。已禁用原 v2 包并保留 `probe.rejected.zip`、源码及模拟证据。`20261211-idle1` 云端镜像亦未部署；后续云端优化必须保留 exit2 的退出与采样兼容，不启用 v2 适配。

本次新增备份位于 `/Users/wyg/Documents/Xiaoxin-Backups/20261211-audio-state/`。刷前全片 SHA256 `7b539c08ebd49914c5a4dc2d8b0affbd954154de01747f7dd2369d940ddc8727`。回退按当时最新快照保留所有非目标分区，完整读回 SHA256 `a9cd3dcb8edd6c6381c62f48b9f7a4bfa5c597bfdde1c6a01b2e3771bc0132ae`，应用 SHA256 恢复为 `7f073d4bb9f3daf076be43b2b4cf18e0bf674aeb9c881eaf639361067fa7f289`。主控仍为原 A02；原始 NOR 及所有阶段备份均保留。
