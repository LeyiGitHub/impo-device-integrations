package httpapi

import (
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
)

func TestPlaybackBargeInEvidencePairsFreshTranscriptBeforeVADOnce(t *testing.T) {
	base := time.Unix(100, 0)
	scope := playbackBargeInEvidenceScope{
		WindowID: 7, PlaybackGeneration: 11, AgentGeneration: 3,
		RunID: "run-staggered",
	}
	coordinator := &playbackBargeInEvidenceCoordinator{}
	asr := &playbackBargeInASREvidence{
		UtteranceID: "utterance-staggered", Type: "transcript_partial",
		Text: "停一下", Reason: "near_field", ObservedAt: base,
	}

	if candidate := coordinator.observe(scope, base, playbackBargeInEvidenceUpdate{ASR: asr}); candidate != nil {
		t.Fatal("ASR alone triggered playback interruption")
	}
	if candidate := coordinator.observe(scope, base.Add(60*time.Millisecond), playbackBargeInEvidenceUpdate{}); candidate != nil {
		t.Fatal("ASR alone triggered before stable VAD")
	}
	candidate := coordinator.observe(scope, base.Add(120*time.Millisecond), playbackBargeInEvidenceUpdate{
		VADAt: base.Add(120 * time.Millisecond),
	})
	if candidate == nil || candidate.Text != "停一下" || candidate.Scope != scope {
		t.Fatalf("fresh pre-VAD transcript candidate = %+v", candidate)
	}
	if duplicate := coordinator.observe(scope, base.Add(140*time.Millisecond), playbackBargeInEvidenceUpdate{
		VADAt: base.Add(140 * time.Millisecond),
	}); duplicate != nil {
		t.Fatalf("consumed evidence triggered twice: %+v", duplicate)
	}
}

func TestPlaybackBargeInEvidenceExpiresPreVADTranscript(t *testing.T) {
	base := time.Unix(200, 0)
	scope := playbackBargeInEvidenceScope{WindowID: 8, PlaybackGeneration: 12}
	coordinator := &playbackBargeInEvidenceCoordinator{}
	coordinator.observe(scope, base, playbackBargeInEvidenceUpdate{
		ASR: &playbackBargeInASREvidence{
			UtteranceID: "utterance-old", Type: "transcript_partial", Text: "停止", ObservedAt: base,
		},
	})
	now := base.Add(30 * time.Second)
	if candidate := coordinator.observe(scope, now, playbackBargeInEvidenceUpdate{
		VADAt: now,
	}); candidate != nil {
		t.Fatalf("expired same-window transcript was retained: %+v", candidate)
	}
}

func TestPlaybackBargeInEvidenceDoesNotCrossPlaybackWindow(t *testing.T) {
	base := time.Unix(300, 0)
	first := playbackBargeInEvidenceScope{WindowID: 9, PlaybackGeneration: 13}
	second := first
	second.WindowID++
	coordinator := &playbackBargeInEvidenceCoordinator{}
	coordinator.observe(first, base, playbackBargeInEvidenceUpdate{
		ASR: &playbackBargeInASREvidence{
			UtteranceID: "utterance-first", Type: "transcript_partial", Text: "停止", ObservedAt: base,
		},
	})
	if candidate := coordinator.observe(second, base.Add(20*time.Millisecond), playbackBargeInEvidenceUpdate{
		VADAt: base.Add(20 * time.Millisecond),
	}); candidate != nil {
		t.Fatalf("evidence leaked into a later playback window: %+v", candidate)
	}
}

func TestPlaybackBargeInWindowSurvivesSentenceGapButRotatesForNewRun(t *testing.T) {
	session := &Session{
		agentRunID: "run-one", agentGeneration: 3,
		playbackGeneration: 11, playbackGenerationSeen: 11,
	}
	session.markPlaybackAudioWindow(20*time.Millisecond, "第一句")
	session.agentStateMu.Lock()
	first := session.playbackBargeInWindowID
	session.playbackSuppressUntil = time.Now().Add(-time.Millisecond)
	session.agentStateMu.Unlock()

	// Starting the next sentence of the same Agent run must not discard ASR,
	// distance or VAD already observed for this response.
	session.markPlaybackAudioWindow(time.Second, "第二句")
	session.agentStateMu.Lock()
	second := session.playbackBargeInWindowID
	session.agentRunID = "run-two"
	session.agentGeneration = 4
	session.playbackGeneration = 12
	session.playbackGenerationSeen = 12
	session.agentStateMu.Unlock()
	session.markPlaybackAudioWindow(time.Second, "下一轮")
	session.agentStateMu.Lock()
	third := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()

	if first <= 0 || second != first {
		t.Fatalf("same-run sentence gap rotated evidence window: %d -> %d", first, second)
	}
	if third <= second {
		t.Fatalf("new Agent run reused stale evidence window: %d -> %d", second, third)
	}
}

