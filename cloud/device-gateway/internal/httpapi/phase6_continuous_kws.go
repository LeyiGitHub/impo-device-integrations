package httpapi

import (
	"context"
	"device-gateway/internal/kws"
	"time"
)

// The byte ranges refer to microphone PCM admitted to the KWS fanout, not
// result arrival times. A delayed response must never be assigned to a new turn.
// All ticket mutation is owned by phase6Quiet.mu; hit is closed exactly once.
type phase6KWSTurn struct {
	root       string
	start, end int64
	hit        chan struct{}
	matched    bool
}

func (s *Session) ensurePhase6ContinuousKWS() {
	if !s.quietKWSConfigured() {
		return
	}
	q := &s.phase6Quiet
	q.mu.Lock()
	defer q.mu.Unlock()
	s.agentStateMu.Lock()
	active, audioEpoch := s.captureActive, s.audioEpoch
	s.agentStateMu.Unlock()
	if !active || audioEpoch <= 0 {
		return
	}
	if q.running && q.detectorAudioEpoch == audioEpoch {
		return
	}
	if q.cancel != nil {
		q.cancel()
	}
	q.detectorGeneration++
	q.detectorAudioEpoch = audioEpoch
	q.running = true
	q.connectionCancel = nil
	q.ready = false
	q.totalBytes = 0
	q.boundary = 0
	q.ticket = nil
	q.pendingHits = nil
	q.remainder = nil
	q.frameSeq = 0
	q.frameEnds = make(map[uint64]int64)
	q.frames = nil // Audio starts only after the new connection receives ready.
	ctx, cancel := context.WithCancel(s.Context)
	q.cancel = cancel
	go s.runPhase6QuietKWS(ctx, q.detectorGeneration)
}

func (s *Session) phase6KWSWatermark() int64 {
	q := &s.phase6Quiet
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.totalBytes
}

func (s *Session) bindPhase6KWSTurn(root string, end int64) *phase6KWSTurn {
	q := &s.phase6Quiet
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.running {
		return nil
	}
	s.agentStateMu.Lock()
	current := s.phase6Recall == nil || s.phase6Recall.rootClientTurnID == root
	s.agentStateMu.Unlock()
	if !current {
		return nil
	}
	t := q.ticket
	if t == nil || t.root != root {
		t = &phase6KWSTurn{root: root, start: q.boundary, hit: make(chan struct{})}
		q.ticket = t
	}
	t.end = max(t.end, end)
	q.boundary = max(q.boundary, end)
	remaining := q.pendingHits[:0]
	for _, pos := range q.pendingHits {
		if pos > t.start && pos <= t.end {
			if !t.matched {
				t.matched = true
				close(t.hit)
			}
		} else if pos > t.end {
			remaining = append(remaining, pos)
		}
	}
	q.pendingHits = remaining
	return t
}

func (s *Session) handlePhase6KWSHit(generation, connection uint64, e kws.Event) {
	q := &s.phase6Quiet
	q.mu.Lock()
	if !q.running || !q.ready || q.detectorGeneration != generation || q.connectionGeneration != connection {
		q.mu.Unlock()
		return
	}
	pos, ok := q.frameEnds[e.FrameSeq]
	delete(q.frameEnds, e.FrameSeq)
	if !ok {
		q.mu.Unlock()
		return
	}
	s.agentStateMu.Lock()
	valid := s.captureActive && s.audioEpoch == q.detectorAudioEpoch
	s.agentStateMu.Unlock()
	if !valid {
		q.mu.Unlock()
		return
	}
	t := q.ticket
	matched := t != nil && pos > t.start && pos <= t.end
	if matched {
		if !t.matched {
			t.matched = true
			close(t.hit)
		}
	} else if pos > q.boundary {
		q.pendingHits = append(q.pendingHits, pos)
		if len(q.pendingHits) > 32 {
			q.pendingHits = q.pendingHits[len(q.pendingHits)-32:]
		}
	}
	quiet, quietEpoch := q.active, q.epoch
	root := ""
	if matched {
		root = t.root
	}
	q.mu.Unlock()
	s.server.trace(s.Context, "KWS_WAKE_TRACE matched", s.ID, map[string]any{"keyword": e.Keyword, "event_id": e.EventID, "frame_seq": e.FrameSeq, "audio_end_byte": pos, "root_client_turn_id": root, "matched_turn": matched})
	if matched {
		go s.resumePhase6SilentKWS(t)
	} else if quiet && pos > 0 {
		// An older range is not a new wake utterance.
		q.mu.Lock()
		fresh := q.ready && pos > q.boundary && generation == q.detectorGeneration && connection == q.connectionGeneration
		q.mu.Unlock()
		if fresh {
			s.wakePhase6QuietGate(quietEpoch, "keyword:"+e.Keyword, true)
		}
	}
}

