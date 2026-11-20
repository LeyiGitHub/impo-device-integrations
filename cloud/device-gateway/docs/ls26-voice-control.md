# LS26 exact plain-text speech (default off)

This additive protected integration reuses the existing Speech Synthesis gRPC
port and the session's single ordered PCM egress queue. It creates no Agent run,
ASR turn, announcement, debug control route, expression schedule or second
operation database. The existing `device_gateway_ls26_operation` JSON ledger
stores the immutable speech intent and delivery before synthesis, and persists
the first-PCM intent before START can enter the original writer.

## Admission

`DEVICE_GATEWAY_LS26_SPEECH_ENABLED=true` and the independently provisioned
server-side grant `allow_speech_say:true` are both required. Volume authorization
does not authorize speech. The existing exact source/account/tenant/product/
canonical-device/robot-device grant and fresh Consumer authority check remain.
No credential is stored in an operation. Missing grant configuration returns404.
The configured Speech Synthesis endpoint must be the existing approved service.

A current authenticated physical AIUI Control session and a real Media socket
must advertise PCM stream playback, media websocket, playback feedback and
urgent playback stop. Playback feedback on Control is separately negotiated
and optional. Session/coordinator/control/media epochs must be real, positive
and current. The microphone capture epoch is an observed fence: a freshly
connected, idle session may truthfully report zero and accept external output
without a prior user utterance. It is never changed to one for playback. A
retired positive capture epoch remains unavailable. GET never manufactures an
audio epoch, microphone capture, media link or MCP speech tool.
MCP tools/list is only a bounded read-only liveness refresh, never say capability.

The Actor acquires one external owner atomically only while Turn, Response,
Output, PCM and repair prompt are idle. Failed acquisition leaves the existing
physical playback fence unchanged. A validated hardware wake, actual capture
start/reset/cancel/retirement, accepted human turn, interruption, audio epoch
change or transport replacement revokes the owner. A separate Actor input
boundary fence changes on observed events and is included in the opaque context
hash, preventing an old zero-epoch context from reacquiring output after wake.
A pending verified wake is busy. New ordinary output
cannot acquire the speaker underneath it. Each START/PCM/END keeps the original
Control and Media connection pointers and epochs under the existing write locks;
no replacement socket can receive relabelled old speech.

The observed capture fence is independent of the canonical ASR `AudioEpoch`.
Real Media recovery can advance the former before any ASR Turn is collected;
an ended capture can also remain the most recently observed fence. External
admission freezes that exact value in the actor's separate `ExternalAudioEpoch`
and freezes `ExternalInputFence`, without dispatching `EventAudioStarted` or
changing the canonical ASR epoch. Only a fresh authenticated external lease can
use that fence after retirement. The ordinary Agent stale-epoch check remains
unchanged. Every frozen writer, EOS and actual device receipt checks the same
live owner and observed fence; a later wake/start/retirement cancels the lease
even when the observed epoch integer does not change.

A finished listening conversation remains `ENDED`. A new, scoped external
speech POST may establish one standalone output lease only while that ended
conversation is idle and its original Control and Media links are current.
Only the authenticated POST sets the actor's internal standalone authorization;
request JSON cannot supply it. It freezes the existing SessionGeneration,
capture/input fences and a new monotonic playback generation, and does not
activate ASR, invent a wake, or restart the earlier operation. `ENDING`, inactive
transport, debug voice blocking and the existing quiet gate remain unavailable.
GET remains read-only and binds dialogue state, standalone admissibility,
debug state and quiet state/epoch into the opaque context proof. An ended
conversation with active capture is busy, rather than unsupported.

Real wake, capture start/retirement, link replacement, debug changes and quiet
gate transitions revoke the exact prior output. A higher-generation legitimate
ASR activation explicitly revokes a standalone owner before normal input can
take over. Late PCM/EOS/receipts cannot revive it. The existing quiet policy is
not cleared by an external command or GET; its legitimate wake/reset paths keep
their established behavior.

## HTTP contract

All routes require the existing scoped bearer grant. Prefix:
`/internal/integrations/v1/ls26/voice`.

- `GET /context` returns exact scope/source, authenticated session/control epoch,
  cached MCP catalog version (not a speech tool), last_seen_at/observed_at,
  voice_context_version (SHA256), audio_epoch/media_epoch/session_generation/
  coordinator_epoch, voice_enabled/say_supported/busy, the five boolean
  capabilities, max_text_runes80/max_text_bytes320/max_deadline_seconds20.
  `audio_epoch_semantics:"observed_capture_fence_v1"` and
  `cold_idle_supported:true` explicitly identify the zero-epoch contract and
  are bound into the context hash. Support still requires actual links,
  capabilities, idle owner, server feature, scoped grant and current authority.
  The existing protected response also contains `say_unavailable_reason` when
  unsupported and a body-free `readiness` projection: canonical/retired capture
  epochs, capture flags, session/link states and epochs, and the input fence.
  These diagnostics contain no transcription or additional account credentials.
  `standalone_admissible`, `external_standalone`, `debug_voice_blocked` and
  `quiet_voice_blocked` are booleans. The fixed unavailable reasons include
  `debug_voice_blocked` and `quiet_voice_blocked`.
