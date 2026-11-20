# 板2对话与配网问题记录（2026-09-06）

## 现场结论

### 1. TTS 反应慢

实测一轮日志：

- 唤醒到 WebSocket 建连完成约 **2.07 秒**。
- 建连后到服务端首个 TTS 音频约 **1.35 秒**。
- 客户端收到首个音频包后约 **54 ms** 开始流式播放。

因此本地 MP3 解码/播放器不是首包 5 秒延迟的主因；主要固定耗时来自 IDLE 状态按设计断开 WebSocket后，每次唤醒重新进行 DNS/TCP/TLS/WebSocket 建连，以及云端 ASR/Agent/TTS 首包时间。

现场还发现一个更严重的“看起来一直没恢复”问题：唤醒提示音及 MIC0 的直流漂移被简易幅度 VAD 当成讲话，后续 LISTENING 会持续上传到 30 秒上限，再触发错误回复。日志曾出现：

```text
auto end requested: reason=max_record_duration,
total_ms=30000, speech_ms=7552, silence_ms=32
```

已修正：

- VAD 只在服务端 `task_started`、上传门打开后开始计时，避免唤醒提示音污染本轮。
- VAD 使用去直流后的平均绝对能量，上传 PCM 不做改变。
- 320ms 语音门限改为连续判定，零散冲击不再跨整轮累计。
- 500～600 的迟滞区不再清空已累计静音，避免 800ms 尾静音一直无法成立。

仍可继续优化的项目：

- 若必须显著缩短首次回答，需在“IDLE 必须断 WebSocket”和“保持连接/复用 TLS 会话”之间重新取舍；当前状态设计本身带来约 2 秒建连成本。
- 可统计 `websocket_connected`、`first_audio_frame`、`player_evt_playing` 的 P50/P95，区分本地、网络和云端延迟。
- 播放结束事件会等待播放器实际排空，不能在收到 `task_ended` 时提前进入 LISTENING，否则会把尚未播放完的 TTS 上传回云端。

### 2. 开机误报“未联网”

启动时 Wi-Fi manager 会先发布网络切换/断开事件，而静态 Wi-Fi bootstrap 任务尚未把现场凭据写入。提示逻辑在这个窗口读取到 `sys_wifi_has_ap()==false`，于是误播“未联网”。

已增加 `s_static_wifi_bootstrap_pending` 门控：bootstrap 完成前延迟网络不可用提示；创建任务失败或任务结束时可靠清除门控。

### 3. Wi-Fi 配网经常失败

本次日志确认两个风险：

1. 进入网页配网时灵犀对话/WebSocket 仍在运行，但板2只有一个 Wi-Fi vif；门户随后把 STA 切成 SoftAP，语音上传和配网会抢同一网络状态机。
2. 全量镜像首次启动出现 EasyFlash sector header 校验失败并格式化，随后 `wifi-info-count`、`wifi-kv-count` 不存在。这表示该次启动没有历史 Wi-Fi 凭据，属于 KV 被初始化后的正常结果，不是一次新的断网。

已修正网页和 BLE 配网入口：切 STA/SoftAP 前先调用 `lingxin_server_chat_stop()`，终止录音、播放和 WebSocket，再启动门户。

后续设备验证应覆盖：

1. 冷启动不再先播“未联网”，并能连接已有 AP。
2. 三击进入门户，手机取得 `10.23.149.x` 地址，访问 `10.23.149.5`。
3. 提交正确密码后依次看到 STA 恢复、关联、DHCP、`provisioning done`，重启后 `wifi list/status` 仍有效。
4. 错误密码后门户能重新拉起，旧凭据不被覆盖。
5. 配网期间没有灵犀二进制音频上传和 WebSocket 重连。

## 当前验证状态

- `arcs_mini_v2_1` 增量构建通过。
- 新固件：`build-half-talking/arcs-mini.bin`。
- 尝试仅烧 CP app 时，脚本在 `reboot recovery` 收到 `error: closed` 后停止，未继续写分区；因此上述最新修复尚未完成板上回归。
- 现有构建告警为工程原有未定义 Kconfig 项，本次新增代码无编译错误。
