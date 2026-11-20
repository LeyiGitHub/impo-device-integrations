# device-gateway ACK Deployment

这套部署文件用于把 `device-gateway` 发布到阿里云 ACK。它是设备接入服务，会暴露 token 签发接口和设备 WebSocket 连接入口。

## 结构

```text
deploy/
├── ack.env.example
├── docker/
│   └── Dockerfile.local
├── helm/
│   ├── Chart.yaml
│   ├── values-dev.yaml
│   ├── values.yaml
│   └── templates/
└── scripts/
    └── deploy-ack.sh
```

## 配置

创建本地私有配置：

```bash
cp deploy/ack.env.example deploy/.env.ack.local
```

然后编辑 `deploy/.env.ack.local`。真实的 ACR 密码、设备密钥、token 签名密钥只放在这个文件里，不提交到 Git。
部署脚本在更新运行 Secret 前会强制检查 token 签名密钥；OTA bootstrap
开启时也会检查 bootstrap token，避免配置发布意外删除必需密钥。
默认使用 `BUILD_MODE=docker`，确保 Xiaozhi 链路包含 CGO 和 `libopus`。

关键配置：

```text
REGISTRY
K8S_IMAGE_REGISTRY
IMAGE_TAG
K8S_NAMESPACE
INGRESS_HOST
ACR_USERNAME
ACR_PASSWORD
DEVICE_GATEWAY_MYSQL_DSN
DEVICE_GATEWAY_DEVICE_LOOKUP_TIMEOUT_SECONDS
DEVICE_GATEWAY_TOKEN_SIGNING_KEY
DEVICE_GATEWAY_XIAOZHI_OTA_BOOTSTRAP_ENABLED
DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN
DEVICE_GATEWAY_AGENT_GRPC_ADDRESS
DEVICE_GATEWAY_AGENT_MANAGEMENT_URL
DEVICE_GATEWAY_AGENT_SERVICE_URL
DEVICE_GATEWAY_CONSUMER_SERVICE_URL
DEVICE_GATEWAY_AUDIO_VAD_URL
DEVICE_GATEWAY_EASY_TURN_V2_URL
DEVICE_GATEWAY_DEV_CONSOLE_SHARED_CANVAS_URL
INTERNAL_AUTH_SECRET_NAME
INTERNAL_AUTH_SECRET_KEY
```

ACK 内部访问 `agent-service` / `consumer-service` 时，默认使用：

```text
DEVICE_GATEWAY_AGENT_GRPC_ADDRESS=agent-service:19091
DEVICE_GATEWAY_AGENT_MANAGEMENT_URL=http://agent-service
DEVICE_GATEWAY_AGENT_SERVICE_URL=http://agent-service.dev.svc.cluster.local
DEVICE_GATEWAY_CONSUMER_SERVICE_URL=http://consumer-service.dev.svc.cluster.local
# 填人声准入所需的 Turn Detector 根地址；Gateway 会追加 /audio/vad/ws。
# dev 默认值已固化在 deploy/helm/values-dev.yaml。
DEVICE_GATEWAY_AUDIO_VAD_URL=http://turn-detector-service
# Optional playback-only interruption decision endpoint. ASR/EOU remain in Agent Service.
DEVICE_GATEWAY_EASY_TURN_V2_URL=ws://8.163.55.65:19621/easy-turn/v2/realtime
```

标准部署脚本会自动加载与 `K8S_NAMESPACE` 同名的 Helm overlay，例如 dev
会加载 `deploy/helm/values-dev.yaml`。可通过 `HELM_VALUES_FILE` 显式指定其他
overlay；本地 `.env.ack.local` 中的非空环境变量仍具有更高优先级。

在 dev 调试设备上启用 Shared Canvas 工具时，只需配置集群内地址；Shared Canvas
接受直连，不需要专用令牌或 Kubernetes Secret：

```text
DEVICE_GATEWAY_DEV_CONSOLE_SHARED_CANVAS_URL=http://shared-canvas.dev.svc.cluster.local
DEVICE_GATEWAY_SHARED_CANVAS_DEVICE_ID=reachy-mini-40526960f371e7cf
```

Consumer 调用 Device Gateway 的运行时状态和配置刷新接口时，两个 Deployment
应挂载同一个 Kubernetes Secret。Secret 名通过 `INTERNAL_AUTH_SECRET_NAME`
配置，默认键名通过 `INTERNAL_AUTH_SECRET_KEY` 配置为 `token`。

Agent gRPC 使用双向 TLS。Helm 默认只读挂载 `device-gateway-agent-tls` Secret，并把证书路径
写入 ConfigMap；该 Secret 必须包含 `ca.crt`、`tls.crt`、`tls.key`。客户端证书的 URI SAN
必须是 `spiffe://yxcj/device-gateway`，与 Agent 的允许列表一致。当前 dev 证书有效至
2028-10-19；ACK 未安装 cert-manager，到期前需要人工更新 Secret 并重启 Device Gateway。

## 镜像版本

推荐保持：

```text
IMAGE_TAG=auto
```

