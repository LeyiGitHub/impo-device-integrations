package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"device-gateway/internal/ls26control"
	"device-gateway/internal/phase6"
	"device-gateway/internal/voicecoord"
	"device-gateway/internal/ws"
)

const ls26VoicePrefix = "ls26_voice_"
const ls26CaptureFenceSemantics = "observed_capture_fence_v1"

func isExternalSpeechRun(run string) bool { return strings.HasPrefix(run, ls26VoicePrefix+"run_") }
func isExternalSpeechDelivery(id string) bool {
	return strings.HasPrefix(id, ls26VoicePrefix+"delivery_")
}

type ls26VoiceCapabilities struct {
	PCM             bool `json:"pcm_stream_playback"`
	Media           bool `json:"media_websocket"`
	Feedback        bool `json:"playback_feedback"`
	FeedbackControl bool `json:"playback_feedback_control"`
	UrgentStop      bool `json:"urgent_playback_stop"`
}
type ls26VoiceContext struct {
	ls26control.Scope
	SourceNodeID         string `json:"source_node_id"`
	Online               bool   `json:"online"`
	SessionID            string `json:"session_id"`
	ConnectionEpoch      uint64 `json:"connection_epoch"`
	CatalogVersion       string `json:"catalog_version"`
	LastSeenAt           string `json:"last_seen_at"`
	ObservedAt           string `json:"observed_at"`
	VoiceContextVersion  string `json:"voice_context_version"`
	AudioEpoch           uint64 `json:"audio_epoch"`
	AudioEpochSemantics  string `json:"audio_epoch_semantics"`
	ColdIdleSupported    bool   `json:"cold_idle_supported"`
	inputFence           uint64
	MediaEpoch           uint64                `json:"media_epoch"`
	SessionGeneration    uint64                `json:"session_generation"`
	CoordinatorEpoch     uint64                `json:"coordinator_epoch"`
	VoiceEnabled         bool                  `json:"voice_enabled"`
	SaySupported         bool                  `json:"say_supported"`
	SayUnavailableReason string                `json:"say_unavailable_reason,omitempty"`
	Readiness            ls26VoiceReadiness    `json:"readiness"`
	Busy                 bool                  `json:"busy"`
	Capabilities         ls26VoiceCapabilities `json:"capabilities"`
	MaxTextRunes         int                   `json:"max_text_runes"`
	MaxTextBytes         int                   `json:"max_text_bytes"`
	MaxDeadlineSeconds   int                   `json:"max_deadline_seconds"`
}

// Protected, body-free diagnostics explain readiness without exposing speech,
// account credentials, or creating a second debug surface.
type ls26VoiceReadiness struct {
	CanonicalAudioEpoch  int64  `json:"canonical_audio_epoch"`
	RetiredAudioEpoch    int64  `json:"retired_audio_epoch"`
	CaptureActive        bool   `json:"capture_active"`
	AudioAwaiting        bool   `json:"audio_awaiting"`
	AudioStarted         bool   `json:"audio_started"`
	ExternalInputFence   uint64 `json:"external_input_fence"`
	SessionState         string `json:"session_state"`
	ControlState         string `json:"control_state"`
	ControlEpoch         uint64 `json:"control_epoch"`
	MediaState           string `json:"media_state"`
	MediaEpoch           uint64 `json:"media_epoch"`
	StandaloneAdmissible bool   `json:"standalone_admissible"`
	ExternalStandalone   bool   `json:"external_standalone"`
	DebugVoiceBlocked    bool   `json:"debug_voice_blocked"`
	QuietVoiceBlocked    bool   `json:"quiet_voice_blocked"`
}
type ls26SpeechLease struct {
	mu             sync.Mutex
	op             ls26control.Operation
	grant          ls26control.Grant
	authorization  string // memory only, never persisted/logged
	session        *Session
	control, media *ws.Conn
	declaration    *sentencePlaybackDeclaration // guarded by session.agentStateMu
	ctx            context.Context
	cancel         context.CancelFunc
	inputFence     uint64
	stopOnce       sync.Once
}

