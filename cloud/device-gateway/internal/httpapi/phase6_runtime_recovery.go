package httpapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"device-gateway/internal/phase6"
	"device-gateway/internal/voicecoord"
)

// A failed physical output is terminal, even if its transport reconnects.
// Keep the original cause instead of turning it into a recovery timeout.
type phase6SpeechOutputFailure struct {
	reason string
}

func (e *phase6SpeechOutputFailure) Error() string {
	return "speech output failed: " + e.reason
}

// waitPhase6SpeechTransport preserves an unconsumed Runtime event while the
// same authenticated Session replaces its control/media transports. A newer
// input, explicit interruption or closed Session always wins over recovery.
func (s *Session) waitPhase6SpeechTransport(ctx context.Context, turn phase6.RuntimeTurn) (*phase6.RuntimeDeliveryBinding, error) {
	if s.currentControlEpoch() == 0 { // adapter fixtures have no live transport
		return nil, nil
	}
	grace := s.controlResumeGrace()
	if grace <= 0 || grace > 5*time.Second {
		grace = 5 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, grace)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := s.Context.Err(); err != nil {
			return nil, err
		}
		s.controlMu.RLock()
		epoch, connected := s.controlEpoch, s.conn != nil
		s.controlMu.RUnlock()
		transportReady := connected && s.mediaTransportAvailable()
		s.agentStateMu.Lock()
		active := s.phase6ClientTurnID
		stopped := s.phase6SupersededClientTurns[turn.ClientTurnID] != "" ||
			(turn.ClientTurnID != "" && s.phase6SuppressedClientTurnID == turn.ClientTurnID) || s.phase6RecalledRuns[turn.RunID] || s.isInterruptedPlaybackRunLocked(turn.RunID)
		if stopped || (active != "" && active != turn.ClientTurnID) {
			s.agentStateMu.Unlock()
			return nil, context.Canceled
		}
		if reason := s.outputFailureReasonLocked(turn.RunID, ""); reason != "" {
			s.agentStateMu.Unlock()
			return nil, &phase6SpeechOutputFailure{reason: reason}
		}
		if transportReady && epoch >= turn.ConnectionEpoch &&
			s.mediaCaptureSuspended && s.phase6TurnInFlight && active != "" && active == turn.ClientTurnID &&
			s.audioEpoch == s.retiredAudioEpoch && uint64(s.audioEpoch) >= turn.AudioEpoch {
			// Media loss retired microphone input, not this unfailed response.
			// Reserve a fresh delivery epoch without reopening capture or clearing
			// the active turn. Capture still resumes only in finishPhase6Turn;
			// waiting for it here would make both paths wait for each other.
			s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_delivery_recovery"})
			s.audioEpoch++
		}
		audioEpoch, retired := s.audioEpoch, s.retiredAudioEpoch
		s.agentStateMu.Unlock()
		if transportReady {
			if epoch == turn.ConnectionEpoch && int64(turn.AudioEpoch) > retired {
				return nil, nil
			}
			if epoch >= turn.ConnectionEpoch && audioEpoch > retired && uint64(audioEpoch) >= turn.AudioEpoch {
				scope := runtimeTurnScope(turn)
				scope.ConnectionEpoch = epoch
				return &phase6.RuntimeDeliveryBinding{Scope: scope, AudioEpoch: uint64(audioEpoch)}, nil
			}
		}
		select {
		case <-waitCtx.Done():
			return nil, fmt.Errorf("speech transport recovery: %w", waitCtx.Err())
		case <-s.Context.Done():
			return nil, s.Context.Err()
		case <-ticker.C:
		}
	}
}

func (s *Session) recordPhase6SpeechRecoveryFailure(ctx context.Context, turn phase6.RuntimeTurn, cause error) {
	if errors.Is(cause, context.Canceled) || s.server == nil || turn.RunID == "" {
		return
	}
	scope := runtimeTurnScope(turn)
	scope.ConnectionEpoch = phase6SessionConnectionEpoch(s)
	reason := "speech_transport_recovery_failed"
	var outputFailure *phase6SpeechOutputFailure
	if errors.As(cause, &outputFailure) {
		reason = outputFailure.reason
	}
	terminal := phase6.TerminalRecord{
		Kind: phase6.TerminalKindPlayback, Status: phase6.TerminalStatusFailed,
		ReasonCode: reason, Generation: 1,
		DeliveryID:      phase6StableID("undelivered_speech", turn.RunID, turn.TurnID),
		OutputSegmentID: phase6StableID("undelivered_segment", turn.RunID, turn.TurnID),
		AudioEpoch:      turn.AudioEpoch, CompletedUnixMS: time.Now().UTC().UnixMilli(),
	}.WithScope(scope)
	// Delivery failure evidence must survive the request timeout, but remains
	// bounded and keeps the original request's tracing context.
	reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_ = submitPhase6PlaybackTerminalToRuntime(reportCtx, s, terminal)
}
