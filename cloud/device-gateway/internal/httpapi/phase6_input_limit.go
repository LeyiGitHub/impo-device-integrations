package httpapi

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
)

const (
	phase6InputMaxRunes    = 300
	phase6InputMaxDuration = 60 * time.Second
	phase6InputLimitPause  = 1200 * time.Millisecond
	phase6InputLimitReason = "VOICE_INPUT_LIMIT_EXCEEDED"
	phase6InputLimitPrompt = "这段有点长，可以分开说吗？"
)

// Model admission/retirement is serialized by phase6AdmissionMu. mu also
// protects the first-PCM commit, which is owned by agentStateMu. Never acquire
// agentStateMu while holding mu. Audio capture and KWS do not use this budget.
type phase6InputBudgetState struct {
	mu                      sync.Mutex
	epoch                   int64
	root                    string
	startedAt, lastActivity time.Time
	generation              uint64
	blocked, closed         bool
	timer, pauseTimer       *time.Timer
	utterances              map[string]bool
	rejected                map[string]bool
}

func (b *phase6InputBudgetState) resetLocked(epoch int64) {
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.pauseTimer != nil {
		b.pauseTimer.Stop()
		b.pauseTimer = nil
	}
	b.generation++
	b.root = ""
	b.startedAt, b.lastActivity = time.Time{}, time.Time{}
	b.blocked = false
	b.utterances = nil
	if b.epoch != epoch {
		b.rejected = nil
	}
	b.epoch = epoch
}

// Called with admission held (queuePhase6SemanticEOU also has serialized callers).
// Count only the canonical merged hypothesis, never a sum of ASR revisions.
func (s *Session) checkPhase6InputLimit(input phase6FinalASRInput) bool {
	now := time.Now()
	s.cancelRepairPrompt(input.AudioEpoch, input.UtteranceID, "new_voice_input")
	root := input.ClientTurnID
	s.agentStateMu.Lock()
	if input.ClientTurnID != "" && (s.phase6SuppressedClientTurnID == input.ClientTurnID || s.phase6SupersededClientTurns[input.ClientTurnID] != "") {
		s.agentStateMu.Unlock()
		return true
	}
	if r := s.phase6Recall; r != nil && r.claimed && r.audioEpoch == input.AudioEpoch {
		root = r.rootClientTurnID
	}
	s.agentStateMu.Unlock()
	b := &s.phase6InputBudget
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return true
	}
	if b.epoch != input.AudioEpoch || (!b.blocked && root != "" && b.root != "" && root != b.root) {
		b.resetLocked(input.AudioEpoch)
	}
	if b.blocked || b.rejected[input.UtteranceID] {
		b.mu.Unlock()
		return true
	}
	if root != "" {
		b.root = root
	}
	if b.utterances == nil {
		b.utterances = make(map[string]bool)
	}
	if input.UtteranceID != "" {
		b.utterances[input.UtteranceID] = true
	}
	if b.startedAt.IsZero() {
		b.startedAt = now
	}
	if b.lastActivity.IsZero() {
		b.lastActivity = now
	}
	s.armPhase6InputDeadlineLocked(b)
	count := utf8.RuneCountInString(strings.TrimSpace(input.Text))
	elapsed := now.Sub(b.startedAt)
	generation := b.generation
	b.mu.Unlock()
	if count <= phase6InputMaxRunes && elapsed < phase6InputMaxDuration {
		return false
	}
	s.rejectPhase6Input(count, elapsed, generation)
	return true
}

func (s *Session) armPhase6InputDeadlineLocked(b *phase6InputBudgetState) {
	if b.timer != nil || b.blocked || b.closed {
		return
	}
	generation, epoch := b.generation, b.epoch
	b.timer = time.AfterFunc(max(time.Until(b.startedAt.Add(phase6InputMaxDuration)), 0), func() {
		s.expirePhase6Input(generation, epoch)
	})
}

