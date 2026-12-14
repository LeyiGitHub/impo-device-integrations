## 0.2.0：大字幕与家庭显示端功能对齐

本台 API19/ARMv7 使用 `dist/X6-Impo-API19-0.2.0.apk`。在原 0.1.3 上同签名覆盖安装，应用入口会把现有 X6 配对迁移到原生显示服务；不重配、不覆盖已轮换的原生凭据。旧 Python 连接只负责初次配对验证，避免同时注册两条控制连接。

复用了 `tv/android/src` 与 `tv/direct` 的显示端实现，冻结来源 SHA256 在 `display/source-baseline.json`，原显示端源码未改。原 24 条功能命令全部保留，新增大字幕显示/状态/控制共27条；API19使用旧版音频焦点和应用内播放器控制，不启用 Android 5+ 系统 MediaSession。私有照片通过 IMPO `gallery.add_photo` 导入，不依赖系统选择器。Android 层仍保持同一 `app.x6.gadget` 包名及签名。

大字幕全屏黑底白字、居中、默认96sp、可调32–160sp，最多4000字符并按实测行宽分页；不会自动缩成小字或自动翻页。`display.control` 支持下一页、上一页、指定页、调字号、清除；`display.status` 返回实际页码、页数、字号、请求号与 rendered/queued/hidden 状态。首次显示等待帧绘制，后台只排队。首页/相册/故事/媒体保留既有控制语义；被问答或播报打断的媒体不自动恢复。

构建、API19签名、完整 lint（0错误）、97项协议测试、Java状态/分页/迁移测试与Go测试/vet通过。新包的物理画面、迁移、HDMI声音、旧硬件解码、后台及Mac关闭后手机发令仍待实机验收。操作步骤与边界见工作区 `docs/X6_DISPLAY_020_HANDOFF.txt`，证据见 `outputs/x6/display-0.2.0-verification.json`。

---

## 文字实机接入结果（2026-12-04）

0.1.3 已由用户确认安装、导入配对并连接。Personal 主会话实际调用 `display.show_text` 显示“主会话对照264”，用户目视确认屏幕出现同文。随后主会话用原先专属会话失败的 `{"text":"X6测试731"}` 再调用一次，取得成功结果；APK 和配对没有变化。当前可用入口是在 Personal 主会话要求“让客厅盒子显示：……”。

盒子专属对话的同类调用仍返回 invalid_tool_arguments，具体原因尚未定位；不要将这个入口故障当作 API 19 APK 无法显示文字，也不要为此重配或盲目改固件。Mac 关闭后的手机调用、重开应用恢复与稳定性继续单独验收。证据见工作区 `outputs/x6/impo-command-rejection-20261204.json`。

---

## 0.1.3：盒子没有系统文件选择器（2026-12-04）

用户已确认 0.1.2 可以打开，但点击导入时系统没有文件选择应用。0.1.3 在 API 19 使用应用内文件选择器，不再调用系统 DocumentsUI 或 GET_CONTENT。

将 `dist/X6-Impo-API19-0.1.3.apk` 与原有 `x6-pairing.json` 放入 U 盘，覆盖安装应用后点击“导入 X6 配对文件”。应用会在常见 Rockchip USB 挂载路径查找同名 JSON，列出找到的路径，由用户点选；未找到时可手动浏览存储目录。应用只读取用户选中的配对 JSON，不改变 U 盘内容。退出应用会取消选择窗口，异步查找结果不会触发导入。

构建、API 19 签名验证和完整 lint 通过。96 项 Python 3.8 协议测试及 Java 文件路径测试通过；原生盒子上的 U 盘识别、导入、注册和文字显示仍待实测。具体记录见工作区 `outputs/x6/api19-0.1.3-verification.json`。

---

## 本台 X6 的实测兼容入口（2026-12-04）

用户在 X6-Check 读到：系统显示 Android 10.0，但 API 为 19、ABI 为 armeabi-v7a。实际兼容门槛按 API 19 处理。原 X6-Impo 0.1.1 要求 API 21，不能安装在本台盒子；X6-Check 已由用户确认能运行。U 盘安装入口已找到。

