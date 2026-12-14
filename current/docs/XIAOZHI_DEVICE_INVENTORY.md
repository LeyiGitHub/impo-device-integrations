# 小智设备硬件与原固件盘点

2026-11-03，Asia/Shanghai。现场 USB/ROM/启动日志读取；不以照片识别板型。任务附件只作为参考，实际执行范围以用户本次请求为准。

## 已读取的工程与源码

- 本工程及上级路径未发现适用的 `AGENTS.md`；已读 `README.md`、`CURRENT_STATUS.md`、`LS26_NETWORK.md`、`ACK_RETRY_20261103.md`。
- 已读现有 `impo_devices/config.py`、`account_pairing.py`、`runtime.py` 和 `turns.py`：现有 Python provider 是 LS26/手机路径，不是 ESP32 主语音路径。本设备不加入其运行配置、不使用其 pairing、不改其持久账本。
- 官方 SDK 完整隔离检出：`impoai/impo-gadget-sdk@f554294432dc0af7c5aadbbfa916e5b212f5503c`；当日远端 HEAD 同值。工程原 `vendor/impo_gadget_sdk` 保持不变。
- 已读 SDK 根 `README.md`、`ARCHITECTURE.md`、`CAPABILITIES.md`，`esp32/README.md`、`esp32/AGENTS.md`、`esp32/devices/AGENTS.md`、`esp32/components/impo/boards/README.md`；检查 `impo_board.h`、Kconfig/CMake/component manifest、板级参考、`impo_audio.c`、`impo_chat_session.cpp`、`impo_chat_link.c`、`impo_commands.c`、分区表及构建工具。
- 本地板级参考：`/Users/wyg/工程/lifelikecloud/xiaozhi-esp32-customized`，commit `5f250ec61465175bc8e91e795d15e52c12f0561f`，读取时工作树干净。仅使用匹配 SKU 的引脚、初始化与音频格式事实，未修改该目录。**该 commit 不是已确认的当前固件来源**。
- 官方开发者流程：工程私有 tooling 中的 `impo-developer-skills@8577fb75388273fe3b954f8933923efce7737912`，已读技能、manifest 参考及 Python helper。与 SDK 根 README 一致：Impo 无须 `mgst_` SDK token；ESP32 的 device tokens 来自本人手机配对。

## 实物证据

| 项目 | 当前核验结果 | 证据与限制 |
| --- | --- | --- |
| 固件板型 SKU | `xingzhi-cube-1.54tft-ml307` | 两条现场 Board 启动日志；不是外壳推测 |
| 商用厂商/产品名、PCB 修订号 | 尚未从实物标记确认 | 固件名可称 Xingzhi/星智 Cube；不把它写成已确认的厂商铭牌或 PCB 版本，用户已回复“无标记”，无法从铭牌补充 |
| 芯片 | ESP32-S3 QFN56 rev 0.2，240 MHz，40 MHz 晶振 | esptool 5.1.0 ROM 读取 |
| Flash | 16 MiB，Winbond，JEDEC `ef:4018`，quad/3.3 V | ROM flash-id；原固件启动使用 QIO，移植暂用较保守的 DIO |
| PSRAM | 8 MiB AP，octal、80 MHz | ROM embedded PSRAM 与启动 `octal_psram`/`Found 8MB` 相互印证 |
| USB | Espressif `303a:1001`，USB Serial/JTAG | 本次 `/dev/cu.usbmodem1101`；端口名会变，硬件 MAC 私存并用于刷写前比对 |
| 原固件 | project `xiaozhi`，2.5.3，2026-10-22 19:14:16，ESP-IDF v6.1 | 启动日志与备份 ota_0 app descriptor 一致；源码 commit 未知 |
| 原固件网络 | 本次启动选择 ML307，成功注册蜂窝网络；固件跳过 Xiaozhi OTA discovery，使用 native Xiaowei backend | 不是已验证 Wi-Fi 联网。移植目标仅用 ESP32 自身 Wi-Fi，未改原固件网络设置 |
| 显示 | 匹配 SKU 源码定义 ST7789、SPI3、240×240、无触摸路径 | 启动 LCD/LVGL 成功；面板具体料号/可视方向尚待 Impo 固件现场检查 |
| 音频 | 原镜像反汇编进一步确认实际音频引脚/时钟；匹配 SKU 使用 `NoAudioCodecSimplex`，麦克风与扬声器各一个 I²S 控制器，32-bit mono LEFT | 启动显示 Simplex channels created，原固件采音统计有非零 RMS。它不证明 Impo 采音已通；mic/amp/扬声器具体器件及阻抗未核实，不声称 ES8311/ES7210 |
| 按键 | 源码为 BOOT=GPIO0、Vol+=40、Vol−=39 | 尚未让用户在 Impo 上做逐键听测/显示验收 |
| 电源 | 源码 GPIO21 维持电源，GPIO38 充电输入，ADC1_CH6 电池采样 | 电池容量/电源额定值未核实；首期不申报电量能力，独立 USB 电源供电待验收 |
| Secure Boot / Flash Encryption | 均 Disabled，SPI_BOOT_CRYPT_CNT=0 | 只读 security-info；未写 eFuse |
| 下载/恢复入口 | ROM 自动下载、读取、复位已实际工作；完整备份通过 ROM digest 校验 | 已单次写入本板 Impo 固件并经各段 hash 校验，恢复写入本身未演练；不猜测实体 RESET/BOOT 的位置 |