func (s *Session) expirePhase6Input(generation uint64, epoch int64) {
	s.phase6AdmissionMu.Lock()
	defer s.phase6AdmissionMu.Unlock()
	if s.Context.Err() != nil {
		return
	}
	b := &s.phase6InputBudget
	b.mu.Lock()
	root := b.root
	b.mu.Unlock()
	s.agentStateMu.Lock()
	r := s.phase6Recall
	sameRoot := r != nil && root != "" && r.rootClientTurnID == root
	settled := s.audioEpoch != epoch || (sameRoot && (r.outputCommitted || !r.silentAt.IsZero()))
	s.agentStateMu.Unlock()
	b.mu.Lock()
	valid := !b.closed && !b.blocked && b.epoch == epoch && b.generation == generation
	elapsed := time.Since(b.startedAt)
	if valid && settled {
		b.resetLocked(epoch)
	}
	b.mu.Unlock()
	if valid && !settled {
		s.rejectPhase6Input(0, elapsed, generation)
	}
}

// Called only for credible human speech, before the existing EOU hold refresh.
func (s *Session) observePhase6InputVoice(at time.Time, epoch int64) bool {
	if !s.server.config.Phase6Gateway.Enabled() {
		return false
	}
	// PCM owns phase6PCMMu here. Never take admission: entering quiet takes
	// those locks in the opposite order. Timer callbacks serialize retirement.
	s.agentStateMu.Lock()
	current := s.audioEpoch == epoch
	r := s.phase6Recall
	settledSilent := r != nil && !r.silentAt.IsZero()
	s.agentStateMu.Unlock()
	if !current {
		return false
	}
	quiet := s.quietKWSActive()
	b := &s.phase6InputBudget
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return true
	}
	if quiet && !b.blocked {
		b.resetLocked(epoch)
		b.mu.Unlock()
		return false
	}
	if b.epoch != epoch || (!b.blocked && settledSilent && b.root != "") {
		b.resetLocked(epoch)
	}
	// A voice pulse without any transcript is only a provisional budget. After
	// a real pause it must not charge a later question for the intervening idle
	// time. Once ASR has supplied even a partial, preserve the logical-turn
	// deadline across pauses, recalls and provider endpoint fragmentation.
	if !b.blocked && b.root == "" && len(b.utterances) == 0 &&
		!b.lastActivity.IsZero() && at.Sub(b.lastActivity) >= phase6InputLimitPause {
		b.resetLocked(epoch)
	}
	if at.After(b.lastActivity) {
		b.lastActivity = at
	}
	if b.startedAt.IsZero() {
		b.startedAt = at
		s.armPhase6InputDeadlineLocked(b)
	}
	blocked := b.blocked
	if blocked {
		s.armPhase6InputPauseLocked(b)
	}
	b.mu.Unlock()
	s.cancelRepairPrompt(epoch, "", "new_human_speech")
	return blocked
}

// Drop the rest of an overlong logical turn while ASR and audio continue.
// Retain utterance fences after the pause so delayed corrections/finals cannot
// resurrect the rejected turn. They are stream-local and reset with the epoch.
func (s *Session) consumePhase6LimitedInput(epoch int64, event *speechidentityv1.RecognizeEvent) bool {
	b := &s.phase6InputBudget
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return true
	}
	if b.epoch != epoch {
		b.resetLocked(epoch)
	}
	id := event.GetUtteranceId()
	if !b.blocked {
		return b.rejected[id]
	}
	if id != "" {
		b.rememberRejectedLocked(id)
	}
	b.lastActivity = time.Now()
	s.armPhase6InputPauseLocked(b)
	return true
}

func (b *phase6InputBudgetState) rememberRejectedLocked(id string) {
	if b.rejected == nil {
		b.rejected = make(map[string]bool)
	}
	// Provider IDs are stream-local; bound diagnostic fencing memory per session.
	if len(b.rejected) >= 512 {
		for old := range b.rejected {
			delete(b.rejected, old)
			break
		}
	}
	b.rejected[id] = true
}

