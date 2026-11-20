package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	agentv1 "device-gateway/api/gen/agent/v1"
	affectivev1 "device-gateway/api/gen/canonical/affective/v1"
	commonv1 "device-gateway/api/gen/canonical/common/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	speechsynthesisv1 "device-gateway/api/gen/speechsynthesis/v1"
	"device-gateway/internal/attention"
	"device-gateway/internal/config"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

const phase6RuntimeWorkloadMetadataKey = "x-yxcj-workload-id"

var errPhase6RuntimeTerminalDeadLettered = errors.New("phase6 Runtime terminal dead-lettered")

type phase6CoordinatorFactory func(*Session) phase6FinalTurnCoordinator

type phase6FinalTurnCoordinator interface {
	ProcessFinalASR(context.Context, phase6FinalASRInput) (phase6.ProcessResult, error)
	CancelActive(context.Context, string) ([]phase6.TerminalRecord, error)
}

type phase6PlaybackTerminalRecorder interface {
	RecordPlaybackTerminal(context.Context, phase6PlaybackTerminalInput) (phase6.TerminalRecord, error)
}

type phase6ConnectionEpochAdvancer interface {
	AdvanceConnectionEpoch(context.Context, uint64) error
}

type phase6FinalASRInput struct {
	Attention            *attention.Manager
	AttentionKey         attention.Key
	AudioStartMS         int64
	AudioEndMS           int64
	KWSAudioEnd          int64
	RequestID            string
	ClientTurnID         string
	UtteranceID          string
	Text                 string
	AudioEpoch           int64
	Revision             uint64
	EOUReason            string
	HumanProof           humanSpeechProof
	SpeechIdentityFinal  *speechidentityv1.RecognizeEvent
	SemanticEOUAdmitted  bool
	ExplicitWakeAdmitted bool
	ReceivedAt           time.Time
	RuntimeRunID         string
	RuntimeTurnID        string
}

type phase6PlaybackTerminalInput struct {
	DeliveryID         string
	State              string
	ReasonCode         string
	OccurredAt         time.Time
	PlaybackGeneration uint64
	TTS                *agentv1.TtsText
}

type phase6SessionCoordinator struct {
	session   *Session
	terminals phase6.TerminalRepository
	surfaces  phase6.SurfaceRepository
	initErr   error
}

