package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentbridge"
	"device-gateway/internal/config"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
)

const (
	agentRuntimeReconnectInitialDelay = 250 * time.Millisecond
	agentRuntimeReconnectMaxDelay     = 5 * time.Second
	// Runtime recovery is allowed to repair only the current Run. It must never
	// hold the device Session or later final ASR indefinitely.
	agentRuntimeReconcileBudget = 20 * time.Second
)

func (s *Session) attachAgentRuntime() bool {
	if !s.usesLegacyAgentRuntimeDataPlane() {
		return false
	}
	s.agentLifecycleMu.Lock()
	attached := s.attachAgentRuntimeLocked()
	s.agentLifecycleMu.Unlock()
	if !attached {
		s.reconnectAgentRuntime()
	}
	return attached
}

func (s *Session) usesLegacyAgentRuntimeDataPlane() bool {
	return s != nil && s.server != nil && !s.server.config.Phase6Gateway.Cutover()
}

func (s *Session) attachAgentRuntimeLocked() bool {
	if !s.usesLegacyAgentRuntimeDataPlane() || s.server.agent == nil || s.agentRuntimeClosed.Load() {
		return false
	}
	s.agentMu.RLock()
	existing := s.agent
	s.agentMu.RUnlock()
	if existing != nil {
		return true
	}
	nextGeneration := s.agentRuntimeGeneration.Load() + 1
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeConnecting, LinkEpoch: nextGeneration})
	var runtime agentbridge.Session
	runtime, err := s.server.agent.Open(s.Context, s.agentRuntimeScope(), agentbridge.Callbacks{
		HandleTool:  s.executeAgentTool,
		HandleEvent: func(event *agentv1.AgentRuntimeEvent) { s.handleAgentEventForRuntime(nextGeneration, event) },
		HandleAudio: func(event *agentv1.AudioStreamEvent) { s.handleAgentAudioEventForRuntime(nextGeneration, event) },
		HandleTTS:   func(event *agentv1.TtsAudioEvent) { s.handleAgentTTSEventForRuntime(nextGeneration, event) },
		OnError:     func(err error) { s.handleAgentRuntimeStreamError(runtime, err) },
	})
	if err != nil {
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeDisconnected, LinkEpoch: nextGeneration, Reason: "open_failed"})
		s.server.warn(s.Context, "device_gateway.agent_runtime.open_failed", s.ID, map[string]any{"error": err.Error()})
		return false
	}
	s.agentMu.Lock()
	s.agent = runtime
	s.agentMu.Unlock()
	if _, supportsRecovery := runtime.(agentbridge.VoiceSession); !supportsRecovery {
		if err := s.resumeActiveAgentRun(runtime); err != nil {
			s.agentMu.Lock()
			if s.agent == runtime {
				s.agent = nil
			}
			s.agentMu.Unlock()
			_ = runtime.Close()
			s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeDisconnected, LinkEpoch: nextGeneration, Reason: "resume_failed"})
			s.server.warn(s.Context, "device_gateway.agent_runtime.resume_failed", s.ID, map[string]any{"error": err.Error()})
			return false
		}
	}
	generation := s.agentRuntimeGeneration.Add(1)
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeConnected, LinkEpoch: generation})
	s.server.trace(s.Context, "device_gateway.agent_runtime.opened", s.ID, map[string]any{
		"agent_id": s.AgentID, "runtime_generation": generation,
	})
	if voice, ok := runtime.(agentbridge.VoiceSession); ok {
		// Publish the recovery fence before Open returns. Otherwise a final ASR
		// can enter the replacement stream in the small window before the
		// reconciliation goroutine starts.
		s.agentStateMu.Lock()
		if agentRecoveryHasCurrent(s.agentRecoveryTargetsLocked()) {
			s.agentReconciling = true
		}
		s.agentStateMu.Unlock()
		go s.reconcileAgentRuntime(voice, generation)
	}

	// Tool discovery is independent from the normal conversation path. It
	// warms the session catalog for a likely later esp_device request, but a
	// slow or unavailable MCP server never delays an ASR final transcript.
	if s.mcpEnabled() {
		s.prewarmMCPCatalog()
	}
	return true
}

// acceptsAgentRuntimeCallback is the transport-epoch fence for every
// asynchronous Agent callback. A replaced gRPC stream may still have buffered
// events while it is closing; those events must never mutate the new Session.
func (s *Session) acceptsAgentRuntimeCallback(runtimeEpoch uint64) bool {
	if s == nil || runtimeEpoch == 0 {
		return false
	}
	snapshot := s.coordinatorSnapshot()
	return snapshot.SessionState == voicecoord.SessionActive &&
		snapshot.Runtime.Epoch == runtimeEpoch &&
		(snapshot.Runtime.State == voicecoord.LinkConnecting || snapshot.Runtime.State == voicecoord.LinkUp)
}

