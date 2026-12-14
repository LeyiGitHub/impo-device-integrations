# X6 接入 Impo｜Codex 开发与实机安装交接

目标是让 X6 成为 Impo 账户里独立的一块电视屏幕。首个可验收功能是从 iPhone 向 X6 发一句话，在电视上看到原文。安装、配对完成后，X6 用自己的网络通信，Mac 关机也能使用。本文所述原型只在前台接收 `display.show_text`，支持 1–200 个字符。图片和视频播放不在本次验收范围内。

## 1. 实机已经知道什么

| 证据 | 已知信息 | 开发或安装时怎么用 |
| --- | --- | --- |
| 机底铭牌 | 云·智能网络播放器，X6，标注“八核”，DC 5 V / 1.5 A，功率 5 W | X6 是外壳型号。制造商全称及精确主板版本尚未核实 |
| 电视「关于本机」 | 型号 `RK3368M`，VendorId `1482`，固件 `v2020.06.23.63015` | 固件号没有给出 Android 版本。实际 API 和系统支持的 ABI 以设备读取结果为准 |
| 接口照片 | HDMI、CVBS 黄口、R/L 红白音频、两个 USB-A、LAN、双 Wi-Fi 天线、电源开关 | HDMI 接电视，USB-A 插 U 盘，LAN 或 Wi-Fi 用于配对及运行。照片无法确认 USB 调试口或蓝牙外设能力 |
| 电视「设置 → 网络」 | 拍照时无线打开、有线关闭，IP 显示 `0.0.0.0` | 接入 Impo 前先连上 Wi-Fi，或插网线并启用有线，运行「网络检测」。只安装本地 APK 可以离线 |

公开资料能核对 Impo 协议和 Android 安装流程。尚未找到与这台实物、VendorId 和固件号同时匹配的厂家安装手册。下文中的「文件管理」「应用安装」是查找入口用的名称，需以盒子的实际菜单为准。

## 2. 拿到什么、已验到哪一步

解压后以 `x6/` 为工作目录。建议放在 Mac 现有 `/Users/wyg/Documents/ChatGPT/Impo` 工作区的独立子目录。如果已经有 `x6` 同名项目，先比对版本。

| 文件或目录 | 用途 |
| --- | --- |
| `gadget/`、`build-gadget.sh` | 接入应用。Android Java 负责遥控器、电视绘制与导入配对文件，Python 使用 Impo 设备协议。签名 APK 输出到 `dist/X6-Impo.apk` |
| `app/`、`build-local.sh` | 独立诊断应用。生成 `dist/X6-Check.apk`，在电视上读取 Android API、CPU 架构并做本地显示测试 |
| `tools/impo.py` | Mac 上运行的官方配对 CLI，用当前开发者账号为 X6 创建独立设备身份 |
| `tests/`、`README.md` | 离线测试及上游测试样例、工程使用说明 |

本交接包附上轮原型的 40 个源文件和这份说明。已从原压缩包解压复跑 5 项项目测试，覆盖官方 CLI 文件导入、设备身份、蓝牙配对样例、加密连接、显示指令成功与失败回执。**交付时还没有构建出的 APK，也没有 X6 实机安装记录或真实 Impo 账号联调结果。**

## 3. 在 Mac 构建 APK

Mac 需要 Android SDK Platform 34、Build-Tools 34.0.0、JDK 17–21、Python 3.10。若使用 ADB，再装 Android SDK Platform-Tools。可从 Android Studio 的 SDK Manager 补齐 Android 组件。构建脚本自带 Gradle 8.7 下载及校验逻辑，会使用 AGP 8.5.2 和 Chaquopy 15.0.1。SDK 34 是构建用的版本，接入 App 在盒子上的最低要求是 Android 5.0（API 21）及 32 位或 64 位 ARM。

```sh
# 在解压后的 x6 目录运行。Mac 的 Android SDK 安装在其他位置时调整这一行。
export ANDROID_HOME="${ANDROID_HOME:-$HOME/Library/Android/sdk}"
export PATH="$ANDROID_HOME/platform-tools:$PATH"
bash build-gadget.sh
"$ANDROID_HOME/build-tools/34.0.0/apksigner" verify --verbose --print-certs dist/X6-Impo.apk
shasum -a 256 dist/X6-Impo.apk
```

记录 APK 哈希、签名证书指纹和实际输出路径。保留本机开发签名，后续原位升级需使用同一签名。Apple Silicon 的 CPU 架构与盒子自身的 Android ABI 分别核对。项目会将 `armeabi-v7a` 和 `arm64-v8a` 一起打包。若系统 Python 不是 3.10，以 `X6_BUILD_PYTHON` 指向本机的 `python3.10`。

## 4. 把 App 安装到 X6

### 路线 A · U 盘和遥控器

适合盒子尚未授权 Mac 调试。Codex 负责构建、校验，并在能识别到指定 U 盘时完成复制；用户在电视上完成安装确认。