本台使用 `dist/X6-Impo-API19.apk`（0.1.2），通过 `build-api19.sh` 构建。专用配置位于 `legacy/`，固定 Chaquopy 12.0.1 / Python 3.8 / AGP 7.2.2 / Gradle 7.6.4 / JDK 17。minSdk 19、32 位 ARM，Holo 界面不依赖 API 21 的 Material 主题。保留同一包名与开发签名；不内置账户或设备令牌。

共享的设备连接代码使用 Python 3.8 可用的线程执行器；文件导入支持旧文件管理器返回的 file URI，并声明旧系统所需的外部存储读取权限。API 19 不支持本项目的 BLE 外设配对，专用包不包含现代 BLE 实现，使用 U 盘导入独立的 X6 配对 JSON。配对文件仍在 `.impo-devices/x6-display/x6-pairing.json`，不重新签发身份。完整构建、API 19 签名校验及 lint 检查通过（0 错误、20 警告）；Python 3.8 主机协议测试 96 项通过。验收记录在 `outputs/x6/api19-build-verification.json`。安装后需在本台盒子确认启动、导入、注册和手机两次不同文本的实际显示；构建与协议测试不代表这些步骤已通过。

下面保留原 API 21 原型说明作为源码参考；其中 Python 3.10、双 ARM ABI、蓝牙配对只适用于普通包，不适用于本台 API 19 专用包。

---

# X6 · Impo 屏幕

把 X6 当作 Impo 账户里的一块电视屏幕。用遥控器打开 App，手机里的 Impo 可以调用 `display.show_text`，在 HDMI 或AV视频输出上显示 1 到 200 个字符。App 接到指令后更新 Android 界面，并在前台屏幕完成绘制后回传成功。这个版本在 App 位于前台时接收指令，返回盒子主页后会断开连接。

## 先看盒子能否安装

实机标签为 X6，系统报告型号为 RK3368M，厂商编号为 1482，固件版本为 v2020.06.23.63015。照片没有显示 Android 版本、实际 CPU 架构或 APK 安装权限。接入包要求 Android 5.0（API 21）及以上，并支持 32 位或 64 位 ARM。此工程使用普通应用安装流程，无需刷机或重置。

1. 在盒子的「设置 → 网络」连接 Wi-Fi，或接上网线并打开有线设置。运行「网络检测」。照片里的 IP 为 0.0.0.0，说明拍照时页面没有显示已分配的 IPv4 地址。
2. 在 Mac 上准备 Android Studio 的 SDK Platform 34、SDK Build-Tools 34.0.0、JDK 17–21 和 Python 3.10。第一次构建会联网下载 Gradle 和应用依赖。在解压后的 `x6` 目录执行下方命令。

   ```sh
   bash build-gadget.sh
   ```

   成功后得到 `dist/X6-Impo.apk`。脚本会校验 APK 签名。后续升级请使用同一个本地签名。若 Mac 安装了多个 Python，可通过 `X6_BUILD_PYTHON` 指定 Python 3.10 的路径。

3. 复制 APK 到 U 盘，在盒子的「文件管理」「本地应用」或「应用安装」里打开。若系统询问安装权限，允许此次使用的文件管理器安装本地应用。装好后打开 **X6 · Impo 屏幕**。
4. 如果接入包安装失败，用 `bash build-local.sh` 生成较小的 `dist/X6-Check.apk`。它支持 Android 4.4（API 19）起，可在电视上查看 Android API、CPU 架构并测试屏幕。API 19 或 20 只能运行这个诊断包。两个包都无法打开时，请记录安装器显示的完整提示。若显示「禁止安装」，需要固件提供允许安装应用的入口。

如果这台盒子已授权你的 Mac 使用 ADB，也可以直接读取系统的 API 和主 CPU 架构。

```sh
adb shell getprop ro.build.version.sdk
adb shell getprop ro.product.cpu.abi
```

## 让 X6 加入自己的 Impo 账户

