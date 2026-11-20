package httpapi

import (
	"context"
	"io"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/observability"
)

func TestNormalizeResponseDecisionDefaultsToEnforce(t *testing.T) {
	mode, policy := normalizeResponseDecisionConfig(consumerRuntimeResponseDecisionConfig{})
	if mode != "ENFORCE" || policy != "FAST_DECIDE_V1" {
		t.Fatalf("default response decision = %q/%q", mode, policy)
	}
	mode, policy = normalizeResponseDecisionConfig(consumerRuntimeResponseDecisionConfig{Mode: "OFF"})
	if mode != "OFF" || policy != "" {
		t.Fatalf("explicit OFF = %q/%q", mode, policy)
	}
}

func TestInterruptSilentCooldownNormalizesToBoundedThirtySeconds(t *testing.T) {
	for _, test := range []struct {
		input int
		want  int
	}{
		{input: 0, want: defaultInterruptSilentCooldownSeconds},
		{input: 1, want: minInterruptSilentCooldownSeconds},
		{input: 30, want: 30},
		{input: 120, want: maxInterruptSilentCooldownSeconds},
	} {
		config, ok := normalizeConsumerInteractionConfig(consumerRuntimeInteractionConfig{
			Mode: "full_duplex", InterruptSilentCooldownSeconds: test.input,
		})
		if !ok || config.InterruptSilentCooldownSeconds != test.want {
			t.Fatalf("input=%d normalized=%+v ok=%v", test.input, config, ok)
		}
	}
}

func TestResponseDecisionBoundaryWakeRuleDoesNotUseMiddleMention(t *testing.T) {
	tests := []struct {
		text      string
		matched   bool
		modelText string
	}{
		{text: "悟空，帮我讲个故事", matched: true, modelText: "帮我讲个故事"},
		{text: "哎大圣，你觉得谁更厉害", matched: true, modelText: "你觉得谁更厉害"},
		{text: "帮我讲个故事，悟空", matched: true, modelText: "帮我讲个故事"},
		{text: "我喜欢悟空这个角色", matched: false, modelText: "我喜欢悟空这个角色"},
		{text: "大家都说悟空很厉害", matched: false, modelText: "大家都说悟空很厉害"},
	}
	for _, test := range tests {
		invocation := parseFollowupWakeInvocation(test.text, []string{"悟空", "大圣"})
		if invocation.Matched != test.matched || invocation.ModelText != test.modelText {
			t.Fatalf("text %q invocation=%+v", test.text, invocation)
		}
	}
}

func TestNormalContinuousFollowupUsesStrictTurnAdmission(t *testing.T) {
	session, startedAt := responseDecisionStartedSession(t, followupPolicyStagedWakeWord, 75)

	open := session.decideFollowupGate("我觉得明天可以去打球", startedAt.Add(time.Second), startedAt.Add(time.Second))
	if open.Action != followupGateAdmit || open.ResponseDecision == nil ||
		open.ResponseDecision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 || open.Reason != "open_phase" {
		t.Fatalf("normal OPEN decision = %+v", open)
	}
	session.settleFollowupRunWithoutPlayback("", "test")

	// After the former OPEN window expires, ordinary speech is still evaluated
	// before Quick/Main; only an actual SILENT interruption starts wake-only.
	guarded := session.decideFollowupGate("那家餐厅离球场很近", startedAt.Add(50*time.Second), startedAt.Add(50*time.Second))
	if guarded.Action != followupGateAdmit || guarded.ResponseDecision == nil ||
		guarded.ResponseDecision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 || guarded.Reason != "guarded_turn_admission" {
		t.Fatalf("normal GUARDED decision = %+v", guarded)
	}
	session.settleFollowupRunWithoutPlayback("", "test")

	direct := session.decideFollowupGate("悟空，帮我查一下天气", startedAt.Add(51*time.Second), startedAt.Add(51*time.Second))
	if direct.Action != followupGateAdmit || direct.ResponseDecision == nil ||
		direct.ResponseDecision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 ||
		direct.ModelText != "悟空，帮我查一下天气" {
		t.Fatalf("direct-address decision = %+v", direct)
	}
}

