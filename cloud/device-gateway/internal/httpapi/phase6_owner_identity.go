package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/phase6"
	"google.golang.org/protobuf/proto"
)

var errPhase6OwnerEnrollment = errors.New("owner audio enrollment started")

// This preflight runs once per new audio epoch, never once per ASR sentence.
// Speech Identity owns the warmed profile cache; audio stays inside that service.
func (s *Session) preparePhase6OwnerIdentity(epoch int64) error {
	if !s.server.config.Phase6Gateway.SpeakerIdentityEnabled {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.Context, 2*time.Second)
	defer cancel()
	s.agentStateMu.Lock()
	phrase := s.phase6OwnerEnrollmentPhrase
	s.agentStateMu.Unlock()
	body, _ := json.Marshal(map[string]any{"prompt_phrase": phrase, "gateway_session_id": s.ID, "audio_epoch": epoch, "allow_enrollment": s.sessionKind == "robot-aiui"})
	req, err := s.server.ownerAudioManagementRequest(ctx, http.MethodPost, s.DeviceID, "/owner-audio-start", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("owner audio preflight: %w", err)
	}
	defer resp.Body.Close()
	var result struct {
		Status     string `json:"status"`
		Version    uint64 `json:"version"`
		Enrollment struct {
			SessionID  string `json:"session_id"`
			PromptText string `json:"prompt_text"`
			DurationMS uint32 `json:"capture_duration_ms"`
		} `json:"enrollment"`
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("owner audio preflight HTTP %d", resp.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&result); err != nil {
		return err
	}
	if s.currentAudioEpoch() != epoch {
		return errors.New("owner audio preflight superseded")
	}
	switch result.Status {
	case "READY":
		s.server.trace(s.Context, "3D_SPEAKER_TRACE owner_audio_ready", s.ID, map[string]any{"keyword": "3D_SPEAKER_TRACE", "phase": "owner_audio_ready", "owner_profile_version": result.Version, "audio_epoch": epoch})
		return nil
	case "ENROLLMENT_REQUIRED":
		e := result.Enrollment
		if e.SessionID == "" || e.PromptText == "" || e.DurationMS == 0 {
			return errors.New("invalid owner audio enrollment response")
		}
		s.handleOwnerAudioEnrollmentDirective(&agentv1.OwnerAudioEnrollmentDirective{EnrollmentSessionId: e.SessionID, PromptText: e.PromptText, CaptureDurationMs: e.DurationMS, AudioEpoch: epoch, ReasonCode: "OWNER_AUDIO_NOT_REGISTERED"})
		return errPhase6OwnerEnrollment
	default:
		return fmt.Errorf("owner audio is not ready: %s", result.Status)
	}
}

func phase6IdentityKey(e *speechidentityv1.RecognizeEvent) string {
	return fmt.Sprintf("%s:%d", e.GetUtteranceId(), e.GetRevision())
}
func (s *Session) recordPhase6SpeakerIdentity(stream *phase6SpeechIdentityStream, e *speechidentityv1.RecognizeEvent) {
	s.phase6SpeechMu.Lock()
	current := s.phase6Speech == stream
	s.phase6SpeechMu.Unlock()
	if !current || e.GetUtteranceId() == "" || e.GetRevision() == 0 {
		return
	}
	stream.identityMu.Lock()
	if stream.identityResults == nil {
		stream.identityResults = make(map[string]*speechidentityv1.RecognizeEvent)
	}
	if len(stream.identityResults) >= 128 {
		clear(stream.identityResults)
	}
	stream.identityResults[phase6IdentityKey(e)] = proto.Clone(e).(*speechidentityv1.RecognizeEvent)
	stream.identityMu.Unlock()
	s.server.trace(s.Context, "3D_SPEAKER_TRACE identity_resolved", s.ID, map[string]any{"keyword": "3D_SPEAKER_TRACE", "phase": "identity_resolved", "utterance_id": e.GetUtteranceId(), "revision": e.GetRevision(), "stream_id": stream.streamID, "speaker_summary": e.GetSpeakerSummary(), "reason": e.GetSpeakerIdentityReason()})
}

// V1 snapshots already-resolved evidence at semantic final without waiting.
// A late sidecar result must not trigger a second response or rewrite a verdict.
func (s *Session) phase6ResolvedResponseSpeaker(input *phase6FinalASRInput) string {
	if input == nil || input.SpeechIdentityFinal == nil {
		return "主人"
	}
	e := input.SpeechIdentityFinal
	if !s.server.config.Phase6Gateway.SpeakerIdentityEnabled {
		return phase6ResponseSpeaker(input)
	}
	resolution := "provided_snapshot"
	if e.GetSpeakerIdentityReason() == "SPEAKER_IDENTITY_PENDING" {
		resolution = "pending_not_ready"
		s.phase6SpeechMu.Lock()
		stream := s.phase6Speech
		s.phase6SpeechMu.Unlock()
		if stream != nil && stream.audioEpoch == input.AudioEpoch {
			stream.identityMu.Lock()
			resolved := stream.identityResults[phase6IdentityKey(e)]
			stream.identityMu.Unlock()
			if resolved != nil {
				e = resolved
				resolution = "resolved_snapshot"
			}
		}
	}
	role := phase6AggregateIdentity(e)
	label := "主人"
	if role == "NON_OWNER" {
		label = "非主人"
	}
	s.server.trace(s.Context, "3D_SPEAKER_TRACE sentence_snapshot", s.ID, map[string]any{"keyword": "3D_SPEAKER_TRACE", "phase": "sentence_snapshot", "client_turn_id": input.ClientTurnID, "utterance_id": e.GetUtteranceId(), "revision": e.GetRevision(), "resolution": resolution, "speaker_summary": role, "speaker_identity_reason": e.GetSpeakerIdentityReason(), "fast_decide_speaker": label, "unknown_owner_compatibility": role == "UNKNOWN", "wait_ms": 0})
	return label
}

func phase6SpeakerRole(role speechidentityv1.SpeakerRole) string {
	switch role {
	case speechidentityv1.SpeakerRole_SPEAKER_ROLE_OWNER:
		return "OWNER"
	case speechidentityv1.SpeakerRole_SPEAKER_ROLE_NON_OWNER:
		return "NON_OWNER"
	default:
		return "UNKNOWN"
	}
}

// Ported from V1 aggregateSentenceSpeaker: duration, then text, strict majority.
func phase6AggregateIdentity(e *speechidentityv1.RecognizeEvent) string {
	var owner, other, total int64
	add := func(role string, n int64) {
		if n <= 0 {
			return
		}
		total += n
		if role == "OWNER" {
			owner += n
		}
		if role == "NON_OWNER" {
			other += n
		}
	}
	segments := e.GetSpeakerIdentitySegments()
	for _, seg := range segments {
		add(phase6SpeakerRole(seg.GetSpeakerRole()), seg.GetEndTimeMs()-seg.GetStartTimeMs())
	}
	if total == 0 {
		for _, seg := range segments {
			add(phase6SpeakerRole(seg.GetSpeakerRole()), int64(len([]rune(strings.TrimSpace(seg.GetText())))))
		}
		if remaining := int64(len([]rune(strings.TrimSpace(e.GetText())))) - total; len(segments) > 0 && remaining > 0 {
			add("UNKNOWN", remaining)
		}
	}
	if total == 0 {
		switch strings.ToUpper(strings.TrimSpace(e.GetSpeakerSummary())) {
		case "OWNER", "主人":
			return "OWNER"
		case "NON_OWNER", "非主人":
			return "NON_OWNER"
		default:
			return "UNKNOWN"
		}
	}
	if owner*2 > total {
		return "OWNER"
	}
	if other*2 > total {
		return "NON_OWNER"
	}
	return "UNKNOWN"
}

func (s *Session) synthesizePhase6OwnerPrompt(ctx context.Context, text, id string) (*agentv1.SynthesizePromptResponse, error) {
	response := &agentv1.SynthesizePromptResponse{Encoding: "PCM_S16LE"}
	terminal, err := (phase6GRPCSynthesisPort{session: s}).Synthesize(ctx, phase6.SpeechIntent{Text: text, SynthesisID: id, DeliveryID: id, VoiceKey: s.currentSelectedTTSVoiceID()}, func(frame phase6.PCMFrame) error {
		if len(response.Pcm)+len(frame.PCM) > 4<<20 {
			return errors.New("owner prompt audio exceeds limit")
		}
		if response.SampleRateHz != 0 && (response.SampleRateHz != frame.SampleRate || response.ChannelCount != frame.Channels) {
			return errors.New("owner prompt audio format changed")
		}
		response.SampleRateHz, response.ChannelCount = frame.SampleRate, frame.Channels
		response.Pcm = append(response.Pcm, frame.PCM...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if terminal.Status != phase6.TerminalStatusCompleted {
		return nil, fmt.Errorf("owner prompt synthesis: %s", terminal.ReasonCode)
	}
	return response, nil
}