## Impo 首次实机启动

已从精确 MAC 重新核验并单次写入 `cube154-0.1.0-01`，4 段写入 hash 全部通过。`impo-boot-01.log` 显示 impo-gadget0.1.0、IDF6.0.1、8 MiB octal PSRAM、240×240 UI 和 16 kHz 音频初始化成功，BLE 广播 `ImpoGadget-BA26F4`，node `homelink-ba26f4`。实际 I²S 自检采样得到非零麦克风数据（L/R 为同一物理麦复制槽，非双麦），DMA 速率约16 kHz；不能据此认定语义采音、真实出声、音质或语音闭环通过。本人 iPhone 已从 Gadgets→添加完成独立配对和自身 Wi-Fi，正确 Custom 产品，屏幕实际显示用户确认正常；目前为0.1.2，真实health通过，但声音/完整语音仍未通过。

## 匹配 SKU 源码引脚

引脚来自上述本地 commit 的 `main/boards/xingzhi-cube-1.54tft-ml307/config.h` 和板级 `.cc`，并有实机 SKU、屏幕初始化和 Simplex 音频日志支持。尚未通过拆机或原理图核实器件型号。

| 子系统 | GPIO / 格式 |
| --- | --- |
| LCD SPI3 | MOSI 10、SCLK 9、DC 8、CS 14、RESET 18、背光 13；原源码 SPI mode 3、RGB、invert=true、无镜像/偏移 |
| MIC，I2S1 RX | BCLK 5、WS 4、DIN 6；32-bit mono LEFT，16 kHz |
| SPK，I2S0 TX | BCLK 15、WS 16、DOUT 7；32-bit mono LEFT；原固件输出 24 kHz，Impo 板侧按官方音频层使用 16 kHz，保持帧时长后由官方语音层转换 |
| 电源维持 | GPIO21 高电平保持；关机低电平后 deep sleep |
| ML307 | RX 11、TX 12；本次 Wi-Fi 移植不驱动这两根线，不注册蜂窝能力 |

## 原分区与备份

### 2026-11-05 4G 恢复可行性复核