func (s *Session) processPhase6FinalASR(parent context.Context, input phase6FinalASRInput) bool {
	// An enabled external owner cannot fall through shadow/legacy Runtime on
	// missing readiness or errors, even before its durable outbox exists.
	uplinkOwned := s.ls26UplinkTarget() && s.server.config.LS26UplinkEnabled
	if s == nil || s.server == nil || s.phase6 == nil || !s.server.config.Phase6Gateway.Enabled() {
		return uplinkOwned
	}
	if parent == nil {
		parent = s.Context
	}
	// The streaming turn includes model/tool work and TTS; it is not one RPC.
	// Cancellation still propagates from the session/barge-in parent.
	timeout := s.server.config.Phase6Gateway.TurnTimeout
	if timeout <= 0 {
		timeout = config.DefaultPhase6TurnTimeout
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	s.phase6AdmissionMu.Lock()
	if s.debugVoiceBlocked() && input.EOUReason != "debug_text_final" {
		s.phase6AdmissionMu.Unlock()
		return true
	}
	if s.quietKWSActive() {
		s.phase6AdmissionMu.Unlock()
		return true
	}
	s.phase6SemanticEOU.mu.Lock()
	transcript := s.phase6SemanticEOU.accumulator
	stale := input.SemanticEOUAdmitted && (!s.phase6SemanticEOU.admitted || s.phase6SemanticEOU.clientTurnID != input.ClientTurnID || s.phase6SemanticEOU.latest.Revision != input.Revision)
	s.phase6SemanticEOU.mu.Unlock()
	if stale {
		s.phase6AdmissionMu.Unlock()
		return true
	}
	if s.checkPhase6InputLimit(input) {
		s.phase6AdmissionMu.Unlock()
		return true
	}
	s.agentStateMu.Lock()
	if s.phase6SuppressedClientTurnID == input.ClientTurnID || s.phase6SupersededClientTurns[input.ClientTurnID] != "" {
		s.agentStateMu.Unlock()
		s.phase6AdmissionMu.Unlock()
		return true
	}
	// A new admitted turn supersedes an optional queued quiet acknowledgement.
	s.deviceFeedbackSequence++
	s.deviceFeedbackCurrentID = ""
	s.phase6ClientTurnID = input.ClientTurnID
	s.phase6TurnCompleted = false
	s.phase6TurnInFlight = true
	s.beginPhase6RecallLocked(input, transcript, cancel)
	s.agentStateMu.Unlock()
	s.phase6AdmissionMu.Unlock()
	defer s.finishPhase6Turn(input)
	result, err := s.phase6.ProcessFinalASR(ctx, input)
	if s.server.config.Phase6Gateway.Cutover() {
		s.publishPhase6ProcessTerminal(input, result, err)
	}
	status := "COMPLETED"
	if err != nil {
		status = "FAILED"
	}
	fields := map[string]any{
		"request_id":              input.RequestID,
		"turn_id":                 input.ClientTurnID,
		"utterance_id":            input.UtteranceID,
		"audio_epoch":             input.AudioEpoch,
		"revision":                input.Revision,
		"text_sha256":             phase6TextHash(input.Text),
		"text_bytes":              len(strings.TrimSpace(input.Text)),
		"policy":                  phase6.GatewayPolicyVersion,
		"status":                  status,
		"duration_ms":             time.Since(started).Milliseconds(),
		"agent_terminals":         len(result.AgentTerminals),
		"tts_terminals":           len(result.TTSTerminals),
		"playback_terminals":      len(result.PlaybackTerminals),
		"device_effect_terminals": len(result.DeviceEffectTerminals),
		"surface_revision":        result.SurfaceRevision,
	}
	if err != nil {
		fields["error"] = err.Error()
		s.server.warn(s.Context, "device_gateway.phase6.final_asr.failed", s.ID, fields)
		// Shadow mode may continue through the legacy path for comparison. Once
		// cut over, the canonical path owns the turn even when it fails; allowing
		// the legacy path to run would duplicate one user turn across runtimes.
		return s.server.config.Phase6Gateway.Cutover() || uplinkOwned
	}
	s.server.trace(s.Context, "device_gateway.phase6.final_asr.completed", s.ID, fields)
	if !s.server.config.Phase6Gateway.Cutover() && !uplinkOwned {
		return false
	}
	return true
}

func (s *Session) finishPhase6Turn(input phase6FinalASRInput) {
	s.phase6AdmissionMu.Lock()
	current := false
	defer func() {
		s.phase6AdmissionMu.Unlock()
		// Media may have attached while this turn was still processing. Retry
		// capture recovery after releasing admission, not just at attach time.
		if current && s.Context.Err() == nil {
			if epoch, resumed := s.resumeContinuousAgentAudioAfterMediaRecovery("phase6_turn_finished"); resumed {
				s.armFollowupIdle(epoch, "phase6_turn_finished")
			} else {
				s.rearmFollowupIdleAfterWindowChange("phase6_turn_finished")
			}
		}
	}()
	s.agentStateMu.Lock()
	if s.phase6ClientTurnID != input.ClientTurnID {
		s.agentStateMu.Unlock()
		return
	}
	current = true
	s.phase6TurnInFlight = false
	s.phase6TurnCompleted = s.audioEpoch == input.AudioEpoch
	s.agentStateMu.Unlock()
}

func (s *Session) publishPhase6ProcessTerminal(input phase6FinalASRInput, result phase6.ProcessResult, processErr error) {
	if s == nil {
		return
	}
	payload := phase6ProcessTerminalPayload(s.TraceID, input, result, processErr)
	s.writeDevConsoleRuntimeEvent("terminal", payload)
	s.writeDevConsoleRuntimeEvent("turn_settled", payload)
}

func phase6ProcessTerminalPayload(sessionTraceID string, input phase6FinalASRInput, result phase6.ProcessResult, processErr error) map[string]any {
	status := phase6.TerminalStatusSkipped
	reasonCode := "speech_not_admitted"
	traceID := strings.TrimSpace(sessionTraceID)
	runID := firstNonEmpty(strings.TrimSpace(result.TypedTurn.RunID), strings.TrimSpace(input.RuntimeRunID))
	turnID := firstNonEmpty(strings.TrimSpace(result.TypedTurn.TurnID), strings.TrimSpace(input.RuntimeTurnID), strings.TrimSpace(input.ClientTurnID))
	if processErr != nil {
		status = phase6.TerminalStatusFailed
		reasonCode = "phase6_process_failed"
		if errors.Is(processErr, context.DeadlineExceeded) {
			status = phase6.TerminalStatusTimedOut
			reasonCode = "phase6_process_timed_out"
		} else if errors.Is(processErr, context.Canceled) {
			status = phase6.TerminalStatusCancelled
			reasonCode = "phase6_process_cancelled"
		}
	}
	if len(result.AgentTerminals) > 0 {
		terminal := result.AgentTerminals[len(result.AgentTerminals)-1]
		status = terminal.Status
		reasonCode = firstNonEmpty(strings.TrimSpace(terminal.ReasonCode), reasonCode)
		traceID = firstNonEmpty(strings.TrimSpace(terminal.TraceID), traceID)
		runID = firstNonEmpty(strings.TrimSpace(terminal.RunID), runID)
		turnID = firstNonEmpty(strings.TrimSpace(terminal.TurnID), turnID)
		if !phase6.IsFinalStatus(status) {
			status = phase6.TerminalStatusUnevaluable
			reasonCode = "missing_final_agent_terminal"
		}
	} else if processErr == nil && strings.TrimSpace(result.TypedTurn.FinalTurnID) != "" {
		status = phase6.TerminalStatusUnevaluable
		reasonCode = "missing_agent_terminal"
	}

	payload := map[string]any{
		"trace_id":                traceID,
		"run_id":                  runID,
		"turn_id":                 turnID,
		"status":                  string(status),
		"reason_code":             reasonCode,
		"agent_terminals":         len(result.AgentTerminals),
		"tts_terminals":           len(result.TTSTerminals),
		"playback_terminals":      len(result.PlaybackTerminals),
		"device_effect_terminals": len(result.DeviceEffectTerminals),
		"surface_revision":        result.SurfaceRevision,
	}
	if processErr != nil {
		payload["error"] = processErr.Error()
	}
	return payload
}

func (s *Session) markPhase6FinalSubmitted(clientTurnID string) {
	if s == nil {
		return
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.agentTurnID != strings.TrimSpace(clientTurnID) {
		return
	}
	s.agentTurnLastFinalAt = time.Now()
	s.agentTurnAdmitted = true
}

func (s *Session) cancelPhase6Active(reason string) {
	if s == nil || s.phase6 == nil || s.server == nil || !s.server.config.Phase6Gateway.Enabled() {
		return
	}
	timeout := s.server.config.Phase6Gateway.RequestTimeout
	if timeout <= 0 {
		timeout = config.DefaultPhase6RequestTimeout
	}
	ctx, cancel := context.WithTimeout(s.Context, timeout)
	defer cancel()
	started := time.Now()
	terminals, err := s.phase6.CancelActive(ctx, reason)
	fields := map[string]any{
		"reason":         strings.TrimSpace(reason),
		"status":         string(phase6.TerminalStatusCancelled),
		"terminal_count": len(terminals),
		"policy":         phase6.GatewayPolicyVersion,
		"duration_ms":    time.Since(started).Milliseconds(),
	}
	if err != nil {
		fields["error"] = err.Error()
		s.server.warn(s.Context, "device_gateway.phase6.cancel.failed", s.ID, fields)
		return
	}
	s.server.trace(s.Context, "device_gateway.phase6.cancel.completed", s.ID, fields)
}

func (s *Session) recordPhase6PlaybackTerminal(action robot.AIUIAction, tts *agentv1.TtsText, occurredAt time.Time) {
	if s == nil || s.phase6 == nil || s.server == nil || !s.server.config.Phase6Gateway.Enabled() || tts == nil {
		return
	}
	recorder, ok := s.phase6.(phase6PlaybackTerminalRecorder)
	if !ok {
		return
	}
	if _, terminal := phase6PlaybackStatus(action.State); !terminal {
		return
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now()
	}
	timeout := s.server.config.Phase6Gateway.RequestTimeout
	if timeout <= 0 {
		timeout = config.DefaultPhase6RequestTimeout
	}
	ctx, cancel := context.WithTimeout(s.Context, timeout)
	defer cancel()
	if _, err := recorder.RecordPlaybackTerminal(ctx, phase6PlaybackTerminalInput{
		DeliveryID:         strings.TrimSpace(action.DeliveryID),
		State:              strings.TrimSpace(action.State),
		ReasonCode:         strings.TrimSpace(action.ReasonCode),
		OccurredAt:         occurredAt,
		PlaybackGeneration: action.PlaybackGeneration,
		TTS:                tts,
	}); err != nil {
		s.server.warn(s.Context, "device_gateway.phase6.playback_terminal.failed", s.ID, map[string]any{
			"delivery_id": action.DeliveryID, "state": action.State, "error": err.Error(),
			"policy": phase6.GatewayPolicyVersion,
		})
	}
}

func newPhase6SessionCoordinator(session *Session) phase6FinalTurnCoordinator {
	var terminals phase6.TerminalRepository
	var surfaces phase6.SurfaceRepository
	if session != nil && session.server != nil && session.server.phase6Store != nil {
		terminals = session.server.phase6Store
		surfaces = session.server.phase6Store
	}
	coordinator := &phase6SessionCoordinator{
		session:   session,
		terminals: terminals,
		surfaces:  surfaces,
	}
	if terminals != nil && session != nil {
		ctx, cancel := context.WithTimeout(context.Background(), config.DefaultPhase6RequestTimeout)
		coordinator.initErr = coordinator.AdvanceConnectionEpoch(ctx, phase6SessionConnectionEpoch(session))
		cancel()
	}
	return coordinator
}

func (c *phase6SessionCoordinator) AdvanceConnectionEpoch(ctx context.Context, epoch uint64) error {
	if c == nil || c.session == nil || epoch == 0 {
		return phase6.ErrInvalidScope
	}
	if c.terminals == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return c.terminals.SetConnectionEpoch(ctx, c.session.ID, epoch)
}

func (s *Session) advancePhase6ConnectionEpoch(epoch uint64) error {
	if s == nil || epoch == 0 {
		return phase6.ErrInvalidScope
	}
	advancer, ok := s.phase6.(phase6ConnectionEpochAdvancer)
	if !ok {
		return nil
	}
	timeout := config.DefaultPhase6RequestTimeout
	if s.server != nil && s.server.config.Phase6Gateway.RequestTimeout > 0 {
		timeout = s.server.config.Phase6Gateway.RequestTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return advancer.AdvanceConnectionEpoch(ctx, epoch)
}

func (c *phase6SessionCoordinator) ProcessFinalASR(ctx context.Context, input phase6FinalASRInput) (phase6.ProcessResult, error) {
	if c == nil || c.session == nil || c.session.server == nil {
		return phase6.ProcessResult{}, phase6.ErrMissingPort
	}
	if c.terminals == nil || c.surfaces == nil {
		if c.session.server.phase6InitErr != nil {
			return phase6.ProcessResult{}, c.session.server.phase6InitErr
		}
		return phase6.ProcessResult{}, phase6.ErrMissingPort
	}
	if c.initErr != nil {
		return phase6.ProcessResult{}, c.initErr
	}
	if ctx == nil {
		ctx = context.Background()
	}
	audioEpoch := uint64(input.AudioEpoch)
	if audioEpoch == 0 {
		audioEpoch = 1
	}
	started := time.Now().UTC()
	scope := c.scope(input, audioEpoch)
	coordinator := c.coordinator(phase6FinalASRAdmission{
		session: c.session,
		scope:   scope,
		input:   input,
	})
	return coordinator.ProcessPCM(ctx, phase6.ProcessPCMRequest{
		Scope:         scope,
		AudioEpoch:    audioEpoch,
		StartedUnixMS: started.UnixMilli(),
	})
}

func (c *phase6SessionCoordinator) ProcessApplicationEvent(ctx context.Context, eventID, instruction string) (phase6.ProcessResult, error) {
	if c == nil || c.session == nil || c.session.server == nil || c.terminals == nil || c.surfaces == nil {
		return phase6.ProcessResult{}, phase6.ErrMissingPort
	}
	if c.initErr != nil {
		return phase6.ProcessResult{}, c.initErr
	}
	eventID = strings.TrimSpace(eventID)
	instruction = strings.TrimSpace(instruction)
	if eventID == "" || instruction == "" {
		return phase6.ProcessResult{}, phase6.ErrInvalidScope
	}
	audioEpoch, err := c.session.applicationAnnouncementAudioEpoch()
	if err != nil {
		return phase6.ProcessResult{}, err
	}
	input := phase6FinalASRInput{
		RequestID:    phase6StableID("application_event_request", c.session.ID, eventID),
		ClientTurnID: phase6StableID("application_event_turn", c.session.ID, eventID),
		UtteranceID:  phase6StableID("application_event", c.session.ID, eventID),
		Text:         instruction,
		AudioEpoch:   audioEpoch,
		Revision:     1,
		EOUReason:    "trusted_application_event",
		ReceivedAt:   time.Now().UTC(),
	}
	scope := c.scope(input, 1)
	scope.IdempotencyKey = phase6StableID("application_event", c.session.ID, eventID)
	coordinator := c.coordinator(phase6ApplicationEventAdmission{scope: scope, input: input})
	return coordinator.ProcessPCM(ctx, phase6.ProcessPCMRequest{Scope: scope, AudioEpoch: uint64(audioEpoch), StartedUnixMS: input.ReceivedAt.UnixMilli()})
}

func (c *phase6SessionCoordinator) CancelActive(ctx context.Context, reason string) ([]phase6.TerminalRecord, error) {
	return c.capturePhase6Cancellation(reason)(ctx)
}

// Capture ownership before replacement; background cancellation must never
// read the new turn's session fields.
func (c *phase6SessionCoordinator) capturePhase6Cancellation(reason string) func(context.Context) ([]phase6.TerminalRecord, error) {
	if c == nil || c.session == nil {
		return func(context.Context) ([]phase6.TerminalRecord, error) { return nil, phase6.ErrMissingPort }
	}
	c.session.agentStateMu.Lock()
	defer c.session.agentStateMu.Unlock()
	return c.capturePhase6CancellationLocked(reason)
}

func (c *phase6SessionCoordinator) capturePhase6CancellationLocked(reason string) func(context.Context) ([]phase6.TerminalRecord, error) {
	if c == nil || c.session == nil || c.session.server == nil {
		return func(context.Context) ([]phase6.TerminalRecord, error) { return nil, phase6.ErrMissingPort }
	}
	clientTurnID := c.session.agentTurnID
	audioEpoch := c.session.audioEpoch
	revision := c.session.agentRevision
	runID := c.session.agentRunID
	turnID := clientTurnID
	generation := c.session.playbackGeneration
	runtimeGeneration := firstNonZeroUint64(c.session.agentTurnRuntimeGeneration, c.session.agentGeneration)
	deliveryID := ""
	if c.session.activePCMStream != nil {
		deliveryID = c.session.activePCMStream.deliveryID
	}
	if clientTurnID == "" {
		return func(context.Context) ([]phase6.TerminalRecord, error) { return nil, nil }
	}
	if generation == 0 {
		generation = 1
	}
	if audioEpoch <= 0 {
		audioEpoch = 1
	}
	input := phase6FinalASRInput{
		RequestID:     newID("phase6_cancel"),
		ClientTurnID:  clientTurnID,
		UtteranceID:   firstNonEmpty(clientTurnID, "unknown"),
		Text:          "cancelled",
		AudioEpoch:    audioEpoch,
		Revision:      firstNonZeroUint64(revision, 1),
		EOUReason:     "cancelled_by_gateway",
		RuntimeRunID:  runID,
		RuntimeTurnID: turnID,
	}
	scope := c.scope(input, uint64(audioEpoch))
	coordinator := c.coordinator(phase6FinalASRAdmission{session: c.session, scope: scope, input: input})
	request := phase6.CancelRequest{
		Scope:             scope,
		DeliveryID:        deliveryID,
		Generation:        generation,
		RuntimeGeneration: runtimeGeneration,
		ReasonCode:        firstNonEmpty(strings.TrimSpace(reason), "cancelled_by_gateway"),
	}
	return func(ctx context.Context) ([]phase6.TerminalRecord, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		return coordinator.Cancel(ctx, request)
	}
}

func (c *phase6SessionCoordinator) RecordPlaybackTerminal(ctx context.Context, input phase6PlaybackTerminalInput) (phase6.TerminalRecord, error) {
	if c == nil || c.session == nil || c.session.server == nil || input.TTS == nil || input.TTS.GetExecution() == nil {
		return phase6.TerminalRecord{}, phase6.ErrMissingPort
	}
	status, ok := phase6PlaybackStatus(input.State)
	if !ok {
		return phase6.TerminalRecord{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	connectionEpoch := phase6SessionConnectionEpoch(c.session)
	execution := input.TTS.GetExecution()
	occurredAt := input.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}
	scope := phase6.Scope{
		RequestID:         newID("phase6_playback_terminal"),
		TraceID:           firstNonEmpty(c.session.TraceID, phase6StableID("trace", c.session.ID)),
		TenantID:          c.session.TenantID,
		SubjectID:         firstNonEmpty(c.session.RobotDeviceID, c.session.DeviceID),
		DeviceID:          c.session.DeviceID,
		SessionID:         c.session.ID,
		RunID:             execution.GetRunId(),
		TurnID:            firstNonEmpty(execution.GetTurnId(), c.session.agentTurnID),
		ClientTurnID:      firstNonEmpty(execution.GetTurnId(), c.session.agentTurnID),
		SurfaceID:         phase6StableID("surface", c.session.ID),
		GatewayInstanceID: c.gatewayInstanceID(),
		ContractVersion:   phase6.GatewayPolicyVersion,
		IdempotencyKey: phase6StableID(
			"phase6_playback_terminal",
			c.session.ID, input.DeliveryID, input.State, input.PlaybackGeneration,
		),
		ConnectionEpoch: connectionEpoch,
	}
	terminal := phase6.TerminalRecord{
		Kind:              phase6.TerminalKindPlayback,
		Status:            status,
		ReasonCode:        firstNonEmpty(strings.TrimSpace(input.ReasonCode), "device_playback_"+strings.ToLower(string(status))),
		ActionID:          "playback",
		OutputID:          input.TTS.GetOutputId(),
		OutputSegmentID:   input.TTS.GetOutputId(),
		UtteranceID:       input.TTS.GetUtteranceId(),
		DeliveryID:        input.DeliveryID,
		SynthesisID:       input.DeliveryID,
		PlaybackID:        phase6StableID("playback", c.session.ID, input.DeliveryID, input.PlaybackGeneration),
		Generation:        firstNonZeroUint64(execution.GetGeneration(), input.PlaybackGeneration, 1),
		AudioEpoch:        uint64(input.TTS.GetAudioEpoch()),
		StartedUnixMS:     occurredAt.UnixMilli(),
		CompletedUnixMS:   occurredAt.UnixMilli(),
		DurationMS:        0,
		ConnectionEpoch:   connectionEpoch,
		PolicyVersion:     phase6.GatewayPolicyVersion,
		GatewayInstanceID: c.gatewayInstanceID(),
	}.WithScope(scope)
	accepted, found, lookupErr := c.terminals.FindTerminal(ctx, phase6.TerminalLookup{
		Kind: phase6.TerminalKindPlayback, SessionID: c.session.ID,
		DeliveryID: input.DeliveryID, Generation: terminal.Generation,
	})
	if lookupErr != nil {
		return phase6.TerminalRecord{}, lookupErr
	}
	if found {
		terminal.RequestID = accepted.RequestID
		terminal.TraceID = accepted.TraceID
		terminal.RunID = accepted.RunID
		terminal.TurnID = accepted.TurnID
		terminal.OutputID = accepted.OutputID
		terminal.OutputSegmentID = accepted.OutputSegmentID
		terminal.StartedUnixMS = accepted.StartedUnixMS
		terminal.DurationMS = occurredAt.Sub(time.UnixMilli(accepted.StartedUnixMS)).Milliseconds()
		terminal.IdempotencyKey = accepted.IdempotencyKey
		terminal.PlaybackID = accepted.PlaybackID
		terminal.ConnectionEpoch = accepted.ConnectionEpoch
		terminal.ConnectionEpochToken = accepted.ConnectionEpochToken
		terminal.GatewayInstanceID = accepted.GatewayInstanceID
	} else {
		return phase6.TerminalRecord{}, fmt.Errorf("%w: playback terminal has no accepted delivery %s", phase6.ErrInvalidScope, input.DeliveryID)
	}
	recorded, _, err := c.terminals.Record(ctx, terminal)
	if err != nil && (errors.Is(err, phase6.ErrTerminalAlreadyFinal) || errors.Is(err, phase6.ErrStaleConnectionEpoch)) {
		c.session.server.warn(ctx, "device_gateway.phase6.playback_terminal.late_isolated", c.session.ID, map[string]any{
			"delivery_id": input.DeliveryID, "status": string(status), "reason_code": terminal.ReasonCode,
			"terminal_connection_epoch": terminal.ConnectionEpoch,
			"current_connection_epoch":  connectionEpoch,
			"policy":                    phase6.GatewayPolicyVersion,
		})
		return terminal, nil
	}
	if err != nil {
		return phase6.TerminalRecord{}, err
	}
	c.session.server.trace(ctx, "device_gateway.phase6.playback_terminal.recorded", c.session.ID, map[string]any{
		"delivery_id": input.DeliveryID, "status": string(recorded.Status), "reason_code": recorded.ReasonCode,
		"connection_epoch": connectionEpoch, "policy": phase6.GatewayPolicyVersion,
	})
	if err := submitPhase6PlaybackTerminalToRuntime(ctx, c.session, recorded); err != nil {
		return recorded, err
	}
	return recorded, nil
}

func (c *phase6SessionCoordinator) coordinator(speech phase6.SpeechIdentityPort) *phase6.Coordinator {
	var input *phase6FinalASRInput
	if admission, ok := speech.(phase6FinalASRAdmission); ok {
		copy := admission.input
		input = &copy
	}
	return phase6.NewCoordinator(phase6.Coordinator{
		Speech:        speech,
		Runtime:       ls26OwnerRuntime{base: phase6CanonicalRuntimePort{session: c.session, surfaces: c.surfaces, responseInput: input}},
		Synthesis:     phase6GRPCSynthesisPort{session: c.session},
		Playback:      phase6SessionPlaybackPort{session: c.session},
		Capabilities:  phase6SessionCapabilities{session: c.session},
		Adapter:       phase6SessionProductAdapter{session: c.session, terminals: c.terminals},
		DeviceEffects: phase6RuntimeDeviceEffectTerminalPort{session: c.session},
		Terminals:     c.terminals,
		Surfaces:      c.surfaces,
		SurfaceOutput: phase6SessionSurfaceOutput{session: c.session},
		Logger:        phase6SessionLogger{session: c.session},
	})
}

type phase6SessionSurfaceOutput struct {
	session *Session
}

func (p phase6SessionSurfaceOutput) Deliver(_ context.Context, surface phase6.SurfaceEvent) error {
	if p.session == nil {
		return nil
	}
	p.session.writeDevConsoleRuntimeEvent("surface_event", phase6SurfaceEventPayload(surface))
	if surface.Type != phase6.SurfaceEventOutput || strings.TrimSpace(surface.Text) == "" {
		return nil
	}
	lane := "MAIN"
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(surface.OutputSegmentID)), "quick:") {
		lane = "QUICK"
	}
	p.session.writeDevConsoleRuntimeEvent("output_delta", map[string]any{
		"event_id":          surface.SurfaceEventID,
		"run_id":            surface.RunID,
		"turn_id":           surface.TurnID,
		"output_id":         surface.OutputID,
		"output_segment_id": surface.OutputSegmentID,
		"lane":              lane,
		"delta_seq":         surface.SegmentRevision,
		"surface_revision":  surface.Revision,
		"operation":         surface.Operation,
		"text":              surface.Text,
		"is_final":          false,
	})
	// iToy's conversation UI consumes the stable agent_reply projection and
	// merges repeated events by run_id. Phase 6 owns text through SurfaceEvent,
	// so mirror every persisted output update into that existing browser
	// contract instead of leaving the UI with audio-only replies.
	if p.session.sessionKind == itoyPreviewSessionKind {
		p.session.writeDevConsoleRuntimeEvent("agent_reply", map[string]any{
			"event_id":          surface.SurfaceEventID,
			"run_id":            surface.RunID,
			"turn_id":           surface.TurnID,
			"output_id":         surface.OutputID,
			"output_segment_id": surface.OutputSegmentID,
			"surface_revision":  surface.Revision,
			"operation":         surface.Operation,
			"text":              surface.Text,
		})
	}
	return nil
}

func phase6SurfaceEventPayload(surface phase6.SurfaceEvent) map[string]any {
	payload := map[string]any{
		"version":           surface.Version,
		"event_id":          surface.SurfaceEventID,
		"surface_event_id":  surface.SurfaceEventID,
		"surface_id":        surface.SurfaceID,
		"surface_kind":      surface.SurfaceKind,
		"event_type":        string(surface.Type),
		"operation":         surface.Operation,
		"request_id":        surface.RequestID,
		"trace_id":          surface.TraceID,
		"device_id":         surface.DeviceID,
		"session_id":        surface.SessionID,
		"run_id":            surface.RunID,
		"turn_id":           surface.TurnID,
		"output_id":         surface.OutputID,
		"output_segment_id": surface.OutputSegmentID,
		"segment_revision":  surface.SegmentRevision,
		"surface_revision":  surface.Revision,
		"model_visible":     surface.ModelVisible,
		"user_visible":      surface.UserVisible,
		"occurred_unix_ms":  surface.CreatedUnixMS,
	}
	if strings.TrimSpace(surface.Text) != "" {
		payload["text"] = surface.Text
		payload["text_sha256"] = surface.TextSHA256
	}
	if presentation := surface.Presentation; presentation != nil {
		payload["presentation_intent"] = map[string]any{
			"intent_id":           presentation.IntentID,
			"screen_expression":   presentation.ScreenExpression,
			"voice_style":         presentation.VoiceStyle,
			"motion_cue":          presentation.MotionCue,
			"device_effect":       presentation.DeviceEffect,
			"confidence":          presentation.Confidence,
			"valid_until_unix_ms": presentation.ValidUntilUnixMS,
			"policy_version":      presentation.PolicyVersion,
			"source_output_id":    presentation.SourceOutputID,
			"source_segment_id":   presentation.SourceSegmentID,
		}
	}
	return payload
}

type phase6RuntimeDeviceEffectTerminalPort struct {
	session *Session
}

func (p phase6RuntimeDeviceEffectTerminalPort) SubmitDeviceEffectTerminal(ctx context.Context, terminal phase6.TerminalRecord) error {
	return submitPhase6DeviceEffectTerminalToRuntime(ctx, p.session, terminal)
}

func (c *phase6SessionCoordinator) scope(input phase6FinalASRInput, audioEpoch uint64) phase6.Scope {
	session := c.session
	traceID := firstNonEmpty(session.TraceID, phase6StableID("trace", session.ID))
	requestID := firstNonEmpty(strings.TrimSpace(input.RequestID), phase6StableID("request", session.ID, input.UtteranceID, input.Revision))
	clientTurnID := firstNonEmpty(strings.TrimSpace(input.ClientTurnID), phase6StableID("turn", session.ID, input.UtteranceID, input.Revision))
	runID := firstNonEmpty(strings.TrimSpace(input.RuntimeRunID), phase6StableID("run", session.ID, clientTurnID, audioEpoch))
	turnID := firstNonEmpty(strings.TrimSpace(input.RuntimeTurnID), clientTurnID)
	return phase6.Scope{
		RequestID:         requestID,
		TraceID:           traceID,
		TenantID:          session.TenantID,
		SubjectID:         firstNonEmpty(session.RobotDeviceID, session.DeviceID),
		DeviceID:          session.DeviceID,
		SessionID:         session.ID,
		RunID:             runID,
		TurnID:            turnID,
		ConversationID:    phase6LogicalConversationID(session),
		ClientTurnID:      clientTurnID,
		SurfaceID:         phase6StableID("surface", session.ID),
		GatewayInstanceID: c.gatewayInstanceID(),
		ContractVersion:   phase6.GatewayPolicyVersion,
		Locale:            "zh-CN",
		IdempotencyKey: phase6StableID(
			"phase6_turn",
			session.ID, audioEpoch, input.Revision, input.UtteranceID, phase6TextHash(input.Text),
		),
		ConnectionEpoch: phase6SessionConnectionEpoch(session),
	}
}

// phase6LogicalConversationID separates durable conversation continuity from
// the WebSocket session used for transport fencing. Device bindings are the
// strongest stable subject available in the current gateway authentication
// contract; AgentID keeps independently configured personas isolated.
func phase6LogicalConversationID(session *Session) string {
	if session == nil {
		return ""
	}
	deviceID := strings.TrimSpace(session.DeviceID)
	if deviceID == "" {
		return strings.TrimSpace(session.ID)
	}
	return phase6StableID(
		"conversation",
		strings.TrimSpace(session.TenantID),
		deviceID,
		firstNonEmpty(strings.TrimSpace(session.AgentID), config.DefaultAgentID),
	)
}

func (c *phase6SessionCoordinator) gatewayInstanceID() string {
	if c == nil || c.session == nil || c.session.server == nil {
		return "device-gateway"
	}
	return firstNonEmpty(strings.TrimSpace(c.session.server.config.Phase6Gateway.GatewayInstanceID), "device-gateway")
}

type phase6FinalASRAdmission struct {
	session *Session
	scope   phase6.Scope
	input   phase6FinalASRInput
}

type phase6ApplicationEventAdmission struct {
	scope phase6.Scope
	input phase6FinalASRInput
}

func (a phase6ApplicationEventAdmission) FinalTurn(_ context.Context, request phase6.SpeechRequest) (phase6.FinalTurn, error) {
	if a.input.AudioEpoch <= 0 || request.AudioEpoch != uint64(a.input.AudioEpoch) {
		return phase6.FinalTurn{}, phase6.ErrInvalidScope
	}
	text := strings.TrimSpace(a.input.Text)
	return phase6.FinalTurn{
		Scope:          a.scope,
		AudioEpoch:     request.AudioEpoch,
		Revision:       1,
		UtteranceID:    a.input.UtteranceID,
		TranscriptID:   phase6StableID("application_event_transcript", a.scope.SessionID, a.input.UtteranceID),
		Text:           text,
		Modality:       phase6.RuntimeInputModalityEvent,
		ContentSHA256:  phase6TextHash(text),
		EOUReason:      "trusted_application_event",
		ShouldSubmit:   true,
		PolicyVersion:  phase6.GatewayPolicyVersion,
		Capability:     request.Capability,
		IdempotencyKey: a.scope.IdempotencyKey,
	}, nil
}

func (a phase6FinalASRAdmission) FinalTurn(ctx context.Context, request phase6.SpeechRequest) (phase6.FinalTurn, error) {
	if a.input.SpeechIdentityFinal != nil {
		turn := phase6FinalTurnFromSpeechEvent(request, a.input.SpeechIdentityFinal)
		if a.input.SemanticEOUAdmitted {
			// Preserve provider identity evidence, but send the actual admitted
			// semantic snapshot, not the last raw endpoint that fed the accumulator.
			turn.Text = a.input.Text
			turn.ContentSHA256 = phase6TextHash(turn.Text)
			turn.Revision = a.input.Revision
			turn.ShouldSubmit = true
			turn.EOUReason = a.input.EOUReason
		}
		return turn, nil
	}
	if a.session != nil && a.session.server != nil &&
		strings.TrimSpace(a.session.server.config.Phase6Gateway.SpeechIdentityAddress) != "" &&
		len(request.Frames) > 0 {
		return phase6GRPCSpeechIdentityPort{session: a.session}.FinalTurn(ctx, request)
	}
	text := strings.TrimSpace(a.input.Text)
	audioEpoch := request.AudioEpoch
	if audioEpoch == 0 && a.input.AudioEpoch > 0 {
		audioEpoch = uint64(a.input.AudioEpoch)
	}
	revision := firstNonZeroUint64(a.input.Revision, 1)
	utteranceID := firstNonEmpty(strings.TrimSpace(a.input.UtteranceID), phase6StableID("utterance", request.Scope.SessionID, audioEpoch, revision))
	eouReason := firstNonEmpty(strings.TrimSpace(a.input.EOUReason), "final_asr_eou_admitted")
	voice := phase6.VoiceIdentity{
		Decision:    "accepted",
		Confidence:  1,
		EvidenceSHA: phase6HumanProofHash(a.input.HumanProof),
	}
	turn := phase6.FinalTurn{
		Scope:                 request.Scope,
		AudioEpoch:            audioEpoch,
		Revision:              revision,
		UtteranceID:           utteranceID,
		TranscriptID:          phase6StableID("transcript", request.Scope.SessionID, audioEpoch, utteranceID, revision),
		Text:                  text,
		ContentSHA256:         phase6TextHash(text),
		EOUReason:             eouReason,
		ASRModelVersion:       "gateway_existing_asr",
		SpeechIdentityVersion: "device-gateway.existing-asr.v1",
		VoiceIdentity:         voice,
		ShouldSubmit:          true,
		PolicyVersion:         phase6.GatewayPolicyVersion,
		Capability:            request.Capability,
		IdempotencyKey:        request.Scope.IdempotencyKey,
	}
	if a.session == nil || a.session.server == nil {
		return turn, nil
	}
	a.session.server.warn(ctx, "device_gateway.phase6.speech_identity.final_from_existing_asr", a.session.ID, map[string]any{
		"reason": "no_pcm_frames_for_speech_identity_stream", "status": string(phase6.TerminalStatusUnevaluable),
		"audio_epoch": audioEpoch, "revision": revision, "text_sha256": turn.ContentSHA256,
		"policy": phase6.GatewayPolicyVersion,
	})
	return turn, nil
}

type phase6GRPCSpeechIdentityPort struct {
	session *Session
}

func (p phase6GRPCSpeechIdentityPort) FinalTurn(ctx context.Context, request phase6.SpeechRequest) (phase6.FinalTurn, error) {
	if p.session == nil || p.session.server == nil {
		return phase6.FinalTurn{}, phase6.ErrMissingPort
	}
	address := strings.TrimSpace(p.session.server.config.Phase6Gateway.SpeechIdentityAddress)
	if address == "" {
		return phase6.FinalTurn{}, phase6.ErrMissingPort
	}
	timeout := p.session.server.config.Phase6Gateway.RequestTimeout
	if timeout <= 0 {
		timeout = config.DefaultPhase6RequestTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := phase6DependencyClientConn(address, p.session.server.config.Phase6Gateway.SpeechIdentitySecurity)
	if err != nil {
		return phase6.FinalTurn{}, fmt.Errorf("create Speech Identity gRPC client: %w", err)
	}
	defer conn.Close()
	stream, err := speechidentityv1.NewRealtimeSpeechServiceClient(conn).Recognize(ctx)
	if err != nil {
		return phase6.FinalTurn{}, fmt.Errorf("open Speech Identity Recognize stream: %w", err)
	}
	streamID := phase6StableID("speech_stream", request.Scope.SessionID, request.AudioEpoch, request.Scope.ConnectionEpoch)
	if err := phase6SendSpeechIdentityRequest(stream, &speechidentityv1.RecognizeRequest{Payload: &speechidentityv1.RecognizeRequest_Start{Start: &speechidentityv1.Start{
		SessionId: request.Scope.SessionID, DeviceId: request.Scope.DeviceID, StreamId: streamID,
		TraceId: request.Scope.TraceID, Codec: "pcm_s16le", SampleRate: 16000, Channels: 1,
		EnableVoiceprint: p.session.voiceprintEnabledForSession(), MaxSentenceSilenceMs: 1200,
	}}}); err != nil {
		return phase6.FinalTurn{}, fmt.Errorf("send Speech Identity start: %w", err)
	}
	for index, frame := range request.Frames {
		if len(frame.PCM) == 0 {
			continue
		}
		seq := frame.Seq
		if seq == 0 {
			seq = uint64(index + 1)
		}
		capturedAt := frame.CapturedUnixMS
		if capturedAt == 0 {
			capturedAt = time.Now().UTC().UnixMilli()
		}
		if err := phase6SendSpeechIdentityRequest(stream, &speechidentityv1.RecognizeRequest{Payload: &speechidentityv1.RecognizeRequest_Audio{Audio: &speechidentityv1.AudioFrame{
			Sequence: seq, CapturedAtMs: capturedAt, Pcm: append([]byte(nil), frame.PCM...),
		}}}); err != nil {
			return phase6.FinalTurn{}, fmt.Errorf("send Speech Identity audio: %w", err)
		}
	}
	if err := phase6SendSpeechIdentityRequest(stream, &speechidentityv1.RecognizeRequest{Payload: &speechidentityv1.RecognizeRequest_Control{Control: &speechidentityv1.Control{Type: "stop"}}}); err != nil {
		return phase6.FinalTurn{}, fmt.Errorf("send Speech Identity stop: %w", err)
	}
	if err := stream.CloseSend(); err != nil {
		return phase6.FinalTurn{}, fmt.Errorf("close Speech Identity send stream: %w", err)
	}
	var lastFinal *speechidentityv1.RecognizeEvent
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return phase6.FinalTurn{}, fmt.Errorf("receive Speech Identity event: %w", err)
		}
		if phase6SpeechIdentityCommitted(event) && strings.TrimSpace(event.GetText()) != "" {
			lastFinal = event
			if event.GetShouldSubmit() {
				break
			}
		}
		if event.GetType() == "completed" {
			break
		}
	}
	if lastFinal == nil {
		return phase6.FinalTurn{Scope: request.Scope, AudioEpoch: request.AudioEpoch, ShouldSubmit: false, Capability: request.Capability}, nil
	}
	return phase6FinalTurnFromSpeechEvent(request, lastFinal), nil
}

func phase6SpeechIdentityCommitted(event *speechidentityv1.RecognizeEvent) bool {
	if event == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(event.GetType())) {
	case "utterance_committed", "final":
		return true
	default:
		return false
	}
}

