package httpapi

import (
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"testing"
	"time"
)

func TestSilentSpeechNeverAdmitsUnnamedContinuation(t *testing.T) {
	for _, delay := range []time.Duration{0, 500 * time.Millisecond, 2 * time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
			s.phase6ClientTurnID = "silent"
			s.phase6Recall = &phase6SemanticRecall{clientTurnID: "silent", rootClientTurnID: "silent", audioEpoch: 7}
			s.phase6Quiet.active = true
			s.armPhase6SilentRecall("silent", time.Now().Add(-delay))
			s.audioVADWindowID = 9
			s.audioVADAudioEpoch = 7
			s.observeAudioVAD(audioVADObservation{WindowID: 9, Connection: 1, Sequence: 1, IsSpeech: true, ObservedAt: time.Now()})
			for _, event := range []string{"transcript_partial", "transcript_final", "utterance_committed", "utterance_correction"} {
				if s.admitQuietTranscript(event, "然后你每天干什么") {
					t.Fatalf("%s bypassed quiet", event)
				}
			}
			if s.recallPhase6SpeechFinal(&phase6SpeechIdentityStream{audioEpoch: 7}, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", Text: "继续刚才的话", UtteranceId: "2", Revision: 1}) {
				t.Fatal("silent turn recalled without wake")
			}
			if !s.quietKWSActive() || s.phase6TouchPending {
				t.Fatal("speech granted wake")
			}
		})
	}
}

func TestQuietGateRejectsSpeakUntilExplicitWake(t *testing.T) {
	for _, provider := range []string{"fastdecide", "jev", "kws"} {
		t.Run(provider, func(t *testing.T) {
			s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
			s.phase6Quiet.active = true
			verdict := phase6ResponseVerdict{Speak: true, Provider: provider, Reason: "SPEAK"}
			got := s.enforcePhase6QuietVerdict(verdict)
			if got.Speak || got.Reason != "QUIET_WAKE_REQUIRED" || !s.quietKWSActive() {
				t.Fatal("verdict released quiet without wake event")
			}
			if !s.wakePhase6QuietGate(0, "touch", false) {
				t.Fatal("touch failed to wake")
			}
			if !s.enforcePhase6QuietVerdict(verdict).Speak {
				t.Fatal("explicit wake remains blocked")
			}
		})
	}
}

func TestQuietSpeechRenewsWindowWithoutWaking(t *testing.T) {
	s := followupTestSession()
	applyFollowupTestConfig(s, 18, 60, 20, "小蓝")
	start := time.Now().Add(-10 * time.Second)
	s.noteFollowupPlaybackCompleted(followupTestTTS("quiet-run"), start)
	if !s.startFollowupWindowAfterRun("quiet-run") {
		t.Fatal("window not started")
	}
	s.phase6Quiet.active = true
	s.audioVADWindowID = 9
	s.audioVADAudioEpoch = 2
	s.observeAudioVAD(audioVADObservation{WindowID: 9, Connection: 1, Sequence: 1, ObservedAt: time.Now()})
	if !s.followupWindow.ExpiresAt.Equal(start.Add(60 * time.Second)) {
		t.Fatal("silence renewed window")
	}
	s.observeAudioVAD(audioVADObservation{WindowID: 9, Connection: 1, Sequence: 2, IsSpeech: true, RawIsSpeech: true, SpeechProbability: 0.78, SpeechRunMS: 96, ObservedAt: time.Now()})
	if !s.quietKWSActive() {
		t.Fatal("renewal released quiet")
	}
	if !s.followupWindow.ExpiresAt.After(start.Add(60 * time.Second)) {
		t.Fatal("deadline not extended")
	}
}
