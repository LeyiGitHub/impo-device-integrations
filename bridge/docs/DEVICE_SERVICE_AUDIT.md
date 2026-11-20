# Impo LS26 / LifeLike read-only audit

Audit time: 2026-11-02 18:16–18:32 Asia/Shanghai. No service, firmware, device, binding, credential, or Reachy identity was changed. No physical command was issued.

## Current source and instructions

- Actual gateway checkout: `/Users/wyg/工程/lifelikecloud/device-gateway`, branch `dev_v2`, SHA `da182d6ea2de2fac5ce85e9e367a4d03343de58a`; only untracked `worktrees/` at audit start. Its `AGENTS.md:3-5` and parent `/Users/wyg/工程/lifelikecloud/AGENTS.md:3-12` require dev_v2 and preservation of unrelated work.
- Actual firmware checkout: `/Users/wyg/工程/lifelikecloud/arcs_mini_official`, branch `dev_jett`, SHA `2f407d0ba4977c897ef824c08eb58b1de971fb25`, many existing tracked/untracked edits. This is evidence of available code, not the installed Arcs Mini firmware. No edits made. Its AGENTS instructions require `.agents/skills/device/SKILL.md`, which was read for source capability inspection; no board, BSP or firmware image was selected.
- Historical `/Users/wyg/工程/lifelikecloud/databerrypi` is absent. No route decision relies on it.
- Impo workspace is existing Reachy work, with untracked files. Reachy identity and authorization were not used for LS26.

## Route recommendation

| Device | Viable candidate routes | Confirmed now | Critical gap | Recommendation |
|---|---|---|---|---|
| LS26 Arcs Mini | B: existing LifeLike gateway; A: separate direct firmware evaluation | Available dev_v2 gateway source, LS26 MCP volume/read/stop source, existing ASR/TTS/playback correlation code; current test public device ingress reachable | Current physical ID/account binding, current connected session/capability catalog and installed firmware unknown; internal management path currently not reached | Prefer B once private gateway access and exact LS26 identity are confirmed. It minimizes physical firmware change and reuses existing audio/playback path. A remains possible, not proven on this exact device. |
| ESP32-S3 | A or C, possibly B depending actual firmware | User says chip family only | Exact board/revision/Flash/PSRAM/audio/pins/current firmware/recovery unknown | Keep mapping/config prepared; do not choose image or flash. |
| 摩突突 | B via current cloud first; A/C only after hardware inspection | User says ListenAI core and another service | Exact hardware, account/cloud interface, capability and recovery unknown | Separate provider; no forced LifeLike migration and no claimed actuator features. |

No device meets current evidence requirements for a true physical control acceptance yet. This is an external setup gap, not a reason to stop implementing the independent adapter and provider contract.

## Live read-only checks

Verified with normal Python TLS validation; no insecure TLS mode used:

| Endpoint | Result | Meaning |
|---|---|---|
| `https://gateway-test.dbpi.cloud/v1/websocket` | 401 `{error:invalid_token}` | Current official test device ingress reachable; device authorization is required. |
| `https://gateway-test.dbpi.cloud/v1/interaction` | 401 `{error:invalid_token}` | Same. |
| `https://gateway-test.dbpi.cloud/v1/ota/packages` | 400 | Ingress reaches application, request lacks device query. |
| `https://gateway-test.dbpi.cloud/external/device/configurations` | 400 `invalid_device_query` | Application reachable, not a device status check. |
| `https://gateway-test.dbpi.cloud/internal/consumer/v1/devices/unknown/runtime-status` | 404 `test gateway: route not exposed` | Public ingress deliberately hides internal route. This cannot become a production control endpoint by changing the adapter URL. |
| `https://gateway-test.dbpi.cloud/debug/twin/unknown/unknown` | Same 404 route not exposed | Debug API is deliberately hidden. |
| `https://gateway-test.dbpi.cloud/healthz` | 404 | Public allowlist omits health. Does not mean service unhealthy. |
| `https://saas-test.dbpi.cloud/` | 200 HTML | Current test management web entry reachable, no login performed. |
| `https://itoy-dev.dbpi.cloud/` and device paths | TLS hostname mismatch | Old documentation hostname currently presents test certificate, cannot be used safely as configured. |
| `https://saas-dev.dbpi.cloud/` | TLS hostname mismatch | Same old dev host problem. |
| `http://127.0.0.1:18080/healthz`, `/readyz` | Connection refused | The `.env` configured local gateway is not listening. |
| Legacy configured `http://47.99.56.130/healthz` and `/v1/ota/packages` | 502 | Not a working control route; no credentials sent over HTTP. |

