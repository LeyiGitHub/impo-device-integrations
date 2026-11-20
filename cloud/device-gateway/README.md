# device-gateway

`device-gateway` is a Go service that speaks the current robot firmware AIUI-compatible server protocol directly and bridges authenticated robot sessions only to Agent Service. Agent Service owns downstream Speech Identity and Speech Synthesis calls; the gateway sends microphone PCM over gRPC and streams Agent-returned TTS PCM directly to capable robot firmware, with the buffered URL path retained for legacy firmware.

## Implemented endpoints

- `GET /healthz`
- `GET /readyz`
- `GET /metrics`
- `POST /v1/auth/tokens`
- `GET /v1/ota/packages`, authenticated ARCS firmware check returning no managed system update
- `GET /external/device/configurations`, authenticated ARCS resource adapter preferring Consumer-cached `wake_word.bin` and `prompt_tone.bin`; ListenAI wake-word and vendor prompt/greeting remain legacy fallbacks
- `GET /v1/interaction?param=<base64-json>`
- `GET /v1/websocket`
- `GET /xiaozhi/v1/ws`
- `GET /xiaozhi/ota/`, explicitly enabled non-production bootstrap
- `GET /v1/aiui/tts/{id}`
- `POST /v1/emoji/search`
- `GET /debug/twin/{tenant_id}/{device_id}`
- `GET /debug/commands/{tenant_id}/{command_id}`
- `GET /debug/device/`, development-only virtual-device showcase

Agent Service is an internal gRPC dependency; its data, control, and history methods are not re-exported as public Device Gateway HTTP endpoints.

## Dev configuration

Local development settings live in `config.json`. Run the service from the repository root to load it automatically:

```bash
go run ./cmd/device-gateway
```

Configuration precedence is: built-in defaults < config file < environment variables. Set `DEVICE_GATEWAY_CONFIG_FILE` to load a different file. The default `config.json` is optional so deployments that only provide environment variables remain compatible; an explicitly selected file must exist and contain valid JSON.

For local development, the Gateway also loads `.env` from its working directory before applying environment overrides. Values already present in the process environment win over `.env`. Copy `.env.example` to `.env`; the real file is ignored by Git. Set `DEVICE_GATEWAY_ENV_FILE` to load a different required dotenv file.

The gateway resolves the trusted `tenant_id`, `product_id`, canonical `device_id`, and checksum secrets from the platform MySQL `device` table at `/v1/auth/tokens` time. It uses the firmware's `deviceId` as the lookup key and verifies that the submitted `productId` matches the database record. Configure the MySQL DSN with `DEVICE_GATEWAY_MYSQL_DSN`; `AGENT_MYSQL_DSN` is accepted as a compatibility fallback and uses the same format as agent-service. Device secrets are never read from JSON configuration or environment variables.

Supported environment variables:

- `DEVICE_GATEWAY_ENV_FILE`, optional; defaults to `.env`, while an explicitly selected file must exist
- `DEVICE_GATEWAY_CONFIG_FILE`, optional path to the JSON configuration file
- `DEVICE_GATEWAY_ENV`, default `dev`; allowed values are `dev`, `test`, and `prod`
- `DEVICE_GATEWAY_ADDR`, default `0.0.0.1:18080`
- `DEVICE_GATEWAY_HTTPS_ADDR`, optional separate HTTPS listener address. Configure it together with `DEVICE_GATEWAY_HTTPS_CERT_FILE` and `DEVICE_GATEWAY_HTTPS_KEY_FILE`; it must differ from `DEVICE_GATEWAY_ADDR`
- `DEVICE_GATEWAY_PUBLIC_BASE_URL`, optional; TTS URLs fall back to request `Host`
- `DEVICE_GATEWAY_MYSQL_DSN`, required in deployed environments; `AGENT_MYSQL_DSN` is accepted as an alias
- `DEVICE_GATEWAY_DEVICE_LOOKUP_TIMEOUT_SECONDS`, default `3`
- `DEVICE_GATEWAY_TOKEN_SIGNING_KEY`, optional token signing key
- `DEVICE_GATEWAY_TOKEN_TTL_SECONDS`, default `1800`
- `DEVICE_GATEWAY_XIAOZHI_OTA_BOOTSTRAP_ENABLED`, default `false`; explicitly
  enables `/xiaozhi/ota/` in non-production environments