func TestPlaybackBargeInEvidenceDoesNotPairOldASRWithLaterVAD(t *testing.T) {
	base := time.Unix(400, 0)
	scope := playbackBargeInEvidenceScope{WindowID: 10, PlaybackGeneration: 14}
	coordinator := &playbackBargeInEvidenceCoordinator{}
	coordinator.observe(scope, base, playbackBargeInEvidenceUpdate{
		ASR: &playbackBargeInASREvidence{
			UtteranceID: "utterance-old", Type: "transcript_final", Text: "等一下", ObservedAt: base,
		},
	})
	now := base.Add(30 * time.Second)
	if candidate := coordinator.observe(scope, now, playbackBargeInEvidenceUpdate{VADAt: now}); candidate != nil {
		t.Fatalf("same-window unaligned evidence triggered: %+v", candidate)
	}
}

func TestPlaybackBargeInEvidenceRetainsQualifiedAcousticsUntilASRArrives(t *testing.T) {
	base := time.Unix(450, 0)
	scope := playbackBargeInEvidenceScope{WindowID: 12, PlaybackGeneration: 16}
	coordinator := &playbackBargeInEvidenceCoordinator{}
	if candidate := coordinator.observe(scope, base.Add(80*time.Millisecond), playbackBargeInEvidenceUpdate{
		VADAt: base.Add(80 * time.Millisecond),
	}); candidate != nil {
		t.Fatalf("qualified acoustics interrupted without ASR: %+v", candidate)
	}

	// The independent observations belong to the same playback window, so
	// eligible ASR text must stop immediately without another acoustic callback.
	now := base.Add(2 * time.Second)
	candidate := coordinator.observe(scope, now, playbackBargeInEvidenceUpdate{
		ASR: &playbackBargeInASREvidence{Text: "我来说", ObservedAt: now},
	})
	if candidate == nil || candidate.Text != "我来说" {
		t.Fatalf("later ASR did not consume qualified playback acoustics: %+v", candidate)
	}
}

func TestPlaybackBargeInFinalUsesQualifiedWindowAcoustics(t *testing.T) {
	now := time.Now()
	session := &Session{disableVoiceprint: true}
	session.setAudioVAD(&streamingAudioVAD{})
	session.markPlaybackAudioWindow(30*time.Second, "正在播放")
	scope, active := session.currentPlaybackBargeInEvidenceScope(now)
	if !active {
		t.Fatal("expected an active playback evidence scope")
	}
	if candidate := session.playbackBargeInEvidence.observe(scope, now, playbackBargeInEvidenceUpdate{
		VADAt: now,
	}); candidate != nil {
		t.Fatalf("qualified acoustics interrupted without ASR: %+v", candidate)
	}
	session.audioVADMu.Lock()
	session.audioVADWindowID = scope.WindowID
	session.audioVADLatest = audioVADObservation{
		WindowID: scope.WindowID, Connection: 1, Sequence: 1, IsSpeech: true,
		RawIsSpeech: true, SpeechProbability: 0.9, SpeechRunMS: 120, ObservedAt: now,
	}
	session.audioVADMu.Unlock()

	// No current distance or VAD observation is installed on the session. A
	// committed transcript can only pass by reusing the qualification above.
	result := &agentv1.ASRResult{
		Type: "utterance_committed", Text: "我来补充", Revision: 1,
		ShouldSubmit: true, QualityStatus: "ACCEPTED", ObservedUnixMs: now.UnixMilli(),
	}
	if allowed, reason := session.playbackBargeInAllowed(result, result.GetText()); !allowed || reason != "accepted_vad_speech" {
		t.Fatalf("qualified final ASR = (%v, %q), want (true, accepted_vad_speech)", allowed, reason)
	}
}

func TestPlaybackBargeInFinalAfterTerminalIsNormalDialogue(t *testing.T) {
	session := &Session{disableVoiceprint: true}
	session.markPlaybackAudioWindow(30*time.Second, "已经播放完成")
	observedAt := time.Now()
	result := &agentv1.ASRResult{
		Type: "utterance_committed", Text: "继续聊天", Revision: 1,
		ShouldSubmit: true, QualityStatus: "ACCEPTED", ObservedUnixMs: observedAt.UnixMilli(),
	}
	// Preserve the historical observation inside the old guard while making
	// the current playback state terminal, matching delayed final-ASR delivery.
	session.agentStateMu.Lock()
	session.playbackSuppressUntil = time.Now()
	session.advancePlaybackBargeInWindowLocked()
	session.agentStateMu.Unlock()

	if allowed, reason := session.playbackBargeInAllowed(result, result.GetText()); !allowed || reason != "not_in_playback_window" {
		t.Fatalf("post-terminal final ASR = (%v, %q), want normal dialogue", allowed, reason)
	}
}

