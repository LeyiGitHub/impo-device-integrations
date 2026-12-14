# LS26 语音上行实施记录

2026-11-03 21:14 当前运行已恢复LifeLike主对话：全量ASR→Impo试运行结束，g94两个上行开关关闭、原账本保留。用户选择的后续方向为[LifeLike主对话与Impo跨设备任务工具](LS26_LIFELIKE_IMPO_TOOL.md)。下文保留此前上行实现和首次实机分项证据，不表示该模式仍在启用或已完成跨设备控制。

2026-11-03。延续 [方案](LS26_UPLINK_PLAN.md) 与 [会审](LS26_UPLINK_REVIEW.md)，只涉及首台 LS26。20:40已从准备态g90切到上行试运行g92，30分钟授权截至21:10:09 CST。20:46已获得真实语音、Impo关联回复、设备completed与用户听到澄清回复的分项证据；指定指令准确执行和其他设备控制仍未通过。

## 20:46 首次真实语音往返，内容指令未通过

用户实际听到“我没有听清，你是要我说上行成功四个字吗”。原run `run_28b7b37d207add5d` 的Impo实际回复为“还是没听清。你是想让我说‘上行成功’这四个字吗？”，属于语义相符的听测报告，不声称逐字全文比对。真实ASR原文已经偏差为“对我身后像啊加四个字上行成功。”，因此未通过指定“四字回复”指令；不能把问题归为Impo没有接到请求，也不能用手工修正ASR后提交来替代验收。

原Gateway key、平台parent/message、stable output/segment和TTS delivery已精确串联。Impo submit ACK耗时约402ms，Gateway接受原输入至首帧PCM写出约6.97秒。delivery `synthesis_2ecc331e54c2a7729e522f1f` 于20:42:01.893701638收到 `device_playback_completed`；稍后20:42:06.417554260的新语音才触发 `NEW_SPEECH_SUPERSEDES_TURN`，晚4.524秒。后续ledger取消是原owner撤销墓碑，保留reply和物理终态且禁止重放，不能单凭cancelled报告“未出声”。独立agent只读复核相同结论。

本次窗口实际有多轮ASR，不能记为孤立单次派发测试。已请求安静环境、靠近盒子，仅说一次“请说你好”以继续核实识别，等待用户听感；未开启其他设备控制测试。没有重发原平台请求/回复，未将手工文本或Mac扬声器当作设备语音。证据：[首次实机分项结果](../.impo-devices/evidence/ls26-uplink-real-hearing-partial-20261103-2046.json)。

## 20:41 试运行已启用，等待真实听测

用户已确认盒子联网且可听测。正式账号唯一目标online核验后，原scope/grant身份/token签发30分钟上行权限，`allow_chat_uplink=true`，`allow_speech_say=false`、`allow_volume_set=false`。窗口20:40:09–21:10:09 CST，不自动续期。独立Secret创建并读回一致后，CAS停g90、确认旧Pod消失，再只切新grant来源、active配置与上行开关，启动g92；没有重配对或更换原PVC。

新Pod `device-gateway-56d849bdf-58nk2` / UID `2ff99259-ded7-47a1-999a-8187e52487b0`，两容器ready、重启0。原Gadget于20:40:19注册，worker的三份独立账本已创建、文件0600。盒子于20:40:37自行重连，20:40:59受保护context返回online=true、原scope/node一致、control epoch1/media2、audio0、idle、五项播放能力true；独立say=false是试运行权限预期。订阅已随原注册链路启动，但不能用其存在替代平台提交ACK。首次现场测试前worker轮数0，没有手工文本/终端预播放。

现场短句为：真实唤醒后只说一次“请只回答四个字：上行成功。”。原轮ASR、平台ACK/reply、TTS和设备回执以及用户听感均须独立核对；尚未验收其他设备工具。证据：[启用后只读核验](../.impo-devices/evidence/ls26-uplink-active-prehearing-20261103-2041.json)。下面20:35段保留准备态历史。

## 20:35 已批准试运行的部署准备

用户已确认切换30分钟上行试运行。正式账号查询仍显示原设备离线，因此当前先完成部署，保留 `LS26_UPLINK_ENABLED=false` 与 adapter `uplink.enabled=false`；没有签发新上行 grant。启用帮助脚本先查原账号唯一目标在线状态，离线时在任何写操作前退出。需要用户让盒子独立供电联网，不需USB；恢复在线后执行原已批准方案，无需重复批准。

