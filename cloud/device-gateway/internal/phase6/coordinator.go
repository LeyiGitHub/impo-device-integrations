package phase6

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

type Coordinator struct {
	Speech        SpeechIdentityPort
	Runtime       RuntimePort
	Synthesis     SpeechSynthesisPort
	Playback      PlaybackPort
	Capabilities  CapabilityResolver
	Adapter       ProductAdapter
	DeviceEffects DeviceEffectTerminalPort
	Terminals     TerminalRepository
	Surfaces      SurfaceRepository
	SurfaceOutput SurfaceDeliveryPort
	Logger        Logger
	clock         func() time.Time
}

func NewCoordinator(cfg Coordinator) *Coordinator {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.clock == nil {
		cfg.clock = func() time.Time { return time.Now().UTC() }
	}
	return &cfg
}

func (c *Coordinator) ProcessPCM(ctx context.Context, request ProcessPCMRequest) (ProcessResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil {
		return ProcessResult{}, ErrMissingPort
	}
	if err := request.Scope.Validate(); err != nil {
		return ProcessResult{}, err
	}
	if request.AudioEpoch == 0 {
		return ProcessResult{}, ErrInvalidScope
	}
	if c.Speech == nil || c.Runtime == nil || c.Synthesis == nil || c.Playback == nil || c.Capabilities == nil || c.Adapter == nil || c.Terminals == nil || c.Surfaces == nil {
		return ProcessResult{}, ErrMissingPort
	}
	started := c.now()
	if err := c.Terminals.SetConnectionEpoch(ctx, request.Scope.SessionID, request.Scope.ConnectionEpoch); err != nil {
		return ProcessResult{}, err
	}
	c.log(ctx, "device_gateway.phase6.process", request.Scope, "process_pcm", TerminalStatusAccepted, "", request.AudioEpoch, 0, started, nil)

	capability, err := c.Capabilities.Resolve(ctx, request.Scope)
	if err != nil {
		c.log(ctx, "device_gateway.phase6.process", request.Scope, "capability_snapshot", statusForContext(ctx, TerminalStatusFailed), "capability_snapshot_failed", request.AudioEpoch, 0, started, err)
		return ProcessResult{}, fmt.Errorf("%w: %v", ErrCapabilityUnavailable, err)
	}
	if err := capability.ValidateForScope(request.Scope); err != nil {
		c.log(ctx, "device_gateway.phase6.process", request.Scope, "capability_snapshot", TerminalStatusFailed, "capability_snapshot_mismatch", request.AudioEpoch, 0, started, err)
		return ProcessResult{}, err
	}
	result := ProcessResult{Capability: capability}
	if strings.EqualFold(capability.RealDeviceEvidenceState, string(TerminalStatusUnevaluable)) || capability.RealDeviceEvidenceState == "" {
		result.RealDeviceEvidenceNote = "UNEVALUABLE: fixture capability snapshot only; no live device playback/effect evidence"
	}

	finalTurn, err := c.Speech.FinalTurn(ctx, SpeechRequest{
		Scope:         request.Scope,
		AudioEpoch:    request.AudioEpoch,
		Frames:        clonePCMFrames(request.Frames),
		Capability:    capability,
		StartedUnixMS: request.StartedUnixMS,
	})
	if err != nil {
		c.log(ctx, "device_gateway.phase6.process", request.Scope, "speech_identity", statusForContext(ctx, TerminalStatusFailed), "speech_identity_failed", request.AudioEpoch, 0, started, err)
		return result, err
	}
	if finalTurn.Scope == (Scope{}) {
		finalTurn.Scope = request.Scope
	}
	if finalTurn.Capability.SnapshotID == "" {
		finalTurn.Capability = capability
	}
	if finalTurn.PolicyVersion == "" {
		finalTurn.PolicyVersion = GatewayPolicyVersion
	}
	if finalTurn.ContentSHA256 == "" {
		finalTurn.ContentSHA256 = stableHash(finalTurn.Text)
	}
	if !finalTurn.ShouldSubmit {
		c.log(ctx, "device_gateway.phase6.process", request.Scope, "speech_identity", TerminalStatusSkipped, "speech_not_admitted", request.AudioEpoch, 0, started, nil)
		return result, nil
	}
	if err := finalTurn.ValidateForRuntime(request.Scope, capability); err != nil {
		c.log(ctx, "device_gateway.phase6.process", request.Scope, "speech_identity", TerminalStatusFailed, "final_turn_invalid", request.AudioEpoch, 0, started, err)
		return result, err
	}

	typedTurn := finalTurn.RuntimeTurn()
	if err := typedTurn.ValidateFinalOnly(); err != nil {
		return result, err
	}
	result.TypedTurn = typedTurn
	effectCtx, cancelEffects := context.WithCancel(ctx)
	defer cancelEffects()
	presentations := c.startPresentationQueue(effectCtx)
	err = c.Runtime.RunFinalTurn(ctx, typedTurn, func(event RuntimeEvent) error {
		return c.handleRuntimeEvent(ctx, &result, finalTurn, capability, event, presentations)
	})
	if err != nil {
		cancelEffects()
	}
	// Preserve ProcessPCM's complete receipt summary. Only this end-of-stream
	// join waits for the bounded effect branch; text and AgentTerminal do not.
	presentations.finish(&result)
	if err != nil {
		terminal := terminalFromExecution(TerminalKindAgent, statusForContext(ctx, TerminalStatusFailed), reasonForContext(ctx, "runtime_failed"), ExecutionRef{
			Scope:         request.Scope,
			ActionID:      "agent_run",
			Generation:    1,
			AudioEpoch:    request.AudioEpoch,
			StartedUnixMS: started.UnixMilli(),
		}, c.now())
		recorded, _, recordErr := c.Terminals.Record(ctx, terminal)
		if recordErr == nil {
			result.AgentTerminals = append(result.AgentTerminals, recorded)
			_, _ = c.appendTerminalSurface(ctx, &result, recorded)
		}
		c.log(ctx, "device_gateway.phase6.process", request.Scope, "runtime", terminal.Status, terminal.ReasonCode, request.AudioEpoch, result.SurfaceRevision, started, err)
		return result, err
	}
	processStatus, processReason := TerminalStatusCompleted, "completed"
	if len(result.DeliveryErrors) > 0 {
		processStatus, processReason = TerminalStatusFailed, "delivery_terminal_failed"
	}
	c.log(ctx, "device_gateway.phase6.process", request.Scope, "process_pcm", processStatus, processReason, request.AudioEpoch, result.SurfaceRevision, started, nil)
	return result, nil
}

