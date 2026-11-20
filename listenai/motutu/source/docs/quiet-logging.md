# 日常日志与调试日志

arcs-mini 默认只保留 EasyLogger 与 HAL 的 WARN / ERROR / ASSERT。
INFO / DEBUG 的宏调用在编译时被移除，避免高频播放、消息总线日志的参数求值和格式化。
灵芯 SDK 的 DEBUG 日志也在格式化前过滤；WARN / ERROR 按原等级送入平台日志。

默认关闭：

- 对话和网络时间线日志。
- AP 日志转发与 CP 端每 10 ms 的日志轮询任务（不更换 AP 算法固件）。
- 灵芯 1 KB trace 历史及其临界区字符串复制。
- 128 KB 日志上传环形缓存、日志上传工具和 `logbuf` 命令。
- ADB 16 KB 启动日志缓存。
- 正常对话的 task_ready、VAD 收尾、上传确认、本地时长截止、播放结束，以及丢弃旧轮回调的逐轮诊断。

2.6.9 将上述正常流程日志从 WARN 降到 DEBUG；连接失败、发送受阻、超时、解码失败等实际告警继续保留。
关闭灵芯详细日志时，也不再为 VAD 日志额外读取发送队列快照。

2.7.3 继续收敛例行输出：丢弃过期 TTS、正常排队检查、USB 连接时按策略忽略触摸
改为 DEBUG，V2.1 无摄像头的初始化说明改为 INFO。连接、上传、播放和舵机异常仍保留。
同时显式关闭 EasyLogger 的 INFO 配置，避免最终配置同时列出 INFO 和 WARN。

保留 ADB shell、CP 告警/错误的异步输出与崩溃回溯。AP 转发关闭后也看不到 AP 故障日志，
排查算法问题时需要重新开启。Shell 命令主动输出、启动打印和部分预编译库
直接输出不受 EasyLogger 等级控制，因此默认模式并非完全无输出。
性能收益需在设备上测量，不能仅凭日志开关判断语音问题已经解决。

## 按需开启

在仓库根目录执行，使用独立输出目录，避免把调试固件误当日常固件。

Windows PowerShell（软回采）：

```powershell
.\build.ps1 -S .\apps\arcs-mini -B build-aec-software-debug '-DBOARD=arcs_mini_v2_1' '-DCONFIG_FILES=aec-software.conf;debug-logging.conf'
```

Linux / macOS：

```bash
./build.sh -S ./apps/arcs-mini -B build-aec-software-debug -DBOARD=arcs_mini_v2_1 '-DCONFIG_FILES=aec-software.conf;debug-logging.conf'
```

硬回采把 `aec-software.conf` 换成 `aec-hardware.conf`，并使用相应的独立构建目录。
调试配置会恢复 DEBUG、时间线、trace、AP 转发及日志缓存/上传；之后需烧录对应 CP app 才生效。
这是编译期裁剪，不能通过运行时提高日志等级恢复被裁掉的日志。

## 恢复日常配置

移除 `debug-logging.conf` 后重新编译、烧录：

```powershell
.\build.ps1 -r -S .\apps\arcs-mini -B build-aec-software '-DBOARD=arcs_mini_v2_1' '-DCONFIG_FILES=aec-software.conf' '-DARCS_TEMP_UPLINK_SAMPLE=OFF'
```

最终以构建目录 `.config` 为准：日常模式为 `CONFIG_LOG_LEVEL_WARN=y`，调试模式为
`CONFIG_LOG_LEVEL_DEBUG=y`，并检查 EasyLogger 对应等级与各诊断开关。