- 固定表 `device_gateway_ls26_uplink` 原先不存在；经既有 test 数据库 Secret、实际 server/database/principal 目标散列核对，单次固定 DDL 成功。随后独立只读连接确认列/类型/默认值/排序规则、无 trigger、InnoDB 和精确唯一索引，运行时 Ready 通过。未读取业务行，临时运维 Pod 已删除。
- 原产品 dev revision4 只保留 `device.health`，正式 PUT 与独立 GET 一致。原 health+say revision3 正文已保留在本轮私有操作目录；新说明告知上行试运行和短回复限制。
- 按 UID/resourceVersion/spec CAS 停止g88，确认旧 Pod 消失且相同selector无Pod后，替换两镜像并启动g90，继续使用原专用PVC和激活marker。Mac原LaunchAgent仍disabled/unloaded，没有本机运行实例。
- g90 Pod `device-gateway-789fb7574d-zhxl8`，两容器 ready、重启0。Gateway/adapter实际imageID与digest一致，health HTTP200；原node、physical identity和device pairing类型匹配，身份目录0700。上行文件尚未创建。该结果不证明新的Noise注册或设备可控；原过期grant的受保护上行请求403，符合预期。
- Gateway最终digest `sha256:8cb8f408230cb01d17fc93d083ce8b83492f7e6249eb4faa4f44d1f6563f95d6`，运行binary SHA256 `c1490eacec5b99e0e6270c1046d28e2449f954fa33d72e22ce6928e88b6263f0`；adapter沿用已审查的 `sha256:9de902d9822f12f7a87e96c24cf01ab578ada227bbbf85cad118a7cb6bfe196c`。

部署前发现当前环境全局回答判定为disabled，会使上行decision为空而被拒绝。已增 `phase6ResponseDecisionConfig`：仅冻结目标、上行已开启、原provider为空/disabled时，在配置副本使用既有FastDecide与原endpoint；不更改全局配置。history/speaker采用同一副本。显式唤醒准入可独立通过，实际endpoint失败的fail-open结果不能进入上行outbox。新增用例、相关回归及Linux amd64 CGO/Opus定向测试通过，两位agent会审通过。其他设备实现未变，完整httpapi的既有小智计时失败边界仍保留。

本轮准备和CAS/迁移原始证据位于 `.impo-devices/access/ls26-uplink-activation-20261103-202642/`（私有0600）；可共享摘要见[部署证据](../.impo-devices/evidence/ls26-uplink-staged-20261103-2035.json)。原候选 `RELEASE_READY.json` 保留为20:03的历史发布记录，最终部署以本节和新证据为准。

## 代码与责任

| 接点 | 实现 | 责任 |
| --- | --- | --- |
| 最终输入 | Gateway `ls26OwnerRuntime` | 真正的 SpeechIdentity final、语义 EOU、明确回答准入、partner/当前归属验证之后，持久选择 Impo |
| 原轮记录 | Gateway `internal/ls26uplink` | 原 scope/session/turn/run、随机 proof、五 epochs、capture fence、进程归属与输入散列同次入库 |
| 平台提交 | `uplink_worker.py` + `uplink.py` | 原 Gadget 注册 Noise 会话中先订阅，再以稳定 request ID 提交一次；未知不重发 |
| 回复关联 | `DurableTurnReducer` | 验证平台 ACK parent，持久关联最终 message 与待交付正文；intent 后只查询恢复 |
| 播放交接 | Gateway reply + `ClaimOutput` | 固定原 key/proof，原轮内唯一输出意图；再次检查原 fence，进入原 TTS/播放协调器 |
| 取消 | 原语音打断 + scoped cancel | 隔离旧输入/旧回复，保留墓碑；不声称取消了 Impo 已开始的远程工具 |

Gateway 不独立查询 Impo ACK；父消息验证由同一认证 Noise 会话的可信 adapter 完成。Gateway 验证该 adapter 的受限授权、原轮 proof、scope/run/fence 和不可变回复。不能把额外登记一个由 adapter 自报的 parent 描述成独立平台核验。

新增受保护路径（没有公网 ingress 变更）：

```text
GET  /internal/integrations/v1/ls26/uplink/events
GET  /internal/integrations/v1/ls26/uplink/turns/{key}
POST /internal/integrations/v1/ls26/uplink/turns/{key}/authorize
POST /internal/integrations/v1/ls26/uplink/turns/{key}/reply
POST /internal/integrations/v1/ls26/uplink/turns/{key}/cancel
```

`reply_ready` 仅代表 Gateway 已持久接收回复，`output_intent` 仅代表取得一次输出意图，均不是设备起播/完成或听测。原 phase6 物理回执继续保存；Impo owner 的回执不会发送到 LifeLike canonical Agent，后台 terminal outbox 同样分流。

## 启用合同

适配器示例见 `config/devices.ls26-network.example.json`，默认 `uplink.enabled=false`。启用必须显式配置 `contract=ls26-uplink-v1`、固定独立 `session_id` 和 `source_output_policy=correlated_reply_only`；运行时只接受原 `arcs-mini` 的 `lifelike_network` 路由。

首期上行试运行要求来源 Gadget 的声明仅有 `device.health`，Gateway 同时拒绝来源盒子新的独立 `speaker.say`。原因是平台可能调用来源播报工具后又返回文本，造成两次声音；尚无可核验的会话级来源工具过滤合同。**这是一种独立试运行模式，会暂时暂停该 Gadget 的桌面主动播报。不能未经说明直接切换线上现有 health+say 产品。** 回到下行模式需要保留上行账本、先停止新上行并处理旧轮，再恢复原 manifest 与配置。