func (c *Coordinator) Cancel(ctx context.Context, request CancelRequest) ([]TerminalRecord, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.Terminals == nil {
		return nil, ErrMissingPort
	}
	if err := request.Scope.Validate(); err != nil {
		return nil, err
	}
	if request.Generation == 0 {
		return nil, ErrInvalidScope
	}
	now := c.now()
	var terminals []TerminalRecord
	var cancelErrors []error
	if c.Runtime != nil && request.RuntimeGeneration > 0 {
		if err := c.Runtime.CancelRuntimeTurn(ctx, request); err != nil {
			cancelErrors = append(cancelErrors, fmt.Errorf("cancel Runtime turn: %w", err))
		}
	}
	types := []TerminalKind{TerminalKindAgent}
	if strings.TrimSpace(request.DeliveryID) != "" {
		types = append(types, TerminalKindTTS, TerminalKindPlayback)
	}
	if strings.TrimSpace(request.CommandID) != "" {
		types = append(types, TerminalKindDeviceEffect)
	}
	for _, kind := range types {
		terminal := TerminalRecord{
			Kind:            kind,
			OutputID:        request.OutputID,
			OutputSegmentID: request.OutputSegmentID,
			DeliveryID:      request.DeliveryID,
			CommandID:       request.CommandID,
			Generation:      request.Generation,
			PolicyVersion:   GatewayPolicyVersion,
			ConnectionEpoch: request.Scope.ConnectionEpoch,
			StartedUnixMS:   now.UnixMilli(),
		}.WithScope(request.Scope)
		switch kind {
		case TerminalKindAgent:
			terminal.ActionID = "agent_run"
			terminal.Generation = firstNonZero(request.RuntimeGeneration, request.Generation)
		case TerminalKindTTS:
			terminal.ActionID = "tts"
			terminal.SynthesisID = request.DeliveryID
		case TerminalKindPlayback:
			terminal.ActionID = "playback"
			terminal.PlaybackID = stableID("playback", request.Scope.SessionID, request.DeliveryID, request.Generation)
			terminal.SynthesisID = request.DeliveryID
		case TerminalKindDeviceEffect:
			terminal.ActionID = "device_effect"
			terminal.EffectID = request.CommandID
		}
		recorded, _, err := c.Terminals.CancelTerminal(ctx, terminal, firstNonEmpty(request.ReasonCode, "cancelled_by_gateway"), now)
		if errors.Is(err, ErrTerminalAlreadyFinal) {
			// Ending a session can follow successful delivery. Keep its durable
			// terminal intact and still release the remaining playback resources.
			continue
		}
		if err != nil {
			cancelErrors = append(cancelErrors, fmt.Errorf("record %s cancellation: %w", kind, err))
			continue
		}
		terminals = append(terminals, recorded)
	}
	if c.Synthesis != nil {
		if err := c.Synthesis.Cancel(ctx, request); err != nil {
			cancelErrors = append(cancelErrors, fmt.Errorf("cancel synthesis: %w", err))
		}
	}
	if c.Playback != nil {
		if err := c.Playback.Cancel(ctx, request); err != nil {
			cancelErrors = append(cancelErrors, fmt.Errorf("cancel playback: %w", err))
		}
	}
	cancelErr := errors.Join(cancelErrors...)
	status := TerminalStatusCancelled
	if cancelErr != nil {
		status = TerminalStatusFailed
	}
	c.log(ctx, "device_gateway.phase6.cancel", request.Scope, "cancel", status, firstNonEmpty(request.ReasonCode, "cancelled_by_gateway"), 0, 0, now, cancelErr)
	return terminals, cancelErr
}

func (c *Coordinator) ResumeSurface(ctx context.Context, sessionID string, afterRevision uint64) ([]SurfaceEvent, error) {
	if c == nil || c.Surfaces == nil {
		return nil, ErrMissingPort
	}
	return c.Surfaces.Resume(ctx, sessionID, afterRevision)
}

