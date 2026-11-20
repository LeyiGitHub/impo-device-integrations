package httpapi

import "time"

// SILENT settles semantic recall. Only explicit KWS/name/touch admission can
// reopen conversation; neither new speech nor a recalled SPEAK is a wake grant.
func (s *Session) armPhase6SilentRecall(client string, now time.Time) {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	r := s.phase6Recall
	if r == nil || (client != "" && r.clientTurnID != client) {
		return
	}
	r.silentAt = now
}

// Recheck after the asynchronous verdict: silence may have been entered while
// the request was in flight. A model verdict cannot change quiet-gate state.
func (s *Session) enforcePhase6QuietVerdict(verdict phase6ResponseVerdict) phase6ResponseVerdict {
	if verdict.Speak && s.quietKWSActive() {
		verdict.Speak = false
		verdict.Reason = "QUIET_WAKE_REQUIRED"
	}
	return verdict
}