func phase6SendSpeechIdentityRequest(
	stream speechidentityv1.RealtimeSpeechService_RecognizeClient,
	request *speechidentityv1.RecognizeRequest,
) error {
	err := stream.Send(request)
	if !errors.Is(err, io.EOF) {
		return err
	}
	// A failed bidirectional stream can surface as EOF on Send. Recv carries
	// the authoritative gRPC status and the upstream provider failure reason.
	_, receiveErr := stream.Recv()
	if receiveErr != nil && !errors.Is(receiveErr, io.EOF) {
		return receiveErr
	}
	return err
}

type phase6CanonicalRuntimePort struct {
	responseInput *phase6FinalASRInput
	session       *Session
	surfaces      phase6.SurfaceRepository
}

func (p phase6CanonicalRuntimePort) CancelRuntimeTurn(ctx context.Context, request phase6.CancelRequest) error {
	if p.session == nil || p.session.server == nil {
		return phase6.ErrMissingPort
	}
	key := phase6RuntimeCancelKey{runID: request.Scope.RunID, generation: request.RuntimeGeneration}
	return p.session.phase6RuntimeCancellations.cancel(ctx, key, func() error {
		return p.sendRuntimeCancellation(ctx, request)
	})
}

func (p phase6CanonicalRuntimePort) sendRuntimeCancellation(ctx context.Context, request phase6.CancelRequest) error {
	address := strings.TrimSpace(p.session.server.config.AgentRuntime.Address)
	if address == "" {
		return errors.New("canonical Runtime gRPC endpoint unconfigured")
	}
	ctx = phase6RuntimeOutgoingContext(ctx, p.session.server.config.AgentRuntime.WorkloadID)
	conn, err := phase6RuntimeClientConn(address, p.session.server.config.AgentRuntime)
	if err != nil {
		return err
	}
	defer conn.Close()
	response, err := gatewayv1.NewGatewayRuntimeServiceClient(conn).CancelRuntimeTurn(ctx, &gatewayv1.CancelRuntimeTurnRequest{
		Context: phase6RequestContextPB(request.Scope, p.session.server.config.AgentRuntime.WorkloadID, deadlineUnixMS(ctx)),
		RunId:   request.Scope.RunID, ExpectedGeneration: request.RuntimeGeneration, Reason: request.ReasonCode,
	})
	if err != nil {
		return fmt.Errorf("cancel canonical Runtime turn: %w", err)
	}
	if response == nil || !response.GetAccepted() {
		failure := response.GetError()
		return fmt.Errorf("canonical Runtime rejected cancellation: %s: %s", failure.GetReasonCode(), failure.GetMessage())
	}
	return nil
}

func (p phase6CanonicalRuntimePort) RunFinalTurn(ctx context.Context, turn phase6.RuntimeTurn, emit func(phase6.RuntimeEvent) error) error {
	if utf8.RuneCountInString(strings.TrimSpace(turn.Text)) > phase6InputMaxRunes {
		return fmt.Errorf("%s: transcript exceeds %d characters", phase6InputLimitReason, phase6InputMaxRunes)
	}
	if p.session == nil || p.session.server == nil {
		return phase6.ErrMissingPort
	}
	if !p.session.checkPartnerAuthorization() {
		return fmt.Errorf("device service authorization unavailable")
	}
	cfg := p.session.server.config
	var decision *phase6ResponseFuture
	if turn.Modality != phase6.RuntimeInputModalityEvent {
		decision = p.session.beginPhase6ResponseDecision(ctx, turn, p.responseInput)
	}
	ctx = phase6RuntimeOutgoingContext(ctx, cfg.AgentRuntime.WorkloadID)
	address := strings.TrimSpace(cfg.AgentRuntime.Address)
	if address == "" {
		terminal := phase6.TerminalRecord{
			Kind:                 phase6.TerminalKindAgent,
			Status:               phase6.TerminalStatusUnevaluable,
			ReasonCode:           "canonical_runtime_grpc_endpoint_unconfigured",
			ActionID:             "agent_run",
			Generation:           1,
			ConnectionEpoch:      turn.ConnectionEpoch,
			ConnectionEpochToken: turn.ConnectionEpochToken,
			AudioEpoch:           turn.AudioEpoch,
			Unevaluable:          true,
		}.WithScope(runtimeTurnScope(turn))
		return emit(phase6.RuntimeEvent{Type: phase6.RuntimeEventAgentTerminal, AgentTerminal: &terminal})
	}
	conn, err := phase6RuntimeClientConn(address, cfg.AgentRuntime)
	if err != nil {
		return err
	}
	defer conn.Close()
	started := time.Now().UTC()
	client := gatewayv1.NewGatewayRuntimeServiceClient(conn)
	if p.surfaces == nil {
		return phase6.ErrMissingPort
	}
	runtimeCursor, err := p.surfaces.CurrentRuntimeEventCursor(ctx, turn.SessionID, turn.ClientTurnID)
	if err != nil {
		return err
	}
	turn.ResumeAfterDeliverySeq = runtimeCursor.DeliverySequence
	localRevision, err := p.surfaces.CurrentRuntimeRevision(ctx, turn.SessionID)
	if err != nil {
		return err
	}
	state, err := client.GetSurfaceState(ctx, &gatewayv1.GetSurfaceStateRequest{
		Context:         phase6RequestContextPB(runtimeTurnScope(turn), p.session.server.config.AgentRuntime.WorkloadID, deadlineUnixMS(ctx)),
		SurfaceId:       turn.SurfaceID,
		MinimumRevision: localRevision,
	})
	if err != nil {
		return fmt.Errorf("get canonical Runtime Surface state: %w", err)
	}
	if failure := state.GetError(); failure != nil && failure.GetCode() != commonv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		if phase6RuntimeSurfaceMissing(failure) {
			state = &gatewayv1.SurfaceStateResponse{SurfaceId: turn.SurfaceID}
			p.session.server.trace(ctx, "device_gateway.phase6.runtime.surface_initialized", p.session.ID, map[string]any{
				"run_id": turn.RunID, "surface_id": turn.SurfaceID, "revision": 0,
				"policy": phase6.GatewayPolicyVersion,
			})
		} else {
			return fmt.Errorf("canonical Runtime Surface error %s: %s", failure.GetReasonCode(), failure.GetMessage())
		}
	}
	for _, surface := range state.GetEvents() {
		mapped := phase6SurfaceEventFromGateway(surface, turn)
		if err := emit(phase6.RuntimeEvent{Type: phase6.RuntimeEventSurface, Surface: &mapped, OccurredUnixMS: mapped.CreatedUnixMS}); err != nil {
			return err
		}
	}
	if err := p.surfaces.SetRuntimeRevision(ctx, turn.SessionID, state.GetRevision()); err != nil {
		return err
	}
	turn.SurfaceRevision = state.GetRevision()
	stream, err := client.OpenRuntimeTurn(ctx)
	if err != nil {
		return fmt.Errorf("open canonical GatewayRuntimeService stream: %w", err)
	}
	command, err := phase6GatewayTurnCommand(turn, p.session.server.config.AgentRuntime.WorkloadID, deadlineUnixMS(ctx), p.session.SupportRequired)
	if err != nil {
		return err
	}
	if err := stream.Send(command); err != nil {
		return fmt.Errorf("send canonical GatewayTurn: %w", err)
	}
	defer stream.CloseSend()
	lastDeliverySequence := turn.ResumeAfterDeliverySeq
	var acceptedGeneration uint64
	decisionAccepted := decision == nil
	// lastDeliverySequence validates reception order; only the completed prefix
	// below is durable. Restart/reconnect therefore replays an unfinished effect
	// even when later Main text was already received. TTS synthesis remains
	// synchronous; this change only isolates presentation execution.
	pendingDeliveries := make([]phase6PendingRuntimeDelivery, 0, phase6PendingRuntimeDeliveryLimit)
	checkpointCompleted := func() error {
		return flushPhase6RuntimeDeliveryPrefix(ctx, &pendingDeliveries, false, p.checkpointRuntimeDelivery)
	}
	p.session.server.trace(ctx, "device_gateway.phase6.runtime.gateway_turn_submitted", p.session.ID, map[string]any{
		"request_id": turn.RequestID, "run_id": turn.RunID, "turn_id": turn.TurnID,
		"conversation_id": turn.ConversationID, "transport_session_id": turn.SessionID,
		"audio_epoch": turn.AudioEpoch, "revision": turn.InputRevision, "text_sha256": turn.TextSHA256,
		"status": "ACCEPTED", "duration_ms": time.Since(started).Milliseconds(), "policy": phase6.GatewayPolicyVersion,
	})
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			// Graceful completion after admission confirms the remote execution
			// is finished, even when the device still has queued PCM to stop.
			if ctx.Err() == nil {
				p.session.phase6RuntimeCancellations.confirm(phase6RuntimeCancelKey{runID: turn.RunID, generation: acceptedGeneration})
			}
			terminal := phase6.TerminalRecord{
				Kind:            phase6.TerminalKindAgent,
				Status:          phase6.TerminalStatusCompleted,
				ReasonCode:      "canonical_runtime_stream_completed",
				ActionID:        "agent_run",
				Generation:      firstNonZeroUint64(acceptedGeneration, 1),
				AudioEpoch:      turn.AudioEpoch,
				StartedUnixMS:   started.UnixMilli(),
				CompletedUnixMS: time.Now().UTC().UnixMilli(),
			}.WithScope(runtimeTurnScope(turn))
			binding, err := p.session.waitPhase6SpeechTransport(ctx, turn)
			if err != nil {
				p.session.recordPhase6SpeechRecoveryFailure(ctx, turn, err)
				return err
			}
			if binding != nil {
				terminal.ConnectionEpoch = binding.Scope.ConnectionEpoch
				terminal.AudioEpoch = binding.AudioEpoch
			}
			if err := emit(phase6.RuntimeEvent{Type: phase6.RuntimeEventAgentTerminal, RunID: turn.RunID, TurnID: turn.TurnID, AgentTerminal: &terminal, DeliveryBinding: binding}); err != nil {
				return err
			}
			// AgentTerminal is already persisted. The bounded effect worker may
			// finish its receipts now without delaying any Runtime output event.
			return flushPhase6RuntimeDeliveryPrefix(ctx, &pendingDeliveries, true, p.checkpointRuntimeDelivery)
		}
		if err != nil {
			return fmt.Errorf("receive canonical GatewayRuntimeService event: %w", err)
		}
		p.session.agentStateMu.Lock()
		supersededReason := p.session.phase6SupersededClientTurns[turn.ClientTurnID]
		if supersededReason == "" {
			if runtimeContext := event.GetContext(); runtimeContext != nil {
				turn.RunID = firstNonEmpty(strings.TrimSpace(runtimeContext.GetRunId()), turn.RunID)
				turn.TurnID = firstNonEmpty(strings.TrimSpace(runtimeContext.GetTurnId()), turn.TurnID)
				p.session.agentRunID = turn.RunID
				p.session.agentTurnID = turn.TurnID
				p.session.agentTurnRuntimeGeneration = firstNonZeroUint64(event.GetRuntimeAccepted().GetGeneration(), p.session.agentTurnRuntimeGeneration, 1)
			}
		}
		p.session.agentStateMu.Unlock()
		if supersededReason != "" {
			if rc := event.GetContext(); rc != nil {
				turn.RunID = firstNonEmpty(rc.GetRunId(), turn.RunID)
				turn.TurnID = firstNonEmpty(rc.GetTurnId(), turn.TurnID)
			}
			// A known Run was already captured by detachPhase6Execution's
			// scoped cancellation worker. Only late, previously unknown Run
			// identities need cancellation here; sending both races generation.
			p.session.agentStateMu.Lock()
			cancelCaptured := p.session.phase6RecalledRuns[turn.RunID]
			p.session.agentStateMu.Unlock()
			if turn.RunID != "" && !cancelCaptured {
				cancelCtx, cancel := context.WithTimeout(p.session.Context, 3*time.Second)
				err := p.CancelRuntimeTurn(cancelCtx, phase6.CancelRequest{Scope: runtimeTurnScope(turn), RuntimeGeneration: firstNonZeroUint64(event.GetRuntimeAccepted().GetGeneration(), 1), ReasonCode: supersededReason})
				cancel()
				if err != nil {
					return err
				}
			}
			return context.Canceled
		}
		// A stop command can arrive before RuntimeAccepted. Fence its late
		// canonical Run before awaiting a response verdict or emitting effects.
		p.session.agentStateMu.Lock()
		suppressed := turn.ClientTurnID != "" && p.session.phase6SuppressedClientTurnID == turn.ClientTurnID
		suppressedReason := "VOICE_STOP_COMMAND"
		if r := p.session.phase6Recall; r != nil && r.claimed && r.clientTurnID == turn.ClientTurnID {
			suppressedReason = "SEMANTIC_EOU_RECALL"
		}
		suppressedGeneration := firstNonZeroUint64(event.GetRuntimeAccepted().GetGeneration(), p.session.agentTurnRuntimeGeneration, 1)
		if suppressed {
			p.session.playbackInterruptedRunID = turn.RunID
			if p.session.phase6RecalledRuns == nil {
				p.session.phase6RecalledRuns = make(map[string]bool)
			}
			p.session.phase6RecalledRuns[turn.RunID] = true
		}
		p.session.agentStateMu.Unlock()
		if suppressed {
			cancelCtx, cancel := context.WithTimeout(p.session.Context, 3*time.Second)
			err := p.CancelRuntimeTurn(cancelCtx, phase6.CancelRequest{
				Scope: runtimeTurnScope(turn), RuntimeGeneration: suppressedGeneration,
				ReasonCode: suppressedReason,
			})
			cancel()
			if err != nil {
				return err
			}
			return context.Canceled
		}
		if accepted := event.GetRuntimeAccepted(); accepted != nil {
			acceptedGeneration = firstNonZeroUint64(accepted.GetGeneration(), 1)
			turn.RunID = firstNonEmpty(accepted.GetRunId(), turn.RunID)
			turn.TurnID = firstNonEmpty(accepted.GetTurnId(), turn.TurnID)
			if runtimeCursor.RuntimeRunID != "" && runtimeCursor.RuntimeRunID != accepted.GetRunId() {
				return fmt.Errorf("%w: Runtime resume run changed from %s to %s", phase6.ErrScopeMismatch, runtimeCursor.RuntimeRunID, accepted.GetRunId())
			}
			// Phase6 owns Runtime admission and therefore bypasses the legacy
			// AgentRuntimeEvent TurnAccepted handler. Project the canonical
			// acceptance into browser preview explicitly so iToy can promote the
			// provisional ASR text into a visible user turn. Include the final
			// text as a lossless fallback for reconnects that missed the ASR event.
			p.session.writeDevConsoleRuntimeEvent("turn_accepted", map[string]any{
				"client_turn_id": turn.ClientTurnID,
				"run_id":         turn.RunID,
				"turn_id":        turn.TurnID,
				"text":           turn.Text,
				"duplicate":      turn.ResumeAfterDeliverySeq > 0,
			})
			if decision != nil {
				verdict, waitErr := decision.await(ctx)
				if waitErr != nil {
					return waitErr
				}
				if verdict.Provider == "kws" {
					p.session.server.trace(ctx, "RESPONSE_DECISION_TRACE kws_override", p.session.ID, map[string]any{"client_turn_id": turn.ClientTurnID, "should_speak": true, "reason": "KWS_WAKE", "wait_for_kws_ms": 0})
				}
				verdict = p.session.enforcePhase6QuietVerdict(verdict)
				if !verdict.Speak {
					return p.finishPhase6Silent(ctx, turn, accepted.GetGeneration(), verdict, emit)
				}
			}
			decisionAccepted = true
			continue
		}
		if !decisionAccepted {
			return fmt.Errorf("response decision: output before RuntimeAccepted")
		}
		deliverySequence := event.GetDeliverySeq()
		if deliverySequence == 0 || deliverySequence <= lastDeliverySequence {
			return fmt.Errorf("%w: Runtime delivery sequence %d did not advance after %d", phase6.ErrInvalidScope, deliverySequence, lastDeliverySequence)
		}
		if len(pendingDeliveries) >= phase6PendingRuntimeDeliveryLimit {
			if err := flushPhase6RuntimeDeliveryPrefix(ctx, &pendingDeliveries, true, p.checkpointRuntimeDelivery); err != nil {
				return err
			}
		}
		receipt := phase6.NewRuntimeDeliveryReceipt()
		pendingDeliveries = append(pendingDeliveries, phase6PendingRuntimeDelivery{turn: turn, sequence: deliverySequence, receipt: receipt})
		if request := event.GetDeviceToolRequest(); request != nil {
			terminal, err := p.executeDeviceTool(ctx, turn, request)
			if err != nil {
				return err
			}
			if err := p.submitPersistedDeviceToolTerminal(ctx, turn, terminal); err != nil {
				return fmt.Errorf("submit canonical device tool terminal: %w", err)
			}
			receipt.Complete(nil)
			if err := checkpointCompleted(); err != nil {
				return err
			}
			lastDeliverySequence = deliverySequence
			continue
		}
		runtimeEvent, ok, err := phase6RuntimeEventFromGateway(event, turn)
		if err != nil {
			return err
		}
		if ok {
			binding, err := p.session.waitPhase6SpeechTransport(ctx, turn)
			if err != nil {
				p.session.recordPhase6SpeechRecoveryFailure(ctx, turn, err)
				return err
			}
			runtimeEvent.DeliveryBinding = binding
			p.session.recordRuntimePresentation(turn, runtimeEvent)
			runtimeEvent.Delivery = receipt
			if err := emit(runtimeEvent); err != nil {
				return err
			}
			if runtimeEvent.Type == phase6.RuntimeEventOutput && runtimeEvent.Output.Text != "" {
				p.session.appendPhase6ResponseAssistant(turn, runtimeEvent.Output.Text)
			}
		}
		if !receipt.Deferred() {
			receipt.Complete(nil)
		}
		if err := checkpointCompleted(); err != nil {
			return err
		}
		lastDeliverySequence = deliverySequence
	}
}

func (p phase6CanonicalRuntimePort) checkpointRuntimeDelivery(turn phase6.RuntimeTurn, deliverySequence uint64) error {
	if p.surfaces == nil || deliverySequence == 0 {
		return phase6.ErrMissingPort
	}
	ctx, cancel := context.WithTimeout(context.Background(), phase6RuntimeTerminalStoreTimeout)
	defer cancel()
	return p.surfaces.SetRuntimeEventCursor(ctx, phase6.RuntimeEventCursor{
		SessionID: turn.SessionID, ClientTurnID: turn.ClientTurnID,
		RuntimeRunID: turn.RunID, DeliverySequence: deliverySequence,
	})
}

