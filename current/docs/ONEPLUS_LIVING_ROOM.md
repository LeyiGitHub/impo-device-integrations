# OnePlus 8 客厅电视

2026-12-03：用户确认 OnePlus 8、Android 13 已能向带 HDMI / DP 的小米显示器投屏。目标是由手机独立运行 IMPO 大屏，作为“客厅电视”接入 Impo。

当前家庭功能及无需触屏的交互见 [实现说明](ONEPLUS_HOME_IMPLEMENTATION.md)。以下0.7.0记录保留作为历史接入证据。

## 初始0.7.0接入记录

- `outputs/oneplus-living-room/impo-living-room-0.7.0.apk`：目标 API 33、最低 API 23，包含 arm64-v8a 和 armeabi-v7a。签名校验通过。
- 手机前台启动连接服务，Android 13 通知权限提示，横屏全屏及应用前台保持亮屏。
- 注册名称取自此设备自己的配对，型号取自 Android Build.MODEL，版本取自 APK。设备名称在令牌轮换后保留。
- `tv/prepare_living_room.py` 为此用途创建独立产品、预览及写入开发清单并独立读回，不改旧小米电视产品或配对。执行：`python3 -m tv.prepare_living_room`。成功后的配置为 `config/oneplus-living-room.manifest.json`。
- 独立产品 `d9d14542-2ea6-49ee-9622-8a9406870235` 已创建，六项命令开发清单已保存并独立 GET 核对通过。
- 无线 ADB 已核对 OnePlus / IN2010 / OnePlus8 / Android 13，序列号 `ff8e529b`。独立配对已写入手机，node_id 为 `impo-oneplus-tv-9ef110450ec24e56901f7b3d6f90dd0f`，名称“客厅电视”；加密注册及持续链路响应通过。
- 六项能力：device.health、display.show_image、display.show_url、speaker.say、video.play_url、video.status。视频限公开 HTTPS MP4、32 MiB，暂停/继续由界面按钮操作。

## 接入步骤

1. 使用已授权 USB ADB，或由用户提供 Android 无线调试配对信息。读取实际品牌、型号、Android 版本及序列号，确认 OnePlus 8。
2. 用手机的独立 node_id、独立产品及显示名称“客厅电视”创建配对；私有文件保存到 `.impo-devices/oneplus-living-room/`。不复用旧电视的凭据。
3. 安装 APK、打开 IMPO 大屏，将这台手机自己的凭据通过已授权 ADB 写入。`tv/provision.py` 支持 `--display-name 客厅电视`，核对配对 node_id 和名称再发送。
4. 从 Impo 发起 health，核对实际型号、Android 13 和请求号；下发独特图片，确认小米外接显示器的真实画面；验证短片和声音实际输出位置。
5. 断开维护电脑，保留手机联网和投屏连接，从另一台手机的 Impo 发令，验证独立运行。再检查断网恢复、后台接收和重启恢复行为。

## 当前边界

APK 编译和签名不是安装、配对、正式派发或外接屏验收。`image_assigned` 仅表示应用设置图片，`playing` 表示播放器回调，真实显示及声音仍需现场确认。

现有程序支持镜像已连接的手机画面，不实现专用 Android Presentation 副屏；实际投屏链路以用户已验证的方式为准。屏幕电源、输入源、电视调谐器、视频网站页面及付费内容控制不在这些命令中。重启后需解锁并打开应用，不假设能绕过锁屏或自动恢复投屏。音频输出跟随手机音频路由，不能预设显示器有扬声器。

## 初始0.7.0正式指令验证

用户完成系统安装后，已启动 0.7.0 并通过受限 ADB 配对通道写入此手机自己的凭据。Android 进程中执行的是 arm64 工作程序，手机直接建立加密链路，维护电脑不转发运行流量。

- 15:08:41，手机应用内 IMPO 对话发起 `device.health`，设备日志请求 `bbd1f185-05db-42ba-9fa1-dd4581ce1e3d` 成功；IMPO 回复实际型号 IN2010、Android 13 和相同请求号。
- 15:09:58，IMPO 下发 `display.show_url`，请求 `5f3f06c7-1133-41d9-a8a6-a899e8259c2b` 成功；15:09:59 手机状态为 `image_assigned`。随后 `device.health` 请求 `95a232e6-4629-4836-80b4-12675b37559a` 成功。已独立打开手机截图，确认峡谷风景图真实显示。
- 用户确认外接屏显示正常，随后因手机充电断开外接屏。因此本轮新图片在手机端的控制与画面均通过，未将其记为同一请求在小米显示器上的关联验收。
- 本轮未播放声音或视频；未实测维护电脑关机后另一台手机发令、重启后恢复和长期稳定性。

证据：`outputs/oneplus-living-room/device-control.log`、`phone-image-check.png`、`verification.json`。家庭扩展评估见 [家庭功能评估](ONEPLUS_HOME_CAPABILITIES.md)。