- `POST /operations` accepts exactly the existing ten request fields
  request_id/invoke_id/source_node_id/action_id/session_id/connection_epoch/
  catalog_version/deadline_at/tool_name/arguments plus voice_context_version,
  audio_epoch,media_epoch,session_generation,coordinator_epoch,text_sha256.
  audio_epoch must be explicitly present as an unsigned integer, including
  literal zero. Missing/null/boolean/fractional epochs are rejected. Voice
  operation responses and persisted JSON retain top-level and speech epoch zero;
  the existing volume-only request/response shape is unchanged.
  tool_name is the logical `speaker.say`; arguments is exactly `{text:string}`.
  Freeze the exact context and raw text hash. Deadline is future, <=20seconds
  and no later than grant expiry. Plain text is 1..80 Unicode codepoints and
  <=320 UTF8 bytes, without edge whitespace/control/formatting/URLs/SSML or
  characters changed by the existing presentation/speech normalizers. Reject
  invalid input rather than rewriting it. Fresh admission returns202; original
  operation replay returns200. Duplicate IDs never start synthesis again.
- `GET /operations/{actionId}` reads the original immutable record only. Lost
  local process/session changes an unfinished projection to unknown. Neither
  GET nor duplicate POST resumes audio. Unknown is never a retry instruction.

The `operation.speech` object has ten immutable fields:
owner(impo),text_sha256,run_id,output_id,delivery_id,playback_generation,
session_generation,coordinator_epoch,media_epoch,audio_epoch; and six nullable
boolean progress fields: synthesis_completed,local_stream_sent,device_started,
device_completed,device_cancelled,device_failed.

Let h be SHA256 of the following ordered lines:
`ls26_speech_v1`,user_id,tenant_id,product_id,device_id,robot_device_id,
source_node_id,action_id,text_sha256, joined by LF with no trailing LF.
The immutable IDs are `ls26_voice_run_`+h, `ls26_voice_output_`+h and
`ls26_voice_delivery_`+h. Playback generation is the separately allocated
physical monotonic speaker fence, not a Runtime generation.

Status is accepted/device_started/completed/cancelled/failed/unknown. A matching
actual device receipt must carry original delivery, control_session_id,
media_epoch and playback_generation and arrive on negotiated current transport.
Only actual completed plus successfully written local END yields
execution_completed:true and completion_scope:device_playback_completed.
Synthesis completion, local END, estimated drain, urgent-stop write and MCP ACK
cannot substitute. Local cancellation/disconnect/deadline remains unknown.
Terminal persistence failure cannot expose an uncommitted completed response.
Cancelled/failed receipts are evidence for the original delivery only.
Receipts and delayed local END callbacks after owner revocation cannot promote
an unknown operation to completed, even if END was already written before wake.
The integration deliberately suppresses canonical Agent playback telemetry and
completion estimates for these outputs. Durable tombstones outlive the bounded
in-memory active leases; after restart there is no automatic replay.

## Verification and release boundary

Tests exercise real Go Routes, fake synthesis gRPC and fake Control/Media WS,
not a physical LS26 speaker. The optional Python contract uses the real Impo
provider with synthetic grant/scope and a temporary SQLite ledger. Device
completed is simulated in this fixture; audible_effect remains not_observed.
Both cold zero and ordinary positive capture cases run through that contract.
Canonical ASR and normal SentenceAudioBinding validation still reject zero;
only the dedicated, lease-checked external audio-only declaration permits it.
The existing synthesis protobuf sends Start/Text/Finish without an audio_epoch;
the observed capture fence stays in Gateway. An independent actual synthesis
handler/real Doubao client with loopback upstream verified that contract; this
does not prove the deployed synthesis version or a paid/live synthesis request.

`CGO_ENABLED=0 go test ./internal/httpapi ./internal/voicecoord ./internal/ls26control ./internal/config -run 'TestLS26|TestExternalOutput|Test.*Coordinator|TestSentence|TestPhase6PhysicalPlayback|Test.*Grant' -count=1`

Cross-language: set IMPO_LS26_CONTRACT_PYTHON and IMPO_LS26_CONTRACT_SOURCE, then
run `CGO_ENABLED=0 go test ./internal/httpapi -run '^TestLS26PythonSpeechProviderAgainstGatewayRoutes$' -count=1 -v`.
Without both explicit paths the contract test skips.

No standalone stop command or final-ASR Impo round trip is introduced. The
existing barge-in/reconnect cancellation fence is required for say. Publishing
the image is not hardware acceptance: deployment, protected context, one
user-authorized short sentence, strong original device receipt and the user's
audible observation are still separate evidence.
