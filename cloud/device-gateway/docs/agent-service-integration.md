# Agent Service integration

## Boundary

Input is an authenticated Device Gateway WebSocket session plus robot transcript, control, and MCP response events. Output is Agent Service gRPC traffic and the existing AIUI device frames. Device Gateway does not proxy Agent Service management endpoints, developer console routes, or gRPC methods to the public robot HTTP surface.

The canonical wire contract is `api/proto/agent/v1/agent_runtime.proto`. Its provenance and checksums are recorded in `api/proto/agent/v1/PROVENANCE.md`.

## Identity and authentication

- `RequestContext.device_id` comes from `Session.DeviceID`, which is established by the configured binding and verified token.
- `RequestContext.session_id` is the Gateway-created WebSocket session ID.
- Payload fields named `device_id`, `session_id`, `tenant_id`, or similar are stripped or ignored and are never copied into Agent requests.
- Every gRPC call includes `x-yxcj-workload-id: device-gateway` (configurable).
- Development permits plaintext loopback gRPC. Production configuration is rejected unless CA, client certificate, and private key are all present; TLS uses a minimum of TLS 1.3.
- Every stream command has a strictly increasing `gateway_seq`, request deadline, contract version, and non-empty idempotency key.

## Interface coverage

| Agent interface | Gateway integration |
| --- | --- |
| `AgentRuntimeDataPlane.Run` | One bidirectional stream per authenticated robot WebSocket session. Typed send methods cover start, revision, cancel, pause, resume, external result, presence, and playback. |
| `AgentRuntimeDataPlane.StreamAudio` | One live PCM16 stream per robot capture epoch. Continuous capture reuses that stream across committed utterances and Agent turns; Gateway forwards decoded PCM only, and Agent returns normalized ASR/voiceprint evidence. |
| `AgentRuntimeDataPlane.StreamTtsAudio` | Opened before a turn. For firmware advertising `pcm_stream_playback:true`, Gateway forwards each validated PCM16 chunk immediately on the device WebSocket. Legacy firmware retains the WAV URL hand-off. |
| `ConversationControl` | Trusted-context wrappers cover all 8 unary methods. Device tool settlement uses the newer `ToolRequest.expected_state_version` fence directly. |
| `ConversationHistoryService` | Trusted-context wrappers cover all 5 unary methods. They are available to future internal Gateway workflows without adding a public admin route. |

## Runtime mapping

| Source | Agent/Gateway action | Device result |
| --- | --- | --- |
| robot PCM16 audio | `StreamAudio.start/audio/stop`; only Agent's `utterance_committed` ASR evidence creates `StartTurn` and final `InputRevision` | Agent injects voiceprint policy and processes the current voice turn |
| `TtsText` + `StreamTtsAudio` | Agent Service synthesizes; Gateway either forwards PCM16 chunks directly or wraps a completed/HTTP stream as WAV for legacy clients | `pcm_stream start` + binary PCM + `end`, or legacy AIUI `result` containing `base64(url)` |
| robot `action: "playback"` | Gateway validates the issued `delivery_id` and expands device `started`/`completed` into the ordered Agent playback state sequence | Protected openings can release from the real player terminal event |
| trusted ASR during active playback | Gateway closes any live TTS stream and emits one numbered, non-final IAT result; a later `PlaybackInterrupt` is deduplicated | Existing firmware stops its TTS player without downloading a synthetic silence URL |
| `ToolRequest` with `EXECUTION_DEVICE` | Existing MCP ledger and robot `tools/call` request | ACK/NACK becomes fenced `ExternalResult` |
| `BodyIntent` | Logged and ignored until an allowlisted body mapping exists | No robot motion is emitted |
| `RunTerminal` | Terminal status is checked against the current run | AIUI `finish` or safe `502` error |

Stale run events and stale `StartTurnAccepted` events are ignored. A delivery ID is sent at most once per active AIUI turn. Agent terminal delivery is serialized after any preceding TTS delivery.

In continuous interaction mode, `utterance_committed` is a sentence boundary,
not an audio-session boundary. Gateway keeps the existing `StreamAudio` open
and continues forwarding PCM for later turns. It sends `StopAudioStream` only
when capture explicitly ends or is cancelled, when the configured follow-up
idle window expires, or when an obsolete stream must be replaced. The
one-second frame-gap guard remains limited to non-continuous capture.