用户询问保留Impo时能否重新开放4G。再次核对原启动日志：检测到 `ML307R-DL-MBRH0S01`、读取SIM信息并记录Network connected，属于11月3日原固件证据，不代表当前SIM套餐或4G公网可用。精确SKU源码仍为 `5f250ec61465175bc8e91e795d15e52c12f0561f`，使用GPIO12 TX/GPIO11 RX及921600波特率的AtModem检测，原网络抽象是NetworkInterface/专用HTTP、TCP和WebSocket客户端。对应组件依赖 `78/esp-ml307 ~3.6.5`；[作者发布的3.6.5接口说明](https://components.espressif.com/components/78/esp-ml307/versions/3.6.5/readme)确认这些API。

当前Impo0.1.5板级未驱动GPIO11/12，构建未启用LWIP PPP，app多处以wifi_mgr_is_connected作为连接前提，HTTPS/Noise使用esp_http_client/esp_tls。缺少ML307到该网络栈的接入，不能只切菜单或打开PPP配置就宣称4G恢复；模块该固件的PPP/其他IP承载能力尚未验证。可选择验证兼容的IP承载后复用Impo传输，或适配专用AT传输；须保留TLS证书校验、Noise帧、分块上传、下载和取消语义，不引入小智原智能体或新ASR/TTS。尚未选择/实现其中承载路线，不声称成本或成功率。

完整原镜像仍为16777216字节，重新计算SHA256与原记录 `11acb7068fcd7d70ae6b6df3e4866fe5a525e83a5031800d3e9123da275de513` 一致。本轮仅源码、日志和备份检查，未刷机、未控制模块、未修改SIM/APN/运营商套餐。保留Impo的4G恢复仍需模块/SIM/信号/注册/IP/HTTPS/Noise/真实语音逐项实测；当前USB控制台不提供模块AT透传，尚不能只靠现有固件确认SIM余额或注册现状。

现场分区表位于 `0x8000`，已从实际 Flash 解析，与参考 16 MiB 分区布局一致：

| 分区 | Offset | Size |
| --- | --- | --- |
| nvs | 0x9000 | 0x4000 |
| otadata | 0xd000 | 0x2000 |
| phy_init | 0xf000 | 0x1000 |
| ota_0（当前运行） | 0x20000 | 0x3f0000 |
| ota_1 | 0x410000 | 0x3f0000 |
| assets | 0x800000 | 0x800000 |

原始目标 NVS 区域 `0x11000–0x1d000` 在备份中全为 0xff；这不等于后续刷写自动保留原小智配置。

原始备份 `.impo-devices/xiaozhi/evidence/original-flash-03.bin`，16,777,216 bytes，SHA256：

`11acb7068fcd7d70ae6b6df3e4866fe5a525e83a5031800d3e9123da275de513`

`backup-verify-01.log` 记录 ROM `verify-flash` digest matched。备份、NVS、完整日志包含设备/网络信息，只留在 Git 忽略的 0700 私有目录，文件 0600；不提交、上传或在聊天输出凭据。各分区 SHA256 和完整 app descriptor 在同目录 `backup-manifest.json`。

初次 stub/460800 读取中断，没有产生有效完整备份；ROM/115200 先读 64 KiB 成功，再整片读成功，耗时 376.9 秒。失败日志保留，未用失败结果作为恢复依据。

## 路线决定

选择 **A：官方 ESP32 SDK + 本板最小适配，直接连 Impo**。理由：实机 S3/16 MiB/8 MiB octal 满足 full UI/语音所需资源；已有准确 SKU 的参考引脚与音频格式；已取得并核验完整可恢复镜像。官方尚无精确的 1.54 ML307 board，不能刷 VN 1.83、AIPI 或其他相近板型。

B 未实施，也未把当前小智/Xiaowei WebSocket 视为 Impo 协议。当前没有因 A 不可行而切 B 的证据，未进一步核查 B 的 websocket/MCP 文档；不声称已检查它们。主链路不增加 ASR/TTS 服务，不依赖 Mac 常驻桥接。

官方参考：[SDK](https://github.com/impoai/impo-gadget-sdk/tree/f554294432dc0af7c5aadbbfa916e5b212f5503c)、[架构](https://github.com/impoai/impo-gadget-sdk/blob/f554294432dc0af7c5aadbbfa916e5b212f5503c/ARCHITECTURE.md)、[能力合同](https://github.com/impoai/impo-gadget-sdk/blob/f554294432dc0af7c5aadbbfa916e5b212f5503c/CAPABILITIES.md)。

## 原镜像音频配置独立复核

因原固件用户确认能正常出声，而 Impo 无声，进一步检查了备份中的实际机器码，未把不匹配的本地2.2.6 ELF当依据。字符串 `Simplex channels created` 的引用定位到构造函数0x42015310，再定位 GetAudioCodec 调用0x4202b6c7：传入 input16000/output24000、SPK BCLK15/WS16/DOUT7、MIC BCLK5/WS4/DIN6；构造中的slot_mode1、slot_mask1、ws_width32、bit_shift/left_align=true与参考源码相符。证据 `original-i2s-disassembly-evidence-02.json` 和私有反汇编保留。该复核确认原程序实际配置，仍不提供 PCB 修订、功放料号或引脚上的实测波形。

### 2026-11-06 当前设备已恢复原固件

用户要求回到接入前状态，原始完整16MiB快照已写回且整片ROM校验通过；原xiaozhi/AFE/采音任务启动日志已取得。恢复前Impo0.1.8全量备份保留。原服务联网与实际听音待现场确认，详见[恢复记录](XIAOZHI_ORIGINAL_RESTORE.md)。上述Impo进度为历史，不代表当前仍运行Impo。