func (c *Coordinator) handleRuntimeEvent(ctx context.Context, result *ProcessResult, finalTurn FinalTurn, capability CapabilitySnapshot, event RuntimeEvent, queues ...*presentationQueue) error {
	eventScope := finalTurn.Scope
	eventScope.RunID = firstNonEmpty(event.RunID, eventScope.RunID)
	eventScope.TurnID = firstNonEmpty(event.TurnID, eventScope.TurnID)
	scopedFinalTurn := finalTurn
	if binding := event.DeliveryBinding; binding != nil {
		if binding.Scope.SessionID != eventScope.SessionID || binding.Scope.DeviceID != eventScope.DeviceID ||
			binding.Scope.TenantID != eventScope.TenantID || binding.Scope.SubjectID != eventScope.SubjectID ||
			binding.Scope.RunID != eventScope.RunID || binding.Scope.TurnID != eventScope.TurnID ||
			binding.Scope.ClientTurnID != eventScope.ClientTurnID ||
			binding.Scope.ConnectionEpoch < eventScope.ConnectionEpoch || binding.AudioEpoch < finalTurn.AudioEpoch {
			return ErrScopeMismatch
		}
		eventScope.ConnectionEpoch = binding.Scope.ConnectionEpoch
		scopedFinalTurn.AudioEpoch = binding.AudioEpoch
		// Speech may recover on the authenticated replacement transport. Old
		// presentation/device commands must not acquire its fresh authority.
		event.Output.SuppressDeviceEffect = true
		event.Presentation = nil
		event.Emoji = nil
		var err error
		capability, err = c.Capabilities.Resolve(ctx, eventScope)
		if err != nil {
			return err
		}
		if err := capability.ValidateForScope(eventScope); err != nil {
			return err
		}
	}
	scopedFinalTurn.Scope = eventScope
	apply := func(output TextOutput, intent PresentationIntent, binding *SentenceAudioBinding) error {
		if len(queues) > 0 && queues[0] != nil {
			return queues[0].submit(ctx, result, scopedFinalTurn, capability, output, intent, event.Delivery, binding)
		}
		return c.applyPresentation(ctx, result, scopedFinalTurn, capability, output, intent, binding)
	}
	switch event.Type {
	case RuntimeEventSurface:
		if event.Surface == nil {
			return nil
		}
		surface := *event.Surface
		surface.Version = firstNonEmpty(surface.Version, SurfaceEventVersion)
		// The Runtime event envelope is the authoritative correlation scope. A
		// nested SurfaceEvent may have been built before Runtime assigned its
		// canonical run/turn IDs, so retaining non-empty nested values can make
		// the durable projection impossible to correlate with the terminal.
		surface.RequestID = eventScope.RequestID
		surface.TraceID = eventScope.TraceID
		surface.DeviceID = eventScope.DeviceID
		surface.SessionID = eventScope.SessionID
		surface.RunID = eventScope.RunID
		surface.TurnID = eventScope.TurnID
		surface.Text = NormalizePresentationText(surface.Text)
		if surface.Type == SurfaceEventOutput && surface.Text == "" {
			return nil
		}
		if surface.Text != "" {
			surface.TextSHA256 = stableHash(surface.Text)
		}
		surface.CreatedUnixMS = firstNonEmptyUnixMS(surface.CreatedUnixMS)
		recorded, err := c.Surfaces.Append(ctx, surface)
		if err != nil {
			return err
		}
		result.SurfaceEvents = append(result.SurfaceEvents, recorded)
		result.SurfaceRevision = recorded.Revision
		c.deliverSurface(ctx, recorded)
	case RuntimeEventAgentTerminal:
		if event.AgentTerminal == nil {
			return nil
		}
		terminal := event.AgentTerminal.WithScope(eventScope)
		if event.DeliveryBinding != nil {
			terminal.ConnectionEpoch = eventScope.ConnectionEpoch
			terminal.ConnectionEpochToken = fmt.Sprint(eventScope.ConnectionEpoch)
			terminal.AudioEpoch = scopedFinalTurn.AudioEpoch
		}
		if terminal.Kind == "" {
			terminal.Kind = TerminalKindAgent
		}
		if terminal.Generation == 0 {
			terminal.Generation = 1
		}
		if terminal.AudioEpoch == 0 {
			terminal.AudioEpoch = scopedFinalTurn.AudioEpoch
		}
		recorded, _, err := c.Terminals.Record(ctx, terminal)
		if err != nil {
			return err
		}
		result.AgentTerminals = append(result.AgentTerminals, recorded)
		if _, err := c.appendTerminalSurface(ctx, result, recorded); err != nil {
			return err
		}
	case RuntimeEventOutput:
		if err := c.admitEmoji(ctx, scopedFinalTurn, capability, &event); err != nil {
			return err
		}
		output := event.Output.normalized(stableID("output", eventScope.RunID, eventScope.TurnID), stableID("segment", eventScope.RunID, eventScope.TurnID, finalTurn.Revision))
		output.Text = NormalizePresentationText(output.Text)
		if output.Text == "" {
			return nil
		}
		output.TextSHA256 = stableHash(output.Text)
		if !output.SuppressSurface {
			outputEvent, err := c.appendOutputSurface(ctx, result, eventScope, output)
			if err != nil {
				return err
			}
			result.SurfaceRevision = outputEvent.Revision
		}
		sentenceEffect := event.Presentation != nil && event.Presentation.SentenceExpression != nil && !output.SuppressDeviceEffect
		if event.Presentation != nil && !output.SuppressDeviceEffect && !sentenceEffect {
			if err := apply(output, *event.Presentation, nil); err != nil {
				result.DeliveryErrors = append(result.DeliveryErrors, safeError(err))
			}
		}
		var onAudio func(*SentenceAudioBinding)
		notified := false
		if sentenceEffect {
			onAudio = func(binding *SentenceAudioBinding) {
				if notified {
					return
				}
				notified = true
				if err := apply(output, *event.Presentation, binding); err != nil {
					result.DeliveryErrors = append(result.DeliveryErrors, safeError(err))
				}
			}
		}
		if err := c.synthesizeAndPlay(ctx, result, scopedFinalTurn, output, event.Presentation, onAudio); err != nil {
			result.DeliveryErrors = append(result.DeliveryErrors, safeError(err))
		}
		if onAudio != nil && !notified {
			onAudio(nil)
		} // empty/failed synthesis cannot authorize an effect
		return nil
	case RuntimeEventPresentation:
		if len(capability.emojiOperations()) > 0 && event.Presentation != nil {
			copy := *event.Presentation
			copy.MotionCue = "MOTION_CUE_NONE"
			copy.SentenceExpression = &SentenceExpression{ContractVersion: SentenceExpressionVersion, Intent: "INTENT_NONE", ActionConstraint: "ACTION_CONSTRAINT_UNSPECIFIED", ValidUntilUnixMS: copy.ValidUntilUnixMS}
			event.Presentation = &copy
		}
		output := event.Output.normalized(stableID("output", eventScope.RunID, eventScope.TurnID), stableID("segment", eventScope.RunID, eventScope.TurnID, finalTurn.Revision))
		if event.Presentation != nil {
			if err := apply(output, *event.Presentation, nil); err != nil {
				result.DeliveryErrors = append(result.DeliveryErrors, safeError(err))
			}
		}
		return nil
	default:
		return fmt.Errorf("%w: unknown runtime event %q", ErrInvalidScope, event.Type)
	}
	return nil
}

