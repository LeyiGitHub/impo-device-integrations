# Emoji 设备本地选择协议 v2

## 目标与边界

Main 使用服务端统一 emoji 白名单，不再与设备逐项能力取交集。Gateway 不保存新版设备支持哪些 emoji；设备支持就执行，不支持就跳过。不是取消协议协商、身份校验、安全检查或执行回执。

输入：Main 句尾 emoji、当前认证连接、真实音频句段身份。输出：原 emoji 的 schedule，以及设备执行或跳过回执。改动范围：Runtime 词表选择、Gateway 能力卡/下发校验、Reachy 接纳与回执。无数据库变更；不部署、不控制真机，不修改旧动作轨迹或安全阈值。

## 协议

- 设备使用 presentation-capabilities.v2，capability_revision=emoji-performances.v2。
- semantic_tokens.EXPRESSION 为可选能力；无屏幕的 Reachy 不再上报此字段，也不得上报 semantic_tokens.MOTION 清单，可使用空 semantic_tokens 对象。只有 emoji-performances.v2 允许空词表，其他旧协议的必需能力校验不变。设备本地目录不传给 Gateway。
- 冻结句段卡保留 emoji_direct:emoji-direct.v1；emoji-expression.v1 卡只需 parser:emoji-parser.v1、mapping:emoji-direct.v1、max_per_run:1，不携带 emoji:<字符> 清单。
- Runtime 对 direct profile 使用服务端完整随句词表（当前 41 个，含新增😄），不因设备清单裁剪。提示词仅列 emoji，不解释每项含义。旧 emoji-map.v1 兼容分支不变。
- Gateway 校验服务端白名单、协议、Main 通道、用户禁止动作、Run 配额、有效期及原连接/句段身份；不得将“支持协议”记录成“保证完成动作”。
- schedule schema_version=2，semantic_token 保留原 emoji，不转意图。不支持协同协议的设备不发送该 schedule。
- 设备先校验原身份、版本、取消状态、容量和字段；未知或本地不可用的 MOTION token 生成 execution schema_version=4，phase=INITIAL、state=SKIPPED、reason_code=UNSUPPORTED_EMOJI。仅新版 MOTION 初始回执允许该原因，不允许伪装 COMPLETED。
- 设备传输层 token 为 1～32 个 Unicode 字符的字符串，以便未来服务端词表扩展时仍可跳过；是否可执行由本地词表决定。EXPRESSION 和旧语义模式仍单独严格校验。
- 重复 schedule 不重复动作或回执；跳过沿用原 command/plan/cue/owner 和 ACK 流程，Gateway 将结果封口为 SKIPPED，不取消语音。
- 支持的动作继续执行三层仲裁、姿态安全、原音频锚点和过期校验。未知 emoji 不触发动作回退。
- emoji 在 Runtime 与朗读正文分离，不因设备不支持而进入 TTS。

## 兼容与上线顺序

### 移除 Reachy 情绪天线姿态（2026-09-24）