- `DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN`, required when OTA bootstrap is
  enabled; allows a flashed Xiaozhi device to exchange its registered MAC for
  a short-lived signed WebSocket token. The route never registers in prod
- `DEVICE_GATEWAY_WAKE_WORD_RESOURCE_BASE_URL`, optional ListenAI origin such as
  `https://api.listenai.com`; when empty, resource configuration remains disabled
- `DEVICE_GATEWAY_WAKE_WORD_RESOURCE_TIMEOUT_SECONDS`, default `25`; bounds the
  server-side ListenAI resource lookup
- `DEVICE_GATEWAY_CURTIME_SKEW_SECONDS`, default `600`
- `DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH`, default `false`; Dev/test-only compatibility mode. When enabled, a live platform database match for `deviceId` is sufficient for token and OTA authentication, and the submitted `productId` and checksum are ignored. The trusted token still uses the database tenant/product/device binding. Production rejects this setting, and registry cache fallback never grants this bypass.
- `DEVICE_GATEWAY_ICO_DECODE_CMD`, optional; command used to decode ICO. Prefix it with `persistent:` to reuse one length-prefixed decoder process per Gateway instance
- `DEVICE_GATEWAY_ICO_DECODE_TIMEOUT_SECONDS`, default `2`
- `DEVICE_GATEWAY_WEBSOCKET_PING_INTERVAL_SECONDS`, default `30`; sends a standard WebSocket Ping while a device session is active
- `DEVICE_GATEWAY_WEBSOCKET_PONG_TIMEOUT_SECONDS`, default `90`; reclaims a session when no inbound data or Pong refreshes its liveness deadline
- `DEVICE_GATEWAY_WEBSOCKET_RESUME_GRACE_SECONDS`, default `30`; preserves an authenticated logical AIUI session and its Agent Run while a weak network replaces the control WebSocket. A replacement must present the same device identity and interaction capabilities; after the grace period the session is closed normally
- `DEVICE_GATEWAY_AGENT_ENABLED`, default `true`; set `false` for isolated firmware work
- `DEVICE_GATEWAY_AGENT_GRPC_ADDRESS`, default `127.0.0.1:19091`; `DEVICE_GATEWAY_AGENT_RUNTIME_ADDRESS` remains an alias
- `DEVICE_GATEWAY_AGENT_MANAGEMENT_URL`, default `http://127.0.0.1:18081`; Gateway readiness calls its `/readyz`
- `DEVICE_GATEWAY_AGENT_WORKLOAD_ID`, default `device-gateway`; must be allowed by Agent Service
- `DEVICE_GATEWAY_AGENT_ID`, default `default`
- `DEVICE_GATEWAY_AGENT_CONTRACT_VERSION`, default `phoneclaw.agent.v1`
- `DEVICE_GATEWAY_AGENT_REQUEST_TIMEOUT_SECONDS`, default `5`; `DEVICE_GATEWAY_AGENT_DIAL_TIMEOUT_SECONDS` remains an alias
- `DEVICE_GATEWAY_AGENT_OPEN_ATTEMPTS`, default `3`; retries only a new, not-yet-used Agent Runtime stream
- A connected robot session keeps retrying an unavailable Agent Runtime with bounded backoff, so Agent Service may start or recover without forcing the app to reconnect
- `DEVICE_GATEWAY_AGENT_CIRCUIT_BREAKER_THRESHOLD`, default `3`, and `DEVICE_GATEWAY_AGENT_CIRCUIT_BREAKER_COOLDOWN_SECONDS`, default `5`; fail fast after consecutive stream-open failures
- `DEVICE_GATEWAY_AGENT_TLS_CA_FILE`, `DEVICE_GATEWAY_AGENT_TLS_CERT_FILE`, `DEVICE_GATEWAY_AGENT_TLS_KEY_FILE`, and optional `DEVICE_GATEWAY_AGENT_TLS_SERVER_NAME` for Agent Runtime mTLS; all three certificate files are required in `prod`
- `DEVICE_GATEWAY_LOG_LEVEL`, default `info`; use `debug`, `info`, `warn`, or `error`
- `DEVICE_GATEWAY_DEBUG_TOKEN`, optional; enables the development-only, token-protected direct robot MCP debug endpoints
- `DEVICE_GATEWAY_INTERNAL_TOKEN`, required in production; Consumer Service must send it in `X-Internal-Token` when calling Gateway internal endpoints

