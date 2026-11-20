# 小优毛绒：媒体重连后回答被取消

## 现场与结论

2026-11-16，北京时间，设备 `63180b1a2805d79d`，产品「小优毛绒客服」
`prod_support_425b98a24c2841f2a4583a27bb96f59a`，开发集群 `test`。

用户报告“介绍一下自己”没有回答。现场没有打开串口或复位设备；首先读取 SLS、Runtime ledger 和 Gateway 日志。

11:29:09.583 已识别“嗯，介绍一下自己。”并提交 Runtime；
运行 `run_c7aba91362e230024bec183b31ac27eb` 的 Quick 和 Main 均正常完成。
11:29:10.885 发出 Quick 首帧；11:29:12.109 媒体连接 EOF。
11:29:15.743 重连，11:29:16.057 在恢复后的 audio epoch 2 发送 Main 首帧。
11:29:17.604 合成生产者完成后，采音恢复推进到 epoch 3；排队中的 epoch 2 PCM 随即被取消。
11:29:18.828 的设备播放终态为 `ROBOT_PLAYBACK_STOPPED`。

首次媒体 EOF 的发起原因尚未确定。设备断线诊断中的 SDK/noPoll 错误行均为 0，
不能据此断言是 Wi-Fi、供电或芯片驱动故障。这里修复的是有日志和回归测试支持的二次丢音问题。

## 修改

`resumeContinuousAgentAudioAfterMediaRecovery` 在 canonical 路径中复用回答恢复时已预留的新 epoch。
如果当前 epoch 仍被退休，则照常分配新 epoch。旧的非 canonical 路径保持原行为。
显式重置、新输入、播放代次、Recall 和已失败输出的隔离规则保留。

生产者、合成和网络接收完成均早于按扬声器速度发送完 PCM；采音恢复不能把已经接收的回答当作旧数据。
回归通过真实媒体恢复和 `finishPhase6Turn` 生命周期，检查排队 PCM 和回答终态仍有效，
并确认显式采音重置仍会隔离旧回答。

修复前新增断言失败：`capture recovery cancelled queued response audio: audio_epoch_changed`。
修复后定向恢复测试及十轮重复通过。

## 真机对照与验证边界

11:49:53.620 用户再次说“介绍一下自己。”，
`run_8045276089b7225a20766e2d0db7cd8d` 的 Quick 首帧在 1.210 秒后发出，
Main 首帧在 3.855 秒后发出。三个播放 delivery 均收到设备成功终态；用户确认先听到短接话，
随后听到完整介绍，并报告接话至少等约 3 秒、两段之间停顿约 1 秒多。
云端首帧发出时间不能直接替代人耳听到的时间。

这轮发生在本修复部署之前，且未发生媒体断线；它只说明当轮正常，不构成本修复的真机恢复验收。

源码：`be1a958c44b93f14a277e18b5d901ccdfe36d807`。
前序 Gateway 源码 `566313d` 的实物身份鉴权改动保留。只更新 Gateway 主容器，
不修改 Runtime、产品配置、旁路适配器、设备身份或板子固件。

本机缺少 Opus 的 pkg-config 环境，CGO=0 的全量测试出现 Opus 用例失败，
以及默认旧机路径下找不到契约文件；因此不能把该次全量执行记作通过。
明确设置 `AGENT_CONTRACTS_ROOT` 后，phase6 全包通过。
Linux/amd64 模拟器的 race 进程虽退出 0，却打印 `SanitizerTool: CHECK failed`，
JSON 中实际执行用例数为 0；该结果无效，不能记为测试通过。
完整 CGO/竞态验证改用原生 Linux/arm64 容器，并核对用例级 PASS 记录。
首次原生全量竞态检查发现历史测试夹具在连接启动后写 `Phase6Gateway` 配置及
`disableVoiceprint`；将配置移入既有启动前回调，并通过签名 token 初始化声纹旁路。
这部分仅修改三个 `_test.go` 文件，提交 `cc6328195d86202070d1e03cd3043278358f82b1`。
最终原生全量竞态检查通过：22 个测试包、1,908 个用例及子用例，恢复和 Opus 用例均有独立 PASS 记录，
无失败、无竞态告警；`go vet ./...`、协议哈希及 `git diff --check` 通过。

发布镜像为 Linux/amd64，业务源码仍为 `be1a958`；测试夹具提交不改变业务二进制。
ACR 国内直连验证通过。BuildKit 外部基础镜像解析 EOF 后，按构建技能的已缓存镜像回退路径，
使用 Docker 驱动完成本地构建并推送，远端平台及源码标签均已回读。
镜像索引摘要 `sha256:f0e9f414eae81e8885370bd5de7048caa4ec8573ff706dca17a35845204d6336`。
12:13 完成开发环境 `test/device-gateway` 滚动更新，仅替换 `gateway` 容器。
新 Pod `device-gateway-6b8688c468-ljl74` 两个容器均 Ready、重启 0；
`/healthz` 与 `/readyz` 均返回 200，既有旁路适配器与 Runtime 镜像未改变。
设备自动重连，内部实时状态为 online，Session `sess_1794802435391591063_28`。
回滚前版本、部署对象及限制目标版本的回滚脚本均已保留在私有证据目录。
已请求用户复测；真机恢复验收尚未完成，不能把上线或健康检查等同于强制断线场景验收。

私有现场证据保存在工作区 `outputs/ytdt-silent-20261116-1144-d79d/`，不提交原始配置和日志。
