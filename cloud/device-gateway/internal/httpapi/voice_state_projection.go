package httpapi

import (
	"encoding/json"
	"strings"
	"time"

	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
	"device-gateway/internal/ws"
)

const (
	voiceStateHeartbeatInterval = time.Second
	// The firmware receives a full projection every second. Five missed
	// projections are sufficient evidence that the application-level Control
	// path is unhealthy even when the TCP stack has not reported a close yet.
	voiceStateControlLease = 5 * time.Second
	voiceStateWriteTimeout = 300 * time.Millisecond
)

func (s *Session) voiceStateSnapshotEnabled() bool {
	return s != nil && s.protocol == sessionProtocolAIUI && s.param.VoiceStateSnapshot
}

func (s *Session) signalVoiceStateChanged() {
	if !s.voiceStateSnapshotEnabled() || s.voiceStateChanged == nil {
		return
	}
	select {
	case s.voiceStateChanged <- struct{}{}:
	default:
	}
}

func voiceStatePhase(snapshot voicecoord.Snapshot, captureActive bool) string {
	switch snapshot.SessionState {
	case voicecoord.SessionEnding:
		return "SESSION_ENDING"
	case voicecoord.SessionEnded, voicecoord.SessionInactive:
		return "SESSION_ENDED"
	}
	if snapshot.Control.State != voicecoord.LinkUp {
		return "NETWORK_RECOVERING"
	}
	if snapshot.OutputState == voicecoord.OutputOpen {
		return "OUTPUT_STREAMING"
	}
	if snapshot.ResponseState == voicecoord.ResponseCreating ||
		snapshot.ResponseState == voicecoord.ResponseStreaming ||
		snapshot.TurnState == voicecoord.WorkRunning {
		return "THINKING"
	}
	if captureActive || snapshot.TurnState == voicecoord.WorkCollecting ||
		snapshot.TurnState == voicecoord.WorkAdmitted {
		return "FOLLOWUP_READY"
	}
	return "SESSION_IDLE"
}

func ownerAudioEnrollmentVoicePhase(enrollmentPhase, projectedPhase string) string {
	switch projectedPhase {
	case "NETWORK_RECOVERING", "MEDIA_RECOVERING", "SESSION_ENDING", "SESSION_ENDED":
		return projectedPhase
	}
	switch enrollmentPhase {
	case "PROMPTING", "CONFIRMING":
		return "OUTPUT_STREAMING"
	case "CAPTURING":
		return "FOLLOWUP_READY"
	case "PERSISTING", "RESUMING":
		return "THINKING"
	default:
		return projectedPhase
	}
}

