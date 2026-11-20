# LS26 唤醒时钟偏差修复（2026-10-22）

## 故障与修复

test 环境设备尾号 d4ad 于北京时间 10:08:30 上报关键词唤醒，`accepted=false`、`clock_skew_ms=5839`。10:08:32 的“你在睡觉吗？”与 10:08:41 的“你是在睡觉吗？”均正确识别且 should_submit=true，但被 explicit_wake_required 拦截，未进入 Runtime。

旧 Gateway 的硬件唤醒未来时钟容差仅 5 秒，导致这次真实唤醒失败。将唤醒专用容差调整为 30 秒，仍严格限制服务端授予的唤醒有效期不超过收到事件后的 30 秒，且不超过设备事件原有效期。一般设备观察事件仍使用原来的 1 秒未来容差。会话、连接 epoch、递增序号、事件 ID、单次消费、过期与重连隔离全部保留。

wake_attention_ack 与日志新增 reason_code；日志增加 max_future_skew_ms，区分时钟超限、已过期、旧连接、重放、非法事件和正常接受。

## 设备侧排查边界

固件通过 network_probe 获取 SNTP 时间，ls_sys_get_time 从硬件 Calendar 读秒并结合 RTOS tick 生成小数部分。网络上线/部分重连路径会触发校时，目前没有常驻周期校时。用户报告时没有 USB ADB 在线，无法读取当前 RTC、最近校时日志或量测振荡器漂移，因此不把 5.839 秒偏差的物理来源标为已确认。

本修复兼容现有设备固件，修复本次已复现的唤醒拦截；不是任意时钟偏差兼容。超过 30 秒的未来偏差或已过期事件仍拒绝。若偏差持续增长，需连接设备采集时钟与校时记录，再处理固件计时/周期校时；不应继续无界扩大 Gateway 容差。

## 验证

- 先新增 5839ms 与 30s 偏差回归，旧代码均失败；修复后通过。
- 精确原问句通过真实 wake_attention 处理与 ASR 准入路径，重复事件不能再次授权下一句话。
- 覆盖 30s 边界、30001ms 拒绝、慢 29s 的剩余有效期、过期唤醒、重放、会话/连接隔离及既有连续对话场景。
- 测试命令、完整测试结果、发布 SHA、镜像与在线回执记录在工作区私有取证目录 `.local-run/ls26-no-reply-20261022/`，不能以源码修复或云端健康代替真机播放验收。

本机专项与 race、go vet 已通过。首次广泛回归显式设置 ARCS_MINI_ROOT 时，既有 TestSentenceScheduleAgainstFirmwareDecoder 引用已不存在的 apps/arcs-mini/services/service_presentation_schedule.c 而失败；未修改该可选测试，使用其默认未设置固件根路径的跳过机制另行验证 phase6。主机没有 libopus，主机广泛回归跳过 TestXiaozhi；另在已有 Go 1.26.4 + libopus amd64 测试镜像中验证完整 CGO/Xiaozhi 路径，结果见取证目录。
