# Emoji 直达官方表演：本地部署与真机验收记录

日期：2026-09-24。目标为用户指定的 `192.168.31.179`，硬件 `e3e800a52457e187`，设备 `REACHY-YF-150926yf001s`。同网发现另一硬件，未操作。

## 部署边界

- 输入：Runtime `569a291`、Gateway `8475ad0`、Reachy `a57f5e3`，及本记录描述的 Gateway 出口修复。
- 输出：三端本地运行版本与分层验收证据，不推送、不发布生产。
- 涉及代码：`internal/httpapi/phase6_sentence_egress.go`、对应出口测试；其他仓库本轮只部署先前提交。
- 协议：沿用 `emoji-direct.v1`、`emoji-performances.v1`，schedule 的 `semantic_token` 是原 emoji；无新增字段、无数据库迁移。
- 不做：不升级 SDK/daemon/固件，不改身份、人设、音色、唤醒模型、鉴权或运动安全门限；不将静默策略绕过。
- 安全/隐私：密钥只在进程内使用，备份权限 0600；按测试设备、连接、Run/cue 筛选证据。真机前已提示留出活动空间。

## 部署结果

| 组件 | 结果 |
|---|---|
| Runtime | `569a291`，PID 40512，19083/19084 健康；原环境保留 |
| Gateway | `8475ad0` 加出口修复，PID 41914，28080 健康；原环境保留 |
| Reachy | `0.16.7` / `a57f5e3`，PID 10874；SDK 1.8.3、daemon 1.10.0 / PID 925 未变 |
| 设备配置 | 身份、配置、唤醒模型、systemd unit 哈希不变；待机启动双通道正常，capture=false，上传 0 |
| 资源 | 81 条官方录制完整校验，53 组目录、40 个 Main emoji 白名单；不播放官方音效 |
| 其他本地服务 | 调试页、LLM、Profile 等监听 PID 不变 |

候选先在设备隔离目录测试、鉴权和构建 wheel，再备份/激活。机载 wheel SHA-256：`741fbe9116c9bf013549dbe26096cf633627df2a78c857647e594515426305c0`。

备份：设备 `/home/pollen/reachy_gateway/deployments/20260924-emoji-direct-v0167/backup`；本机部署记录 `/private/tmp/emoji-direct-deploy-20260924.ViBeZe/`。回退须先恢复 Reachy，再回退 Gateway/Runtime；不重放旧计划。

## 发现并修复的服务端遗漏

修复前 Run `run_7f3867a75396a332ec43bfd1a45a6d60` 已有 `emoji_admitted`、`mapping_version=emoji-direct.v1` 和 `🎉`，原音频也完整下发，但 Main 没有 schedule。

原因：实际 Media 出口将 `Intent=INTENT_NONE && ScreenExpression=""` 当作纯音频。新 emoji 路径恰好不再填旧意图，同时清除竞争的表情 cue，因此被误跳过。修复为只有 **Emoji 也为空** 时才走该分支。冻结、持久化、原 socket/批次栅栏和失败降级仍执行，不扩大接纳范围。

新增实际 Control/Media 双 WebSocket 回归，覆盖 `🎉`、`🙏`、`😮‍💨`：先复现三项失败，再验证 schedule 是单个 MOTION、无旧动作约束、音频段身份保留、插话后旧 PCM 被拒绝。既有无动作音频路径保持通过。

```sh
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts GOWORK=off go test ./...
GOWORK=off go vet ./...
GOWORK=off go test -race ./internal/httpapi -run '^TestSentenceEgress' -count=1
```

以上均通过。Reachy 机载全量：685 passed、6 subtests passed、8 个 GI 弃用警告；模型加载/真实 Gateway 鉴权/pip check/compileall 全通过。离线通过不等于全部物理动作验收通过。

## 真机已核实结果