**使用 U 盘配对**。在 Mac 上登录 Impo 开发者门户，启用开发者资料，在 API Keys 页面取得开发者密钥。开发者密钥只需在 Mac 上使用。[Impo Developers](https://impo.ai/developers)

在 Mac 默认的 zsh 终端中，进入解压后的 `x6` 目录。如果已经配置好 `IMPO_API_KEY`，可直接执行最后一行。前两行可在终端中隐藏输入密钥，最后一行使用随包提供的官方工具，生成一台新设备的私有配对文件。

```sh
read -rs 'IMPO_API_KEY?输入 Impo 开发者密钥，然后按回车 '
export IMPO_API_KEY
python3 tools/impo.py pair "X6" -o x6-pairing.json
```

将 `x6-pairing.json` 复制到 U 盘，在盒子 App 内选择 **导入 X6 配对文件** 并选中它。App 使用设备令牌向 Impo 核验，随后以 X6 的身份注册。电视显示 **已连接 Impo** 后可移除 U 盘，并从 U 盘清理配对文件。请将这个文件和开发者密钥保存在自己掌控的位置，避免上传到聊天或代码仓库。此流程为 X6 创建独立身份，可与账号里的其他设备并用。

**使用 iPhone 蓝牙配对**。若盒子支持低功耗蓝牙外设模式，也可以在盒子 App 里选择 **通过蓝牙配对**，然后在 iPhone 的 Impo 中打开「Settings → Gadgets」添加设备，选择电视显示的名称。系统若要求蓝牙权限，允许本次配对。此方式要求盒子先联网，并且账号允许配对社区开发设备。盒子的两根 Wi-Fi 天线无法说明它是否具备蓝牙外设功能。

## 从手机验证

让 App 保持在电视前台，在 iPhone 的 Impo 中打开这台 X6 的设备对话，发送 **请在电视上显示 HELLO X6 731**。以电视出现完全相同的文字为验收条件。再换一个临时数字重复一次，可以判断第二条消息也实时到达。完成安装配对后，盒子直接通过网络连接 Impo，可在 Mac 关机时重复测试。

若账号里已经出现 X6，而电视一直显示离线，先检查盒子的日期、时间和网络，再重新打开 App。若设备在线却没有出现文字，先确认手机选中 X6 的设备对话、电视停留在 App 前台。

## 源码与验证范围

- `gadget/` 是接入应用。Android 负责遥控器界面、文件选择、实际绘制和可选蓝牙配对。Python 负责与 Impo 官方网关通信、设备令牌续期、Noise 加密连接和显示指令回执。
- `app/` 是独立诊断应用。`tools/impo.py` 是 Mac 端配对工具。`tests/` 提供离线协议测试和上游配对样例。需要在盒子上另行验证固件安装权限、屏幕显示和账户端到端联通。
- 设备 SDK 模块取自提交 `90d1fbd5939f00eadd3f867d9cf7c15f779a7065`，许可见 `third-party/impo/`。[Impo Gadget SDK](https://github.com/impoai/impo-gadget-sdk)
- 配对工具取自提交 `8577fb75388273fe3b954f8933923efce7737912`，许可见 `tools/LICENSE`。[Impo developer skills](https://github.com/impoai/impo-developer-skills)

2026-12-04 本地推进：接入应用版本统一为 0.1.1，修复网络事件循环关闭后退出应用的竞态，并加入回归测试。项目和上游协议测试共 96 项通过，另有 6 个子用例。构建脚本修复了 Java 版本检测（兼容 JAVA_TOOL_OPTIONS 提示），增加 uv Python 3.10 自动查找。targetSdk 更新至 34，通过完整 release lint；minSdk 仍为 21。

X6 独立配对文件保存在工作区忽略的 `.impo-devices/x6-display/`，未放进 APK；真实网关凭据验证返回 HTTP 200，存在可用 VM。这仅证明账户凭据可用，尚未证明盒子在线。用户提供的 X6 IP 为 `172.16.10.196`；网络探测可达，5555 端口拒绝连接，ADB 尚未建立目标设备连接。安装、真实屏幕绘制、重开恢复和 Mac 关闭后的手机调用均待实机验证。

本机诊断包使用 Build-Tools 35.0.0 和 JDK 21。Build-Tools 34.0.0 的旧 D8 在此 JDK 下处理诊断包匿名类时内部报错，升级 Build-Tools 后通过；接入包由 AGP 8.5.2 自带 D8 构建。

在安装了 `cryptography` 和 `websockets` 的 Python 3.10 或更新版环境中，可从 `x6` 目录运行本项目的离线测试。测试使用本地模拟凭据。

```sh
PYTHONPATH=gadget/src/main/python python3 -m unittest discover -s tests -v
```
