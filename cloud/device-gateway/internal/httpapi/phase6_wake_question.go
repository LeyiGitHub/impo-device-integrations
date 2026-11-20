package httpapi

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/phase6"
)

// Protected by phase6AdmissionMu. A grant owns a logical question, including
// its pre-output ASR revisions; it never authorizes the next audible turn.
type phase6WakeQuestion struct {
	connectionEpoch uint64
	audioEpoch      int64
	streamID        string
	utterances      map[string]bool
	claimedAt       time.Time
	pendingStart    bool
	asrWakes        map[string]bool
}

func (s *Session) phase6WakeRequired() bool {
	return s != nil && s.server != nil && s.protocol == sessionProtocolAIUI &&
		s.server.config.Phase6Gateway.Cutover() &&
		slices.Contains(s.server.config.Phase6Gateway.WakeRequiredDeviceIDs, s.DeviceID)
}

func (s *Session) phase6ContinuousDialogueEnabled() bool {
	return s.phase6WakeRequired() && slices.Contains(s.server.config.Phase6Gateway.ContinuousDialogueDeviceIDs, s.DeviceID)
}

// This control-only notification is emitted exclusively by hardware keyword
// and button handlers. Neither aiui.start nor a reconnect synthesizes it.
func (s *Session) handlePhase6WakeAttention(data []byte) bool {
	var f struct {
		Action           string `json:"action"`
		ID               string `json:"id"`
		ControlSessionID string `json:"control_session_id"`
		ConnectionEpoch  uint64 `json:"connection_epoch"`
		Sequence         uint64 `json:"sequence"`
		Source           string `json:"source"`
		WakeWord         string `json:"wake_word"`
		OccurredUnixMS   int64  `json:"occurred_unix_ms"`
	}
	if json.Unmarshal(data, &f) != nil || f.Action != "wake_attention" {
		return false
	}
	accepted := false
	reason := "wake_not_enabled"
	now := time.Now()
	if len(data) > 2048 {
		reason = "wake_frame_too_large"
	} else if f.Source != "button" && (f.Source != "keyword" || strings.TrimSpace(f.WakeWord) == "") {
		reason = "invalid_wake_source"
	}
	if len(data) <= 2048 && s.phase6WakeRequired() && (f.Source == "button" ||
		(f.Source == "keyword" && strings.TrimSpace(f.WakeWord) != "")) {
		frame := deviceObservationFrame{Action: "device_event", ID: f.ID,
			ControlSessionID: f.ControlSessionID, ConnectionEpoch: f.ConnectionEpoch,
			Sequence: f.Sequence, EventType: "device.wake", EventVersion: 1,
			ResourceKey: "microphone", Resources: []deviceObservedResource{{Key: "microphone", State: "ready"}},
			Attributes:     map[string]string{"source": f.Source, "wake_word": f.WakeWord},
			OccurredUnixMS: f.OccurredUnixMS, ExpiresUnixMS: f.OccurredUnixMS + 30000}
		s.phase6AdmissionMu.Lock()
		reason = s.recordPhase6WakeAdmission(frame, now)
		s.phase6Response.mu.Lock()
		accepted = reason == "" && s.phase6Response.wake.eventID == f.ID && s.phase6Response.wake.epoch == f.ConnectionEpoch && now.Before(s.phase6Response.wake.expiresAt)
		s.phase6Response.mu.Unlock()
		s.phase6AdmissionMu.Unlock()
	}
	if accepted {
		reason = "wake_accepted"
	}
	ctx, cancel := context.WithTimeout(s.Context, 200*time.Millisecond)
	defer cancel()
	_ = s.writeJSONAtControlEpoch(ctx, map[string]any{"action": "wake_attention_ack", "id": f.ID, "accepted": accepted, "reason_code": reason}, f.ConnectionEpoch)
	s.server.trace(s.Context, "device_gateway.phase6.wake_attention", s.ID, map[string]any{"device_id": s.DeviceID, "source": f.Source, "accepted": accepted,
		"clock_skew_ms": f.OccurredUnixMS - now.UnixMilli(), "reason_code": reason, "max_future_skew_ms": phase6WakeFutureSkew.Milliseconds()})
	return true
}

