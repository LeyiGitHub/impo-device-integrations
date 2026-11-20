# 本次实施与验收记录

2026-11-03 15:22 LS26更新：g88后续“欢迎回家”设备播放及用户正常听测通过；两条不同新invoke各自原ActionID独立GET completed，严格TTS/PCM/EOS/设备开始完成证据匹配。新fresh context显式ENDED/standalone且opaque proof与两条原操作完全相同，ENDED准入独立匹配通过。两次真实getter均20，未设音量。实际两组新health→say，不能记录为仅一次派发，来源/点击和听到次数不推断；root从未Send/重发。单次派发、独立供电/Mac关机/iPhone/完整设备语音往返仍未验收；原14:29失败及首句“连接成功”验收均保留。详见[完整新证据和边界](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 15:13 更新：g88盒子已重连、原Gadget注册、实时普通say准入通过；实际ACTIVE，ENDED回归仍未验收。root的新03因UI控制冲突未发送，账本确认无新增say；已请用户在真实Impo原LS26会话单次health→“欢迎回家”并报告现场听测，尚无本轮新的播放/听测证据。见[最新LS26验收](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 14:56 后续修复部署：结束对话后的新独占播报准入及安全错误诊断已完成源码/模拟、跨语言、并发、原生镜像和独立制品核验，更新至云端g88，原身份和存储保留。新设备实机/现场验收尚未通过：部署前目标online=false，容器ready不能代替设备连接或声音，原welcome未重发。旧“连接成功”一次实机+听测记录仍有效；完整证据及新现场流程见[LS26最新播报记录](LS26_SPEECH_ACCEPTANCE.md)。

2026-11-03 14:33 后续验收未通过：真实Impo单次“欢迎回家”在适配器保护预检返回unsupported_voice_contract/not_dispatched，未到设备播放。当前已直接核实ENDED逻辑会话与正常control/media之间的准入缺口，修复及再次实机验证待完成；没有重发。下述“连接成功”仍是有效的一次完成及人工听测记录，不能推广为闲置后稳定可用。详情与原始证据见[最新LS26播报记录](LS26_SPEECH_ACCEPTANCE.md)。

## 2026-11-03 首台 LS26 最新验收

**真实桌面 Impo 发起精确播报，设备播放完成及人工听测均通过。** 原 Gadget 云端链路先只读 health（设备音量20），随后单次播报“连接成功”；14:16:18.553 CST 完成，原 ActionID 独立 GET 确认 `completed / device_playback_completed`。用户明确确认听到了完整原句。未终端预播放、未重发物理动作、未用 USB/Mac 扬声器或设置音量。

| 验收层 | 最新 LS26 结果 |
| --- | --- |
| 模拟验证 | 协议、播放协调与去重验证通过；与实机证据分别保存 |
| 真实平台协议验证 | 原产品 dev revision3，仅 health+say；原 node 云端注册、真实桌面 Impo 调用通过 |
| 设备设置及读回实机通过 | 历史 USB 80→75 + 新 shell KV 读回通过；本次网络 getter 读回20，**网络 setter 未启用/未验收** |
| 设备真实播放完成 | 通过；原 ActionID 独立查询，TTS、PCM/EOS、设备 started/completed 匹配 |
| 现场物理效果通过 | 通过；用户亲耳听到完整“连接成功” |
| 独立供电/Mac关机/iPhone Impo | 未验收；控制已迁云端，盒子可能仍由Mac USB取电 |
| 完整设备 ASR→Impo→语音回复 | 未接通；此次仅精确文本播报 |

当前试运行授权至 **2026-11-03 20:25 CST**，长期续权未实现。Gateway generation86 已部署，冻结源码尚未合并 dev_v2；原 SDK/vendor 与 Reachy 实现未修改。原始 IDs、回执、人工确认及边界见 [LS26 精确播报验收](LS26_SPEECH_ACCEPTANCE.md)。以下2026-11-02内容保留为历史记录，较早“播报未实现/云端未部署”不代表当前状态。

## 2026-11-02 历史实施记录

日期：2026-11-02，Asia/Shanghai。以下状态只对应本次新设备工作；原有 Reachy 历史验收不能替代 Arcs Mini、ESP32-S3、摩突突或 iPhone 验收。

最新接续摘要见 [CURRENT_STATUS.md](CURRENT_STATUS.md)；历史尝试保留在下方，不覆盖最新实查结论。

## 当前阶段

| 阶段 | 实际完成/关键文件 | 当前验证 | 缺口与下一步 |
|---|---|---|---|
| P0 | `IMPO_PROTOCOL_AUDIT.md`、`DEVICE_SERVICE_AUDIT.md`；固定官方 SDK/合同 commit，查实际 Gateway/固件路径与 git；独立路线判断 | 服务或协议验证通过，尚未实机验证：公开测试入口严格 TLS 到达应用；源码合同已核实。云账号/租户/当前会话未确认；USB硬件已另行实查 | 确认真实实体/账号与内部访问；不依赖已不存在的历史 databerrypi 路径，不使用退役 kubeconfig 结论 |
| P1 | 既有适配加 `usb_acceptance.py` 固定计划、写前值检查、匹配响应留证、新 shell 独立读回 | **设备设置及读回实机通过（KV 范围）**：21:25:54，真实桌面 Impo→This computer→指定 LS26，80→75，服务 ACK 和新 shell KV 均为75。此前一次失败明确未下发，已归档，不重放 | **现场物理效果待人工确认**；独立 Gadget 产品/manifest/key/配对及桌面health已完成；iPhone入口和现场听测未完成。云路线另缺账号/租户/当前会话与私网访问。精确文本播报未实现 |
| P2 | `turns.py/chat.py`：ACK parent/message ID 隔离、多消息、乱序、取消墓碑；同一 Noise 会话的有界订阅和一次文本提交 | 真实平台协议验证：已用当前聊天模块完成手工文本提交/订阅往返；硬件语音往返未实现 | 缺最终 ASR 事件出口、单轮 owner 接口与唯一播放通路；已收到平台最终文本；未接设备ASR/TTS。没有切换或旁路现有 LifeLike Agent |
| P3 | `phone.py`；新增 Linux Compose 和官方 amd64/arm64 子镜像摘要，要求显式平台/私有目录 | 提供者仍仅模拟验证；用户要求后已在Mac独立Linux VM部署HA：healthy、账号完成、私人HTTPS200/TLS0。Desktop及原BuildKit保留 | 用户正在完成Companion、权限与蜂窝检查；HA访问令牌已验证；待唯一tracker/notify绑定。尚未查询真实手机位置或发通知；Mac休眠/重启恢复未实测 |
| P4 | 3 台独立配置槽、别名/归属/允许目标校验；`core.py` 路由风险测试 | 仅模拟验证；第二三台接入与真实互控未实现 | ESP32 板级参数、摩突突型号/现有服务未知；Impo Gadget 会话跨节点工具须实测。网络 runtime 目前只接受自身有限命令 |

**真实桌面入口→指定设备设置→新会话 KV 独立读回已通过；现场声学效果待确认。** 独立Gadget桌面health与手工文本往返已通过；iPhone和设备语音往返尚未通过。详细原始响应、失败归档和范围见 [USB 实机检查补充](USB_LS26_VALIDATION.md)。没有把 KV、ACK 或 Mock 测试当作实际响度证据。

## 已取得证据

- 实际工作区 `/Users/wyg/Documents/ChatGPT/Impo` 最初无任何 commit，已有文件均 untracked。本次保留既有工作，不创建提交或覆盖既有设备状态。仅为引导新模块在 README 顶部添加入口，并扩充忽略规则；未修改原 Reachy Python 实现。
- 最初实际桌面 Impo 版本 `0.1.43 (43)`；正常重启后已下载官方更新自动应用，现安装版本 `0.1.113 (113)`，原电脑工具设置恢复可用。Gadgets 清单实读只有既有 Reachy，状态 **Connected · Custom · Not set up**；没有重命名/删除/复用授权。Set up gadget 页要求从 iPhone BLE 配对；独立官方开发者合同另外定义无 BLE 网页授权，两者不要混淆。
- iPhone Impo `1.0 (247)` 来自用户说明，未读取目标 iPhone 型号/iOS/现场版本。公开最新源码不足以证明该构建的线上功能。
- 首轮开发者门户曾超时；后续用户完成登录，现已真实创建新产品/manifest/key、完成账号配对、桌面Gadget实查。旧公开contract的网页授权流程与当前门户不同，见追加证据。
- 首轮 USB 串口设备列表为空，PATH 未包含 adb；后续已连接盒子，并在 Android SDK 目录找到可用 adb，更正“未安装”判断。初次 USB 读取、真实 Impo 失败反馈、主机重枚举尝试和当时传输问题见 [补充](USB_LS26_VALIDATION.md)。首轮未写；本轮首次真实80→75已完成。
- 首轮 Mac Docker Desktop 的 HA 启动停留 created；无网络无挂载的 HA/已有 BuildKit 镜像最小容器也启动超时。8123未监听，尚无 HA 账号和手机绑定。已清理本次临时容器，保留镜像和空私有数据目录；原有两个 buildkit 容器保持运行。详见 [手机准备记录](PHONE.md#运行环境准备)。
- 设备网关实际分支/commit、TLS/受保护路径结果、近期 dev SLS 空查询及固件 ACK 语义，详见设备审计。SLS 空日志不能证明设备离线或归属。
- 官方 vendored SDK 48 个文件按 UPSTREAM.json 的 Git blob SHA 检查，0 个差异。
- Python 3.12.13，新建本工程私有 `.venv-impo`；实际测试依赖 cryptography 50.0.2、websockets 17.4、pytest 9.2.0。初始未安装系统服务；本轮已另行部署用户LaunchAgent与独立VM内服务，见最新摘要。
- 前阶段新模块 **100 项测试通过**（3.042s），原有 Reachy **99 项测试通过**（前阶段43.603s，本阶段未改其实现）。测试日志里的 reconnect/timeout/rejected/unpaired 是故障模拟输出，不是真实设备异常或真实取消配对。
- 新集成测试使用官方 SDK 的假 VM fixture，执行实际 Noise XX、HTTP envelope、link.register/product_id、link.invoke/result 和 chat submit/subscribe。确认原始 ID 保留、同 ID 不重做、shell 被拒、跨帧中文、pre-ACK、多回复、取消迟到回复与未知提交重启不重发；仍属于**仅模拟验证**。
- `compileall`、配置 doctor、git diff --check 通过。仓库无基准 commit，git diff 不覆盖新文件内容；新增文件另经编译、测试和人工检查。可重跑 `scripts/smoke-impo.sh`。

## 当前剩余的最少现场与账号动作

用户重启后USB已经恢复，现已完成桌面首次设置及独立读回、正式Gadget产品/配对/health、聊天模块真实手工文本往返、Mac独立Linux VM的HA及私人HTTPS。无需再次拔插或生成已有开发key。

1. 现场听测：保持当前75，使用盒子原有播放功能，区分“能发声”“能确认变小”“无法比较/暂时不能听测”。没有自动恢复80，也没有使用Mac扬声器作为盒子证据。
2. iPhone：已集中提供Tailscale/Companion安装、同账号登录、私人HTTPS、唯一名称、位置/通知权限和蜂窝检查步骤；另用iPhone Impo只查询USB聆思Gadget状态，保留实际invoke ID。待用户反馈后核对唯一tracker/notify，再做一次通知提交及独立人工听测。当前没有发通知。
3. 云/语音：仍需实际目标的云账号、租户和当前会话证据，以及持有该会话Gateway的私网/VPN/回环访问。当前ACK API超时、精确设备ID最新dev日志聚合0，不能判云离线；不公开internal/debug。

HA长期token已由用户当次批准并私存0600，认证API200；尚无mobile_app通知服务注册。USB不提供停止或精确文本播放；最终ASR、单轮owner、精确TTS/唯一播放回执仍缺真实接线。本轮未扩展第二、第三台设备。

## 实机验收表（桌面 USB 设置及 KV 读回已通过）

每条记录保存：客户端与会话、观察时间、真实 source/target、Impo invoke id、Gateway action id、截止时间、原始阶段回执语义和现场效果。日志/分享材料去除 token、精确坐标、无关对话。未知要保留 unknown。

| 项目 | 电脑 Impo | iPhone Impo | 现场效果/证据 |
|---|---|---|---|
| Gadget 独立产品/账号配对与进程重启复用身份 | **真实平台通过** | 待用户iPhone验证 | 正式产品/配对/注册/桌面health，进程重启身份一致；整机重启未测 |
| LS26 USB 身份、健康、音量设置及独立 KV 读回 | **实机通过（设备设置及 KV 读回）** | 未验证 | 80→75；ACK + 原 shell/新 shell 读回75；现场响度待确认 |
| 停止播放 | USB未实现；云路线未实测 | 未验证 | 未取得 |
| 精确文本播报到指定真机 | 未实现 | 未实现 | 未取得 |
| 离线、重复、超时、重连过期、重启未知状态 | 未验证 | 未验证 | 本地风险测试通过不算现场 |
| 普通硬件语音问答与回复回来源 | 未实现 | 未实现 | 未取得 |
| 语音调用能力、打断、断连、重复事件/回复回放 | 未实现 | 未实现 | 未取得 |
| 硬件语音→Impo→手机工具→来源硬件反馈 | 未实现 | 未实现 | 未取得 |
| A→B、B→A 名称解析与真实互控 | 未实现 | 未实现 | 未取得 |
| 车载供电/网络恢复及热点依赖 | 未验证 | 未验证 | 未取得 |

手机须记录：iPhone 型号、iOS、Impo/Companion/Core 版本、tracker/notify 绑定、权限与网络。逐项测锁屏后台 Wi-Fi、锁屏蜂窝、静音、Focus、断网/关机、关键通知权限关、App 被划掉。每项分位置查询、刷新状态、通知提交、实际听测四列记录；无需刷新成功也能通过正确降级，提交成功却未听到必须如实记录。详见 `PHONE.md`。

## 明确未完成的服务工作

开发模式可用于首台验证，不能标成生产内部控制 API 已交付。后续正式常驻：在已有 MCP 核心之上增加稳定 command/action ID、期限与实体隔离的内部窄接口；精确 TTS 与实际 playback 事件；接受最终 ASR 时冻结 Impo/LifeLike 单轮 owner 和取消 fence；认证事件出口与同一播放协调器接回。改造位置及证据已给出，没有擅自发布服务或迁移现有设备 Agent。

## 本轮续验的可追溯记录

- 最新实机请求：`usb-accept-053c43028b104d8aa6cc9d680a859da5`；设备收到时间21:25:54。先在本机只读准备，首次真正写入只由桌面 Impo 的 This computer 命令执行，经原生确认前台运行 `bash /Users/wyg/Documents/ChatGPT/Impo/scripts/accept-ls26-volume-once.sh`。没有终端预写。
- 原始设备响应：`flash get user.volume:80 success` → `set volume success: 75` → `flash get user.volume:75 success`。关闭后新 shell 的查询 `accept-readback-3204fa46af084eaaa8e6ab5d4f6538f6` 再核对芯片/版本并得到75。Getter 为设备 `lisa_kv_get_int` 路径，不是本地参数/缓存，也不是硬件增益寄存器读取。
- 更早的 `usb-accept-c217a0700cf54d1badbde2101fb77228` 在21:17:29返回 `failed, not_dispatched=true`。之后本机和真实 Impo 的只读检查均可见同一设备；原因未定位，没有改写成权限故障或云离线。只有核实未下发后，才归档旧计划并重新只读准备新请求；未知结果不可如此处理。
- 完整原始匹配响应和独立查询保存于忽略目录 `.impo-devices/evidence/<request_id>.json`，失败计划/输出保留在 `.impo-devices/acceptance/history/`。本入口属于 This computer，不伪造 Gadget `link.invoke` ID。
- USB manifest 为 `config/manifests/arcs-mini-usb.json`，仅 health/音量。正式新产品LS26 USB已创建，ID `a6a6c96d-f18d-4ab8-9fd5-6e43ea6cfc43`，dev revision1已保存。产品ID填好后才创建独立身份；正式账号配对成功，真实进程重启后身份不变且重新注册。
- 开发者门户真实 Chrome 登录已由用户完成，profile账号与桌面Impo一致。已完成产品和dev manifest真实平台保存；key经当次批准已生成私存，当前官方skill使用 `/pairings` 直接签发单设备tokens，无额外网页批准步骤。门户key具有账号级产品管理权限，没有借用Reachy凭据。命令行公共403不能当作平台离线。
- 受保护云访问重新检查当前 `lifelike-dev-ack.yaml`，API114.55.67.157:6443仍超时；未读secret、未开放internal/debug。三处真实语音接线续查见服务审计末节。
- 相关新增验证覆盖写前音量变化拒绝、固定映射/期限/小幅降低约束、旧 ID 不二次派发、新提供者独立读回；本地新模块103项通过（3.383s）。此项仍属于**模拟验证**，与上面的真实设备证据分开。

## HA 部署位置变更

用户确认没有已有常开Linux主机，要求先部署在本台Mac。已选择官方Lima 2.2.1二进制并校验SHA256，VZ虚拟机 impo-ha 使用2CPU/3GiB/16GiB稀疏磁盘、固定摘要Ubuntu24.04 arm64镜像，无主机目录挂载，只转发回环8123。这是Mac中的独立Linux来运行Container，不重试/修复Docker Desktop。已启动healthy、账号设置完成，私人VPN HTTPS实际200/TLS0；Mac睡眠/整机重启和iPhone蜂窝仍待验证。

## 正式Gadget与HA追加证据

- 正式配对请求 `9ddb78a2-51f7-4414-8425-628bd46f962b`；Gadget `4a7adfcc-0a74-8784-9872-1614ad4396b3`。21:57:39桌面真实Gadget health invoke `b20ffc78-ddc6-47eb-b789-f73572f2553b`，实际固件2.5.1-、KV75，原始getter响应已入journal。没有新setter。
- 聊天模块真实线上手工文本 request `23ef8edf-dd20-4529-a0bc-2651ba7b5c3e`，最终 `IMPO_LS26_TEXT_OK`，详见CHAT_TRANSPORT.md。硬件语音/播放没有通过。
- key、pairing与账号级API查询结果均私存0600，没有输出密钥。配对前核实目标产品归当前已登录账号。vendor不变；补齐实际Mac SOCKS代理需要的python-socks3.2.1。
- 进程重启后identity SHA不变并重新registered；初次Mac LaunchAgent以78失败（System Policy拒读Documents日志）；已用标准Library日志目录修复，正式任务现为running/registered。真实Impo在22:30通过新进程读到同芯片/KV75，invoke `f5d25953-d8ef-46dd-a12e-48da9ee5076a`。没有Full Disk Access更改，整机重启尚未测。
- HA实际部署和用户账号/私人VPN已完成，HTTPS200且TLS验证0，信任代理按当前版本正式UI确认；iPhone蜂窝/位置/通知尚未验证。详细私有证据 `.impo-devices/evidence/ha-mac-vm-20261102.json`。
- 本地模拟验证106项通过（3.109s），只用于代码边界检查，不替代以上平台或设备证据。