func (c *Coordinator) synthesizeAndPlay(ctx context.Context, result *ProcessResult, finalTurn FinalTurn, output TextOutput, presentation *PresentationIntent, onAudio func(*SentenceAudioBinding)) error {
	started := c.now()
	spokenText := NormalizePresentationText(output.Text)
	if spokenText == "" {
		return nil
	}
	voiceStyle := "NEUTRAL"
	if presentation != nil {
		voiceStyle = firstNonEmpty(presentation.VoiceStyle, voiceStyle)
	}
	generation := finalTurn.Revision
	synthesisID := stableID("synthesis", finalTurn.Scope.SessionID, finalTurn.Scope.RunID, finalTurn.Scope.TurnID, output.OutputSegmentID, finalTurn.AudioEpoch, generation)
	intent := SpeechIntent{
		OutputLane:         output.OutputLane,
		Scope:              finalTurn.Scope,
		SynthesisID:        synthesisID,
		OutputID:           output.OutputID,
		OutputSegmentID:    output.OutputSegmentID,
		UtteranceID:        finalTurn.UtteranceID,
		DeliveryID:         synthesisID,
		Text:               spokenText,
		VoiceKey:           "default",
		VoiceVersion:       GatewayPolicyVersion,
		SemanticVoiceStyle: voiceStyle,
		Presentation:       presentationOrNeutral(presentation),
		FinalSentence:      output.Final && !output.ContinuePlayback,
		ValidUntilUnixMS:   presentationValidUntil(presentation),
		AudioEpoch:         finalTurn.AudioEpoch,
		PlaybackGeneration: generation,
		IdempotencyKey:     stableID("idem", finalTurn.Scope.IdempotencyKey, "tts", output.OutputSegmentID, generation),
		Execution: ExecutionRef{
			Scope:           finalTurn.Scope,
			ActionID:        "tts",
			OutputID:        output.OutputID,
			OutputSegmentID: output.OutputSegmentID,
			Generation:      generation,
			AudioEpoch:      finalTurn.AudioEpoch,
			DeliveryID:      synthesisID,
			StartedUnixMS:   started.UnixMilli(),
		},
	}
	playbackStarted := c.now()
	playbackRequest := PlaybackRequest{
		OutputLane:       output.OutputLane,
		ContinuePlayback: output.ContinuePlayback || !output.Final,
		Scope:            finalTurn.Scope,
		OutputID:         output.OutputID,
		OutputSegmentID:  output.OutputSegmentID,
		DeliveryID:       synthesisID,
		Text:             spokenText,
		Generation:       generation,
		AudioEpoch:       finalTurn.AudioEpoch,
		IdempotencyKey:   stableID("idem", finalTurn.Scope.IdempotencyKey, "playback", output.OutputSegmentID, generation),
		StartedUnixMS:    playbackStarted.UnixMilli(),
	}
	streamingPlayback, canStream := c.Playback.(StreamingPlaybackPort)
	if presentation != nil && presentation.SentenceExpression != nil && !output.SuppressDeviceEffect {
		expression := *presentation.SentenceExpression
		playbackRequest.SentenceExpression = &expression
		playbackRequest.ScreenExpression = presentation.ScreenExpression
		cap := finalTurn.Capability
		// Only immutable scalar ownership travels to the media writer; neither
		// device tools nor transcript/persona enters the durable effect record.
		playbackRequest.SentenceCapability = CapabilitySnapshot{SnapshotID: cap.SnapshotID, ContentSHA256: cap.ContentSHA256,
			TenantID: cap.TenantID, DeviceID: cap.DeviceID, SessionID: cap.SessionID, ConnectionEpoch: cap.ConnectionEpoch,
			ConnectionEpochToken: cap.ConnectionEpochToken, DeviceCatalogVersion: cap.DeviceCatalogVersion, Product: cap.Product}
		if cap.SupportsSentenceExpression() {
			for _, card := range cap.CapabilityCards {
				if card.CapabilityKey == SentenceExpressionVersion {
					frozen := card
					frozen.SupportedOperations = append([]string(nil), card.SupportedOperations...)
					playbackRequest.SentenceCapability.CapabilityCards = append(playbackRequest.SentenceCapability.CapabilityCards, frozen)
				}
			}
		}
	}
	if preparation, ok := c.Playback.(SentencePreparationPort); ok && playbackRequest.SentenceExpression != nil {
		preparation.PrepareSentence(ctx, playbackRequest)
	}
	var playbackStream PlaybackStream
	var chunks []PCMFrame
	audioNotified := false
	ttsTerminal, err := c.Synthesis.Synthesize(ctx, intent, func(chunk PCMFrame) error {
		cloned := clonePCMFrames([]PCMFrame{chunk})[0]
		if canStream {
			if playbackStream == nil {
				stream, beginErr := streamingPlayback.BeginStream(ctx, playbackRequest, cloned)
				if beginErr != nil {
					return beginErr
				}
				playbackStream = stream
			}
			if err := playbackStream.Write(ctx, cloned); err != nil {
				return err
			}
			if onAudio != nil && !audioNotified {
				audioNotified = true
				var binding *SentenceAudioBinding
				if source, ok := playbackStream.(SentenceBoundPlaybackStream); ok && presentation != nil && presentation.SentenceExpression != nil {
					if identity, err := source.SentenceAudioIdentity(); err == nil {
						if frozen, err := NewSentenceAudioBinding(playbackRequest, identity, *presentation.SentenceExpression); err == nil {
							binding = &frozen
						}
					}
				}
				onAudio(binding)
			}
			return nil
		}
		chunks = append(chunks, cloned)
		return nil
	})
	if err == nil && playbackStream == nil && len(chunks) == 0 {
		err = errors.New("speech synthesis completed without PCM audio")
	}
	ttsTerminal = normalizePortTerminal(ttsTerminal, TerminalKindTTS, finalTurn.Scope, intent.Execution, c.now(), err)
	recordedTTS, _, recordErr := c.Terminals.Record(ctx, ttsTerminal)
	if recordErr != nil {
		return recordErr
	}
	result.TTSTerminals = append(result.TTSTerminals, recordedTTS)
	if _, surfaceErr := c.appendTerminalSurface(ctx, result, recordedTTS); surfaceErr != nil {
		return surfaceErr
	}
	c.log(ctx, "device_gateway.phase6.tts", finalTurn.Scope, "tts", recordedTTS.Status, recordedTTS.ReasonCode, finalTurn.AudioEpoch, result.SurfaceRevision, started, err)
	if playbackStream == nil {
		if err != nil {
			return err
		}
		if recordedTTS.Status != TerminalStatusCompleted {
			return fmt.Errorf("speech synthesis terminal status %s: %s", recordedTTS.Status, recordedTTS.ReasonCode)
		}
		playbackRequest.Chunks = chunks
		playbackTerminal, playbackErr := c.Playback.Play(ctx, playbackRequest)
		return c.recordPlaybackTerminal(ctx, result, finalTurn, playbackRequest, playbackTerminal, playbackErr)
	}

	streamStatus, streamReason := TerminalStatusCompleted, "playback_stream_completed"
	if err != nil || recordedTTS.Status != TerminalStatusCompleted {
		streamStatus = TerminalStatusFailed
		streamReason = firstNonEmpty(recordedTTS.ReasonCode, "speech_synthesis_stream_failed")
	}
	playbackTerminal, playbackErr := playbackStream.Finish(ctx, streamStatus, streamReason)
	recordErr = c.recordPlaybackTerminal(ctx, result, finalTurn, playbackRequest, playbackTerminal, playbackErr)
	if err != nil {
		return err
	}
	if recordedTTS.Status != TerminalStatusCompleted {
		return fmt.Errorf("speech synthesis terminal status %s: %s", recordedTTS.Status, recordedTTS.ReasonCode)
	}
	return recordErr
}

