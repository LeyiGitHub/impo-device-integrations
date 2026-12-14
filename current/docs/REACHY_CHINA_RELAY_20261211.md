# 瑞奇官方国内中转接入与验证

2026-12-11，北京时间。已部署`reachy-bridge-24`，51条命令保持，开发产品revision15及production清单均未改动。本轮只改变传输路线和路线状态可见性，没有新增设备能力。

## 路线与恢复行为

```mermaid
flowchart LR
    I[IMPO 主聊天] --> C[IMPO 网关与业务服务]
    R[瑞奇 Gadget] -->|TCP gadget.itoy.cn:9443| G[官方深圳中继]
    G -->|透传 TLS 字节| C
    R -.地区非 CN、地区查询失败或中继连续失败后临时直连.-> C
```

中继线路的TLS证书名、SNI及HTTP Host均为`gw.itoy.cn`；中继只透传加密字节，TLS证书链和主机名校验保持。`gw.itoy.cn:443`本身不是国内中继TCP目标。当前中继TCP解析为39.108.110.91，部署后现有Gadget进程的实际连接已核对到该地址9443端口。

地区查询使用`https://gadget.itoy.cn:9443/where?name=gw.itoy.cn`。CN优先国内中继，地区判断正常缓存12小时，失败5分钟后再判断；连续三次中继连接失败后，后续连接临时直连10分钟。配置为其他自定义网关时保留原地址。本轮不增加DNS固定IP或代理依赖，也不把官方中继描述为全部业务服务均在国内。

传输适配覆盖设备API（VM目录/SDK正常凭据刷新）和控制WebSocket。IMPO语音任务及`/tts`继续通过同一条已认证Noise会话，不另开语音通道；LifeLike原生语音仍使用它原有的独立网关。复用原SDK的配对、令牌、注册、Noise、任务去重和重连；请求失败不在另一线路自动重放POST或动作。原有端到端加密`GET /identity`检查和WebSocket心跳保留。