Firmware advertising both `playback_feedback:true` and `pcm_stream_playback:true` receives one ordered PCM stream per Agent `delivery_id`: a JSON `start` control frame, raw PCM16 WebSocket binary messages, then JSON `end` or `cancel`. Clients that additionally advertise `pcm_stream_output_lane:true` receive `start.output_lane` using the Agent Runtime `OutputLane` numeric values, so firmware can distinguish Quick/status audio from the Main answer without inspecting spoken text or depending on URL delivery. Existing direct-PCM clients that omit the new capability retain the original `start` payload. The stream format is explicit and currently limited to little-endian signed 16-bit PCM, 8–48 kHz, and one or two channels. Binary messages have no custom header because a connection has at most one active downlink PCM stream and WebSocket ordering supplies the boundary.

Firmware advertising only `playback_feedback:true` continues to receive one audio URL per Agent `delivery_id`. Both transports report real player states with `action:"playback"`; Gateway forwards `ACCEPTED -> STARTED -> SENTENCE_STARTED -> SENTENCE_COMPLETED -> COMPLETED` to Agent Service. Device stop and playback error map to `CANCELLED` and `FAILED`. Unknown delivery IDs and feedback from clients that did not advertise the capability are rejected.

Legacy firmware keeps the URL transport and PCM-duration estimate. Direct-PCM firmware receives `pcm_stream cancel` on playback interruption, avoiding the compatibility silence URL. `PlaybackInterrupt` does not emit a stop frame while the playback window is idle. During active legacy playback, trusted ASR uses a non-final AIUI IAT frame with numeric `result_id`; the 50 ms silence URL remains only as a compatibility fallback when no trusted transcript is available. `PLAYBACK_ACCEPTED` means the first PCM stream control frame was accepted for delivery, not that playback completed. Synthesis, WebSocket delivery, or device playback failure produces a terminal playback state with a stable reason code.

When `DEVICE_GATEWAY_AUDIO_VAD_URL` is configured, Gateway mirrors microphone
PCM to Turn Detector's `/audio/vad/ws` throughout the audio epoch. PCM still
streams continuously to ASR and is never held frame by frame. Before Gateway
sends any non-empty voice transcript to Agent Runtime, it requires a fresh,
stable `is_speech` observation bound to that `audio_epoch + utterance_id`.
Each 20 ms detector frame carries its stream-relative audio range. Gateway
matches the accumulated stable-speech interval against ASR word/speaker timing,
so later speech cannot authorize an earlier utterance. Evidence is fenced by
the ASR audio epoch, not by playback/dialogue sub-windows: a barge-in may stop
playback without erasing proof for the still-active utterance, while a new audio
epoch always clears it. Corrections for the same utterance reuse its decision. A
final waits only while the detector watermark is behind, bounded by 1.2 seconds;
once the detector has processed past the utterance, a negative result returns
immediately. Missing, disconnected, lagging, backpressured, or cross-window
evidence fails closed and does not create a model Run. Detector infrastructure
failures are logged separately from a completed non-speech classification and
may emit a local retry prompt instead of silently dropping accepted ASR. During
playback, the same VAD stream additionally feeds the existing near-field,
identity, and ASR barge-in policy. Low-latency near-field interruption remains
independent of final semantic admission. If it has already stopped playback but
the mandatory human-speech gate rejects that exact `audio_epoch + utterance_id`,
Gateway debounces a local retry prompt for two seconds. Every later ASR revision
for the same utterance restarts the debounce; accepted human-speech evidence
cancels it. A different utterance cannot consume or refresh this recovery latch.

Playback detection has a bounded time window. Missing device playback feedback
cannot leave the session permanently in barge-in mode; after the window expires,
subsequent audio and ASR finals follow the ordinary conversation path.

## Readiness and observability

With Agent integration enabled, `GET /readyz` requires:

- valid local device binding;
- Agent Service management `GET /readyz` success;

Logs include trusted device/session/trace context through the existing structured logger. Transcript and TTS text contents are not logged; only identifiers, state, and byte lengths are recorded. No schema or database change is made in Device Gateway.

## Verification

Run from the repository root:

```bash
make verify
GOCACHE=$(pwd)/.cache/go-build-race go test -race ./internal/agentbridge ./internal/agentclient ./internal/httpapi \
  -run 'Test(ClientConnectsDataControlAndHistoryPlanes|RobotAudioRunsAgentAndDeliversTTS)$' -count=1
```

The end-to-end test uses real loopback gRPC, HTTP, and WebSocket transports and verifies that spoofed identity fields do not reach Agent Service.