func (s *Session) handleAgentEventForRuntime(runtimeEpoch uint64, event *agentv1.AgentRuntimeEvent) {
	if !s.acceptsAgentRuntimeCallback(runtimeEpoch) {
		return
	}
	s.handleAgentEvent(event)
}

func (s *Session) handleAgentAudioEventForRuntime(runtimeEpoch uint64, event *agentv1.AudioStreamEvent) {
	if !s.acceptsAgentRuntimeCallback(runtimeEpoch) {
		return
	}
	s.handleAgentAudioEvent(event)
}

func (s *Session) handleAgentTTSEventForRuntime(runtimeEpoch uint64, event *agentv1.TtsAudioEvent) {
	if !s.acceptsAgentRuntimeCallback(runtimeEpoch) {
		return
	}
	if ready := event.GetReady(); ready != nil {
		s.handleAgentTTSReady(runtimeEpoch, ready)
		return
	}
	s.handleAgentTTSEvent(event)
}

func (s *Session) resumeActiveAgentRun(runtime agentbridge.Session) error {
	if s == nil || runtime == nil {
		return nil
	}
	s.agentStateMu.Lock()
	runID := strings.TrimSpace(s.agentRunID)
	generation := s.agentGeneration
	active := s.agentTurnAdmitted && runID != "" && strings.TrimSpace(s.agentTerminalRunID) != runID
	checkpointID := ""
	if strings.TrimSpace(s.agentCheckpointRunID) == runID {
		checkpointID = strings.TrimSpace(s.agentCheckpointEventID)
	}
	s.agentStateMu.Unlock()
	if !active {
		return nil
	}
	resumable, ok := runtime.(agentbridge.RunResumeSession)
	if !ok {
		return errors.New("agent runtime does not support active Run recovery")
	}
	if generation == 0 {
		return errors.New("active agent Run has no generation fence")
	}
	if err := resumable.ResumeRun(s.Context, runID, checkpointID, generation); err != nil {
		return err
	}
	s.server.log(s.Context, "device_gateway.agent_runtime.resume_requested", s.ID, map[string]any{
		"run_id": runID, "generation": generation, "checkpoint_id": checkpointID,
	})
	return nil
}

type agentRunRecoveryTarget struct {
	runID        string
	generation   uint64
	checkpointID string
	current      bool
}

func agentRecoveryHasCurrent(targets []agentRunRecoveryTarget) bool {
	for _, target := range targets {
		if target.current {
			return true
		}
	}
	return false
}

func (s *Session) agentRecoveryTargetsLocked() []agentRunRecoveryTarget {
	if s == nil {
		return nil
	}
	targets := make([]agentRunRecoveryTarget, 0, 1)
	seen := make(map[string]struct{})
	add := func(runID string, generation uint64, current bool) {
		runID = strings.TrimSpace(runID)
		if runID == "" || generation == 0 {
			return
		}
		key := runID + ":" + fmt.Sprint(generation)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		targets = append(targets, agentRunRecoveryTarget{
			runID: runID, generation: generation, checkpointID: s.agentRunCheckpoints[runID], current: current,
		})
	}
	add(s.agentRunID, s.agentGeneration, true)
	return targets
}