func (c *Coordinator) recordPlaybackTerminal(ctx context.Context, result *ProcessResult, finalTurn FinalTurn, request PlaybackRequest, playbackTerminal TerminalRecord, err error) error {
	playbackTerminal = normalizePortTerminal(playbackTerminal, TerminalKindPlayback, finalTurn.Scope, ExecutionRef{
		Scope:           finalTurn.Scope,
		ActionID:        "playback",
		OutputID:        request.OutputID,
		OutputSegmentID: request.OutputSegmentID,
		Generation:      request.Generation,
		AudioEpoch:      finalTurn.AudioEpoch,
		DeliveryID:      request.DeliveryID,
		IdempotencyKey:  request.IdempotencyKey,
		StartedUnixMS:   request.StartedUnixMS,
	}, c.now(), err)
	recordedPlayback, _, recordErr := c.Terminals.Record(ctx, playbackTerminal)
	if recordErr != nil {
		return recordErr
	}
	result.PlaybackTerminals = append(result.PlaybackTerminals, recordedPlayback)
	if _, surfaceErr := c.appendTerminalSurface(ctx, result, recordedPlayback); surfaceErr != nil {
		return surfaceErr
	}
	c.log(ctx, "device_gateway.phase6.playback", finalTurn.Scope, "playback", recordedPlayback.Status, recordedPlayback.ReasonCode, finalTurn.AudioEpoch, result.SurfaceRevision, time.UnixMilli(request.StartedUnixMS), err)
	return err
}

