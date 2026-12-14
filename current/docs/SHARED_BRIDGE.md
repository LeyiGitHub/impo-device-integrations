# IMPO 共用桥接核心

11月18日新增三角度查找已通过正式IMPO实机三图/视觉检查/回位验收；72项相关测试、108子测试及机器人Linux新增9项模拟测试通过。最终两文件目录/策略说明同步部署的回退点为机器人Gadget`.bridge/backups/20261118T101139.914598Z`，最初bridge13回退点为`.bridge/backups/20261118T095633.241610Z`。两次均保留当前机器人其余模块、原身份和配对。收尾云端短暂离线后18:14:06重新注册，18:14:52加密通道检查通过；连接稳定性不作长期保证。证据与具体边界见[Reachy操作说明](../REACHY_MOBILE.md)。

2026-11-18增量：Reachy升级`reachy-bridge-14`（30命令/7场景、Dev revision3），增加独立`reachy_search.py`及按认证VM保存原始invoke ID的`search-operations.sqlite3`。仍复用原运动约束、动作锁、三图缓存和IMPO标准图片入口；识别由IMPO实际打开三图后完成，不新增SDK通用命令或shell。机器人部署保留其当前`impo_devices/core.py`、`delegation.py`等基线，不将本机另一设备并行改动覆盖过去；LifeLike runtime、daemon、SDK及配对不随本次更新替换。下方为11月17日部署记录。

更新：2026-11-17。当前共用核心 **1.2.0**；Reachy **reachy-bridge-13**；小微 **0.8.0**。当前场景、验收与限制见[三方协作说明](IMPO_REACHY_XIAOWEI_COLLABORATION.md)。

## 11月17日实施与部署

两端继续共用连接、委托、去重和故事存储核心，各自保留身份、配对、账户授权及语音云；不是让所有设备共用一份凭据或将音频改接IMPO。

- `delegation.py`核心1.2.0：已经送入IMPO的有界任务在新语音取消旧回应后仍收集结果，新增SQLite `task_outcomes`。原cancelled投递终态不改写，新真实语音在同一来源/控制会话只读查询已知task_id；未派发队列仍取消。跨会话/来源不查、旧任务不重做、迟到结果不自动播入新轮。
- Reachy原24条加`story.play/pause/resume/stop/playback_status`，共29条。桥接`reachy_story.py`持久记录原invoke ID，原生`story_playback.py`使用现有会话所有者。stop绕过长play等待；play默认拒绝活跃对话，显式interrupt才替换；resume无上下文失败，不自动重讲。
- 网关新增有限`story_control`应用EVENT，保留设备鉴权及control_session_id；不伪造VOICE原话或取得委托权限。先返回`application_event_admitted`（terminal=false），输出终态另行回传，本端缓存供recent_operations查询。模型/TTS最长有界15分钟，暂停/语音/会话取消仍有效；受理不等于完整播放。
- 小微0.8.0：speaker.say默认拒绝活跃会话，只有明确interrupt=true才结束旧会话；两端播放状态均区分loaded_story与当前发布稿。小微继续依赖原Mac/USB/WSS。原盒子active=1实测普通speaker.say被拒绝且not_dispatched=true，active保持，测试后stop回0；该次未验证已连接云端故事。
- Reachy产品dev **rev2**（minFirmware=0，29命令/6场景）；小微dev **0.8.0 rev1**（11命令/4场景）。官方preview、保存与独立完整读回一致，production未发布。开发者密钥未复制到设备。

源码提交：Gateway `9e276f6`、`dc24ac6`；Runtime `5245f3b`、`d18e5ab`、`4312769`。均在本地dev_v2提交，未推送远端。实际机器人app-v11按部署源码基线精确回移植，保留其额外游戏与其他模块。第二轮构建仅从dc24ac6归档，不包含工作区同时出现的其他媒体改动。

ACK **test**主容器镜像为`lifelikecloud-dev-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/device-gateway:test-impo-story-20261117-dc24ac6@sha256:106a63cedf4d3e2fef061ffc8907ffcd8d21e7d6d27a15fe28ff91fddbc0af08`，独立manifest确认linux/amd64，精确CAS变更及rollout ready1通过，原侧车保持。当前机器人模块路径仍为`/home/pollen/reachy_game_trial-20260929/app-v11/reachy_gateway`，launcher仍为`/home/pollen/reachy_gateway/.venv/bin/python`。