Consumer may request an online LS26 resource recheck through
`POST /internal/consumer/v1/devices/{deviceId}/resource-config/refresh`. The
authenticated JSON body requires `command_id`, a `resource` value of
`wake_word`, `prompt_tone`, or `all`, and a positive configuration `revision`.
The platform resource workflow uses `all` after both the Consumer-cached wake model
and prompt package are ready. Gateway reports `delivered=true` only after
the idempotent refresh event is written to the active AIUI WebSocket; it does
not claim that the device has downloaded or applied the resource.
- `DEVICE_GATEWAY_DEV_CONSOLE_ENABLED`, default `false`; exposes the virtual-device showcase only when `DEVICE_GATEWAY_ENV=dev`
- `DEVICE_GATEWAY_DEV_CONSOLE_SHARED_CANVAS_URL`, optional and dev-only; when set, the virtual device advertises the four `shared_canvas_*` MCP tools and Gateway proxies them directly to Shared Canvas
- `DEVICE_GATEWAY_SHARED_CANVAS_DEVICE_ID`, optional exact physical device ID; when set with the URL, Gateway adds the same four tools to that device's MCP catalog and executes them in the cloud
- `DEVICE_GATEWAY_ITOY_VIEWER_URL`, default `/itoy-viewer/itoy-embed`; the public iToy embed address used for published device characters. Use the shared HTTPS ingress path, or another browser-reachable HTTPS URL; do not use `localhost` or an internal service address.

Logs are structured JSON. In `dev`, they go to stdout and append to `logs/device-gateway.log` for local diagnosis. In `test` and `prod`, they go only to stdout; Kubernetes should collect them through the container runtime and the cluster logging backend.

### Virtual-device showcase

The showcase at `/debug/device/` is a browser-based virtual robot for internal
demonstration and full-link debugging. It opens a real Gateway AIUI WebSocket,
safely retries an unexpectedly closed connection up to five times with bounded
exponential backoff, but never restarts microphone capture automatically,
sends one `start`, continuously streams raw PCM16 across multiple automatically
segmented turns, and sends `end` only when the operator leaves continuous
conversation mode. It plays Agent PCM directly over that WebSocket, so the
first audio chunk can be heard without waiting for a complete WAV download;
a spoken interruption such as “停一下” can stop the browser speaker and start
a new turn. The page also answers the Gateway's MCP `initialize`, `tools/list`,
and `tools/call` requests.

To emulate the Reachy Shared Canvas adapter, configure
`DEVICE_GATEWAY_DEV_CONSOLE_SHARED_CANVAS_URL`. The browser publishes `shared_canvas_start`,
`shared_canvas_inspect`, `shared_canvas_edit`, and `shared_canvas_control` only
when the URL is present; Gateway calls the service without a Shared Canvas token.

The same page owns the demonstration-facing voiceprint lifecycle: query the
Agent profile, ask the virtual device to capture a five-second WAV through the
`voiceprint_enroll_capture` MCP tool, poll Agent enrollment, and unbind or
re-record the profile. The browser never receives the provider voiceprint ID
and diagnostic events redact inline audio. The existing Agent Service
`/debug/gateway` console remains linked as an auxiliary white-box diagnostic
surface, rather than the primary demo path.

The device-control card also reads the bounded Speech Synthesis voice catalog
through Agent's authenticated `ListTtsVoices` gRPC method. A selected voice is
stored only on the current Gateway Session and is added to subsequent
`StartTurn.attributes["tts_voice_id"]` values. Disconnecting the virtual device
restores the durable consumer-service setting or Agent default; the page never
connects to the TTS provider or receives provider credentials.
Each browser tab carries a server-issued `console_session_id` selector on its
WebSocket and TTS BFF requests so simultaneous tabs cannot change each other's
Gateway Session. This selector is not an authentication credential: the
HttpOnly, same-site cookie remains mandatory and supplies the trusted device
identity. Closing one WebSocket leaves that short-lived cookie to expire
naturally instead of logging out other tabs on the same origin.

For a local dialogue-voice fallback, set `DEVICE_GATEWAY_DEFAULT_TTS_VOICE_ID`
to a voice ID returned by Speech Synthesis `/v1/voices`. It is used only when
neither the turn nor the device's Consumer Service configuration selects a
speaker. A browser voice selection and durable device selection take priority;
the setting does not change a device's locally generated wake acknowledgment.

