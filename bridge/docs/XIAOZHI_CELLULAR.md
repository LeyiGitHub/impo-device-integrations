# 小智 4G 恢复：实物核验与适配

2026-11-05，Asia/Shanghai。SIM 可用、有流量、已注册为用户提供的信息；下列另列本轮实机证据，不混同为完整 Impo 语音验收。

## 本轮已核验

- 精确 Cube MAC `30:ed:a0:ba:26:f4`，ML307R-DL-MBRH0S01，ESP UART1 TX12/RX11、921600，匹配原 SKU 源码。
- RAM 临时诊断实际读回 CPIN Ready、CEREG=1、CSQ21–24、MIPCALL context1 active=1 且有 IP。没有设置 APN、读取/输出 IMEI/ICCID、执行 SIM 或套餐操作。
- CGDATA 能力查询列出 PPP，但 `AT+CGDATA="PPP",1` 与 `ATD*99#` 在当前串口明确返回 ERROR，尚未取得 PPP 数据模式；不能把能力列表当成 PPP 可用。
- ML307 原生 TCP 成功连接 `gadgets.impo.ai:443`，首次约1.3秒，后续约0.4秒。
- 14:02 原生 TCP 上由 ESP32 执行 TLS，启用证书链和原域名验证、与当前正式SDK相同的交叉签名支持，verify_flags=0。无凭据 HEAD / 返回 HTTP404。精简诊断初版缺少交叉签名配置而校验失败，未绕过验证，补齐后复测通过。
- 所有诊断通过 `load-ram`，不写Flash/NVS/eFuse；结束时硬件复位回原0.1.5。RAM内的esp_restart不足以清除下载启动状态，runner因此明确read-mac/hard-reset返回Flash。

私有证据：`cellular-ram-probe-01.jsonl`、`cellular-ram-ppp-probe-02/03/04.jsonl`、`cellular-ram-native-probe-05.jsonl`、`cellular-ram-tls-probe-06/07/08/09.jsonl`，最后09为TLS+HTTPS通过样本。构建日志01–15包含失败和修复复测。无凭据输入或会话请求发送。

## 主路线与当前实现边界

选择 **ML307 原生 AT TCP 承载，ESP32 保留官方 TLS/HTTP/Noise/设备会话**。不继续实现 PPP；不恢复原小智智能体，不新增 ASR/TTS。原生TCP接口参考 `78/esp-ml307@39638f2a4e514e12ef5d8afc7241db5b9b394086`（3.8.1），官方SDK仍固定 f554294432dc0af7c5aadbbfa916e5b212f5503c，IDF6.0.1。

正式固件适配在独立 SDK worktree `impo-gadget-sdk-cellular`、分支 `codex/xiaozhi-cellular` 中实现，保留原Wi-Fi checkout与0.1.5恢复镜像。`firmware/xiaozhi/cellular/` 包含传输源码、URL边界、构建脚本、依赖锁和测试。

候选方案用ESP内本地回环TCP桥将SDK连接的密文转至AT TCP，桥不解密、不记录数据。SDK TLS 的 common_name/SNI 以及HTTP Host必须保持真正远端域名；只替换实际TCP拨号位置。不需要Mac桥接进程或外部新服务。HTTP重定向须保留原授权边界，未知发送结果不重发应用输入；每连接独立有界缓冲、槽位和关闭状态，晚到数据不得进入新连接。

后续测试和首次写入见下文。仍待验证：4G上的真实health、真实PTT上传/回复/播放、冷启动/断网恢复/独立供电与Mac关机验收。**4G至HTTPS已实物通过，4G至Impo完整会话/语音尚未完成。**

## 首次正式候选与失败样本

0.1.6 app SHA256 `0b1a0a5d6c0732a06c42d27620cb93f7c63a75a063623d5076feeafba739a067`、3084288字节，已仅写ota_0应用区0x20000，设备侧哈希校验通过；分区表、引导程序、NVS、eFuse均未写。最新NVS备份06、OTA数据和0.1.5回退app均已ROM校验，安全状态仍为Secure Boot/Flash Encryption Disabled、SPI_BOOT_CRYPT_CNT0。OTA记录seq1/state2/CRC有效，实际选择ota_0。

独立USB读回0.1.6、paired=true、Wi-Fi off/无IP、Impo Online；表明注册控制链路通过4G上线。单次 `cellular-health-01` 串口文字诊断随后本地失败CAN'T REACH IMPO：控制台ACK只确认收到了242字节，尚未打开该轮chat/stream，更未获得云端输入确认。原因是完整语音会话(.cpp)及其状态层仍有仅检查Wi-Fi的旧条件。未自动重发该输入；正在0.1.7中统一改为可选network_ready回调，保留真实Wi-Fi状态与其他板型默认行为。

测试：正式SDK229项中228通过、1项环境相关跳过；真实桥接代码的POSIX套接字+ASan/UBSan测试通过，含二进制透传、未知发送不重试、RX溢出关闭、尾部数据排空、槽位限制和新连接隔离。实际HTTP分支验证common_name/SNI保留远端、Host/path保持、拒绝重定向且不把它当网络失败重试；该测试曾发现重定向失败被清成status0的问题，已修复并复测。0.1.7另加入实际ensure_connected的非Wi-Fi就绪回归，避免只测控制注册而漏掉语音入口。AIPI Wi-Fi关闭蜂窝依赖的完整构建已通过；切换板型时暴露既有隐藏CAMERA_DVP缺省问题，已对同样无摄像头的AIPI用稳定board ID短路，未新增摄像头能力。

