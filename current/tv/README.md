# 客厅小米电视直连 IMPO

电视是 MiTV4，系统 1.3.79，Android 6.0.1 / API 23，32 位 ARM。0.1.0 实机试听清楚播出“271”，电视访问 IMPO HTTPS 根路径返回 404。0.2.0 实机已收到 IMPO 注册确认，桌面 Gadgets 刷新后出现客厅小米电视。0.2.1 增加前台保持亮屏及 IMPO 语音合成。Mac 仅用于构建、安装和首次写入本电视的单设备凭据。此前 ACK 方案作为备选，直连不占用集群配额。

## 设备与协议

Android Activity 在应用 UID 下启动随 APK 签名的 ARM 工作进程。它通过设备自己的网络获取 VM、建立 WSS 和 Noise XX，加密打开 /link-control，并用本电视的 node_id、product_id 注册。工作进程通过应用的私有管道请求 UI 执行命令。离开 Activity 后关闭进程，设备被移除后需重新配对。

| 命令 | 处理方式 |
| --- | --- |
| device.health | 电视返回实际型号、Android 版本、API、前台状态、语音提供方和 IMPO 请求号。 |
| display.show_image | 接收内联 JPEG，限 192 KiB、4194304 像素，等比显示。成功表示 Activity 已设置图片。 |
| speaker.say | 通过同一加密会话 POST /tts，取得 WAV 后按当前音量播放。起播回执和听感分别验收。 |

配置在 config/mitv-direct.manifest.json，仅发布实机可用的开发命令。网络断线会重建会话，设备凭据按有效期轮换。首次配对沿用项目的账户配对接口，平台开发者 key 留在安装工作站。

## 构建与首次安装

使用 JDK、Android Platform 35、Build Tools 35 和 go.mod 指定的 Go 工具链。设置 ANDROID_JAR、BUILD_TOOLS、TV_KEYSTORE、TV_SIGN_PASSWORD，签名别名为 impo-tv，然后执行 tv/android/build.sh 并传入 APK 输出路径。后续覆盖安装沿用同一签名。

在电视端允许本次 ADB 调试和安装，打开应用后，用 tv/provision.py 指定已授权的 adb、电视 serial、该电视的 identity 和 pairing 文件。该工具仅向本机临时 ADB 转发端口传输该电视独有的凭据，结束后关闭转发。Android 端限制注册 socket 的对端 UID，仅在尚未配对时接收，凭据保存于应用私有目录。首次注册后可关闭电视的 ADB 调试。

## 验收

从 IMPO 主会话查客厅小米电视状态，核对真实设备回执中的型号和 request_id；用一张区别于内置 271 的 JPEG 验证下行图片。用新短句验证 IMPO /tts 和扬声器。测试退出应用、断网重连、重复调用以及 Mac 关机后手机发令。应用显示“已直连 IMPO”来自服务器注册响应，单独记录于上述命令与实机效果之前。

2026-11-27 14:10，在 IMPO 的电视专属对话中对 0.2.1 发出一次 device.health 和一次 speaker.say。此前设备页显示 Connected、android、0.2.1，实际调用时两项均返回 gadget_offline，无设备调用回执。电视随后显示连接中断并重连。0.2.2 加入独立的加密 /identity 探测和设备侧连接日志，便于区分注册、连接存活与命令送达。新版 APK 通过签名校验；开发清单已独立读回三项命令。

2026-11-27 14:16:35，0.2.2 在连接超时和重置后自动重连并收到 IMPO 注册确认。14:17 从 IMPO 电视对话各调用一次，电视日志与 IMPO 回执的请求号一致。

| 命令 | 请求号 | 实机结果 |
| --- | --- | --- |
| device.health | 5f20d121-8e47-4a7e-b2a5-49185e3aa03b | MiTV4，Android 6.0.1，API 23，应用在前台 |
| speaker.say | 1bd9c570-ada8-4302-a9aa-76974e573949 | “小米电视直连测试，编号六三二。”返回 playback_started，随后电视显示播报已完成。现场听感待确认。 |
| display.show_image | 6bc359a4-03d5-44ed-9431-a420e921fc56 | 返回 image_assigned，电视截屏显示蓝底中央黄色方块。 |

[验收截屏](../outputs/xiaomi-tv/mitv-0.2.2-direct-632.png)。Mac 用于发起 IMPO 测试和读取电视日志，运行链路由电视直接连接 IMPO。此次未实测 Mac 关机后的手机发令或长期在线稳定性。