For a fast group-conversation demonstration, only this browser session in the
`dev` environment defaults automatic companion mode to enabled when Consumer
Service has no device policy or omits that field. A Consumer Service explicit
`false` still takes precedence. Physical-device sessions and every non-dev
environment continue to require an explicit durable policy.

The interaction hierarchy, capability mapping, demo scripts, and same-session
white-box boundary are documented in
[`docs/device-voice-chain-demo-prototype.md`](docs/device-voice-chain-demo-prototype.md).

The frontend is Vue 3 + TypeScript + Vite. It uses a small, explicitly
registered subset of `@arco-design/web-vue`, and pnpm is the checked-in package
manager. Build assets are emitted directly into the Go-embedded
`internal/httpapi/devconsole_dist` directory:

```bash
make web-install
make web-build
```

Start Gateway with the page explicitly enabled:

```bash
DEVICE_GATEWAY_ENV=dev \
DEVICE_GATEWAY_DEV_CONSOLE_ENABLED=true \
DEVICE_GATEWAY_AGENT_ENABLED=true \
go run ./cmd/device-gateway
```

When a device has a published iToy character, the console reads its
device-safe role projection from Consumer Service and renders it through
`DEVICE_GATEWAY_ITOY_VIEWER_URL`. The default expects the iToy Viewer to be
deployed through the same HTTPS ingress at `/itoy-viewer/itoy-embed`. A
browser on an HTTPS console must not point this setting at a local or HTTP-only
Viewer, because that would be mixed content and is blocked by the browser.

For a single-machine local demo, start iToy with the base path
`/itoy-viewer`, then set `DEVICE_GATEWAY_ITOY_VIEWER_UPSTREAM_URL` to its
origin (for example `http://127.0.0.1:3000`). Gateway proxies that origin at
`/itoy-viewer/`, so the browser still embeds the HTTPS, same-origin console
path. Do not put `/itoy-viewer` in the upstream value; Gateway preserves that
path when forwarding the request. The iToy project can be started with:

```bash
cd /Users/zhouyan/Projects/itoy-3d-viewer
ITOY_DEPLOY_TARGET=node ITOY_VIEWER_BASE_PATH=/itoy-viewer \
  NEXT_PUBLIC_ITOY_VIEWER_BASE_PATH=/itoy-viewer npm run build
PORT=3000 ITOY_INTERNAL_PORT=3001 ITOY_VIEWER_BASE_PATH=/itoy-viewer \
  VINEXT_OUT_DIR="$PWD/dist" node deploy/server.mjs
```

Then include this when starting Gateway:

```bash
DEVICE_GATEWAY_ITOY_VIEWER_UPSTREAM_URL=http://127.0.0.1:3000
```

For a cloud deployment, leave `DEVICE_GATEWAY_ITOY_VIEWER_UPSTREAM_URL` empty
and retain `DEVICE_GATEWAY_ITOY_VIEWER_URL=/itoy-viewer/itoy-embed`. Deploy the
Viewer through the same public HTTPS ingress with its `/itoy-viewer` prefix;
the Viewer chart already declares that route. This keeps both the creator page
and the device H5 on the browser-visible origin. Do not place pod DNS names,
cluster addresses, `127.0.0.1`, or an HTTP-only URL in
`DEVICE_GATEWAY_ITOY_VIEWER_URL`: those values either cannot be resolved by a
user's browser or will be blocked as mixed content.

For the voiceprint round trip, Agent Service must be able to call back into the
Gateway capture API. In the Agent process environment set:

```bash
AGENT_DEVICE_GATEWAY_URL=http://127.0.0.1:18080
```

Gateway uses `DEVICE_GATEWAY_AGENT_MANAGEMENT_URL` (default
`http://127.0.0.1:18081`) for the Dev Console profile BFF. Both services must be
restarted after changing these values.

Then open `http://127.0.0.1:18080/debug/device/`. For an isolated visual or
Gateway-only demo, set `DEVICE_GATEWAY_AGENT_ENABLED=false`; the page will show
Agent as disabled and the device session will still connect. Browser microphone
capture requires `localhost`/`127.0.0.1` or HTTPS.

#### 局域网 HTTPS（浏览器麦克风）