4G模式当前是独立实验固件编译选择，未实现自动Wi-Fi/4G切换菜单；保存的Wi-Fi凭据仍在。ESP Wi-Fi射频启动用于原安全随机数来源，但不关联AP、无Wi-Fi IP；所有SDK账号和Noise的连接在本机回环桥上转交ML307，网络数据不经过Mac。已绑定启动跳过自动BLE栈预留以留出内存，尚未验收4G下重新配对流程。health的CSQ为初始化/重新注册时采样缓存，非逐次AT现场读取。

## 0.1.7 升级中断与恢复记录

0.1.7 已补齐语音/文字入口原先仅检查Wi-Fi的条件。第一次预检查状态超时，尚未写入，硬件复位后0.1.6恢复Online；随后app-only写入在约92%时USB断开，esptool5.6内部重连仍失败，保留 `flash-cellular-09.log`，不能记为成功。引导程序、分区表和NVS不在写入范围。

ROM仍可访问，安全状态未改变。当前NVS与备份07摘要不同，可能包含固件重启后的合法更新，因此没有回写旧配置。重新读取备份08并ROM校验通过；官方IDF NVS解析器核验所有非空页及Written条目CRC有效，setup_complete键仍在。随后使用esptool5.1、显式压缩、禁用内部自动写入重试，仅恢复0x20000应用区；结果单独记录，不合并掩盖失败样本。

恢复结果：`flash-cellular-10.log`显示3084288字节完整写入、Hash verified。第一次复位后应用状态超时；再次使用现有IDF工具的ROM read-mac/hard-reset后，`cellular-runtime-04.log`实际读回 **0.1.7、paired=true、Wi-Fi off/无IP、Link Online**，control注册ACK及设备独立会话subscribe建立。没有回写旧NVS；该过程中没有全盘擦除或写eFuse。0.1.7 app SHA256 `74146f2902f2ed09367918cb3c23d90e1d00c0be58d8c5de02f3cd6d076dcedc`。

## 4G health 复测通过，实际语音待听测

2026-11-05 14:59，仅发送一次新的串口文字诊断 `cellular-health-02`。本地sent不作云端接受证据：另有 `/chat/stream` request `impo-8ab80d36-f2877ec7`、明确user-message ACK `148f2792-441f-4a76-93f3-a00edfc40be2`。随后在同一注册控制链路实际收到一次 `device.health` invoke `800689b6-4751-4505-8fb6-fe21ec12bfa5`，Impo该轮完整文字返回network_transport=cellular、cellular_ready=true、cellular_csq=24、firmware=0.1.7；message_done及done complete=true均出现。日志为 `cellular-health-02.log`。该轮要求不播放、不操作其他设备，没有自动重发，先前失败的health-01未重放。

该诊断约0.97秒收到输入ACK、10.88秒收到设备health调用、约16.5秒开始返回文字，属于单轮工具诊断，不代表语音首声时延。已请求一次新的实际BOOT采音“六加七等于几”并被动采集 `cellular-voice-retest-01.log`；听测未反馈前不称为4G语音通过。

当前4G模式无需Mac代理，但独立供电/Mac关机发起新问答、3次冷启动、断网恢复与4G播放中停止均未实物验收。历史Wi-Fi上的成功问答、打断测试不代替本轮蜂窝验收。LS26、Reachy及摩突突的代码、配置、身份和配对未变更。

## 0.1.7 首轮语音通过后再次掉线（未修复）

用户反馈成功说了一句话，随后屏幕LOST CONNECTION TO IMPO。私有样本cellular-voice-retest-01.log：15:11:31松键，request impo-dfc51ebd-f84db574 的4.98秒录音得到明确输入ACK（message 4f2badd7-0f7e-44bb-89e5-cc3bc383b718），回复message18d1cdaf-260a-49ac-846e-eeddfca05572的24kHz单声道音频解码、播放终态完成。日志到解码后首音频约11.54秒，设备报告总计12.50秒；这不是人工首声秒表值。用户确认出声，但未确认具体文本、音质或精确时延。

紧接着request impo-a85fa697-1ceda2e5，3.94秒录音发送后没有输入ACK，60秒NO REPLY；后续请求过程中TLS read -0x7780（mbedTLS fatal alert）断开，ML307 send也报错。不能确认该无ACK输入是否被云端接受，不重发。连接自行重建，途中401经原SDK刷新凭据后恢复注册和会话订阅；不能把401当作初始掉线根因。第二次新连接仅约25.6秒，另一3.78秒录音上传时再次TLS fatal alert断开，因此不是只有长时间闲置才失败。期间没有模块重新注册或DMA溢出记录，heap没有持续下降，仍不足以完全排除底层通信问题。

当前结论：4G语音首轮实物通过，连续问答不稳定，尚未完成验收；屏幕错误不代表SIM失效或解绑。0.1.8仅增加mbedTLS Warning级错误诊断以取得对端fatal alert编号，不启用Info/Debug/Verbose、不输出明文、密钥或数据包；不宣称已修复，不重放任何旧输入。

0.1.8诊断版已仅写0x20000应用区，设备Hash verified；写前当前NVS09读取及ROM比对通过，未回写旧配置。读回fw0.1.8、paired=true、Wi-Fi off/无IP、Link Online，独立chat/subscribe建立。TLS仅Warning阈值1，构建门槛通过（3149824字节）；此前SDK与传输测试结论保留，未把诊断配置变化写成传输修复。下一轮被动日志cellular-voice-retest-02.log。该轮尚无新语音输入，完整验收仍未通过。
