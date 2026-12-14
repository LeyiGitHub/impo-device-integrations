# 小新公开固件资料独立核查

核查日期：2026-12-10（Asia/Shanghai）。用途：供主会话当前 EC800M → IMPO 工作参考。本文没有修改或替代主会话方案。

## 结论

1. 同事所述 main 提交属实：`3b954b9f3f1584b9b5b1fcb020ec1343f2483069`。公开 Release 确有 ESP32-S3 OTA 应用、合并恢复镜像，以及 EC800M **A01SV08 原版整包**。五个附件全部下载成功，逐个 SHA256 与 GitHub API digest 一致，三个二进制资产还与各自 `SHA256SUMS.txt` 一致。
2. 两个 Release 标签都指向 `72bf48e75f1f63e492a33cc278c18ef59c2c2244`，早于 main 的构建修复。Release 标签、当前源码、发布二进制之间不能视为已证明可重复构建的一一对应关系。
3. 对当前 A02 最有价值的是 **A01 源码提供的协议、状态机、显示入口、链接布局和一个可比对原版应用**。它没有补齐 A02 源码或精确 SDK。ESP32-S3 二进制不能用于 EC800M，也不能用于 FGM840R。
4. 对现有离线备份做了独立只读对比：A01/A02 分区地址和容量一致，仅已解析分区记录中的 APP `image_size` 不同；但 APP、CP、证书和客户文件系统的对应内容不同。A01 整包有多分区写入、擦除命令，**不是保留 A02 的恢复方式**。
5. 保留 A02、仅处理连接入口并让外部网关适配原协议，在材料层面无需先降到 A01。新资料增强这条路线的分析依据，但没有证明补丁安全、A02 ABI 兼容、实际联网、声音或显示已验收。本会话未生成或实施补丁。

