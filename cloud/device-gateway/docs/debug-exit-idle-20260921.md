# 调试退出对话与收音投影

## 云宝语音退出口令（2026-10-28）

新增完整口令“云宝，休息吧”，连续对话中也可说“休息吧”。由 Gateway 对最终
ASR 文本做整句匹配，复用明确结束对话的控制路径，取消当前工作和播放、关闭
本轮采集并结束逻辑会话；不再等待空闲超时，不生成大模型告别回复。下一次明确
唤醒仍可开始新对话。固定的“云宝”完整口令兼容设备尚在使用旧硬件唤醒词的情况；
它本身不会替换设备原有的唤醒词。

空白和标点不影响匹配。“云宝，不要休息吧”“云宝休息吧是什么意思”以及
“云宝休息吧，继续讲故事”等较长句子不会命中。语音识别仍需成功，播放期间
沿用现有打断准入规则；这是会话控制，不是断电、硬件麦克风静音或舵机动作。

实现位于 `internal/httpapi/followup_gate.go`。回归覆盖整句/否定句匹配、取消
当前工作、退出后普通环境语音无法延续会话，以及重新唤醒后的准入。
不需要为该别名修改固件。

### 发布记录

- 2026-10-28 15:05（北京时间）部署到 `gateway-test.dbpi.cloud` 对应的 ACK
  `test` 命名空间。Context：`206120986962036105-c5e4af67ae52f413d8f875b0a354278e6`。
- 提交前拉取并合并检查最新 `origin/dev_v2`，基线 `fe95d5f` 已是最新；代码提交
  `30956ca6f1026c12ed26485dd2d3622c8466ceaa` 已推送 `dev_v2`。构建使用该提交的
  干净源码快照、仓库正式 Dockerfile、Linux/amd64、CGO 和 libopus。
- 镜像：`lifelikecloud-dev-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/device-gateway:test-yunbao-rest-20261028-30956ca@sha256:3f87c4fdd9c6d7923482062686046863ead76b4b23fdd3106c6fe52fa78322ab`。
  本地 Docker Hub 访问中断后使用已完整缓存的基础镜像构建，推送前 ACR 国内直连检查通过。
- Deployment spec 比对确认仅 `gateway` 容器镜像改变；Pod Ready、重启 0 次，
  实际 imageID 与发布摘要相符；容器内 `healthz=ok`、`readyz=ready`，外部 token
  端点 GET 返回预期的 405。
- 口令/连续对话专项测试、相关 race 检查、`go vet`、协议文件校验通过。Linux/Opus
  全量测试有一项既有 `TestXiaozhiTTSPacesPacketsToFitDeviceDecodeQueue` 未通过：
  模拟环境测得总时长超出其 540±10 ms 断言，单独复测仍超限；其余包及该包其他测试
  通过。未改动该播放路径或放宽断言，不能将全量测试记为通过。
- 回退镜像：`lifelikecloud-dev-acr-registry-vpc.cn-hangzhou.cr.aliyuncs.com/lifelikecloud-dev/device-gateway:test-databerrypi-20261027-fe95d5f@sha256:adca536941148a0e9863536c7098806a5f684caefb794c1a9d8302b4189bca9e`。
  使用同一 context/namespace 的 `kubectl set image deployment/device-gateway gateway=<镜像>`
  并检查 rollout。本轮未回退。
- 尚未完成云宝现场语音验收；需要验证口令识别、当前回复停止、环境声不延续旧会话，
  以及原唤醒词可再次开启对话。服务健康不替代这些实机结果。

本次构建、测试与部署证据保存在本机 `/tmp/yunbao-rest-release-20261028/`，未提交运行日志。

## 调试接口

输入：开发环境有效 Debug Token、显式认证设备 session_id。
输出：结束逻辑对话，取消当前工作/播放，保留 Control/Media 和纯文字开关。
文件：`internal/httpapi/debug_agent_exit.go`、调试路由、input mode 和 voice state projection。
不修改 Runtime、数据库、模型配置；不关闭旧批次隔离。

