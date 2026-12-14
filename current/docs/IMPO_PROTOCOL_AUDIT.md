# Impo Gadget protocol audit — 2026-11-02

This audit reads public official sources and the existing vendored SDK. It did not access an account, reuse any Reachy identity, authorize a new installation, operate hardware, or change the existing SDK.

## Pinned evidence

- Official client/contracts main: `impoai/impo@45cc0886917d8d864c957545ea4bbb7c5b89fa83`, live GitHub branch queried this run. Repository explicitly excludes the agent server.
- Official Gadget SDK main: `impoai/impo-gadget-sdk@f554294432dc0af7c5aadbbfa916e5b212f5503c`, live GitHub branch queried this run. The workspace's `vendor/impo_gadget_sdk/UPSTREAM.json` pins this same commit.
- Audit-only source snapshots: `/tmp/impo-contract-audit-src/`. They are not deployed services or account state.
- Source/API contracts establish the intended implementation, not proof the user's installed iPhone 1.0 (247), account or current production deployment exposes every feature. Actual enrollment/client/device validation remains necessary.

## Formal no-BLE enrollment

[Official contract](https://github.com/impoai/impo/blob/45cc0886917d8d864c957545ea4bbb7c5b89fa83/contracts/developers.md), [official helper](https://github.com/impoai/impo/blob/45cc0886917d8d864c957545ea4bbb7c5b89fa83/web/developers/public/examples/impo_connect.py), [official developer docs source](https://github.com/impoai/impo/blob/45cc0886917d8d864c957545ea4bbb7c5b89fa83/web/developers/src/Docs.tsx).

1. Open `https://impo.ai/developers/` using the existing Impo Clerk account. Registration is documented as self-service without invitation, allowlist, review, or quota. Enter individual/company, name, contact email and intended use; registration itself does not grant installation consent.
2. Create a new independent product under `https://impo.ai/developers/gadgets`; do not edit or reuse Reachy. Save the product's dev manifest, then generate a Gadget key on its Keys & connections tab. The `impo_dev_…` key appears once and is a backend credential.
3. Backend `POST /api/v1/developers/device-authorizations` with bearer Gadget key and `{requestId: UUID, name: string}`. Expected 201 response `{deviceCode,userCode,verificationURI,expiresAt,interval:10}`. Identical retries must reuse the durable UUID and same body; input conflicts return 409.
4. The user opens the returned official verification URI, confirms product and installation name, and approves using their own Impo account. No BLE is involved. A server without BLE therefore has a formal supported route.
5. `POST /api/v1/developers/device-token`, bearer temporary `deviceCode`, body `{}`. Pending is HTTP 202 with Retry-After 10. Paired is HTTP 200 `{status:'paired',connectionId,pairing}`. Codes expire in ten minutes; 401, 403 and 410 are terminal. Transient transport/503 errors retry the same inputs within the deadline.
6. Persist `pairing` privately. Official fields: `access_token,refresh_token,token_type,api_url_v2,noise_host,access_token_saved_at`. Token type is `device`. These are installation credentials, not account API or developer authorization.
7. The official Python example adds a locally generated `node_id` and `display_name` to pairing.json. The contract does not mint a fixed node ID from the authorization UUID. Root runtime can pass its separately initialized, stable `impo-device-<uuid>` node ID and preserve it on restarts.

The installation is owned by the approving account, and a pairing owns its registered nodes. It cannot replace a node owned by a different pairing, answer another socket's invocation or subscribe to another pairing's replies. Additional reply sockets must prove the same pairing ownership. User revocation invalidates the installation; revoking only a developer key prevents new/pending enrollments but does not revoke existing issued pairings.

Implementation supplied separately: `impo_devices/authorize.py`, independent standard-library implementation of this contract. It does not vendor or modify the upstream helper. It persists the request UUID before network I/O, resumes the same enrollment after interruption, stores secrets in files mode 0600 under a private directory, avoids printing credentials, and preserves existing pairing.json. The public consent URI/user code are intentionally displayed for user approval. No real authorization was performed.

## Identity and product manifest

[Official identity contract](https://github.com/impoai/impo/blob/45cc0886917d8d864c957545ea4bbb7c5b89fa83/contracts/gadget-identity.md).

- `node_id` identifies an independently registered device node. `product_id` identifies its kind/capability product. `model_id` in the Linux SDK is not a substitute for `product_id`.
- Custom `link.register.params.product_id` binds only when the product owner is the same account that approved the installation. Unknown product, another owner's product, missing manifest and manifest mismatch are separate setup diagnoses.
- Linux SDK `DeviceDescription.register_params()` currently omits `product_id`; add it in the project-specific description/subclass without altering vendor source.
- Linux registration retains `platform:'linux'`, `device_family:'homehub'`. The Linux SDK explicitly warns against `device_family:'link'` or advertising `device.ota`, because those can trigger ESP32 OTA behavior.
- Firmware sends implemented `commands_v2`; the manifest supplies instructions and schema. Every manifest command must be implemented by registration. Extra registered commands omitted from a bound manifest are not exposed to the agent. `impo_gadget_command` validates schemas before invocation.
- A custom missing product can connect and execute registered commands while remaining `Custom · Not set up`; online alone is not product setup or physical reachability.
- Manifest input: `{minFirmware,systemPrompt,commands,events}`. Schema is a documented subset, including additionalProperties:false, integer/number bounds, maxLength, required, enums, arrays; unsupported JSON Schema keywords are refused.
- Product management is under `/api/v1/developers/gadget-products`; `PUT /:id/manifests/dev` both saves and refreshes applicable gateway routes. A custom gadget uses the `dev` manifest selected by highest minFirmware not above its version.

## Connection and command/result/state wire protocol

[Linux LinkSession](https://github.com/impoai/impo-gadget-sdk/blob/f554294432dc0af7c5aadbbfa916e5b212f5503c/linux/src/impogadget/link_client.py), [ESP32 control implementation](https://github.com/impoai/impo-gadget-sdk/blob/f554294432dc0af7c5aadbbfa916e5b212f5503c/esp32/main/noise_control.cpp).

- Fetch per-VM credentials using the installation access token. Open `wss://<noise_host>/v1/noise?vm_id=<vm_id>` with per-VM bearer in Authorization, then Noise XX and an HTTP-envelope multiplexing layer. This is not arbitrary MQTT or a generic MCP transport.
- Control is a long-lived `POST /link-control`; each JSON message is prefixed by a little-endian u32 byte length.
- Registration: `{type:'req',id:<uuid>,method:'link.register',params:{node_id,display_name,platform,version,device_family,model_id,is_wakeup_supported,commands_v2,product_id}}`.
- Invocation: `{method:'link.invoke',id:<invocation id>,command:<name>,params:{...},timeout_ms?:number}`.
- Result: `{method:'link.result',id:<same invocation id>,ok:boolean,payload?:JSON,error?:string}`. Linux SDK runs handlers in a thread pool and emits the returned result. The standard SDK does not independently prove a physical device received, started or completed an action; adapters must provide that evidence in payload and keep unknown outcomes unknown.
- Event: `{method:'link.event',params:{event:<declared name>,data:{...}}}`. The manifest declares event names and meanings, firmware event descriptions are ignored.
- Presence keepalive exists as `{method:'link.heartbeat'}` in official ESP32 implementation. There is no audited generic `link.state` command or stage-ACK/result lifecycle. Query a declared device.health/status command and report adapter/physical timestamps explicitly; use declared events for meaningful device state/evidence.
- `link.unpaired` or `node.unpaired` server events are terminal removal. Reconnects must not replay physical effects from an application work queue; use durable application invocation IDs and deadline/evidence tracking.

## Device chat submission and reply subscription

[Linux text submit](https://github.com/impoai/impo-gadget-sdk/blob/f554294432dc0af7c5aadbbfa916e5b212f5503c/linux/src/impogadget/link_client.py), [ESP32 subscription parser](https://github.com/impoai/impo-gadget-sdk/blob/f554294432dc0af7c5aadbbfa916e5b212f5503c/esp32/components/impo/impo_chat_link.c), [ARCS voice submission](https://github.com/impoai/impo-gadget-sdk/blob/f554294432dc0af7c5aadbbfa916e5b212f5503c/arcs/gadget/gadget_voice.c), [ARCS parser](https://github.com/impoai/impo-gadget-sdk/blob/f554294432dc0af7c5aadbbfa916e5b212f5503c/arcs/gadget/gadget_voice_logic.c).

- Formal text input on the authenticated gadget Noise session: `POST /chat/stream` JSON `{message:<text>,output_modality:'text',device_id:<node_id>,session_id?:<chat identifier>}`. SDK comments say absent session_id routes to main chat, while newer developer Docs describe the gadget's conversation; this deployment difference must be validated, not inferred from titles. `chat_id` is not an API field.
- Formal audio evidence: official ARCS firmware posts `{message:'',output_modality:'text',items:[{type:'file',mime_type:'audio/wav',filename:'voice_note.wav',data_base64:<WAV>}]} ` on its already registered session. This does not imply an existing cloud can supply such audio without an integration hook.
- `/chat/stream` response is submission ACK, not assistant text. `message_id` and optional `reply_to_message_id` appear at top level or within `result`.
- Official firmware opens separate long-lived `POST /chat/subscribe`, body `{}`, `Content-Type:application/json`, `Accept:application/x-ndjson`, on the same Noise session. The current Linux SDK lacks this subscriber and must be extended in project code for P2.
- Official NDJSON parser accepts `{type:'event',event:<event name>,payload:{...}}`. Event names: `message.user`, `delta.message_start`, `delta.text_append`, `delta.message_done`, `message.assistant`.
- Payload identifiers: `message_id` or fallback `id`; `reply_to_message_id` or fallback `parent_message_id`. Text fields include `display_text`, `content`, `text` and readiness `display_text_ready`; event sequence `seq` is parsed from the outer event envelope by the ESP32 parser. It accepts event_name/event aliases inside payload. `delta.text_append` is provisional incremental text, and message_done/full is eligible only when ready.
- Correlate the assistant's parent to the submitting ACK's message_id or ACK reply_to_message_id. Multiple final assistant message IDs may belong to one input. Deduplicate by message ID and, where present, stream sequence; never by text equality. Keep pre-ACK messages provisional until their parent can be validated.
- A final assistant message is not proof the entire turn is complete. Official firmware uses a three-second quiet heuristic, not an audited authoritative turn-completion event. Do not promote this heuristic to execution/correctness guarantees.
- Official ARCS helper permits missing parents and uses a small in-memory dedup ring; that is insufficient for this task's strict source-turn isolation. A project reducer should fail closed for parentless messages and preserve cancelled turn parents/tombstones across replay boundaries.
- Stream/request cancel functions close local streams and stop local output. No formal gadget agent-run cancel endpoint was established in audited sources. Do not claim stopping a subscription cancelled already-started server work/tools or automatically fail over to a second agent.
- App conversation routes and gadget link routes are different protocols. Native app `/submissions` SSE contracts cannot simply be sent to the gadget gateway.

## Same-account cross-device control

- Developer Docs explicitly state a pairing has no direct access to other gadgets or the account API, but its messages are processed by the account's Impo agent using enabled tools/context. Pairing token is not an account token.
- The identity contract describes `impo_gadget_command`; however the agent server is not open-source here, and these sources do not prove which target-node tools the running Gadget conversation exposes. Validate actual same-account A→B and B→A behavior before reporting native intercontrol.
- Supported fallback shape: expose a custom, manifested, schema-restricted `device.route` command on A's own adapter; map target aliases to independently authorized B records and a fixed command allowlist, check ownership/source allowlist/deadline and use B's real backend. Each registered Gadget still keeps its own independent pairing/node identity. This is an adapter routing capability, not stolen pairing access.

## Native iPhone limitations

[Native tool contract](https://github.com/impoai/impo/blob/45cc0886917d8d864c957545ea4bbb7c5b89fa83/contracts/native-device-tools.md), [AppModel](https://github.com/impoai/impo/blob/45cc0886917d8d864c957545ea4bbb7c5b89fa83/ios/App/Sources/AppModel.swift), [location reader](https://github.com/impoai/impo/blob/45cc0886917d8d864c957545ea4bbb7c5b89fa83/ios/App/Sources/DeviceDataService.swift).

- `impo_get_current_location` exists for the specific iPhone installation attached to the message. The worker never borrows another same-account device's capability. Task conversations have no native tools.
- AppModel's startDeviceConnection, deviceToolAllowed and executeDeviceInvocation require isForeground. This is not a supported lock-screen/background remote location service.
- Location is registered only with existing When In Use/Always permission; tool calls never prompt. It returns source `ios.core_location`, observed_at from CLLocation's actual fix.timestamp, coordinates, horizontal_accuracy_m, precise and place data. No fix within fifteen seconds yields location_unavailable.
- No official phone ring/alert/find-my command was found among registered native capabilities. Ordinary app push notifications do not establish an arbitrary phone-alert tool.
- Thus native same-account phone installation alone cannot satisfy hardware Gadget→locked/background iPhone locate/alert. A separate official provider such as Home Assistant Companion is the appropriate implementation candidate, with its own actual permissions, network and observed evidence, pending target iPhone acceptance.

## Feasible near-term implementation

1. Independent per-device root runtime on an always-on host; project-specific registered capabilities and product_id; no generic shell/filesystem/OTA commands.
2. Use the official developer no-BLE enrollment helper, get independent user consent, then expose only genuinely supported physical/cloud commands. Distinguish link registration from product setup and physical online status.
3. Use a durable operation journal for physical effects and uncertain outcomes. Do not interpret cloud HTTP 200 as physical completion.
4. Implement the pure chat correlation reducer now; leave the transport/ASR/voice playback hooks explicitly pending until a real source can supply final ASR/audio and single-agent control.
5. Keep iPhone provider independent. Mark P1/P2/P3/P4 acceptance incomplete until actual Impo Desktop/iPhone commands, real hardware effects, reply playback, target iPhone observation and adverse-condition tests are recorded.

## Pure reducer supplied

`impo_devices/turns.py` and `tests/test_turns.py` implement only correlation, with trusted account/node/session scope, explicit begin and ACK acceptance, provisional pre-ACK finals, parent-to-ACK validation, multiple message IDs, durable message-ID deduplication, persistent closed/cancelled-turn parent tombstones, explicit local cancel/timeout, and rejection of user/tool/receipt events. Final text must be authoritative full text in a ready done/full message. The reducer does not assemble delta fragments into playable text; it waits for a final full message. This avoids ambiguous replay of append deltas and allows reordered final messages without dropping them behind a sequence high-water mark. It never ends a whole turn merely because a message finalized. No transport, ASR hook, server-side cancellation, tool invocation or playback is implemented in this reducer. Tests are synthetic and do not constitute P2 acceptance.

## 2026-11-02 线上门户漂移与真实验证

保留上述固定SDK及公开impo合同快照，不升级vendor。当前正式门户 `/developers/keys` 的实际权限说明与其链接的[官方开发者skill](https://github.com/impoai/impo-developer-skills/blob/8577fb75388273fe3b954f8933923efce7737912/skills/impo-gadget-developer/SKILL.md)表明：API key是账号级管理/开发设备配对凭据，`POST /pairings`直接签发单设备tokens，连接再声明产品UUID。此前公开developers.md仍描述产品级key+device-authorizations，不应强行拿它代替线上流程。新增account_pairing.py只实现当前受限配对，旧辅助器保留。

正式LS26 USB产品/manifest rev1、账号配对、真实Noise link.register、桌面Gadget health和同会话chat submit/subscribe手工文本往返均已通过。第一笔音量写入仍是此前真实This computer入口的80→75，未为Gadget重复写入。iPhone、设备ASR/TTS/播放及现场声音仍分别待验收。原始ID和证据索引见ACCEPTANCE.md、CHAT_TRANSPORT.md。
