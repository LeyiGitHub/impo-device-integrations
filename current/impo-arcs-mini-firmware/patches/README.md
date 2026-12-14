# 官方 SDK 补丁

`tools/prepare_sdk.py` 只接受固定提交的原 SDK，或已完整应用本目录补丁的 SDK；检测到其他已跟踪文件修改时停止。使用独立 Git 临时索引核验预期内容，不修改现有索引。

- `0001-buffer-network-speech.patch`：保留官方 Impo `/tts`、WAV 解码和音频队列，在原有 PSRAM 内缓冲短句；未完成的短句不直接播放。长回复在队列写满前启动。自测等待缓冲完成，失败或超时后不再空录音。
- `0002-bound-tls-reads.patch`：非阻塞 TLS 读取遇到 WANT_READ / WANT_WRITE 时立即交回调用者；有超时时限的读取使用剩余时间，避免内部重试无限延长。保留 SNI、证书链和主机名校验。
- `0003-reduce-small-record-delay.patch`：TCP_NODELAY 和慢写诊断。
- `0004-capture-voice-before-upload.patch`：完整录音结束后通过官方流上传。
- `0005-wake-and-continuous-dialogue.patch`：本地唤醒的麦克风所有权和连续回合。
- `0006-remember-selected-network.patch`：启动时优先尝试最后手动选择成功的网络。
- `0007-official-china-route.patch`：将上游国内路由源码及 Kconfig 接入 ARCS；补齐 TLS `common_name`、独立连接地址、HTTP Host/非默认端口和超时参数，Wi-Fi 地址变化重置地区缓存。国内路由策略和 TLS 透传实现保持官方版本，见 [说明](../docs/CHINA_ROUTE.md)。

- `0008-preferred-wifi-startup-budget.patch`：首选网络任务延后 1 秒启动，为同步存储和连接调用提供与 SDK Wi-Fi 管理任务一致的 8 KiB 栈，并记录栈余量。用于排查启动回归，不能将此改动本身视为栈溢出根因已确认。
- `0011-official-relay-trust-root.patch`：增加官方新中继网关使用的 SSL.com TLS ECC Root CA 2022；保留原有公共根和强制证书验证。指纹及探测边界见国内连接说明。
- `0012-listenai-sdk-018-ipc.patch`：按聆思生成的 SDK 版本头选择双核初始化路径。0.1.6 保留手动初始化；0.1.8 使用底层 SYS_INIT 已建立的通信并核验共享布局，避免应用重复清空共享环。`version` 同时打印实际编译使用的聆思 SDK 版本。各版本的唤醒控制命令继续由各自聆思 SDK 编译，不能混用头文件或归档。
- `0013-listenai-sdk-018-psram-contract.patch`：为已核对的 0.1.8 AP 提供 CP 内存声明配置。SDK 组件将实际 PSRAM 起点和大小放在镜像 `0x180`；AP 先检查这些字段再启动 CP。构建后还会比较镜像字段和最终配置，缺失或不一致直接停止。0.1.6 使用独立的关闭配置，保持旧布局。
- `0017-overlap-voice-upload-and-turn-metrics.patch`：独立上传任务、可选采集上传重叠、可配置端点、回合与订阅代次、ACK 前有界回复暂存、带上下文的 Link sink、取消检查和脱敏计时。缺省保持批量上传；实验开关及门槛见 [第一阶段说明](../docs/VOICE_LATENCY_IMPLEMENTATION.md)。
- `0030-coalesce-websocket-writes.patch`：ARCS 以 4096 B PSRAM 暂存合并 WS 帧头和掩码 payload，保持接收/队列预算；共享整帧写期限，修正 32 位大帧长度编码。
- `0031-batch-voice-tail-margin.patch`：仅 batch 的可选尾静音余量，默认关闭、正常端点才裁剪，记录采集/裁剪字节；与 overlap 互斥。
- `0032-bound-tts-segments.patch`：所有 TTS 模式的单请求文字上限、完整缓冲与预取门槛互锁修正、请求提交/响应头计时。主机与构建证据、实机验收边界见[本轮方案](../docs/IMPO_CLOUD_OPTIMIZATION_20261126.md)。


这些是本项目的社区修正，不代表上游已接受。TLS、WebSocket、Noise、配对、凭据刷新、设备身份和语音上传协议继续使用原 SDK。网络连接质量和实际听测见 `docs/VALIDATION.md`。

- `0033-robin-psram-grids.patch`：为官方 Robin 绘图器增加可选的动态网格分配，ARCS 使用 PSRAM，ESP32 缺省静态网格行为不变。由公共 `impo_arcs_avatar_render()` 初始化和调用。
# Wi-Fi tools (0034)

Adds live, credential-free Wi-Fi health/status and an asynchronous configuration command to the standard table. The shared Noise client has an opt-in health override and a result-sent callback; other platforms retain their existing health behavior. ARCS starts a Wi-Fi change only after the exact generation/request receipt has finished sending. The platform distinguishes join and persistence failures.