func (p phase6CanonicalRuntimePort) executeDeviceTool(
	ctx context.Context,
	turn phase6.RuntimeTurn,
	request *gatewayv1.DeviceToolRequest,
) (*gatewayv1.DeviceToolTerminal, error) {
	if p.session == nil || p.session.server == nil || p.session.server.phase6Store == nil {
		return nil, phase6.ErrMissingPort
	}
	if err := validatePhase6DeviceToolRequest(p.session, turn, request); err != nil {
		return nil, err
	}
	impoContext, err := freezeImpoVoiceContext(p.session, turn, request, time.Now())
	if err != nil {
		return nil, err
	}
	generation := request.GetExecution().GetGeneration()
	lookup := phase6.TerminalLookup{
		Kind: phase6.TerminalKindDeviceTool, SessionID: turn.SessionID,
		CommandID: request.GetActionId(), Generation: generation,
	}
	if terminal, found, err := p.session.server.phase6Store.FindTerminal(ctx, lookup); err != nil {
		return nil, err
	} else if found {
		return phase6DeviceToolTerminalPB(terminal), nil
	}
	arguments := request.GetArguments().AsMap()
	encodedArguments, err := json.Marshal(arguments)
	if err != nil {
		return nil, fmt.Errorf("encode device tool arguments: %w", err)
	}
	_, duplicate, err := p.session.server.phase6Store.ReserveCommand(ctx, phase6.DeviceCommand{
		CommandID: request.GetActionId(), SessionID: turn.SessionID, IdempotencyKey: request.GetActionId(),
		ProductAdapter: "device_mcp", CapabilitySnapshotID: request.GetCapabilitySnapshotId(),
		EffectKind: "device_tool", SemanticValue: request.GetToolName(), PayloadSHA256: phase6TextHash(string(encodedArguments)),
		Generation: generation, ConnectionEpoch: turn.ConnectionEpoch,
	})
	if err != nil {
		return nil, err
	}
	if duplicate {
		terminal, err := waitPhase6DeviceToolTerminal(ctx, p.session.server.phase6Store, lookup)
		if err != nil {
			return nil, err
		}
		return phase6DeviceToolTerminalPB(terminal), nil
	}
	started := time.Now().UTC()
	p.session.server.trace(ctx, "device_gateway.phase6.device_tool.started", p.session.ID, map[string]any{
		"run_id": turn.RunID, "turn_id": turn.TurnID, "action_id": request.GetActionId(),
		"tool_name": request.GetToolName(), "catalog_version": request.GetDeviceCatalogVersion(),
		"connection_epoch": turn.ConnectionEpoch, "policy": phase6.GatewayPolicyVersion,
	})
	executionContext := ctx
	cancel := func() {}
	if request.GetDeadlineUnixMs() > 0 {
		executionContext, cancel = context.WithDeadline(ctx, time.UnixMilli(request.GetDeadlineUnixMs()))
	}
	defer cancel()
	result := MCPToolResult{}
	callErr := executionContext.Err()
	if callErr == nil {
		result, callErr = p.session.server.ExecuteMCPTool(executionContext, MCPToolRequest{
			ProductID: turn.DeviceCapabilitySnapshot.ProductID, DeviceID: turn.DeviceID, SessionID: turn.SessionID,
			ConnectionEpoch: turn.ConnectionEpoch,
			CatalogVersion:  request.GetDeviceCatalogVersion(), ActionID: request.GetActionId(),
			ToolName: request.GetToolName(), Arguments: arguments,
			impoVoiceContext: impoContext,
		})
	}
	completed := time.Now().UTC()
	status, reasonCode := phase6DeviceToolStatus(callErr, result)
	resultMap := cloneMCPMap(result.Result)
	if resultMap == nil {
		resultMap = map[string]any{}
	}
	resultJSON, err := json.Marshal(resultMap)
	if err != nil {
		return nil, fmt.Errorf("encode device tool result: %w", err)
	}
	terminal := phase6.TerminalRecord{
		Kind: phase6.TerminalKindDeviceTool, Status: status, ReasonCode: reasonCode,
		ActionID: request.GetActionId(), CommandID: request.GetActionId(), CallID: request.GetCallId(),
		ExecutionID: request.GetExecution().GetExecutionId(),
		ToolName:    request.GetToolName(), ToolVersion: request.GetToolVersion(), Product: turn.DeviceCapabilitySnapshot.ProductID,
		CapabilitySnapshotID: request.GetCapabilitySnapshotId(), CapabilitySnapshotSHA256: request.GetCapabilitySnapshotSha256(),
		DeviceCatalogVersion: request.GetDeviceCatalogVersion(), RequestExpectedRevision: request.GetRequestFence().GetExpectedRevision(),
		RequestObservedRevision: request.GetRequestFence().GetObservedRevision(), RequestFenceToken: request.GetRequestFence().GetFenceToken(),
		RequestFenceReasonCode: request.GetRequestFence().GetReasonCode(), ResultJSON: resultJSON,
		ResultSHA256: phase6TextHash(string(resultJSON)), ErrorMessage: result.ErrorMessage,
		Generation: generation, ConnectionEpoch: turn.ConnectionEpoch, ConnectionEpochToken: turn.ConnectionEpochToken,
		StartedUnixMS: started.UnixMilli(), CompletedUnixMS: completed.UnixMilli(), DurationMS: completed.Sub(started).Milliseconds(),
	}.WithScope(runtimeTurnScope(turn))
	persistCtx, persistCancel := context.WithTimeout(context.Background(), phase6RuntimeTerminalStoreTimeout)
	recorded, _, err := p.session.server.phase6Store.Record(persistCtx, terminal)
	persistCancel()
	if err != nil {
		return nil, err
	}
	p.session.server.trace(ctx, "device_gateway.phase6.device_tool.completed", p.session.ID, map[string]any{
		"run_id": turn.RunID, "turn_id": turn.TurnID, "action_id": request.GetActionId(),
		"tool_name": request.GetToolName(), "status": string(recorded.Status), "reason_code": recorded.ReasonCode,
		"duration_ms": recorded.DurationMS, "connection_epoch": recorded.ConnectionEpoch, "policy": phase6.GatewayPolicyVersion,
	})
	return phase6DeviceToolTerminalPB(recorded), nil
}

func (p phase6CanonicalRuntimePort) submitPersistedDeviceToolTerminal(
	ctx context.Context,
	turn phase6.RuntimeTurn,
	terminal *gatewayv1.DeviceToolTerminal,
) error {
	if p.session == nil || p.session.server == nil || p.session.server.phase6Store == nil || terminal == nil {
		return phase6.ErrMissingPort
	}
	lookup := phase6.TerminalLookup{
		Kind:       phase6.TerminalKindDeviceTool,
		SessionID:  turn.SessionID,
		CommandID:  terminal.GetActionId(),
		Generation: terminal.GetExecution().GetGeneration(),
	}
	recorded, found, err := p.session.server.phase6Store.FindTerminal(ctx, lookup)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: persisted device tool terminal %s", phase6.ErrMissingPort, terminal.GetActionId())
	}
	return p.session.server.submitPhase6RuntimeTerminal(ctx, recorded)
}

func (s *Server) markPhase6RuntimeTerminalSubmitted(terminal phase6.TerminalRecord) {
	if s == nil || s.phase6Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), phase6RuntimeTerminalStoreTimeout)
	defer cancel()
	if err := s.phase6Store.MarkRuntimeTerminalSubmitted(ctx, terminal); err != nil {
		s.warn(ctx, "device_gateway.phase6.runtime_terminal.mark_submitted_failed", terminal.SessionID, map[string]any{
			"terminal_kind": string(terminal.Kind), "action_id": terminal.ActionID,
			"error": err.Error(), "policy": phase6.GatewayPolicyVersion,
		})
	}
}

func validatePhase6DeviceToolRequest(session *Session, turn phase6.RuntimeTurn, request *gatewayv1.DeviceToolRequest) error {
	if session == nil || request == nil || request.GetArguments() == nil || strings.TrimSpace(request.GetActionId()) == "" ||
		strings.TrimSpace(request.GetCallId()) == "" || strings.TrimSpace(request.GetToolName()) == "" {
		return phase6.ErrInvalidCommand
	}
	snapshot := turn.DeviceCapabilitySnapshot
	if request.GetCapabilitySnapshotId() != snapshot.SnapshotID || request.GetCapabilitySnapshotSha256() != snapshot.ContentSHA256 ||
		request.GetDeviceCatalogVersion() != snapshot.DeviceCatalogVersion {
		return phase6.ErrCapabilityMismatch
	}
	if phase6SessionConnectionEpoch(session) != turn.ConnectionEpoch ||
		firstNonEmpty(snapshot.ConnectionEpochToken, fmt.Sprint(snapshot.ConnectionEpoch)) != turn.ConnectionEpochToken {
		return phase6.ErrStaleConnectionEpoch
	}
	execution := request.GetExecution()
	if execution == nil || execution.GetRunId() != turn.RunID || execution.GetTurnId() != turn.TurnID ||
		strings.TrimSpace(execution.GetExecutionId()) == "" || execution.GetGeneration() == 0 {
		return phase6.ErrScopeMismatch
	}
	fence := request.GetRequestFence()
	if fence == nil || fence.GetExpectedRevision() == 0 || fence.GetObservedRevision() != fence.GetExpectedRevision() ||
		fence.GetGeneration() != execution.GetGeneration() || strings.TrimSpace(fence.GetFenceToken()) == "" {
		return phase6.ErrCapabilityMismatch
	}
	for _, tool := range snapshot.DeviceTools {
		if tool.Name == request.GetToolName() && tool.Version == request.GetToolVersion() {
			return nil
		}
	}
	return fmt.Errorf("%w: tool %s@%s is not in pinned snapshot", phase6.ErrCapabilityMismatch, request.GetToolName(), request.GetToolVersion())
}

func waitPhase6DeviceToolTerminal(ctx context.Context, repository phase6.TerminalRepository, lookup phase6.TerminalLookup) (phase6.TerminalRecord, error) {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		terminal, found, err := repository.FindTerminal(ctx, lookup)
		if err != nil {
			return phase6.TerminalRecord{}, err
		}
		if found {
			return terminal, nil
		}
		select {
		case <-ctx.Done():
			return phase6.TerminalRecord{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func phase6DeviceToolStatus(callErr error, result MCPToolResult) (phase6.TerminalStatus, string) {
	if callErr == nil {
		return phase6.TerminalStatusCompleted, "device_tool_acknowledged"
	}
	switch {
	case errors.Is(callErr, context.DeadlineExceeded):
		return phase6.TerminalStatusTimedOut, firstNonEmpty(result.ErrorCode, "device_tool_timed_out")
	case errors.Is(callErr, context.Canceled):
		return phase6.TerminalStatusCancelled, firstNonEmpty(result.ErrorCode, "device_tool_cancelled")
	case errors.Is(callErr, ErrMCPCatalogMismatch), errors.Is(callErr, ErrMCPSessionMismatch), errors.Is(callErr, ErrMCPProductMismatch):
		return phase6.TerminalStatusUnevaluable, firstNonEmpty(result.ErrorCode, "device_tool_fence_rejected")
	default:
		return phase6.TerminalStatusFailed, firstNonEmpty(result.ErrorCode, "device_tool_failed")
	}
}

func phase6DeviceToolTerminalPB(terminal phase6.TerminalRecord) *gatewayv1.DeviceToolTerminal {
	result := &structpb.Struct{}
	if len(terminal.ResultJSON) > 0 {
		var values map[string]any
		if json.Unmarshal(terminal.ResultJSON, &values) == nil {
			if structured, err := structpb.NewStruct(values); err == nil {
				result = structured
			}
		}
	}
	execution := &commonv1.ExecutionRef{
		RunId: terminal.RunID, TurnId: terminal.TurnID, ExecutionId: terminal.ExecutionID,
		Generation: terminal.Generation,
	}
	return &gatewayv1.DeviceToolTerminal{
		ActionId: terminal.ActionID, CallId: terminal.CallID, ToolName: terminal.ToolName, ToolVersion: terminal.ToolVersion,
		Result: result, Error: phase6DeviceToolErrorPB(terminal), CapabilitySnapshotId: terminal.CapabilitySnapshotID,
		CapabilitySnapshotSha256: terminal.CapabilitySnapshotSHA256, DeviceCatalogVersion: terminal.DeviceCatalogVersion,
		GatewayInstanceId: terminal.GatewayInstanceID, ConnectionEpoch: terminal.ConnectionEpochToken,
		Execution: execution,
		Terminal: &commonv1.TerminalFence{
			TerminalGeneration: terminal.Generation, FenceToken: terminal.RequestFenceToken,
			Status: phase6TerminalActionStatus(terminal.Status), Terminal: true,
			ResultSha256: terminal.ResultSHA256, TerminalUnixMs: terminal.CompletedUnixMS,
			Error: phase6DeviceToolErrorPB(terminal),
		},
		RequestFence: &commonv1.RevisionFence{
			ExpectedRevision: terminal.RequestExpectedRevision, ObservedRevision: terminal.RequestObservedRevision,
			Generation: terminal.Generation, FenceToken: terminal.RequestFenceToken, ReasonCode: terminal.RequestFenceReasonCode,
		},
	}
}

func phase6DeviceToolErrorPB(terminal phase6.TerminalRecord) *commonv1.ErrorStatus {
	if terminal.Status == phase6.TerminalStatusCompleted {
		return nil
	}
	code := commonv1.ErrorCode_ERROR_CODE_INTERNAL
	switch terminal.Status {
	case phase6.TerminalStatusTimedOut:
		code = commonv1.ErrorCode_ERROR_CODE_DEADLINE_EXCEEDED
	case phase6.TerminalStatusCancelled:
		code = commonv1.ErrorCode_ERROR_CODE_CANCELLED
	case phase6.TerminalStatusUnevaluable:
		code = commonv1.ErrorCode_ERROR_CODE_STALE_REVISION
	}
	return &commonv1.ErrorStatus{
		Code: code, Message: firstNonEmpty(terminal.ErrorMessage, terminal.ReasonCode),
		ReasonCode: terminal.ReasonCode, Retryable: terminal.Status == phase6.TerminalStatusTimedOut,
	}
}

func phase6TerminalRecordFromDeviceToolPB(turn phase6.RuntimeTurn, terminal *gatewayv1.DeviceToolTerminal) phase6.TerminalRecord {
	if terminal == nil {
		return phase6.TerminalRecord{}
	}
	return phase6.TerminalRecord{
		Kind: phase6.TerminalKindDeviceTool, ActionID: terminal.GetActionId(), CommandID: terminal.GetActionId(),
		SessionID: turn.SessionID, RunID: terminal.GetExecution().GetRunId(), TurnID: terminal.GetExecution().GetTurnId(),
		ExecutionID: terminal.GetExecution().GetExecutionId(), Generation: terminal.GetExecution().GetGeneration(),
	}
}

func phase6RuntimeSurfaceMissing(failure *commonv1.ErrorStatus) bool {
	return failure != nil && failure.GetCode() == commonv1.ErrorCode_ERROR_CODE_NOT_FOUND
}

type phase6GRPCSynthesisPort struct {
	session *Session
}

type phase6SynthesisCancellation struct {
	runID  string
	cancel context.CancelFunc
}

func (p phase6GRPCSynthesisPort) Synthesize(ctx context.Context, intent phase6.SpeechIntent, emit func(phase6.PCMFrame) error) (phase6.TerminalRecord, error) {
	if p.session == nil || p.session.server == nil {
		return phase6.TerminalRecord{}, phase6.ErrMissingPort
	}
	address := strings.TrimSpace(p.session.server.config.Phase6Gateway.SpeechSynthesisAddress)
	if address == "" {
		return phase6.TerminalRecord{
			Kind:            phase6.TerminalKindTTS,
			Status:          phase6.TerminalStatusUnevaluable,
			ReasonCode:      "speech_synthesis_grpc_endpoint_unconfigured",
			ActionID:        "tts",
			OutputID:        intent.OutputID,
			OutputSegmentID: intent.OutputSegmentID,
			DeliveryID:      intent.DeliveryID,
			SynthesisID:     intent.SynthesisID,
			Generation:      intent.PlaybackGeneration,
			AudioEpoch:      intent.AudioEpoch,
			Unevaluable:     true,
		}.WithScope(intent.Scope), nil
	}
	// Synthesis has a per-segment absolute budget, independent of the longer
	// streaming turn. Parent cancellation and a shorter parent still win.
	deadline := time.Now().Add(30 * time.Second)
	if intent.ValidUntilUnixMS > 0 && time.UnixMilli(intent.ValidUntilUnixMS).Before(deadline) {
		deadline = time.UnixMilli(intent.ValidUntilUnixMS)
	}
	synthesisCtx, cancelSynthesis := context.WithDeadline(ctx, deadline)
	p.session.agentStateMu.Lock()
	if p.session.phase6SynthesisCancels == nil {
		p.session.phase6SynthesisCancels = make(map[string]phase6SynthesisCancellation)
	}
	p.session.phase6SynthesisCancels[intent.DeliveryID] = phase6SynthesisCancellation{runID: intent.Scope.RunID, cancel: cancelSynthesis}
	p.session.agentStateMu.Unlock()
	defer func() {
		cancelSynthesis()
		p.session.agentStateMu.Lock()
		delete(p.session.phase6SynthesisCancels, intent.DeliveryID)
		p.session.agentStateMu.Unlock()
	}()
	conn, err := phase6DependencyClientConn(address, p.session.server.config.Phase6Gateway.SpeechSynthesisSecurity)
	if err != nil {
		return phase6.TerminalRecord{}, fmt.Errorf("create Speech Synthesis gRPC client: %w", err)
	}
	defer conn.Close()
	stream, err := speechsynthesisv1.NewSpeechSynthesisServiceClient(conn).Synthesize(synthesisCtx)
	if err != nil {
		return phase6.TerminalRecord{}, fmt.Errorf("open Speech Synthesis stream: %w", err)
	}
	if err := stream.Send(&speechsynthesisv1.SynthesizeRequest{Payload: &speechsynthesisv1.SynthesizeRequest_Start{Start: &speechsynthesisv1.SynthesisStart{
		RequestId: intent.SynthesisID,
		VoiceId:   p.session.phase6SynthesisVoiceID(intent.VoiceKey),
		Emotion:   phase6SynthesisEmotion(intent),
		Rate:      p.session.phase6SynthesisRate(),
		Volume:    1,
	}}}); err != nil {
		return phase6.TerminalRecord{}, fmt.Errorf("send Speech Synthesis start: %w", err)
	}
	if spoken := strings.TrimSpace(spokenTextWithoutURLs(intent.Text, p.session.DeviceID)); spoken != "" {
		if err := stream.Send(&speechsynthesisv1.SynthesizeRequest{Payload: &speechsynthesisv1.SynthesizeRequest_Text{Text: &speechsynthesisv1.Text{Text: spoken}}}); err != nil {
			return phase6.TerminalRecord{}, fmt.Errorf("send Speech Synthesis text: %w", err)
		}
	}
	if err := stream.Send(&speechsynthesisv1.SynthesizeRequest{Payload: &speechsynthesisv1.SynthesizeRequest_Finish{Finish: &speechsynthesisv1.Finish{}}}); err != nil {
		return phase6.TerminalRecord{}, fmt.Errorf("send Speech Synthesis finish: %w", err)
	}
	if err := stream.CloseSend(); err != nil {
		return phase6.TerminalRecord{}, fmt.Errorf("close Speech Synthesis send stream: %w", err)
	}
	var chunks, totalBytes uint64
	var sampleRate, channels uint32
	var lastErr string
	for {
		event, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return phase6.TerminalRecord{}, fmt.Errorf("receive Speech Synthesis event: %w", err)
		}
		switch strings.ToLower(strings.TrimSpace(event.GetType())) {
		case "audio":
			pcm := append([]byte(nil), event.GetPcm()...)
			if len(pcm) == 0 {
				continue
			}
			chunks++
			totalBytes += uint64(len(pcm))
			sampleRate = firstNonZeroUint32(event.GetSampleRate(), sampleRate, 24000)
			channels = firstNonZeroUint32(event.GetChannels(), channels, 1)
			if err := emit(phase6.PCMFrame{
				Seq:            chunks,
				CapturedUnixMS: time.Now().UTC().UnixMilli(),
				PCM:            pcm,
				Codec:          firstNonEmpty(event.GetCodec(), "pcm_s16le"),
				SampleRate:     sampleRate,
				Channels:       channels,
				SHA256:         phase6BytesHash(pcm),
			}); err != nil {
				return phase6.TerminalRecord{}, err
			}
		case "error":
			lastErr = firstNonEmpty(strings.TrimSpace(event.GetMessage()), "speech_synthesis_grpc_error")
		case "completed":
			if chunks == 0 {
				return phase6SynthesisTerminal(intent, 0, 0, phase6.TerminalStatusFailed, "speech_synthesis_completed_without_audio"), nil
			}
			return phase6SynthesisTerminal(intent, chunks, totalBytes, phase6.TerminalStatusCompleted, "speech_synthesis_grpc_completed"), nil
		}
	}
	if lastErr != "" {
		return phase6SynthesisTerminal(intent, chunks, totalBytes, phase6.TerminalStatusFailed, lastErr), nil
	}
	if chunks == 0 {
		return phase6SynthesisTerminal(intent, 0, 0, phase6.TerminalStatusFailed, "speech_synthesis_grpc_no_audio"), nil
	}
	return phase6SynthesisTerminal(intent, chunks, totalBytes, phase6.TerminalStatusUnevaluable, "speech_synthesis_stream_ended_without_terminal"), nil
}

// Runtime's "default" is a policy key, not a provider speaker ID.
// Preserve the device's selected voice; empty delegates to the speech service.
func (s *Session) phase6SynthesisVoiceID(key string) string {
	key = strings.TrimSpace(key)
	if key != "" && key != "default" {
		return key
	}
	return s.currentSelectedTTSVoiceID()
}

func (s *Session) phase6SynthesisRate() float64 {
	if s == nil {
		return 1
	}
	s.mu.Lock()
	rate := s.consumerTTSSpeed
	s.mu.Unlock()
	return normalizeConsumerTTSSpeed(rate)
}

func (p phase6GRPCSynthesisPort) Cancel(_ context.Context, request phase6.CancelRequest) error {
	if p.session == nil {
		return nil
	}
	p.session.agentStateMu.Lock()
	cancellations := make([]context.CancelFunc, 0, 1)
	for deliveryID, active := range p.session.phase6SynthesisCancels {
		if request.DeliveryID != "" && deliveryID != request.DeliveryID {
			continue
		}
		if request.Scope.RunID != "" && active.runID != request.Scope.RunID {
			continue
		}
		cancellations = append(cancellations, active.cancel)
	}
	p.session.agentStateMu.Unlock()
	for _, cancel := range cancellations {
		cancel()
	}
	return nil
}

func ValidatePhase6CutoverReadiness(ctx context.Context, cfg config.Config) error {
	if !cfg.Phase6Gateway.Cutover() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !cfg.AgentRuntime.Enabled || strings.TrimSpace(cfg.AgentRuntime.Address) == "" {
		return errors.New("phase6 cutover requires canonical Runtime gRPC endpoint")
	}
	if strings.TrimSpace(cfg.Phase6Gateway.SpeechIdentityAddress) == "" {
		return errors.New("phase6 cutover requires Speech Identity gRPC endpoint")
	}
	if strings.TrimSpace(cfg.Phase6Gateway.SpeechSynthesisAddress) == "" {
		return errors.New("phase6 cutover requires Speech Synthesis gRPC endpoint")
	}
	if strings.TrimSpace(cfg.Phase6Gateway.SemanticEOUURL) == "" {
		return errors.New("phase6 cutover requires semantic EOU endpoint")
	}
	if !phase6DependencySecurityTerminates(cfg.Phase6Gateway.SpeechIdentitySecurity) {
		return errors.New("phase6 cutover requires Speech Identity gRPC tls, mtls, or mesh security mode")
	}
	if !phase6DependencySecurityTerminates(cfg.Phase6Gateway.SpeechSynthesisSecurity) {
		return errors.New("phase6 cutover requires Speech Synthesis gRPC tls, mtls, or mesh security mode")
	}
	if err := phase6ProbeCanonicalRuntime(ctx, cfg.AgentRuntime.Address, cfg.AgentRuntime); err != nil {
		return fmt.Errorf("canonical Runtime GatewayRuntimeService unavailable: %w", err)
	}
	if err := phase6ProbeSpeechIdentity(ctx, cfg.Phase6Gateway.SpeechIdentityAddress, cfg.Phase6Gateway.SpeechIdentitySecurity); err != nil {
		return fmt.Errorf("Speech Identity RealtimeSpeechService unavailable: %w", err)
	}
	if err := phase6ProbeSemanticEOU(ctx, cfg.Phase6Gateway.SemanticEOUURL, cfg.Phase6Gateway.SemanticEOUAPIToken); err != nil {
		return fmt.Errorf("Turn Detector semantic EOU unavailable: %w", err)
	}
	if err := phase6ProbeSpeechSynthesis(ctx, cfg.Phase6Gateway.SpeechSynthesisAddress, cfg.Phase6Gateway.SpeechSynthesisSecurity); err != nil {
		return fmt.Errorf("Speech Synthesis SpeechSynthesisService unavailable: %w", err)
	}
	return nil
}

func phase6ProbeSemanticEOU(ctx context.Context, baseURL, token string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(strings.TrimSpace(baseURL), "/")+"/health", nil)
	if err != nil {
		return err
	}
	if token = strings.TrimSpace(token); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("health returned HTTP %d", response.StatusCode)
	}
	return nil
}