func (c *Coordinator) deliverSurface(ctx context.Context, surface SurfaceEvent) {
	if c == nil || c.SurfaceOutput == nil || !surface.UserVisible {
		return
	}
	if err := c.SurfaceOutput.Deliver(ctx, surface); err != nil {
		c.log(ctx, "device_gateway.phase6.surface_delivery", Scope{
			RequestID: surface.RequestID, TraceID: surface.TraceID, DeviceID: surface.DeviceID,
			SessionID: surface.SessionID, RunID: surface.RunID, TurnID: surface.TurnID,
		}, "surface_delivery", TerminalStatusFailed, "live_surface_delivery_failed", 0, surface.Revision, c.now(), err)
	}
}

func (c *Coordinator) applyPresentation(ctx context.Context, result *ProcessResult, finalTurn FinalTurn, capability CapabilitySnapshot, output TextOutput, presentation PresentationIntent, bindings ...*SentenceAudioBinding) error {
	exec, err := c.preparePresentation(ctx, result, finalTurn, output, &presentation, bindings...)
	if err != nil {
		return err
	}
	if presentation.SentenceExpression != nil && exec.SentenceBinding != nil {
		if port, ok := c.Adapter.(SentencePresentationHandoff); ok {
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), presentationPersistenceTimeout)
			handled, err := port.HandoffSentencePresentation(persistCtx, capability, presentation, exec)
			cancel()
			if handled || err != nil {
				return err
			}
		}
	}
	_, err = c.executePresentation(ctx, result, capability, presentation, exec)
	return err
}

func (c *Coordinator) preparePresentation(ctx context.Context, result *ProcessResult, finalTurn FinalTurn, output TextOutput, presentation *PresentationIntent, bindings ...*SentenceAudioBinding) (ExecutionRef, error) {
	started := c.now()
	presentation.PolicyVersion = firstNonEmpty(presentation.PolicyVersion, GatewayPolicyVersion)
	presentation.SourceOutputID = firstNonEmpty(presentation.SourceOutputID, output.OutputID)
	presentation.SourceSegmentID = firstNonEmpty(presentation.SourceSegmentID, output.OutputSegmentID)
	presentationEvent, err := c.appendPresentationSurface(ctx, result, finalTurn.Scope, output, *presentation, finalTurn.Revision)
	if err != nil {
		return ExecutionRef{}, err
	}
	result.SurfaceRevision = presentationEvent.Revision
	c.deliverSurface(ctx, presentationEvent)
	exec := ExecutionRef{
		Scope:           finalTurn.Scope,
		ActionID:        stableID("effect", finalTurn.Scope.RunID, finalTurn.Scope.TurnID, output.OutputSegmentID),
		OutputID:        output.OutputID,
		OutputSegmentID: output.OutputSegmentID,
		Generation:      finalTurn.Revision,
		AudioEpoch:      finalTurn.AudioEpoch,
		IdempotencyKey:  stableID("idem", finalTurn.Scope.IdempotencyKey, "effect", output.OutputSegmentID, finalTurn.Revision),
		StartedUnixMS:   started.UnixMilli(),
	}
	if len(bindings) > 0 && bindings[0] != nil {
		copy := *bindings[0]
		exec.SentenceBinding = &copy
		exec.DeliveryID = copy.DeliveryID
	}
	return exec, nil
}

func (c *Coordinator) executePresentation(ctx context.Context, result *ProcessResult, capability CapabilitySnapshot, presentation PresentationIntent, exec ExecutionRef) (bool, error) {
	if status, reason := c.freezeSentenceExecution(ctx, presentation, exec); reason != "" {
		terminal := terminalFromExecution(TerminalKindDeviceEffect, status, reason, exec, c.now())
		terminal.Unevaluable = status == TerminalStatusUnevaluable
		if identity, ok := c.Adapter.(PresentationExecutionIdentityProvider); ok {
			terminal.CommandID, terminal.EffectID = identity.PresentationExecutionIdentity(presentation, exec)
		}
		return c.recordPresentationResult(ctx, result, DeviceEffectResult{Terminal: terminal}, exec, nil)
	}
	deviceResult, err := c.Adapter.ExecutePresentation(ctx, capability, presentation, exec)
	if identity, ok := c.Adapter.(PresentationExecutionIdentityProvider); ok {
		commandID, effectID := identity.PresentationExecutionIdentity(presentation, exec)
		deviceResult.Terminal.CommandID = firstNonEmpty(deviceResult.Terminal.CommandID, commandID)
		deviceResult.Terminal.EffectID = firstNonEmpty(deviceResult.Terminal.EffectID, effectID)
	}
	if err != nil && ctx.Err() != nil {
		deviceResult.Terminal.Status = statusForContext(ctx, TerminalStatusFailed)
		deviceResult.Terminal.ReasonCode = reasonForContext(ctx, "presentation_failed")
	}
	return c.recordPresentationResult(ctx, result, deviceResult, exec, err)
}

// Terminal evidence survives effect cancellation, but uses its own short
// persistence budget. A failed remote receipt submission remains in the existing
// durable Runtime terminal outbox and does not invalidate the local checkpoint.
func (c *Coordinator) recordPresentationResult(ctx context.Context, result *ProcessResult, deviceResult DeviceEffectResult, exec ExecutionRef, effectErr error) (bool, error) {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), presentationPersistenceTimeout)
	defer cancel()
	if len(deviceResult.UnsupportedEffects) > 0 {
		result.UnsupportedDowngrades = append(result.UnsupportedDowngrades, deviceResult.UnsupportedEffects...)
	}
	terminal := normalizePortTerminal(deviceResult.Terminal, TerminalKindDeviceEffect, exec.Scope, exec, c.now(), effectErr)
	recorded, _, recordErr := c.Terminals.Record(persistCtx, terminal)
	if recordErr != nil {
		return false, recordErr
	}
	return c.publishPresentationTerminal(persistCtx, result, recorded, exec, effectErr)
}