公开来源：[仓库](https://github.com/YuKeeH99/xiaoxin)、[固定 main 提交](https://github.com/YuKeeH99/xiaoxin/commit/3b954b9f3f1584b9b5b1fcb020ec1343f2483069)、[Release 列表](https://github.com/YuKeeH99/xiaoxin/releases)。

## 范围与证据等级

- **本次独立验证**：Git refs/历史、源码和配置阅读、全部公开附件下载校验、ZIP CRC/条目/命令检查、ESP 镜像内部校验/分区解析、已存在 A02 主 NOR 文件的离线对比。
- **发布者记录**：历史 Windows 构建、286 产品函数、恢复变体 QFlash PASS，以及同事实测新构建成功。公开文字存在，不能当成本次复现结果。
- **本次未验证**：完整 ESP-IDF 构建、QuecOpen 应用链接/整机打包、A02 功能差异根因、任何硬件刷入/恢复/语音/显示/配网验收；同事本机未公开文件及差分包的实际内容。
- 严格没有打开 USB/串口，没有重启、刷写、控制硬件，没有修改 `leyy-xxyy`、`leyy-xxesp` 或主线代码/配置，没有创建产品或配对，没有向外部同事发送消息。仅新增本文和独立参考目录内的资料/审计文件。

主会话提供的实机身份为 `EC800MCN_LE`、`LTE01R06A17_C_SDK_A`、`EC800MCNNR01A02SV01_DTN`；Wi-Fi 为 `FGM840RWR01A01S_DTN`。本次不重新向设备查询。离线读取已有两份 NOR，均为 8,388,608 字节，重新计算 SHA256 均为 `b98b396fd7376349d5087584f24858f0bda35f25fefba10cf3b069fda2062311`，且逐字节一致。主控备份不覆盖 FGM840R 等独立芯片，也不代表恢复已实测。

本地背景依据：[备份记录](XIAOXIN_EC800M_BACKUP.md)。旧实施文档包含“尚未备份”等历史状态，不能覆盖备份记录开头的新结果。

## 仓库、提交及发布对应关系

| 项目 | 本次核查结果 |
| --- | --- |
| main | `3b954b9f3f1584b9b5b1fcb020ec1343f2483069`，提交时间 2026-12-10 18:20:45 +08:00 |
| Git 历史 | 共 10 个提交；最初公开快照 `39c618b` |
| 两个 tag | `esp32-s3-v2.0.4`、`ec800m-a01sv08` 均解析为 `72bf48e75f1f63e492a33cc278c18ef59c2c2244` |
| 发布时间 | EC800M 17:59:18、ESP32-S3 17:59:33，均为 2026-12-10 +08:00 |
| GitHub 附件数 | ESP32 实际上传 3 个，EC800M 实际上传 2 个；网页 Assets 5/4 还包括自动源码归档 |
| tag 后的关键改动 | 语言头文件生成依赖和 IDF Python 修正；保存三个 managed component 补丁；LVGL/codec 精确约束及 lock 更新；EC800M 集成脚本 executable 位及说明更新 |
| EC800M 产品代码 | `git diff 72bf48e HEAD` 未见 `ec800m/venus` 或链接脚本内容变化；主要是文档和脚本执行位 |

根 README 声明两套上游快照为 `leyy-xxesp@dbd673f` 和 `leyy-xxyy@0e8af26`。本次确认该来源声明存在，未对两个上游快照做完整文件级溯源，因此不把声明扩展为二进制可重复构建证明。[固定 README](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/README.md)

## 下载与校验清单

下载保存在 `/Users/wyg/工程/leyy-xiaoxin/release-reference/<tag>/`。

| Release / 附件 | 字节数 | 本地 SHA256 |
| --- | ---: | --- |
| ESP32 `xiaozhi.bin` | 4,906,544 | `2231fc881ca3dc66506cdcdf022afc2a49301b02be4d13a55414909edfb55149` |
| ESP32 `meijing-xinsi-2.0.4-merged.bin` | 5,955,120 | `702d20d78731bd9d28be7ec52e736421ab9a1b959dbc10c2e07a538b197a2329` |
| ESP32 `SHA256SUMS.txt` | 175 | `9798574b16b73b31510bafc61afa8a7c3125b2fbe2b1e30f07fe23832ba52cdd` |
| EC800M `EC800MCNNR01A01SV08_DTN.zip` | 11,663,544 | `cbaf6707765a2864b91504f99d9198375b4dc2bd3b7b7dc81f29117dae5d834e` |
| EC800M `SHA256SUMS.txt` | 94 | `5ac6629dbddeaead45cd7773b723b0289e5f5b80aff5e2da788e4da69a8e2846` |

来源：[ESP32 发布页](https://github.com/YuKeeH99/xiaoxin/releases/tag/esp32-s3-v2.0.4)、[EC800M 发布页](https://github.com/YuKeeH99/xiaoxin/releases/tag/ec800m-a01sv08)、[GitHub Releases API](https://api.github.com/repos/YuKeeH99/xiaoxin/releases)。哈希一致证明下载内容符合当前发布清单，不是厂商签名或兼容性证明。自动生成的源码 ZIP/tar.gz 未另下载，源码通过独立 git clone 检查。

## ESP32-S3：镜像、分区和构建要求

使用独立 Python 环境中的 `esptool 4.14.0 image_info`，只读文件，未指定或打开端口。

- 应用头：Chip ID 9（ESP32-S3），16 MB Flash、DIO、80 MHz，6 段；项目 `xiaozhi`，应用版本 `2.0.4`，ESP-IDF `v5.5.1`；内部 checksum 与 validation SHA256 均 valid。
- 合并镜像起点为有效 ESP32-S3 bootloader，内部 checksum/hash valid；`0x100000` 开始直至文件末尾与独立 `xiaozhi.bin` **逐字节相等**。
- `0x8000` 分区表 MD5 valid，与仓库 `partitions/v1/16m.csv` 的六个条目一致：

| 分区 | 起点 | 大小 |
| --- | --- | --- |
| nvs | `0x9000` | `0x4000` |
| otadata | `0xd000` | `0x2000` |
| phy_init | `0xf000` | `0x1000` |
| model | `0x10000` | `0xf0000` |
| ota_0 | `0x100000` | `0x600000` |
| ota_1 | `0x700000` | `0x600000` |

合并文件不足 16 MB，终止于首个 APP 末尾；它是按地址合并的恢复文件，不是读回的 16 MB 整片备份。模型起点有数据，但没有独立模型发布资产可作同批哈希对照。otadata 起始内容为擦除值，不应把“合并 OTA 初始数据”理解为含有已激活设备状态。

**追溯边界**：镜像内应用编译时间为 `Nov 10 2026 12:25:41`，bootloader 为 `Nov 10 2026 00:17:29`；与 12 月 10 日发布不同。可能来自旧构建或构建时钟/时间设置，仅凭元数据不能判定原因。发布页没有提供 ELF、map、完整构建日志或可验证的源码到二进制证明；不能认定当前 main 重编译会得到同一哈希。

当前 main 构建材料：ESP-IDF 5.5.1、Component Manager 2.5.3；`sdkconfig` 选择 ESP32-S3、`CONFIG_BOARD_TYPE_MEIJING_XINSI=y`、上述 16 MB 分区。manifest 明确钉住 `lvgl/lvgl ==9.2.2` 和 `esp_codec_dev ==1.3.6`，lock target 是 `esp32s3`，IDF 5.5.1。其余依赖仍有范围约束，干净构建须保留 lock；“所有依赖都在 manifest 精确锁死”不成立。

文档流程为在 `esp32-s3/` 执行 `idf.py reconfigure`，再 `git apply --check patches/local-component-changes.patch`、`git apply patches/local-component-changes.patch`、`idf.py build`。补丁分别扩大 ML307 WebSocket buffer（2048→8192）、开放声波配网所需 Wi-Fi AP 方法、在 LCD 同步提交失败时通知 LVGL flush ready；语言头文件还修正了构建先后依赖及 Python 解释器。

本次检查了配置、lock、补丁内容及 CMake 改动，没有下载约 470 MB IDF 组件或安装完整 Xtensa 工具链进行重编译。OTA 应使用纯 APP；合并镜像是另一用途。该板 USB 仅供电的说法来自板级文档，未现场检查。[构建说明](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/esp32-s3/docs/board/build.md)、[组件补丁](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/esp32-s3/patches/local-component-changes.patch)、[分区文件](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/esp32-s3/partitions/v1/16m.csv)

## EC800M：公开整包的实际内容

ZIP 完整性 `testzip() = None`，根目录恰好 18 文件：

```text
ReliableData.bin  bootloader.ubi  cp.bin           customer_app.bin
customer_fs.bin   download.json   dsp.bin          firmware.bin
flasher.img       flashinfo.bin   fota.json        fwcerts.bin
logo.bin          partition.bin   preboot.img      rf.bin
system.img        updater.bin
```

`download.json` 有 RAM 加载 preboot/flasher、分区配置，随后写入 ptable、fwcerts、rd、cp、dsp、rfbin、logo、updater、customer_app、bootloader、customer_fs；另有 bootloader、fota_param、erase_rd 擦除，以及标记 `productionOnly` 的 factory_a/factory_b 擦除。是否执行 productionOnly 取决于工具模式，未硬件验证。文件不是“只写 APP”的包，替换其中 APP 也不会自动消除其他分区写入。`fota.json` 指向 `system.img`，不等于公开了一份适配当前 A02 的 APP-only OTA。

原版 APP 是 1,157,644 字节；前 8 字节为长度 `1,157,636`、逐 32 位字 XOR `0x50175a0f`，复算匹配。APP SHA256 为 `d8d77c248acb866bf0698790c916124993b1c352b0e6ff6ec7c284525b11b525`。APP 与 CP 均含 `EC800MCNNR01A01SV08_DTN` 版本串；不是 recovered/wakeabort。没有公开这两种变体，也没有诊断包或对应 ELF/map。

发布页称“本次发布未实机烧录”；`verified-build.md` 另称历史恢复构建曾 QFlash 100% PASS。两者对象不同，不能用历史恢复包的 PASS 证明本次原版附件在当前 A02 上可用。[烧录说明](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/docs/flashing.md)、[历史构建记录](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/docs/verified-build.md)

## A01 与当前 A02 的离线比较

只读使用现有 `/Users/wyg/Documents/Xiaoxin-Backups/20261210-aboot-readback/`，未把私有 NOR/NV 内容复制进公开参考目录。保存的比较 JSON 只有布局、大小、哈希和差异计数。

解析两份 BTPA 表的 23 个有效记录：名称、format、start、size、virtual address、depth 均一致；唯一记录字段差异为 `customer_app.image_size`：A01 `1,157,644`，A02 `1,180,540`。A01 分区文件本身长 2,188 字节；备份提取的原分区区间长 4,096 字节，不能直接用两文件全长比较推导布局不同。

两者 customer_app 都从主 NOR `0x512000` 开始，容量 `0x1c2000`，XIP `0x80512000`；与仓库 linker 的 ROM 配置一致。RAM `0x7e420000/0x100000` 只在 A01 linker 中确认，未由分区表证明 A02 运行时 RAM/ABI 一致。

A02 提取 APP：1,180,540 字节，SHA256 `bdfd9d7c057c23205053430090d2d23841c6bfa3ae1441867b344f34de838777`；8 字节头长度 `1,180,532`、XOR `0x7d6084f8`，复算匹配。比 A01 APP 大 22,896 字节，不是只改了版本号的同一镜像。

下面以 A02 备份分区地址，取**与公开文件长度相同的前缀**逐字节比较，不包含分区余量：

| 公开 A01 文件 | 比较字节数 | 与 A02 相等 | 不同字节数 |
| --- | ---: | --- | ---: |
| partition.bin | 2,188 | 否 | 7 |
| fwcerts.bin | 2,036 | 否 | 288 |
| ReliableData.bin | 32,768 | 是 | 0 |
| cp.bin | 4,661,248 | 否 | 2,326,592 |
| dsp.bin | 119,312 | 是 | 0 |
| rf.bin | 5,080 | 是 | 0 |
| logo.bin | 24,167 | 是 | 0 |
| updater.bin | 120,888 | 是 | 0 |
| customer_app.bin | 1,157,644 | 否 | 1,102,267 |
| bootloader.ubi | 86,016 | 是 | 0 |
| customer_fs.bin | 524,288 | 否 | 502,159 |

CP 对应区间还分别有 A01/A02 版本串，说明整包降级会涉及平台镜像，不能以“SDK 字符串相同”推导二进制互换。上述差异计数不等于函数或功能变化数，文件系统差异也不能全归因于代码版本，可能包含设备状态/出厂内容。没有 A02 源码、符号和受控行为对照，本次不能列出 A02 新增功能或断言某个缺陷已修复。分区相同仅减少布局不确定性。

## SDK、工具链和 FGM840R 的缺口

EC800M 工程是 ASR1606 / Cortex-R4 / ThreadX / QuecOpen C SDK 的产品层，不是 ESP-IDF 项目。公开目录没有完整 SDK、SDK 库/接口集、编译器或 QFlash。

- 应用要求匹配 `LTE01R06A17_C_SDK_A`，Windows ARM GNU GCC 9.2.1/Gnumake，XIP；`venus` 放入 SDK `ql-application/threadx/venus`，父 Makefile 加产品/LVGL/Opus/mbedTLS/log/cJSON，采用指定 linker，然后 `build.bat app clean` / `build.bat app`。
- 内核构建另外需要 ARM Compiler 5 及有效许可；仅替换产品 APP 通常无需重建 kernel/bootloader，但仍需匹配 SDK 接口库和平台 ABI。构建后的 APP 须经 SDK `crc_bin` 处理，不可把 ELF 裸段直接当 customer_app。
- 原包只能补齐原版 A01 的平台文件，不能替代 SDK，也不补齐 A02 工程。历史“79 个 C 文件逐个编译”不等于本次完整链接通过。
- 本次打开仓库指向的[官方 SDK 目录](https://developer.quectel.com/resource-download?pid=147&cid=16)，返回动态目录模板，未获得精确包直链；检索精确 SDK/客户版本号亦未得到可核验下载。软件资源中心的 web 抓取失败。**结论限于本次没有取得精确 SDK，不能宣称全网不存在或官方绝不提供。**

来源：[EC800M 构建说明](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/docs/build.md)、[集成/linker](https://github.com/YuKeeH99/xiaoxin/tree/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/integration)。

FGM840R 是另一颗模组，主控 ZIP 无其镜像或升级分区。源码是 EC800M 经板内 UART AT 请求 Wi-Fi 模组自行下载升级；不能把 Wi-Fi 固件加入当前主控 ZIP 就认为可烧。公开两个 Release 没有 FGM840R 完整镜像，也没有 `1.0.8→1.1.1` 差分附件。同事本机持有差分包一事仍是转述，未获得文件便不能校验其目标、基线、签名/哈希或升级方向。

实机 Wi-Fi 的 `FGM840RWR01A01S_DTN` 只含主版本信息，现有输入不足以确认它等于差分基线 1.0.8；源码还读取 `AT+CSUB` 子版本参与版本映射。尤其 A01 主控固件也被源码映射为 `1.0.8`，不能因数字相同混淆两颗芯片。USB 主控 `AT+QGMR` 与板内发给 FGM840R 的 `AT+QGMR` 不是同一查询对象；外部封装命令为 `AT+WIFIVERTEST`。本次未发送命令。[协议说明](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/docs/protocol.md)、[版本解析源码](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/venus/bsp/vn_board_info/vn_board_info.c)

## 对保持 A02 原对话/显示并接入 IMPO 的具体帮助

以下仅是材料评估，不是实施变更：

| 资料证据 | 对主会话的帮助 | 尚不能证明 |
| --- | --- | --- |
| APP 中原 OTA URL、注册 URL 在 A01/A02 均能找到相同文本 | 可结合 A01 源码定位 A02 的服务发现和连接路径 | 字符串引用、指针、补丁空间、证书/TLS路径和校验处理都已正确 |
| `Vn_Ota_ParseOtaJson` 解析 `websocket.url` | 服务发现与固件升级是可分别分析的字段；有机会只改变连接目标 | A02 parser 完全相同；更改响应不会触发版本/激活副作用 |
| `vn_xiaozhi.c` 的 v1 WebSocket hello、listen/abort、Opus及状态事件 | 外部网关可沿原协议对接，减少显示/音频重写范围 | 实机时序、打断、连续追问和网络重连已通过 |
| A01 默认单声道、16 kHz、60 ms 上行，hello 接收下行参数 | 提供网关协商和编解码对照基线 | A02 最终采用参数与物理播放正确 |
| `tts start/stop/sentence_start`、STT、LLM/emotion 与显示队列 | 网关按原消息语义返回，原机继续负责字幕、表情、声音处理 | A02 显示行为逐项一致，字幕长文本、二维码、动态图片均支持 |
| A01/A02 布局一致但 APP 不同 | A01 可作定位辅助，当前 A02 原镜像继续作补丁基底 | A01 函数地址、ABI或模块可直接移植 |

源码默认 OTA `https://databerrypi.com/xiaozhi/ota`，注册 `https://databerrypi.com/cmlinfra/device-register`；两者也见于 A02 APP 字符串。本次只检查文件，未调用这些服务。A01 连接头的 `Authorization: Bearer <token>` 是字面占位符；`Device-Id`/`Client-Id` 来自原设备字段。公开源码不提供真实可用的新身份或认证凭据，入口补丁与网关鉴权是否匹配仍需主线单独处理。

如只把 A01 APP 放入原 A01 整包，既替换 A02 产品逻辑又可能改写平台和文件系统；如只将 A01 APP 写入 A02 APP 分区，虽避免整机平台回退，仍会丢失 A02 应用差异且 ABI 未证实。两者都不能据此满足“保留原 A02 应用”。当前资料也没有提供原生双模式切换菜单，新增切换仍是主线功能工作。

协议定位来源：[产品状态机/显示入口](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/venus/app/src/vn_xiaozhi_app.c)、[协议编码/解码](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/venus/xiaozhi/src/vn_xiaozhi.c)、[OTA解析/注册](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/venus/xiaozhi/src/vn_xiaozhi_ota.c)。

仓库 EC800M 产品层采用个人非商业许可；这里只记录其声明，不作法律判断。若后续复制/发布衍生产品代码，须按原许可处理授权；本次阅读不等于取得商业授权。[许可原文](https://github.com/YuKeeH99/xiaoxin/blob/3b954b9f3f1584b9b5b1fcb020ec1343f2483069/ec800m/LICENSE)

## 本地复查入口

所有新增下载与辅助材料在 `/Users/wyg/工程/leyy-xiaoxin/release-reference/`：

- `xiaoxin/`：独立克隆；核查时 HEAD 为上述 main，工作树干净。
- `github-releases.json`：连接器读出的发布元数据，含实际下载 URL、API digest、发布正文。
- `verified-assets.json`、`download-verification.json`：附件大小、哈希与校验结果。
- `EC800-package-audit.json`：18 文件各自大小/哈希及下载命令。
- `A01-A02-static-comparison.json`：分区记录、镜像前缀差异、两应用头校验。
- `ESP32-merged-audit.json`、`*.image-info.txt`：分区/MD5、合并应用一致性及 esptool 输出。
- `verify_reference.py`：离线复核脚本，不含 USB/串口/联网/写回操作；只在参考目录写审计 JSON/日志。

复查命令（只读已有私有备份，不联系设备）：

```sh
/Users/wyg/工程/leyy-xiaoxin/release-reference/analysis-venv/bin/python \
  /Users/wyg/工程/leyy-xiaoxin/release-reference/verify_reference.py \
  --readback /Users/wyg/Documents/Xiaoxin-Backups/20261210-aboot-readback
```

本次返回 `PASS: public asset hashes, ZIP, ESP image inspection, merged layout, readback comparison and EC800 APP headers`。这是静态资料验证结果，不代表固件可刷、恢复可用或 IMPO 硬件接入完成。