func (s *Server) ValidatePhase6CutoverReadiness(ctx context.Context) error {
	if s == nil || !s.config.Phase6Gateway.Cutover() {
		return nil
	}
	if s.phase6InitErr != nil {
		return fmt.Errorf("phase6 durable MySQL unavailable: %w", s.phase6InitErr)
	}
	if s.phase6Store == nil {
		return errors.New("phase6 cutover requires durable MySQL store")
	}
	if err := s.phase6Store.Ready(ctx); err != nil {
		return fmt.Errorf("phase6 durable MySQL not ready: %w", err)
	}
	return ValidatePhase6CutoverReadiness(ctx, s.config)
}

func phase6ProbeCanonicalRuntime(ctx context.Context, address string, agent config.AgentRuntime) error {
	ctx = phase6RuntimeOutgoingContext(ctx, agent.WorkloadID)
	conn, err := phase6RuntimeClientConn(strings.TrimSpace(address), agent)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := phase6CheckGRPCServing(ctx, conn); err != nil {
		return err
	}
	stream, err := gatewayv1.NewGatewayRuntimeServiceClient(conn).OpenRuntimeTurn(ctx)
	if err != nil {
		return phase6ContractProbeError(err)
	}
	_ = stream.CloseSend()
	_, err = stream.Recv()
	if err := phase6RuntimeContractProbeError(err); err != nil {
		return err
	}
	client := gatewayv1.NewGatewayRuntimeServiceClient(conn)
	if _, err := client.GetSurfaceState(ctx, &gatewayv1.GetSurfaceStateRequest{}); err != nil {
		if probeErr := phase6RuntimeContractProbeError(err); probeErr != nil {
			return probeErr
		}
	}
	if _, err := client.SubmitPlaybackTerminal(ctx, &gatewayv1.SubmitPlaybackTerminalRequest{}); err != nil {
		if probeErr := phase6RuntimeContractProbeError(err); probeErr != nil {
			return probeErr
		}
	}
	if _, err := client.SubmitDeviceEffectTerminal(ctx, &gatewayv1.SubmitDeviceEffectTerminalRequest{}); err != nil {
		if probeErr := phase6RuntimeContractProbeError(err); probeErr != nil {
			return probeErr
		}
	}
	return nil
}

func phase6RuntimeContractProbeError(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition:
		return nil
	default:
		return err
	}
}

func phase6ProbeSpeechIdentity(ctx context.Context, address string, security config.Phase6GRPCSecurity) error {
	conn, err := phase6DependencyClientConn(strings.TrimSpace(address), security)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := phase6CheckGRPCServing(ctx, conn); err != nil {
		return err
	}
	stream, err := speechidentityv1.NewRealtimeSpeechServiceClient(conn).Recognize(ctx)
	if err != nil {
		return phase6ContractProbeError(err)
	}
	_ = stream.CloseSend()
	_, err = stream.Recv()
	return phase6ContractProbeError(err)
}

func phase6ProbeSpeechSynthesis(ctx context.Context, address string, security config.Phase6GRPCSecurity) error {
	conn, err := phase6DependencyClientConn(strings.TrimSpace(address), security)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := phase6CheckGRPCServing(ctx, conn); err != nil {
		return err
	}
	stream, err := speechsynthesisv1.NewSpeechSynthesisServiceClient(conn).Synthesize(ctx)
	if err != nil {
		return phase6ContractProbeError(err)
	}
	_ = stream.CloseSend()
	_, err = stream.Recv()
	return phase6ContractProbeError(err)
}

func phase6CheckGRPCServing(ctx context.Context, conn *grpc.ClientConn) error {
	response, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		return fmt.Errorf("gRPC health check failed: %w", err)
	}
	if response.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		return fmt.Errorf("gRPC health status is %s", response.GetStatus().String())
	}
	return nil
}

func phase6ContractProbeError(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return nil
	}
	switch status.Code(err) {
	case codes.InvalidArgument, codes.Unauthenticated, codes.PermissionDenied, codes.FailedPrecondition:
		return nil
	case codes.Unimplemented, codes.DeadlineExceeded, codes.Canceled, codes.Unavailable:
		return err
	default:
		return err
	}
}

func phase6FinalTurnFromSpeechEvent(request phase6.SpeechRequest, event *speechidentityv1.RecognizeEvent) phase6.FinalTurn {
	text := strings.TrimSpace(event.GetText())
	revision := event.GetRevision()
	if revision == 0 {
		revision = 1
	}
	supersedesRevision := uint64(0)
	if revision > 1 {
		supersedesRevision = revision - 1
	}
	audioEpoch := request.AudioEpoch
	utteranceID := firstNonEmpty(event.GetUtteranceId(), fmt.Sprint(event.GetSentenceId()))
	turn := phase6.FinalTurn{
		Scope:              request.Scope,
		AudioEpoch:         audioEpoch,
		Revision:           revision,
		SupersedesRevision: supersedesRevision,
		UtteranceID:        utteranceID,
		TranscriptID:       phase6StableID("transcript", request.Scope.SessionID, audioEpoch, utteranceID, revision),
		Text:               text,
		ContentSHA256:      phase6TextHash(text),
		EOUReason: firstNonEmpty(
			strings.TrimSpace(event.GetDecisionReason()),
			strings.TrimSpace(event.GetQualityReason()),
			"speech_identity_final",
		),
		ASRModelVersion:       strings.TrimSpace(event.GetProvider()),
		SpeechIdentityVersion: phase6.SpeechIdentityVersion,
		VoiceIdentity: phase6.VoiceIdentity{
			SpeakerID:   strings.TrimSpace(event.GetVoiceprintId()),
			Decision:    firstNonEmpty(strings.TrimSpace(event.GetIdentity()), "accepted"),
			Confidence:  event.GetVoiceprintScore(),
			EvidenceSHA: phase6StableID("speech_identity", request.Scope.SessionID, audioEpoch, revision, event.GetUtteranceId(), phase6TextHash(text)),
		},
		ShouldSubmit:   event.GetShouldSubmit(),
		PolicyVersion:  phase6.GatewayPolicyVersion,
		Capability:     request.Capability,
		IdempotencyKey: request.Scope.IdempotencyKey,
	}
	if turn.UtteranceID == "" {
		turn.UtteranceID = phase6StableID("utterance", request.Scope.SessionID, audioEpoch, revision)
	}
	return turn
}

func phase6RuntimeClientConn(address string, agent config.AgentRuntime) (*grpc.ClientConn, error) {
	transportCredentials, err := phase6RuntimeCredentials(agent)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(transportCredentials))
	if err != nil {
		return nil, fmt.Errorf("create canonical Runtime gRPC client: %w", err)
	}
	return conn, nil
}

func phase6RuntimeOutgoingContext(ctx context.Context, workloadID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	outgoing, _ := metadata.FromOutgoingContext(ctx)
	outgoing = outgoing.Copy()
	outgoing.Set(phase6RuntimeWorkloadMetadataKey, strings.TrimSpace(workloadID))
	return metadata.NewOutgoingContext(ctx, outgoing)
}

func phase6RuntimeCredentials(agent config.AgentRuntime) (credentials.TransportCredentials, error) {
	if strings.TrimSpace(agent.TLSCAFile) == "" &&
		strings.TrimSpace(agent.TLSCertificateFile) == "" &&
		strings.TrimSpace(agent.TLSPrivateKeyFile) == "" {
		return insecure.NewCredentials(), nil
	}
	cert, err := tls.LoadX509KeyPair(agent.TLSCertificateFile, agent.TLSPrivateKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load Agent Runtime client certificate: %w", err)
	}
	caPEM, err := os.ReadFile(agent.TLSCAFile)
	if err != nil {
		return nil, fmt.Errorf("read Agent Runtime CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("Agent Runtime CA file contains no PEM certificates")
	}
	return credentials.NewTLS(&tls.Config{
		MinVersion:   tls.VersionTLS12,
		ServerName:   strings.TrimSpace(agent.TLSServerName),
		Certificates: []tls.Certificate{cert},
		RootCAs:      roots,
	}), nil
}

func phase6DependencyClientConn(address string, security config.Phase6GRPCSecurity) (*grpc.ClientConn, error) {
	transportCredentials, err := phase6DependencyCredentials(security)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(strings.TrimSpace(address), grpc.WithTransportCredentials(transportCredentials))
	if err != nil {
		return nil, fmt.Errorf("create Phase6 dependency gRPC client: %w", err)
	}
	return conn, nil
}

func phase6DependencyCredentials(security config.Phase6GRPCSecurity) (credentials.TransportCredentials, error) {
	mode := strings.ToLower(strings.TrimSpace(string(security.Mode)))
	switch mode {
	case "", string(config.Phase6GRPCSecurityInsecure), string(config.Phase6GRPCSecurityMesh):
		if mode == string(config.Phase6GRPCSecurityMesh) {
			if strings.TrimSpace(security.CAFile) != "" ||
				strings.TrimSpace(security.CertificateFile) != "" ||
				strings.TrimSpace(security.PrivateKeyFile) != "" ||
				strings.TrimSpace(security.ServerName) != "" {
				return nil, errors.New("Phase6 dependency mesh mode must not also set app TLS fields")
			}
		}
		return insecure.NewCredentials(), nil
	case string(config.Phase6GRPCSecurityTLS), string(config.Phase6GRPCSecurityMTLS):
	default:
		return nil, fmt.Errorf("unsupported Phase6 dependency gRPC security mode %q", security.Mode)
	}
	if strings.TrimSpace(security.CAFile) == "" || strings.TrimSpace(security.ServerName) == "" {
		return nil, fmt.Errorf("Phase6 dependency gRPC %s requires ca_file and server_name", mode)
	}
	certFile := strings.TrimSpace(security.CertificateFile)
	keyFile := strings.TrimSpace(security.PrivateKeyFile)
	if (certFile == "") != (keyFile == "") {
		return nil, errors.New("Phase6 dependency client certificate and private key must be configured together")
	}
	if mode == string(config.Phase6GRPCSecurityMTLS) && (certFile == "" || keyFile == "") {
		return nil, errors.New("Phase6 dependency gRPC mtls requires client certificate and private key")
	}
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: strings.TrimSpace(security.ServerName),
	}
	caPEM, err := os.ReadFile(strings.TrimSpace(security.CAFile))
	if err != nil {
		return nil, fmt.Errorf("read Phase6 dependency CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("Phase6 dependency CA file contains no PEM certificates")
	}
	tlsConfig.RootCAs = roots
	if certFile != "" || keyFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("load Phase6 dependency client certificate: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}
	if mode == string(config.Phase6GRPCSecurityMTLS) && len(tlsConfig.Certificates) == 0 {
		return nil, errors.New("Phase6 dependency mTLS requires client certificate and private key")
	}
	return credentials.NewTLS(tlsConfig), nil
}

func phase6DependencySecurityTerminates(security config.Phase6GRPCSecurity) bool {
	switch strings.ToLower(strings.TrimSpace(string(security.Mode))) {
	case string(config.Phase6GRPCSecurityTLS), string(config.Phase6GRPCSecurityMTLS), string(config.Phase6GRPCSecurityMesh):
		return true
	default:
		return false
	}
}

func phase6GatewayTurnCommand(turn phase6.RuntimeTurn, workloadID string, deadlineUnixMS int64, supportRequired bool) (*gatewayv1.GatewayRuntimeCommand, error) {
	if err := turn.ValidateFinalOnly(); err != nil {
		return nil, err
	}
	scope := runtimeTurnScope(turn)
	accepted := turn.AcceptedByGatewayUnixMS
	if accepted == 0 {
		accepted = time.Now().UTC().UnixMilli()
	}
	runtimeContext := phase6RequestContextPB(scope, workloadID, deadlineUnixMS)
	// Use the registry-backed capability snapshot, not a client-supplied alias,
	// so Runtime can resolve product-scoped Control bindings for this turn.
	if productID := strings.TrimSpace(turn.DeviceCapabilitySnapshot.ProductID); productID != "" {
		runtimeContext.Baggage = map[string]string{"product_id": productID}
	}
	// This decision is supplied only by the immutable authenticated Session.
	// No transcript, device catalog, or device-supplied attribute can clear it.
	if supportRequired {
		if runtimeContext.Baggage == nil {
			runtimeContext.Baggage = map[string]string{}
		}
		runtimeContext.Baggage["support_required"] = "true"
	}
	modality := commonv1.InputModality_INPUT_MODALITY_VOICE
	var speech *gatewayv1.SpeechEvidence
	if turn.Modality == phase6.RuntimeInputModalityEvent {
		modality = commonv1.InputModality_INPUT_MODALITY_EVENT
	} else {
		speech = &gatewayv1.SpeechEvidence{
			AudioEpoch: turn.Speech.AudioEpoch, FinalRevision: turn.Speech.FinalRevision,
			SupersedesRevision: turn.Speech.SupersedesRevision, TranscriptId: turn.Speech.TranscriptID,
			SpeakerProfileId: turn.Speech.SpeakerProfileID, SpeakerConfidence: turn.Speech.SpeakerConfidence,
			EouReason: turn.Speech.EOUReason, AsrModelVersion: turn.Speech.ASRModelVersion,
			SpeechIdentityVersion: turn.Speech.SpeechIdentityVersion,
		}
	}
	return &gatewayv1.GatewayRuntimeCommand{
		Context:    runtimeContext,
		GatewaySeq: 1,
		Body: &gatewayv1.GatewayRuntimeCommand_Turn{Turn: &gatewayv1.GatewayTurn{
			FinalTurnId:              turn.FinalTurnID,
			ConversationId:           firstNonEmpty(turn.ConversationID, turn.SessionID),
			ClientTurnId:             firstNonEmpty(turn.ClientTurnID, turn.TurnID),
			Modality:                 modality,
			Input:                    []*commonv1.ContentPart{{Value: &commonv1.ContentPart_Text{Text: strings.TrimSpace(turn.Text)}}},
			InputSha256:              firstNonEmpty(turn.InputSHA256, turn.TextSHA256, phase6TextHash(turn.Text)),
			DeviceCapabilitySnapshot: phase6CapabilitySnapshotPB(turn.DeviceCapabilitySnapshot, scope),
			AcceptedByGatewayUnixMs:  accepted,
			SurfaceId:                firstNonEmpty(turn.SurfaceID, phase6StableID("surface", turn.SessionID)),
			SurfaceRevision:          turn.SurfaceRevision,
			ResumeAfterDeliverySeq:   turn.ResumeAfterDeliverySeq,
			Speech:                   speech,
		}},
	}, nil
}

func phase6RequestContextPB(scope phase6.Scope, workloadID string, deadlineUnixMS int64) *commonv1.RequestContext {
	if deadlineUnixMS == 0 {
		deadlineUnixMS = time.Now().Add(config.DefaultPhase6RequestTimeout).UnixMilli()
	}
	return &commonv1.RequestContext{
		RequestId:       scope.RequestID,
		TraceId:         scope.TraceID,
		Traceparent:     scope.Traceparent,
		TenantId:        scope.TenantID,
		SubjectId:       scope.SubjectID,
		DeviceId:        scope.DeviceID,
		SessionId:       scope.SessionID,
		RunId:           scope.RunID,
		TurnId:          scope.TurnID,
		IdempotencyKey:  scope.IdempotencyKey,
		DeadlineUnixMs:  deadlineUnixMS,
		ContractVersion: firstNonEmpty(scope.ContractVersion, phase6.GatewayPolicyVersion),
		Locale:          firstNonEmpty(scope.Locale, "zh-CN"),
		Caller: &commonv1.CallerIdentity{
			PrincipalId:   strings.TrimSpace(workloadID),
			PrincipalType: "WORKLOAD",
			WorkloadId:    strings.TrimSpace(workloadID),
		},
	}
}

func phase6CapabilitySnapshotPB(snapshot phase6.CapabilitySnapshot, scope phase6.Scope) *gatewayv1.DeviceCapabilitySnapshot {
	dto := snapshot.DTO(scope)
	cards := make([]*gatewayv1.DeviceCapabilityCard, 0, len(dto.Capabilities))
	for _, card := range dto.Capabilities {
		cards = append(cards, &gatewayv1.DeviceCapabilityCard{
			CapabilityKey:       card.CapabilityKey,
			Version:             card.Version,
			DisplayName:         card.DisplayName,
			SupportedOperations: append([]string(nil), card.SupportedOperations...),
			SafetyPolicyHash:    card.SafetyPolicyHash,
			TtlMs:               card.TTLMS,
			SchemaHash:          card.SchemaHash,
		})
	}
	tools := make([]*gatewayv1.DeviceToolDescriptor, 0, len(dto.Tools))
	for _, tool := range dto.Tools {
		inputSchema, err := structpb.NewStruct(tool.InputSchema)
		if err != nil {
			continue
		}
		tools = append(tools, &gatewayv1.DeviceToolDescriptor{
			Name: tool.Name, Version: tool.Version, Description: tool.Description, InputSchema: inputSchema,
			SideEffect: phase6DeviceToolSideEffect(tool.SideEffect), ApprovalRequired: tool.ApprovalRequired,
			DefaultTimeoutMs: tool.DefaultTimeoutMS, MaxTimeoutMs: tool.MaximumTimeoutMS, ModelExposure: tool.ModelExposure,
		})
	}
	return &gatewayv1.DeviceCapabilitySnapshot{
		SnapshotId: dto.SnapshotID,
		Subject: &commonv1.SubjectRef{
			TenantId:  dto.Subject.TenantID,
			SubjectId: dto.Subject.SubjectID,
			DeviceId:  dto.Subject.DeviceID,
			SessionId: dto.Subject.SessionID,
			ProductId: dto.Subject.ProductID,
			CohortKey: dto.Subject.CohortKey,
		},
		GatewayInstanceId:    dto.GatewayInstanceID,
		ConnectionEpoch:      dto.ConnectionEpoch,
		ProductKey:           dto.ProductKey,
		DeviceCatalogVersion: dto.DeviceCatalogVersion,
		Capabilities:         cards,
		ContentSha256:        dto.ContentSHA256,
		CapturedUnixMs:       dto.CapturedUnixMS,
		Tools:                tools,
	}
}

func phase6DeviceToolSideEffect(value string) commonv1.SideEffect {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "READ_ONLY":
		return commonv1.SideEffect_SIDE_EFFECT_READ_ONLY
	case "IDEMPOTENT_WRITE":
		return commonv1.SideEffect_SIDE_EFFECT_IDEMPOTENT_WRITE
	case "NON_IDEMPOTENT":
		return commonv1.SideEffect_SIDE_EFFECT_NON_IDEMPOTENT
	default:
		return commonv1.SideEffect_SIDE_EFFECT_UNSPECIFIED
	}
}

func phase6RuntimeEventFromGateway(event *gatewayv1.GatewayRuntimeEvent, turn phase6.RuntimeTurn) (phase6.RuntimeEvent, bool, error) {
	if event == nil {
		return phase6.RuntimeEvent{}, false, nil
	}
	if failure := event.GetError(); failure != nil && failure.GetCode() != commonv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		return phase6.RuntimeEvent{}, false, fmt.Errorf("canonical Runtime error %s: %s", failure.GetReasonCode(), failure.GetMessage())
	}
	runtimeRunID := firstNonEmpty(strings.TrimSpace(event.GetContext().GetRunId()), turn.RunID)
	runtimeTurnID := firstNonEmpty(strings.TrimSpace(event.GetContext().GetTurnId()), turn.TurnID)
	if surface := event.GetSurfaceEvent(); surface != nil {
		canonicalTurn := turn
		canonicalTurn.RunID = runtimeRunID
		canonicalTurn.TurnID = runtimeTurnID
		mapped := phase6SurfaceEventFromGateway(surface, canonicalTurn)
		return phase6.RuntimeEvent{Type: phase6.RuntimeEventSurface, RunID: runtimeRunID, TurnID: runtimeTurnID, Surface: &mapped, OccurredUnixMS: mapped.CreatedUnixMS}, true, nil
	}
	if tts := event.GetTtsRequest(); tts != nil {
		text := phase6.NormalizePresentationText(tts.GetText())
		if text == "" {
			return phase6.RuntimeEvent{}, false, nil
		}
		presentation := phase6PresentationFromGateway(tts.GetPresentationIntent())
		// Same logical output spans multiple deliveries. Segment identity must
		// not cancel a gesture already running in that output on the device.
		outputID := phase6StableID("output", runtimeRunID, runtimeTurnID, firstNonEmpty(tts.GetOutputId(), tts.GetOutputSegmentId()))
		presentation.IntentID = firstNonEmpty(event.GetEventId(), phase6StableID("presentation", runtimeRunID, runtimeTurnID, event.GetRuntimeSeq()))
		presentation.SourceOutputID = outputID
		presentation.SourceSegmentID = tts.GetOutputSegmentId()
		output := phase6.TextOutput{
			OutputLane:       tts.GetOutputLane().String(),
			OutputID:         outputID,
			OutputSegmentID:  firstNonEmpty(tts.GetOutputSegmentId(), phase6StableID("segment", runtimeRunID, runtimeTurnID, event.GetRuntimeSeq())),
			Text:             text,
			TextSHA256:       phase6TextHash(text),
			Final:            true,
			ContinuePlayback: tts.FinalSentence != nil && !tts.GetFinalSentence(),
			SuppressSurface:  true,
			// New semantics must receive a typed non-execution terminal while
			// the scheduler is unavailable, not silently disappear with TTS.
			SuppressDeviceEffect: presentation.SentenceExpression == nil,
		}
		occurred := time.Now().UTC().UnixMilli()
		var emoji *phase6.EmojiExpression
		if e := tts.GetEmojiExpression(); e != nil {
			emoji = &phase6.EmojiExpression{ContractVersion: e.GetContractVersion(), MarkerID: e.GetMarkerId(), Emoji: e.GetEmoji(), ParserVersion: e.GetParserVersion(), MappingVersion: e.GetMappingVersion(), SourceEventSeq: e.GetSourceEventSeq(), SourceTextSHA256: e.GetSourceTextSha256(), ValidUntilUnixMS: e.GetValidUntilUnixMs()}
		}
		return phase6.RuntimeEvent{Type: phase6.RuntimeEventOutput, RunID: runtimeRunID, TurnID: runtimeTurnID, Output: output, Presentation: &presentation, Emoji: emoji, OccurredUnixMS: occurred}, true, nil
	}
	if command := event.GetDeviceEffectCommand(); command != nil {
		presentation := phase6PresentationFromGateway(command.GetPresentationIntent())
		presentation.IntentID = firstNonEmpty(event.GetEventId(), phase6StableID("presentation", runtimeRunID, runtimeTurnID, event.GetRuntimeSeq()))
		presentation.SourceSegmentID = command.GetOutputSegmentId()
		output := phase6.TextOutput{
			OutputID:        phase6StableID("output", runtimeRunID, runtimeTurnID, command.GetOutputSegmentId()),
			OutputSegmentID: command.GetOutputSegmentId(),
			TextSHA256:      phase6TextHash(command.GetOutputSegmentId()),
			Final:           true,
		}
		return phase6.RuntimeEvent{Type: phase6.RuntimeEventPresentation, RunID: runtimeRunID, TurnID: runtimeTurnID, Output: output, Presentation: &presentation, OccurredUnixMS: time.Now().UTC().UnixMilli()}, true, nil
	}
	return phase6.RuntimeEvent{}, false, nil
}