0.3.0 将连接与播报移入 Android 前台服务。打开一次应用后可以返回电视主页或进入视频应用。IMPO 页面显示时立即展示收到的图片；后台只保留最近一张于服务内存中，回执为 queued_for_display，再打开页面时展示。播放语音申请短暂音频焦点，节目音量或暂停行为取决于视频应用。服务随应用强行停止而结束，重启电视后需打开一次。此版本构建和签名已验证，节目播放期间的真机验收另记。

0.3.1 实机后台复测（2026-11-27）。14:52 的前台 device.health 返回 foreground=true。14:57 返回 device_disconnected，这一时刻的电视日志未保留。15:09 在小米屏保位于前台、ReceiverService 仍运行时，从 IMPO 再查 device.health 返回 timeout；未取得设备请求号。15:09:09 是断线前最后一次 /identity 响应，15:10:09 设备探测超时并主动重连，15:10:20 重新注册。电视当时处于 Awake，未进入 Device Idle。电视对本地网关的 4 个 ICMP 往返为 80 至 1416 毫秒，未丢包。已观察到本地网延迟波动和加密链路中断，尚未定位二者的因果关系，后台指令稳定性待验。

15:33 验证后台图片接收。电视最初在小米主页，直接打开已有的 IMPO 大屏后，截屏显示橙色绿眼小猫。本次没有重新下发图片。15:16:04 曾记录 display.show_image 成功；由于手机超时响应没有设备请求号，无法将该日志与某一次手机请求一一对应。后台收到的图片会在下次进入大屏时显示。[实机截屏](../outputs/xiaomi-tv/mitv-0.3.1-cat.png)

0.4.0 新增 display.show_url。IMPO 查找公开 HTTPS 图片并发送直链，电视在独立进程下载 JPEG、PNG 或 WebP，最多 2 MiB、4194304 像素。命令首先返回 downloading 和请求号，device.health 的 last_url_request_id 与 last_url_state 用于核对最终结果（image_assigned、queued_for_display、download_failed、invalid_image 或 superseded）。应用在后台时仍保留图片等再次打开；原有 display.show_image 保留。公网 IPv4、默认 HTTPS 端口、最多三次同规则跳转、下载限时 25 秒。此下载路径不依赖 Mac 或 ACK。

2026-11-27 15:39 前台 URL 实测通过。IMPO 向 MiTV4 0.4.0 发送一条 Unsplash 图片地址。电视于 15:39:09.600 接单，15:39:12.839 完成设置，两个阶段的请求号均为 e3ce3588-41ce-4e14-a3ff-e57627d40785。随后 device.health 返回相同请求号及 image_assigned；[电视实机截屏](../outputs/xiaomi-tv/mitv-0.4.0-url-cat.png) 确认绿色背景的黑白猫照片。15:40 跨设备场景中，IMPO 读取瑞奇的实时注册状态成功，电视 speaker.say 返回 tts_failed；15:41:54 电视连接超时并在 15:42:25 重新注册。反向场景中，电视 device.health 确认该图片的请求号，IMPO 触发小聆播报“小猫照片已送到电视”，小聆在 boot_id 8fe9a775e6880de4 下的 playback_id 4 从 playing 到 completed。此为设备播放回执。

15:44–15:46 第二轮。小聆 speaker.status 返回 idle，IMPO 向后台电视播报“后台联动，小聆已响应”，电视回执 playback_started，请求 933916fc-c573-47fc-8e81-c0000a9ca650。另一张小狗照片以 URL 下发，电视请求 a924cdd4-c256-432f-ba91-9c995a6b0323 从 downloading 变为 queued_for_display，耗时约 5.2 秒，foreground=false。回到 IMPO 大屏后直接展示了[金毛照片](../outputs/xiaomi-tv/mitv-0.4.0-background-dog.png)。0.4.0 的设备查询仍报告排队；0.4.1 在 Activity 将缓存图片交给 ImageView 后更新同一请求的状态。

16:00 只提供“向日葵”主题。IMPO 自行找到并验证 Wikimedia Commons 的 Sunflower close up 小图，但正式 show_url 返回 device_disconnected，后续 health 为 gadget_offline，未取得显示回执。0.4.1 已构建验签，ADB 上传中断，此时 Mac 位于 172.16.10.91，最后确认电视运行版本为 0.4.0。开发者清单已读回并与配置的四项命令匹配。
