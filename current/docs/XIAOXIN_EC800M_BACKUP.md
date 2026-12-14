# 小新 EC800M 刷前备份检查

2026-12-10 更新：用户已明确授权，如果无法读回备份，可以继续刷机；同事表示持有原版固件，但暂时无法提供。**随后已通过新找到的官方 Mac ASR 工具，独立读回两份主控 8 MB NOR，逐字节一致，并重新启动到原 A02 固件。** 完整读回所有独立芯片仍未完成，主控恢复尚未在硬件上测试。

## 2026-12-11 刷后验证

已在原 A02 上刷入配置入口补丁，仅写入三个 customer_app 的 4 KB 扇区及原布局 ptable。三次独立刷后 8 MB 读回一致，应用与分区表匹配预期；校验记录见 `outputs/xiaoxin-20261210/flash-verification.json`。中间原生重启产生的 NV/启动记录变化已单独记录，没有将整片与较早快照不一致误报为完全一致。

原生启动、语音和屏幕已由用户确认正常。回滚扇区包已生成并离线验证，尚未实机回滚；不能据此声称恢复路径完成验收。原始备份继续保留。正常重启 `AT+CFUN=1,1` 已实测，不再需要为模式切换进入 ROM。下载工具使用 `-q -r` 时出现过复位未完成的情况，应等待 USB 正常枚举并核对 ATI，不能只看 SUCCEEDED。

## 最新成功记录（替代下文早期失败结论）

- 官方资源目录的公开接口找到了 `QPYcom_MAC_OS_BETA0008.zip`，其中 `adownload`、`libaboot.dylib` 为可运行的原生 arm64 Mac 工具；另取得公开 M 系列 RTC C SDK 的部分头文件、库和 RAM loader。
- `arelease --upload-only` 生成读回包；逐项检查命令为 require、progress、call、partition、upload，无 flash、erase、fuse、upgrade 命令。call 加载到 RAM，partition 设置本次 RAM loader 参数，没有写入 Flash 分区表。loader 日志记录了 NOR 状态初始化，不声称过程中没有任何寄存器访问。
- 本机从 USB AT 接口进入 ROM 下载模式，ROM 枚举 `2ecc:3004`，USB 位置与目标设备一致；另一台 VoiceAssistant 未操作。
- 识别存储为 `XM25QU64C`，独立读回两次，各 **8,388,608 字节**，SHA256 均为 `b98b396fd7376349d5087584f24858f0bda35f25fefba10cf3b069fda2062311`；两次下载引擎均报告 SUCCEEDED。
- 第二次读回完成后执行重启，USB AT 再次读得 `EC800MCNNR01A02SV01_DTN`。
- 保存：`/Users/wyg/Documents/Xiaoxin-Backups/20261210-aboot-readback/`；同机第二份：`.impo-devices/xiaoxin/aboot-readback-20261210/`，复制后校验一致。包含原始镜像、提取的原应用、原始分区表、工具日志和收据，私有目录与文件权限为 0700/0600。
- 覆盖 EC800M 主控 NOR，包括应用、平台和主控内 NV；不覆盖板上独立配置 Flash、FGM840R 或唤醒芯片。原厂刷机 ZIP 仍未收到，读回镜像也尚未通过硬件恢复试验。
- 实际分区表定位到 customer_app 起点 `0x512000`、大小 `0x1c2000`、XIP 地址 `0x80512000`。当前应用 8 字节头的长度和逐 32 位字 XOR 校验已复算匹配；不能用公开 RTC SDK 的默认 `0x805d7000` 布局覆盖本机。

以下保留先前只读 AT / 被动 DIAG 失败经过，均发生在此次成功读回之前。

## 已完成的现场只读采集

- 目标 USB：`2c7c:6002`，AT 接口 3；工具要求系统中恰好一个匹配接口，避免碰到同时连接的其他设备。
- 型号：`EC800MCN_LE`。
- 平台：`LTE01R06A17_C_SDK_A`。
- 客户固件：`EC800MCNNR01A02SV01_DTN`，子版本 `V03`。
- 独立 Wi-Fi 模组：`FGM840RWR01A01S_DTN`，由实机 `AT+WIFIVERTEST` 查询；不把主控 `AT+QGMR` 当 Wi-Fi 版本。
- 当前音量：70，只查询，没有更改。
- 当前 ATI 做了两次独立读取，内容一致；这只能核对版本，不能代替镜像两次读回。
- 设备标识、USB 枚举、逐条原始响应、采集工具源码及二进制已保存；包含设备标识的文件只放在私有目录。

保存位置：

1. `/Users/wyg/Documents/Xiaoxin-Backups/20261210-170933-EC800M`
2. `/Users/wyg/Documents/ChatGPT/Impo/.impo-devices/xiaoxin/preflash-baseline-20261210-170933`

两份均位于同一台 Mac，不能当作异机/异地备份。目录中明确标记 `NOT_A_FIRMWARE_BACKUP.txt`，并保存逐文件 SHA256；这些校验只保证已保存记录的完整性。

## 实际失败的读出入口

以下查询在当前 A02 实机均返回 `ERROR`：

```text
AT+QFLDS
AT+QFLST="*"
AT+QFDWL=?
AT+QFOPEN=?
AT+QFREAD=?
AT+CLAC
```