func (s *Session) reconcileAgentRuntime(runtime agentbridge.VoiceSession, runtimeGeneration uint64) {
	if s == nil || runtime == nil {
		return
	}
	s.agentStateMu.Lock()
	targets := s.agentRecoveryTargetsLocked()
	if agentRecoveryHasCurrent(targets) {
		s.agentReconciling = true
	}
	s.agentStateMu.Unlock()

	if len(targets) == 0 {
		s.finishAgentRuntimeReconcile(runtime, runtimeGeneration, true)
		return
	}
	recovery, ok := runtime.(agentbridge.RecoverySession)
	if !ok {
		s.server.warn(s.Context, "device_gateway.agent_runtime.reconcile_unavailable", s.ID, map[string]any{
			"run_count": len(targets),
		})
		s.finishAgentRuntimeReconcile(runtime, runtimeGeneration, false)
		return
	}

	for _, target := range targets {
		reconcileDeadline := time.Now().Add(agentRuntimeReconcileBudget)
		delay := agentRuntimeReconnectInitialDelay
		for {
			if s.agentRuntimeGeneration.Load() != runtimeGeneration || s.agentSession() != runtime {
				return
			}
			remaining := time.Until(reconcileDeadline)
			if remaining <= 0 {
				s.rejectAgentRunRecovery(target, "recovery_deadline")
				s.server.warn(s.Context, "device_gateway.agent_runtime.reconcile_deadline", s.ID, map[string]any{
					"run_id": target.runID, "generation": target.generation,
					"budget_ms": agentRuntimeReconcileBudget.Milliseconds(),
				})
				break
			}
			attemptTimeout := 3 * s.server.config.AgentRuntime.DialTimeout
			if attemptTimeout <= 0 {
				attemptTimeout = 15 * time.Second
			}
			if attemptTimeout > remaining {
				attemptTimeout = remaining
			}
			ctx, cancel := context.WithTimeout(s.Context, attemptTimeout)
			snapshot, err := recovery.GetRun(ctx, target.runID)
			if err == nil {
				snapshotGeneration := snapshot.GetCurrentExecution().GetGeneration()
				if snapshotGeneration != 0 && snapshotGeneration != target.generation {
					cancel()
					s.rejectAgentRunRecovery(target, "generation_mismatch")
					s.server.warn(s.Context, "device_gateway.agent_runtime.reconcile_generation_mismatch", s.ID, map[string]any{
						"run_id": target.runID, "local_generation": target.generation, "agent_generation": snapshotGeneration,
					})
					break
				}
				err = recovery.Resume(ctx, target.runID, target.checkpointID, target.generation)
				if err == nil {
					cancel()
					if target.current && agentRunStatusTerminal(snapshot.GetStatus()) {
						s.agentStateMu.Lock()
						if s.agentRunID == target.runID && s.agentGeneration == target.generation {
							s.agentTerminalRunID = target.runID
						}
						s.agentStateMu.Unlock()
					}
					s.server.log(s.Context, "device_gateway.agent_runtime.reconciled", s.ID, map[string]any{
						"run_id": target.runID, "generation": target.generation, "checkpoint_id": target.checkpointID,
						"run_status": snapshot.GetStatus().String(), "runtime_generation": runtimeGeneration,
					})
					break
				}
			}
			cancel()
			if definitiveAgentRecoveryError(err) {
				s.rejectAgentRunRecovery(target, "recovery_rejected")
				s.server.warn(s.Context, "device_gateway.agent_runtime.reconcile_rejected", s.ID, map[string]any{
					"run_id": target.runID, "generation": target.generation,
					"checkpoint_id": target.checkpointID, "error": err.Error(),
				})
				break
			}
			if time.Now().After(reconcileDeadline) {
				continue
			}
			s.server.warn(s.Context, "device_gateway.agent_runtime.reconcile_retrying", s.ID, map[string]any{
				"run_id": target.runID, "generation": target.generation, "checkpoint_id": target.checkpointID,
				"retry_delay_ms": delay.Milliseconds(), "error": err.Error(),
			})
			wait := delay
			if remaining := time.Until(reconcileDeadline); wait > remaining {
				wait = remaining
			}
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-s.Context.Done():
				timer.Stop()
				return
			}
			if delay < agentRuntimeReconnectMaxDelay {
				delay *= 2
				if delay > agentRuntimeReconnectMaxDelay {
					delay = agentRuntimeReconnectMaxDelay
				}
			}
		}
		if target.current {
			// Playback delivery recovery is independent from the current voice
			// turn. Once the current Run barrier is settled, release a deferred
			// utterance even if an older delivery still needs ledger rehydration.
			s.finishAgentRuntimeReconcile(runtime, runtimeGeneration, false)
		}
	}
	s.finishAgentRuntimeReconcile(runtime, runtimeGeneration, true)
}

func (s *Session) rejectAgentRunRecovery(target agentRunRecoveryTarget, reason string) {
	s.retireAgentRunProjection(target.runID, target.generation, reason)
	s.rejectAgentPlaybackRunRecovery(target.runID, target.generation, reason)
	s.agentStateMu.Lock()
	delete(s.agentRunCheckpoints, target.runID)
	s.agentStateMu.Unlock()
}

func (s *Session) finishAgentRuntimeReconcile(runtime agentbridge.VoiceSession, runtimeGeneration uint64, flushPlayback bool) {
	if s == nil {
		return
	}
	s.agentStateMu.Lock()
	if s.agentRuntimeGeneration.Load() != runtimeGeneration {
		s.agentStateMu.Unlock()
		return
	}
	s.agentReconciling = false
	pending := s.pendingReconcileASR
	s.pendingReconcileASR = nil
	s.agentStateMu.Unlock()
	if flushPlayback {
		s.flushAgentPlaybackOutbox(runtime)
	}
	if pending != nil {
		go s.handleAgentAudioEvent(pending)
	}
}