// Called after stream ownership validation, before any budget, recall, model
// cancellation or playback STOP. Partials need the same fence as finals.
func (s *Session) admitPhase6WakeQuestionLocked(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) bool {
	if !s.phase6WakeRequired() {
		return true
	}
	if stream == nil || event == nil {
		return false
	}
	id := strings.TrimSpace(event.GetUtteranceId())
	if id == "" && event.GetSentenceId() > 0 {
		id = strconv.FormatInt(event.GetSentenceId(), 10)
	}
	if id == "" || strings.TrimSpace(event.GetText()) == "" {
		return false
	}
	// A wake acknowledgement or brief mouth noise must not spend the one
	// question grant before the actual question arrives. A later partial
	// containing words (including a filler prefix) may still claim it.
	text := strings.TrimFunc(event.GetText(), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
	if text != "" && len([]rune(text)) <= 4 && strings.Trim(text, "嗯啊呃额") == "" {
		return false
	}
	s.agentStateMu.Lock()
	currentAudio := s.audioEpoch == stream.audioEpoch
	s.agentStateMu.Unlock()
	if !currentAudio {
		return false
	}
	now, epoch := time.Now(), s.currentControlEpoch()
	s.followupGateMu.Lock()
	names := append([]string(nil), s.followupLatest.WakeWords...)
	s.followupGateMu.Unlock()
	if word := s.phase6DeviceWakeWord(); word != "" {
		names = append(names, word)
	}
	// Stop commands are consumed by the final control path. A partial stop
	// must not refresh a held question or reach Runtime as a new request.
	if explicitFollowupEnd(event.GetText(), names) || explicitFollowupStop(event.GetText(), names, true) {
		return false
	}
	q := &s.phase6WakeQuestion
	if q.connectionEpoch != epoch {
		*q = phase6WakeQuestion{connectionEpoch: epoch}
	}
	same := q.audioEpoch == stream.audioEpoch && q.streamID == stream.streamID
	known := same && q.utterances[id]
	observed := now
	if event.GetObservedUnixMs() > 0 {
		observed = time.UnixMilli(event.GetObservedUnixMs())
	}
	input := &phase6FinalASRInput{ReceivedAt: observed, SpeechIdentityFinal: event}
	turn := phase6.RuntimeTurn{Text: event.GetText(), ConnectionEpoch: epoch, AudioEpoch: uint64(stream.audioEpoch)}
	s.phase6Response.mu.Lock()
	reason := s.phase6Response.wake.admit(now, epoch, turn, input, names)
	s.phase6Response.mu.Unlock()
	if reason == "DEVICE_WAKE_VOCATIVE" {
		return false
	}
	if reason == "DEVICE_WAKE_COMMAND" {
		*q = phase6WakeQuestion{connectionEpoch: epoch, audioEpoch: stream.audioEpoch, streamID: stream.streamID,
			utterances: map[string]bool{id: true}, claimedAt: now, pendingStart: true, asrWakes: q.asrWakes}
		s.authorizePhase6DialogueLocked(epoch)
		s.server.trace(s.Context, "device_gateway.phase6.wake_question.admitted", s.ID, map[string]any{"device_id": s.DeviceID, "utterance_id": id, "source": "device_wake"})
		return true
	}
	// Preserve the bounded local vocative fallback when hardware sends its
	// keyword in the ASR stream. Mentions in the middle never authorize speech.
	invocation := parseFollowupWakeInvocation(event.GetText(), names)
	wakeKey := stream.streamID + ":" + strconv.FormatInt(stream.audioEpoch, 10) + ":" + id
	if !known && now.Sub(observed) <= 30*time.Second && !observed.After(now.Add(time.Second)) && !q.asrWakes[wakeKey] && len(q.asrWakes) < 128 && invocation.Matched && invocation.MatchForm != "direct_suffix" &&
		event.GetType() != "utterance_correction" && phase6ResponseSpeaker(input) != "非主人" {
		if q.asrWakes == nil {
			q.asrWakes = make(map[string]bool)
		}
		q.asrWakes[wakeKey] = true
		s.phase6Response.mu.Lock()
		w := &s.phase6Response.wake
		w.epoch, w.audioEpoch, w.receivedAt, w.expiresAt = epoch, stream.audioEpoch, now, now.Add(30*time.Second)
		w.eventID = "asr:" + stream.streamID + ":" + id
		w.wakeWord = invocation.WakeWord
		if strings.TrimSpace(invocation.ModelText) != "" {
			w.expiresAt = time.Time{}
		}
		s.phase6Response.mu.Unlock()
		if strings.TrimSpace(invocation.ModelText) == "" {
			return false
		}
		*q = phase6WakeQuestion{connectionEpoch: epoch, audioEpoch: stream.audioEpoch, streamID: stream.streamID, utterances: map[string]bool{id: true}, claimedAt: now, pendingStart: true, asrWakes: q.asrWakes}
		s.authorizePhase6DialogueLocked(epoch)
		return true
	}
	// The 30-second limit expires unused attention, not a question whose
	// first partial already consumed it. Stream ownership fences that question.
	if known && q.pendingStart {
		return true
	}
	if !known && s.admitPhase6DialogueLocked(stream, event, epoch) {
		*q = phase6WakeQuestion{connectionEpoch: epoch, audioEpoch: stream.audioEpoch, streamID: stream.streamID,
			utterances: map[string]bool{id: true}, claimedAt: now, pendingStart: true, asrWakes: q.asrWakes}
		s.server.trace(s.Context, "device_gateway.phase6.wake_question.admitted", s.ID, map[string]any{"device_id": s.DeviceID, "utterance_id": id, "source": "continuous_dialogue"})
		return true
	}
	if !same || q.utterances == nil {
		return false
	}
	s.agentStateMu.Lock()
	r := s.phase6Recall
	output := r != nil && r.audioEpoch == stream.audioEpoch && r.outputCommitted
	recall := r != nil && r.audioEpoch == stream.audioEpoch && !r.outputCommitted && (!r.silentSettled && r.silentAt.IsZero()) && (s.phase6TurnInFlight || r.claimed)
	completed := s.phase6TurnCompleted
	s.agentStateMu.Unlock()
	if output {
		return false
	}
	s.phase6SemanticEOU.mu.Lock()
	pending := s.phase6SemanticEOU.clientTurnID != "" && !s.phase6SemanticEOU.admitted && s.phase6SemanticEOU.latest.AudioEpoch == stream.audioEpoch
	s.phase6SemanticEOU.mu.Unlock()
	if known && (pending || recall || (!completed && now.Sub(q.claimedAt) < 30*time.Second)) {
		return true
	}
	// Only an EOU-held question may add another sentence identity. Once the
	// question was submitted, unrelated nearby speech must not revise its body
	// while Runtime is preparing the first audio. Same-ID revisions stay above.
	if pending && len(q.utterances) < 16 && event.GetType() != "utterance_correction" {
		q.utterances[id] = true
		return true
	}
	return false
}

// The explicit wake belongs to the logical conversation, while each question
// still owns its ASR revisions. Reconnection and logical session replacement
// must never inherit that attention. All fields are under phase6AdmissionMu.
func (s *Session) authorizePhase6DialogueLocked(epoch uint64) {
	s.phase6DialogueEpoch = epoch
	s.phase6DialogueGeneration = s.coordinatorSnapshot().SessionGeneration
}

func (s *Session) admitPhase6DialogueLocked(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent, epoch uint64) bool {
	if !s.phase6ContinuousDialogueEnabled() ||
		s.phase6DialogueEpoch == 0 || s.phase6DialogueEpoch != epoch ||
		s.phase6DialogueGeneration != s.coordinatorSnapshot().SessionGeneration ||
		!s.currentInteractionContinuous() || s.currentGroupModeActive() || event.GetType() == "utterance_correction" {
		return false
	}
	s.followupGateMu.Lock()
	ended := s.followupConversationEnded
	s.followupGateMu.Unlock()
	s.agentStateMu.Lock()
	active := s.captureActive && s.audioEpoch == stream.audioEpoch && s.audioEpoch > s.retiredAudioEpoch
	playing := s.playbackActiveLocked(time.Now())
	suppressed := s.phase6ClientTurnID != "" && s.phase6SuppressedClientTurnID == s.phase6ClientTurnID
	inFlight := s.phase6TurnInFlight && !suppressed
	s.agentStateMu.Unlock()
	if ended || !active {
		return false
	}
	// A completed response may accept the next question directly. During
	// output, only the configured detector's confirmed-human window admits a final;
	// echo/partials cannot cancel the response or claim the next question.
	if playing || inFlight {
		if event.GetType() != "utterance_committed" {
			return false
		}
		result := phase6LegacyASRResult(event)
		if s.easyTurnV2PlaybackInterruptEnabled() {
			return s.hasEasyTurnV2BargeInFinal(result)
		}
		// An absent Easy-Turn endpoint selects the existing stable-VAD policy.
		// Keep its utterance/epoch binding and playback-echo rejection.
		_, allowed, _ := s.playbackVADBargeInFinalDecision(result, event.GetText())
		return allowed
	}
	return true
}
