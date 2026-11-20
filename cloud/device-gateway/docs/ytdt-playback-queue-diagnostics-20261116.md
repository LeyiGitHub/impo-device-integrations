# 小优播放队列失败：证据与诊断

2026-11-16，开发环境 `test`，设备 `63180b1a2805d79d`。
本次从 Gateway `dev_v2` 的 `2ab1bb4` 开始，只补充故障关联诊断；没有调整发送节奏、队列大小、编解码器或设备固件。

## 已确认的边界

SLS 杭州开发项目 `k8s-log-c5e4af67ae52f413d8f875b0a354278e6`、
`lifelike-dev-stdout`，北京时间 13:53:50–13:54:30，结合 Runtime ledger：

- Run `run_244b22439a7fe37f5527ae0fb996f8f9`，Session `sess_1794808257220117554_85`。
- Quick 使用 OPUS、24 kHz 单声道、20 ms 帧、480 ms 最大预发。13:54:08.294 发出首帧，
  合成音频共 1172.208 ms（约 59 个 Opus 包），13:54:08.995 已交付流终态。
- Quick 的 `MEDIA_PACKET_QUEUE_FULL` 设备报告时间为 13:54:09.028，Gateway 13:54:12.908 记录。
  两端时钟未经本轮校准，不能把这两个时间之差当作网络延迟。
- Main 到 13:54:11.364 才发出首帧。下一段在 13:54:12.705 开始时继承约 478.958 ms 预发债务，
  没有证据表明本次重置了跨句 pacing。
- 固件 `b91a7b73` 的 `voice_media.c` 将接收准入超时和多种入队失败映射到同一错误码，
  入队函数还可能因取消时的代次变化返回失败。错误码本身不能证明物理队列确实装满。
- 15:02 上传的设备滚动日志只覆盖约 14:53–15:02，无该次 PCM/取消/解码诊断。
  该窗口没有媒体或播放器错误记录；有 567 条 `sessions_core: no request id` 和
  5 条 `UI work queue submit lock busy, critical=0` 警告；
  不能用闲置日志证明播放正常，也不能据此还原 13:54 的根因。

因此，本次不能断言是 Main 挤占 Quick、网关无限预发、Opus 解码过慢或设备内存泄漏。
需要在再次复现后及时获取 `PCM_CANCEL_TRACE source`、`MEDIA_BACKPRESSURE_TRACE`、
`compressed admission failed`、`PCM_HANDOFF_TRACE` 和解码统计，识别最早失败的本地边界。

## 本次修改

原 `playback_feedback.accepted` 是 Debug，部署的 Info 级日志不保留完整失败关联。
新增 Warn 事件 `device_gateway.playback_feedback.failed`，保留失败 delivery 的 Run、lane、
原媒体代次、设备报告时间和 Gateway 接收时间。当前活动 delivery 与媒体窗口另用
`receive_snapshot_*` 命名，明确只是接收时快照，不能当作故障发生时的占用。
在写入 Runtime 终态前记录，以免下游阻塞延迟这条诊断。

媒体连接新增 `device_gateway.media.receive_capabilities`，仅保留数字白名单及边界内的接收容量、
准入版本广告，不记录认证 URL 或 token；明确标注 `device_advertisement_only`，不声称已经协商生效。
没有增加远端 ACK 门槛，设备窗口仍为遥测，不参与播放准入；保留媒体重连 epoch 修复。

## 验证与未完成项

定向测试以 CGO=0 在本机运行，23 个用例及子用例重复 10 轮，共 230 条用例 PASS，
涵盖迟到 Quick 失败与当前 Main 分离、Info 级诊断保留、接收广告数值白名单、
既有失败反馈隔离、跨句/长闲置 pacing、窗口及媒体恢复。
`go vet ./internal/httpapi`、`git diff --check` 通过。
本次不声称完成全量原生 CGO/Opus/race 检查，也不声称已修复物理队列故障。

测试证据：工作区 `outputs/ytdt-playback-diagnostics-20261116/`。
源码提交、部署和真机复现验收分别记录，诊断上线不代表播放稳定性已经验收。
