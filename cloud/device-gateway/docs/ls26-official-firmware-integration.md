# LS26 官方固件接入方案

目标：优先保持 ListenAI LS26 官方固件和官方分区布局不变，通过 `device-gateway` 兼容固件已有 AIUI 协议，把设备接入我们的 Agent Service。只有在官方固件无法配置云端地址、音频格式无法在服务端解码，或缺少必要设备工具能力时，才进入小范围固件补丁。

## 结论

推荐主线：

1. 官方固件作为稳定终端底座。
2. `device-gateway` 作为唯一设备侧入口，提供固件需要的鉴权、WebSocket、TTS URL、emoji search 和 MCP 桥接。
3. Agent Service 继续拥有云端 Agent、记忆、LLM、语音识别/合成编排。
4. `robot-xlr` 只承担必要的小补丁：当服务端拿不到 ICO 解码器时，让固件上行 `raw` PCM16，其他分区和业务逻辑尽量不动。

## 当前固件分区基线

我们已验证官方 `arcs-mini-mini-v2.5.1-0-g74bb54b8.lpk` 可以烧录并正常唤醒、对话、显示表情。官方包上行音频为 `ico`；如果没有 host-side ICO decoder，可以烧录 `robot-xlr` 集成分支生成的最小补丁固件，让上行音频变为 `raw` PCM16。

官方包的烧录项：

| 文件 | 地址 | 处理方式 |
| --- | --- | --- |
| `boot.bin` | `0x00000000` | 默认跳过 |
| `ap.bin` | `0x00040000` | 保留官方 |
| `tone.bin` | `0x00100000` | 保留官方 |
| `wake_word.bin` | `0x00200000` | 保留官方 |
| `emoji.bin` | `0x00380000` | 保留官方 |
| `respak.bin` | `0x00440000` | 保留官方 |
| `arcs-mini.bin` | `0x00600000` | 保留官方 |

`robot-xlr` 里看到的旧布局包含 `wrap.json`、`esr.bin`、`aiui.bin` 和若干固定文本资源地址，和官方 v2.5.1 包不一致。除非重做官方分区兼容包，否则不要混刷。

## 第一阶段：官方固件只连 Gateway

这一阶段不要求 Agent Service、LLM Gateway、Memory、语音服务全部跑通，只验证 LS26 是否能进到我们的设备入口。

使用样例配置：

```bash
cp configs/ls26-official.local.example.json configs/ls26-official.local.json
```

把 `configs/ls26-official.local.json` 中的值替换为本机和固件实际信息：

| 字段 | 含义 |
| --- | --- |
| `binding.product_id` | 固件 `/v1/auth/tokens` 请求里的 `productId` |
| `binding.robot_device_id` | 固件 `/v1/auth/tokens` 请求里的 `deviceId` |
| `binding.robot_secret` | 固件计算 `checksum = md5(secret + deviceId + curtime)` 使用的密钥 |
| `binding.device_id` | 我们云端内部使用的规范设备 ID，可以先用 `ls26-dev-001` |
| `agent_runtime.enabled` | 第一阶段保持 `false` |

启动 Gateway：

```bash
DEVICE_GATEWAY_PUBLIC_BASE_URL=http://192.168.x.x:18080 \
DEVICE_GATEWAY_CONFIG_FILE=configs/ls26-official.local.json \
go run ./cmd/device-gateway
```

`DEVICE_GATEWAY_PUBLIC_BASE_URL` 必须是设备能访问到的 Gateway 地址；不要把
个人电脑的局域网 IP 写入仓库配置。

验收信号：

1. `/healthz` 返回 `ok`。
2. `/readyz` 返回 `ready`；第一阶段不会检查 Agent Service。
3. LS26 发起 `POST /v1/auth/tokens`。
4. 日志出现 `device_gateway.token.issued`。
5. LS26 建立 `/v1/websocket` 或 `/v1/interaction`。
6. 日志出现 `device_gateway.session.online`。

如果鉴权失败，看 `device_gateway.token.rejected` 的字段：

| 字段 | 用途 |
| --- | --- |
| `received_product_id` / `expected_product_id` | 判断固件 product ID 是否配置错 |
| `received_robot_device_id` / `expected_robot_device_id` | 判断设备 ID 是否配置错 |
| `request_curtime_delta_sec` | 判断设备时间是否偏差太大 |
| `allowed_curtime_skew_sec` | 当前允许的时间偏差 |
| `auth_signature_valid_for_id` | 判断当前 `robot_secret` 是否能校验固件请求 |

## 第二阶段：最小对话闭环

在 Gateway 能看到 WebSocket 后，再打开最小语音链路。

