# 王道长盒子原生扩展

> **历史固件扩展，已暂时放弃：** 此目录配合旧盒子桥接服务使用，最终采用 [ARCS 原生直连固件](https://github.com/LeyiGitHub/impo-arcs-mini-firmware)。下文为历史版本与验收记录，不是当前部署入口。见 [方案状态](../../../docs/CONNECTION_STATUS.md)。

当前0.3.6：快速受理后释放语音工具，ACK后台等待原任务，按任务ID幂等交付结果；查询旧结果附原需求描述。CP独立读回、非CP相等及ACK1/1通过，124项基础检查（2跳过）、0.3.6专项35项和ACK41项通过。两条不同的真实设备查询已分别委托并返回，原看人任务与听感仍待现场复验。证据及限制见[当前能力](../../docs/WANGDAOZHANG_CAPABILITIES.md)，以下为历史记录。

2026-11-19 王道长0.3.5：修复长任务的语音工具占槽。先回传受理状态并释放原工具，ACK在后台等待同一任务结果；新独立指令可继续委托，不凭旧对话断言忙碌。原结果查询返回状态快照；迟到结果缓存保留，新输入可取消迟到播报但不删除结果。排队也计入90秒总时限，并受原请求剩余有效时间限制；未知不重发动作。 目标固件与ACK已更新、独立读回通过，124项本机检查（2跳过）、ACK41项通过；真实连续语音回归待补。详情见[当前能力](../../docs/WANGDAOZHANG_CAPABILITIES.md)。

当前0.3.4：终态结果可在原语音会话结束后由原生聆思TTS读原文；同语音活动、新输入取消、原生已回复抑制重复、等待空闲和30秒过期保护；故事排除。CP 3,321,652字节，SHA256 `5bd35fab57663c0fcdac211ad4e9de1e29481c01b3371881ec0870336ff4787b`，独立读回及非CP相等通过。119项本机检查（2跳过）、提示专项35项（2跳过）、ACK36项通过。真实只读语音查询已触发原生TTS取URL及播放器PLAYING/STOP，人工听感待回。以下保留先前版本证据。

当前0.3.3：修复模型在impo_delegate未结束时提前调用task_result收到busy错误。最多8个只读等待者加入同一任务，结果按各自call_id和原工具名回复，不新增动作或混入不同task_id。CP 3,320,076字节，SHA256 `5cd33d2e6aa68d4b2301dc81de6247366cf9bc4b7a392158bfab55c74d82ff94`；独立读回及非CP相等通过，119项本机检查（2跳过）与ACK36项通过。官方云和ACK已连，实际口播复验待反馈。唤醒词用户已改回“王道长”。

当前0.3.2：端侧异步工具保护延长至110秒，ACK等待最多95秒，覆盖90秒任务及回传；未知返回明确说明可能已经执行，只查原任务，不重发。原工具名与权限保持。CP 3,319,596字节，SHA256 `263c373264779e171c4178ac4e8cff8bf9eaff2f3f8ecd72b2d37a2cd1dda639`，单次写入、独立读回及其他分区相等通过；ACK和官方云均在线。119项本机检查（2跳过）、ACK36项通过；真实66秒场景的结果口播复验待反馈，见[当前能力](../../docs/WANGDAOZHANG_CAPABILITIES.md)。

当前补充更新0.3.1：新增无参数`task_result`原生工具，只读查询同芯片、同启动最近IMPO任务；不创建或重做动作，未知或无任务不补拍。原`impo_delegate`、`impo_task_result`、`story_get`名称保留。CP 3,319,076字节，SHA256`3ceeb8706118195a2f29a8b419e36195f28a94ff0127b7b2da1f10df69d3b564`；实际单次写入、独立读回一致，其他分区相等。117项本机检查（2跳过）、ACK专项34项通过。连接恢复和现场听测记录见[当前能力](../../docs/WANGDAOZHANG_CAPABILITIES.md)，以下为此前版本证据。

当前0.3.0已部署：CP 3,318,036字节，SHA256`43acb730dca8669b8bc6de18b2d5e3777a6ce90e9a021165a5b37294a9a4710e`，独立读回及其他分区相等通过。原生新增无参数`story_get`，从ACK取得最多3000字完整稿件供当前原生会话讲述与问答；原有`impo_delegate`和`impo_task_result`不变。网络reply仅在0.3.0握手后放宽为20kB，故事回执最多16kB；其他有限RPC和上行4KiB边界保留。用户确认原生聊天正常、云端故事可听见。Dev revision6共13命令/8场景，含story.*播放控制；完整验收和限制见[当前能力](../../docs/WANGDAOZHANG_CAPABILITIES.md)。

此前0.2.5维护阶段：CP 3,316,900字节，SHA256 `bbd555f22fe0d296327be6333672911366221e0f03a57960c863cd0aaecb13e4`，单次写入成功、独立读回一致，其他分区逐字节一致。正式IMPO健康查询已通过HTTPS完成，匹配同一芯片和新启动ID。该版修正SDK非标准time()返回类型/单位引起的联网门禁，并补充独立连接的UTC证书日期校验；目标构建、本机104项检查（2跳过）及ACK Linux专项23项通过。独立供电冷启动与云端播报听感待现场复验；此前原生卡住根因未确认，用户手动重启后在0.2.4已恢复普通回答。见[网络部署与维护证据](../../docs/WANGDAOZHANG_NETWORK.md)。

此前0.2.4 ACK网络版已由用户确认断开电脑USB、独立供电后语音控制Reachy点头和普通聊天正常，后续重新上电曾失败，该次成功不等于长期稳定。Mac桥接已停用。`network_bridge.c`通过HTTPS主动连接ACK，`native_bridge.c`共用有限RPC和原生MCP工具；0.2.5保留此路径。下方0.2.3/USB说明保留为历史。

0.2.3真机已写入并独立读回；实际长pending与780字节中文回执探针均得到明确协议响应。用户已确认实体唤醒后“在听”正常，语音查询经IMPO得到“瑞奇在线”并在追问后由盒子读出；进一步确认语音“让瑞奇点一下头”使Reachy实际点头。点头未自行播报，用户明确以实际动作为该项验收标准。平台报告回位偏角6.4°略超6°容差，不声称精确回位通过。自动连续结果播报仍有限制。详细观察与历史失败见项目USB实测记录。

0.2.3 修复实际控制台输入长度：LetterShell将ADB shell总缓冲区分给当前输入与5条历史，原2048字节只允许约340字节命令，无法承载真实中文工具回执。安装器将应用的`CONFIG_ADB_SHELL_BUFFER_SIZE`设为12288，单命令2047字节，可完整容纳1900字节base64协议载荷；SDK源码不变。`hello.command_encoded_max=1900`参与主机握手。真实LetterShell解析器回归测试覆盖旧配置失败与新配置完整接收，实机部署和会话恢复另计。

0.2.2 修复了18秒原生工具等待提前终止IMPO任务的问题：任务由独立90秒期限管理，pending/submitting返回原task_id，`impo_task_result`继续查询，禁止重新委托原动作。0.2.1实际短句已由用户确认完整听到；原生语音到IMPO查询首次已抵达并产生正确平台回复，0.2.2结果回传仍在真机复验中。

基于 [LISTENAI/arcs_mini](https://github.com/LISTENAI/arcs_mini) 的固定版本 `76ce8f9bd6301ea4b379a25297c57fa02833393f`（mini-v3.1.0-r2）。扩展仅加入应用模块，不替换聆思对话服务器，也不修改产品凭据、唤醒词资源或角色绑定。真机验收以 `SOURCES.json` 和项目当前状态记录为准，代码存在不代表已经部署。

`native_bridge.c` 提供有限RPC和原生 `impo_delegate` / `impo_task_result` / `story_get` MCP工具，`network_bridge.c`提供独立密钥鉴权的出站HTTPS交换。工具参数是当前聆思模型提供的设备需求，不作为逐字ASR。ACK中的`impo_devices.wangdaozhang_service`复用这只盒子现有的独立IMPO配对，通过IMPO当前设备目录选择Reachy等目标，结果返回原生工具调用。每次工具内最多等待20秒，并按固件剩余25秒期限预留4秒回传；仍未拿到结果时返回原task_id，由只读结果工具继续等待。IMPO任务保留至独立90秒期限，不因原生单次工具等待结束而取消。未知结果不重发。没有另开聆思设备会话，也不轮询旧对话执行动作。

支持的控制为健康读取、音量设置、最多80字符的中文短句播报、停止本次IMPO播放、查询播放状态。当前播报由ACK复用内部TTS、转换为16kHz单声道WAV，再由盒子下载并通过自身扬声器播放，音色可能与当前原生角色不同。播放占用由固件中的owner/generation标识隔离；原生聊天优先。停止命令只取消本扩展拥有的播放，不结束原生聊天。旧USB版短句已有人工听感确认，网络版有固件completed，听感独立记录；停止的实际中断和音量修改尚未现场验证。0.3.0另提供story.*发布与控制；不提供任意URL播放接口。

网络命令通过固件握手回读真实芯片、协议版本和本次启动标识；每次请求都有唯一ID和期限，发送前消耗命令、回执丢失不重发。ACK持久记录操作和任务。固件接收、固件播放完成和人实际听见分别记录。运行只依赖盒子/目标设备各自联网及ACK桥接正常；固件中的有界shell RPC仅保留为维护入口，正式服务没有USB运行路径。

安装模块到源码后，使用官方工具链构建；macOS 可使用官方 `arcs-builder` 容器：

```sh
python firmware/wangdaozhang/install.py --source /path/to/pinned/arcs_mini \
  --network-host gateway-test.dbpi.cloud \
  --media-origin https://gateway-test.dbpi.cloud/impo-wangdaozhang/media
# 在固件源码根目录、官方构建环境中运行：
./build.sh -S ./apps/arcs-mini -B build-impo -t mkhdr -DBOARD=arcs_mini
```

`mkhdr` 目标同时生成并修补镜像头；仅构建 `arcs-mini` 目标会留下未修补的镜像，不能用于烧录。3.0.2 升到3.1.0使用官方配套 AP 与扩展 CP；官方分区表的 OTA 标签也包含这两个程序。保留原 Boot、唤醒词、资源和 KV 分区，先备份并确认恢复方案，写入后独立读回校验。

主机配置参考 `config/devices.wangdaozhang-native.example.json`，专用服务入口：

```sh
python -m impo_devices.wangdaozhang_service --config /private/path/devices.json
```

`tests/test_wangdaozhang.py` 检查传输身份、期限、播放归属、持久去重、媒体入口和任务来源；`tests/test_wangdaozhang_native.py` 用真实 cJSON 和原扩展 C 代码做带内存检查的协议测试，硬件 API 使用替身。这些测试均不能替代盒子发声、原生唤醒和 Reachy 端到端验收。

2026-11-18后续现场更正：聆思云资源更新后，原生角色及唤醒词已变为“小周”/“小周小周”，用户明确接受当前角色。IMPO显示名仍为王道长盒子。0.2.2第一次结果回传复验仍失败；host曾使用两秒pending诊断，0.2.3修复真实控制台容量后，用户确认追问能够读取原任务结果。当前host改为最多20秒工具内等待，点头任务约19.6秒收到IMPO结果并获固件回传接受；用户确认实际点头但未听到自行播报。不能由后台reply_received或固件接受代替人工听感与动作确认。