脚本会自动生成：

```text
dev-YYYYMMDDHHMMSS-git短提交
```

如果工作区有未提交改动，tag 会带 `-dirty`。

## 一键部署

```bash
export KUBECONFIG=/Users/wyg/.kube/cluster-yxcj-dev.yaml
./deploy/scripts/deploy-ack.sh
```

默认 `BUILD_MODE=local`：先在本机编译 linux/amd64 Go 二进制，再构建最小
`scratch` 镜像，适合不需要小智协议的 AIUI-only 部署。部署需要 Opus
上下行的小智 Gateway 时必须显式使用 Docker 构建：

```bash
BUILD_MODE=docker ./deploy/scripts/deploy-ack.sh
```

Docker 模式使用仓库 Dockerfile 构建带 libopus 的生产镜像。local 模式使用
`CGO_ENABLED=0`，小智 hello 会明确返回 `opus_unavailable`。

只重新部署配置，不重新打镜像：

```bash
SKIP_BUILD_PUSH=true ./deploy/scripts/deploy-ack.sh
```

## 外部访问路径

默认 Ingress 使用 `ingressClassName: alb`，备案前可以配置：

```text
INGRESS_HOST=*
```

设备接入路径使用 ALB `order: 1` 和精确路径匹配，避免被其他服务的 `/v1` 前缀规则抢占。

主要路径：

```text
POST /v1/auth/tokens
GET  /v1/ota/packages
GET  /external/device/configurations
GET  /v1/interaction
GET  /v1/websocket
GET  /v1/browser/itoy/ws
PUT  /v1/browser/itoy/voice
GET  /xiaozhi/v1/ws
GET  /xiaozhi/ota/
GET  /v1/aiui/tts/{id}
POST /v1/emoji/search
GET  /v1/emoji/assets/{name}.png
```

`/v1/interaction` 是标准设备 WebSocket 连接入口，业务侧设备需要先通过 `/v1/auth/tokens` 获取 token，再携带 `Authorization: Bearer <token>` 连接。`/v1/websocket` 是 ListenAI 固件兼容入口，默认使用 `scene=main,type=fullduplex,mcp=true`。

`/v1/ota/packages` 和 `/external/device/configurations` 是 ARCS 固件兼容保护接口。前者校验设备签名后返回“无系统更新”；后者校验设备绑定，使用服务端可信的 `product_id` 与 `device_id` 查询聆思资源配置，只允许返回通过大小、MD5、类型和 URL 校验的 `wake_word.bin` 与可选 `greeting.mp3`。整包提示音、表情和应用固件字段会被丢弃，避免厂商响应扩大设备更新范围。

`/xiaozhi/v1/ws` 是小智开源固件协议 v1 入口。设备必须同时携带签名
token、`Device-Id` 和 `Protocol-Version: 1`；`Device-Id` 只用于和 token
中的 `robot_device_id` 绑定校验，网关身份始终取自 token。生产镜像必须
包含 libopus（仓库 Dockerfile 已包含）。

ACK 非生产环境需同时显式配置
`DEVICE_GATEWAY_XIAOZHI_OTA_BOOTSTRAP_ENABLED=true` 和
`DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN`，才能启用
`/xiaozhi/ota/?bootstrap=...`。Ingress 使用 Prefix 路由转发该入口；
请求仍须携带已登记的 `Device-Id`。prod 环境始终不会注册该路由。

`/healthz` 和 `/readyz` 只作为 Kubernetes Pod 探针使用，不通过共享 ALB 暴露，避免和其他服务的通用健康检查路径冲突。

## Canonical Gateway/Speech 链路

Phase6 默认关闭。启用 `shadow` 或 `cutover` 前，必须配置真实 MySQL、canonical
`agent-runtime-service`、Speech Identity 和 Speech Synthesis。Pod 名通过 Downward API 写入
`DEVICE_GATEWAY_PHASE6_GATEWAY_INSTANCE_ID`，用于多副本 fencing 与终态追踪。cutover/生产的
speech gRPC 必须使用 TLS、mTLS 或 mesh；物理播放反馈未开启时 readiness 不能代替业务 E2E。

详细状态与验收口径见 `docs/phase6-gateway-voice-device-chain.md`。

## 验证

部署完成后检查：

```bash
kubectl -n dev get pods,svc,ingress -l app.kubernetes.io/instance=device-gateway
```

健康检查：

```bash
kubectl -n dev get pods -l app.kubernetes.io/instance=device-gateway
kubectl -n dev port-forward svc/device-gateway 18080:80
curl http://127.0.0.1:18080/healthz
curl http://127.0.0.1:18080/readyz
```

外部路由可以用 `POST /v1/auth/tokens` 做连通性验证；未带合法请求体时，服务应返回 `invalid_json` 或认证失败类响应，而不是其他服务页面。

## 镜像

默认推送镜像：

```text
<registry>/yxcj/device-gateway:<tag>
```

ACK 节点拉镜像可使用 ACR VPC endpoint：

```text
K8S_IMAGE_REGISTRY=yxcj-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com
```