func phase6SurfaceEventFromGateway(surface *gatewayv1.SurfaceEvent, turn phase6.RuntimeTurn) phase6.SurfaceEvent {
	text := phase6.NormalizePresentationText(phase6SurfaceText(surface))
	return phase6.SurfaceEvent{
		Version:         phase6.SurfaceEventVersion,
		Type:            phase6.SurfaceEventOutput,
		SurfaceEventID:  surface.GetSurfaceEventId(),
		SurfaceID:       surface.GetSurfaceId(),
		SurfaceKind:     surface.GetKind().String(),
		Operation:       surface.GetOperation().String(),
		SegmentRevision: surface.GetSegmentRevision(),
		ModelVisible:    surface.GetModelVisible(),
		UserVisible:     surface.GetUserVisible(),
		RequestID:       turn.RequestID,
		TraceID:         turn.TraceID,
		DeviceID:        turn.DeviceID,
		SessionID:       turn.SessionID,
		RunID:           turn.RunID,
		TurnID:          turn.TurnID,
		OutputID:        phase6StableID("output", turn.RunID, turn.TurnID, surface.GetOutputSegmentId()),
		OutputSegmentID: surface.GetOutputSegmentId(),
		Text:            text,
		TextSHA256:      firstNonEmpty(phase6TextHash(text), surface.GetSurfaceEventId()),
		CreatedUnixMS:   firstNonZeroInt64(surface.GetOccurredUnixMs(), time.Now().UTC().UnixMilli()),
	}
}

func phase6SurfaceText(surface *gatewayv1.SurfaceEvent) string {
	if surface == nil {
		return ""
	}
	for _, content := range surface.GetContent() {
		if text := strings.TrimSpace(content.GetText()); text != "" {
			return text
		}
	}
	return ""
}

func phase6PresentationFromGateway(intent *affectivev1.PresentationIntent) phase6.PresentationIntent {
	if intent == nil {
		return phase6.PresentationIntent{
			ScreenExpression: "SCREEN_EXPRESSION_NEUTRAL",
			VoiceStyle:       "VOICE_STYLE_NEUTRAL",
			MotionCue:        "MOTION_CUE_NONE",
			PolicyVersion:    phase6.GatewayPolicyVersion,
		}
	}
	presentation := phase6.PresentationIntent{
		Confidence:       intent.GetConfidence(),
		ValidUntilUnixMS: intent.GetValidUntilUnixMs(),
		PolicyVersion:    firstNonEmpty(intent.GetPolicyVersion(), phase6.GatewayPolicyVersion),
	}
	if screen := intent.GetScreen(); screen != nil {
		presentation.ScreenExpression = screen.GetExpression().String()
	}
	if voice := intent.GetVoice(); voice != nil {
		presentation.VoiceStyle = voice.GetStyle().String()
	}
	if motion := intent.GetMotion(); motion != nil {
		presentation.MotionCue = motion.GetCue().String()
	}
	if expression := intent.GetSentenceExpression(); expression != nil {
		presentation.SentenceExpression = &phase6.SentenceExpression{
			ContractVersion:  expression.GetContractVersion(),
			Intent:           expression.GetIntent().String(),
			ActionConstraint: expression.GetActionConstraint().String(),
			ValidUntilUnixMS: expression.GetValidUntilUnixMs(),
		}
	}
	presentation.ScreenExpression = firstNonEmpty(presentation.ScreenExpression, "SCREEN_EXPRESSION_NEUTRAL")
	presentation.VoiceStyle = firstNonEmpty(presentation.VoiceStyle, "VOICE_STYLE_NEUTRAL")
	presentation.MotionCue = firstNonEmpty(presentation.MotionCue, "MOTION_CUE_NONE")
	return presentation
}

func deadlineUnixMS(ctx context.Context) int64 {
	if ctx != nil {
		if deadline, ok := ctx.Deadline(); ok {
			return deadline.UnixMilli()
		}
	}
	return time.Now().Add(config.DefaultPhase6RequestTimeout).UnixMilli()
}

func phase6SynthesisEmotion(intent phase6.SpeechIntent) string {
	style := strings.ToUpper(strings.TrimSpace(firstNonEmpty(intent.SemanticVoiceStyle, intent.Presentation.VoiceStyle)))
	switch style {
	case "VOICE_STYLE_BRIGHT", "BRIGHT", "HAPPY", "SCREEN_EXPRESSION_HAPPY":
		return "happy"
	case "VOICE_STYLE_CURIOUS", "CURIOUS", "SCREEN_EXPRESSION_CURIOUS":
		return "curious"
	case "VOICE_STYLE_GENTLE", "GENTLE":
		return "gentle"
	case "VOICE_STYLE_CALM", "CALM":
		return "calm"
	default:
		return "neutral"
	}
}

func phase6SynthesisTerminal(intent phase6.SpeechIntent, chunks, totalBytes uint64, status phase6.TerminalStatus, reason string) phase6.TerminalRecord {
	now := time.Now().UTC()
	total := int(totalBytes)
	return phase6.TerminalRecord{
		Kind:            phase6.TerminalKindTTS,
		Status:          status,
		ReasonCode:      firstNonEmpty(strings.TrimSpace(reason), strings.ToLower(string(status))),
		ActionID:        "tts",
		OutputID:        intent.OutputID,
		OutputSegmentID: intent.OutputSegmentID,
		DeliveryID:      intent.DeliveryID,
		SynthesisID:     intent.SynthesisID,
		Generation:      firstNonZeroUint64(intent.PlaybackGeneration, intent.Execution.Generation, 1),
		AudioEpoch:      intent.AudioEpoch,
		StartedUnixMS:   firstNonZeroInt64(intent.Execution.StartedUnixMS, now.UnixMilli()),
		CompletedUnixMS: now.UnixMilli(),
		DurationMS:      now.Sub(time.UnixMilli(firstNonZeroInt64(intent.Execution.StartedUnixMS, now.UnixMilli()))).Milliseconds(),
		TotalChunks:     chunks,
		TotalBytes:      total,
		Unevaluable:     status == phase6.TerminalStatusUnevaluable,
	}.WithScope(intent.Scope)
}

func submitPhase6PlaybackTerminalToRuntime(ctx context.Context, session *Session, terminal phase6.TerminalRecord) error {
	if isExternalSpeechRun(terminal.RunID) {
		return nil
	}
	if session == nil || session.server == nil || !session.server.config.Phase6Gateway.Enabled() ||
		!phase6.IsFinalStatus(terminal.Status) {
		return nil
	}
	return session.server.submitPhase6RuntimeTerminal(ctx, terminal)
}

func submitPhase6DeviceEffectTerminalToRuntime(ctx context.Context, session *Session, terminal phase6.TerminalRecord) error {
	if session == nil || session.server == nil || !session.server.config.Phase6Gateway.Enabled() ||
		!phase6.IsFinalStatus(terminal.Status) {
		return nil
	}
	return session.server.submitPhase6RuntimeTerminal(ctx, terminal)
}

func (s *Server) submitPhase6RuntimeTerminal(ctx context.Context, terminal phase6.TerminalRecord) error {
	if s == nil || !s.config.Phase6Gateway.Enabled() || !phase6.IsFinalStatus(terminal.Status) {
		return nil
	}
	if owned, err := s.ls26UplinkOwnsTerminal(ctx, terminal); err != nil {
		return err
	} else if owned {
		if s.phase6Store == nil {
			return nil
		}
		return s.phase6Store.MarkRuntimeTerminalDeadLetter(ctx, terminal, "impo_owned_local_receipt_only")
	}
	var err error
	switch terminal.Kind {
	case phase6.TerminalKindPlayback:
		err = s.submitPhase6PlaybackTerminalRPC(ctx, terminal)
	case phase6.TerminalKindDeviceEffect:
		err = s.submitPhase6DeviceEffectTerminalRPC(ctx, terminal)
	case phase6.TerminalKindDeviceTool:
		err = s.submitPhase6DeviceToolTerminalRPC(ctx, terminal)
	default:
		return fmt.Errorf("unsupported phase6 Runtime terminal kind %q", terminal.Kind)
	}
	if err != nil {
		if s.phase6Store != nil {
			markCtx, cancel := context.WithTimeout(context.Background(), phase6RuntimeTerminalStoreTimeout)
			var markErr error
			if phase6RuntimeTerminalPermanentError(err) {
				markErr = s.phase6Store.MarkRuntimeTerminalDeadLetter(markCtx, terminal, err.Error())
			} else {
				nextAttempt := time.Now().UTC().Add(phase6RuntimeTerminalRetryDelay)
				markErr = s.phase6Store.MarkRuntimeTerminalAttempt(markCtx, terminal, err.Error(), nextAttempt)
			}
			cancel()
			if markErr != nil {
				return errors.Join(err, markErr)
			}
			if phase6RuntimeTerminalPermanentError(err) {
				return errors.Join(errPhase6RuntimeTerminalDeadLettered, err)
			}
		}
		return err
	}
	if s.phase6Store == nil {
		return phase6.ErrMissingPort
	}
	markCtx, cancel := context.WithTimeout(context.Background(), phase6RuntimeTerminalStoreTimeout)
	defer cancel()
	return s.phase6Store.MarkRuntimeTerminalSubmitted(markCtx, terminal)
}

func (s *Server) submitPhase6DeviceToolTerminalRPC(ctx context.Context, terminal phase6.TerminalRecord) error {
	cfg := s.config
	ctx = phase6RuntimeOutgoingContext(ctx, cfg.AgentRuntime.WorkloadID)
	if !cfg.AgentRuntime.Enabled || strings.TrimSpace(cfg.AgentRuntime.Address) == "" {
		return errors.New("canonical Runtime gRPC endpoint unconfigured")
	}
	conn, err := phase6RuntimeClientConn(cfg.AgentRuntime.Address, cfg.AgentRuntime)
	if err != nil {
		return err
	}
	defer conn.Close()
	response, err := gatewayv1.NewGatewayRuntimeServiceClient(conn).SubmitDeviceToolTerminal(ctx, &gatewayv1.SubmitDeviceToolTerminalRequest{
		Context:  phase6RequestContextPB(phase6TerminalScope(terminal), cfg.AgentRuntime.WorkloadID, deadlineUnixMS(ctx)),
		Terminal: phase6DeviceToolTerminalPB(terminal),
	})
	if err != nil {
		return err
	}
	if response.GetAccepted() {
		s.trace(ctx, "device_gateway.phase6.device_tool_terminal.runtime_submitted", terminal.SessionID, map[string]any{
			"action_id": terminal.ActionID, "status": string(terminal.Status),
			"resource_id": response.GetResourceId(), "version": response.GetVersion(), "policy": phase6.GatewayPolicyVersion,
		})
		return nil
	}
	reason := "runtime_rejected_device_tool_terminal"
	if response.GetError() != nil {
		reason = firstNonEmpty(response.GetError().GetReasonCode(), reason)
	}
	return fmt.Errorf("runtime rejected device tool terminal: %s", reason)
}

func phase6RuntimeTerminalPermanentError(err error) bool {
	switch status.Code(err) {
	case codes.AlreadyExists, codes.FailedPrecondition:
		return true
	default:
		return false
	}
}

func (s *Server) submitPhase6PlaybackTerminalRPC(ctx context.Context, terminal phase6.TerminalRecord) error {
	cfg := s.config
	ctx = phase6RuntimeOutgoingContext(ctx, cfg.AgentRuntime.WorkloadID)
	if !cfg.AgentRuntime.Enabled || strings.TrimSpace(cfg.AgentRuntime.Address) == "" {
		s.warn(ctx, "device_gateway.phase6.playback_terminal.runtime_submit_unevaluable", terminal.SessionID, map[string]any{
			"reason": "canonical_runtime_grpc_endpoint_unconfigured",
			"status": string(phase6.TerminalStatusUnevaluable),
			"policy": phase6.GatewayPolicyVersion,
		})
		return errors.New("canonical Runtime gRPC endpoint unconfigured")
	}
	conn, err := phase6RuntimeClientConn(cfg.AgentRuntime.Address, cfg.AgentRuntime)
	if err != nil {
		s.warn(ctx, "device_gateway.phase6.playback_terminal.runtime_submit_failed", terminal.SessionID, map[string]any{
			"error": err.Error(), "status": string(terminal.Status), "policy": phase6.GatewayPolicyVersion,
			"run_id": terminal.RunID, "turn_id": terminal.TurnID,
			"playback_id": terminal.PlaybackID, "delivery_id": terminal.DeliveryID,
		})
		return err
	}
	defer conn.Close()
	scope := phase6TerminalScope(terminal)
	response, err := gatewayv1.NewGatewayRuntimeServiceClient(conn).SubmitPlaybackTerminal(ctx, &gatewayv1.SubmitPlaybackTerminalRequest{
		Context:  phase6RequestContextPB(scope, cfg.AgentRuntime.WorkloadID, deadlineUnixMS(ctx)),
		Terminal: phase6PlaybackTerminalPB(terminal),
	})
	if err != nil {
		s.warn(ctx, "device_gateway.phase6.playback_terminal.runtime_submit_failed", terminal.SessionID, map[string]any{
			"error": err.Error(), "status": string(terminal.Status), "policy": phase6.GatewayPolicyVersion,
			"run_id": terminal.RunID, "turn_id": terminal.TurnID,
			"playback_id": terminal.PlaybackID, "delivery_id": terminal.DeliveryID,
		})
		return err
	}
	if response.GetAccepted() {
		s.trace(ctx, "device_gateway.phase6.playback_terminal.runtime_submitted", terminal.SessionID, map[string]any{
			"playback_id": terminal.PlaybackID, "status": string(terminal.Status),
			"resource_id": response.GetResourceId(), "version": response.GetVersion(),
			"policy": phase6.GatewayPolicyVersion,
		})
		return nil
	}
	reason := "runtime_rejected_playback_terminal"
	if response.GetError() != nil {
		reason = firstNonEmpty(response.GetError().GetReasonCode(), reason)
	}
	s.warn(ctx, "device_gateway.phase6.playback_terminal.runtime_rejected", terminal.SessionID, map[string]any{
		"playback_id": terminal.PlaybackID, "status": string(terminal.Status),
		"reason": reason, "policy": phase6.GatewayPolicyVersion,
	})
	return fmt.Errorf("runtime rejected playback terminal: %s", reason)
}

func (s *Server) submitPhase6DeviceEffectTerminalRPC(ctx context.Context, terminal phase6.TerminalRecord) error {
	cfg := s.config
	ctx = phase6RuntimeOutgoingContext(ctx, cfg.AgentRuntime.WorkloadID)
	if !cfg.AgentRuntime.Enabled || strings.TrimSpace(cfg.AgentRuntime.Address) == "" {
		s.warn(ctx, "device_gateway.phase6.device_effect_terminal.runtime_submit_unevaluable", terminal.SessionID, map[string]any{
			"reason": "canonical_runtime_grpc_endpoint_unconfigured",
			"status": string(phase6.TerminalStatusUnevaluable),
			"policy": phase6.GatewayPolicyVersion,
		})
		return errors.New("canonical Runtime gRPC endpoint unconfigured")
	}
	conn, err := phase6RuntimeClientConn(cfg.AgentRuntime.Address, cfg.AgentRuntime)
	if err != nil {
		s.warn(ctx, "device_gateway.phase6.device_effect_terminal.runtime_submit_failed", terminal.SessionID, map[string]any{
			"error": err.Error(), "status": string(terminal.Status), "policy": phase6.GatewayPolicyVersion,
			"run_id": terminal.RunID, "turn_id": terminal.TurnID,
			"effect_id": terminal.EffectID, "command_id": terminal.CommandID,
		})
		return err
	}
	defer conn.Close()
	scope := phase6TerminalScope(terminal)
	response, err := gatewayv1.NewGatewayRuntimeServiceClient(conn).SubmitDeviceEffectTerminal(ctx, &gatewayv1.SubmitDeviceEffectTerminalRequest{
		Context:  phase6RequestContextPB(scope, cfg.AgentRuntime.WorkloadID, deadlineUnixMS(ctx)),
		Terminal: phase6DeviceEffectTerminalPB(terminal),
	})
	if err != nil {
		s.warn(ctx, "device_gateway.phase6.device_effect_terminal.runtime_submit_failed", terminal.SessionID, map[string]any{
			"error": err.Error(), "status": string(terminal.Status), "policy": phase6.GatewayPolicyVersion,
			"run_id": terminal.RunID, "turn_id": terminal.TurnID,
			"effect_id": terminal.EffectID, "command_id": terminal.CommandID,
		})
		return err
	}
	if response.GetAccepted() {
		s.trace(ctx, "device_gateway.phase6.device_effect_terminal.runtime_submitted", terminal.SessionID, map[string]any{
			"effect_id": terminal.EffectID, "status": string(terminal.Status),
			"resource_id": response.GetResourceId(), "version": response.GetVersion(),
			"policy": phase6.GatewayPolicyVersion,
		})
		return nil
	}
	reason := "runtime_rejected_device_effect_terminal"
	if response.GetError() != nil {
		reason = firstNonEmpty(response.GetError().GetReasonCode(), reason)
	}
	s.warn(ctx, "device_gateway.phase6.device_effect_terminal.runtime_rejected", terminal.SessionID, map[string]any{
		"effect_id": terminal.EffectID, "status": string(terminal.Status),
		"reason": reason, "policy": phase6.GatewayPolicyVersion,
	})
	return fmt.Errorf("runtime rejected device effect terminal: %s", reason)
}