func TestSpeakerEvidenceWithoutPlaybackInterruptionCannotTriggerFastDecide(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	baseVoice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	voice := &responseDecisionRecordingVoiceSession{
		idleVoiceSession:  baseVoice,
		responseDecisions: make(chan *agentv1.ResponseDecisionContext, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "speaker-evidence-without-interruption", server: server, agent: voice,
		disableVoiceprint: true, audioEpoch: 1, audioAwaiting: true, audioStarted: true,
		interactionKnown: true, interactionContinuous: true, interactionMode: "full_duplex",
		voiceConversationContextID: "voice:speaker-evidence-without-interruption:1",
		followupPlaybackCompleted:  make(map[string]followupCompletedPlayback),
		followupPlaybackInvalid:    make(map[string]time.Time),
		pendingTTS:                 map[string]*pendingTTSAudio{},
		deliveredTTS:               map[string]struct{}{},
	}
	session.agentRuntimeGeneration.Store(1)
	session.applyLatestFollowupRuntimeConfig(21, normalizedConsumerInteractionConfig{
		Mode: "full_duplex", FollowupIdleSeconds: 60,
		FollowupPolicyMode: followupPolicyOff, FollowupOpenPercent: 75,
		ResponseDecisionMode: "ENFORCE", ResponseDecisionPolicy: "FAST_DECIDE_V1",
	}, consumerRuntimeResolvedWakeWord{
		Enabled: true, Primary: "悟空", Aliases: []string{"大圣"}, Source: "device_config", ConfigRevision: 21,
	})

	event := asrCommitted("我算出来是十二", 1, true)
	result := event.GetAsr()
	result.UtteranceId = "ordinary-non-owner-turn"
	result.SpeakerSummary = agentv1.SpeakerRole_SPEAKER_ROLE_NON_OWNER
	result.SpeakerIdentityReason = "SPEAKER_COMPARE_OK"
	result.SpeakerIdentitySegments = []*agentv1.SpeakerIdentitySegment{{
		StartTimeMs: 0, EndTimeMs: 900, ClusterId: "3d:0",
		Role: agentv1.SpeakerRole_SPEAKER_ROLE_NON_OWNER, Reason: "SPEAKER_COMPARE_OK",
	}}
	session.handleAgentAudioEvent(event)

	select {
	case decision := <-voice.responseDecisions:
		if decision == nil || decision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_FORCE_SPEAK ||
			decision.GetForceSpeakReason() != "first_wake_turn_force_speak" {
			t.Fatalf("first speaker-aware turn decision = %+v, want FORCE_SPEAK", decision)
		}
	case <-time.After(time.Second):
		t.Fatal("ordinary speaker-aware turn was not submitted to Agent")
	}
	select {
	case revision := <-baseVoice.inputRevisions:
		if revision.GetEvidence().GetSpeakerSummary() != agentv1.SpeakerRole_SPEAKER_ROLE_NON_OWNER ||
			len(revision.GetEvidence().GetSpeakerIdentitySegments()) != 1 {
			t.Fatalf("speaker evidence was not preserved: %+v", revision.GetEvidence())
		}
	case <-time.After(time.Second):
		t.Fatal("ordinary speaker-aware revision was not forwarded")
	}
	session.followupGateMu.Lock()
	inFlight := session.followupWindow.InFlight
	session.followupGateMu.Unlock()
	if inFlight {
		t.Fatal("speaker evidence without playback interruption left follow-up in flight")
	}
}

func TestResponseDecisionOnlyConfigGatesOrdinaryFollowups(t *testing.T) {
	session, startedAt := responseDecisionStartedSession(t, followupPolicyOff, 25)
	session.followupGateMu.Lock()
	latest := session.followupLatest
	session.followupGateMu.Unlock()
	if !latest.Enabled || latest.StagedAdmissionEnabled || !latest.ResponseDecisionEnabled {
		t.Fatalf("response-only config = %+v", latest)
	}

	for index, text := range []string{"我觉得明天可以去打球", "那家餐厅离球场很近"} {
		at := startedAt.Add(time.Duration(1+index*30) * time.Second)
		decision := session.decideFollowupGate(text, at, at)
		if decision.Action != followupGateAdmit || decision.ResponseDecision == nil ||
			decision.ResponseDecision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 {
			t.Fatalf("ordinary response-only decision = %+v", decision)
		}
		session.settleFollowupRunWithoutPlayback("", "test")
	}
}

func TestResponseDecisionUsesGenericFallbackWithoutWakeWordIdentity(t *testing.T) {
	session := followupTestSession()
	session.ID = "device-session"
	session.voiceConversationContextID = "voice:device-session:no-wake-word"
	session.applyLatestFollowupRuntimeConfig(23, normalizedConsumerInteractionConfig{
		Mode: "full_duplex", FollowupIdleSeconds: 60,
		FollowupPolicyMode: followupPolicyOff, FollowupOpenPercent: 75,
		ResponseDecisionMode: "ENFORCE", ResponseDecisionPolicy: "FAST_DECIDE_V1",
	}, consumerRuntimeResolvedWakeWord{
		Enabled: false, Source: "unavailable", ConfigRevision: 23,
	})

	session.followupGateMu.Lock()
	latest := cloneFollowupWindowConfig(session.followupLatest)
	session.followupGateMu.Unlock()
	if !latest.Enabled || latest.StagedAdmissionEnabled || !latest.ResponseDecisionEnabled {
		t.Fatalf("no-wake response config = %+v", latest)
	}
	if len(latest.WakeWords) != 0 || latest.ResponseDecisionTargetSpeaker != defaultResponseDecisionTargetSpeaker ||
		latest.ResponseDecisionTargetSource != "generic_fallback" {
		t.Fatalf("no-wake response identity = %+v", latest)
	}

	if initial := session.initialResponseDecisionContext(); initial == nil || initial.GetTargetSpeaker() != defaultResponseDecisionTargetSpeaker {
		t.Fatalf("initial no-wake response decision = %+v", initial)
	}
	if context := session.responseDecisionContext(latest, agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_FAST_DECIDE_V1, ""); context == nil || context.GetTargetSpeaker() != defaultResponseDecisionTargetSpeaker {
		t.Fatalf("no-wake Fast Decide context = %+v", context)
	}
}

func TestUnavailableWakeWordDisablesStagedAdmissionButKeepsResponseDecision(t *testing.T) {
	session := followupTestSession()
	session.voiceConversationContextID = "voice:device-session:staged-no-wake"
	session.applyLatestFollowupRuntimeConfig(24, normalizedConsumerInteractionConfig{
		Mode: "full_duplex", FollowupIdleSeconds: 60,
		FollowupPolicyMode: followupPolicyStagedWakeWord, FollowupOpenPercent: 75,
		ResponseDecisionMode: "ENFORCE", ResponseDecisionPolicy: "FAST_DECIDE_V1",
	}, consumerRuntimeResolvedWakeWord{
		Enabled: false, Source: "unavailable", ConfigRevision: 24,
	})

	session.followupGateMu.Lock()
	latest := session.followupLatest
	session.followupGateMu.Unlock()
	if !latest.Enabled || latest.StagedAdmissionEnabled || !latest.ResponseDecisionEnabled ||
		latest.ResponseDecisionTargetSpeaker != defaultResponseDecisionTargetSpeaker {
		t.Fatalf("unavailable identity config = %+v", latest)
	}
}

func TestPlaybackInterruptionAndBoundaryWakeUseUnifiedTurnDecision(t *testing.T) {
	t.Run("ordinary interruption", func(t *testing.T) {
		session, startedAt := responseDecisionStartedSession(t, followupPolicyStagedWakeWord, 75)
		interruptedAt := startedAt.Add(2 * time.Second)
		if !session.resetFollowupWindowAfterPlaybackInterruption(interruptedAt, 11, 2, "old-run") {
			t.Fatal("failed to create interruption window")
		}
		decision := session.decideFollowupGateWithEasyTurn("你刚才说的是什么意思", interruptedAt, interruptedAt, true)
		if decision.Action != followupGateAdmit || decision.ResponseDecision == nil ||
			decision.ResponseDecision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 {
			t.Fatalf("interruption decision = %+v", decision)
		}
	})

	t.Run("explicit boundary wake", func(t *testing.T) {
		session, startedAt := responseDecisionStartedSession(t, followupPolicyStagedWakeWord, 75)
		interruptedAt := startedAt.Add(2 * time.Second)
		if !session.resetFollowupWindowAfterPlaybackInterruption(interruptedAt, 12, 3, "old-run") {
			t.Fatal("failed to create interruption window")
		}
		decision := session.decideFollowupGateWithEasyTurn("悟空，换个话题", interruptedAt, interruptedAt, true)
		if decision.Action != followupGateAdmit || decision.ResponseDecision == nil ||
			decision.ResponseDecision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 ||
			decision.ModelText != "悟空，换个话题" {
			t.Fatalf("direct interruption decision = %+v", decision)
		}
	})
}

func TestSilentDecisionDoesNotGateTheNextTurn(t *testing.T) {
	session, startedAt := responseDecisionStartedSession(t, followupPolicyStagedWakeWord, 75)
	interruptedAt := startedAt.Add(2 * time.Second)
	if !session.resetFollowupWindowAfterPlaybackInterruption(interruptedAt, 21, 4, "old-run") {
		t.Fatal("failed to create interruption window")
	}
	first := session.decideFollowupGateWithEasyTurn("旁边的人在聊天", interruptedAt, interruptedAt, true)
	if first.ResponseDecision == nil || first.ResponseDecision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 {
		t.Fatalf("first interruption decision = %+v", first)
	}
	session.settleFollowupRunWithoutPlayback("", "response_silent")
	secondAt := interruptedAt.Add(time.Second)
	second := session.decideFollowupGate("另一个人继续聊天", secondAt, secondAt)
	if second.Action != followupGateAdmit || second.ResponseDecision == nil ||
		second.ResponseDecision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 {
		t.Fatalf("post-SILENT turn was gated: %+v", second)
	}
}

func TestStaleSilentDecisionCannotSettleNewerRun(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session, _ := responseDecisionStartedSession(t, followupPolicyStagedWakeWord, 75)
	session.Context = context.Background()
	session.server = server
	setCurrentAgentRunForTest(session, "new-run")
	session.followupGateMu.Lock()
	session.followupWindow.InFlight = true
	session.followupWindow.InFlightPhase = "OPEN"
	session.followupGateMu.Unlock()

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_ResponseDecision{ResponseDecision: &agentv1.ResponseDecisionEvent{
			ClientTurnId: "old-turn", RunId: "old-run",
			PredictedDisposition: agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT,
			AppliedDisposition:   agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT,
			Mode:                 agentv1.ResponseDecisionMode_RESPONSE_DECISION_ENFORCE,
			ReasonCode:           "FAST_DECIDE_OK",
		}},
	})

	session.followupGateMu.Lock()
	window := session.followupWindow
	session.followupGateMu.Unlock()
	if !window.InFlight || window.InFlightPhase != "OPEN" {
		t.Fatalf("stale SILENT mutated newer run state: %+v", window)
	}
}