官方依据：[国内路由](https://github.com/impoai/impo-gadget-sdk/commit/4e687209d6ab968de443c6f0dbe68a251e1b08f3)、[TLS透传](https://github.com/impoai/impo-gadget-sdk/commit/0b83ffb70dfbd7e1986b1e7746259335af8030f0)、[gw.itoy.cn身份与Host修正](https://github.com/impoai/impo-gadget-sdk/commit/ad0e6b7527501248631569516483e4845e2e5665)。已有聆思和球球实现作为适配参照，没有更改其他设备运行服务。

## 状态与维护

新增共用模块`impo_devices/cloud_route.py`；`reachy_gadget.py`注入它的连接器及设备API传输。`update_reachy_gadget_remote.py`清单包含新模块，以免以后更新遗漏依赖。

`device.health.cloud_route`读取私有`.bridge/cloud-route.json`：

- `gateway_route`是下一次连接的选路策略，不能独立证明当前套接字在哪条线路。
- `channels.websocket`及`channels.device_api`分别记录实际选用的TCP目标、TLS名称、连接结果与时间。与`link.state/last_channel_check_at`一起判断是否活着。
- 显示国家判断、连续失败数与临时直连剩余时间；记录异常类型，不记录URL、凭据、台词、请求正文或任意异常文本。
- 会话退出时将WebSocket通道标为ended，防止历史connected被理解为当前连接仍在。

## 检查与部署

74项相关检查通过，覆盖真实SDK VM/刷新协议、TLS目标与证书校验、WebSocket路由/代理设置、失败回退、未知地区再查、原POST不重放、敏感信息不进入状态、策略与现有套接字分别报告、SDK绑定恢复，以及瑞奇服务确实将设备API和语音/控制会话接到同一选路对象。另含原说话/并行/派发账本与更新回退检查。

17:04部署前核对硬件`5bfd120f0ecde5f5`及机械awake、dispatch_only、无运动/播放/收音；对19个基线源文件进行散列比较，备份后只替换Gadget的两个文件（`reachy_gadget.py`、新增`impo_devices/cloud_route.py`）。只重启`impo-reachy-gadget.service`。原生网关PID1490189保持，配对文件逐字节保持，身份/设置散列保持，Wi-Fi和音量未改。

17:04:27设备API经国内中继返回；17:04:29 WebSocket经国内中继连接成功；17:04:30 Noise建立，17:04:31注册确认。随后已有语音工作进程ready且空闲。没有更新SDK、daemon、固件或IMPO产品权限。

## 正式IMPO验收：RR1211

从[原主IMPO任务](https://impo.ai/app/tasks/c1dfe514-7ecb-4333-b7ea-383b6a3496ea)执行一次新的短验证，没有重放原演出，也未操作其他设备。预检确认bridge24、国内中继的两条通道、registered、机械awake、无其他占用后，只各派发一次轻柔舞和指定短句，保留新编号后只读查询。

| 项目 | 结果 |
| --- | --- |
| 舞蹈invoke ID | `e07f24d7-5fad-47d4-995f-e9b7c7d1d3cb`；17:06:41.740收到，约8.097秒写出起舞回执 |
| dance ID | `868ab946ee9949dea291eeb5f6a09945` |
| 舞蹈终态 | completed；17:06:49.682至17:07:10.819；21秒主体、1/1段、811帧，原生轨迹及终点检查完成 |
| 播报invoke ID | `bc359cb2-fb66-4800-a77b-b78e6dbb5288`；17:06:51.315收到，约138毫秒写出queued回执 |
| playback ID | `7dccf8ece97f4e238164a3b755e78170` |
| TTS request ID | `5ddc9947-4778-4a30-9604-ff4a5ebd9955`；provider=impo，6071毫秒返回，remote_state=synthesized |
| 语音终态 | completed；items_completed=1；physical_playback_verified=true；microphone_started=false |
| 原生音频输出 | 17:06:57.563提交，17:07:10.566结束，13.003秒；该段输出全部与本次舞蹈时间重叠 |
| 现场反馈 | 用户明确确认“动作、声音都正常” |
| 主IMPO回执 | 成功查到本次两个编号的completed，17:07:28再次读取health成功；随后文字确认现场反馈及UTC/北京时间换算，无追加设备操作 |

主IMPO实际先派发舞蹈再派发语音，两条到达相差约9.6秒；不是同毫秒起播。设备真实执行发生重叠，不能据此宣传节拍同步。此次TTS返回与原直连两次约45秒超时形成对照，但不是所有文长、音色或模型延迟的保证。原失败账本保持，没有改写成成功。

## 稳定性观察

17:05:20至17:15:20完成600.1秒只读观察，共41次采样；全部registered且WebSocket路线为official_china_relay，采样错误、连续加密检查失败、中继失败及回退样本均为0。注册时间始终17:04:31，Gadget及原生网关PID保持不变。记录13个不同的成功加密检查时点，其中12次发生在观察窗口内；另一个是第一样本带入的17:05:16成功检查，不冒称窗口内新增。同期Gadget完整日志只记录一次启动注册，没有control connection closed、reconnecting或timeout记录。

原始记录为`.bridge/reachy-relay-20261211/stability.private.jsonl`，汇总`stability-summary.json`。17:15:32最后独立回查仍registered、国内中继、dispatch_only、机械awake、motion_busy=false、speaker_playing=false。现场短测和此10分钟窗口通过，不外推为所有网络、所有长任务或永久不掉线的保证；现有自动重连、端到端检查和失败回退负责后续恢复。测试完成后未再触发动作或播报。

## 回退与证据

机器人备份：`/home/pollen/.local/share/impo-reachy/gadget/.bridge/backups/official-relay-20261211T090424Z`。空闲时停止Gadget，按备份plan恢复旧Gadget源并删除该清单标记为new的新模块，再启动Gadget；不恢复旧凭据或播放账本，不重启原生网关。旧版直连本身曾有不稳定问题，回退不等于网络修复。

本地私有证据`.bridge/reachy-relay-20261211/`含部署前19文件快照及散列、候选补丁/计划、74项检查、部署回执/备份、正式IMPO派发账本、新语音/动作终态、服务日志和连续观察样本。产品清单无需改动；本轮未执行产品API写入。