func (s *Server) ls26VoiceCurrent(ctx context.Context, g ls26control.Grant) (ls26VoiceContext, *Session, *ls26Error) {
	c, session, e := s.ls26Current(ctx, g, true)
	out := ls26VoiceContext{Scope: g.Scope, SourceNodeID: g.SourceNodeID, Online: c.Online, SessionID: c.SessionID, ConnectionEpoch: c.ConnectionEpoch, CatalogVersion: c.CatalogVersion,
		LastSeenAt: c.LastSeenAt, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), VoiceEnabled: s.config.LS26SpeechEnabled, MaxTextRunes: 80, MaxTextBytes: 320, MaxDeadlineSeconds: 20,
		AudioEpochSemantics: ls26CaptureFenceSemantics, ColdIdleSupported: true}
	if e != nil || session == nil || !c.Online {
		return out, session, e
	}
	quietBlocked, quietEpoch := session.quietKWSState()
	conn := session.controlConnection()
	session.mediaMu.RLock()
	media, mediaEpoch := session.mediaConn, session.mediaEpoch
	session.mediaMu.RUnlock()
	out.Capabilities = ls26VoiceCapabilities{session.param.PCMStreamPlayback, session.param.MediaWebSocket, session.param.PlaybackFeedback, session.param.PlaybackFeedbackControl, session.param.UrgentPlaybackStop}
	session.agentStateMu.Lock()
	snapshot := session.coordinatorSnapshot()
	out.AudioEpoch = uint64(max(int64(0), session.audioEpoch))
	out.MediaEpoch = mediaEpoch
	out.SessionGeneration = snapshot.SessionGeneration
	out.CoordinatorEpoch = snapshot.CoordinatorEpoch
	out.inputFence = snapshot.ExternalInputFence
	out.Busy = snapshot.ExternalOwnerID != "" || (snapshot.TurnState != voicecoord.WorkNone && snapshot.TurnState != voicecoord.WorkTerminal) ||
		(snapshot.ResponseState != voicecoord.ResponseNone && snapshot.ResponseState != voicecoord.ResponseDone && snapshot.ResponseState != voicecoord.ResponseCancelled && snapshot.ResponseState != voicecoord.ResponseFailed) || snapshot.OutputState == voicecoord.OutputOpen
	out.Busy = out.Busy || len(session.pendingTTS) > 0 || session.activePCMStream != nil || session.ownerEnrollmentMode.Load()
	endedCaptureBusy := snapshot.SessionState == voicecoord.SessionEnded && (session.captureActive || session.audioAwaiting || session.audioStarted)
	out.Busy = out.Busy || endedCaptureBusy
	debugBlocked := session.debugVoiceBlocked()
	audioCurrent := session.audioEpoch >= 0
	out.Readiness = ls26VoiceReadiness{CanonicalAudioEpoch: snapshot.AudioEpoch, RetiredAudioEpoch: session.retiredAudioEpoch,
		CaptureActive: session.captureActive, AudioAwaiting: session.audioAwaiting, AudioStarted: session.audioStarted, ExternalInputFence: snapshot.ExternalInputFence,
		SessionState: snapshot.SessionState.String(), ControlState: snapshot.Control.State.String(), ControlEpoch: snapshot.Control.Epoch,
		MediaState: snapshot.Media.State.String(), MediaEpoch: snapshot.Media.Epoch,
		ExternalStandalone: snapshot.ExternalStandalone, DebugVoiceBlocked: debugBlocked, QuietVoiceBlocked: quietBlocked}
	session.agentStateMu.Unlock()
	session.repairPromptMu.Lock()
	out.Busy = out.Busy || session.repairPromptActive != nil
	session.repairPromptMu.Unlock()
	session.phase6Response.mu.Lock()
	out.Busy = out.Busy || time.Now().Before(session.phase6Response.wake.expiresAt)
	session.phase6Response.mu.Unlock()
	standaloneAdmissible := snapshot.SessionState == voicecoord.SessionEnded && !out.Busy && !debugBlocked && !quietBlocked
	out.Readiness.StandaloneAdmissible = standaloneAdmissible
	checks := []struct {
		ok     bool
		reason string
	}{
		{s.config.LS26SpeechEnabled, "speech_disabled"}, {g.AllowSpeechSay, "speech_forbidden"}, {audioCurrent, "invalid_observed_capture_fence"},
		{out.Capabilities.PCM && out.Capabilities.Media && out.Capabilities.Feedback && out.Capabilities.UrgentStop, "missing_playback_capability"},
		{!debugBlocked, "debug_voice_blocked"},
		{!quietBlocked, "quiet_voice_blocked"},
		{session.coordinator != nil && (snapshot.SessionState == voicecoord.SessionActive || snapshot.SessionState == voicecoord.SessionEnded), "session_not_active"},
		{snapshot.Control.State == voicecoord.LinkUp && snapshot.Control.Epoch == out.ConnectionEpoch, "control_not_current"},
		{snapshot.Media.State == voicecoord.LinkUp && out.MediaEpoch > 0 && snapshot.Media.Epoch == out.MediaEpoch && media != nil, "media_not_current"},
		{out.SessionGeneration > 0 && out.CoordinatorEpoch > 0, "invalid_session_generation"},
		{strings.TrimSpace(s.config.Phase6Gateway.SpeechSynthesisAddress) != "", "synthesis_not_configured"},
	}
	out.SaySupported = true
	for _, check := range checks {
		if !check.ok {
			out.SaySupported, out.SayUnavailableReason = false, check.reason
			break
		}
	}
	raw, _ := json.Marshal([]any{out.Scope, out.SourceNodeID, out.SessionID, out.ConnectionEpoch, out.AudioEpoch, out.MediaEpoch, out.SessionGeneration, out.CoordinatorEpoch, out.Capabilities, ls26CaptureFenceSemantics, out.inputFence, snapshot.SessionState, standaloneAdmissible, debugBlocked, quietBlocked, quietEpoch})
	out.VoiceContextVersion = phase6BytesHash(raw)
	if !session.isCurrentControl(conn, c.ConnectionEpoch) || session.currentMediaEpoch() != mediaEpoch {
		return out, nil, ls26Failure("epoch_changed", 409)
	}
	return out, session, nil
}
func (s *Server) handleLS26VoiceContext(w http.ResponseWriter, r *http.Request) {
	g, ok := s.ls26Authorize(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	out, _, e := s.ls26VoiceCurrent(ctx, g)
	if e != nil {
		ls26WriteError(w, e)
		return
	}
	writeJSON(w, 200, out)
}
func ls26VoiceText(text string, device string) bool {
	if !utf8.ValidString(text) || len(text) == 0 || len(text) > 320 || utf8.RuneCountInString(text) > 80 || strings.TrimSpace(text) != text {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune("<>[]{}*_`~|\\/#&", r) {
			return false
		}
	}
	return phase6.NormalizePresentationText(text) == text && spokenTextWithoutURLs(text, device) == text
}
func ls26SpeechIDs(g ls26control.Grant, r ls26control.Request) (string, string, string) {
	h := phase6BytesHash([]byte(strings.Join([]string{"ls26_speech_v1", g.UserID, g.TenantID, g.ProductID, g.DeviceID, g.RobotDeviceID, g.SourceNodeID, r.ActionID, r.TextSHA256}, "\n")))
	return ls26VoicePrefix + "run_" + h, ls26VoicePrefix + "output_" + h, ls26VoicePrefix + "delivery_" + h
}

func ls26VoiceBusy(session *Session, action string) *ls26Error {
	if session.coordinatorSnapshot().ExternalOwnerID == action {
		// Another request may hold this ActionID while its reservation commits.
		// This HTTP call sent nothing; do not claim the original action never ran.
		return ls26Failure("action_conflict", 409)
	}
	return ls26Failure("speech_busy", 409)
}
func ls26VoiceValidate(r ls26control.Request, g ls26control.Grant) (time.Time, *ls26Error) {
	for _, id := range []string{r.RequestID, r.InvokeID, r.SourceNodeID, r.ActionID, r.SessionID} {
		if !ls26control.ValidID(id) {
			return time.Time{}, ls26Failure("invalid_request", 400)
		}
	}
	if r.SourceNodeID != g.SourceNodeID {
		return time.Time{}, ls26Failure("grant_target_mismatch", 403)
	}
	text, ok := r.Arguments["text"].(string)
	if r.ToolName != "speaker.say" || len(r.Arguments) != 1 || !ok || !ls26VoiceText(text, g.DeviceID) || r.TextSHA256 != phase6BytesHash([]byte(text)) {
		return time.Time{}, ls26Failure("invalid_speech_text", 400)
	}
	if r.ConnectionEpoch == 0 || r.MediaEpoch == 0 || r.SessionGeneration == 0 || r.CoordinatorEpoch == 0 || len(r.VoiceContextVersion) != 64 || len(r.CatalogVersion) > 256 {
		return time.Time{}, ls26Failure("invalid_request", 400)
	}
	deadline, err := time.Parse(time.RFC3339Nano, r.DeadlineAt)
	if err != nil {
		return time.Time{}, ls26Failure("invalid_request", 400)
	}
	return deadline, nil
}
func (s *Server) handleLS26VoiceCreate(w http.ResponseWriter, r *http.Request) {
	g, ok := s.ls26Authorize(w, r)
	if !ok {
		return
	}
	if !s.config.LS26SpeechEnabled || !g.AllowSpeechSay {
		ls26WriteError(w, ls26Failure("speech_forbidden", 403))
		return
	}
	if len(r.Header.Values("Authorization")) != 1 || r.URL.RawQuery != "" {
		ls26WriteError(w, ls26Failure("invalid_request", 400))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8193))
	var req ls26control.Request
	if err != nil || len(raw) > 8192 || ls26control.DecodeStrict(raw, &req) != nil {
		ls26WriteError(w, ls26Failure("invalid_request", 400))
		return
	}
	var presence map[string]json.RawMessage
	if json.Unmarshal(raw, &presence) != nil || presence["audio_epoch"] == nil || string(presence["audio_epoch"]) == "null" {
		ls26WriteError(w, ls26Failure("invalid_request", 400))
		return
	}
	deadline, e := ls26VoiceValidate(req, g)
	if e != nil {
		ls26WriteError(w, e)
		return
	}
	fingerprint := ls26control.Digest(g.GrantID, g.Scope, req)
	lookup, cancelLookup := context.WithTimeout(r.Context(), 5*time.Second)
	previous, err := s.ls26Operations.Get(lookup, req.ActionID)
	cancelLookup()
	if err == nil {
		if !ls26Owned(previous, g) || previous.Fingerprint != fingerprint || previous.Speech == nil {
			ls26WriteError(w, ls26Failure("action_conflict", 409))
			return
		}
		writeJSON(w, 200, map[string]any{"operation": s.ls26VoiceProjection(previous)})
		return
	}
	if !errors.Is(err, ls26control.ErrNotFound) {
		ls26WriteError(w, ls26Failure("operation_store_unavailable", 503))
		return
	}
	// Voice-uplink trial has one source-speaker output path. Without verified
	// per-conversation tool filtering, reject new standalone say even after a
	// reply finished; a late Impo tool could otherwise speak a second time.
	// Existing ActionIDs above remain readable and are never replayed.
	if s.config.LS26UplinkEnabled && g.RobotDeviceID == s.config.LS26UplinkRobotID {
		ls26WriteError(w, ls26Failure("voice_busy", 409))
		return
	}
	if !time.Now().Before(deadline) {
		ls26WriteError(w, ls26Failure("deadline_expired", 408))
		return
	}
	if time.Until(deadline) > 20*time.Second {
		ls26WriteError(w, ls26Failure("deadline_too_far", 400))
		return
	}
	expires, _ := time.Parse(time.RFC3339Nano, g.ExpiresAt)
	if deadline.After(expires) {
		ls26WriteError(w, ls26Failure("deadline_exceeds_grant", 403))
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	current, session, e := s.ls26VoiceCurrent(ctx, g)
	if e != nil {
		ls26WriteError(w, e)
		return
	}
	if !current.Online || !current.SaySupported || session == nil {
		ls26WriteError(w, ls26Failure("speech_unavailable", 503))
		return
	}
	if current.SessionID != req.SessionID || current.ConnectionEpoch != req.ConnectionEpoch || current.CatalogVersion != req.CatalogVersion || current.VoiceContextVersion != req.VoiceContextVersion || current.AudioEpoch != req.AudioEpoch || current.MediaEpoch != req.MediaEpoch || current.SessionGeneration != req.SessionGeneration || current.CoordinatorEpoch != req.CoordinatorEpoch {
		ls26WriteError(w, ls26Failure("voice_context_changed", 409))
		return
	}
	if current.Busy || session.externalSpeechCount.Load() >= 128 {
		ls26WriteError(w, ls26VoiceBusy(session, req.ActionID))
		return
	}
	run, output, delivery := ls26SpeechIDs(g, req)
	if session.quietKWSActive() {
		ls26WriteError(w, ls26Failure("speech_unavailable", 503))
		return
	}
	session.repairPromptMu.Lock()
	session.agentStateMu.Lock()
	state := session.coordinatorSnapshot()
	if len(session.pendingTTS) > 0 || session.activePCMStream != nil || session.ownerEnrollmentMode.Load() || session.repairPromptActive != nil || session.debugVoiceBlocked() || session.audioEpoch < 0 || uint64(session.audioEpoch) != req.AudioEpoch ||
		(state.SessionState == voicecoord.SessionEnded && (session.captureActive || session.audioAwaiting || session.audioStarted)) {
		session.agentStateMu.Unlock()
		session.repairPromptMu.Unlock()
		ls26WriteError(w, ls26VoiceBusy(session, req.ActionID))
		return
	}
	// Propose without advancing the device fence: a concurrent Agent turn can
	// reject acquisition, and a rejected external request must not cancel it.
	generation := max(session.phase6DeviceFence, session.playbackGeneration, session.playbackGenerationSeen, session.coordinatorSnapshot().OutputGeneration) + 1
	acquired := session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalOutputAcquire, OwnerID: req.ActionID, ResponseID: run, OutputID: output, OutputGeneration: generation, AudioEpoch: int64(req.AudioEpoch), LinkEpoch: req.MediaEpoch, ExternalInputFence: current.inputFence,
		AuthorizedStandalone: current.Readiness.StandaloneAdmissible, ExpectedSessionGeneration: req.SessionGeneration, ExpectedCoordinatorEpoch: req.CoordinatorEpoch, ExpectedControlEpoch: req.ConnectionEpoch})
	if !acquired.Accepted {
		session.agentStateMu.Unlock()
		session.repairPromptMu.Unlock()
		ls26WriteError(w, ls26VoiceBusy(session, req.ActionID))
		return
	}
	session.phase6DeviceFence, session.playbackGeneration = generation, generation
	session.signalPlaybackGenerationChangedLocked()
	if session.phase6PlaybackGenerations == nil {
		session.phase6PlaybackGenerations = map[string]uint64{}
	}
	session.phase6PlaybackGenerations[run] = generation
	session.agentStateMu.Unlock()
	session.repairPromptMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	no := false
	op := ls26control.Operation{Request: req, Scope: g.Scope, GrantID: g.GrantID, Fingerprint: fingerprint, RequestedAt: now, UpdatedAt: now, Status: "accepted", Reason: "speech_intent_persisted", DispatchIntentRecorded: true, NotDispatched: &no,
		Speech: &ls26control.Speech{Owner: "impo", TextSHA256: req.TextSHA256, RunID: run, OutputID: output, DeliveryID: delivery, PlaybackGeneration: generation, SessionGeneration: req.SessionGeneration, CoordinatorEpoch: req.CoordinatorEpoch, MediaEpoch: req.MediaEpoch, AudioEpoch: req.AudioEpoch}}
	stored, fresh, err := s.ls26Operations.Reserve(ctx, op)
	if err != nil || !fresh {
		session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalOutputRelease, OwnerID: req.ActionID})
		if err != nil {
			ls26WriteError(w, ls26Failure("operation_store_unavailable", 503))
			return
		}
		if !ls26Owned(stored, g) || stored.Fingerprint != fingerprint || stored.Speech == nil {
			ls26WriteError(w, ls26Failure("action_conflict", 409))
			return
		}
		writeJSON(w, 200, map[string]any{"operation": s.ls26VoiceProjection(stored)})
		return
	}
	parent := session.Context
	if parent == nil {
		parent = context.Background()
	}
	leaseCtx, leaseCancel := context.WithDeadline(parent, deadline)
	session.mediaMu.RLock()
	media := session.mediaConn
	session.mediaMu.RUnlock()
	lease := &ls26SpeechLease{op: op, grant: g, authorization: r.Header.Get("Authorization"), session: session, control: session.controlConnection(), media: media, ctx: leaseCtx, cancel: leaseCancel, inputFence: current.inputFence}
	session.externalSpeech.Store(run, lease)
	session.externalSpeech.Store(delivery, lease)
	session.externalSpeechCount.Add(1)
	go lease.run()
	writeJSON(w, 202, map[string]any{"operation": lease.snapshot()})
}
func (s *Server) ls26VoiceProjection(op ls26control.Operation) ls26control.Operation {
	if op.Status == "accepted" || op.Status == "device_started" {
		session := s.sessionByID(op.SessionID)
		alive := false
		if session != nil && op.Speech != nil {
			alive = session.externalSpeechCurrent(op.Speech.RunID)
		}
		if !alive {
			op.Status = "unknown"
			op.Reason = "speech_process_or_session_lost"
		}
	}
	return op
}
func (s *Server) handleLS26VoiceGet(w http.ResponseWriter, r *http.Request) {
	g, ok := s.ls26Authorize(w, r)
	if !ok {
		return
	}
	id := r.PathValue("actionId")
	if !ls26control.ValidID(id) {
		ls26WriteError(w, ls26Failure("invalid_request", 400))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	op, err := s.ls26Operations.Get(ctx, id)
	if errors.Is(err, ls26control.ErrNotFound) || (err == nil && (!ls26Owned(op, g) || op.Speech == nil || op.ToolName != "speaker.say")) {
		ls26WriteError(w, ls26Failure("operation_not_found", 404))
		return
	}
	if err != nil {
		ls26WriteError(w, ls26Failure("operation_store_unavailable", 503))
		return
	}
	writeJSON(w, 200, map[string]any{"operation": s.ls26VoiceProjection(op)})
}