func (s *Session) retireAgentRunProjection(runID string, generation uint64, reason string) {
	if s == nil {
		return
	}
	s.agentStateMu.Lock()
	if s.agentRunID != strings.TrimSpace(runID) || s.agentGeneration != generation {
		s.agentStateMu.Unlock()
		return
	}
	turnID := s.agentTurnID
	audioEpoch := s.agentTurnAudioEpoch
	if !s.coordinateTurnTerminal(audioEpoch, turnID, "runtime_projection_retired_"+reason) {
		s.agentStateMu.Unlock()
		return
	}
	delete(s.agentRunCheckpoints, runID)
	s.agentTurnID = ""
	s.agentTurnUtteranceID = ""
	s.groupControlTurnID = ""
	s.agentTurnAdmitted = false
	s.agentRunID = ""
	s.agentTerminalRunID = ""
	s.agentGeneration = 0
	s.agentStateMu.Unlock()
	s.server.warn(s.Context, "device_gateway.agent_runtime.local_run_projection_retired", s.ID, map[string]any{
		"run_id": runID, "generation": generation, "reason": reason,
	})
}

func definitiveAgentRecoveryError(err error) bool {
	var recoveryErr *agentbridge.RecoveryError
	if !errors.As(err, &recoveryErr) {
		return false
	}
	switch recoveryErr.Code {
	case agentv1.ErrorCode_ERROR_NOT_FOUND, agentv1.ErrorCode_ERROR_STALE_REVISION,
		agentv1.ErrorCode_ERROR_CONFLICT, agentv1.ErrorCode_ERROR_IDEMPOTENCY_CONFLICT:
		return true
	default:
		return false
	}
}

func agentRunStatusTerminal(status agentv1.RunStatus) bool {
	return status == agentv1.RunStatus_RUN_COMPLETED || status == agentv1.RunStatus_RUN_FAILED ||
		status == agentv1.RunStatus_RUN_CANCELLED
}

func (s *Session) agentRuntimeScope() agentbridge.Scope {
	if s == nil {
		return agentbridge.Scope{}
	}
	agentID := strings.TrimSpace(s.AgentID)
	if agentID == "" && s.server != nil {
		agentID = firstNonEmpty(strings.TrimSpace(s.server.config.AgentRuntime.AgentID), config.DefaultAgentID)
	}
	return agentbridge.Scope{
		ProductID:                 s.ProductID,
		DeviceID:                  s.DeviceID,
		SessionID:                 s.ID,
		TraceID:                   s.TraceID,
		AgentID:                   agentID,
		DisableVoiceprint:         !s.voiceprintEnabledForSession(),
		AllowOwnerAudioEnrollment: s.sessionKind == "robot-aiui",
	}
}

func (s *Session) ensureVoiceAgentSession() agentbridge.VoiceSession {
	runtime := s.voiceAgentSession()
	if runtime != nil {
		return runtime
	}
	if !s.attachAgentRuntime() {
		return nil
	}
	runtime, _ = s.agentSession().(agentbridge.VoiceSession)
	return runtime
}

func (s *Session) agentSession() agentbridge.Session {
	s.agentMu.RLock()
	defer s.agentMu.RUnlock()
	return s.agent
}

func (s *Session) ensureAgentSession() agentbridge.Session {
	runtime := s.agentSession()
	if runtime != nil {
		return runtime
	}
	if !s.attachAgentRuntime() {
		return nil
	}
	return s.agentSession()
}

func (s *Session) handleAgentRuntimeStreamError(runtime agentbridge.Session, err error) {
	if err == nil {
		return
	}
	s.server.warn(s.Context, "device_gateway.agent_runtime.stream_error", s.ID, map[string]any{"error": err.Error()})
	// OnError is terminal for this bidirectional gRPC stream regardless of the
	// status code. Keeping a non-retryable InvalidArgument stream installed made
	// every later ASR revision write into an already closed connection and left
	// the current unadmitted voice turn fenced forever.
	if !s.detachAgentRuntime(runtime, "stream_error", err) {
		return
	}
	s.releasePendingAgentTurnAfterRuntimeFailure("stream_error", err)
	go func() {
		if runtime != nil {
			if closeErr := runtime.Close(); closeErr != nil {
				s.server.warn(s.Context, "device_gateway.agent_runtime.close_failed", s.ID, map[string]any{"error": closeErr.Error()})
			}
		}
		if agentRuntimeRecoverable(err) {
			s.reconnectAgentRuntime()
		}
	}()
}