func TestTurnAdmissionSilentSettlesPendingTurnWithoutRun(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := followupTestSession()
	session.Context = context.Background()
	session.ID = "turn-admission-silent"
	session.server = server
	session.audioEpoch = 7
	session.captureActive = true
	session.audioAwaiting = true
	session.audioStarted = true
	session.agentTurnID = "turn-v2"
	session.agentTurnAudioEpoch = 7

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_ResponseDecision{ResponseDecision: &agentv1.ResponseDecisionEvent{
			ClientTurnId:         "turn-v2",
			Policy:               agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2,
			PredictedDisposition: agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT,
			AppliedDisposition:   agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT,
			Mode:                 agentv1.ResponseDecisionMode_RESPONSE_DECISION_ENFORCE,
			ReasonCode:           "FAST_DECIDE_OK",
		}},
	})

	session.agentStateMu.Lock()
	turnID, runID := session.agentTurnID, session.agentRunID
	awaiting, captureActive := session.audioAwaiting, session.captureActive
	session.agentStateMu.Unlock()
	if turnID != "" || runID != "" || !awaiting || !captureActive {
		t.Fatalf("V2 SILENT did not settle and rearm: turn=%q run=%q awaiting=%v capture=%v", turnID, runID, awaiting, captureActive)
	}
}

