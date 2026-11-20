package httpapi

import (
	"context"
	"device-gateway/internal/phase6"
	"strings"
	"time"

	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"google.golang.org/protobuf/proto"
)

// Owned by agentStateMu, including the first-output commitment. Like V1,
// recall and output cannot both win. The physical speaker generation is not
// advanced when replacing an execution that has not emitted audio.
type phase6SemanticRecall struct {
	clientTurnID, rootClientTurnID string
	audioEpoch                     int64
	transcript                     phase6SemanticEOUTranscriptAccumulator
	revision                       uint64
	claimed, outputCommitted       bool
	cancel                         context.CancelFunc
	silentAt                       time.Time
	silentSettled                  bool
	input                          phase6FinalASRInput
}

func (s *Session) beginPhase6RecallLocked(input phase6FinalASRInput, transcript phase6SemanticEOUTranscriptAccumulator, cancel context.CancelFunc) {
	root := input.ClientTurnID
	if old := s.phase6Recall; old != nil && old.claimed && old.audioEpoch == input.AudioEpoch {
		// The claimed recall owns the logical turn even when partial/final
		// revisions have advanced its text in the EOU accumulator. Keep that
		// stable identity independently of the current transcript hypothesis.
		root = firstNonEmpty(old.rootClientTurnID, input.ClientTurnID)
		if old.transcript.Text() == input.Text {
			transcript = old.transcript
		}
	}
	if transcript.Text() != input.Text {
		transcript = phase6SemanticEOUTranscriptAccumulator{}
		transcript.Merge(input.UtteranceID, input.Text)
	}
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: input.ClientTurnID, rootClientTurnID: root, audioEpoch: input.AudioEpoch, transcript: transcript, revision: input.SpeechIdentityFinal.GetRevision(), cancel: cancel, input: clonePhase6FinalASRInput(input)}
}

// Called under phase6AdmissionMu, after stream/epoch validation. A correction
// replaces the active hypothesis; a new committed fragment extends it.
func (s *Session) recallPhase6SpeechFinal(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) bool {
	if s.currentGroupModeActive() {
		return false
	}
	s.agentStateMu.Lock()
	r := s.phase6Recall
	if r == nil || r.audioEpoch != stream.audioEpoch || s.audioEpoch != stream.audioEpoch || r.clientTurnID != s.phase6ClientTurnID || r.outputCommitted || (s.phase6SuppressedClientTurnID == r.clientTurnID && !r.claimed) || s.groupControlTurnID != "" || groupModeControlCommand(event.GetText()) {
		s.agentStateMu.Unlock()
		return false
	}
	if !r.silentAt.IsZero() {
		s.agentStateMu.Unlock()
		return false
	}
	if !s.phase6TurnInFlight && !r.claimed && r.silentAt.IsZero() {
		// A silent/completed turn without queued audio is settled, not a
		// forever-open recall window.
		queued := (s.activePCMStream != nil && s.activePCMStream.tts.GetExecution().GetRunId() == s.agentRunID) || (s.liveTTS != nil && s.liveTTS.runID == s.agentRunID)
		for _, pending := range s.pendingTTS {
			if pendingTTSRunID(pending) == s.agentRunID {
				queued = true
			}
		}
		if !queued {
			s.agentStateMu.Unlock()
			return false
		}
	}
	partial := event.GetType() == "transcript_partial"
	correction := event.GetType() == "utterance_correction" || (partial && event.GetUtteranceId() == r.transcript.activeUtteranceID)
	if correction && (event.GetUtteranceId() == "" || event.GetUtteranceId() != r.transcript.activeUtteranceID || (event.GetRevision() > 0 && event.GetRevision() <= r.revision)) {
		s.agentStateMu.Unlock()
		return false
	}
	// Repeated endpoints and sentence-final periods do not change the request.
	// Keep question/exclamation marks and internal punctuation significant.
	if event.GetUtteranceId() == r.transcript.activeUtteranceID && strings.TrimRight(strings.TrimSpace(event.GetText()), "。．.") == strings.TrimRight(strings.TrimSpace(r.transcript.activeHypothesis), "。．.") {
		r.revision = max(r.revision, event.GetRevision())
		s.agentStateMu.Unlock()
		return true
	}
	r.transcript.Merge(event.GetUtteranceId(), event.GetText())
	r.revision = event.GetRevision()
	wasClaimed := r.claimed
	r.claimed = true
	s.phase6SuppressedClientTurnID = r.clientTurnID
	runID := s.agentRunID
	if runID != "" {
		s.playbackInterruptedRunID = runID
		if s.phase6RecalledRuns == nil {
			s.phase6RecalledRuns = make(map[string]bool)
		}
		s.phase6RecalledRuns[runID] = true
		for id, pending := range s.pendingTTS {
			if pending != nil && pendingTTSRunID(pending) == runID {
				pending.cancelled = true
				delete(s.pendingTTS, id)
			}
		}
		s.closeLiveTTSStreamLocked(runID)
	}
	pending := proto.Clone(event).(*speechidentityv1.RecognizeEvent)
	pending.Text = r.transcript.Text()
	if !partial {
		pending.Type = "utterance_committed"
		pending.ShouldSubmit = true
	}
	root, client := r.rootClientTurnID, r.clientTurnID
	s.agentStateMu.Unlock()
	s.phase6Response.mu.Lock()
	history := s.phase6Response.history[:0]
	for _, item := range s.phase6Response.history {
		if item.key != "assistant:"+client {
			history = append(history, item)
		}
	}
	s.phase6Response.history = history
	s.phase6Response.mu.Unlock()
	// Detach first. Cancellation is scoped to the old identity and cannot
	// delay merging/admission of the replacement, even if Runtime is slow.
	s.detachPhase6Execution("SEMANTIC_EOU_RECALL", true)
	s.server.trace(s.Context, "device_gateway.phase6.semantic_recall.claimed", s.ID, map[string]any{"root_client_turn_id": root, "client_turn_id": client, "run_id": runID, "utterance_id": event.GetUtteranceId(), "text": pending.Text, "already_claimed": wasClaimed})
	if partial {
		s.updatePhase6SpeechPartialLocked(stream, pending)
	} else {
		s.submitPhase6SpeechIdentityFinalLocked(stream, pending)
	}
	return true
}