1. 将 `dist/X6-Impo.apk` 放到一个盒子能读的 U 盘根目录。若 Codex 在 Mac 上复制，先核对 U 盘卷名，并比较拷贝前后的 SHA-256，然后弹出 U 盘。
2. 插到 X6 背面的 USB1 或 USB2。在电视上打开「文件管理」「本地媒体」或「应用安装」，进入 U 盘，找到 `X6-Impo.apk`。如果只看到照片和视频，切换到「全部文件」或盒子的应用安装器。
3. 打开 APK，按系统提示安装。Android 8 及以上通常按来源授权，给当前文件管理器开启「允许安装未知应用」。Android 7.1 及以下常见入口为「设置 → 安全 → 未知来源」。定制固件可能省略这些入口。
4. 选择「打开」，或到应用列表启动 **X6 · Impo 屏幕**。能看到「导入 X6 配对文件」或「已连接 Impo」时，记录实际界面。如果安装器报错，拍下完整提示。

### 路线 B · Mac 通过已授权的 ADB 安装

适合盒子已通过支持的调试连接出现在 Mac 上，或者其设置明确提供可授权的调试入口。首次连接时按电视提示授权该 Mac。若菜单明确显示无线调试配对地址，使用屏幕显示的地址和端口。USB-A 接口的外观无法证明能连电脑调试，现场优先把它当作 U 盘口。

先列出设备，结合电视端确认目标。Mac 可能同时连着 OnePlus 或模拟器，后续命令统一指定本次 X6 的序列号。

```sh
adb devices -l
# 替换为上一步已确认属于 X6、状态为 device 的值
X6_SERIAL='填入已核实的X6序列号'
adb -s "$X6_SERIAL" shell getprop ro.product.model
adb -s "$X6_SERIAL" shell getprop ro.build.version.release
adb -s "$X6_SERIAL" shell getprop ro.build.version.sdk
adb -s "$X6_SERIAL" shell getprop ro.product.cpu.abilist
adb -s "$X6_SERIAL" shell getprop ro.product.cpu.abi
adb -s "$X6_SERIAL" install -r dist/X6-Impo.apk
adb -s "$X6_SERIAL" shell pm path app.x6.gadget
adb -s "$X6_SERIAL" shell am start -W -n app.x6.gadget/.GadgetActivity
```

`abilist` 在旧系统上可能为空，此时看 `cpu.abi`。`install` 返回 `Success`、`pm path` 能找到包、电视打开正确界面，分别证明安装、登记和启动。`-r` 适用于同签名原位更新，可保留设备已有配对数据。ADB 仅用于开发安装，完成后可断开。

### 安装遇阻时

| 现场现象 | Codex 的下一步 |
| --- | --- |
| `unauthorized`，或 `adb devices -l` 没有 X6 | 有电视授权对话时请用户确认。没有可用调试入口时继续 U 盘路线 |
| 「解析软件包时出现问题」或 `INSTALL_FAILED_OLDER_SDK` | 检查拷贝后的哈希、签名和真实 API。执行 `bash build-local.sh`，用相同安装路线试 `dist/X6-Check.apk`。诊断包最低 API 19；若实测 API 19/20，接入包需要另做兼容评估 |
| `INSTALL_FAILED_NO_MATCHING_ABIS` | 核对 `cpu.abilist` / `cpu.abi` 和 APK 内的 `lib/`。不能仅凭“八核”判定系统在运行 64 位 |
| `INSTALL_FAILED_UPDATE_INCOMPATIBLE` | 核对已装包和本次 APK 的签名，优先取回原签名重新构建。卸载或清除数据会移除本机配对凭据 |
| 系统提示禁止安装，或 U 盘没有安装入口 | 记录固件提示，查看设备提供的安装权限或已授权 ADB。两种入口都不可用时，报告需要厂家开放哪项能力，保留现有系统 |
| App 能安装，点击导入却选不了文件 | 当前原型需要文件选择器提供 `content://`。先试系统「打开文件」或兼容的文件管理器；有低功耗蓝牙外设能力时也可使用 App 的蓝牙配对入口 |

## 5. 给 X6 建立独立的 Impo 身份

在同一台 Mac 上登录自己的 Impo 开发者账号并配置 `IMPO_API_KEY`。密钥留在 Mac。下例会在用户私有目录中保存 X6 的设备文件和本次请求编号，避免拷贝源码时顺带拷走令牌。已有 X6 配对文件时先沿用；第一次请求超时时，用原请求编号重试。

```sh
# Mac 默认 zsh。如果当前终端还没有 IMPO_API_KEY，隐藏输入后按回车。
if [[ -z "${IMPO_API_KEY:-}" ]]; then
  read -rs 'IMPO_API_KEY?Impo 开发者密钥：'
  export IMPO_API_KEY
  echo
fi
umask 077
X6_STATE="$HOME/.config/impo/x6-display"
mkdir -p "$X6_STATE"
if [[ ! -s "$X6_STATE/request-id" ]]; then uuidgen > "$X6_STATE/request-id"; fi
if [[ ! -e "$X6_STATE/x6-pairing.json" ]]; then
  python3 tools/impo.py pair "X6" --request-id "$(cat "$X6_STATE/request-id")" -o "$X6_STATE/x6-pairing.json"
fi
```