func TestRunBoundTurnAdmissionSilentUsesNormalDialoguePath(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session, _ := responseDecisionStartedSession(t, followupPolicyStagedWakeWord, 75)
	session.Context = context.Background()
	session.server = server
	setCurrentAgentRunForTest(session, "normal-run")
	session.followupGateMu.Lock()
	session.followupWindow.InFlight = true
	session.followupWindow.InFlightPhase = "OPEN"
	session.followupGateMu.Unlock()

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_ResponseDecision{ResponseDecision: &agentv1.ResponseDecisionEvent{
			ClientTurnId: "normal-turn", RunId: "normal-run",
			Execution:            &agentv1.ExecutionRef{RunId: "normal-run", ExecutionId: "normal-execution", Generation: 1},
			Policy:               agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2,
			PredictedDisposition: agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT,
			AppliedDisposition:   agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT,
			Mode:                 agentv1.ResponseDecisionMode_RESPONSE_DECISION_ENFORCE,
			ReasonCode:           "FAST_DECIDE_OK",
		}},
	})

	session.followupGateMu.Lock()
	inFlight := session.followupWindow.InFlight
	session.followupGateMu.Unlock()
	if inFlight {
		t.Fatalf("run-bound V2 path remained in flight")
	}
}

func TestResponseDecisionOffStillRecordsFirstTurnAsForceSpeak(t *testing.T) {
	session := followupTestSession()
	session.voiceConversationContextID = "voice:device-session:off"
	session.applyLatestFollowupRuntimeConfig(22, normalizedConsumerInteractionConfig{
		Mode: "full_duplex", FollowupIdleSeconds: 60,
		FollowupPolicyMode: followupPolicyOff, FollowupOpenPercent: 75,
		ResponseDecisionMode: "OFF",
	}, consumerRuntimeResolvedWakeWord{
		Enabled: true, Primary: "悟空", Source: "device_config", ConfigRevision: 22,
	})

	session.followupGateMu.Lock()
	latest := session.followupLatest
	session.followupGateMu.Unlock()
	if latest.Enabled || latest.StagedAdmissionEnabled || latest.ResponseDecisionEnabled {
		t.Fatalf("disabled response decision enabled follow-up state: %+v", latest)
	}
	if got := session.initialResponseDecisionContext(); got == nil ||
		got.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_FORCE_SPEAK ||
		got.GetForceSpeakReason() != "first_wake_turn_force_speak" {
		t.Fatalf("first-turn force-speak context = %+v", got)
	}
}