验证：适配器513通过/2跳过/319子测试；Runtime相关Mac16通过（1项依赖测试未选），新增故事控制在实际机器人Linux6通过；先前机器人组合21通过。Gateway故事/应用事件专项与vet通过；全量环境失败与基线复现见私有测试日志，未标全绿。正式IMPO双端同稿读回通过；首次正式play回执超时但已播放，明确stop通过。修正后本地Gadget控制器→native→真实云端play/pause/resume/stop链路通过，起播0.132s；IMPO客户端连接失败，尚缺修正版正式invoke复验和当前人工听感/自然语音闭环。测试结束Reachy回到standby，不收音、不播放、无续讲上下文。

私有证据目录`.bridge/scenarios-20261117/`包含native-story-controls-live.private.jsonl、root-final-tests.txt、native-ack-tests.txt、gateway-ack-deployment.json、产品读回及原状态。回退前确认没有新活动，保留所有配对、设备身份、故事和已消费操作账本：

| 回退范围 | 已保留的恢复点 |
| --- | --- |
| 最后一次native回执修正 | `/home/pollen/reachy_game_trial-20260929/app-v11/.impo-story-ack-backup-20261117T031427Z`，仅gateway.py/story_playback.py |
| 本次native全部故事扩展前 | `/home/pollen/reachy_game_trial-20260929/app-v11/.impo-story-backup-20261117T024050Z`；后续impo.py变更前另有`.impo-retention-backup-20261117T025510Z` |
| Gadget bridge-13之前 | 机器人Gadget下`.bridge/backups/20261117T025509.781330Z`，保留bridge-12；首次故事扩展前另有024259备份 |
| 网关最后一轮之前 | 9e276f6镜像`sha256:e266cf42551e6b33c1a701c1047e64fb48417c6c058d74b3fa0c166bbae7c485`；本次全部前为04cf7ba镜像`sha256:fff23d89b8d2bd11e6f5572e2ad93a6e4668dd7c0204f340321e6c9688e3e694`；只替换gateway容器，保留侧车 |
| 小微/共用源码与账本 | Mac证据目录`before-retention/`、`xiaowei-backup/`及`xiaowei-before-retention/`；恢复源码后重启原LaunchAgent，保留新账本，勿导入旧账本重放任务 |

新增task_outcomes为兼容扩展，旧程序可忽略新表；回退不把历史cancelled、unknown恢复成待执行。长期稳定性、IMPO来源会话范围、跨设备统一任务中心、运动交接、逐字照读和自动跨设备断点仍未完成。

## 11月16日历史部署

两台设备现在复用连接维护和任务委托代码。Reachy 的适配器在机器人上运行，小微的适配器仍在 Mac 上运行；每个适配器沿用自己的 Gadget 身份、配对凭据、Noise 连接、聊天会话和任务账本。

| 共用模块 | 负责的行为 |
| --- | --- |
| `impo_devices/sdk.py` | 加载现有固定版本 SDK，不创建或迁移身份 |
| `impo_devices/link.py` | 注册期限、加密 `/identity` 探测、断线清理、同一连接的任务订阅生命周期 |
| `impo_devices/chat.py`、`turns.py` | 同一 Noise 连接的 `/chat/subscribe` 和文本提交，按 request/message/parent 关联回复 |
| `impo_devices/delegation.py` | 原话校验、持久账本、同轮去重、期限与取消、结果查询；请求 IMPO 动态发现目标，当前受源设备会话目录范围阻塞 |
| `impo_devices/delegation_link.py` | 将共用任务核心接到当前适配器已经注册的连接 |
| `impo_devices/story.py` | 两端共用故事发布、内容摘要、版本与状态；不保存音频或播放断点 |

小微继续使用 `xiaowei_relay.py` 接收经过上游认证的 STT 原话，使用原有音频链路、故事发布与播放控制。`xiaowei_tasks.py` 保留兼容导出，旧任务 ID 和账本可继续读取。任务 ID 使用 `xw-` 命名空间。

Reachy 保留原来的22条命令，增加story.publish/status，共24条；保留独立LifeLike语音应用。`reachy_link.py` 只提供状态记录；连接来自共用核心。`reachy_uplink.py` 在同一Gadget连接上建立任务回复订阅，账本使用 `rb-` 命名空间，并按SDK认证后发现的VM隔离账本和故事。任务订阅失效时，下行控制继续运行。

## Reachy 正式产品与能力清单