Gateway 可以在保留现有 HTTP 监听器的同时，额外启动一个 HTTPS 监听器。这样
实体设备、Agent 回调和已有的 TTS HTTP URL 继续使用 `:18080`，而浏览器页面
使用 HTTPS/WSS，不会因为局域网 HTTP 而被 Chrome 拒绝麦克风权限。

本机调试建议使用 [mkcert](https://github.com/FiloSottile/mkcert) 生成受信任的
开发证书；不要用浏览器未信任的自签名证书替代它。首次安装后执行：

```bash
brew install mkcert
TRUST_STORES=system mkcert -install
mkdir -p .local-certs
mkcert \
  -cert-file .local-certs/device-gateway.pem \
  -key-file .local-certs/device-gateway-key.pem \
  localhost 127.0.0.1 ::1 192.168.31.100
```

把最后一个 IP 改为实际运行 Gateway 电脑的局域网 IP。`TRUST_STORES=system`
会只写入 macOS 系统信任库；如果 `JAVA_HOME` 指向 Android Studio JBR，可避免
`mkcert` 额外写入应用包内 Java `cacerts` 时出现权限错误。浏览器 H5 只需要
macOS 系统信任库。然后以双监听方式启动：

```bash
DEVICE_GATEWAY_ENV=dev \
DEVICE_GATEWAY_DEV_CONSOLE_ENABLED=true \
DEVICE_GATEWAY_HTTPS_ADDR=0.0.0.0:18443 \
DEVICE_GATEWAY_HTTPS_CERT_FILE="$PWD/.local-certs/device-gateway.pem" \
DEVICE_GATEWAY_HTTPS_KEY_FILE="$PWD/.local-certs/device-gateway-key.pem" \
go run ./cmd/device-gateway
```

浏览器打开 `https://192.168.31.100:18443/debug/device/`；页面会自动把 WebSocket
升级为 `wss://`，并将会话 Cookie 标记为 `Secure`。`AGENT_DEVICE_GATEWAY_URL` 可
继续指向 `http://192.168.31.100:18080`，因为 HTTPS 和 HTTP 两个监听器共享同一
Gateway 会话。若浏览器运行在另一台电脑或手机上，还需要在该客户端信任 mkcert
根证书；仅在运行 Gateway 的电脑执行 `mkcert -install` 不会自动信任其他设备。

浏览器开发页通过当前 HTTPS Origin 生成播放 URL，因此不需要为了 H5 修改
`DEVICE_GATEWAY_PUBLIC_BASE_URL`。只有实体设备也需要走 HTTPS，并且已经信任该
证书时，才应把它修改为 HTTPS 地址。

The browser adapter never exposes the robot secret or token-signing key. It
issues a short-lived signed identity in an HttpOnly, SameSite cookie and rejects
cross-origin session and WebSocket requests. The routes are not registered in
`test` or `prod`, or when `DEVICE_GATEWAY_DEV_CONSOLE_ENABLED` is false.

Before starting the virtual device, the page can override its Device ID,
Product ID, and Agent ID. The selection is saved only in the current browser
and is frozen for the lifetime of the Gateway Session. For parallel debugging,
each developer must use a different Device ID; Device Twin state, voiceprint
profiles, and Agent TTS delivery are scoped by that ID. The selected
`(device_id, agent_id)` must already have the required Agent and policy
configuration—Dev Console identity selection does not provision it or silently
fall back to another Agent.

For LS26 official firmware integration, start with
[`docs/ls26-official-firmware-integration.md`](docs/ls26-official-firmware-integration.md)
and copy `configs/ls26-official.local.example.json` into a local config file.
The first pass deliberately keeps Agent Runtime disabled so the official
firmware can be validated against Gateway before the full cloud stack is
enabled.

For the complete generic new-hardware integration contract, including business
scenarios, capability dependencies, required/optional fields, WebSocket frames,
and Gateway return values, see
[`docs/new-hardware-device-integration.md`](docs/new-hardware-device-integration.md).

For new ListenAI firmware development, use the device-facing protocol contract
in [`docs/listenai-firmware-api.md`](docs/listenai-firmware-api.md). It covers
authentication, the control and media WebSockets, PCM uplink and playback,
feedback, MCP, emoji, asset upload, errors, and the recommended firmware state
machine.

### Development MCP smoke test

Set `DEVICE_GATEWAY_DEBUG_TOKEN` to a secret and restart Gateway in `dev`. The
token enables `POST /debug/mcp/smoke` only in `dev`; the endpoint reuses the
active robot WebSocket and is disabled in other environments. It defaults to
the read-only `audio_speaker_get_volume` tool:

```bash
curl -X POST http://127.0.0.1:18080/debug/mcp/smoke \
  -H "X-Debug-Token: $DEVICE_GATEWAY_DEBUG_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{}'
```

Send `{"execute":false}` to inspect the raw robot `tools/list` catalog without
calling a tool. For a direct, parameterized tool call, use
`POST /debug/mcp/call`; it requires `tool_name` and passes `arguments` through
unchanged:

```bash
curl -X POST http://127.0.0.1:18080/debug/mcp/call \
  -H "X-Debug-Token: $DEVICE_GATEWAY_DEBUG_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"tool_name":"audio_speaker_set_volume","arguments":{"volume":30}}'
```

Debug MCP resolves `product_id` and `device_id` from the authenticated online
WebSocket session; it does not use the static fallback binding. When exactly
one MCP-capable device session is online, `session_id` may be omitted as above.
If multiple sessions are online, the endpoint returns `409` instead of guessing
the target; pass the Gateway session ID shown by the device status/diagnostics:

```json
{"session_id":"sess_...","tool_name":"audio_speaker_set_volume","arguments":{"volume":30}}
```

Robot token checksum validation matches the firmware:

```text
checksum = md5(secret + deviceId + curtime)
```

The service never trusts identity fields in robot payloads. Trusted `tenant_id`, `product_id`, and canonical `device_id` come from the database binding and signed token. Agent `RequestContext.device_id` and `session_id` are built only from the authenticated WebSocket session.

When Agent integration is enabled, Gateway readiness requires Agent Service `/readyz`. Liveness remains local.

## Run

```bash
go run ./cmd/device-gateway
```

## Docker

```bash
docker build -t device-gateway:dev .
docker run --rm -p 18080:18080 \
  device-gateway:dev
```

When using a host-side ICO decoder, mount the decoder binary and point `DEVICE_GATEWAY_ICO_DECODE_CMD` to it:

```bash
docker run --rm -p 18080:18080 \
  -e DEVICE_GATEWAY_ICO_DECODE_CMD=/opt/device-gateway/bin/ico_decode \
  -v /path/to/ico_decode:/opt/device-gateway/bin/ico_decode:ro \
  device-gateway:dev
```

## Test

Development and CI use Go 1.26; the container build pins Go 1.26.4.
AIUI/Reachy 下行默认优先协商 Opus：客户端同时声明
`pcm_stream_playback=true`、`opus_stream_playback=true` 和 playback feedback，
且 `downlink_codec_preference` 为空或 `opus` 时，24kHz 单声道音频使用
20ms 原始 Opus 包（目标码率 32kbps）。START 的 `format.encoding=OPUS`；
VPCM v2 头的 decoded byte count 为 960，流控和播放时长仍按解码后的 PCM 计算。
每个播放流独立维护编码器；正常结束补齐尾帧，打断直接取消，不补发尾帧。
不支持 Opus、显式选择 `pcm` 或不匹配采样格式的客户端保持 PCM。
`DEVICE_GATEWAY_DOWNLINK_OPUS_ENABLED=false`（或配置文件
`downlink_opus_enabled: false`）可回退，默认值为 true。
使用 `CGO_ENABLED=1` 编译并安装 libopus；无 CGO 的 AIUI 下行自动回退 PCM。
日志 `tts_pcm_stream_started` 的 `encoding` 字段可确认实际下行编码。

Xiaozhi audio support additionally requires libopus and CGO. On macOS with
Homebrew, install `opus` and `pkg-config`; the production Docker image installs
and links libopus itself. A `CGO_ENABLED=0` build remains usable for legacy
AIUI devices, but rejects Xiaozhi `hello` with `opus_unavailable`.

```bash
make verify
make verify-web
```

`make verify` checks the Agent contract checksum and Go formatting, then runs
`go vet`, the full test suite, and the full race-enabled test suite.

## Compatibility status

Compatible now:

- `POST /v1/auth/tokens` request/response field names
- `GET /v1/interaction?param=<base64-json>`
- `GET /v1/websocket` ListenAI firmware compatibility path; defaults to `scene=main`, `type=fullduplex`, and `mcp=true`
- `GET /xiaozhi/v1/ws` Xiaozhi protocol v1 path with signed-token device binding,
  16 kHz mono Opus microphone input, JSON-RPC MCP, and 24 kHz mono Opus TTS output
- `Authorization: Bearer <token>`
- AIUI actions `start`, `end`, `cancel`, and `mcp`
- Downstream actions `connected`, `started`, `result`, `finish`, `error`, and `vad`
- Clients that opt in with interaction parameter `asr_rejection_feedback:true` receive
  `{"action":"vad","reason":"transcript_quality_rejected","retryable":true}` when
  ASR hears an utterance but rejects its transcript quality. The audio stream remains
  open so the client can show retry guidance without restarting capture. Legacy
  firmware receives no new frame.
- Accepted PCM is logged as `device_gateway.audio.accepted_summary` once per second and
  at capture boundaries instead of once per binary frame. Each summary retains frame and
  byte totals, playback-guard counts, the audio epoch, and the authenticated device binding.
- External-host `event`, `status`, `ping`, `pong`, `TAKE_PHOTO`, and `TAKE_PHOTO_RESP` parsing
- TTS result with `data.content = base64(url)` and `GET /v1/aiui/tts/{id}`
- Firmware advertising both `playback_feedback:true` and `pcm_stream_playback:true`
  receives Agent PCM16 immediately
  over the existing WebSocket as `pcm_stream start`, binary PCM frames, and
  `pcm_stream end`. Legacy firmware keeps the URL path.
- Emoji search with `{"words":"开心"}` and robot-compatible `data.results` image URLs
- In-memory twin and command ledger debug views
- ICO audio frames through an external server-side `ico_decode` command
- Agent partial/final transcript input, TTS delivery, playback feedback, terminal state, and device tool round trips
- Trusted-context clients for all retained Agent control and history RPCs

ICO audio:

- The official LS26 v2.5.1 firmware we observed sends `params.aue:"ico"` and WebSocket binary frames produced by the firmware-side `ICOEncoder`.
- The `robot-xlr` LS26 cloud-integration branch intentionally leaves `SEN_AUDIO_BY_ICO` disabled in `robot-xlr/arcs-sdk/components/lisa_porting/net/lisa_websocket.h`, so it advertises `aue:"raw"` and sends raw PCM16 binary audio.
- `device-gateway` can accept the official ICO firmware format when `DEVICE_GATEWAY_ICO_DECODE_CMD` points to a host-side decoder. The legacy command contract is one process per frame: stdin is the raw ICO frame and stdout is PCM16 little-endian mono bytes. For production throughput, use `persistent:/path/to/decoder`: Gateway keeps the process alive and exchanges frames as a 4-byte big-endian length followed by payload, for both ICO requests and PCM16 responses. Empty output, odd byte length, timeout, or a decoder failure is treated as an invalid audio frame.
- The repo only contains the firmware-side `libico.a`, not a macOS/Linux server library. Until a vendor host decoder binary is supplied, ICO start/binary frames fail explicitly with AIUI `error` code `415` instead of being mislabeled as `pcm16`.
- Raw PCM16 is accepted for firmware builds that send `aue:"raw"` or `aue:"pcm16"`.

Deferred:

- No Product Runtime or ModelBridge binding in this round.
- No product/admin HTTP API is added for Agent control or history; those planes remain trusted internal clients.

## MCP and Agent Service

The Gateway is the only owner of the robot WebSocket and acts as the MCP
client/proxy. It discovers `initialize` / `tools/list` on demand, forwards the
live device catalog unchanged to Agent Service, freezes that session-scoped
catalog, validates it before `tools/call`, and waits
for the correlated result. Agent Service must consume this through its existing
bidirectional data-plane stream: it emits `ToolRequest`, Gateway executes MCP,
then Gateway returns `ExternalResult` on the same stream. For an accepted
final transcript, Gateway also passes the robot MCP catalog to Agent as bounded
runtime metadata; Agent exposes it to Main planning only and can invoke the
`esp_device` alias with an exact catalog action.
The same stream now also carries partial/final transcript revisions, TTS,
playback feedback, terminal state, and fail-closed body intents. See
[`docs/mcp-agent-bridge.md`](docs/mcp-agent-bridge.md) for the MCP security
boundary and [`docs/agent-service-integration.md`](docs/agent-service-integration.md)
for complete Agent interface and delivery behavior.