func (s *Session) recoverAgentRuntimeAfterSendError(runtime agentbridge.Session, err error) agentbridge.Session {
	if !agentRuntimeRecoverable(err) || !s.detachAgentRuntime(runtime, "send_error", err) {
		return nil
	}
	go func() {
		if runtime != nil {
			if closeErr := runtime.Close(); closeErr != nil {
				s.server.warn(s.Context, "device_gateway.agent_runtime.close_failed", s.ID, map[string]any{"error": closeErr.Error()})
			}
		}
	}()
	if !s.attachAgentRuntime() {
		return nil
	}
	return s.agentSession()
}

func (s *Session) recoverVoiceAgentRuntimeAfterSendError(runtime agentbridge.VoiceSession, err error) agentbridge.VoiceSession {
	reopened := s.recoverAgentRuntimeAfterSendError(runtime, err)
	voice, _ := reopened.(agentbridge.VoiceSession)
	return voice
}

func (s *Session) detachAgentRuntime(runtime agentbridge.Session, reason string, err error) bool {
	s.agentMu.Lock()
	if runtime != nil && s.agent != runtime {
		s.agentMu.Unlock()
		return false
	}
	if s.agent == nil {
		s.agentMu.Unlock()
		return false
	}
	s.agent = nil
	s.agentMu.Unlock()
	s.dispatchCoordinator(voicecoord.Event{
		Kind:      voicecoord.EventRuntimeDisconnected,
		LinkEpoch: s.agentRuntimeGeneration.Load(), Reason: reason,
	})
	fields := map[string]any{"reason": reason}
	if err != nil {
		fields["error"] = err.Error()
	}
	s.server.warn(s.Context, "device_gateway.agent_runtime.detached", s.ID, fields)
	return true
}

// releasePendingAgentTurnAfterRuntimeFailure removes only a turn that Agent
// never admitted. An admitted run has its own terminal/playback lifecycle and
// must not be rewritten here. Releasing this narrow fence lets continuous
// capture accept the next utterance after a terminal runtime stream error.
func (s *Session) releasePendingAgentTurnAfterRuntimeFailure(reason string, err error) bool {
	if s == nil || s.server == nil {
		return false
	}
	s.agentStateMu.Lock()
	if s.agentTurnID == "" || s.agentTurnAdmitted || strings.TrimSpace(s.agentRunID) != "" {
		s.agentStateMu.Unlock()
		return false
	}
	clientTurnID := s.agentTurnID
	audioEpoch := s.agentTurnAudioEpoch
	if !s.coordinateTurnTerminal(audioEpoch, clientTurnID, "runtime_"+reason) {
		s.agentStateMu.Unlock()
		return false
	}
	s.agentTurnID = ""
	s.agentTurnUtteranceID = ""
	s.groupControlTurnID = ""
	s.agentRevision = 0
	s.agentTurnAudioEpoch = 0
	s.agentTurnRuntimeGeneration = 0
	s.agentTurnLastFinalAt = time.Time{}
	s.agentTurnAdmitted = false
	s.agentRunID = ""
	s.agentTerminalRunID = ""
	s.deferredAgentTerminal = nil
	s.agentGeneration = 0
	s.agentStateMu.Unlock()

	fields := map[string]any{
		"reason": reason, "client_turn_id": clientTurnID, "audio_epoch": audioEpoch,
	}
	if err != nil {
		fields["error"] = err.Error()
	}
	s.server.warn(s.Context, "device_gateway.agent_runtime.pending_turn_released", s.ID, fields)
	s.abortFollowupAdmission("agent_runtime_" + reason)
	s.finishOrRearmAgentAudio("agent_runtime_" + reason)
	return true
}

func agentRuntimeRecoverable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, agentbridge.ErrRuntimeStreamClosed) {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "eof") ||
		strings.Contains(message, "transport is closing") ||
		strings.Contains(message, "connection reset") ||
		strings.Contains(message, "unavailable")
}

func (s *Session) reconnectAgentRuntime() {
	if s == nil || s.server == nil || s.server.agent == nil || s.agentRuntimeClosed.Load() || !s.agentReconnect.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.agentReconnect.Store(false)
		s.agentLifecycleMu.Lock()
		s.agentMu.Lock()
		runtime := s.agent
		s.agent = nil
		s.agentMu.Unlock()
		if runtime != nil {
			if err := runtime.Close(); err != nil {
				s.server.warn(s.Context, "device_gateway.agent_runtime.reconnect_close_failed", s.ID, map[string]any{"error": err.Error()})
			}
		}
		s.agentLifecycleMu.Unlock()
		if s.Context.Err() != nil || s.agentRuntimeClosed.Load() {
			return
		}
		delay := agentRuntimeReconnectInitialDelay
		for attempt := 1; ; attempt++ {
			timer := time.NewTimer(delay)
			select {
			case <-s.Context.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if s.agentRuntimeClosed.Load() {
				return
			}
			s.agentLifecycleMu.Lock()
			attached := s.attachAgentRuntimeLocked()
			s.agentLifecycleMu.Unlock()
			if attached {
				s.server.log(s.Context, "device_gateway.agent_runtime.reconnect_succeeded", s.ID, map[string]any{"attempt": attempt})
				return
			}
			delay *= 2
			if delay > agentRuntimeReconnectMaxDelay {
				delay = agentRuntimeReconnectMaxDelay
			}
		}
	}()
}