func TestFreshWakeExemptsExactlyOneSubmittedSemanticTurn(t *testing.T) {
	session := followupTestSession()
	session.ID = "fresh-wake-turn-count"
	session.voiceConversationContextID = "voice:fresh-wake-turn-count:1"
	session.applyLatestFollowupRuntimeConfig(31, normalizedConsumerInteractionConfig{
		Mode: "full_duplex", FollowupIdleSeconds: 60,
		FollowupPolicyMode: followupPolicyOff, FollowupOpenPercent: 75,
		ResponseDecisionMode: "ENFORCE", ResponseDecisionPolicy: "FAST_DECIDE_V1",
	}, consumerRuntimeResolvedWakeWord{
		Enabled: true, Primary: "悟空", Aliases: []string{"大圣"}, Source: "device_config", ConfigRevision: 31,
	})

	first := session.responseDecisionForCommittedTurn()
	if first == nil || first.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_FORCE_SPEAK {
		t.Fatalf("first turn = %+v", first)
	}
	session.noteResponseDecisionTurnSubmitted(first.GetConversationContextId())
	second := session.responseDecisionForCommittedTurn()
	if second == nil || second.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 {
		t.Fatalf("second turn = %+v", second)
	}
	// A failed submission must not consume another exemption or mutate scope.
	session.noteResponseDecisionTurnSubmitted("voice:some-other-context")
	session.agentStateMu.Lock()
	count := session.voiceConversationTurnCount
	session.agentStateMu.Unlock()
	if count != 1 {
		t.Fatalf("turn count = %d, want 1", count)
	}
}

func responseDecisionStartedSession(t *testing.T, followupPolicy string, openPercent int) (*Session, time.Time) {
	t.Helper()
	session := followupTestSession()
	session.ID = "device-session"
	session.voiceConversationContextID = "voice:device-session:response-decision"
	session.applyLatestFollowupRuntimeConfig(21, normalizedConsumerInteractionConfig{
		Mode: "full_duplex", FollowupIdleSeconds: 60,
		FollowupPolicyMode: followupPolicy, FollowupOpenPercent: openPercent,
		ResponseDecisionMode: "ENFORCE", ResponseDecisionPolicy: "FAST_DECIDE_V1",
	}, consumerRuntimeResolvedWakeWord{
		Enabled: true, Primary: "悟空", Aliases: []string{"大圣"}, Source: "device_config", ConfigRevision: 21,
	})
	startedAt := time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-response-decision"), startedAt)
	if !session.startFollowupWindowAfterRun("run-response-decision") {
		t.Fatal("follow-up window did not start")
	}
	return session, startedAt
}

func setCurrentAgentRunForTest(session *Session, runID string) {
	session.agentStateMu.Lock()
	session.agentRunID = runID
	session.agentStateMu.Unlock()
}