1. 只将该 X6 的 `x6-pairing.json` 临时拷到 U 盘。Reachy、LS26 使用各自的设备身份。开发者密钥和 JSON 正文都不要出现在聊天、仓库、截图或交付日志中。
2. 盒子联网，在 **X6 · Impo 屏幕** 点 **导入 X6 配对文件**，选择 U 盘中的 JSON。看到电视显示 **已连接 Impo**，再去 iPhone 同一账号的 Gadgets 列表打开 **X6**。
3. 拔出 U 盘，清理 U 盘上的临时凭据。如果选择蓝牙配对，可在 App 点「通过蓝牙配对」，再到 iPhone Impo 的 Settings → Gadgets 添加电视显示的设备。能否使用这条路线取决于 X6 的蓝牙外设模式和系统权限。

## 6. 怎样算完成

| 检查 | 通过条件 |
| --- | --- |
| 安装 | 记录 X6 的 Android 版本/API、ABI、安装方式、APK 哈希，电视能打开应用。无法读取的项目标为待核实 |
| 真实指令 | 保持 App 在前台，在 iPhone 的 **X6 设备对话** 发“请在电视上显示：第一幕 731”。改成另一个当场选的数字再发一次。两次都核对电视显示的完整原文 |
| 绘制回执 | 原型应在前台绘制完成后回传成功。能取得真实协议事件时核对同一请求 ID 的 `link.invoke` 和 `link.result`。只有电视照片时，报告“电视显示已核实，原始协议回执未采集” |
| 身份与独立运行 | 退出再打开应用，同一台 X6 恢复连接。断开 ADB、拔掉 U 盘，让 Mac 关机后，从 iPhone 再发一个新数字并核对电视。保留 X6 的独立供电和网络 |

当前源码包来自上次交付的原型。开发时可额外复测快速退出/返回：若 `Gadget.stop` 刚好遇到已关闭的 asyncio 循环，需确认退出回调不会抛错。真实账号里的设备操作均只针对本次 X6。

## 7. 可直接发给 Mac 上 Codex 的提示词

> 打开解压后的 `x6` 目录，先读 `X6-CODEX.md`、`README.md` 和构建脚本，直接完成 X6 电视屏幕 App 的开发、签名构建、安装和真实 Impo 联调。先复跑离线测试，检查本机 SDK、JDK 和 Python，修复可复现的构建或兼容问题，产出可以放进 U 盘的 APK，给出路径、哈希与签名校验结果。若 Mac 已授权连接目标 X6，核对序列号并按交接说明用 ADB 安装和启动。若没有调试连接，先完成 APK 和 U 盘准备，到需要我在电视上操作时，告诉我当前只需要点击哪一步。给 X6 使用独立配对身份，保持已有 Reachy 和 LS26 的授权。涉及密钥时让我在本机隐藏输入。保持原固件，按第 6 节完成实机验证，并分别汇报已证实的结果、证据、仍需现场确认的事项和具体阻塞。

## 8. 权威资料

- **显示指令及参数**。官方规范定义 `display.show_text`。X6 的中文绘制由本项目 Android 界面实现。[Impo Gadget SDK · CAPABILITIES.md](https://github.com/impoai/impo-gadget-sdk/blob/90d1fbd5939f00eadd3f867d9cf7c15f779a7065/CAPABILITIES.md)
- **设备如何上线、接收指令并回执**。重点看配对、Noise 连接、注册和指令结果。[Impo Gadget SDK · ARCHITECTURE.md](https://github.com/impoai/impo-gadget-sdk/blob/90d1fbd5939f00eadd3f867d9cf7c15f779a7065/ARCHITECTURE.md)
- **独立开发设备配对**。官方说明区分开发者密钥与设备令牌，配套 CLI 定义了 `pair`、输出文件和 `--request-id`。[开发者工具说明](https://github.com/impoai/impo-developer-skills/blob/8577fb75388273fe3b954f8933923efce7737912/README.md) · [配对工具源码](https://github.com/impoai/impo-developer-skills/blob/8577fb75388273fe3b954f8933923efce7737912/skills/impo-gadget-developer/scripts/impo.py) · [开发者密钥入口](https://impo.ai/developers/keys)
- **APK 安装和调试**。依据 Google 文档核对未知来源授权、ADB 定向安装、设备授权及 APK 签名。[允许外部来源安装](https://developer.android.com/distribute/marketing-tools/alternative-distribution) · [ADB 中文文档](https://developer.android.com/tools/adb?hl=zh-cn) · [连接硬件设备](https://developer.android.com/studio/run/device?hl=zh-cn) · [apksigner](https://developer.android.com/tools/apksigner)
- **Android 内嵌 Python 的构建约束**。遇到构建插件、Python 版本或 ABI 问题时按工程锁定的版本查阅。[Chaquopy 15.0 Android 文档](https://chaquo.com/chaquopy/doc/15.0/android.html)
