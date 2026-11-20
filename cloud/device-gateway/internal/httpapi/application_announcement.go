package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentclient"
	"device-gateway/internal/config"
	"device-gateway/internal/phase6"
)

// Application announcements are admitted only from the trusted Agent-side
// cooperation service. Gateway owns the current device connection and voice.
type applicationAnnouncement struct {
	EventID           string `json:"event_id"`
	ActivityID        string `json:"activity_id"`
	ActivitySessionID string `json:"activity_session_id"`
	TenantID          string `json:"tenant_id"`
	ProductID         string `json:"product_id"`
	DeviceID          string `json:"device_id"`
	Instruction       string `json:"instruction"`
}

type applicationPlaybackReceipt struct {
	feedback chan ownerAudioEnrollmentPlayback
	key      string
	digest   string
}

func (s *Server) handleApplicationAnnouncement(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input applicationAnnouncement
	if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF || !validApplicationAnnouncement(input) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_application_announcement"})
		return
	}
	session := s.applicationAnnouncementSession(input)
	if session == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "device_not_connected"})
		return
	}
	if s.agentControl == nil && !s.config.Phase6Gateway.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "tts_unavailable"})
		return
	}
	key := input.TenantID + "\x00" + input.ActivityID + "\x00" + input.EventID
	hash := sha256.Sum256([]byte(input.ActivitySessionID + "\x00" + input.DeviceID + "\x00" + input.Instruction))
	digest := hex.EncodeToString(hash[:])
	s.applicationAnnouncementMu.Lock()
	if previous, ok := s.applicationAnnouncements[key]; ok {
		s.applicationAnnouncementMu.Unlock()
		if previous == digest {
			writeJSON(w, http.StatusOK, map[string]any{"status": "already_accepted"})
		} else {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "event_conflict"})
		}
		return
	}
	// A concurrent retry receives a busy response and can retry safely.
	s.applicationAnnouncements[key] = "in_progress"
	s.applicationAnnouncementMu.Unlock()
	accepted := false
	defer func() {
		if !accepted {
			s.applicationAnnouncementMu.Lock()
			if s.applicationAnnouncements[key] == "in_progress" {
				delete(s.applicationAnnouncements, key)
			}
			s.applicationAnnouncementMu.Unlock()
		}
	}()
	if session.applicationAnnouncementBusy() {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "device_busy"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if s.config.Phase6Gateway.Enabled() {
		if err := session.processPhase6ApplicationAnnouncement(ctx, input); err != nil {
			s.warn(session.Context, "device_gateway.application_announcement.agent_failed", session.ID, map[string]any{"error": err.Error()})
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "agent_failed"})
			return
		}
	} else {
		_, err := s.agentControl.StartBackgroundTurn(ctx, agentclient.Scope{DeviceID: session.DeviceID, SessionID: session.ID, TraceID: session.TraceID, Locale: "zh-CN"}, &agentv1.StartBackgroundTurnRequest{
			Turn: &agentv1.StartTurn{ClientTurnId: "application:" + input.EventID, AgentId: firstNonEmpty(session.AgentID, config.DefaultAgentID),
				Channel: "device", Modality: agentv1.InputModality_INPUT_EVENT, Content: []*agentv1.ContentPart{{Value: &agentv1.ContentPart_Text{Text: input.Instruction}}},
				InputIsFinal: true, Attributes: map[string]string{"origin": "trusted_application_event", "activity_id": input.ActivityID}},
			TriggerEventId: input.EventID, MaxRuntimeMs: 40000,
		}, input.EventID)
		if err != nil {
			s.warn(session.Context, "device_gateway.application_announcement.agent_failed", session.ID, map[string]any{"error": err.Error()})
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "agent_failed"})
			return
		}
	}
	s.applicationAnnouncementMu.Lock()
	s.applicationAnnouncements[key] = digest
	s.applicationAnnouncementMu.Unlock()
	accepted = true
	s.log(session.Context, "device_gateway.application_announcement.agent_accepted", session.ID, map[string]any{"event_id": input.EventID})
	writeJSON(w, http.StatusOK, map[string]any{"status": "accepted"})
}