func (s *Session) commitPhase6RecallOutputLocked(runID string) bool {
	if s.phase6RecalledRuns[runID] {
		return false
	}
	r := s.phase6Recall
	if r != nil && runID != "" && runID == s.agentRunID && r.clientTurnID == s.phase6ClientTurnID {
		if r.claimed {
			return false
		}
		if !s.commitPhase6InputBudget() {
			return false
		}
		r.outputCommitted = true
	}
	return true
}

// Called with phase6AdmissionMu held. An admitted endpoint after TTS dispatch
// starts a fresh turn; a duplicate endpoint must not replay an audible request.
func (s *Session) supersedePhase6ForNewInput() {
	s.agentStateMu.Lock()
	// Runtime completion does not imply that the device has drained its audio.
	active := s.phase6TurnInFlight || (s.phase6TurnCompleted && s.agentRunID != "")
	s.agentStateMu.Unlock()
	if active {
		s.detachPhase6Execution("NEW_SPEECH_SUPERSEDES_TURN", false)
	}
}

func (s *Session) detachPhase6Execution(reason string, preserveRecall bool) {
	interruptStream := s.currentEasyTurnV2()
	// Freeze cancellation and retire ownership under the same state lock.
	s.agentStateMu.Lock()
	var cancelRemote func(context.Context) ([]phase6.TerminalRecord, error)
	if c, ok := s.phase6.(interface {
		capturePhase6CancellationLocked(string) func(context.Context) ([]phase6.TerminalRecord, error)
	}); ok {
		cancelRemote = c.capturePhase6CancellationLocked(reason)
	} else if s.phase6 != nil {
		coordinator := s.phase6
		cancelRemote = func(ctx context.Context) ([]phase6.TerminalRecord, error) {
			return coordinator.CancelActive(ctx, reason)
		}
	}
	client, runID := s.phase6ClientTurnID, s.agentRunID
	var cancelLocal context.CancelFunc
	if s.phase6Recall != nil {
		cancelLocal = s.phase6Recall.cancel
	}
	if client != "" {
		if s.phase6SupersededClientTurns == nil {
			s.phase6SupersededClientTurns = make(map[string]string)
		}
		s.phase6SupersededClientTurns[client] = reason
	}
	if runID != "" {
		if s.phase6RecalledRuns == nil {
			s.phase6RecalledRuns = make(map[string]bool)
		}
		s.phase6RecalledRuns[runID] = true
		s.playbackInterruptedRunID = runID
	}
	// Retire the playback decision window before publishing a replacement Run.
	// Old duration estimates/device feedback can remain active while cancellation
	// is in flight; they must not reopen Easy-Turn on the replacement's identity.
	windowID := s.easyTurnV2WindowID
	if s.easyTurnV2BargeInWindowID > 0 && s.easyTurnV2BargeInAudioEpoch == s.audioEpoch {
		windowID = s.easyTurnV2BargeInWindowID
	}
	if interruptStream != nil && windowID > 0 {
		// Wire results have no local Run ID. Reset the remote context before
		// sending replacement-window PCM so a late result cannot be relabelled.
		// Both methods only fence/queue sidecar work; no network wait here.
		interruptStream.Suspend(windowID)
		interruptStream.ResetAfterInterruption(windowID)
	}
	var stopPlayback func()
	if !s.playbackLocalInterruptPending && (s.playbackActiveLocked(time.Now()) || s.activePCMStream != nil || len(s.pendingTTS) > 0) {
		// Supersession already cancels this execution. Fence its queued audio
		// now and stop the device independently of Runtime's cancellation RPC.
		// This also covers a completed Runtime whose audio is still draining,
		// and a missing Easy-Turn result during model inference timeout.
		generation, cancelled, pcmCancels := s.advanceLocalPlaybackGenerationLocked(reason, "", runID)
		stopPlayback = func() {
			s.logLocalPlaybackGeneration(reason, generation, len(cancelled))
			s.cancelSentenceSchedules(generation)
			s.dispatchPlaybackInterruption("", reason, generation, cancelled, pcmCancels, true)
		}
	} else {
		s.advanceEasyTurnV2PlaybackWindowForInterruptionLocked()
		s.playbackLocalInterruptPending = true
	}
	s.clearSettledAgentTurnLocked()
	s.phase6ClientTurnID = ""
	s.phase6TurnInFlight = false
	s.phase6TurnCompleted = false
	if !preserveRecall {
		s.phase6Recall = nil
	}
	s.agentStateMu.Unlock()
	if stopPlayback != nil {
		go stopPlayback()
	}
	// Keep a pre-Accepted stream alive until it supplies the canonical identity;
	s.cancelSentenceRun(runID)
	// the superseded-client fence cancels it without touching current state.
	if runID != "" && cancelLocal != nil {
		cancelLocal()
	}
	if runID != "" && cancelRemote != nil {
		go func() {
			ctx, cancel := context.WithTimeout(s.Context, 3*time.Second)
			defer cancel()
			_, err := cancelRemote(ctx)
			if err != nil {
				s.server.warn(s.Context, "device_gateway.phase6.superseded_cancel.failed", s.ID, map[string]any{"run_id": runID, "reason": reason, "error": err.Error()})
			}
		}()
	}
}
