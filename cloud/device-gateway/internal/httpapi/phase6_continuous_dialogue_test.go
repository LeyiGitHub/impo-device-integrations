package httpapi

import (
	"testing"
	"time"
)

func TestPhase6ContinuousDialogueRequiresWakeAndLiveSession(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	s.server.config.Phase6Gateway.ContinuousDialogueDeviceIDs = []string{s.DeviceID}
	s.interactionKnown, s.interactionContinuous = true, true
	s.captureActive = true
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("ambient", "请介绍产品")) {
		t.Fatal("background opened conversation")
	}
	wakeQuestionHardware(t, s, 1, "button")
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("first", "请介绍公司")) {
		t.Fatal("wake rejected")
	}
	s.phase6WakeQuestion.pendingStart = false
	s.phase6TurnCompleted = true
	s.phase6Recall = &phase6SemanticRecall{audioEpoch: stream.audioEpoch, outputCommitted: true}
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("followup", "那产品呢")) {
		t.Fatal("completed reply required another wake")
	}
	s.phase6WakeQuestion.pendingStart = false
	s.phase6WakeQuestion.utterances = nil
	for _, fence := range []string{"capture_closed", "ended", "connection", "logical_generation", "scope"} {
		t.Run(fence, func(t *testing.T) {
			oldEpoch, oldGeneration := s.phase6DialogueEpoch, s.phase6DialogueGeneration
			switch fence {
			case "capture_closed":
				s.captureActive = false
			case "ended":
				s.followupConversationEnded = true
			case "connection":
				s.phase6DialogueEpoch--
			case "logical_generation":
				s.phase6DialogueGeneration++
			case "scope":
				s.server.config.Phase6Gateway.ContinuousDialogueDeviceIDs = nil
			}
			if s.admitPhase6WakeQuestionLocked(stream, questionEvent("blocked-"+fence, "请继续")) {
				t.Fatal("expired attention admitted question")
			}
			s.captureActive = true
			s.followupConversationEnded = false
			s.phase6DialogueEpoch = oldEpoch
			s.phase6DialogueGeneration = oldGeneration
			s.server.config.Phase6Gateway.ContinuousDialogueDeviceIDs = []string{s.DeviceID}
		})
	}
}

func TestPhase6ContinuousDialogueOutputNeedsConfirmedBargeIn(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	s.server.config.Phase6Gateway.ContinuousDialogueDeviceIDs = []string{s.DeviceID}
	s.interactionKnown, s.interactionContinuous, s.captureActive = true, true, true
	wakeQuestionHardware(t, s, 1, "button")
	s.admitPhase6WakeQuestionLocked(stream, questionEvent("first", "请介绍公司"))
	s.phase6WakeQuestion.pendingStart = false
	s.phase6TurnInFlight = true
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("waiting-ambient", "旁边的人说话")) {
		t.Fatal("in-flight pre-output question admitted ambient speech")
	}
	s.playbackSuppressUntil = time.Now().Add(time.Minute)
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("echo", "这是一家公司")) {
		t.Fatal("unconfirmed speech interrupted output")
	}
	s.server.config.EasyTurnV2URL = "ws://easy-turn.test/v2/realtime"
	s.easyTurnV2BargeInUntil = time.Now().Add(time.Second)
	s.easyTurnV2BargeInAudioEpoch = stream.audioEpoch
	s.easyTurnV2BargeInWindowID = 1
	partial := questionEvent("barge", "换个话题")
	partial.Type = "transcript_partial"
	if s.admitPhase6WakeQuestionLocked(stream, partial) {
		t.Fatal("partial claimed barge-in")
	}
	partial.Type = "utterance_committed"
	if !s.admitPhase6WakeQuestionLocked(stream, partial) {
		t.Fatal("confirmed final could not interrupt")
	}
}

func TestPhase6ContinuousDialogueStopCanResumeBeforeRuntimeCancellationReturns(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	s.server.config.Phase6Gateway.ContinuousDialogueDeviceIDs = []string{s.DeviceID}
	s.interactionKnown, s.interactionContinuous, s.captureActive = true, true, true
	wakeQuestionHardware(t, s, 1, "button")
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("first", "请介绍公司")) {
		t.Fatal("wake rejected")
	}
	s.phase6WakeQuestion.pendingStart = false
	s.phase6ClientTurnID = "old"
	s.phase6TurnInFlight = true
	s.phase6SuppressedClientTurnID = "old"
	s.phase6WakeQuestion = phase6WakeQuestion{connectionEpoch: s.currentControlEpoch()}
	// The physical fence has stopped output; remote cancellation may still be
	// blocked. A new question owns its own grant without awaiting that RPC.
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("next", "继续刚才的介绍")) {
		t.Fatal("cancel RPC blocked resumed question")
	}
}