func phase6KWSMatched(t *phase6KWSTurn) bool {
	if t == nil {
		return false
	}
	select {
	case <-t.hit:
		return true
	default:
		return false
	}
}

// Called after SILENT presentation has settled as well as on every late hit.
// Replay the already-admitted text, under a new execution identity, exactly once.
func (s *Session) resumePhase6SilentKWS(ticket *phase6KWSTurn) {
	if !phase6KWSMatched(ticket) {
		return
	}
	s.phase6AdmissionMu.Lock()
	q := &s.phase6Quiet
	q.mu.Lock()
	if !q.running || q.ticket != ticket {
		q.mu.Unlock()
		s.phase6AdmissionMu.Unlock()
		return
	}
	s.agentStateMu.Lock()
	r := s.phase6Recall
	if r == nil || r.rootClientTurnID != ticket.root || !r.silentSettled || r.claimed || r.outputCommitted || !s.captureActive || s.audioEpoch != r.audioEpoch || r.clientTurnID != s.phase6ClientTurnID {
		s.agentStateMu.Unlock()
		q.mu.Unlock()
		s.phase6AdmissionMu.Unlock()
		return
	}
	input := clonePhase6FinalASRInput(r.input)
	r.claimed = true
	old := r.clientTurnID
	s.phase6SuppressedClientTurnID = old
	s.agentStateMu.Unlock()
	q.mu.Unlock()
	// The validated keyword hit, not a later model verdict, releases quiet.
	s.wakePhase6QuietGate(0, "keyword:late_matched_turn", true)
	s.detachPhase6Execution("KWS_LATE_SILENT_RECALL", true)
	input.ClientTurnID = newID("agent_turn")
	input.RequestID = input.ClientTurnID
	input.RuntimeRunID = ""
	input.RuntimeTurnID = ""
	input.SemanticEOUAdmitted = false
	input.EOUReason = "kws_late_silent_recall"
	input.ReceivedAt = time.Now()
	s.agentStateMu.Lock()
	s.agentTurnID = input.ClientTurnID
	s.phase6ClientTurnID = input.ClientTurnID
	s.agentTurnAudioEpoch = input.AudioEpoch
	s.agentTurnUtteranceID = input.UtteranceID
	s.agentStateMu.Unlock()
	s.phase6AdmissionMu.Unlock()
	s.server.trace(s.Context, "KWS_WAKE_TRACE silent_replayed", s.ID, map[string]any{"root_client_turn_id": ticket.root, "old_client_turn_id": old, "client_turn_id": input.ClientTurnID})
	s.processPhase6FinalASR(s.Context, input)
}

func (s *Session) settlePhase6SilentKWS(client string) {
	s.agentStateMu.Lock()
	r := s.phase6Recall
	root := ""
	if r != nil && r.clientTurnID == client && !r.claimed {
		r.silentSettled = true
		root = r.rootClientTurnID
	}
	s.agentStateMu.Unlock()
	if root == "" {
		return
	}
	q := &s.phase6Quiet
	q.mu.Lock()
	t := q.ticket
	q.mu.Unlock()
	if t != nil && t.root == root {
		go s.resumePhase6SilentKWS(t)
	}
}