Certificate inspection using OpenSSL with CA verification: old `itoy-dev` serves CN `gateway-test.dbpi.cloud`, SAN `gateway-test.dbpi.cloud`, `www.gateway-test.dbpi.cloud`, validity 2026-09-15–2026-12-13. CA chain verified, but hostname is wrong for itoy-dev. Correct test hostname passed complete Python TLS verification.

Current official test hostname source: `/Users/wyg/工程/lifelikecloud/docs/设备接入test环境手册.md:5-19`. That manual explicitly says device identity must be real and not reused at lines 21-33. Historical IDs in its sample and other old acceptance docs were not adopted.

A bounded read-only kubectl attempted the legacy kubeconfig `/Users/wyg/.kube/cluster-yxcj-dev.yaml`; its c3b7... API timed out and was interrupted. **This is not evidence current ACK is down**: current configured dev SLS skill says c3b7... is retired; no current kubeconfig was found. Default kubectl context list is empty.

Current dev SLS read-only checks used cn-hangzhou / `k8s-log-c5e4af67ae52f413d8f875b0a354278e6` / `lifelike-dev-stdout` from the `aliyun-sls-dev-logs` skill. Exact ranges 18:16:37–18:31:37 (last 15 minutes), then 17:31:37–18:31:37 (last hour): `device_gateway.session.online` count 0; broader `device_gateway` count 0 in both ranges. Stopped after three empty queries. No fresh device identity or online/offline conclusion can be established from these empty results. No raw private log lines were printed.

## Exact existing gateway interface evidence

All paths below are in `/Users/wyg/工程/lifelikecloud/device-gateway` at the SHA above.

1. Production/internal status: `GET /internal/consumer/v1/devices/{deviceId}/runtime-status`, registered in `internal/httpapi/server.go:327`; middleware `internal/httpapi/internal_auth.go:9-20` requires `X-Internal-Token` with configured non-empty token. Request body is absent. Response `device_runtime_status.go:11-17,20-55` has `device_id`, `online`, `connection_status`, `last_seen_at`, `session_id`, `source:device-gateway-runtime`. It does not return tenant/product or actual volume. Adapter must have confirmed tenant/product/account mapping and check timestamp freshness separately. `last_seen_at` is gateway observation, not physical acoustic execution evidence.
2. Dev diagnostic twin: `GET /debug/twin/{tenant}/{device}`, `server.go:1146-1164`, gated by `authorizeDebugRequest`. `internal/httpapi/debug_mcp.go:157-167` returns 404 unless environment is exactly dev and DebugToken is non-empty, then requires `X-Debug-Token`. Twin fields are `internal/twin/twin.go:24-36`; reported status freshness is a separate `reported_status_updated_at` at lines 108-124. Twin online/pending_offline/offline states are lines 18-22. Do not expose the full twin to Impo because recent events can contain unrelated private conversation data.
3. Dev diagnostic MCP: `POST /debug/mcp/call`, `server.go:341`, `debug_mcp.go:20-25,38-111`. Exact JSON: `{"session_id":"<current-confirmed-session>","tool_name":"ls.get_device_info","arguments":{"fields":["volume"]},"execute":true}`. `execute:false` only returns current capability snapshot; it can still refresh tools/list but causes no actuator operation. Response wraps `capabilities` and optional `result`. X-Debug-Token as above. Never use no-selector mode in a multi-device adapter, although gateway rejects ambiguous selection at lines 114-154.
4. Important limitation: debug MCP generates a fresh internal ActionID every call (`debug_mcp.go:103-106`), so a repeated HTTP request cannot preserve device-side deduplication. An adapter ledger must fail closed for unknown results and never automatically retry physical effects through this route. Prefer additive stable-action internal interface below for real service operation.
5. Dev command readback: `GET /debug/commands/{tenant}/{commandId}`, `server.go:1167-1185`. Protect and filter results; the command ledger is in-memory, 30 minute retention (`internal/command/ledger.go:12-15,46-58`). This is not restart durable.
6. Core MCP primitive: `internal/httpapi/mcp.go:57-81,120-171`. `MCPToolRequest` provides stable ActionID and can pin ProductID, DeviceID, SessionID, ConnectionEpoch and CatalogVersion. Execution requires live matching catalog and session, dispatches tools/call and expects actual `ack_success`. Core command states are `created`, `dispatched`, `ack_success`, `ack_failed`, `dispatch_failed`, `timed_out`, `cancelled` (`internal/command/ledger.go:17-44`). They are control/tool ACK states, not general playback finished states.
7. Existing `POST /internal/gateway/v1/application-announcements`, protected by X-Internal-Token (`server.go:323`), accepts exact activity/event/tenant/product/device/instruction fields (`application_announcement.go:21-31,39-114`). **Do not use this as speaker.say**: it starts a LifeLike Agent turn, not exact TTS. Source explicitly separates accepted Agent output and later physical playback (`application_announcement.go:250-277`). It would violate the selected Impo turn owner if reused for a P2 reply.

