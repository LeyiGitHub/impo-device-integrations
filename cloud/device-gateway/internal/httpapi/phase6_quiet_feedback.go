package httpapi

import "time"

// Both an explicit stop and a SILENT response decision use the same negotiated
// feedback contract. Quiet listening is presentation, not an ASR admission lock.
func (s *Session) phase6QuietFeedbackPlan(id string) (deviceResponseFeedbackPlan, string, bool) {
	tool, ok := s.mcpTool(deviceResponseFeedbackToolName)
	semantics, modalities, advertised := advertisedResponseFeedbackCapabilities(tool)
	if _, supported := semantics[deviceResponseFeedbackSemantic]; !ok || !advertised || !supported {
		return deviceResponseFeedbackPlan{}, "acknowledged_silence_not_advertised", false
	}
	selected := []string{}
	for _, kind := range []string{"TEXT", "EXPRESSION", "MOTION"} {
		if _, ok := modalities[kind]; ok {
			selected = append(selected, kind)
		}
	}
	if len(selected) == 0 {
		return deviceResponseFeedbackPlan{}, "no_supported_modality", false
	}
	snapshot := s.coordinatorSnapshot()
	s.agentStateMu.Lock()
	if s.phase6QuietFenceID != id || s.phase6QuietFence == 0 {
		s.phase6QuietFenceID = id
		s.phase6QuietFence = s.nextPhase6DeviceFenceLocked()
	}
	generation := s.phase6QuietFence
	s.agentStateMu.Unlock()
	return deviceResponseFeedbackPlan{feedbackID: id, playbackGeneration: generation,
		logicalSessionID: s.ID, sessionGeneration: snapshot.SessionGeneration, coordinatorEpoch: snapshot.CoordinatorEpoch, stateVersion: snapshot.StateVersion,
		duration: 3 * time.Second, expiresAt: time.Now().Add(time.Second), modalities: selected}, "", true
}

func (s *Session) presentPhase6QuietListening(utteranceID string) {
	s.enterPhase6QuietGate(0, "")
	plan, reason, ok := s.phase6QuietFeedbackPlan(newID("quiet_stop"))
	if !ok {
		s.server.log(s.Context, "device_gateway.phase6.quiet_feedback.skipped", s.ID, map[string]any{"reason": reason, "utterance_id": utteranceID})
		return
	}
	s.agentStateMu.Lock()
	s.deviceFeedbackSequence++
	plan.sequence = s.deviceFeedbackSequence
	s.deviceFeedbackCurrentID, s.deviceFeedbackExpiresAt = plan.feedbackID, plan.expiresAt
	s.phase6TouchPending = false
	s.agentStateMu.Unlock()
	s.signalVoiceStateChanged()
	go s.dispatchDeviceResponseFeedback(plan)
}

// Keep the stop in the same bounded history consulted by FastDecide. It is a
// deterministic SILENT turn, not a new persistent response policy.
func (s *Session) recordPhase6QuietControl(text, utteranceID string) {
	s.agentStateMu.Lock()
	contextID := firstNonEmpty(s.voiceConversationContextID, s.ID)
	s.phase6TouchPending = false
	s.phase6TouchContext = ""
	s.agentStateMu.Unlock()
	state := &s.phase6Response
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.contextID != contextID || state.calls == nil {
		state.contextID = contextID
		state.history = nil
		state.order = nil
		state.calls = make(map[string]*phase6ResponseFuture)
	}
	key := "control:" + utteranceID
	state.history = append(state.history, phase6ResponseTurn{Speaker: "主人", Text: text, key: key})
	if len(state.history) > 16 {
		state.history = state.history[len(state.history)-16:]
	}
	state.order = append(state.order, key)
	if len(state.order) > 128 {
		delete(state.calls, state.order[0])
		state.order = state.order[1:]
	}
}