func TestPhase6ContinuousDialogueLegacyVADInterruption(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		endpoint, echo, stale, other bool
		want                         bool
	}{
		{name: "stable VAD", want: true}, {name: "EasyTurn remains authoritative", endpoint: true},
		{name: "playback echo", echo: true}, {name: "stale epoch", stale: true}, {name: "other utterance", other: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, stream := wakeQuestionSession(t)
			s.server.config.Phase6Gateway.ContinuousDialogueDeviceIDs = []string{s.DeviceID}
			s.interactionKnown, s.interactionContinuous, s.captureActive = true, true, true
			s.playbackBargeInEnabled = true
			wakeQuestionHardware(t, s, 1, "button")
			if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("first", "请介绍公司")) {
				t.Fatal("initial admission")
			}
			s.phase6WakeQuestion.pendingStart = false
			s.phase6TurnInFlight = true
			s.playbackSuppressUntil = time.Now().Add(time.Minute)
			s.playbackVADBargeInUntil = time.Now().Add(time.Second)
			s.playbackVADBargeInAudioEpoch = stream.audioEpoch
			s.playbackVADBargeInUtteranceID = "next"
			if tc.endpoint {
				s.server.config.EasyTurnV2URL = "ws://easy-turn.test/v2/realtime"
			}
			if tc.stale {
				s.playbackVADBargeInAudioEpoch--
			}
			if tc.other {
				s.playbackVADBargeInUtteranceID = "different"
			}
			if tc.echo {
				s.playbackGuardText = "请只说公司所在城市"
			}
			if got := s.admitPhase6WakeQuestionLocked(stream, questionEvent("next", "请只说公司所在城市")); got != tc.want {
				t.Fatalf("admitted=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestPhase6ContinuousDialogueEndWithoutLegacyFollowup(t *testing.T) {
	for _, command := range []string{"结束对话吧。", "云宝，休息吧。", "休息吧"} {
		t.Run(command, func(t *testing.T) {
			testPhase6ContinuousDialogueEnd(t, command)
		})
	}
}

func testPhase6ContinuousDialogueEnd(t *testing.T, command string) {
	s, stream := wakeQuestionSession(t)
	s.server.config.Phase6Gateway.ContinuousDialogueDeviceIDs = []string{s.DeviceID}
	s.interactionKnown, s.interactionContinuous, s.captureActive = true, true, true
	control := &controlCoordinator{calls: make(chan phase6FinalASRInput, 4)}
	s.phase6 = control
	wakeQuestionHardware(t, s, 1, "button")
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("first", "请介绍公司")) {
		t.Fatal("initial question")
	}
	for _, text := range []string{"不要结束对话", "怎么才能结束对话", "他说要结束对话", "云宝，不要休息吧", "云宝休息吧是什么意思"} {
		if s.consumePhase6VoiceControl(questionEvent("ordinary", text)) {
			t.Fatalf("ordinary request consumed: %s", text)
		}
	}
	if !s.consumePhase6VoiceControl(questionEvent("end", command)) {
		t.Fatal("end command fell through disabled legacy gate")
	}
	if !s.followupConversationEndFenced() || s.captureActive {
		t.Fatal("end did not fence conversation and capture")
	}
	if len(control.cancels) != 1 || control.cancels[0] != "CONVERSATION_ENDED" {
		t.Fatalf("end did not cancel current work: %v", control.cancels)
	}
	select {
	case in := <-control.calls:
		t.Fatalf("end command reached Runtime: %+v", in)
	default:
	}
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("after-end", "公司在哪里")) {
		t.Fatal("ended conversation inherited attention")
	}
	wakeQuestionHardware(t, s, 2, "keyword")
	s.captureActive = true
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("after-wake", "公司在哪里")) {
		t.Fatal("explicit wake could not start a new question after rest")
	}
}
