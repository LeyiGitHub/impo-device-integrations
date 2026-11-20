# ARCS-MINI 对接阿里灵芯调试记录

记录日期：2026-09-01  
目标板：arcs_mini_v2_1  
目标应用：apps/arcs-mini

本文归纳本次 Codex/前序协作会话中与灵芯、Wi-Fi、WebSocket、录音和 TTS 取证直接相关的修改、证据和遗留验证项。

## 一、问题现象与定位

设备能识别唤醒词或按键，但没有正常收到并播放云端 TTS，用户侧看到“网络连接已断开”或“网络连接成功”后仍无法对话。

排查必须分层确认：

1. Wi-Fi 关联和 DHCP。
2. TLS/WebSocket 建联。
3. 首帧 start_task 和服务端 task_started。
4. task_started 后 PCM 是否真正调用 voiceChatSendAudio 发出。
5. 云端 TTS 二进制 MP3 是否返回。
6. MP3 是否交给播放器并完成播放。

### 已确认的 Wi-Fi 问题

旧固件曾出现：

    lisa_kv_get_small_data(key: wifi-info-count) fail
    lisa_kv_get_small_data(key: wifi-kv-count) fail
    No available APs (all blacklisted or not saved)

这表示 Wi-Fi 管理器没有保存 AP，设备当时根本没有开始正常 STA 自动连接；因此该阶段不能归因于灵芯鉴权。

### 已确认的 WebSocket 证据

历史日志曾经出现：

    ws:connected
    chat_manager_start_task_send
    task_started

这证明 WSS 主机、路径、TLS、鉴权 header 和 start_task 至少有一轮完整成功。之后出现 wifi disconnected、wifi beacon lost、IP released、WebSocket status 1006，顺序是 Wi-Fi 先断、WebSocket 后断，1006 是断链结果，不是鉴权失败的直接证据。

### 已确认的录音和会话问题

长时间日志中 frames、sent 持续增长且 drop=0，tdoa 也检测到真实人声峰值，说明本地采集链路基本正常。但灵芯 SDK 只有收到 task_started 后才打开 server_ready/send_flag，之后才真正上传 PCM；本地 sent 增长不能单独证明云端收到了音频。

另一次 trace 停在 chat:begin、init:begin、life:phase=5，完全没有 ws:* 标记。状态机日志显示旧会话处于上传/打断路径，新唤醒进入 State_Terminate，没有真正建立新 WebSocket。这说明会话生命周期残留也会造成“能录音但无回复”。

## 二、灵芯对接修改

主要文件：

- src/server/Kconfig
- src/server/lingxin_server/
- src/server/lschat_server/CMakeLists.txt
- apps/arcs-mini/prj.conf
- third_party/AI2T_LingXinEngine/

完成内容：

- 增加 VOICE_LINK_LINGXIN、ARCS_USE_LINGXIN_SDK 和 engine profile 配置。
- 增加 host、port、app id、license、app code、device code、SN 等配置。
- 引入仓库内 third_party/AI2T_LingXinEngine 作为编译输入，不需要另下载运行时 SDK。
- 灵芯模式隔离旧 LSChat 云实现，避免两套云链路争抢资源。
- WebSocket 固定使用 wss、443 端口和 /gw/ws/open/api/v1/agentChat 路径。
- header 发送 signature、sn、app_id、毫秒 timestamp；签名使用官方要求的 URL 编码、字典序和 HMAC-SHA1/Base64。
- 任务 payload 使用官方当前字段 ai_app_code。
- task_id 使用持久化递增会话号，格式为 SN^会话id^轮次id。
- 增加 lingxin trace 和关键步骤日志。

## 三、WebSocket 重点修改

### 握手失败不能静默卡死

文件 src/server/lingxin_server/adapter/lingxin_websocket_adapter.c：

- 区分已连接后断开和握手前断开。
- 握手前收到 DISCONNECTED 或 ERROR 时主动上报 ON_WEBSOCKET_CONNECTION_FAIL。
- 增加 ws:connecting、ws:connected、ws:disconnected、ws:error、ws:connect_failed_before_connected trace。
- 二进制发送增加有限重试、成功字节数和丢弃次数统计。

### 失败回调不能同步销毁当前 WebSocket 线程

SDK protocol_manager 相关修改：

- 增加 WebSocket 连接状态跟踪。
- 异步启动前安装正确 selfPointer。
- 连接失败时清空响应/发送标志，释放未完成握手的 handler，避免下一轮复用悬空对象。
- 连接失败处理改为一次性失败清理线程，再进入状态机退出路径，避免在 WebSocket 工作线程中同步 cleanup 自己。

chat_state_machine 相关修改：

- WebSocket 连接失败优先进入退出清理，不再被默认的 is_normal_exit 分支吞掉。

文件 arcs-sdk/components/lisa_websocket/lisa_websocket.c：

- nopoll 接收循环是非阻塞轮询，增加 1 ms yield，让 Wi-Fi 维护和 DHCP 任务有运行机会，降低 WebSocket 忙轮询饿死 Wi-Fi 的风险。

文件 apps/arcs-mini/prj.conf：

- WebSocket 线程优先级由 9 调整为 6。

## 四、唤醒、按键和配网修改

主要文件：

- src/category/comm/msgs/voice_wakeup_msg.c
- apps/arcs-mini/main.c
- apps/arcs-mini/voice_player.c
- src/category/comm/msgs/voice_wifi_msg.c