func (s *Session) rejectPhase6Input(runes int, elapsed time.Duration, generation uint64) {
	b := &s.phase6InputBudget
	b.mu.Lock()
	if b.closed || b.blocked || b.generation != generation {
		b.mu.Unlock()
		return
	}
	b.blocked = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	for id := range b.utterances {
		b.rememberRejectedLocked(id)
	}
	root, epoch := b.root, b.epoch
	// Never interpret a stale VAD snapshot as permission to interrupt the speaker.
	b.lastActivity = time.Now()
	s.armPhase6InputPauseLocked(b)
	b.mu.Unlock()

	s.phase6SemanticEOU.mu.Lock()
	s.phase6SemanticEOU.resetLocked("")
	s.phase6SemanticEOU.mu.Unlock()
	s.agentStateMu.Lock()
	client, run := s.phase6ClientTurnID, s.agentRunID
	s.phase6SuppressedClientTurnID = client
	if r := s.phase6Recall; r != nil {
		r.claimed = true
	}
	if run != "" {
		if s.phase6RecalledRuns == nil {
			s.phase6RecalledRuns = make(map[string]bool)
		}
		s.phase6RecalledRuns[run] = true
		s.playbackInterruptedRunID = run
		for id, pending := range s.pendingTTS {
			if pending != nil && pendingTTSRunID(pending) == run {
				pending.cancelled = true
				delete(s.pendingTTS, id)
			}
		}
		s.closeLiveTTSStreamLocked(run)
	}
	s.agentStateMu.Unlock()
	s.detachPhase6Execution(phase6InputLimitReason, false)
	s.phase6Response.mu.Lock()
	history := s.phase6Response.history[:0]
	for _, item := range s.phase6Response.history {
		if item.key != root && item.key != "assistant:"+client {
			history = append(history, item)
		}
	}
	s.phase6Response.history = history
	s.phase6Response.mu.Unlock()
	s.server.trace(s.Context, "VOICE_INPUT_LIMIT_TRACE rejected", s.ID, map[string]any{
		"root_client_turn_id": root, "client_turn_id": client, "run_id": run, "audio_epoch": epoch,
		"text_runes": runes, "elapsed_ms": elapsed.Milliseconds(), "max_runes": phase6InputMaxRunes,
		"max_duration_ms": phase6InputMaxDuration.Milliseconds(), "reason": phase6InputLimitReason,
	})
}

func (s *Session) armPhase6InputPauseLocked(b *phase6InputBudgetState) {
	if b.pauseTimer != nil {
		b.pauseTimer.Stop()
	}
	generation, epoch := b.generation, b.epoch
	b.pauseTimer = time.AfterFunc(phase6InputLimitPause, func() { s.settlePhase6LimitedInput(generation, epoch) })
}

func (s *Session) settlePhase6LimitedInput(generation uint64, epoch int64) {
	s.phase6AdmissionMu.Lock()
	defer s.phase6AdmissionMu.Unlock()
	if s.Context.Err() != nil {
		return
	}
	b := &s.phase6InputBudget
	b.mu.Lock()
	if b.closed || !b.blocked || b.generation != generation || b.epoch != epoch {
		b.mu.Unlock()
		return
	}
	if time.Since(b.lastActivity) < phase6InputLimitPause {
		s.armPhase6InputPauseLocked(b)
		b.mu.Unlock()
		return
	}
	b.resetLocked(epoch)
	b.mu.Unlock()
	s.agentStateMu.Lock()
	current := s.audioEpoch == epoch && !s.phase6TurnInFlight
	s.agentStateMu.Unlock()
	speak := current && !s.quietKWSActive() && !s.followupConversationEndFenced()
	s.server.log(s.Context, "VOICE_INPUT_LIMIT_TRACE settled", s.ID, map[string]any{"audio_epoch": epoch, "prompt_allowed": speak})
	if speak {
		s.startRepairPrompt(phase6InputLimitReason, epoch, "")
	}
}

// Called under agentStateMu at the first audio commitment. Does not acquire
// admission: this preserves the existing atomic recall-versus-playback fence.
func (s *Session) commitPhase6InputBudget() bool {
	b := &s.phase6InputBudget
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.blocked || b.closed {
		return false
	}
	b.resetLocked(b.epoch)
	return true
}

func (s *Session) closePhase6InputBudget() {
	b := &s.phase6InputBudget
	b.mu.Lock()
	b.resetLocked(b.epoch)
	b.closed = true
	b.mu.Unlock()
}