func (c *Coordinator) replayPresentationResult(ctx context.Context, result *ProcessResult, recorded TerminalRecord, exec ExecutionRef) (bool, error) {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), presentationPersistenceTimeout)
	defer cancel()
	return c.publishPresentationTerminal(persistCtx, result, recorded, exec, nil)
}

func (c *Coordinator) publishPresentationTerminal(ctx context.Context, result *ProcessResult, recorded TerminalRecord, exec ExecutionRef, effectErr error) (bool, error) {
	if !IsFinalStatus(recorded.Status) {
		return false, fmt.Errorf("presentation receipt is not final: %s", recorded.Status)
	}
	result.DeviceEffectTerminals = append(result.DeviceEffectTerminals, recorded)
	if _, surfaceErr := c.appendTerminalSurface(ctx, result, recorded); surfaceErr != nil {
		return false, surfaceErr
	}
	c.log(ctx, "device_gateway.phase6.device_effect", exec.Scope, "device_effect", recorded.Status, recorded.ReasonCode, exec.AudioEpoch, result.SurfaceRevision, time.UnixMilli(exec.StartedUnixMS), effectErr)
	if c.DeviceEffects != nil && IsFinalStatus(recorded.Status) {
		if submitErr := c.DeviceEffects.SubmitDeviceEffectTerminal(ctx, recorded); submitErr != nil {
			return true, submitErr
		}
	}
	return true, effectErr
}

func (c *Coordinator) appendOutputSurface(ctx context.Context, result *ProcessResult, scope Scope, output TextOutput) (SurfaceEvent, error) {
	event, err := c.Surfaces.Append(ctx, SurfaceEvent{
		Version:         SurfaceEventVersion,
		Type:            SurfaceEventOutput,
		RequestID:       scope.RequestID,
		TraceID:         scope.TraceID,
		DeviceID:        scope.DeviceID,
		SessionID:       scope.SessionID,
		RunID:           scope.RunID,
		TurnID:          scope.TurnID,
		OutputID:        output.OutputID,
		OutputSegmentID: output.OutputSegmentID,
		Text:            output.Text,
		TextSHA256:      output.TextSHA256,
		CreatedUnixMS:   c.now().UnixMilli(),
	})
	if err != nil {
		return SurfaceEvent{}, err
	}
	result.SurfaceEvents = append(result.SurfaceEvents, event)
	return event, nil
}

func (c *Coordinator) appendPresentationSurface(
	ctx context.Context,
	result *ProcessResult,
	scope Scope,
	output TextOutput,
	presentation PresentationIntent,
	segmentRevision uint64,
) (SurfaceEvent, error) {
	surfaceEventID := firstNonEmpty(presentation.IntentID, stableID(
		"presentation_surface",
		scope.RunID,
		scope.TurnID,
		output.OutputSegmentID,
		segmentRevision,
		presentation.ScreenExpression,
		presentation.VoiceStyle,
		presentation.MotionCue,
		presentation.DeviceEffect,
		presentation.PolicyVersion,
	))
	event, err := c.Surfaces.Append(ctx, SurfaceEvent{
		Version:         SurfaceEventVersion,
		Type:            SurfaceEventPresentation,
		SurfaceEventID:  surfaceEventID,
		SurfaceID:       scope.SurfaceID,
		SurfaceKind:     "SURFACE_KIND_DEVICE",
		Operation:       "SURFACE_OPERATION_APPEND",
		SegmentRevision: segmentRevision,
		ModelVisible:    false,
		UserVisible:     true,
		RequestID:       scope.RequestID,
		TraceID:         scope.TraceID,
		DeviceID:        scope.DeviceID,
		SessionID:       scope.SessionID,
		RunID:           scope.RunID,
		TurnID:          scope.TurnID,
		OutputID:        output.OutputID,
		OutputSegmentID: output.OutputSegmentID,
		Presentation:    &presentation,
		CreatedUnixMS:   c.now().UnixMilli(),
	})
	if err != nil {
		return SurfaceEvent{}, err
	}
	result.SurfaceEvents = append(result.SurfaceEvents, event)
	return event, nil
}

func (c *Coordinator) appendTerminalSurface(ctx context.Context, result *ProcessResult, terminal TerminalRecord) (SurfaceEvent, error) {
	event, err := c.Surfaces.Append(ctx, SurfaceEvent{
		Version:         SurfaceEventVersion,
		Type:            SurfaceEventTerminal,
		RequestID:       terminal.RequestID,
		TraceID:         terminal.TraceID,
		DeviceID:        terminal.DeviceID,
		SessionID:       terminal.SessionID,
		RunID:           terminal.RunID,
		TurnID:          terminal.TurnID,
		OutputID:        terminal.OutputID,
		OutputSegmentID: terminal.OutputSegmentID,
		Terminal:        &terminal,
		CreatedUnixMS:   c.now().UnixMilli(),
	})
	if err != nil {
		return SurfaceEvent{}, err
	}
	result.SurfaceEvents = append(result.SurfaceEvents, event)
	result.SurfaceRevision = event.Revision
	return event, nil
}

