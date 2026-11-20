package httpapi

import (
	"context"
	"device-gateway/internal/kws"
	"device-gateway/internal/voicecoord"
	"errors"
	"strings"
	"sync"
	"time"
)

type phase6QuietGate struct {
	connectionCancel     context.CancelCauseFunc
	connectionGeneration uint64
	mu                   sync.Mutex
	active               bool
	epoch                uint64
	cancel               context.CancelFunc
	frames               chan kws.Frame
	ready                bool
	remainder            []byte
	running              bool
	detectorGeneration   uint64
	detectorAudioEpoch   int64
	totalBytes           int64
	frameSeq             uint64
	frameEnds            map[uint64]int64
	pendingHits          []int64
	boundary             int64
	ticket               *phase6KWSTurn
}

func (s *Session) quietKWSConfigured() bool {
	return s.server != nil && s.server.config.Phase6Gateway.Cutover() && s.server.config.Phase6Gateway.KWSURL != ""
}
func (s *Session) quietKWSActive() bool {
	active, _ := s.quietKWSState()
	return active
}
func (s *Session) quietKWSState() (bool, uint64) {
	q := &s.phase6Quiet
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.active, q.epoch
}
func (s *Session) enterPhase6QuietGate(expectedEpoch int64, clientTurnID string) {
	if !s.quietKWSConfigured() {
		return
	}
	s.phase6PCMMu.Lock()
	defer s.phase6PCMMu.Unlock()
	q := &s.phase6Quiet
	q.mu.Lock()
	s.agentStateMu.Lock()
	stale := !s.captureActive || (expectedEpoch > 0 && expectedEpoch != s.audioEpoch) || (clientTurnID != "" && clientTurnID != s.phase6ClientTurnID)
	s.agentStateMu.Unlock()
	if stale {
		q.mu.Unlock()
		return
	}
	s.armPhase6SilentRecall(clientTurnID, time.Now())
	if q.active {
		q.mu.Unlock()
		return
	}
	q.active = true
	q.epoch++
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "quiet_gate_entered"})
	epoch := q.epoch
	q.mu.Unlock()
	s.phase6SemanticEOU.mu.Lock()
	s.phase6SemanticEOU.resetLocked("")
	s.phase6SemanticEOU.mu.Unlock()
	s.sendPhase6QuietGate(true, epoch, "silent")
	s.ensurePhase6ContinuousKWS()
}
func (s *Session) sendPhase6QuietGate(active bool, epoch uint64, reason string) {
	_ = s.writeJSON(map[string]any{"action": "quiet_gate", "control_session_id": s.ID, "epoch": epoch, "active": active, "reason": reason})
	s.server.trace(s.Context, "KWS_WAKE_TRACE state", s.ID, map[string]any{"active": active, "epoch": epoch, "reason": reason})
}
func (s *Session) quietKWSKeywords() []string {
	s.followupGateMu.Lock()
	identity := s.followupLatest
	s.followupGateMu.Unlock()
	return phase6WakeKeywords(identity)
}

func phase6WakeKeywords(identity followupWindowConfig) []string {
	values := append([]string(nil), identity.WakeWords...)
	values = append(values, identity.ResponseDecisionTargetSpeaker)
	values = append(values, identity.ResponseDecisionTargetAliases...)
	return kws.Keywords(values)
}
func (s *Session) runPhase6QuietKWS(ctx context.Context, epoch uint64) {
	q := &s.phase6Quiet
	failures := 0
	for ctx.Err() == nil {
		frames := make(chan kws.Frame, kws.MaxPendingFrames)
		connectionCtx, closeConnection := context.WithCancelCause(ctx)
		q.mu.Lock()
		if !q.running || q.detectorGeneration != epoch {
			q.mu.Unlock()
			closeConnection(nil)
			return
		}
		q.frames = frames
		q.ready = false
		q.remainder = nil
		q.frameSeq = 0
		q.frameEnds = make(map[uint64]int64)
		q.connectionGeneration++
		connection := q.connectionGeneration
		q.connectionCancel = closeConnection
		q.mu.Unlock()
		keywords := s.quietKWSKeywords()
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-connectionCtx.Done():
					return
				case <-ticker.C:
					if strings.Join(keywords, "\x00") != strings.Join(s.quietKWSKeywords(), "\x00") {
						closeConnection(errors.New("KWS keywords changed"))
						return
					}
				}
			}
		}()
		started := time.Now()
		err := kws.RunContinuous(connectionCtx, s.server.config.Phase6Gateway.KWSURL, keywords, frames, func() {
			q.mu.Lock()
			valid := q.running && q.detectorGeneration == epoch && q.connectionGeneration == connection && connectionCtx.Err() == nil
			if valid {
				q.ready = true
			}
			q.mu.Unlock()
			if valid {
				s.server.trace(s.Context, "KWS_WAKE_TRACE ready", s.ID, map[string]any{"epoch": epoch, "connection_generation": connection, "keywords": keywords, "protocol_version": "kws.v1", "connect_ready_ms": time.Since(started).Milliseconds()})
			}
		}, func(e kws.Event) {
			if connectionCtx.Err() == nil {
				s.handlePhase6KWSHit(epoch, connection, e)
			}
		}, func(e kws.Event) {
			if connectionCtx.Err() != nil {
				return
			}
			q.mu.Lock()
			valid := q.running && q.ready && q.detectorGeneration == epoch && q.connectionGeneration == connection
			if !valid {
				q.mu.Unlock()
				return
			}
			if !e.Detected {
				delete(q.frameEnds, e.FrameSeq)
			}
			q.mu.Unlock()
			if e.Detected || e.FrameSeq == 1 || e.FrameSeq%50 == 0 {
				s.server.trace(s.Context, "KWS_WAKE_TRACE result", s.ID, map[string]any{"epoch": epoch, "connection_generation": connection, "frame_seq": e.FrameSeq, "detected": e.Detected, "keyword": e.Keyword, "processing_ms": e.ProcessingMS, "round_trip_ms": e.RoundTripMS, "queue_age_ms": e.QueueAgeMS, "pending_frames": e.PendingFrames})
			}
		})
		closeConnection(nil)
		q.mu.Lock()
		if q.detectorGeneration == epoch && q.connectionGeneration == connection {
			q.ready = false
			q.frames = nil
			q.remainder = nil
			q.frameEnds = nil
			q.connectionCancel = nil
		}
		q.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		failures++
		fields := map[string]any{"error": errorText(err), "epoch": epoch, "connection_generation": connection}
		var failure *kws.StreamError
		if errors.As(err, &failure) {
			// A handshake alone is not recovery: require actual sustained frame acknowledgements.
			if failure.Acked >= 125 && time.Since(started) >= 10*time.Second {
				failures = 1
			}
			fields["phase"] = failure.Phase
			fields["sent_frames"] = failure.Sent
			fields["acked_frames"] = failure.Acked
			fields["queue_frames"] = failure.QueueFrames
			fields["oldest_pending_ms"] = failure.OldestPendingMS
			fields["queue_age_ms"] = failure.QueueAgeMS
			fields["connection_ms"] = failure.ConnectedMS
		}
		delay := phase6KWSRetryDelay(failures)
		fields["retry_ms"] = delay.Milliseconds()
		s.server.warn(s.Context, "KWS_WAKE_TRACE unavailable", s.ID, fields)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func phase6KWSRetryDelay(failures int) time.Duration {
	return min(time.Second<<min(max(failures-1, 0), 3), 5*time.Second)
}