Gateway 新增环境变量：

```text
DEVICE_GATEWAY_LS26_UPLINK_ENABLED=false
DEVICE_GATEWAY_LS26_UPLINK_GRANT_ID=<经过核实的原目标 grant ID>
DEVICE_GATEWAY_LS26_UPLINK_ROBOT_ID=<原目标 robot ID>
```

未配置过该功能时三项可全部省略。启用需 `Phase6Gateway` 为 cutover，原 grant 显式 `allow_chat_uplink=true`，现有归属/准入/TTS/持久依赖就绪。`StartupError()` 在监听前拒绝不完整配置，不能启用后悄悄退到 LifeLike。

关闭开关后保留 grant/robot 选择、Phase6 cutover 和 MySQL 账本，以便旧轮继续按原 owner 识别。仅关闭 `LS26_UPLINK_ENABLED`；保留上行身份配置时改为 Phase6 disabled/shadow 会被启动门禁拒绝，防止绕过 owner 查账。不要删除旧库或改身份完成回滚。授权有期效，不能仅凭开关把旧 say grant 当作新增上行授权。

数据库迁移为 Gateway `deploy/sql/ls26-uplink.sql` 的独立表，应用启动不执行 DDL。Ready 会校验列、InnoDB、主键和精确的 session/run 唯一索引。实际部署仍需使用既有受保护数据库运维途径，并核实执行结果。

## 持久化与恢复

原身份目录下新增三个文件：

- `uplink-chat-v2.json`：独立 v2 reducer/outbox，拒绝覆盖或迁移旧 v1 聊天文件。
- `uplink-boundary.sqlite3`：提交 intent、accepted/unknown 与取消墓碑。
- `uplink-worker-v1.json`：原 Gateway key 到平台 request/reply 的关联，不保存原 ASR 正文。

以上仅在显式启用并注册成功后创建，处于原身份进程锁内；使用原专用 PVC，文件 0600、目录 0700。断线不另建 Gadget，不删除去重记录。提交结果未知不会换 ID；回复 POST 结果未知先读原 key，不能重播。

单轮截止不超过 120 秒且不超过 grant 到期；首期只接受一条完整短回复，80 字符/320 UTF-8 字节，超长明确拒绝，不自动裁剪、总结或分段。单条回复交接后本地关闭输出，不当作平台整轮完成。新一轮可能与尚未完成的远程工具重叠，首期现场验收先用只读目标。

私有回复状态最多 64 条待交付、16 MiB，历史上限 10,000；达到上限停止接纳，不自动删墓碑。Gateway 表保留必要输入/回复正文，当前尚未实现长期正文脱敏清理；仅用于受控短期试运行，长期开放前须补保留策略，清理必须保留不可重放的身份和散列。

## 发布与现场顺序

1. 完成独立会审、Python/Go 回归、真实隔离 MySQL 并发/恢复测试、Linux CGO/Opus 验证；冻结源码并校验固定 SDK。
2. 核实新增上行授权、原账号/设备归属及试运行模式；准备 health-only 产品声明、数据库迁移和成对配置。
3. 按既有 test/device-gateway 部署机制处理原单实例停启与原 PVC；不能同时启动 Mac 旧适配器。上线后先只读核对新版本、grant、scope、进程与 Noise 注册。
4. 用户现场对盒子说一条短的只读请求。串联实际 ASR final、原轮、Impo ACK/回复、TTS、设备回执；另记录是否实际听到。
5. 核实该 Gadget 会话确实拥有目标设备工具后，才测试一个已授权可逆动作。没有工具权限时记录平台缺口，不绕过 Impo 直接调用其他设备。
6. 单独验证打断旧回复、断线/重启不重放、独立供电/Mac 关机；不能以容器 ready 或服务 200 代替这些验收。

真实数据库测试只证明隔离 MySQL 的事务和重新连接行为，不模拟 mysqld 掉电恢复，也不证明现场设备执行。历史“连接成功/欢迎回家”听测只适用于原下行链路。

## 本轮构建验证边界

Python 相关回归、固定 SDK 校验、隔离 MySQL 真事务及 Linux/amd64 CGO/Opus 的 LS26 定向验证通过。Linux/amd64 在当前 Apple Silicon 的模拟环境运行，并非盒子上的执行结果。

全量 `internal/httpapi` 测试未全绿：`TestXiaozhiTTSPacesPacketsToFitDeviceDecodeQueue` 对 540 ms 的 ±10 ms 容差失败，候选约 554 ms；使用上一版已发布 Gateway 冻结源码，在同一环境单独运行该测试也失败（约 572 ms）。该测试与本轮未修改的小智路径有关，已保留失败证据，没有调整容差或扩展小智实现。不能将定向通过报告成全量通过。

镜像构建首次 Docker Hub 元数据查询发生 EOF；本地确认原始固定 Python、Go、Alpine 的 amd64 基础镜像均已缓存后，使用既有 desktop-linux driver 完成构建，保持原 Dockerfile 与依赖。没有重置 Docker、替换 BuildKit 或使用其他版本基础镜像。