func (c *Coordinator) now() time.Time {
	if c == nil || c.clock == nil {
		return time.Now().UTC()
	}
	return c.clock().UTC()
}

func (c *Coordinator) log(ctx context.Context, message string, scope Scope, phase string, status TerminalStatus, reason string, audioEpoch uint64, surfaceRevision uint64, started time.Time, err error) {
	if c == nil || c.Logger == nil {
		return
	}
	level := slog.LevelInfo
	if status == TerminalStatusFailed || status == TerminalStatusTimedOut {
		level = slog.LevelWarn
	}
	fields := []any{
		"tenant_id", scope.TenantID,
		"trace_id", scope.TraceID,
		"request_id", scope.RequestID,
		"device_id", scope.DeviceID,
		"session_id", scope.SessionID,
		"run_id", scope.RunID,
		"turn_id", scope.TurnID,
		"connection_epoch", scope.ConnectionEpoch,
		"audio_epoch", audioEpoch,
		"surface_revision", surfaceRevision,
		"policy", GatewayPolicyVersion,
		"phase", phase,
		"status", string(status),
		"reason_code", reason,
		"duration_ms", c.now().Sub(started).Milliseconds(),
	}
	if err != nil {
		fields = append(fields, "error", safeError(err))
	}
	c.Logger.Log(ctx, level, message, fields...)
}

func normalizePortTerminal(terminal TerminalRecord, kind TerminalKind, scope Scope, exec ExecutionRef, completedAt time.Time, portErr error) TerminalRecord {
	if terminal.Kind == "" {
		terminal.Kind = kind
	}
	if portErr != nil && (terminal.Status == "" || terminal.Status == TerminalStatusCompleted || terminal.Status == TerminalStatusAccepted) {
		terminal.Status = statusForPortError(portErr)
		terminal.ReasonCode = reasonForPortError(portErr, terminal.Status)
	} else if terminal.Status == "" {
		terminal.Status = statusForPortError(portErr)
	}
	if terminal.ReasonCode == "" {
		terminal.ReasonCode = reasonForPortError(portErr, terminal.Status)
	}
	if terminal.Generation == 0 {
		terminal.Generation = exec.Generation
	}
	if terminal.AudioEpoch == 0 {
		terminal.AudioEpoch = exec.AudioEpoch
	}
	if terminal.StartedUnixMS == 0 {
		terminal.StartedUnixMS = exec.StartedUnixMS
	}
	if terminal.CompletedUnixMS == 0 {
		terminal.CompletedUnixMS = completedAt.UnixMilli()
	}
	if terminal.DurationMS == 0 && terminal.StartedUnixMS > 0 {
		terminal.DurationMS = completedAt.Sub(time.UnixMilli(terminal.StartedUnixMS)).Milliseconds()
	}
	terminal.ActionID = firstNonEmpty(terminal.ActionID, exec.ActionID)
	terminal.OutputID = firstNonEmpty(terminal.OutputID, exec.OutputID)
	terminal.OutputSegmentID = firstNonEmpty(terminal.OutputSegmentID, exec.OutputSegmentID)
	terminal.DeliveryID = firstNonEmpty(terminal.DeliveryID, exec.DeliveryID)
	terminal.SynthesisID = firstNonEmpty(terminal.SynthesisID, exec.DeliveryID)
	if kind == TerminalKindPlayback {
		terminal.PlaybackID = firstNonEmpty(terminal.PlaybackID, stableID("playback", exec.Scope.SessionID, exec.OutputSegmentID, exec.Generation))
		terminal.SentenceSeq = firstNonZero(terminal.SentenceSeq, 1)
	}
	if kind == TerminalKindDeviceEffect {
		terminal.EffectID = firstNonEmpty(terminal.EffectID, terminal.CommandID, exec.ActionID)
	}
	terminal.IdempotencyKey = firstNonEmpty(terminal.IdempotencyKey, exec.IdempotencyKey, scope.IdempotencyKey)
	return terminal.WithScope(scope)
}

func reasonForPortError(err error, status TerminalStatus) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "caller_cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case err != nil:
		return "dependency_failed"
	case status == TerminalStatusCompleted:
		return "completed"
	case status == TerminalStatusAccepted:
		return "accepted"
	default:
		return strings.ToLower(string(status))
	}
}

func statusForPortError(err error) TerminalStatus {
	switch {
	case errors.Is(err, context.Canceled):
		return TerminalStatusCancelled
	case errors.Is(err, context.DeadlineExceeded):
		return TerminalStatusTimedOut
	case err != nil:
		return TerminalStatusFailed
	default:
		return TerminalStatusUnevaluable
	}
}

func presentationValidUntil(presentation *PresentationIntent) int64 {
	if presentation == nil {
		return 0
	}
	return presentation.ValidUntilUnixMS
}

func presentationOrNeutral(presentation *PresentationIntent) PresentationIntent {
	if presentation == nil {
		return PresentationIntent{VoiceStyle: "VOICE_STYLE_NEUTRAL", PolicyVersion: GatewayPolicyVersion}
	}
	copy := *presentation
	copy.VoiceStyle = firstNonEmpty(copy.VoiceStyle, "VOICE_STYLE_NEUTRAL")
	copy.PolicyVersion = firstNonEmpty(copy.PolicyVersion, GatewayPolicyVersion)
	return copy
}

func safeError(err error) string {
	if err == nil {
		return ""
	}
	value := strings.TrimSpace(err.Error())
	if len(value) > 160 {
		value = value[:160]
	}
	return value
}