完成内容：

- 灵芯唤醒词/按键使用异步 chat 启动线程，并等待网络状态稳定。
- 灵芯模式忽略旧 PTT 订阅的 SHORT_UP，避免三击过程中提前启动云会话。
- 单击启动灵芯会话，三击直接启动网页配网。
- Wi-Fi 断开时清除旧 voice_cloud_connected 标志，下一次拿到 IP 后必须重新建立云链路。
- 唤醒提示音判断当前 bearer/Wi-Fi，不再依赖旧 LSChat 后台连接标志。

三击配网曾实机验证：

    action=3
    entering netcfg portal, reason 2
    web netcfg portal scheduled

示例 SoftAP 为 ARCS-CC4212，门户地址为 http://10.23.149.5。

## 五、本轮新增静态 Wi-Fi

文件：

- apps/arcs-mini/Kconfig
- apps/arcs-mini/prj.conf
- apps/arcs-mini/main.c

新增配置：

    CONFIG_APP_STATIC_WIFI_BOOTSTRAP=y
    CONFIG_APP_STATIC_WIFI_SSID="ABC"
    CONFIG_APP_STATIC_WIFI_PASSWORD="REPLACE_WITH_YOUR_CONFIG_APP_STATIC_WIFI_PASSWORD"

启动行为：

- 等待 Wi-Fi 管理器 ready，最长 15 秒。
- 仅当设备没有任何保存 AP 时，调用 sys_wifi_save_ap 写入静态凭据，再调用 sys_network_connect_wifi 主动连接。
- 已有网页配网结果时不覆盖。
- 静态连接期间不立即播放“未连接”提示。
- 日志不打印密码。

## 六、TTS 取证和文件系统

主要文件：

- src/server/lingxin_server/adapter/lingxin_audio_adapter.c
- tools/capture_lingxin_tts.ps1
- src/system/platform.c
- src/middleware/fs/app_fs.c
- apps/arcs-mini/voice_player.c

完成内容：

- 云端 TTS 结束时将完整 MP3 临时写入 /NAND:/lingxin_tts.mp3，并记录大小、CRC32 和 MP3 magic。
- capture_lingxin_tts.ps1 触发 lingxin text hello，通过 ADB 拉到 PC 的 tmp/lingxin_tts.mp3，校验 MP3 头、大小和 SHA-256，默认删除设备临时文件。
- NAND FAT 调整到 0xF00000 起，Wi-Fi NVS 调整到 0xFF0000 起，避免分区重叠。
- 修复 fs_mount 成功路径没有返回 0。
- 平台启动初始化 NAND 文件系统，播放器增加空 player、播放失败和启动提示音日志。

## 七、构建和烧录

本轮构建：

    .\build.ps1 -S .\apps\arcs-mini -B build-v2_1-lingxin-fix -DBOARD=arcs_mini_v2_1 '-DPython3_EXECUTABLE=C:/Users/marshall/.cache/codex-runtimes/codex-primary-runtime/dependencies/python/python.exe'

结果：

- 构建成功。
- build-v2_1-lingxin-fix/arcs-mini.bin 大小 2676928 字节。
- .config 已确认 APP_STATIC_WIFI_BOOTSTRAP=y、SSID=ABC。
- 内存 overlap 检查通过。

烧录：

    tools\cskburn\cskburn.exe -C arcs -b 3000000 -s COM3 --verify-all 0x600000 build-v2_1-lingxin-fix\arcs-mini.bin

结果：

- 只写 CP app 分区 0x600000，未修改 boot/AP/资源。
- 设备端 MD5：dfc4f0328c9c6a963aa7a49935ff9150。
- 本地镜像 MD5：DFC4F0328C9C6A963AA7A49935FF9150。
- 烧录、校验和复位成功。

## 八、当前状态

已确认：

- 静态 Wi-Fi 已编译进镜像。
- app 分区烧录并通过整段 MD5 校验。
- 历史运行数据证明灵芯 WSS、鉴权和 task_started 曾成功。

尚未确认：

- 本轮镜像复位后的 wifi connected、DHCP、ws:connected、task_started、PCM 上传、TTS MP3 和播放器事件。
- 原因是烧录复位后设备没有重新出现在 ADB 列表，串口也没有抓到有效 CP 启动输出；主机侧 ADB daemon 同时报 Cannot mkdir '\\.android': Permission denied。该主机/USB 枚举异常不能误判成灵芯鉴权失败。

设备恢复后必须按顺序检查：

1. Wi-Fi 关联、DHCP 和网络探测。
2. ws:connecting -> ws:connected -> start_task -> task_started。
3. recorder frames/sent/drop 和 ws binary sent。
4. chat_manager_recv_binary、MP3 snapshot saved、播放器 prepared/playing/complete。
5. 先用文本链路执行 tools/capture_lingxin_tts.ps1 -Serial FFBBCCDDEE001122 -Text hello，再测试唤醒词和 PCM。

## 九、结论

“网络未连接”首先涉及保存的 Wi-Fi 凭据和设备 USB/日志可观测性；现有历史证据不支持把所有问题归咎于灵芯鉴权。WebSocket 侧已经补齐握手前失败回调、失败清理、线程安全、首帧和状态追踪。剩余关键工作是让设备在本轮镜像下重新上线，并取得完整的 Wi-Fi -> WSS -> task_started -> PCM -> TTS -> 播放分阶段日志。
