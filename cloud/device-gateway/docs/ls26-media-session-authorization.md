# LS26 音频重连与凭证有效期修复

日期：2026-10-13。目标设备：f17c0a1a033ed4ad。环境：ACK test。

## 问题与证据

10:15:24 音频 WebSocket 关闭后，控制连接继续正常工作；设备 Wi-Fi RSSI -37，云端状态 control=UP、media=DOWN、phase=MEDIA_RECOVERING。设备不断报 handshake_failed，失败计数饱和到 255；Gateway /v1/media 返回 401。重启盒子后恢复。

Gateway 默认签发 30 分钟访问凭证。凭证限制新连接的认证；既有控制 WebSocket 不会因到期主动关闭。固件已经在控制连接断开时清除缓存凭证并重新认证，但音频独立重连会复用控制连接的原凭证。因此不能把新控制连接的入场期限直接用于同一会话的音频传输恢复。

## 实施方案

保持新控制连接的 30 分钟认证期限。音频重连优先使用现有有效凭证验证；若唯一失败是到期，仅物理 robot-aiui 会话可以使用其仍在线的控制连接授权。

到期后的恢复须同时满足：签名仍有效；租户、产品、设备、硬件设备身份匹配；control_session_id 指向尚未结束的会话；控制连接仍在线且未关闭；凭证与该控制连接实际认证使用的凭证逐字节匹配。只保存 SHA-256 摘要，不保存额外明文凭证。控制连接替换时原子更新摘要，退役凭证不能用于新连接。继续保留 media_epoch 防止旧连接覆盖新连接。

授权范围仅 /v1/media。预览、浏览器开发控制台、资源接口、新控制连接不扩大权限。不打开全局 accept_expired_robot_tokens 开关，不修改 TokenTTL。控制连接断线后设备按已有认证流程取得新凭证。

此方案不需要更新设备固件或改变 Wi-Fi、设备绑定、唤醒词、提示音、OTA 设置。发布只替换 test/device-gateway 镜像。

## 验证与发布门槛

1. 真实 HTTP/WebSocket 回归：建立控制和音频连接，等待短期凭证实际过期，关闭并重建音频连接；会话 ID 保持。
2. 过期凭证建立新控制连接仍为 401；另一份到期凭证即使设备相同也为 401。
3. 验证跨租户、跨产品、跨设备、签名伪造、控制连接关闭/正在关闭、会话结束、预览凭证和控制凭证替换。
4. 相关测试、竞态检测、Go vet、CGO Linux amd64 构建。
5. 保存现网部署与镜像，发布不可变摘要；核对 env、envFrom、volume 和策略未被改变。
6. 真机核对控制连接、音频连接、恢复状态以及一次完整语音播放；凭证到期后的真机重连与缩短期限自动测试分别记录。

## 回退

原镜像：lifelikecloud-dev-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/device-gateway:test-customer-20261012-4c49806@sha256:a9099b0845944aee92c6b219c6e3e3216f0debf9938584ea4befb9c4ae78c5c7。

回退仅恢复 Gateway 镜像，保留运行配置。回退版本仍存在过期凭证导致音频恢复失败的问题。

## 实施结果

- 功能提交：131a96fa48959f16973be08d9147a0e420a4fed9。独立分支 codex/ls26-media-token-recovery-20261013，基于现网 4c49806；原工作目录与开发分支保留。
- 镜像：lifelikecloud-dev-acr-registry.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/device-gateway:test-media-auth-20261013-131a96f；摘要 sha256:0909e79b709848eda760788eaa0af75eaa7cd08dd0ad3d27e8f716af11ee5eb5。
- test/device-gateway 已完成镜像替换，1 个副本 Ready。完整 Deployment spec 对比确认只有 gateway 镜像改变。healthz/readyz 正常，公网 auth 路由返回预期 405。
- 11:21:31 目标 LS26 自动重新上线，11:21:33 音频通道 media_epoch=6 的接收窗口更新到达。未刷写固件、未修改设备 KV。
- 原代码的短期限到期回归返回 401；修复后同会话音频恢复通过，新控制连接、其他设备/会话/凭证及其他接口仍拒绝过期凭证。
- 原生 Linux arm64 的 73 项相关竞态测试通过，相关 Go vet 通过；robot/ws 全量测试通过；CGO Linux amd64 构建和实际到期 WebSocket 回归通过。x86_64 模拟器的竞态运行出现 SanitizerTool 地址映射失败，该输出不计为通过；改用原生 arm64 完成有效竞态验证。
- 自动到期回归使用约 1 秒凭证，并实际等待 VerifyToken 返回 ErrTokenExpired；没有通过全局放宽校验或改系统时间模拟。
- 真实设备 30 分钟到期后的音频断线恢复、用户屏幕与完整听感仍需单独确认，不能由本次服务切换自动重连推断全部通过。
- 已向用户发出“小优小优 / 请介绍一下优思达公司”的屏幕及听感验收请求。发布后的观察窗暂未出现该设备新的语音问题。

发布前部署快照、私有日志、测试输出和镜像摘要保存在 .local-run/ls26-network-20261013。私有日志不进入 Git。原始 Token 未输出到报告。
