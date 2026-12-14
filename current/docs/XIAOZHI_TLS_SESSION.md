# 原小微固件 TLS 会话恢复实验

2026-11-06，用户要求尝试CONFIG_ESP_TLS_CLIENT_SESSION_TICKETS=y以减少唤醒后连接耗时。此前只诊断的限制已由本次明确优化指令更新；本次不是恢复Impo固件，不改变LS26、Reachy或摩突突。

## 事实与代码

原始实物计时：15:25的新连接，从idle→connecting到WebSocket升级完成7690ms，到收到hello/session_id为8430ms；取令牌3530ms、WSS4160ms、升级完成至hello响应740ms。日志没有hello实际发送时刻，只能限定在升级完成与响应之间。

先用Mac无凭据TLS1.2连接两个服务域名，均观察到session_reused=true；未收到ticket，表现为Session ID恢复。它只证明该Mac路径下服务支持恢复，不是ESP32提速结果。官方ESP-TLS文档要求应用保存并复用session，不能只开编译项。

用户提供源码 /Users/wyg/工程/FangEn-xiaozhi/xiaozhi-esp32，HEAD aab98abdb3866f16662d448efc656b67275f57e9，内含大量未提交改动。完整工作副本另存到私有experiments/xiaowei-tls-session，codex/xiaowei-tls-session分支，原目录未修改。该工程ModemTls直接使用mbedTLS，不走ESP-TLS封装，故在这一层增加按Network实例/域名/端口隔离的4槽、10分钟RAM缓存，真实get_session/set_session，TLS1.3新票据事件更新；失败清理只影响所属缓存代际，不重放应用字节。证书链、SNI/主机名校验保持；不开0-RTT，不持久化TLS秘钥材料，不打印session内容。

日志resume_offered表示缓存已提供；session_id_resumed只在TLS1.2且协商返回相同非空Session ID时确认恢复，TLS1.3不能凭它推断。新建WebSocket仍取得新session_id并发送hello，TLS恢复不等于恢复旧对话。

目标编译开关通过独立板级config.tls-session.json和build.py生成sdkconfig，未手改生成配置。现有源目录sdkconfig指向Cube Wi-Fi板，已明确不用。硬件包依doc/xiaozhi-build.md所记原AFE/Cube对照基线，取HEAD的AFE实现/头及Cube板文件；保持普通双WN9、关闭AEC/自定义MultiNet，输入右移12与原镜像反汇编一致，不刷assets。实际生成配置已核验为ML307、小微、双WN9和目标TLS开关。源码内身份及欢迎语配置与原镜像比对一致，凭据仅在私有目录保存。

公开可复核代码与补丁位于 firmware/xiaozhi/tls_session/；补丁已在未改源码副本执行git apply --check通过，保留源文件原行尾。

## 验证与构建

ESP-IDF v6.1独立工具环境；最终版本2.5.3-tls1，应用2826512字节，SHA256 `8794a2f887fbee602fa4a10f1681f467a9a02e9ff24024b7e68408aaae269656`，分区余量约32%。构建成功不代表实机提速。

真实mbedTLS4/OpenSSL专项23项通过，含恢复成功、跨hostname/Network隔离、拒绝缓存后完整握手、证书/SAN拒绝、碎片与关闭边界；关闭开关后的2项通过。Mac原测试证书默认生成方式导致公钥格式不兼容，改为显式SHA256和named_curve后通过，没有降低证书验证；GNU链接器wrap在Mac由仅作用于生产适配器对象的测试符号重定向替代。未用假TLS实现替代密码协议。

全量主机测试178项出现2失败/9错误/7跳过，未改源码副本同环境完全相同；失败涉及既有音频/音乐测试，错误还包括Mac time/noexcept、缺cJSON及CI临时git提交等。TLS专项另行补齐，不称为全量测试通过。

## 实物写入与验收

写前精确MAC30:ed:a0:ba:26:f4、安全状态、原ota_0整区及原8MiB assets均经ROM核验，当前NVS(0x9000/0x4000)读取及比对、OTADATA(0xd000/0x2000)备份完成。OTA entry0 seq1/state2/CRC有效，实际ota_0；entry1空。仅写应用0x20000，恢复依据为原完整快照和本轮配置备份，不执行全盘擦除或eFuse写入。

