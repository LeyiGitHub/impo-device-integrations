# 瑞奇在线但动作失败：2026-12-09 排查与修复

以下时间均为北京时间。设备为 `homelink-c7e273`，硬件序列号 `5bfd120f0ecde5f5`；这两个编号属于同一台机器人，不能互相替代作为 IMPO gadget_id。15:23 收尾：设备在线、机械清醒、空闲、dispatch_only；用户确认动作和IMPO回复正常，主聊天的21秒舞蹈完成回执也已独立核对。

## 已确认的两个问题

1. **机械休眠被误报为动作越界。** 14:49 实读：daemon 正常、电机 enabled，但原生策略是 interactive，posture=resting，头部 z=-44.67mm，天线约 -174.73°/+174.73°。从折叠姿态做相对 wiggle 会超出独立动作原有 ±85° 安全包络。截图中“bridge 行程比默认摆幅更窄”的解释不成立。
2. **云端连接反复中断，在线登记不能证明命令可达。** 原截图中的 14:46:54.610 health 请求已到达设备，831ms 内完成；随后出现 WebSocket ping 超时、VM 查询 read timeout、TLS handshake timeout。设备日志中的执行成功不等于云端收到结果。15:13 正式 IMPO 请求返回 offline；15:15 列表显示 online=true，但 health timeout，这次新请求没有到达设备，新天线动作未下发。

## 已实施

- 通过原生唯一控制器设置持久 `dispatch_only`：机械抬头待命，关闭自主语音唤醒与对话收音，明确播报与动作仍可使用。
- bridge21 的 `device.health` 增加 `mechanical_readiness`，明确机械清醒、折叠姿态、是否需要机械唤醒、电机状态和阻塞原因。该字段只覆盖姿态/电机，动作还需控制器空闲。
- 折叠姿态的天线动作在发目标前明确报 `robot_sleeping`，保留原行程限制；不自动开语音、不扩大角度、不裁剪越界目标、不重试未知动作。
- 为派发增加有界私有记录 `.bridge/dispatch-events.jsonl`：操作编号、命令、参数摘要、设备收到与结果写入 socket 的时间。socket 写入明确不等于服务器确认；失败不会自动重放。文件只记录元信息，权限 0600，单份上限约512KiB并保留一份轮转。
- IMPO 开发产品清单 revision12→13，50条命令/15个场景不变。保存返回与独立GET逐字段一致，production未改。

只替换设备上的 `reachy_bridge.py`、`reachy_gadget.py`、`reachy_link.py`，只重启 Gadget 用户服务；没有重启原生网关、升级固件或 SDK、重新配对。原生配置及身份散列校验通过。备份目录：

`/home/pollen/.local/share/impo-reachy/gadget/.bridge/backups/action-readiness-20261209T070735Z`

## 已完成的验证

- 106项动作、Gadget、链路、原生能力与更新相关回归检查通过；另3项派发记录检查通过，共109项。
- 14:55:58.536–14:56:00.276，本地机器人 CLI 单次 `reachy.antenna {"action":"wiggle","degrees":5,"duration":0.5}`，三个步骤的位置回读通过，`verified=true`、`returned_to_original_pose=true`；run_id=`5bc07f2daec9402e9baa21bcfeb8194f`。这不是主 IMPO 派发验收，也不代表人工目视确认。
- 三次本地 health 耗时0.915/0.730/0.807秒；部署后0.777秒。部署后清醒、空闲，天线约-10.20°/+9.93°、头部z=-2.6mm。
- 正式 IMPO 验收会话：[故障修复验收](https://impo.ai/app/tasks/3ec51388-c360-4dc4-a6b9-78c21bae55fd)。前两轮分别 offline、health timeout，均未下发动作；不以本机验证替代正式链路验收。
- 后续用户对手机测试反馈“动作、回复都正常”。另从用户自行发起的主群聊天“让瑞奇跳支舞”获得独立证据：15:21:35.714收到health，865ms处理成功；15:21:41.643收到舞蹈启动请求 `ba256de4-7a1a-46d3-a787-2c10256aff62`；原生舞蹈 `31844a89987a4756a4f665e05308a78a`、`routine_gentle`，21秒原轨迹、907帧、1/1段完成、终点位置检查完成；15:22:40.825收到原舞蹈状态查询 `8a7ce794-dd26-496c-b0e1-7fddc364cd84`，797ms成功写回。桌面IMPO主群实际显示同一编号 completed，而非仅设备socket写入；证明本次真实云端派发与返回已恢复。没有补跑另一支舞。该舞结束保持终点姿态，不能标为返回起点。

## 网络排查与待收口项

机器人仍连接 JH-AI-304 / 172.16.9.79，Wi-Fi信号79–83%，没有新增代理或修改路由。到云端的TLS探测出现成功与握手超时混杂；还不能定位到具体外网节点。

发现 wlan0 实际 `Power save: on`，NetworkManager 配置为默认0。15:18:29 临时执行 `iw dev wlan0 set power_save off` 并读回 off。之后120秒只读观察覆盖三次新的加密通道成功检查，注册会话保持，随后用户主聊天health、舞蹈启动和原舞蹈状态查询全部通过。15:22:59 已将现有304 profile的 `802-11-wireless.powersave` 从default改为disable(2)，持久关闭省电；没有重连Wi-Fi、改SSID/IP、改自动连接或优先级。自动连接仍yes、优先级100。回退此设置可把该UUID的powersave恢复为0(default)。

关闭省电作为连接稳定性措施保留；尚不能证明它是全部外网超时的唯一原因，关闭后早期TLS探测仍有一次超时。最后加密通道检查15:22:32成功、连续失败0次；长期外网稳定性未由几分钟验证覆盖。

15:22:59 最终本机回读：bridge21，mechanical_motion_ready=true，头部z=-1.16mm、天线-10.11°/+9.93°，motion_busy=false、posture=awake、speaker_playing=false、dispatch_only。原生服务未重启，没有再次开启对话或感知任务。

所有原始证据在本地私有目录 `.bridge/reachy-action-failure-20261209/`。涉及身份/网络日志不作为公共产物上传。
