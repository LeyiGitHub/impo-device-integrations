# Reachy 象棋解说与连续追问修复

范围：ACK `test`、Reachy `192.168.31.33`。沿用设备原有人设与当前棋局；不使用旧 agent-service，不放宽音频轮次或打断保护。

## 原因与修复

1. 应用解说结束只清理 `phase6TurnInFlight`，没有结算 `phase6TurnCompleted`。随后语音沿用已经被 Runtime 替换的 canonical turn ID，被语义 EOU 以 `stale_admission` 拒绝。应用事件现在复用语音回合的归属校验与结算流程，成功和失败都结束本回合，迟到的旧回合不能结算新回合；同时清除不属于应用事件的旧语音续说缓存。
2. 上游已经传入当前音频 epoch，但 `phase6ApplicationEventAdmission.FinalTurn` 仍写死为 1。设备唤醒/待机切换后，已生成的解说被 `stale_audio_epoch` 拦截。现在保留本次输入 epoch，并拒绝缺失或不匹配的 epoch；没有移除播放侧保护。

修复提交：`332ce96`，分支 `codex/gateway-v2-cutover`，已推送。

## 自动测试

- 新增应用解说成功/失败后连续追问、迟到完成不影响新回合、epoch 2/7/19 传递与错误 epoch 拒绝测试；修复前可复现失败。
- 本机连续对话、续说、输入上限、应用事件等定向测试连续 3 次通过；相关 `go vet` 通过。
- 使用 `AGENT_CONTRACTS_ROOT` 指向本机实际 contracts 后，`internal/phase6` 全部通过。
- Linux amd64、CGO/Opus 开启的同组定向测试通过。
- 不声称全仓测试通过：本机全量 httpapi 测试在禁用 CGO 时有依赖 Opus 的失败，生产镜像保持 CGO 与 Opus。

## 发布与实机验收

已发布 `test-20260928-332ce96@sha256:75c2830cead6df220711db552dbdf32e9c53b388b6ce93eb36e70f9a70398f93`。远端 manifest 为 linux/amd64；Deployment Ready/Available/Updated 均为 1；Reachy 自动重连，控制与媒体链路均在线。

2026-09-28 19:53–19:56（Asia/Shanghai）实机证据：

- 经电脑扬声器正常唤醒，麦克风识别“你每走一步都说一句”“带一点解说”。`run_d20df9cf3d8b3f8e9c1efe2fdb683721` 调用 `set_preferences` 保存 `commentary=each_move`，工具成功；两个回复分段均有 `ACTION_STATUS_SUCCEEDED / terminal_kind=playback`。
- 真实落子触发应用事件，`run_45cd48159b604bb817c07b7d39ab817a` 生成“炮8平6，俺老孙把炮横到这边来了。该你了，红方落子。”，解说接口 HTTP 200，两个分段均取得实际播放成功终态。
- 现场继续交互后，语音 EOU 使用新的 `agent_turn_...`，而非上一应用事件的 canonical ID。后续棋局追问 `run_2c0efffef97819c493f6b37d67283bfa` 有自然人设回答，四个语音分段均实际播放成功。
- 上线后本次观察窗口没有 `stale_admission` / `stale_audio_epoch`；Reachy `playback_failures=0`、`last_error` 为空。

验收边界：上述实机处于 audio epoch 1；epoch 2/7/19 已有自动回归，但现场用户正在使用，未强制待机再唤醒作多 epoch 实机测试。没有声称长时间、所有打断场景均已覆盖。测试期间未代替用户落子、重开棋局或修改人设；现场用户继续走棋。

回滚仅替换 `test/device-gateway` 的 `gateway` 容器镜像，保留配置与 `install-ico-decoder`：

`lifelikecloud-dev-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/device-gateway:test-20260928-67ebd5d@sha256:f3ffff9e59959b93aa091e947704c81c8379eeedc7f6c14ef46172585787482d`