使用真实模型、TTS、下行 Opus、机载播放器和执行器，输入来自 Gateway 文字调试。临时过滤本设备语音入口，不代表硬件麦克风停采；不作为真实声学插话验收。

| 用例 | 证据与结论 |
|---|---|
| 无 emoji 普通回复 | Run `run_2a1f42670c3aa1986998cc7868438d15`；Quick/Main 两段远端播放 completed，下行增量 279360 字节；无 emoji 官方动作 |
| 修复前已接纳但未下发 | Run `run_7f3867a75396a332ec43bfd1a45a6d60`；语音完整，emoji 动作漏发，已由出口修复解决 |
| 非首 Main 句段 emoji | 修复后 Run `run_7cb3bc88af12b04084cef6cad701ddd0`；Main `:speech:4` 的 `🎉` 对应单个 motion cue，原文 emoji 不进入 TTS，选择官方 `enthusiastic2`；前面三段不变成该动作，验证原句段绑定与直接选择 |
| 完整官方动作 | 上述 cue `motion_ff8d5f4893fbac61331661b33dcf72467561ff5b0b302133ef1770854d3b478f` 在 official_selected 后约 3515 ms 被起动门限取消，`local_reason=CUE_LATE`，CANCELLED/STORED，未有 STARTED/COMPLETED；**不能算完整表演通过** |
| 语音与基础生命 | 上述 Run Quick + 4 个 Main 音频段全部物理播放器 completed，下行增量 2074560 字节；播放失败/丢帧仍为 0，取消后 claims=0，gaze/breathing 恢复，无姿态或协同故障 |
| 热启动对照首次 | `agent_turn_1790253854460788000_4367` 被 FastDecide 判 SILENT，无 Main/新音频/动作，不作为动作失败或热启动通过 |
| 同连接再唤醒对照 | Run `run_7520eb15b0e8f9ff02dda23098618ecb`，Main `:speech:2` 的 🎉 选中 `enthusiastic1`，仍在 official_selected 后约 2613 ms 因 CUE_LATE 取消；因此不能归因于仅首次模块冷加载。三段远端语音完成，下行增量 854400 字节，取消已 STORED，无故障锁 |
| Gateway 更新重连 | Reachy 未重启，自动重建双通道至 `sess_1790253673681134000_5`，协同上下文正常，无 INVALID_CONTEXT |

一次测试发送前设备已经自动待机，未出声，该样本排除。测试器已添加 conversation 前置检查；临近自动待机的样本仍需与会话状态共同判断。

完整官方表演、动作中取消、复合 emoji 真机物理执行、真人听感/外观确认仍不得宣称通过。下一步应量化并前移完整轨迹纯计算/资源准备，不能延长 250 ms 起动窗口、放宽姿态门限或截短录制来掩盖。

同连接再唤醒后语音正常出声，原始 emoji 保持到设备；两轮有效官方动作都未到首次物理写入，故没有可用于“动作进行中插话”的有效样本。热启动对照还有一条独立的普通表情 cue 被 foreground_cooldown 取消，不把它当作官方动作失败的原因。

本次结论：部署与语音链路自检通过；真实 emoji 出口遗漏已修复并复测；**完整官方动作验收未通过**，需继续优化设备纯计算准备时序。未放宽任何门限，未使用重启清除物理故障，未伪报完成。

收尾已核对：同一新连接仍在线，standby/resting，capture=false、speaker=false，claims/running/pending_receipts=0，posture_error=null、faulted=false，播放失败和丢帧均 0。Gateway 语音入口过滤恢复原 false。最终 Gateway 二进制 SHA-256 为 `3027dae53372f62a0cdb8ef1470d962d15b38fcc574f9367e54f5fbcfed7ad41`。

修复前后原始证据分别保存在本机部署目录根目录与 `post-fix/`。服务端时间为 UTC+8，机器人日志本地字符串有时区差异；关联采用 command/cue/delivery、设备 monotonic 和 Gateway 时间，不直接相减两端本地时钟。