关键验收信号：

1. 固件发送 AIUI `start`，日志出现 `device_gateway.aiui.start`。
2. 如果 `audio_codec` 是 `pcm16` 或 `raw`，Gateway 应接受音频。
3. 如果 `audio_codec` 是 `ico`，必须配置 `DEVICE_GATEWAY_ICO_DECODE_CMD`，否则会返回 AIUI `415`。
4. 日志约每秒出现一条 `device_gateway.audio.accepted_summary`，其中包含该窗口的
   `frame_count`、`audio_bytes`、`pcm16_bytes`、`playback_guard_frames` 和可信设备身份。
5. 旧固件能收到 TTS URL；声明 `pcm_stream_playback:true` 的新固件能收到
   `pcm_stream start`、WebSocket binary PCM 和 `pcm_stream end`。只有同时声明
   `pcm_stream_output_lane:true` 时，Gateway 才在 `start.output_lane` 中下发 Agent
   Runtime `OutputLane` 数值；LS26 据此区分 Quick 与 Main，不再把“收到
   TTS URL”当作业务结果开始的唯一信号。
6. LS26 能播放 TTS，并按 `delivery_id` 回报真实播放器状态。

如果卡在 ICO：

- 优先找 ListenAI 提供的 host-side ICO decoder。
- 如果拿不到 decoder，就使用 `robot-xlr` 集成分支的小补丁：保持 `SEN_AUDIO_BY_ICO` 关闭，让固件发 `aue:"raw"` 和裸 PCM16。
- 旧逻辑仍保留：以后拿到 decoder 后，可以重新打开 `SEN_AUDIO_BY_ICO`，并在 Gateway 配置 `DEVICE_GATEWAY_ICO_DECODE_CMD`。

## 第三阶段：接入 Agent Service

确认官方固件到 Gateway 的链路稳定后，再把 `agent_runtime.enabled` 改成 `true`。

验收信号：

1. `/readyz` 同时显示 binding 和 Agent Service ready。
2. Gateway 将音频送入 Agent Runtime data plane。
3. Agent Service 输出 final transcript、TTS PCM 和必要的 tool request。
4. Gateway 对新固件直接下发 WebSocket PCM；仅对旧固件包装为设备可拉取的 URL。
5. LS26 能听到 Agent Service 的回复。

这一阶段的问题应优先在 Gateway/Agent 协议边界解决，而不是修改固件。

## 第四阶段：设备能力扩展

先接官方固件已有能力：

- 表情搜索和显示。
- TTS 播放。
- 打断、取消、结束。
- 音量、亮度、设备状态。
- 官方固件如果支持 MCP，则通过 Gateway 代理给 Agent。

后续才从 `robot-xlr` 挑选能力移植：

- `build_action_sequence` 类动作工具。
- 摄像头/拍照。
- body tracking。
- 机器人动作队列。

移植前必须满足：

1. 仍使用官方 v2.5.1 分区布局。
2. 产物能生成完整 `.lpk`。
3. 不依赖固定 flash 字符串地址。
4. 不把本地 IP、密钥、实验 product/device 直接写入源码。
5. 有可重复的烧录和回滚步骤。

## 触发固件小补丁的条件

只有出现下面情况，才进入固件工作目录：

1. 官方固件没有办法把云端地址指向 `device-gateway`。
2. 官方固件只能发送 ICO，而我们无法获得服务端 ICO decoder。
3. 官方固件缺少必须的 MCP/tool 能力，且 Gateway 无法通过已有协议表达。
4. 官方固件 TTS URL、emoji URL 或 WebSocket 行为和文档不一致，服务端兼容会破坏正常协议。

小补丁范围：

- 云端 endpoint/auth 配置。
- 音频上行格式切换为 PCM16。
- 最少量 MCP tool。
- 保持官方 boot/ap/tone/wake_word/emoji/respak/arcs-mini 分区。

不纳入第一版小补丁：

- 机器人复杂动作。
- 摄像头视觉闭环。
- body tracking。
- 新 UI/表情资源体系。

## 下一步记录项

每次接入实验至少记录：

| 项 | 内容 |
| --- | --- |
| 固件版本 | LPK 文件名和烧录时间 |
| 设备屏幕状态 | 正常模式、烧录模式、错误提示 |
| 鉴权结果 | issued/rejected 以及 rejection 字段 |
| WebSocket | 是否 online、断开原因 |
| 音频格式 | `pcm16`、`raw`、`ico` 或未知 |
| TTS | URL 是否生成、设备是否拉取、是否播放 |
| Agent | 是否启用、是否收到音频、是否返回 TTS |
