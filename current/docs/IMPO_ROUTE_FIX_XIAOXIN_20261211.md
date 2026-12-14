# 小新 EC800M ACK 云桥国内中继修复（2026-12-11）

## 结果

已完成代码、测试、镜像推送与 **开发 ACK/test 的单个 impo-xiaoxin 服务部署**。2026-12-11 北京时间 17:22–17:24 的线上只读验证：控制 Noise/WebSocket 已认证注册，实际 TCP 对端 `39.108.110.91:9443`；地区为 CN，当前未回退。独立设备 API `fetch_vms` 查询 HTTP 200，捕获到地区查询及 API TCP 均为同一国内中继。最终 Pod TCP 表未见同期 IMPO 公网 DNS 地址的 443 长连接。

官方路线为 TCP `gadget.itoy.cn:9443`，业务证书名/SNI/Host `gw.itoy.cn`；地区查询带 `name=gw.itoy.cn`。完整 CA 和主机名校验保留。

## 具体改动及隔离

- `impo_devices/xiaoxin_service.py`：为 MonitoredLinkSession 注入同一 route.connect；以 device_api_transport 包住本进程完整 Service 生命周期，覆盖 SDK fetch_vms 与到期凭据刷新；每半秒写入独立的 route-status.json。
- `impo_devices/xiaoxin_route.py`：复用未修改的 motutu_link.GatewayRoute/device_api_transport；增加地区查询错误类型、选择路线、回退原因/剩余秒数、失败次数、WebSocket 建连 TCP peer 的无凭据状态。peer 是建连时快照，当前连接另由 /proc/net/tcp{,6} 复核。
- `tests/test_xiaoxin_route.py`：测试选择/三次失败后十分钟回退/恢复、地区查询故障可观测、TCP peer 采样/失败清除，以及真实 SDK API 与刷新请求的适配及还原。
- `deploy/Dockerfile.xiaoxin-route`：从线上 input1 精确 digest 继承，仅 COPY 小新上述两个 Python 文件。未打包其他会话的源码变化；init seed 容器保留原镜像。

共用 motutu_link.py、link.py 的本地及线上 SHA256 与改动前相同；未改 vendor、Reachy、LanderPi、固件、产品能力、配对、原生后台或媒体 URL。原生聊天/显示协议、4G 入口及 SenseVoice INT8 ASR 保留。

## 测试、备份和部署

本地 `.venv-xiaoxin/bin/python -m pytest -q tests/test_xiaoxin*.py tests/test_motutu_link.py`：**157 passed、1 skipped、6 subtests passed**。跳过项为既有失败启动的 v2 硬件状态候选，仍隔离；未解禁或刷入。构建中依赖检查和真实 Opus 编解码自检通过。

使用 lifelikecloud-acr-build-push 技能：ACR 国内直连探针 401、OAuth 200，通过既有 acr-cn-direct builder，linux/amd64 构建及 --push 完成；远端 manifest 独立读取成功。没有修改网络代理、白名单、集群配额或其他 Deployment。

部署前连续三次（间隔 2 秒）读到 phase=ready、稳定状态 FSM=3、net_playing=0、listening=0、无待应答唤醒，状态新鲜度小于 6 秒，作为本次维护窗口依据。**设备报告仍标记 device_idle=unknown、full_idle_coverage=false；这不是完整硬件 idle 验收，本地录音/PCM 覆盖缺口继续保留。**

已私有备份 /var/lib/impo，保留原 Deployment、源码基线及构建快照。部署前再次确认 Deployment spec 未被其他会话更改，并以 resourceVersion 与原镜像 JSON patch test 防止覆盖并发更新。只替换 bridge 镜像；沿用既有 Recreate 策略；rollout 成功，最终 Pod 重启次数 0。

新镜像（公开 ACR tag）：`lifelikecloud-dev-acr-registry.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/impo-xiaoxin:20261211-cnroute1`。