func (s *Session) applicationAnnouncementBusy() bool {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.playbackActiveLocked(time.Now()) {
		return true
	}
	if s.server != nil && s.server.config.Phase6Gateway.Cutover() {
		// Canonical Phase 6 turns do not clear the legacy agentRunID field.
		return s.phase6TurnInFlight
	}
	return s.agentRunID != "" && s.agentTerminalRunID != s.agentRunID
}

func (s *Session) deliverApplicationAnnouncement(ctx context.Context, deliveryID, key, digest string, pcm []byte, sampleRate, channels uint32, duration time.Duration, text string) error {
	if !s.useWebSocketPCMStream() || !s.mediaTransportAvailable() {
		return errors.New("device PCM playback unavailable")
	}
	feedback := make(chan ownerAudioEnrollmentPlayback, 4)
	s.applicationPlaybackMu.Lock()
	if len(s.applicationPlayback) != 0 {
		s.applicationPlaybackMu.Unlock()
		return errors.New("application playback already active")
	}
	s.applicationPlayback = map[string]applicationPlaybackReceipt{deliveryID: {feedback: feedback, key: key, digest: digest}}
	s.applicationPlaybackMu.Unlock()
	defer func() {
		s.applicationPlaybackMu.Lock()
		delete(s.applicationPlayback, deliveryID)
		s.applicationPlaybackMu.Unlock()
	}()
	if err := s.deliverOwnerAudioEnrollmentPCM(ctx, deliveryID, pcm, sampleRate, channels); err != nil {
		return err
	}
	s.markPlaybackAudioWindow(duration, text)
	timer := time.NewTimer(duration + 5*time.Second)
	defer timer.Stop()
	for {
		select {
		case observation := <-feedback:
			switch observation.state {
			case "completed":
				return nil
			case "cancelled", "failed":
				return fmt.Errorf("device playback %s: %s", observation.state, observation.reasonCode)
			}
		case <-timer.C:
			return errors.New("device playback completion timed out")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Session) handleApplicationAnnouncementPlayback(deliveryID, state, reasonCode string) bool {
	s.applicationPlaybackMu.Lock()
	receipt, ok := s.applicationPlayback[deliveryID]
	s.applicationPlaybackMu.Unlock()
	if !ok {
		return false
	}
	if state == "started" || state == "completed" {
		// STARTED is irreversible: an HTTP retry must not replay the same audio.
		s.server.applicationAnnouncementMu.Lock()
		s.server.applicationAnnouncements[receipt.key] = receipt.digest
		s.server.applicationAnnouncementMu.Unlock()
	}
	select {
	case receipt.feedback <- ownerAudioEnrollmentPlayback{state: state, reasonCode: reasonCode}:
	default:
	}
	return true
}

func validApplicationAnnouncement(v applicationAnnouncement) bool {
	for _, value := range []string{v.EventID, v.ActivityID, v.ActivitySessionID, v.TenantID, v.ProductID, v.DeviceID, v.Instruction} {
		if strings.TrimSpace(value) == "" || len(value) > 512 {
			return false
		}
	}
	return len([]rune(v.Instruction)) <= 200 && len(v.EventID) <= 128
}

type phase6ApplicationEventProcessor interface {
	ProcessApplicationEvent(context.Context, string, string) (phase6.ProcessResult, error)
}

// Application speech must use the active device capture epoch. Epoch 1 may
// already have been retired by standby/re-wake; never revive it or bypass the
// device's idle/quiet boundary with a synthetic future epoch.
func (s *Session) applicationAnnouncementAudioEpoch() (int64, error) {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.audioEpoch <= 0 || s.staleAgentAudioEpochLocked(s.audioEpoch) {
		return 0, errors.New("application announcement requires an active audio epoch")
	}
	return s.audioEpoch, nil
}

func (s *Session) processPhase6ApplicationAnnouncement(ctx context.Context, input applicationAnnouncement) error {
	return s.processPhase6ApplicationAnnouncementAdmitted(ctx, input, nil)
}

// admitted reports only ownership of the application turn, before model/TTS
// work. Its receipt must never be interpreted as output or physical completion.
func (s *Session) processPhase6ApplicationAnnouncementAdmitted(ctx context.Context, input applicationAnnouncement, admitted func()) error {
	processor, ok := s.phase6.(phase6ApplicationEventProcessor)
	if !ok {
		return errors.New("canonical application event processor unavailable")
	}
	clientTurnID := phase6StableID("application_event_turn", s.ID, input.EventID)
	s.phase6AdmissionMu.Lock()
	if err := ctx.Err(); err != nil {
		s.phase6AdmissionMu.Unlock()
		return err
	}
	s.agentStateMu.Lock()
	if s.phase6TurnInFlight {
		s.agentStateMu.Unlock()
		s.phase6AdmissionMu.Unlock()
		return errors.New("canonical turn already in flight")
	}
	s.phase6ClientTurnID = clientTurnID
	s.phase6TurnInFlight = true
	s.phase6TurnCompleted = false
	// An application event is not a continuation of an earlier user utterance.
	// Keep physical playback fences, but do not let speech recall inherit it.
	s.phase6Recall = nil
	audioEpoch := s.audioEpoch
	s.agentStateMu.Unlock()
	if admitted != nil {
		admitted()
	}
	s.phase6AdmissionMu.Unlock()
	// Like a voice turn, success AND failure must settle the owned client turn.
	// Otherwise the next final reuses the canonical ID and fails EOU admission.
	// finishPhase6Turn also fences late completion after user supersession.
	defer s.finishPhase6Turn(phase6FinalASRInput{ClientTurnID: clientTurnID, AudioEpoch: audioEpoch})
	result, err := processor.ProcessApplicationEvent(ctx, input.EventID, input.Instruction)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !applicationEventRunAccepted(result) {
		return errors.New("application event did not reach a completed Agent run with accepted output delivery")
	}
	return nil
}

// applicationEventRunAccepted deliberately stops at the synchronous contract
// boundary. Physical playback completion is reported later by the device and is
// retained as separate evidence; waiting for it here would turn a successful
// playback into an HTTP retry. An idempotent Runtime replay may contain only the
// durable Agent terminal, because its output was already synthesized and queued.
func applicationEventRunAccepted(result phase6.ProcessResult) bool {
	if len(result.DeliveryErrors) != 0 {
		return false
	}
	agentCompleted := false
	for _, terminal := range result.AgentTerminals {
		agentCompleted = agentCompleted || terminal.Status == phase6.TerminalStatusCompleted
	}
	if !agentCompleted {
		return false
	}
	if len(result.TTSTerminals) == 0 && len(result.PlaybackTerminals) == 0 {
		return result.SurfaceRevision > 0
	}
	ttsCompleted := false
	for _, terminal := range result.TTSTerminals {
		ttsCompleted = ttsCompleted || terminal.Status == phase6.TerminalStatusCompleted
	}
	playbackAccepted := false
	for _, terminal := range result.PlaybackTerminals {
		playbackAccepted = playbackAccepted || terminal.Status == phase6.TerminalStatusAccepted || terminal.Status == phase6.TerminalStatusCompleted
	}
	return ttsCompleted && playbackAccepted
}

func (s *Server) applicationAnnouncementSession(v applicationAnnouncement) *Session {
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	var latest *Session
	for _, session := range s.sessions {
		if session == nil || session.TenantID != v.TenantID || session.ProductID != v.ProductID || session.DeviceID != v.DeviceID {
			continue
		}
		if latest == nil || session.ConnectedAt.After(latest.ConnectedAt) {
			latest = session
		}
	}
	return latest
}