func phase6PlaybackTerminalPB(terminal phase6.TerminalRecord) *gatewayv1.PlaybackTerminal {
	return &gatewayv1.PlaybackTerminal{
		PlaybackId:        firstNonEmpty(terminal.PlaybackID, phase6StableID("playback", terminal.SessionID, terminal.OutputSegmentID, terminal.Generation)),
		SynthesisId:       terminal.SynthesisID,
		OutputSegmentId:   terminal.OutputSegmentID,
		UtteranceId:       terminal.UtteranceID,
		SentenceSeq:       firstNonZeroUint64(terminal.SentenceSeq, terminal.Generation, 1),
		GatewayInstanceId: terminal.GatewayInstanceID,
		ConnectionEpoch:   firstNonEmpty(terminal.ConnectionEpochToken, fmt.Sprint(terminal.ConnectionEpoch)),
		Terminal:          phase6TerminalFencePB(terminal),
	}
}

func phase6DeviceEffectTerminalPB(terminal phase6.TerminalRecord) *gatewayv1.DeviceEffectTerminal {
	return &gatewayv1.DeviceEffectTerminal{
		EffectId:          firstNonEmpty(terminal.EffectID, terminal.CommandID),
		OutputSegmentId:   terminal.OutputSegmentID,
		CapabilityKey:     terminal.CapabilityKey,
		CapabilityVersion: firstNonEmpty(terminal.CapabilityVersion, phase6.GatewayPolicyVersion),
		GatewayInstanceId: terminal.GatewayInstanceID,
		ConnectionEpoch:   firstNonEmpty(terminal.ConnectionEpochToken, fmt.Sprint(terminal.ConnectionEpoch)),
		Terminal:          phase6TerminalFencePB(terminal),
	}
}

func phase6TerminalFencePB(terminal phase6.TerminalRecord) *commonv1.TerminalFence {
	terminalUnixMS := firstNonZeroInt64(terminal.CompletedUnixMS, time.Now().UTC().UnixMilli())
	return &commonv1.TerminalFence{
		TerminalGeneration: firstNonZeroUint64(terminal.Generation, 1),
		FenceToken: firstNonEmpty(
			terminal.IdempotencyKey,
			terminal.ConnectionEpochToken,
			fmt.Sprint(terminal.ConnectionEpoch),
		),
		Status:         phase6TerminalActionStatus(terminal.Status),
		Terminal:       phase6.IsFinalStatus(terminal.Status),
		ResultSha256:   phase6StableID("terminal_result", terminal.Kind, terminal.Status, terminal.ReasonCode, terminal.OutputID, terminal.OutputSegmentID, terminal.Generation, terminal.ConnectionEpoch),
		TerminalUnixMs: terminalUnixMS,
		Error:          phase6TerminalErrorPB(terminal),
	}
}

func phase6TerminalActionStatus(status phase6.TerminalStatus) commonv1.ActionStatus {
	switch status {
	case phase6.TerminalStatusAccepted:
		return commonv1.ActionStatus_ACTION_STATUS_DISPATCHED
	case phase6.TerminalStatusCompleted:
		return commonv1.ActionStatus_ACTION_STATUS_SUCCEEDED
	case phase6.TerminalStatusFailed:
		return commonv1.ActionStatus_ACTION_STATUS_FAILED
	case phase6.TerminalStatusCancelled:
		return commonv1.ActionStatus_ACTION_STATUS_CANCELLED
	case phase6.TerminalStatusTimedOut:
		return commonv1.ActionStatus_ACTION_STATUS_TIMED_OUT
	default:
		return commonv1.ActionStatus_ACTION_STATUS_UNKNOWN
	}
}

func phase6TerminalErrorPB(terminal phase6.TerminalRecord) *commonv1.ErrorStatus {
	switch terminal.Status {
	case phase6.TerminalStatusDowngraded:
		return &commonv1.ErrorStatus{
			Code:         commonv1.ErrorCode_ERROR_CODE_DEPENDENCY_UNAVAILABLE,
			Message:      "phase6 terminal downgraded",
			Fallbackable: true,
			ReasonCode:   firstNonEmpty(terminal.ReasonCode, "terminal_downgraded"),
		}
	case phase6.TerminalStatusFailed:
		return &commonv1.ErrorStatus{
			Code:       commonv1.ErrorCode_ERROR_CODE_INTERNAL,
			Message:    "phase6 terminal failed",
			ReasonCode: firstNonEmpty(terminal.ReasonCode, "terminal_failed"),
		}
	case phase6.TerminalStatusTimedOut:
		return &commonv1.ErrorStatus{
			Code:         commonv1.ErrorCode_ERROR_CODE_DEADLINE_EXCEEDED,
			Message:      "phase6 terminal timed out",
			Fallbackable: true,
			ReasonCode:   firstNonEmpty(terminal.ReasonCode, "terminal_timed_out"),
		}
	case phase6.TerminalStatusCancelled:
		return &commonv1.ErrorStatus{
			Code:       commonv1.ErrorCode_ERROR_CODE_CANCELLED,
			Message:    "phase6 terminal cancelled",
			ReasonCode: firstNonEmpty(terminal.ReasonCode, "terminal_cancelled"),
		}
	case phase6.TerminalStatusUnevaluable:
		return &commonv1.ErrorStatus{
			Code:         commonv1.ErrorCode_ERROR_CODE_DEPENDENCY_UNAVAILABLE,
			Message:      "phase6 terminal unevaluable",
			Fallbackable: true,
			ReasonCode:   firstNonEmpty(terminal.ReasonCode, "terminal_unevaluable"),
		}
	default:
		return nil
	}
}

func phase6TerminalScope(terminal phase6.TerminalRecord) phase6.Scope {
	if terminal.OriginalScope != nil {
		return *terminal.OriginalScope
	}
	return phase6.Scope{
		RequestID:         terminal.RequestID,
		TraceID:           terminal.TraceID,
		DeviceID:          terminal.DeviceID,
		SessionID:         terminal.SessionID,
		RunID:             terminal.RunID,
		TurnID:            terminal.TurnID,
		GatewayInstanceID: terminal.GatewayInstanceID,
		ContractVersion:   firstNonEmpty(terminal.PolicyVersion, phase6.GatewayPolicyVersion),
		IdempotencyKey:    terminal.IdempotencyKey,
		ConnectionEpoch:   terminal.ConnectionEpoch,
	}
}

type phase6SessionPlaybackPort struct {
	session *Session
}

type phase6SessionPlaybackStream struct {
	session    *Session
	request    phase6.PlaybackRequest
	tts        *agentv1.TtsText
	sampleRate uint32
	channels   uint32
	codec      string
	chunks     uint64
	bytes      int
	finished   bool
}

func (s *phase6SessionPlaybackStream) SentenceAudioIdentity() (phase6.PlaybackAudioIdentity, error) {
	if s == nil || s.session == nil || s.tts == nil || s.chunks == 0 || s.finished {
		return phase6.PlaybackAudioIdentity{}, phase6.ErrMissingPort
	}
	if err := s.session.validatePhase6PhysicalPlayback(s.tts); err != nil {
		return phase6.PlaybackAudioIdentity{}, err
	}
	return phase6.PlaybackAudioIdentity{DeliveryID: s.tts.GetDeliveryId(), RunID: s.tts.GetExecution().GetRunId(), TurnID: s.tts.GetExecution().GetTurnId(),
		OutputID: s.tts.GetOutputId(), TextSHA256: phase6TextHash(s.tts.GetText()),
		RuntimeGeneration: s.tts.GetExecution().GetGeneration(), DevicePlaybackGeneration: s.tts.GetPlaybackGeneration(), AudioEpoch: uint64(s.tts.GetAudioEpoch())}, nil
}

func (p phase6SessionPlaybackPort) BeginStream(_ context.Context, request phase6.PlaybackRequest, first phase6.PCMFrame) (phase6.PlaybackStream, error) {
	if p.session == nil || p.session.server == nil {
		return nil, phase6.ErrMissingPort
	}
	if err := validatePhase6PlaybackFrame(first, 1, 0, 0, ""); err != nil {
		return nil, err
	}
	p.session.agentStateMu.Lock()
	if p.session.pendingTTS == nil {
		p.session.pendingTTS = make(map[string]*pendingTTSAudio)
	}
	if p.session.deliveredTTS == nil {
		p.session.deliveredTTS = make(map[string]struct{})
	}
	p.session.agentStateMu.Unlock()
	tts, err := p.session.phase6PhysicalPlaybackTTS(request)
	if err != nil {
		return nil, err
	}
	p.session.markPresentationManagedTTS(request.DeliveryID)
	p.session.recordAgentTTSPlan(tts)
	p.session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
		DeliveryId:         request.DeliveryID,
		UtteranceId:        tts.GetUtteranceId(),
		OutputId:           request.OutputID,
		SentenceSeq:        request.Generation,
		AudioEpoch:         int64(request.AudioEpoch),
		Execution:          tts.GetExecution(),
		Encoding:           firstNonEmpty(first.Codec, "pcm_s16le"),
		SampleRateHz:       first.SampleRate,
		ChannelCount:       first.Channels,
		PlaybackGeneration: tts.GetPlaybackGeneration(),
	}}})
	return &phase6SessionPlaybackStream{
		session: p.session, request: request, tts: tts,
		sampleRate: first.SampleRate, channels: first.Channels, codec: firstNonEmpty(first.Codec, "pcm_s16le"),
	}, nil
}

func (s *phase6SessionPlaybackStream) Write(ctx context.Context, frame phase6.PCMFrame) error {
	if s == nil || s.session == nil || s.finished {
		return errors.New("phase6 playback stream is not writable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.session.validatePhase6PhysicalPlayback(s.tts); err != nil {
		return err
	}
	if err := validatePhase6PlaybackFrame(frame, s.chunks+1, s.sampleRate, s.channels, s.codec); err != nil {
		return err
	}
	if s.chunks == 0 {
		// Install the declaration before handleAgentTTSEvent can enqueue PCM.
		// The serialized media writer, never the presentation worker, owns send.
		if err := s.session.declareSentencePlayback(s.request, s.tts); err != nil {
			return err
		}
	}
	s.session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
		DeliveryId:         s.request.DeliveryID,
		ChunkSeq:           frame.Seq,
		Pcm:                append([]byte(nil), frame.PCM...),
		PlaybackGeneration: s.tts.GetPlaybackGeneration(),
	}}})
	s.chunks++
	s.bytes += len(frame.PCM)
	return nil
}

func (s *phase6SessionPlaybackStream) Finish(ctx context.Context, status phase6.TerminalStatus, reason string) (phase6.TerminalRecord, error) {
	if s == nil || s.session == nil {
		return phase6.TerminalRecord{}, phase6.ErrMissingPort
	}
	if s.finished {
		return phase6.TerminalRecord{}, errors.New("phase6 playback stream already finished")
	}
	s.finished = true
	state := agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED
	if status != phase6.TerminalStatusCompleted {
		state = agentv1.TtsAudioTerminalState_TTS_AUDIO_FAILED
	}
	s.session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Terminal{Terminal: &agentv1.TtsAudioTerminal{
		DeliveryId:  s.request.DeliveryID,
		State:       state,
		TotalChunks: s.chunks,
		ReasonCode:  reason,
	}}})
	terminal := phase6PlaybackTerminal(s.session, s.request, s.chunks, s.bytes)
	if status != phase6.TerminalStatusCompleted {
		terminal.Status = phase6.TerminalStatusFailed
		terminal.ReasonCode = firstNonEmpty(reason, "playback_stream_failed")
		terminal.Unevaluable = false
	}
	if phase6.IsFinalStatus(terminal.Status) {
		_ = submitPhase6PlaybackTerminalToRuntime(ctx, s.session, terminal)
	}
	return terminal, nil
}

func (p phase6SessionPlaybackPort) Play(ctx context.Context, request phase6.PlaybackRequest) (phase6.TerminalRecord, error) {
	if p.session == nil || p.session.server == nil {
		return phase6.TerminalRecord{}, phase6.ErrMissingPort
	}
	pcm, sampleRate, channels := phase6PlaybackPCM(request.Chunks)
	if len(pcm) == 0 {
		terminal := phase6.TerminalRecord{
			Kind:            phase6.TerminalKindPlayback,
			Status:          phase6.TerminalStatusUnevaluable,
			ReasonCode:      "playback_no_pcm_from_synthesis",
			ActionID:        "playback",
			OutputID:        request.OutputID,
			OutputSegmentID: request.OutputSegmentID,
			DeliveryID:      request.DeliveryID,
			SynthesisID:     request.DeliveryID,
			Generation:      request.Generation,
			AudioEpoch:      request.AudioEpoch,
			Unevaluable:     true,
		}.WithScope(request.Scope)
		_ = submitPhase6PlaybackTerminalToRuntime(ctx, p.session, terminal)
		return terminal, nil
	}
	tts, err := p.session.phase6PhysicalPlaybackTTS(request)
	if err != nil {
		return phase6.TerminalRecord{}, err
	}
	p.session.markPresentationManagedTTS(request.DeliveryID)
	if strings.TrimSpace(tts.Text) == "" {
		tts.Text = "phase6 synthesized speech"
	}
	p.session.enqueueAgentDelivery(agentDelivery{
		tts:              tts,
		pcm:              pcm,
		sampleRate:       sampleRate,
		channels:         channels,
		playbackDuration: pcm16PlaybackDuration(pcm, sampleRate, channels),
	})
	terminal := phase6PlaybackTerminal(p.session, request, uint64(len(request.Chunks)), len(pcm))
	if phase6.IsFinalStatus(terminal.Status) {
		_ = submitPhase6PlaybackTerminalToRuntime(ctx, p.session, terminal)
	}
	return terminal, nil
}

func phase6PlaybackTTS(request phase6.PlaybackRequest) *agentv1.TtsText {
	lane := agentv1.OutputLane_OUTPUT_LANE_UNSPECIFIED
	if request.OutputLane == "SPEECH_OUTPUT_LANE_QUICK_BRIDGE" {
		lane = agentv1.OutputLane_OUTPUT_QUICK_BRIDGE
	} else if request.OutputLane == "SPEECH_OUTPUT_LANE_MAIN" {
		lane = agentv1.OutputLane_OUTPUT_MAIN
	}
	tts := &agentv1.TtsText{
		Lane:               lane,
		UtteranceId:        request.DeliveryID,
		OutputId:           request.OutputID,
		SentenceSeq:        request.Generation,
		AudioEpoch:         int64(request.AudioEpoch),
		DeliveryId:         request.DeliveryID,
		Text:               request.Text,
		FinalSentence:      !request.ContinuePlayback,
		PlaybackGeneration: request.Generation,
		Execution: &agentv1.ExecutionRef{
			RunId:       request.Scope.RunID,
			TurnId:      request.Scope.TurnID,
			ExecutionId: phase6StableID("execution", request.Scope.SessionID, request.OutputSegmentID, request.Generation),
			Generation:  request.Generation,
		},
	}
	return tts
}

func phase6PlaybackTerminal(session *Session, request phase6.PlaybackRequest, totalChunks uint64, totalBytes int) phase6.TerminalRecord {
	status := phase6.TerminalStatusAccepted
	reason := "playback_accepted_by_session"
	unevaluable := false
	if session == nil || !session.playbackFeedbackEnabled() {
		status = phase6.TerminalStatusUnevaluable
		reason = "device_playback_terminal_unconnected"
		unevaluable = true
	}
	terminal := phase6.TerminalRecord{
		Kind:              phase6.TerminalKindPlayback,
		Status:            status,
		ReasonCode:        reason,
		PlaybackID:        phase6StableID("playback", request.Scope.SessionID, request.DeliveryID, request.Generation),
		SynthesisID:       request.DeliveryID,
		TotalChunks:       totalChunks,
		TotalBytes:        totalBytes,
		Unevaluable:       unevaluable,
		CapabilityKey:     "playback",
		CapabilityVersion: phase6.GatewayPolicyVersion,
	}.WithScope(request.Scope)
	return terminal
}

func validatePhase6PlaybackFrame(frame phase6.PCMFrame, expectedSeq uint64, sampleRate, channels uint32, codec string) error {
	if frame.Seq != expectedSeq || len(frame.PCM) == 0 {
		return fmt.Errorf("invalid phase6 PCM sequence %d, want %d", frame.Seq, expectedSeq)
	}
	frameCodec := strings.ToLower(firstNonEmpty(frame.Codec, "pcm_s16le"))
	if frameCodec != "pcm_s16le" || (codec != "" && frameCodec != strings.ToLower(codec)) {
		return fmt.Errorf("unsupported phase6 PCM codec %q", frame.Codec)
	}
	if frame.SampleRate < 8_000 || frame.SampleRate > 48_000 || frame.Channels < 1 || frame.Channels > 2 {
		return fmt.Errorf("invalid phase6 PCM format %dHz/%dch", frame.SampleRate, frame.Channels)
	}
	if (sampleRate != 0 && frame.SampleRate != sampleRate) || (channels != 0 && frame.Channels != channels) {
		return errors.New("phase6 PCM format changed within one playback stream")
	}
	if len(frame.PCM)%(int(frame.Channels)*2) != 0 {
		return errors.New("phase6 PCM frame is not sample aligned")
	}
	return nil
}

func (p phase6SessionPlaybackPort) Cancel(_ context.Context, request phase6.CancelRequest) error {
	if p.session == nil {
		return nil
	}
	if request.DeliveryID == "" {
		return nil
	}
	p.session.agentStateMu.Lock()
	active := p.session.activePCMStream
	if active == nil || active.deliveryID != request.DeliveryID || (request.Scope.RunID != "" && active.tts.GetExecution().GetRunId() != request.Scope.RunID) {
		p.session.agentStateMu.Unlock()
		return nil
	}
	cancels := p.session.pendingPCMStreamCancelsLocked(firstNonEmpty(request.ReasonCode, "PHASE6_PLAYBACK_CANCELLED"))
	p.session.agentStateMu.Unlock()
	p.session.deliverPendingPCMStreamCancels(cancels)
	return nil
}

type phase6SessionCapabilities struct {
	session *Session
}