## Existing LS26 firmware capability and actual semantics

Paths below are `/Users/wyg/工程/lifelikecloud/arcs_mini_official`, local working tree; capabilities still require current live catalog confirmation.

- Set volume tool: `apps/arcs-mini/mcp-tools/mcp_tool_volume.c:99-133,136-188,226`. Call `ls.set_volume` with `{"intent":"set","value":"30","unit":"百分比"}`. Do not send virtual-device tool names. Tool reply text is actual service volume `已设置音量为%d%%`, not a request echo (`179-185`).
- Volume limits: `apps/arcs-mini/services/service_volume.c:22-49` default minimum is 10%, capped by an existing min-volume KV; requested 0 may become 10. `79-95` writes KV and delegates asynchronous application, while current service value can be read. ACK does not prove acoustic loudness. Never modify the min-volume KV silently.
- Read volume via existing `ls.get_device_info` with `fields:["volume"]`; documented current LS26 catalog in gateway `docs/local-device-text-console.md:71-83` and firmware registration in `apps/arcs-mini/mcp-tools/mcp_tool_device_info.c:190`. Do not read unrelated info fields.
- Stop tool: `src/server/lschat_server/mcp_tool_play_ctrl.c:10-32,37-82`, call `ls.playback_control` with `{"intent":"STOP"}`. It publishes `VOICE_MSG_PLAY_CONTROL_STOP` (`65-66`), then returns “执行成功” (`72-79`) without waiting for the actual player stop. Correct external state is accepted/device_received with evidence, not playback_completed.
- Existing playback feedback pipeline exists (`src/server/lschat_server/voice_cloud.c` playback outbox and `voice_media.c:405-406`; dirty local player has delivery-scoped callbacks). Installed firmware and capability negotiation are unknown, so do not advertise physical completion support before current live verification.

## P2 ASR and single-owner integration seam

Gateway `internal/httpapi/phase6_speech_stream.go:160-201` receives Speech Identity stream and recognizes committed/final/correction events. `231-251` exposes typed payload including utterance_id, revision, should_submit and quality fields to the developer console, not a stable external adapter feed. `263-400` fences stale stream/audio epochs, gates wake/human controls, suppresses duplicates and associates the final with client turn ID before semantic EOU. `internal/httpapi/phase6_gateway.go:59-79,97-180` owns accepted final ASR processing, cancellation/recall, and calls the existing LifeLike Agent.

Minimal future change for Impo-owned turns belongs at the accepted final/semantic EOU boundary, after existing human/wake/epoch gates and before `s.phase6.ProcessFinalASR`. Freeze owner for each accepted turn (`lifelike` or `impo`), emit authenticated outbox event with tenant/product/device/session/control epoch/audio epoch/client_turn_id/utterance_id/revision, and mark owner before dispatch. Route cancel/interrupt to the same owner and preserve playback fencing. Do not scrape ASR trace logs, do not mirror finals into two Agents, and do not fall back to LifeLike after unknown Impo tool/output execution. Impo reply synthesis must use the one existing playback coordinator, with old-turn/cancel fences.

## Minimal safe next changes, ordered

1. Implement adapter provider now with explicit endpoint configuration, stable independent Gadget/device/account mapping, SQLite operation ledger and no prefilled historical IDs. Read-only LifeLike status uses existing authenticated runtime-status when private network becomes available. Keep diagnostics mode explicit and dev-only, loopback/private-base restricted; no arbitrary MCP tools exposed.
2. Add **small internal gateway API** instead of opening debug routes to public: current device capability snapshot; restricted set_volume/stop; stable caller command ID + deadline + exact tenant/product/device/session/epoch; persist result/digest before physical dispatch; no automatic replay after restart. Reuse MCPCapabilities/ExecuteMCPTool and current connection/deadline fences. Status reports ACK evidence accurately. No Agent Runtime refactor needed.
3. Add exact-text speech path through existing Speech Synthesis and playback coordinator with stable delivery ID, ownership/busy checks and actual playback events. The current application-announcement Agent route is not this capability.
4. Add accepted-final external owner path and authenticated event/result transport as P2 separately. Do not declare voice roundtrip until physical validation.
5. Once access restored, enumerate the current target from authenticated management/runtime or read only actual USB ID; correlate account and physical label before populating mapping. Do not reuse the Reachy entry or token. Confirm live tool catalog before enabling set_volume/stop.