func (s *Session) closeAgentRuntime() {
	if s == nil {
		return
	}
	s.agentRuntimeClosed.Store(true)
	s.agentLifecycleMu.Lock()
	defer s.agentLifecycleMu.Unlock()
	s.agentMu.Lock()
	runtime := s.agent
	s.agent = nil
	s.agentMu.Unlock()
	if runtime != nil {
		if err := runtime.Close(); err != nil {
			s.server.warn(s.Context, "device_gateway.agent_runtime.close_failed", s.ID, map[string]any{"error": err.Error()})
		}
	}
	s.dispatchCoordinator(voicecoord.Event{
		Kind:      voicecoord.EventRuntimeDisconnected,
		LinkEpoch: s.agentRuntimeGeneration.Load(), Reason: "session_closed",
	})
}

func (s *Session) startAgentTurn(text string) {
	if !s.checkPartnerAuthorization() {
		return
	}
	runtime := s.ensureAgentSession()
	if runtime == nil {
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	clientTurnID := newID("turn")
	go func() {
		ctx, cancel := context.WithTimeout(s.Context, s.server.config.AgentRuntime.DialTimeout)
		defer cancel()
		s.prepareMCPCatalogForTurn(ctx)
		attributes := s.agentTurnAttributes(ctx)
		startedAt := time.Now()
		if err := runtime.StartTurn(ctx, agentbridge.Turn{ClientTurnID: clientTurnID, Text: text, Attributes: attributes}); err != nil {
			if recovered := s.recoverAgentRuntimeAfterSendError(runtime, err); recovered != nil {
				err = recovered.StartTurn(ctx, agentbridge.Turn{ClientTurnID: clientTurnID, Text: text, Attributes: attributes})
			}
			if err == nil {
				s.server.trace(s.Context, "device_gateway.agent_runtime.start_turn_retried", s.ID, map[string]any{
					"client_turn_id": clientTurnID,
					"duration_ms":    time.Since(startedAt).Milliseconds(),
				})
				s.archiveChatAudioSample(text, clientTurnID, nil, nil)
				return
			}
			s.server.warn(s.Context, "device_gateway.agent_runtime.start_turn_failed", s.ID, map[string]any{
				"client_turn_id": clientTurnID,
				"duration_ms":    time.Since(startedAt).Milliseconds(),
				"error":          err.Error(),
			})
			return
		}
		s.server.trace(s.Context, "device_gateway.agent_runtime.start_turn_sent", s.ID, map[string]any{
			"client_turn_id": clientTurnID,
			"duration_ms":    time.Since(startedAt).Milliseconds(),
		})
		s.archiveChatAudioSample(text, clientTurnID, nil, nil)
	}()
}

func (s *Session) prewarmMCPCatalog() {
	s.startMCPCatalogRefresh("prewarm")
}

func (s *Session) prepareMCPCatalogForTurn(_ context.Context) {
	if s == nil || !s.mcpEnabled() || s.hasMCPCatalog() {
		return
	}
	refreshStarted := s.startMCPCatalogRefresh("turn_async")
	s.server.log(s.Context, "device_gateway.mcp.catalog_wait_skipped", s.ID, map[string]any{
		"source":          "turn",
		"refresh_started": refreshStarted,
		"wire_protocol":   string(s.protocol),
	})
}

func (s *Session) startMCPCatalogRefresh(source string) bool {
	if s == nil || !s.mcpEnabled() || s.hasMCPCatalog() ||
		!s.mcpCatalogRefreshInFlight.CompareAndSwap(false, true) {
		return false
	}
	s.controlMu.RLock()
	connectionEpoch, connection := s.controlEpoch, s.conn
	s.controlMu.RUnlock()
	go func() {
		defer func() {
			s.mcpCatalogRefreshInFlight.Store(false)
			if s.Context.Err() == nil && s.currentControlEpoch() != connectionEpoch && s.controlConnection() != connection {
				s.startMCPCatalogRefresh("control_replaced")
			}
		}()
		ctx, cancel := context.WithTimeout(s.Context, s.mcpCatalogTimeout())
		defer cancel()
		s.ensureMCPCatalogAtEpoch(ctx, source, connectionEpoch)
	}()
	return true
}

func (s *Session) ensureMCPCatalog(ctx context.Context, source string) {
	if s == nil {
		return
	}
	s.ensureMCPCatalogAtEpoch(ctx, source, s.currentControlEpoch())
}

func (s *Session) ensureMCPCatalogAtEpoch(ctx context.Context, source string, connectionEpoch uint64) {
	if s == nil || !s.mcpEnabled() || s.hasMCPCatalog() {
		return
	}
	capability, err := s.server.mcpCapabilitiesAtEpoch(ctx, s, connectionEpoch)
	if err != nil {
		event := "device_gateway.mcp.catalog_prewarm_failed"
		if source != "prewarm" {
			event = "device_gateway.mcp.catalog_refresh_failed"
		}
		s.server.warn(s.Context, event, s.ID, map[string]any{"error": err.Error(), "source": source})
		return
	}
	toolNames := make([]string, 0, len(capability.Tools))
	for _, tool := range capability.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	s.server.log(s.Context, "device_gateway.mcp.catalog_ready", s.ID, map[string]any{
		"catalog_version": capability.CatalogVersion, "tool_count": len(capability.Tools), "tool_names": toolNames, "source": source,
	})
}

func (s *Session) mcpCatalogTimeout() time.Duration {
	return mcpBackgroundTimeout
}

func (s *Session) agentTurnAttributes(_ context.Context) map[string]string {
	attributes := map[string]string{
		"gateway_product_id": s.ProductID,
		"gateway_device_id":  s.DeviceID,
		"gateway_session_id": s.ID,
		// This connection policy is forwarded with every voice turn so Agent can
		// disable every group-mode entry point, not only ASR voiceprint
		// recognition, for an ASR-only product/session.
		"gateway_voiceprint_enabled": "true",
		// Automatic companion mode may capture participant speech. Absence of a
		// durable device preference is therefore not consent to enable it.
		"auto_companion_mode_enabled": "false",
	}
	s.applyCachedConsumerRuntimeAttributes(attributes)
	if !s.voiceprintEnabledForSession() {
		// A signed browser ASR-only token or the durable Consumer device policy
		// wins over per-turn preferences for the full lifetime of this session.
		attributes["auto_companion_mode_enabled"] = "false"
		attributes["gateway_voiceprint_enabled"] = "false"
	}
	if voiceID := s.devConsoleTTSVoice(); voiceID != "" {
		// This signed browser-session override deliberately wins over the durable
		// consumer-service setting and is discarded when the Gateway Session
		// closes. Agent validates the published voice again on StartTurn.
		attributes["tts_voice_id"] = voiceID
		delete(attributes, "tts_context_texts")
	}
	if !s.hasMCPCatalog() {
		return attributes
	}
	capability, err := s.server.deviceMCPCapabilitySnapshot(s)
	if err != nil {
		return attributes
	}
	attributes["mcp_catalog_version"] = capability.CatalogVersion
	if encoded, err := json.Marshal(capability.Tools); err == nil {
		attributes["mcp_tools_json"] = string(encoded)
	}
	return attributes
}

func (s *Session) executeAgentTool(ctx context.Context, request agentbridge.ToolRequest) agentbridge.ToolResult {
	s.server.log(s.Context, "device_gateway.agent_runtime.tool_execution_started", s.ID, map[string]any{
		"run_id": request.RunID, "turn_id": request.TurnID, "execution_id": request.ExecutionID,
		"generation": request.Generation, "action_id": request.ActionID, "call_id": request.CallID,
		"tool_name": request.ToolName, "execution_domain": request.ExecutionDomain.String(),
		"approval_required": request.ApprovalRequired,
	})
	if request.ExecutionDomain != agentv1.ExecutionDomain_EXECUTION_DEVICE {
		return agentToolFailure(agentv1.ErrorCode_ERROR_POLICY_DENIED, "unsupported execution domain", "EXECUTION_DOMAIN_UNAVAILABLE", false)
	}
	if request.ApprovalRequired {
		return agentToolFailure(agentv1.ErrorCode_ERROR_PENDING_APPROVAL, "device approval is unavailable", "APPROVAL_UNAVAILABLE", false)
	}
	if request.ToolName != "esp_device" {
		return agentToolFailure(agentv1.ErrorCode_ERROR_NOT_FOUND, "unsupported gateway tool", "GATEWAY_TOOL_UNSUPPORTED", false)
	}
	action := strings.TrimSpace(robot.StringFromAny(request.Arguments["action"]))
	arguments, _ := request.Arguments["arguments"].(map[string]any)
	if action == "" {
		return agentToolFailure(agentv1.ErrorCode_ERROR_INVALID_ARGUMENT, "esp_device action is required", "MCP_INVALID_ARGUMENT", false)
	}
	s.server.log(s.Context, "device_gateway.agent_runtime.device_action_selected", s.ID, map[string]any{
		"run_id": request.RunID, "action_id": request.ActionID, "tool_name": request.ToolName,
		"device_action": action,
	})
	capability, err := s.server.MCPCapabilities(ctx, MCPCapabilityRequest{
		ProductID: s.ProductID, DeviceID: s.DeviceID, SessionID: s.ID,
	})
	if err != nil {
		failure := mapMCPFailure(err)
		s.server.warn(s.Context, "device_gateway.agent_runtime.tool_execution_failed", s.ID, map[string]any{
			"run_id": request.RunID, "action_id": request.ActionID, "device_action": action,
			"reason_code": failure.ReasonCode, "error": err.Error(),
		})
		return failure
	}
	if isPhotoCaptureAction(action) {
		s.agentStateMu.Lock()
		clientTurnID := s.agentTurnID
		s.agentStateMu.Unlock()
		s.server.registerPhotoCapture(pendingPhotoCapture{
			DeviceID: s.DeviceID, SessionID: s.ID, RunID: request.RunID, TurnID: request.TurnID,
			ClientTurnID: clientTurnID, ActionID: request.ActionID, CallID: request.CallID,
		})
		defer s.server.completePhotoCapture(s.DeviceID, request.ActionID)
	}
	result, err := s.server.ExecuteMCPTool(ctx, MCPToolRequest{
		ProductID: s.ProductID, DeviceID: s.DeviceID, SessionID: s.ID, CatalogVersion: capability.CatalogVersion,
		ActionID: request.ActionID, ToolName: action, Arguments: arguments,
	})
	if err != nil {
		failure := mapMCPFailure(err)
		s.server.warn(s.Context, "device_gateway.agent_runtime.tool_execution_failed", s.ID, map[string]any{
			"run_id": request.RunID, "action_id": request.ActionID, "device_action": action,
			"reason_code": failure.ReasonCode, "error": err.Error(),
		})
		return failure
	}
	s.server.log(s.Context, "device_gateway.agent_runtime.tool_execution_succeeded", s.ID, map[string]any{
		"run_id": request.RunID, "action_id": request.ActionID, "device_action": action,
		"command_status": result.Status,
	})
	return agentbridge.ToolResult{Succeeded: true, Result: result.Result}
}

func agentToolFailure(code agentv1.ErrorCode, message, reason string, retryable bool) agentbridge.ToolResult {
	return agentbridge.ToolResult{ErrorCode: code, ErrorMessage: message, ReasonCode: reason, Retryable: retryable}
}

func mapMCPFailure(err error) agentbridge.ToolResult {
	switch {
	case errors.Is(err, ErrMCPDeviceNotOnline):
		return agentToolFailure(agentv1.ErrorCode_ERROR_DEPENDENCY_UNAVAILABLE, "device is offline", "MCP_DEVICE_OFFLINE", true)
	case errors.Is(err, ErrMCPProductMismatch), errors.Is(err, ErrMCPSessionMismatch), errors.Is(err, ErrMCPCatalogMismatch):
		return agentToolFailure(agentv1.ErrorCode_ERROR_CONFLICT, "device capability snapshot is stale", "MCP_SNAPSHOT_STALE", true)
	case errors.Is(err, ErrMCPNotSupported), errors.Is(err, ErrMCPToolNotFound):
		return agentToolFailure(agentv1.ErrorCode_ERROR_NOT_FOUND, "requested device capability is unavailable", "MCP_TOOL_UNAVAILABLE", false)
	case errors.Is(err, ErrMCPInvalidRequest), errors.Is(err, ErrMCPInvalidToolReply):
		return agentToolFailure(agentv1.ErrorCode_ERROR_INVALID_ARGUMENT, "invalid device tool request", "MCP_INVALID_REQUEST", false)
	case errors.Is(err, context.DeadlineExceeded):
		return agentToolFailure(agentv1.ErrorCode_ERROR_DEADLINE_EXCEEDED, "device tool timed out", "MCP_TIMEOUT", true)
	default:
		return agentToolFailure(agentv1.ErrorCode_ERROR_INTERNAL, "device tool failed", "MCP_ERROR", true)
	}
}

func minDuration(first, second time.Duration) time.Duration {
	if second <= 0 || first < second {
		return first
	}
	return second
}
