# 摇头点头固件联调

配套固件仓库为 `hukeehong/yaotoudiantou`，原始分支 `feat/ytdt-hardware-bringup`、基线 `df1bb480ab044ffc3f35cd68b5c02b9a4ff43446`。两侧接入分支均为 `codex/ytdt-lifelike-debug`；Gateway 基于最新 `origin/dev_v2` 的 `da182d6`。

首轮沿用 AIUI 单 WebSocket、raw PCM 上行和 URL/TTS timeline 下行。固件工具仍由 Gateway 从当前设备的 MCP tools/list 动态发现，Agent 使用该会话绑定的原始 catalog 与 schema；没有增加独立的舵机执行路径。

## 工具结果判定

固件的 `head_motion` 返回 `accepted` 代表请求进入运动队列，不表示机械到位。`ls.built_in.set_emotion` 同样只确认原生双眼渲染服务已接收。设备 busy、参数错误或渲染不可用使用标准 MCP `result.isError=true`。

本次修复此前将这种标准应用错误记录为 ack_success 的问题：仅对 tools/call 检查顶层布尔 isError；失败记为 ack_failed/MCP_TOOL_ERROR，保留完整设备结果和错误文本，且不投影成功设备状态。原有 JSON-RPC error、忽略反馈和正常调用路径保留。

## 跨仓测试

在固件仓库先执行 `python3 tools/build_lifelike_mcp_peer.py`。它编译真实 head_motion、原生表情回调及 MCP JSON helper，以桩替换物理服务，不包含凭据，也不会操作设备。

在 Gateway 仓库设置生成的本机可执行文件路径：

```sh
YTDT_MCP_PEER=/absolute/path/to/yaotoudiantou/build-lifelike-host/mcp-peer \
  go test ./internal/httpapi -run 'TestYTDTFirmwareToolsThroughLifeLikeGateway|TestMCPApplicationError' -count=1 -v
```

覆盖 MD5 签名 token、WebSocket、initialize/tools/list、字符串请求 ID、4 个头部动作、原生表情、busy 和非法参数。普通 CI 无此可执行文件时跳过跨仓测试；不依赖外部仓库的 MCP 应用错误回归仍会执行，包含旧协议和 2024-11-05 协议。

全量 Gateway 回归需启用 CGO 和 libopus。关闭 CGO 可以验证本次 MCP 控制路径，但不能用来判定小智 Opus 相关回归通过。

## 设备验收

当前可达测试入口为 `https://gateway-test.dbpi.cloud`，实际集群命名空间为 `test`。真实设备接入需要先核对目标板、设备 ID、平台绑定和产品 PID/SID，再烧录配套 profile。不得以 USB 上存在普通 ListenAI 设备、MCP ACK 成功或本地主机测试替代语音播放、舵机运动、双屏显示验收。

本次代码和固件构建不代表 Gateway 修复已发布。实际部署应记录新镜像及 Git SHA，并在目标设备接入后重新测试上述失败和成功场景。