## Smallest user/site actions after adapter preparation

- Connect/power the exact Arcs Mini and confirm its current cloud hostname + actual device ID from its read-only status or platform entry, together with the owning account; no secrets should be pasted into chat.
- Provide the current private gateway access path (or restore a current cluster/VPN context), because public test ingress intentionally hides internal control/status and the only located kubeconfig is retired.
- Complete a fresh independent Impo Gadget bind for Arcs Mini using formal Impo authorization.
- Perform actual desktop and iPhone command tests with a physical observer, then record separately accepted/received/started/completed/unknown. No physical effect or client end-to-end test passed during this audit.

## Memory use

Memory used only to guide quick discovery and avoid confusing local-only checks with release, then verified actual paths and services afresh. Relevant memory evidence: `MEMORY.md:48-57`, `MEMORY.md:78-86`, `rollout_summaries/skysight-2026-11-02-lifelike-databerrypi.md:16-24`. Extension recap has thread_id `skysight-2026-11-02`, no UUID rollout ID available; leave rollout_ids empty. Memory-derived historical source path and cluster results were not treated as current.

## 2026-11-02 本轮续查：仅三个语音接线点

再次核对 Gateway 仍为 `dev_v2@da182d6ea2de2fac5ce85e9e367a4d03343de58a`。没有修改该工程、发布服务或改变设备云绑定。本轮以 USB 音量控制为首要目标，不扩展其他设备，也不将手工文本/本机音频当作设备语音。

| 缺口 | 当前真实源码入口 | 本轮确认与剩余条件 |
|---|---|---|
| 最终 ASR 事件 | `internal/httpapi/phase6_speech_stream.go:263` 的 `submitPhase6SpeechIdentityFinalLocked` | 已有当前 stream/audio epoch、唤醒/人声、重复和 supersede 检查；不能从日志抓文本或绕过这些检查。缺适配器可使用的、保留 tenant/product/device/session/epoch/client_turn/utterance/revision 的受认证事件出口。还需确认线上该设备实际会话与配置 |
| 单轮编排分流 | `internal/httpapi/phase6_gateway.go:97` 的 `processPhase6FinalASR`，现于150行进入 `s.phase6.ProcessFinalASR` | 仅在正式 admission/semantic EOU 接受后、调用既有 Agent 前冻结 `lifelike/impo` 执行归属；已有 cancel/recall/supersede 和输出提交边界必须继续由同一归属处理。当前 shadow/legacy fallback 不能用于重做已经可能产生 Impo 工具/输出的轮次。`phase6_owner_identity.go` 是人员身份逻辑，不是现成的 Impo 编排切换开关 |
| 精确 TTS / 同一播放通路 | `phase6_gateway.go:1657` 的 `phase6GRPCSynthesisPort.Synthesize`，2850行 `phase6SessionPlaybackPort.BeginStream`，534行 `RecordPlaybackTerminal` | 已有精确文本→Speech Synthesis gRPC→PCM 与 playback/delivery 关联代码；缺外部已授权 Impo 最终回复进入该 Session 协调器的窄接口，需稳定 message/delivery ID、owner与epoch/取消校验、实际播放事件。已有 application-announcements 会启动 LifeLike Agent，仍不能冒作此入口 |

当前只完成源码接点核实；尚未对运行服务完成这三项接线。现成 `chat.py` 可以在独立 Gadget 授权后先验线上文本 submit/subscribe，但不构成硬件语音往返。本轮当前有效 `lifelike-dev-ack.yaml` 的 API `114.55.67.157:6443` 仍超时，没有扩大 internal/debug 公网入口或读取 secret。下一步先恢复既有受保护访问，核实本机盒子对应账号/租户/产品/会话，再在当前开发基线做上述增量接线。

2026-11-02 22:20续查：按已核实的目标芯片ID，cn-hangzhou / 当前 c5e4af... Project / lifelike-dev-stdout，22:05:02–22:20:02，仅聚合匹配0条，未展示原始日志。没有扩大查询或重复重启ADB；此结果不能判定云离线，也不能确认目标账号、租户或会话。受保护Gateway访问仍是语音接线前置缺口。