func TestPlaybackBargeInEvidenceRequiresStableVAD(t *testing.T) {
	base := time.Unix(500, 0)
	scope := playbackBargeInEvidenceScope{WindowID: 11, PlaybackGeneration: 15}
	coordinator := &playbackBargeInEvidenceCoordinator{}
	candidate := coordinator.observe(scope, base.Add(20*time.Millisecond), playbackBargeInEvidenceUpdate{
		ASR: &playbackBargeInASREvidence{
			UtteranceID: "utterance-vad", Type: "transcript_partial",
			Text: "停一下", ObservedAt: base.Add(20 * time.Millisecond),
		},
	})
	if candidate != nil {
		t.Fatal("ASR interrupted playback without stable VAD")
	}
}

func TestPlaybackBargeInEvidencePairsPreVADTranscriptWithoutUtteranceID(t *testing.T) {
	base := time.Unix(525, 0)
	scope := playbackBargeInEvidenceScope{WindowID: 12, PlaybackGeneration: 16}
	coordinator := &playbackBargeInEvidenceCoordinator{}
	coordinator.observe(scope, base, playbackBargeInEvidenceUpdate{ASR: &playbackBargeInASREvidence{
		Type: "transcript_partial", Text: "我想问", ObservedAt: base,
	}})
	if candidate := coordinator.observe(scope, base.Add(100*time.Millisecond), playbackBargeInEvidenceUpdate{
		VADAt: base.Add(100 * time.Millisecond),
	}); candidate == nil || candidate.Text != "我想问" {
		t.Fatalf("ASR-first partial without utterance ID was not paired: %+v", candidate)
	}
}

func TestPlaybackBargeInEvidenceDiscardASRPreservesQualifiedVAD(t *testing.T) {
	base := time.Unix(540, 0)
	scope := playbackBargeInEvidenceScope{WindowID: 13, PlaybackGeneration: 17}
	coordinator := &playbackBargeInEvidenceCoordinator{}
	coordinator.observe(scope, base, playbackBargeInEvidenceUpdate{ASR: &playbackBargeInASREvidence{
		UtteranceID: "utterance-old", Type: "transcript_partial", Text: "旧内容", ObservedAt: base,
	}})
	coordinator.discardASR(scope)
	if candidate := coordinator.observe(scope, base.Add(100*time.Millisecond), playbackBargeInEvidenceUpdate{
		VADAt: base.Add(100 * time.Millisecond),
	}); candidate != nil {
		t.Fatalf("discarded transcript paired with VAD: %+v", candidate)
	}
	now := base.Add(120 * time.Millisecond)
	candidate := coordinator.observe(scope, now, playbackBargeInEvidenceUpdate{ASR: &playbackBargeInASREvidence{
		Text: "新内容", ObservedAt: now,
	}})
	if candidate == nil || candidate.Text != "新内容" {
		t.Fatalf("discarding ASR also discarded qualified VAD: %+v", candidate)
	}
}

func TestPlaybackBargeInEvidenceDiscardDoesNotLeakFillerVAD(t *testing.T) {
	base := time.Unix(550, 0)
	scope := playbackBargeInEvidenceScope{WindowID: 13, PlaybackGeneration: 17}
	coordinator := &playbackBargeInEvidenceCoordinator{}
	if candidate := coordinator.observe(scope, base, playbackBargeInEvidenceUpdate{VADAt: base}); candidate != nil {
		t.Fatalf("VAD interrupted without transcript: %+v", candidate)
	}
	coordinator.discard(scope)
	if candidate := coordinator.observe(scope, base.Add(time.Second), playbackBargeInEvidenceUpdate{
		ASR: &playbackBargeInASREvidence{Text: "我想问一下", ObservedAt: base.Add(time.Second)},
	}); candidate != nil {
		t.Fatal("discarded filler-utterance VAD leaked into later ASR")
	}
}

func TestNormalDialogueNeverEntersPlaybackBargeInCoordinator(t *testing.T) {
	session := &Session{}
	pcm := constantPCM16(1600, 8192)
	session.recordAcceptedAudio("pcm16", len(pcm), pcm, false)
	if _, active := session.currentPlaybackBargeInEvidenceScope(time.Now()); active {
		t.Fatal("normal dialogue was classified as active playback")
	}
	session.playbackBargeInEvidence.mu.Lock()
	hasScope := session.playbackBargeInEvidence.hasScope
	session.playbackBargeInEvidence.mu.Unlock()
	if hasScope {
		t.Fatal("normal dialogue populated playback interruption evidence")
	}
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.playbackLocalInterruptPending || session.playbackGeneration != 0 {
		t.Fatal("normal dialogue changed playback generation")
	}
}