因此不能沿用其他移远型号的文件 AT 教程来声称已经导出本机固件。即使 UFS 文件接口可用，也不能默认覆盖 bootloader、应用、分区、NV 和外置 SPI 配置。

采集工具 `scripts/xiaoxin_usb_readonly.c` 仅允许固定的读取/能力查询命令。已实际验证 `AT+QDOWNLOAD=1`、重启、文件删除、音量修改四种命令会在打开 USB 前被拒绝。本轮未进入下载模式、重启、刷写、擦除、恢复出厂或变更配网。

## 备份工具调查

- 已检查源仓库完整 Git 历史、Releases 与文档：未找到原机 A02 镜像或恢复 ZIP。文档提及的 A01 买家资料包未包含在仓库中，且不能当作 A02 的当前固件。
- 移远官方软件资源中心公开目录中找到 ASR 平台 `QFirmwareUpgrade_A_Linux_Android` 和 QFlash；其描述是升级工具，尚未证明支持 EC800M 当前固件的完整只读回读。工具的“升级/下载”不等于“从设备备份”。
- ASR 工具下载 URL 入口返回 `10102: Resource not found or access denied`。没有取得并验证相应工具包，不绕过访问控制，也不把工具目录存在当作已备份。
- CATStudio 文档主要描述运行日志和崩溃 dump；内存 dump 不等于完整非易失固件备份，不为备份去主动制造崩溃或关闭看门狗。
- 检索中出现的 EC200A/ASR1803 的 SWDownloader/WTPTP Upload 讨论属于不同平台且未给出已验证成功方法，不能照搬其 Flash 容量、地址、loader 或命令到 ASR1606/EC800M。

参考：[移远软件资源中心](https://toolhub.quectel.com/)、[原仓库烧录与恢复说明](https://github.com/YuKeeH99/leyy-xxyy/blob/main/docs/flashing.md)、[ASR 下载协议说明](https://docs.quectel.com/en/QuecPython/QuecPython/Application_guide/firmware-upgrade/firmware-burning.html)、[ASR 日志工具说明](https://python.quectel.com/doc/quecpython/Application_guide/en/dev-tools/LogTool/ASR.html)。

## 需要实际取得的备份内容

1. 主控程序、bootloader、分区布局、射频/平台镜像和设备专属 NV/校准区的覆盖证明；不预设本机 Flash 容量和地址。
2. 当前产品配置/绑定信息所在存储。公开 A01 中 EasyFlash 使用外置 SPI NOR，故仅主控应用镜像不一定保留配网等状态；A02 的实际布局另验。
3. 外置资源及独立模组的版本/恢复策略。只改主控应用时不更新 FGM840R 或唤醒芯片，但恢复边界仍需写清。
4. 匹配设备与布局的回写工具、镜像格式、读回与恢复步骤。普通原始 Flash 二进制不自动等于 QFlash 可接受的原厂 ZIP。

## 后续备份建议与当前刷入条件

取得经确认的只读导出方法后，先读两份镜像并保存大小、地址范围、SHA256、工具/loader 版本与设备身份。静态固件区应一致；活动文件系统/NV 如果会变化，应按工具支持的静止状态或分区分类验证，不能只凭整片文件大小判断。

随后确认恢复覆盖本机 A02，并保留设备专属校准/配置；必要时在备用硬件验证回写流程。原机上的破坏性“试恢复”不用于证明首次备份安全。

当前结果：`firmware_backup_complete=false`、`backup_required_before_flash=false`、`user_authorized_flash_without_readback=true`。不再因没有读回备份阻止后续工作。目前尚无新应用镜像、匹配 SDK 和可用下载工具，因此 `flash_ready=false`；这与用户是否同意刷机分开记录。

## 第二轮现场读回尝试

用户要求继续寻找方法后，新增核查 ASR 原生 Flash 读取命令及 DIAG 被动输入：

- 参考 [ASR 平台研究记录](https://github.com/Newchana/asr-mifi-id-tool/blob/main/docs/tech-notes.md)，只提取其只读 `AT*READFLASH` 方法，不执行工厂模式、关闭写保护、标识改写等流程。该记录验证的是其他 ASR 固件，不自动适用于当前 EC800M。
- 当前 A02 实机 `AT+FLASHBP?`、`AT*READFLASH=?`、`AT*READFLASH=0,16` 均明确返回 `ERROR`。没有读出 16 字节 Flash 数据。
- 在 USB DIAG 接口 2 只读监听 15 秒，主机未发送任何 DIAG 协议指令，实际收到 0 字节。此结果仅说明当前没有被动数据，不能据此断言 DIAG 不支持带请求的读回；目前仍缺匹配协议/loader 的证据。
- 新查询前后 ATI 响应完全一致。所有查询及 DIAG 结果保存在 `/Users/wyg/Documents/Xiaoxin-Backups/20261210-172055-readflash-probe`。
- 用户确认暂时没有移远账号、卖家或 FAE 渠道。官方受限工具尚无法下载验证。

这些新增测试没有取得固件镜像。随后用户取消了完整读回备份的强制要求，按本文开头的最新授权推进。后续如补做硬件只读导出，需要先识别主控实际存储封装、供电电压、接线与读保护；公开板卡另有外置 SPI 配置 Flash，不能误将它的内容当作 EC800M 全部固件。尚未确认当前硬件可以通过外置夹具直接读取。