func (s *Session) voiceStateProjectionData() map[string]any {
	snapshot := s.coordinatorSnapshot()
	s.ownerEnrollmentMu.Lock()
	ownerEnrollment := s.ownerEnrollment
	enrollmentPhase, enrollmentSessionID := "", ""
	if ownerEnrollment != nil {
		enrollmentPhase, enrollmentSessionID = ownerEnrollment.phase, ownerEnrollment.sessionID
	}
	s.ownerEnrollmentMu.Unlock()

	s.agentStateMu.Lock()
	captureRequested := s.captureActive || s.audioAwaiting || s.audioStarted
	audioEpoch := s.audioEpoch
	s.agentStateMu.Unlock()
	mediaReady := !s.mediaWebSocketRequired() || snapshot.Media.State == voicecoord.LinkUp
	captureActive := captureRequested && mediaReady && !s.debugVoiceBlocked()
	phase := voiceStatePhase(snapshot, captureActive)
	if s.mediaWebSocketRequired() && snapshot.Control.State == voicecoord.LinkUp &&
		snapshot.Media.State != voicecoord.LinkUp {
		phase = "MEDIA_RECOVERING"
	}
	if enrollmentSessionID != "" {
		phase = ownerAudioEnrollmentVoicePhase(enrollmentPhase, phase)
	}

	s.followupGateMu.Lock()
	followupInFlight := s.followupWindow.InFlight
	s.followupGateMu.Unlock()

	resumeGrace := s.controlResumeGrace()
	data := map[string]any{
		"protocol_version":   1,
		"idle_window_owner":  s.idleWindowOwner(),
		"logical_session_id": s.ID,
		"session_generation": snapshot.SessionGeneration,
		"coordinator_epoch":  snapshot.CoordinatorEpoch,
		"state_version":      snapshot.StateVersion,
		"session_state":      snapshot.SessionState.String(),
		"control_state":      snapshot.Control.State.String(),
		"control_epoch":      snapshot.Control.Epoch,
		"media_state":        snapshot.Media.State.String(),
		"media_epoch":        snapshot.Media.Epoch,
		"runtime_state":      snapshot.Runtime.State.String(),
		"turn_state":         snapshot.TurnState.String(),
		"response_state":     snapshot.ResponseState.String(),
		"output_state":       snapshot.OutputState.String(),
		"output_generation":  snapshot.OutputGeneration,
		"audio_epoch":        audioEpoch,
		"capture_active":     captureActive,
		"response_guarded":   false,
		"followup_in_flight": followupInFlight,
		"wakeword_only":      false,
		"phase":              phase,
		"control_lease_ms":   voiceStateControlLease.Milliseconds(),
		"resume_grace_ms":    resumeGrace.Milliseconds(),
		"heartbeat_unix_ms":  time.Now().UnixMilli(),
	}
	if captureRequested != captureActive {
		data["capture_requested"] = captureRequested
	}
	if context := s.sentenceContextForOwner(snapshot.Control.Epoch, snapshot.SessionGeneration, snapshot.CoordinatorEpoch); context != nil {
		data["presentation_context"] = context
	}
	if value := strings.TrimSpace(snapshot.TurnID); value != "" {
		data["turn_id"] = value
	}
	if value := strings.TrimSpace(snapshot.ResponseID); value != "" {
		data["response_id"] = value
	}
	if value := strings.TrimSpace(snapshot.OutputID); value != "" {
		data["output_id"] = value
	}
	if value := strings.TrimSpace(snapshot.LastReason); value != "" {
		data["reason"] = value
	}
	if enrollmentSessionID != "" {
		data["mode"] = "OWNER_AUDIO_ENROLLMENT"
		data["enrollment_phase"] = enrollmentPhase
		data["enrollment_session_id"] = enrollmentSessionID
	}
	return data
}

func (s *Session) writeVoiceStateSnapshot(conn *ws.Conn, controlEpoch uint64) error {
	if !s.voiceStateSnapshotEnabled() || conn == nil ||
		(controlEpoch != 0 && !s.isCurrentControl(conn, controlEpoch)) {
		return nil
	}
	payload, err := json.Marshal(robot.VoiceStateFrame(s.voiceStateProjectionData()))
	if err != nil {
		return err
	}
	return conn.WriteTextWithin(payload, voiceStateWriteTimeout)
}

func (s *Session) runVoiceStatePublisher(conn *ws.Conn, controlEpoch uint64, stop <-chan struct{}) {
	if !s.voiceStateSnapshotEnabled() || conn == nil || controlEpoch == 0 {
		return
	}
	publish := func() bool {
		if err := s.writeVoiceStateSnapshot(conn, controlEpoch); err != nil {
			if s.server != nil {
				s.server.warn(s.Context, "device_gateway.voice_state.write_failed", s.ID, map[string]any{
					"control_epoch": controlEpoch, "error": err.Error(),
				})
			}
			return false
		}
		return true
	}
	if !publish() {
		return
	}
	ticker := time.NewTicker(voiceStateHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-s.Context.Done():
			return
		case <-ticker.C:
		case <-s.voiceStateChanged:
		}
		if !publish() {
			return
		}
	}
}