- 输入：独立情绪结果、Main emoji、设备认证后的能力声明；输出：语音风格不变，仅 emoji 驱动随句官方动作。
- Reachy 删除 HAPPY/NEUTRAL 等八种固定天线角度映射，不再以 EXPRESSION 驱动前台运动。Quick、无 emoji 的 Main 不产生此类姿态，不占资源、不触发冷却。说话摆动、基础生命层、手动工具与官方动作的安全限制不变。
- Gateway 对 direct profile 不再要求全部八种表情能力；按声明提供屏幕能力卡。无表情能力时在句段接纳前移除 ScreenExpression，保留声音风格，覆盖无 emoji、Quick 及 emoji 开关关闭的情况。真实屏幕设备仍按原能力处理表情。
- 意外收到的旧 EXPRESSION 计划仍严格校验身份与字段，返回 INITIAL/FAILED/EXECUTION_FAILED，本地原因 unsupported_expression；不调用运动执行器、不取消音频、不伪报完成，重复指令与 ACK 仍幂等。不新增线协议错误码、数据库字段或密钥。
- 先更新 Gateway，再更新 Reachy 并重连刷新能力；旧 Gateway 会拒绝空词表，因此不可只升级设备。回滚时先恢复旧设备，再恢复旧 Gateway。Agent Runtime 无需修改或部署。
- 回归命令：Reachy 运行 python -m pytest tests/test_no_emotion_pose.py tests/test_presentation.py tests/test_emoji_performances.py；Gateway 运行 GOWORK=off go test ./internal/robot ./internal/phase6 ./internal/httpapi -run 'Emoji|Sentence|Screenless' -count=1。
- 不做：不关闭冷却、不放宽姿态或过期门限、不移除情绪模型、不改官方动作轨迹；此改动尚待部署后真机复测。
- 本次验证：Reachy 全量 772 passed、3 skipped、6 subtests passed；专项（调度、移除情绪、官方 emoji、三层仲裁）203 passed。Gateway 全量 go test ./... 通过（AGENT_CONTRACTS_ROOT 指向本地 agent-contracts），robot/phase6/httpapi 三包 go vet 通过。首次无监听权限的本地 HTTP 失败已在授权环境重跑通过；旧情绪组合测试已改为无情绪动作测试并保留可达性、到位、安全与取消断言，旧天线连续保持测试替换为拒绝旧指令、不影响音频/后续 emoji 的测试。尚未部署或进行真机验收。

Gateway 同时接受 emoji-performances.v1 与 v2。旧 v1 连接仍保留其原清单及冻结前检查；新 v2 无逐项清单。先部署支持 v2 的 Gateway/Runtime，再更新设备并重连，旧进行中命令仍按原版本校验。不把 v1 静默改成 v2。

## 验收

1. 无 emoji 清单、仅 direct 协议卡：Main 提示词包含服务端全部词表。
2. 任意 Main 句段，包括跨 chunk 的 ZWJ emoji：标记与原句绑定，TTS 文本无标记。
3. 新版设备连接快照没有逐项 emoji 清单；允许冻结服务端已知 emoji。
4. 设备本地缺该 emoji/资源不可用：不执行，恰好一个 INITIAL/SKIPPED/UNSUPPORTED_EMOJI 回执，语音绑定仍有效。
5. 同命令重放不重复，未知服务端 token、Quick、禁止动作、过期及身份冲突仍不能授权动作。
6. 旧协议测试继续通过；真机播放与动作需单独部署后验收，离线测试不代表物理完成。

离线命令：
- Runtime：GOWORK=off go test ./internal/application ./internal/domain ./internal/transport/grpc ./internal/runtime/presentation -run Emoji -count=1
- Gateway：GOWORK=off go test ./internal/robot ./internal/phase6 -run 'Emoji|Sentence' -count=1
- Gateway HTTP：GOWORK=off go test ./internal/httpapi -run 'Test(DirectEmojiCard|Sentence|Phase6Sentence)' -count=1
- Reachy：python -m pytest tests/test_emoji_performances.py tests/test_presentation.py

## 本次离线验证（2026-09-24）

- Runtime 四个相关包的 Emoji 测试通过；模块 go vet ./... 通过。
- Gateway robot/phase6 的 Emoji、Sentence 测试通过；HTTP 独立能力卡/快照测试 TestDirectEmojiCardDoesNotAdvertiseIntentOrConstraint 通过，确认无逐项清单；三个相关包 go vet 通过。
- Reachy 上述两个测试文件：145 passed。包含支持动作的原流程、缺少资源/未知 emoji 跳过、重复命令以及语音绑定保留。
- 需要监听 socket 的 HTTP 集成测试受当前环境 bind 权限限制，未完成；没有修改测试绕过真实连接验收。
- make scan / codegraph-sync 分别缺 ast-grep / codegraph，不能声明通过；指定 Go skill 本机不可用。
- REG-DEVICE-001 L2/L4/L5 诊断为 UNEVALUABLE：未连接 live adapter，不算真机验收。
- 默认 Go 缓存目录写入受限，测试改用临时 GOCACHE。未部署、未操作真机、未推送；现场行为仍是已部署版本。