// Fan out quiet PCM to KWS without stopping or replaying the continuous ASR stream.
func (s *Session) routePhase6QuietPCM(pcm []byte) []byte {
	s.ensurePhase6ContinuousKWS()
	q := &s.phase6Quiet
	q.mu.Lock()
	defer q.mu.Unlock()
	q.totalBytes += int64(len(pcm))
	if (!q.running && !q.active) || !q.ready || q.frames == nil {
		q.remainder = nil
		return pcm
	}
	q.remainder = append(q.remainder, pcm...)
	for len(q.remainder) >= kws.FrameBytes {
		frame := append([]byte(nil), q.remainder[:kws.FrameBytes]...)
		q.remainder = q.remainder[kws.FrameBytes:]
		select {
		case q.frames <- kws.Frame{PCM: frame, EnqueuedAt: time.Now()}:
			q.frameSeq++
			if q.frameEnds == nil {
				q.frameEnds = make(map[uint64]int64)
			}
			q.frameEnds[q.frameSeq] = q.totalBytes - int64(len(q.remainder))
		default:
			q.ready = false
			if q.connectionCancel != nil {
				q.connectionCancel(errors.New("KWS send queue full (960ms); dropping connection audio"))
			}
			q.frames = nil
			q.frameEnds = nil
			q.remainder = nil
			return pcm
		}
	}
	return pcm
}

// Local transcript keywords are an independent wake path when remote KWS is
// unavailable or misses a word. Keep the original text for normal submission.
func (s *Session) admitQuietTranscript(eventType, text string) bool {
	if !s.quietKWSActive() {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "final", "transcript_final", "utterance_committed", "utterance_correction":
		if word := phase6LocalWakeKeyword(text, s.quietKWSKeywords()); word != "" {
			s.wakePhase6QuietGate(0, "asr_keyword:"+word, false)
			return !s.quietKWSActive()
		}
	}
	return false
}
func (s *Session) wakePhase6QuietGate(epoch uint64, reason string, kwsWake bool) bool {
	q := &s.phase6Quiet
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.active || (epoch != 0 && q.epoch != epoch) {
		return false
	}
	q.active = false
	q.epoch++
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "quiet_gate_woken"})
	s.agentStateMu.Lock()
	s.phase6TouchPending = true
	s.phase6WakeReason = "TOUCH_ATTENTION"
	if strings.HasPrefix(reason, "asr_keyword:") {
		s.phase6WakeReason = "ASR_KEYWORD_WAKE"
	}
	if kwsWake {
		s.phase6WakeReason = "KWS_WAKE"
	}
	s.phase6TouchContext = s.voiceConversationContextID
	s.agentStateMu.Unlock()
	// Keep the existing ASR stream and original utterance. The first final uses the
	// same one-use force-speak path as physical attention, including name-only.
	s.sendPhase6QuietGate(false, q.epoch, reason)
	return true
}
func (s *Session) resetPhase6QuietGate() {
	q := &s.phase6Quiet
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.cancel != nil {
		q.cancel()
	}
	if q.active {
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "quiet_gate_reset"})
	}
	q.epoch++
	q.active = false
	q.ready = false
	q.remainder = nil
	q.running = false
	q.detectorGeneration++
	q.totalBytes = 0
	q.boundary = 0
	q.ticket = nil
	q.pendingHits = nil
	q.frameEnds = nil
	q.frames = nil
}

// Normal dialogue and quiet use the same configured keyword policy. Only the
// current utterance is examined, never conversation history. Local matching
// does not depend on ASR punctuation or a whitelist of leading fillers.
func phase6LocalWakeKeyword(text string, names []string) string {
	lowered := strings.ToLower(text)
	for _, word := range kws.Keywords(names) {
		if strings.Contains(lowered, strings.ToLower(word)) {
			return word
		}
	}
	return ""
}