新增 `POST /debug/agent/exit`，请求 `{"session_id":"..."}`，拒绝未知字段、空 selector、离线/错误会话。
返回 `{session_id,device_id,tenant_id,status:"ended",device_idle_confirmed:false}`。
先隔离已预留未执行的文字请求，再走既有 CONVERSATION_ENDED 取消/逻辑会话结束流程。
控制台还调用既有设备工具 `ls.built_in.exit` 停止本地播放/对话。响应不是物理 idle 确认。
重复退出保持终止状态，后续显式文字请求/唤醒按新代际进入。

原 `/debug/agent/input-mode` 保持 **Gateway ingress** 语义；不冒称硬件麦克风已静音。
开启时清除旧 capture_requested 状态；voice_state.capture_active 在过滤开启时为 false。
关闭不自动重新激活旧收音窗口。设备录音由新版固件 MCP 工具和调试页协调，并分别确认。

验收：`AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts go test ./...`；`go test -race ./internal/httpapi -run 'TestDebug|TestVoiceState' -count=1`。契约目录需指向本机真实路径，缺省示例路径不存在不是产品测试失败。
回归涵盖认证、严格设备选择、重复退出、文字预留隔离、纯文字开关保持、禁止自动恢复旧 capture。
无数据库修改；接口仅开发环境且必须带 Debug Token；不记录凭据和原始音频。

## 本地真机验收（2026-09-21，UTC+8）

- 固件：`feature/multimodal-coordination@0449dcbf`；app-only 地址 `0x600000`；3,444,704 字节。
  SHA-256 `175e1f8a6b845ef40b6296e88a7efad71ea1ee684686b300d17e6ac9ff51611a`，Recovery 回读一致。
  启动版本 `2.5.1-0449dcbf`，build time `Sep 21 2026 17:06:52`；未写 AP、资源和 KV。
- Gateway 本次代码 `c36ea2e`，控制台 `5dacb48`；本地 Gateway PID 19440、控制台 PID 19460。
  Runtime 3439 和 LLM Gateway 58407 保持未重启。
- 设备 `f17c0a1a3037d2ad`，全程重连后的同一连接 `sess_1789981984904248000_136`。
- 页面开关开启后回读：`enabled=true,capture_paused=true`，与 Gateway 过滤一致。
- 17:16 两句测试：Run `run_2a1ccde6a959370956f7634d36e76998`；Delivery
  `synthesis_9d0782e5d03d873524b1511c`、`synthesis_2400d7f9fe956c07600c36a3`
  均实际下发并收到设备 `playback_feedback.accepted state=completed`。
- 17:17:02 页面一键退出，服务端 `conversation_ended source=debug_console_exit`。
- 17:18:14 同一连接文字再进入（`reason=debug_text_start`），随后两段均设备 completed；
  设备 UI 日志 17:18:16 `STANDBY -> SPEAKING`，17:18:20 `SPEAKING -> STANDBY`。
- 17:19 长故事播放中退出：17:19:31.043 `phase6.cancel.completed reason=CONVERSATION_ENDED`；
  当前和排队 Delivery 收到设备 cancelled；17:19:31.454 设备 UI
  `SPEAKING -> STANDBY reason=local player cancel fenced`。
- 关闭开关回读 `enabled=false,capture_paused=false`；随后重新开启，留在纯文字模式。
- 主机 UI 状态测试、控制台 31 项测试、Gateway 全量测试与针对 Debug/VoiceState 的 race 测试通过。

证据边界：上述来自设备驱动状态、UI 转换日志和播放回执，未代替真人听感/屏幕观察。
恢复语音后的真实唤醒/ASR 未在这一轮重新验收；设备重启后录音按默认策略恢复。
日志仅筛选上述会话：`/private/tmp/multimodal-gateway-20260916.jsonl`。