已按用户提供的[官方开发文档](https://impo.ai/developers/docs)及其链接的impo-gadget-developer skill补齐产品绑定。产品为`Reachy Mini Collaboration`，ID `0fadd37d-95c3-429f-9167-9a7aec80e143`；[可审查清单](../config/reachy.manifest.json)为dev revision1、minFirmware=0，完整24条原有命令及5个场景，官方preview和独立GET逐字段核对通过；未发布production。产品创建第一次TLS失败后先查目录确认不存在才创建，保存响应和读回均保留，没有重复产品。

注册从机器人用户服务环境`IMPO_REACHY_PRODUCT_ID`读取经格式校验的产品UUID，独立于原节点和配对。实际配置文件为`/home/pollen/.config/systemd/user/impo-reachy-gadget.service.d/20-impo-product.conf`，内容如下；开发者密钥仅留在Mac：

```ini
[Service]
Environment="IMPO_REACHY_PRODUCT_ID=0fadd37d-95c3-429f-9167-9a7aec80e143"
```

19:53:35机器人重新注册，桌面显示`Reachy Mini Collaboration · Custom`、`reachy-bridge-11`，原identity和pairing文件指纹均保持。本次产品注册相关30项/50子测试通过。原native服务未重启，控制/媒体及本机任务订阅已恢复。

**产品绑定没有修复跨设备范围。** 19:54从Reachy会话新做完整目录与小微device.health查询，仍仅列Reachy并返回gadget_not_found；19:40小微会话却能列出4台并读取Reachy健康。manifest/scenarios只提供说明，不授予权限；当前需IMPO维护方排查该会话上下文/目标解析差异。

## Reachy 原生语音委托的边界

Reachy 机器人已有供受信任 LifeLike 客户端使用的本地 Unix socket：Gadget 目录下 `.bridge/task.sock`。Linux 同 UID 校验、文件权限 `0600`，无 TCP 监听。一次 LifeLike 控制会话维持一个连接；`bind` 绑定控制会话，`call` 只接受 `impo_delegate`、`impo_task_result`。状态入口不提交任务。

**Reachy 原生语音入口已部署。** 正式MCP目录新增 `impo_delegate`、`impo_task_result`、`impo_story_get`。Gateway从已接受的VOICE输入冻结原话与当前轮次，绑定原action、session、run和执行代次，再随调用附带可信元数据；模型arguments不能替换原话。实际机器人状态已见native_voice_enabled=true、本机绑定成功；这不是现场语音往返成功证明。

19:25真实语音复测已产生两笔reply_received，证明委托和回复链路打通；回复仍未包含小微状态。19:34—19:36桌面对照中，主会话目录返回4台设备，Reachy设备会话只返回自己，对明确在线的小微节点调用正式device.health返回gadget_not_found。两端原配对的授权VM范围一致；目前无法从设备桥接代码修复IMPO服务端的目录/目标解析范围。原始工具输出未从IMPO服务端导出，错误证据来自应用实际显示的工具结果转述；具体过滤规则仍待服务端日志确认，见[复现与修复要求](IMPO_REACHY_XIAOWEI_COLLABORATION.md#当前阻塞的复现与修复要求)。

本次实现的 LifeLike 合同如下，真实语音往返另行验收：

1. Device Gateway 从已接受的最终用户输入冻结原话和单调递增轮次，绑定当前控制会话、turn 和期限。仅在设备已注册相应 MCP 工具且运行时授权后，随工具调用提供可信元数据；不接受模型 arguments 中的替代原话、设备 ID 或动作。
2. Reachy LifeLike 客户端校验服务器和当前控制会话，把元数据交给本地任务端口。所需字段为 `contract=lifelike-impo-delegation/v1`、`control_session_id`、`turn_id`、`turn_sequence`、`request`、`deadline_unix_ms`。期限最多未来 120 秒。同轮仅一次提交；新轮、断开或期限到达后停止本地等待，拒绝旧轮结果。
3. 新增MCP工具进入正式设备能力目录，普通聊天与故事对话继续由LifeLike处理；任务结果通过原MCP回到原对话。新轮、打断/STOP与断线停止旧轮本地等待；已开始的远端动作不因此被保证取消。已修复控制重连沿用旧目录的问题：重连清除旧目录并重新预热；本次实际已见initialized=true、listed_tool_count=42，包含三个新增IMPO工具。

Gateway源码提交 `04cf7ba` 已部署ACK **test**，镜像摘要 `sha256:fff23d89b8d2bd11e6f5572e2ad93a6e4668dd7c0204f340321e6c9688e3e694`。Runtime源码提交 `e62c739` 的特性按实际基线回移植；只更新impo/config/gateway/tools/runtime五个文件和可选配置，保留其他游戏、音频及身份。

**实际运行的Reachy模块在 `/home/pollen/reachy_game_trial-20260929/app-v11/reachy_gateway`。** systemd的PYTHONPATH指向这里；launcher在 `/home/pollen/reachy_gateway/.venv/bin`。只检查安装目录、venv包目录或在工作目录执行python -c会误判模块来源。后续更新须按launcher等价环境核实。

本地端口的信任边界是同一系统用户下的受信任客户端。它不为任意本地程序签发云端语音证明；测试上下文只用于隔离账本的测试，不可伪装成真实语音向生产 IMPO 提交。

## 任务与执行结果

提交前先持久化任务意图；断线、进程重启或超时后结果不明的任务保持 `unknown`，不自动重试。取消只停止本地等待与后续投递，始终保留 `remote_cancel_confirmed=false`。IMPO 文本结果是平台回复，`physical_execution_verified=false`，不能当作机器人确实移动、看见物体或人听到播报的证据。

共用核心没有增加目标清单、通用shell/文件执行器、音频转写服务或另一套TTS；账户和配对凭据不在设备之间复制。运动仲裁、持续presence与跨设备权限仍需业务层补齐。

IMPO可以给两端分别发布同一故事。相同规范化内容产生相同content_sha256/story_id；version是设备本地序号，不单独用来比较跨端内容。每台保存最新一篇，最多3000字符/12000字节；发布不播放。语音会话首次impo_story_get固定当次版本，问答/继续讲依赖模型上下文；会话结束清缓存，无精确播放进度或跨设备断点承诺。

## 运行与验收

- Reachy：`impo-reachy-gadget.service`，原节点 `homelink-c7e273`；配对和身份文件更新前后指纹相同。`link-state.json` 记录实际注册 ACK 和加密通道探测；`uplink-status.json` 记录任务订阅状态。LifeLike 控制、媒体连接分别查看其原状态接口。
- 小微：Mac 登录项 `ai.impo.xiaowei-mini2`。`service-status.json` 同时记录共用核心版本、注册、任务订阅、连接探测和观察时间。设备自身在线状态另以该盒子实际读回为准，不能用桥接进程在线推断。
- 自动验证：适配器全套498通过、2跳过、286子测试；Runtime相关68通过，机器人本地新客户端9通过；Gateway专项与CGO关闭环境的vet通过；部署镜像使用含Opus构建环境完成Linux CGO构建。实网两边注册、回复订阅、加密探测、LifeLike双通道/本机绑定已核验。偶发超时可自动恢复，长期稳定性、新双向语音和故事现场听测仍分别验收；未为本次验收派发运动或拍照。
- 小微原盒子 `f17c0a1a5628d2ad` 的本地测试 CA 和服务证书已续签至 **2027-02-14 17:35:11 北京时间**，沿用原 CA 公钥、服务器密钥和地址范围。仅更新该盒子的 CA 包，设备返回 commit 成功；未改设备端点或固件。8766/8767 的实际 TLS 校验及盒子 `connected=1 active=0 uploading=0` 已验证。仍依赖 Mac 开机、当前局域网地址、USB 播放唤醒和测试证书的维护。

重连修复同时覆盖本机端口关闭顺序、旧连接不得取消新轮、原生客户端EOF检测与5秒重新绑定、可选任务订阅的同链路恢复；不重放已消费请求。Gateway的MySQL终态/投递箱额外保存原结果字节并验证摘要，避免JSON浮点数重格式化破坏回执；无线上表结构变更，旧记录兼容读取，旧未知任务不重发。真实独立MySQL检查9项通过，机器人原生客户端到实际TaskPort连续30轮及重建恢复通过（隔离模拟任务，无真实云端提交）。

本次发布证据在私有 `.bridge/native-uplink-20261116/`；`.bridge/shared-bridge-deployment-20261116.json`保留为先前核心1.0.0时点。Gadget最终恢复修复前备份为机器人 `.bridge/backups/20261116T112238.432816Z`（首次bridge-10之前另有103245备份）；实际LifeLike备份 `/home/pollen/reachy_game_trial-20260929/app-v11/.impo-backup-20261116T104639Z`。Gateway部署前JSON和精确CAS变更也在本次发布目录。小微源文件、SQLite及证书先前备份保留。回退先确认无活跃操作，保留配对和已消费任务账本；Gateway仅还原本次主容器镜像，不覆盖整个Deployment或改变原侧车。

bridge-11产品绑定前备份为机器人`.bridge/backups/20261116T115148.852461Z`。若只回退本次产品绑定，恢复该备份源文件，同时恢复/移除本次新增的20-impo-product.conf，执行用户服务daemon-reload并重启原Gadget服务；保留node、pairing和任务账本。不要撤销其他产品或恢复旧配对令牌。新的产品/manifest可保留供后续修复。
