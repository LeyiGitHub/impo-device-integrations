# Wi-Fi 查询与设置

0.2.4 在原有 `device.health` 结果中增加 `wifi` 对象，同时保留 `network_ssid`。云端健康查询显式委托 ARCS 命令处理器，避免共享客户端缓存的旧 SSID。`wifi.status` 返回同样的实时状态，并附带本次启动最新一次设置任务。

`wifi.connected` 只代表已关联并取得 DHCP 地址，不能证明 Internet 或 Impo 在线。`ssid`、`ip`、`bssid`、`channel`、`rssi_dbm` 无有效值时返回 null。`last_disconnect_reason` 是历史底层原因码，不能单凭它推断密码错误。查询及任务回执均不包含密码。

```json
{"command":"wifi.set","params":{"ssid":"目标网络","password":"用户提供的密码"}}
```

SSID 按 UTF-8 字节计数，1–32 字节；密码 8–63 字节。开放网络必须显式传 `"password":""`；不支持企业认证和 64 字节十六进制 PSK。控制字符被拒绝。使用设备自己的官方 Wi-Fi 管理器，不经 Mac 转发网络。

返回 `accepted`、`boot_id`、`operation_id` 与 `state=awaiting_receipt`。同一设备最多一个任务。只有匹配会话及请求编号的完整加密结果发送完毕后，独立工作线程才开始切网；10 秒内未发出回执则取消，记为 `failed/receipt_not_sent`，不更改网络。发送完毕只证明本地传输输出完成，不保证服务器/用户已收到，因此丢失回执时不得自动重试。

切网可能使 Impo 暂时断开。重连后查询：

```json
{"command":"wifi.status","params":{"boot_id":"受理回执中的启动编号","operation_id":1}}
```

状态包括 `awaiting_receipt`、`connecting`、`connected`、`connected_not_saved`、`failed`。`connected` 表示目标 SSID 验证、DHCP 与保存均成功；`connected_not_saved/save_failed` 表示已联网但保存失败。旧网络记录在连接失败时保留，并恢复官方自动重连；不保证任何旧网络当前可达。任务仅保留最新一项，重启丢失，编号不匹配返回 unknown，不能当作成功。目标网络成功后的当前在线状态仍以 `wifi` 对象为准。

设备完全离线时，云端设置工具无法送达；使用现有 BLE 配网或 USB 原生 `wifi connect`。控制台直接执行 `gadget wifi.set` 不会产生 Impo 发送回执，任务将超时取消。不要公开原始控制台日志；原生 shell 会回显用户输入。

编译时只替换厂商 Wi-Fi 管理器日志中的密码参数为 `[redacted]`，保留连接错误及诊断信息。外部 ListenAI SDK 源文件不改写。临时工具密码在任务结束时擦除；成功配网的密码仍按官方存储机制保存在设备中。

## 2026-12-10 验证状态

- 完整 host 回归通过；新增 ASan/UBSan 检查覆盖回执完整发送才触发、部分发送/失败/过期会话不触发、任务互斥、UTF-8 字节限制、连接及保存失败和查询不返回密码。
- 小周/小聆 ListenAI 0.1.8、默认云宝 ListenAI 0.1.6、button_companion ListenAI 0.1.6 均构建并通过镜像检查。两套厂商源码的 6 处密码日志参数在构建副本中脱敏，原 SDK 不改写。
- 0.2.4 开发清单 revision 1 已独立 GET 核对，23 命令、5 事件、保留原有 5 场景；生产版未发布。
- 小周已完成本次身份核验和两份一致全片备份。唯一一次 CP 写入超时，随后独立读回未完成；重启主机 ADB 后 Recovery 显示 offline，等待重新进入 Recovery 再先读回核对。当前不能确认 CP 内容或宣称刷写成功，没有重发写入或普通重启。
- 云宝、小聆尚未刷入 0.2.4。新工具的实机查询及实际切网验收仍待完成；先前偶发重启问题未关闭。
