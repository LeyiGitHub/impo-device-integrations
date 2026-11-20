# 真机纯文字调试开关

## 范围

- 输入：本机调试页面、已认证且在线的 AIUI 设备连接、布尔开关。
- 输出：当前连接的语音入口屏蔽状态。保留文字回合、TTS、动作及执行回执。
- 文件：`internal/httpapi/debug_input_mode*.go`、Session/Media、语音/插话异步入口及 `debug_agent.go`；页面位于平行旧仓库 `device-gateway/scripts/local-device-text/`。
- 不做：不是硬件麦克风静音，不阻止设备采集或上传，不改固件、Runtime、数据库或生产配置。
- 验收：Go 单元/集成/race；页面 Python unittest；本机页面开关与真机文字播放回执。

## 仅开发环境的 API

沿用 `Environment=dev` 和非空 `X-Debug-Token` 校验；生产不可用。
新增 `GET /debug/agent/input-mode?session_id=...` 读取状态；
`POST /debug/agent/input-mode` 请求 `{session_id, enabled}`，enabled 必须为 JSON 布尔值，session 必填。
不接收浏览器指定 device_id/tenant_id；设备身份来自匹配的在线认证 Session。
当前仅支持 canonical cutover + AIUI，其他模式返回 409 `input_mode_unsupported`。
不存在/离线 Session 沿用 MCP 调试接口错误；空 Session 返回 400 `session_id_required`。
响应 200：`{session_id,device_id,tenant_id,enabled,scope:"gateway_ingress",hardware_microphone_muted:false}`。
重复设置同一状态幂等；仅内存保存，控制连接更换/服务重启默认关闭，Media 单独恢复不改变设置。
切换过程中失败不表示未生效；必须 GET 读取实际状态，不自动重试。

屏蔽 Control/Media PCM、语音唤醒 start/普通 capture end/cancel、ASR/EOU、VAD/EasyTurn 噪声插话。
切换时退休旧语音识别流、EOU/KWS 和侧路观察窗口，音频队列带输入代次避免关闭开关后重放旧数据。
明确 `CONVERSATION_ENDED`、MCP、播放完成和动作回执不屏蔽。
不主动取消已经开始的回复。新文字请求在旧协调器回合仍处理时返回 409，不自动重发。
关闭后恢复语音接纳；如果设备已自行待机，仍需正常唤醒。

文字接口 `POST /debug/agent/turn` 的 canonical 成功响应补充真实 `client_turn_id`，
兼容已有文字页面关联要求；返回 ID 表示本地接纳，不表示模型或物理播放完成。
所有调用方已检索：页面使用该 ID，现有其他调用方不要求删除字段。
设备 wire/schema、ACK/NACK、command_id、数据库均不变。

## 验收命令

```sh
go test -race ./internal/httpapi -run 'TestDebug(InputMode|AgentTurn|TextAdmission)|TestVoiceTurnBudget|TestMediaRecovery|TestEasyTurnV2|TestPhase6.*(Recall|Supersed|Idle)' -count=1 -timeout=120s
AGENT_CONTRACTS_ROOT=/Users/me/lifelike-os/agent-split-temp/agent-contracts ARCS_MINI_ROOT=/Users/me/lifelike-os/arcs_mini_official go test ./...
# 在 device-gateway 仓库运行
python3 -m unittest discover -s scripts/local-device-text -p test_server.py
node --check scripts/local-device-text/app.js
```

自动回归通过；现场验收结果另追加。隐私边界：Gateway 丢弃新收到的 PCM，
不再送识别/插话与会话音频采集，但已在切换前发送的音频无法撤回。设备仍可能上传。
日志仅新增开关状态、认证身份及 scope，不新增音频或凭据日志。

## 2026-09-21 本地验收

页面 26 项 Python 测试、JavaScript 语法检查、Gateway 全量测试及上述 race 均通过。
覆盖非法/缺失目标、生产禁用、鉴权、严格布尔值、幂等设置、设备隔离、Control/Media PCM 屏蔽、
文字保留、语音恢复、迟到 VAD/EasyTurn 拒绝，以及文字失败释放忙状态。

首轮部署 Gateway PID `7733`、页面 PID `7746`；Runtime `3439`、LLM Gateway `58407` 不变。
浏览器实际点击开启 → 提交文字 → 关闭 → 再开启 → 提交下一轮，开关读回与页面一致。
设备 `f17c0a1a3037d2ad`，Session `sess_1789979584979855000_6`：

- 16:33:58，Turn `agent_turn_1789979638256382000_53`，Run `run_0eb4da08e136d8665f993497a68c8a35`；
  两个 Delivery 均实际下发并收到 `device_playback_completed`，动作/表情执行有 `COMPLETED` 回执。
- 16:35:05，Turn `agent_turn_1789979705846780000_578`，Run `run_8de750b7ab7072b647130893527e83cd`；
  切换后两个 Delivery 均下发并收到设备播放完成。该轮一个表现执行为 `CANCELLED`，不计作动作完成。

日志为 `/private/tmp/multimodal-gateway-20260916.jsonl`，仅按上述设备、Session/Run 筛选。
以上是文字入口、真实下发及设备回执，不等于真人听感或真实语音插话验收，也不证明麦克风关闭。
真实语音插话测试必须先关闭本开关。

最终版本补充文字失败释放保留位，避免早退把页面永久留在 busy；回归再次全部通过。
Gateway 更新为 PID `8054`（`device-gateway-text-only-final-20260921`），页面仍为 `7746`，其他服务不变。
已实际验证新连接默认关闭，再手动开启；最终 Session `sess_1789979925012530000_7`。
16:39:27 的 Turn `agent_turn_1789979967737593000_47` / Run `run_4fd6a2ae1a6840c9ba0c6ca598dbb4a6`
三个 Delivery 均实际下发并收到设备播放完成，表现执行有两个 COMPLETED、一个 CANCELLED，
不将后者计为动作完成。验收结束时页面及服务端均 `text_only=true`，留给用户直接调试。
启动仍出现现有 Consumer 配置源 `127.0.0.1:18093` 拒绝连接；未改该依赖，本记录不宣称所有依赖恢复。