写入、首次完整握手与后续实机恢复结果见下文。

## 首次写入结果

app-only写入成功，设备Hash verified，原NVS/assets/分区未写。`xiaowei-tls-runtime-01.log`观察到原小微程序启动、首次WSS→session_id→欢迎语TTS完成；TLS日志tcp483ms/handshake3016ms，resume_offered=0/session_id_resumed=0。首次完整握手属预期。该次从idle→connecting到WSS升级3810ms，到hello响应4640ms；日志窗口未捕获OpenAPI阶段，不能拿4640直接与旧轮8430全流程比较。已请求保持供电，在欢迎语结束后短按BOOT关闭会话，再唤醒作下一次独立建连。
## 后续实机恢复结果（16:32–16:34）

同一轮新建连接中，取令牌与WSS的ModemTls日志均为 `resume_offered=1 session_id_resumed=1`，确认TLS1.2 Session ID实际恢复。不是仅提供缓存或Mac端模拟。证据为私有 `xiaowei-tls-runtime-01.log` 第194–213行，以下阶段用设备单调时钟计算。

| 阶段 | 实测耗时 | 边界 |
| --- | ---: | --- |
| 取令牌连接TLS握手 | 138ms | id=0，恢复确认 |
| WSS连接TLS握手 | 148ms | id=1，恢复确认；首次完整握手3016ms，减少95.1% |
| connecting至开始WSS连接 | 900ms | 含取令牌等前置阶段 |
| WSS连接至WebSocket升级完成 | 1420ms | 含TCP/TLS约520ms、HTTP升级900ms |
| 升级完成至hello响应/session_id | 1010ms | 不等于hello发送耗时 |
| connecting至hello响应/session_id | 3330ms | 900+1420+1010；欢迎语TTS start为3350ms |

此前原固件15:25轮全流程8430ms，本轮3330ms，观察到减少约60.5%。这是不同轮次与网络条件下的单样本比较，不能把全部差值归因于TLS，也不能当作稳定平均值/P95。当前改版首次冷握手WSS3016ms与后续恢复148ms的对照更直接支持TLS优化有效。TTS start为软件事件，实际首次可听声音未作同步计时。

16:33:18和16:33:54日志出现USB丢失并重新附着、设备启动计时归零；捕获内容未给出可靠复位原因，不能归因为用户断电或固件崩溃。重启后resume_offered=0，TLS回到约2.86–3.04秒，与RAM缓存清空一致。缓存最长10分钟且依赖同一Network实例与服务端接受；本结果不能承诺每次唤醒均命中。尚未完成连续多轮稳定性、重启原因定位及真实首声统计。

## 用户反馈仍慢后的日志复核（16:44轮）

最新已完成采集至16:54:14。16:44:41唤醒轮并未复现此前热缓存提速：取令牌与WSS均resume_offered=0/session_id_resumed=0。设备单调时钟647179开始connecting、650649开始WSS、654039升级完成、654289收到hello响应、654309收到TTS start。

| 阶段 | 耗时 |
| --- | ---: |
| 前置取令牌等 | 3470ms，其中TLS2879ms |
| WSS连接与升级 | 3380ms，其中TCP256ms、TLS2884ms、HTTP升级240ms（分项计时有取整差） |
| 升级完成到hello响应 | 250ms |
| hello响应到TTS start | 20ms |
| connecting到TTS start | 7130ms；不等于实际首声 |

两次完整TLS合计5763ms，占7130ms约80.8%。OpenAPI缓存在启动9869/12589附近建立，最新轮开始647179，已超过当前600秒TTL；WSS自上次重启后尚无缓存。源码Offer会删除超过10分钟条目，本轮没有提供缓存，与上述情况一致；日志没有单独打印cache-miss原因，不能宣称排除了所有其他清理原因。上一轮恢复成功说明机制可用，但10分钟缓存窗口限制了闲置后的体验，当前不能称整体唤醒慢已解决。

下一步优先评估缓存有效期与服务端接受时长、取令牌连接是否可复用；不得将单纯延长本地TTL等同于服务端保证接受，也不盲目保活旧对话或重发输入。已开启runtime-02只读采集请求一轮新唤醒，当前未改固件/配置。ASR/模型/TTS实际问答阶段缺少本轮输入结束时间，不能用两次TTS间隔冒充回答耗时。