线上 VPC 使用的精确 digest：`sha256:f5ffd1bb332f468a4b0e08819ac9713dbc2a79828a06d17d4d17da2bb1cad8f5`。

原镜像/回滚 digest：`sha256:bfa3f614d92683090f8cc9257c6a30b96abc15325f1dd6a8889014dbb93a03be`。

回滚仅在所需维护窗口，将 test/impo-xiaoxin 的 bridge 镜像改回以下原地址并检查 rollout：

```sh
kubectl --kubeconfig ~/.kube/lifelike-dev-ack.yaml -n test set image deployment/impo-xiaoxin bridge=lifelikecloud-dev-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/impo-xiaoxin@sha256:bfa3f614d92683090f8cc9257c6a30b96abc15325f1dd6a8889014dbb93a03be
kubectl --kubeconfig ~/.kube/lifelike-dev-ack.yaml -n test rollout status deployment/impo-xiaoxin
```

回滚前应重新核对当前 Deployment，避免覆盖后续修复；无需还原状态卷或旧凭据。

## 独立线上复核及边界

- 从运行 Pod 独立读取两份新文件 SHA256，与构建快照/本地一致；共用传输文件与原基线一致。
- 控制连接 registered；建连 peer 记录与实时 TCP 表均为 `39.108.110.91:9443`。17:23:35、17:23:50、17:24:05 三次采样均 registered、国内选择、无回退，4G 媒体和原生后台保持连接；这是短时验证，不是长期稳定性结论。
- 真实只读 API 查询 200、返回一条 VM；使用现有设备凭据，不创建第二控制会话，不强制刷新。刷新路径由真实 SDK 隔离测试证明使用同一传输，**未主动轮换凭据，未声称实测到期刷新**。SDK 自身重连仍保持原有语义；传输层不自动重放不确定 POST。
- 公网 HTTPS 健康入口返回 200；ASR ready；原生 backend connected、media connected、phase ready。配对身份、产品绑定范围、媒体令牌、自动分流、原生上游/入口等配置哈希与备份一致。
- 语音 chat/TTS 按现有 Noise 会话传输，本次未主动说话/播放/动作、未重放历史任务，**未重新验收现场声音、显示、收音完整性及延迟**；既有 17 秒首音与输入识别缺口不因此关闭。
- 原生/媒体 TCP `47.107.92.194:80` 仍单列，不归为 IMPO 控制直连；任意媒体 URL 未改写。默认 Python UA 可能遭业务网关 403；本次真实 API 使用 SDK 官方 UA 并成功，不据默认 UA 探针推断路由失效。
- 路由沿用官方策略：地区查询失败可直连，连续三次中继失败后回退十分钟。route-status.json 显式暴露当前选择/故障；本轮没有制造线上断链来试验回退。

## 私有证据

均在 `.bridge/route-fix-xiaoxin-20261211/`；目录 0700、文件 0600。未在本文导出凭据或原始对话。

| 文件 | 用途 |
|---|---|
| baseline.private.json、xiaoxin_service.before.py | 改动前源码、共用模块哈希 |
| deployment.before.private.json、deployment-patch.private.json、deployment.after.private.json | 原配置、带并发检查的精确镜像修改、部署结果 |
| status.before.private.json、predeploy-idle.private.json | 原状态和三次部署窗口只读采样，保留 idle 覆盖限制 |
| state-backup.private.tar.gz | 敏感状态卷备份，仅本地保留，不公开 |
| build/、build-source.private.json、build.private.log、build-metadata.private.json、registry-manifest.private.json | 精确双文件构建上下文、源码哈希及推送 manifest |
| tests.private.log | 157 项测试结果 |
| live-after.private.json、live-final.private.json、inspect_live.py | 运行源码、注册/设备状态、实际 TCP、DNS 和状态配置哈希 |
| device-api-probe.private.json | 无额外控制会话的真实 API 查询及实际 TCP peer |
| stability.private.json、pods.after.private.json、public-health.private.json | 三次短时稳定性采样、Pod/健康结果 |