func (r phase6SessionCapabilities) Resolve(_ context.Context, scope phase6.Scope) (phase6.CapabilitySnapshot, error) {
	if r.session == nil || r.session.server == nil {
		return phase6.CapabilitySnapshot{}, phase6.ErrCapabilityUnavailable
	}
	product := firstNonEmpty(r.session.ProductID, r.session.server.config.Binding.ProductID, "unknown_product")
	class := phase6DeviceClass(r.session)
	if r.session.mcpEnabled() && !r.session.hasMCPCatalog() {
		r.session.startMCPCatalogRefresh("phase6_turn_async")
	}
	deviceCatalog, _ := r.session.server.deviceMCPCapabilitySnapshot(r.session)
	screenEffects := phase6SupportedScreenEffects(r.session)
	motionEffects := phase6SupportedMotionEffects(r.session)
	sentenceCard, semanticScreens := r.session.sentenceCapabilityCard(scope.ConnectionEpoch)
	deviceTools := make([]phase6.DeviceToolDescriptor, 0, len(deviceCatalog.Tools))
	for _, tool := range deviceCatalog.Tools {
		if _, presentationOwned := tool.Meta[devicePresentationMetaKey]; sentenceCard != nil && presentationOwned {
			continue // One owner for presentation; ordinary business tools remain.
		}
		deviceTools = append(deviceTools, phase6.DeviceToolDescriptor{
			Name: tool.Name, Version: deviceCatalog.CatalogVersion, Description: tool.Description,
			InputSchema: cloneMCPMap(tool.InputSchema), SideEffect: "NON_IDEMPOTENT", ModelExposure: deviceToolModelExposure(tool.Meta),
			DefaultTimeoutMS: r.session.server.deviceToolExecutionTimeout().Milliseconds(),
			MaximumTimeoutMS: r.session.server.deviceToolExecutionTimeout().Milliseconds(),
		})
	}
	catalogVersion := firstNonEmpty(deviceCatalog.CatalogVersion, phase6.CapabilitySnapshotVersion)
	snapshotID := phase6StableID("capability_snapshot", scope.DeviceID, scope.SessionID, scope.ConnectionEpoch, catalogVersion)
	if sentenceCard != nil {
		screenEffects = semanticScreens
		motionEffects = []string{"AFFIRM", "DISAGREE", "INQUIRE", "GREET", "NOD", "SHAKE_HEAD", "TILT_HEAD"}
		if caps, ok := r.session.param.Presentation.Snapshot(); ok && caps.CapabilityRevision == robot.EmojiPerformanceCapabilityRevision {
			motionEffects = append([]string(nil), caps.SemanticTokens["MOTION"]...)
		} else if ok && caps.CapabilityRevision == robot.LocalEmojiCapabilityRevision {
			motionEffects = nil // No per-device emoji vocabulary is stored.
		}
		// Keep the real MCP catalog version for ordinary tool validation. The
		// expressive profile changes snapshot identity, not that device catalog.
		snapshotID = phase6StableID("sentence_snapshot", snapshotID, string(r.session.param.Presentation))
	}
	snapshot := phase6.CapabilitySnapshot{
		SnapshotID:              snapshotID,
		Version:                 phase6.CapabilitySnapshotVersion,
		DeviceID:                scope.DeviceID,
		SessionID:               scope.SessionID,
		TenantID:                scope.TenantID,
		SubjectID:               scope.SubjectID,
		ProductID:               product,
		GatewayInstanceID:       scope.GatewayInstanceID,
		Product:                 product,
		ProductKey:              product,
		DeviceCatalogVersion:    catalogVersion,
		DeviceClass:             class,
		ConnectionEpoch:         scope.ConnectionEpoch,
		ConnectionEpochToken:    phase6ObservationConnectionEpoch(r.session, scope.ConnectionEpoch),
		SupportsVoice:           true,
		SupportsScreen:          len(screenEffects) > 0,
		SupportsMotion:          len(motionEffects) > 0,
		SupportsPlayback:        r.session.playbackFeedbackEnabled(),
		DeviceTools:             deviceTools,
		SupportedScreenEffects:  screenEffects,
		SupportedMotionEffects:  motionEffects,
		CapturedUnixMS:          time.Now().UTC().UnixMilli(),
		Source:                  "session_capability_snapshot",
		RealDeviceEvidenceState: string(phase6.TerminalStatusUnevaluable),
	}
	if sentenceCard != nil {
		if caps, ok := r.session.param.Presentation.Snapshot(); ok && caps.CapabilityRevision == robot.LocalEmojiCapabilityRevision {
			snapshot.SupportsMotion = true // Optional rendering protocol, not an execution guarantee.
		}
		snapshot.CapabilityCards = append(snapshot.DTO(scope).Capabilities, *sentenceCard)
		if r.session.server.config.Phase6Gateway.EmojiExpressionEnabled {
			if _, ok := r.session.server.phase6Store.(phase6.EmojiClaimStore); ok {
				if card := phase6.EmojiCapabilityCard(*sentenceCard); card != nil {
					snapshot.CapabilityCards = append(snapshot.CapabilityCards, *card)
				}
			}
		}
	}
	hashInput, err := json.Marshal(struct {
		SnapshotID           string                        `json:"snapshot_id"`
		Product              string                        `json:"product"`
		DeviceClass          phase6.DeviceClass            `json:"device_class"`
		DeviceCatalogVersion string                        `json:"device_catalog_version"`
		SupportsVoice        bool                          `json:"supports_voice"`
		SupportsScreen       bool                          `json:"supports_screen"`
		SupportsMotion       bool                          `json:"supports_motion"`
		SupportsPlayback     bool                          `json:"supports_playback"`
		Tools                []phase6.DeviceToolDescriptor `json:"tools"`
		Cards                []phase6.DeviceCapabilityCard `json:"cards,omitempty"`
	}{
		SnapshotID: snapshot.SnapshotID, Product: snapshot.Product, DeviceClass: snapshot.DeviceClass,
		DeviceCatalogVersion: snapshot.DeviceCatalogVersion, SupportsVoice: snapshot.SupportsVoice,
		SupportsScreen: snapshot.SupportsScreen, SupportsMotion: snapshot.SupportsMotion,
		SupportsPlayback: snapshot.SupportsPlayback, Tools: snapshot.DeviceTools, Cards: snapshot.CapabilityCards,
	})
	if err != nil {
		return phase6.CapabilitySnapshot{}, err
	}
	snapshot.ContentSHA256 = phase6TextHash(string(hashInput))
	return snapshot, nil
}

type phase6SessionProductAdapter struct {
	session   *Session
	terminals phase6.TerminalRepository
}

func (a phase6SessionProductAdapter) Name() string {
	return "session_product_adapter"
}

func (a phase6SessionProductAdapter) PresentationExecutionIdentity(intent phase6.PresentationIntent, exec phase6.ExecutionRef) (string, string) {
	if intent.SentenceExpression != nil && exec.SentenceBinding != nil {
		id := phase6.SentenceCommandID(*exec.SentenceBinding)
		return id, id
	}
	intentID := phase6PresentationIntentID(intent)
	return phase6StableID("device_command", exec.Scope.SessionID, exec.OutputSegmentID, exec.Generation, intentID),
		phase6StableID("effect", exec.Scope.SessionID, exec.OutputSegmentID, exec.Generation, intentID)
}

func phase6PresentationIntentID(intent phase6.PresentationIntent) string {
	if expression := intent.SentenceExpression; expression != nil {
		return phase6StableID("sentence_presentation", intent.IntentID, intent.ScreenExpression, intent.VoiceStyle,
			expression.ContractVersion, expression.Intent, expression.ActionConstraint, expression.ValidUntilUnixMS)
	}
	return firstNonEmpty(strings.TrimSpace(intent.IntentID), phase6StableID("presentation", intent.ScreenExpression, intent.VoiceStyle, intent.MotionCue, intent.DeviceEffect, intent.PolicyVersion))
}

func (a phase6SessionProductAdapter) ExecutePresentation(ctx context.Context, snapshot phase6.CapabilitySnapshot, intent phase6.PresentationIntent, exec phase6.ExecutionRef) (phase6.DeviceEffectResult, error) {
	if intent.SentenceExpression != nil {
		return a.unavailableSentenceExpression(ctx, snapshot, intent, exec), nil
	}
	now := time.Now().UTC()
	status, reason := phase6.TerminalStatusSkipped, "no_device_effect"
	if a.session != nil && a.session.mcpEnabled() && !a.session.hasMCPCatalog() {
		// Presentation is downstream of text generation. A bounded late refresh
		// protects an immediate first turn without moving discovery onto TTFT.
		a.session.ensureMCPCatalog(ctx, "presentation")
	}
	intentID := phase6PresentationIntentID(intent)
	actions, unsupported := phase6PresentationActions(a.session, snapshot, intent)
	commandID, effectID := a.PresentationExecutionIdentity(intent, exec)
	terminal := phase6.TerminalRecord{
		Kind:                     phase6.TerminalKindDeviceEffect,
		Status:                   status,
		ReasonCode:               reason,
		ActionID:                 "device_effect",
		OutputID:                 exec.OutputID,
		OutputSegmentID:          exec.OutputSegmentID,
		EffectID:                 effectID,
		CommandID:                commandID,
		CapabilityKey:            "presentation_intent",
		CapabilityVersion:        phase6.GatewayPolicyVersion,
		CapabilitySnapshotID:     snapshot.SnapshotID,
		CapabilitySnapshotSHA256: snapshot.ContentSHA256,
		DeviceCatalogVersion:     snapshot.DeviceCatalogVersion,
		Adapter:                  "session_product_adapter",
		Product:                  snapshot.Product,
		Generation:               exec.Generation,
		AudioEpoch:               exec.AudioEpoch,
		StartedUnixMS:            exec.StartedUnixMS,
		CompletedUnixMS:          now.UnixMilli(),
		DurationMS:               now.Sub(time.UnixMilli(exec.StartedUnixMS)).Milliseconds(),
		ConnectionEpoch:          exec.Scope.ConnectionEpoch,
	}.WithScope(exec.Scope)
	result := phase6.DeviceEffectResult{Terminal: terminal, UnsupportedEffects: unsupported}
	if len(actions) == 0 {
		if len(unsupported) > 0 || !phase6PresentationNeutral(intent) {
			result.Terminal.Status = phase6.TerminalStatusDowngraded
			result.Terminal.ReasonCode = "unsupported_effect_downgraded"
		}
		return result, nil
	}
	if a.session == nil {
		result.Terminal.Status = phase6.TerminalStatusDowngraded
		result.Terminal.ReasonCode = "presentation_session_unavailable"
		return result, nil
	}
	currentCatalog := a.session.capabilitySnapshot().CatalogVersion
	if snapshot.DeviceCatalogVersion != "" && currentCatalog != snapshot.DeviceCatalogVersion {
		result.Terminal.Status = phase6.TerminalStatusDowngraded
		result.Terminal.ReasonCode = "capability_snapshot_catalog_changed"
		return result, nil
	}
	if a.terminals == nil {
		result.Terminal.Status = phase6.TerminalStatusUnevaluable
		result.Terminal.ReasonCode = "device_effect_store_unavailable"
		result.Terminal.Unevaluable = true
		return result, phase6.ErrMissingPort
	}
	command := phase6.DeviceCommand{
		CommandID: commandID, SessionID: exec.Scope.SessionID,
		IdempotencyKey: firstNonEmpty(exec.IdempotencyKey, exec.Scope.IdempotencyKey),
		ProductAdapter: "session_product_adapter", CapabilitySnapshotID: snapshot.SnapshotID,
		EffectKind: "presentation", SemanticValue: intentID,
		Generation: exec.Generation, ConnectionEpoch: exec.Scope.ConnectionEpoch,
	}
	reserved, duplicate, reserveErr := a.terminals.ReserveCommand(ctx, command)
	if reserveErr != nil {
		result.Terminal.Status = phase6.TerminalStatusFailed
		result.Terminal.ReasonCode = "device_effect_idempotency_failed"
		return result, reserveErr
	}
	result.Commands = append(result.Commands, reserved)
	if duplicate {
		existing, found, findErr := a.terminals.FindTerminal(ctx, phase6.TerminalLookup{
			Kind: phase6.TerminalKindDeviceEffect, SessionID: exec.Scope.SessionID,
			CommandID: commandID, Generation: exec.Generation,
		})
		if findErr != nil {
			return result, findErr
		}
		if found {
			result.Terminal = existing
			return result, nil
		}
		result.Terminal.Status = phase6.TerminalStatusUnevaluable
		result.Terminal.ReasonCode = "duplicate_device_effect_without_terminal"
		result.Terminal.Unevaluable = true
		return result, nil
	}
	var callErr error
	callFailureReason := "device_effect_physical_terminal_failed"
	cadence, hasCadence := a.terminals.(phase6.PresentationCadenceStore)
	if !hasCadence {
		result.Terminal.Status = phase6.TerminalStatusUnevaluable
		result.Terminal.ReasonCode = "presentation_cadence_store_unavailable"
		result.Terminal.Unevaluable = true
		return result, phase6.ErrMissingPort
	}
	suppressed := 0
	suppressionReason := ""
	for _, action := range actions {
		allowed, reason, err := cadence.ClaimPresentationCadence(ctx, phase6.PresentationCadenceClaim{
			Scope: exec.Scope, Family: action.Kind, Semantic: action.Semantic,
			Cooldown: action.Cooldown, RepeatWindow: max(action.RepeatWindow, deviceEmotionDefaultDuration),
		})
		if err != nil {
			callFailureReason = "presentation_cadence_check_failed"
			callErr = err
			break
		}
		if !allowed {
			suppressed++
			suppressionReason = reason
			continue
		}
		actionID := phase6StableID(commandID, action.Kind, action.ToolName, action.Semantic)
		if action.Semantic == deviceResponseFeedbackSemantic {
			if callErr = a.session.writeVoiceStateSnapshot(a.session.controlConnection(), 0); callErr != nil {
				break
			}
		}
		_, callErr = a.session.executeSessionMCPTool(ctx, actionID, action.ToolName, action.Arguments)
		if callErr != nil {
			break
		}
	}
	completedAt := time.Now().UTC()
	result.Terminal.CompletedUnixMS = completedAt.UnixMilli()
	result.Terminal.DurationMS = completedAt.Sub(time.UnixMilli(exec.StartedUnixMS)).Milliseconds()
	if callErr != nil {
		result.Terminal.Status = phase6StatusForError(callErr)
		result.Terminal.ReasonCode = callFailureReason
		return result, callErr
	}
	if suppressed == len(actions) {
		result.Terminal.Status = phase6.TerminalStatusSkipped
		result.Terminal.ReasonCode = suppressionReason
	} else if suppressed > 0 {
		result.Terminal.Status = phase6.TerminalStatusDowngraded
		result.Terminal.ReasonCode = "presentation_partially_suppressed"
	} else if len(unsupported) > 0 {
		result.Terminal.Status = phase6.TerminalStatusDowngraded
		result.Terminal.ReasonCode = "unsupported_effect_downgraded"
	} else {
		result.Terminal.Status = phase6.TerminalStatusCompleted
		result.Terminal.ReasonCode = "device_effect_physical_terminal_succeeded"
	}
	return result, nil
}

func phase6PresentationActions(session *Session, snapshot phase6.CapabilitySnapshot, intent phase6.PresentationIntent) ([]devicePresentationAction, []string) {
	if intent.SentenceExpression != nil {
		return nil, []string{"sentence_expression_requires_scheduler"}
	}
	if intent.DeviceEffect == deviceResponseFeedbackSemantic {
		plan, reason, ok := session.phase6QuietFeedbackPlan(intent.IntentID)
		if !ok {
			return nil, []string{reason}
		}
		return []devicePresentationAction{{Kind: "device_effect", Semantic: deviceResponseFeedbackSemantic, ToolName: deviceResponseFeedbackToolName, Arguments: deviceResponseFeedbackArguments(plan)}}, nil
	}
	actions := make([]devicePresentationAction, 0, 3)
	unsupported := make([]string, 0, 3)
	appendAction := func(kind, semantic string, supported bool) {
		if strings.TrimSpace(semantic) == "" || !supported {
			if strings.TrimSpace(semantic) != "" {
				unsupported = append(unsupported, kind)
			}
			return
		}
		if action, ok := session.presentationAction(kind, semantic, intent.Confidence, deviceEmotionDefaultDuration); ok {
			actions = append(actions, action)
			return
		}
		if kind == "screen_expression" {
			if expression, ok := phase6DeviceExpression(session, intent); ok {
				toolName, tool, available := session.deviceExpressionTool()
				_, explicitlyDeclared := tool.Meta[devicePresentationMetaKey]
				if available && !explicitlyDeclared {
					actions = append(actions, devicePresentationAction{
						Kind: kind, Semantic: semantic, ToolName: toolName,
						Arguments: deviceExpressionArguments(tool, expression, deviceEmotionDefaultDuration),
					})
					return
				}
			}
		}
		unsupported = append(unsupported, kind)
	}
	if !phase6NeutralScreenExpression(intent.ScreenExpression) {
		appendAction("screen_expression", intent.ScreenExpression, snapshot.SupportsScreen)
	}
	if !phase6NeutralMotionCue(intent.MotionCue) {
		appendAction("motion_cue", intent.MotionCue, snapshot.SupportsMotion)
	}
	if value := strings.TrimSpace(intent.DeviceEffect); value != "" {
		appendAction("device_effect", value, snapshot.SupportsMotion)
	}
	return actions, unsupported
}

type phase6SessionLogger struct {
	session *Session
}

func (l phase6SessionLogger) Log(ctx context.Context, level slog.Level, message string, args ...any) {
	if l.session == nil || l.session.server == nil {
		return
	}
	fields := make(map[string]any, len(args)/2)
	for index := 0; index+1 < len(args); index += 2 {
		key, ok := args[index].(string)
		if !ok || phase6LogKeyContainsBody(key) {
			continue
		}
		fields[key] = args[index+1]
	}
	if level >= slog.LevelWarn {
		l.session.server.warn(ctx, message, l.session.ID, fields)
		return
	}
	l.session.server.trace(ctx, message, l.session.ID, fields)
}

func phase6StatusForError(err error) phase6.TerminalStatus {
	switch {
	case errors.Is(err, context.Canceled):
		return phase6.TerminalStatusCancelled
	case errors.Is(err, context.DeadlineExceeded):
		return phase6.TerminalStatusTimedOut
	default:
		return phase6.TerminalStatusFailed
	}
}

func runtimeTurnScope(turn phase6.RuntimeTurn) phase6.Scope {
	return phase6.Scope{
		RequestID:         turn.RequestID,
		TraceID:           turn.TraceID,
		TenantID:          turn.TenantID,
		SubjectID:         turn.SubjectID,
		DeviceID:          turn.DeviceID,
		SessionID:         turn.SessionID,
		RunID:             turn.RunID,
		TurnID:            turn.TurnID,
		ConversationID:    turn.ConversationID,
		ClientTurnID:      turn.ClientTurnID,
		SurfaceID:         turn.SurfaceID,
		GatewayInstanceID: turn.GatewayInstanceID,
		ContractVersion:   turn.PolicyVersion,
		IdempotencyKey:    turn.IdempotencyKey,
		ConnectionEpoch:   turn.ConnectionEpoch,
	}
}

func phase6PlaybackPCM(chunks []phase6.PCMFrame) ([]byte, uint32, uint32) {
	var out []byte
	var sampleRate uint32
	var channels uint32
	for _, chunk := range chunks {
		if len(chunk.PCM) == 0 {
			continue
		}
		if sampleRate == 0 {
			sampleRate = firstNonZeroUint32(chunk.SampleRate, 24000)
		}
		if channels == 0 {
			channels = firstNonZeroUint32(chunk.Channels, 1)
		}
		out = append(out, chunk.PCM...)
	}
	return out, firstNonZeroUint32(sampleRate, 24000), firstNonZeroUint32(channels, 1)
}

func phase6SessionConnectionEpoch(session *Session) uint64 {
	if session != nil {
		if epoch := session.currentControlEpoch(); epoch > 0 {
			return epoch
		}
	}
	return 1
}

func phase6DeviceClass(session *Session) phase6.DeviceClass {
	if session == nil {
		return phase6.DeviceClassSpeaker
	}
	value := strings.ToLower(strings.Join([]string{
		session.ProductID,
		session.sessionKind,
		session.param.FirmwareInfo.Type,
	}, " "))
	switch {
	case strings.Contains(value, "reachy"):
		return phase6.DeviceClassReachy
	case strings.Contains(value, "tablet") || session.param.MediaWebSocket || session.param.PCMStreamPlayback:
		return phase6.DeviceClassTablet
	default:
		return phase6.DeviceClassSpeaker
	}
}

func phase6SupportedScreenEffects(session *Session) []string {
	if session == nil {
		return nil
	}
	if values := session.presentationCapabilities("screen_expression"); len(values) > 0 {
		return values
	}
	if !session.hasDeviceExpressionTool() {
		return nil
	}
	return []string{
		"SCREEN_EXPRESSION_NEUTRAL",
		"SCREEN_EXPRESSION_HAPPY",
		"SCREEN_EXPRESSION_SAD",
		"SCREEN_EXPRESSION_STRESS",
		"SCREEN_EXPRESSION_ANGRY",
		"SCREEN_EXPRESSION_CONFUSED",
		"SCREEN_EXPRESSION_CURIOUS",
		"SCREEN_EXPRESSION_SURPRISED",
	}
}

func (s *Session) hasDeviceExpressionTool() bool {
	_, _, ok := s.deviceExpressionTool()
	return ok
}

func phase6SupportedMotionEffects(session *Session) []string {
	if session == nil {
		return nil
	}
	return session.presentationCapabilities("motion_cue")
}

func phase6DeviceExpression(session *Session, intent phase6.PresentationIntent) (string, bool) {
	value := strings.ToUpper(strings.TrimSpace(firstNonEmpty(intent.ScreenExpression, intent.DeviceEffect)))
	value = strings.TrimPrefix(value, "SCREEN_EXPRESSION_")
	if value == "" || value == "NEUTRAL" || value == "NONE" {
		return "", false
	}
	candidates := agentExpressionCandidates[value]
	if len(candidates) == 0 || session == nil {
		return "", false
	}
	return session.firstSupportedDeviceExpression(candidates)
}

func phase6PresentationNeutral(intent phase6.PresentationIntent) bool {
	return phase6NeutralScreenExpression(intent.ScreenExpression) &&
		phase6NeutralMotionCue(intent.MotionCue) &&
		strings.TrimSpace(intent.DeviceEffect) == ""
}

func phase6NeutralScreenExpression(value string) bool {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "", "NEUTRAL", "NONE", "SCREEN_EXPRESSION_NEUTRAL":
		return true
	default:
		return false
	}
}

func phase6NeutralMotionCue(value string) bool {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "", "NONE", "MOTION_CUE_NONE":
		return true
	default:
		return false
	}
}

func phase6PlaybackStatus(state string) (phase6.TerminalStatus, bool) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "completed":
		return phase6.TerminalStatusCompleted, true
	case "cancelled":
		return phase6.TerminalStatusCancelled, true
	case "failed":
		return phase6.TerminalStatusFailed, true
	default:
		return "", false
	}
}

func phase6TextHash(value string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(value)))
	return hex.EncodeToString(sum[:])
}

func phase6BytesHash(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func phase6StableID(prefix string, values ...any) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, fmt.Sprint(value))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return prefix + "_" + hex.EncodeToString(sum[:8])
}

func phase6HumanProofHash(proof humanSpeechProof) string {
	return phase6StableID("proof", proof.AudioEpoch, proof.UtteranceID, proof.FallbackReason)
}

func firstNonZeroUint64(values ...uint64) uint64 {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func firstNonZeroUint32(values ...uint32) uint32 {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func firstNonZeroInt64(values ...int64) int64 {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func phase6LogKeyContainsBody(key string) bool {
	key = strings.ToLower(strings.TrimSpace(key))
	return strings.Contains(key, "text") ||
		strings.Contains(key, "body") ||
		strings.Contains(key, "payload") ||
		strings.Contains(key, "content")
}
