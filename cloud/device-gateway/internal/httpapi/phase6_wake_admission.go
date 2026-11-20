package httpapi

import (
	"strings"
	"time"

	"device-gateway/internal/phase6"
	"device-gateway/internal/voicecoord"
)

// Hardware clocks can drift between network time probes. Keep this tolerance
// bounded by the wake lifetime; it must never extend the server-owned lease or
// loosen generic device observations. Session/epoch/sequence fences still apply.
const phase6WakeFutureSkew = 30 * time.Second

// This is attention evidence, not a capability permission. It admits only the
// next substantive voice turn after a trusted wake; business tools still use
// the normal authorization, schema and execution checks. Protected by
// phase6Response.mu, including the consumed event's replay fence.
type phase6WakeAdmission struct {
	epoch      uint64
	sequence   uint64
	eventID    string
	wakeWord   string
	observedMS int64
	audioEpoch int64
	receivedAt time.Time
	expiresAt  time.Time
}

func (s *Session) recordPhase6WakeAdmission(frame deviceObservationFrame, now time.Time) string {
	if frame.Action != "device_event" || frame.EventType != "device.wake" || frame.EventVersion != 1 {
		return "invalid_wake_event"
	}
	if frame.validateWithFutureSkew(now, phase6WakeFutureSkew) != nil {
		if frame.OccurredUnixMS > now.Add(phase6WakeFutureSkew).UnixMilli() {
			return "clock_skew_exceeded"
		}
		if frame.ExpiresUnixMS > 0 && frame.ExpiresUnixMS <= now.UnixMilli() {
			return "wake_expired"
		}
		return "invalid_wake_frame"
	}
	if frame.ControlSessionID != s.ID || frame.ConnectionEpoch != s.currentControlEpoch() {
		return "stale_control_binding"
	}
	if s.Context.Err() != nil {
		return "session_closed"
	}
	s.agentStateMu.Lock()
	audioEpoch := s.audioEpoch
	s.agentStateMu.Unlock()
	state := &s.phase6Response
	state.mu.Lock()
	defer state.mu.Unlock()
	wake := &state.wake
	if wake.epoch == frame.ConnectionEpoch && (frame.Sequence <= wake.sequence || frame.ID == wake.eventID || frame.OccurredUnixMS < wake.observedMS) {
		return "wake_replayed"
	}
	// Do not extend the device's validity interval, including when its clock is
	// slightly ahead of Gateway. No network operation occurs under this mutex.
	expires := min(frame.ExpiresUnixMS, now.Add(30*time.Second).UnixMilli())
	// Address identity belongs to this authenticated connection, unlike the
	// single-use attention grant. A button wake must not erase a known keyword.
	wakeWord := wake.knownWakeWord(frame.ConnectionEpoch)
	if frame.Attributes["source"] == "keyword" {
		wakeWord = strings.TrimSpace(frame.Attributes["wake_word"])
	}
	*wake = phase6WakeAdmission{epoch: frame.ConnectionEpoch, sequence: frame.Sequence, eventID: frame.ID,
		wakeWord: wakeWord, observedMS: frame.OccurredUnixMS, audioEpoch: audioEpoch, receivedAt: now, expiresAt: now.Add(time.Duration(expires-now.UnixMilli()) * time.Millisecond)}
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "verified_hardware_wake"})
	return ""
}

func (w *phase6WakeAdmission) admit(now time.Time, epoch uint64, turn phase6.RuntimeTurn, input *phase6FinalASRInput, names []string) string {
	if w.eventID == "" || !now.Before(w.expiresAt) || epoch != w.epoch || turn.ConnectionEpoch != w.epoch ||
		input == nil || input.ReceivedAt.IsZero() || input.ReceivedAt.Before(w.receivedAt) ||
		(w.audioEpoch > 0 && turn.AudioEpoch < uint64(w.audioEpoch)) || phase6ResponseSpeaker(input) == "非主人" || strings.TrimSpace(turn.Text) == "" {
		return ""
	}
	names = append(append([]string(nil), names...), w.wakeWord)
	invocation := parseFollowupWakeInvocation(turn.Text, names)
	if invocation.Matched && strings.TrimSpace(invocation.ModelText) == "" {
		// ASR may finalize the wake word before the request body. Keep the grant
		// for that body rather than spending it on a standalone vocative.
		return "DEVICE_WAKE_VOCATIVE"
	}
	w.expiresAt = time.Time{} // Keep identity/sequence to reject replay after use.
	return "DEVICE_WAKE_COMMAND"
}

func (s *Session) phase6DeviceWakeWord() string {
	epoch := s.currentControlEpoch()
	state := &s.phase6Response
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.wake.knownWakeWord(epoch)
}

// The phrase is an addressing alias, never a reusable attention grant. It is
// scoped to the authenticated connection epoch and expires on reconnect.
func (w *phase6WakeAdmission) knownWakeWord(epoch uint64) string {
	if epoch == 0 || epoch != w.epoch {
		return ""
	}
	return w.wakeWord
}
