package httpapi

import (
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/phase6"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func wakeQuestionSession(t *testing.T) (*Session, *phase6SpeechIdentityStream) {
	t.Helper()
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.server.config.Phase6Gateway.Mode = "cutover"
	s.server.config.Phase6Gateway.ResponseProvider = "disabled"
	s.DeviceID = "f17c0a1a033ed4ad"
	s.server.config.Phase6Gateway.WakeRequiredDeviceIDs = []string{s.DeviceID}
	s.controlEpoch = 2
	s.controlChanged = nil
	s.followupLatest.WakeWords = []string{"王道长"}
	stream := &phase6SpeechIdentityStream{audioEpoch: 7, streamID: "stream"}
	s.phase6Speech = stream
	return s, stream
}

func wakeQuestionHardware(t *testing.T, s *Session, seq uint64, source string) {
	t.Helper()
	now := time.Now()
	frame := map[string]any{"action": "wake_attention", "id": fmt.Sprintf("wake-%d-%d", seq, now.UnixMilli()), "control_session_id": s.ID,
		"connection_epoch": s.currentControlEpoch(), "sequence": seq, "source": source, "wake_word": "王道长", "occurred_unix_ms": now.UnixMilli()}
	data, _ := json.Marshal(frame)
	if !s.handlePhase6WakeAttention(data) {
		t.Fatal("wake frame not handled")
	}
}

func questionEvent(id, text string) *speechidentityv1.RecognizeEvent {
	return &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: id, Text: text, Revision: 1, ShouldSubmit: true}
}

func TestPhase6WakeQuestionBackgroundCannotStopOrCreateTurn(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	c := &controlCoordinator{calls: make(chan phase6FinalASRInput, 2)}
	s.phase6 = c
	s.phase6TurnInFlight = true
	s.agentRunID, s.phase6ClientTurnID = "playing", "old"
	for _, event := range []*speechidentityv1.RecognizeEvent{questionEvent("1", "但我感觉"), questionEvent("2", "我们先点开这个页面")} {
		s.updatePhase6SpeechPartial(stream, event)
		s.submitPhase6SpeechIdentityFinal(stream, event)
		event.Type = "utterance_correction"
		s.correctPhase6SpeechIdentityFinal(stream, event)
	}
	if len(c.calls) != 0 || len(c.cancels) != 0 || s.agentRunID != "playing" || !s.phase6TurnInFlight || s.playbackGeneration != 0 {
		t.Fatalf("background altered output: calls=%d cancel=%v run=%s generation=%d", len(c.calls), c.cancels, s.agentRunID, s.playbackGeneration)
	}
}

func TestPhase6WakeQuestionGrantAndPreOutputRevisions(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("ambient", "现在怎么办")) {
		t.Fatal("missing wake allowed")
	}
	wakeQuestionHardware(t, s, 1, "keyword")
	first := questionEvent("1", "你们提供什么产品")
	first.Type = "transcript_partial"
	if !s.admitPhase6WakeQuestionLocked(stream, first) {
		t.Fatal("hardware wake did not allow first partial")
	}
	s.phase6WakeQuestion.claimedAt = time.Now().Add(-time.Minute)
	first.Type, first.Text = "utterance_correction", "你们主要提供哪些产品"
	if !s.admitPhase6WakeQuestionLocked(stream, first) {
		t.Fatal("same question correction required new wake")
	}
	s.phase6SemanticEOU.clientTurnID = "held"
	s.phase6SemanticEOU.latest.AudioEpoch = 7
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("2", "以及有什么用途")) {
		t.Fatal("split sentence lost same grant")
	}
	s.phase6WakeQuestion.pendingStart = false
	s.phase6Recall = &phase6SemanticRecall{audioEpoch: 7, outputCommitted: true}
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("3", "或者说")) || s.admitPhase6WakeQuestionLocked(stream, first) {
		t.Fatal("audible reply allowed ambient/correction")
	}
	wakeQuestionHardware(t, s, 2, "button")
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("4", "请介绍售后服务")) {
		t.Fatal("fresh button wake did not admit replacement")
	}
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("4", "请介绍售后服务详情")) {
		t.Fatal("old playback blocked freshly woken question final")
	}
}

func TestPhase6WakeQuestionExpiryReplayReconnectAndScope(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	wakeQuestionHardware(t, s, 1, "keyword")
	s.phase6Response.wake.expiresAt = time.Now().Add(-time.Second)
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("1", "问题")) {
		t.Fatal("expired wake accepted")
	}
	wakeQuestionHardware(t, s, 1, "keyword")
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("1", "问题")) {
		t.Fatal("sequence replay rearmed grant")
	}
	wakeQuestionHardware(t, s, 2, "keyword")
	s.controlEpoch++
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("1", "问题")) {
		t.Fatal("reconnect inherited grant")
	}
	wakeQuestionHardware(t, s, 3, "vad")
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("1", "问题")) {
		t.Fatal("ordinary VAD synthesized wake")
	}
	s.DeviceID = "another-device"
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("1", "问题")) {
		t.Fatal("gate leaked to other device")
	}
}

func TestPhase6WakeQuestionStandaloneVocativeAndStop(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("1", "王道长")) {
		t.Fatal("standalone wake became Runtime question")
	}
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("2", "你们主要提供什么产品")) {
		t.Fatal("wake-only consumed grant")
	}
	s.phase6 = &controlCoordinator{calls: make(chan phase6FinalASRInput, 1)}
	s.interactionKnown, s.interactionContinuous = true, true
	s.interactionMode = "full_duplex"
	s.param.DeviceIdleWindow, s.param.VoiceStateSnapshot = true, true
	s.agentRunID = "playing"
	s.playbackSuppressUntil = time.Now().Add(time.Second)
	s.phase6TurnInFlight = true
	if !s.consumePhase6VoiceControl(questionEvent("3", "停一下")) {
		t.Fatal("stop required wake")
	}
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("4", "继续说")) {
		t.Fatal("stop retained attention")
	}
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("1", "王道长")) {
		t.Fatal("duplicate wake became question")
	}
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("5", "或者说")) {
		t.Fatal("duplicate ASR wake rearmed grant")
	}
}

func TestPhase6WakeQuestionStopAfterCloudCompletionStillFencesDeviceAudio(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	c := &controlCoordinator{calls: make(chan phase6FinalASRInput, 1)}
	s.phase6 = c
	s.interactionKnown, s.interactionContinuous = true, true
	s.interactionMode = "full_duplex"
	s.param.DeviceIdleWindow, s.param.VoiceStateSnapshot = true, true
	s.phase6TurnCompleted = true
	s.phase6ClientTurnID = "completed-cloud-turn"
	wakeQuestionHardware(t, s, 1, "keyword")
	// No active PCM slot or suppression deadline: a finished cloud Run may
	// still be playing a queued sentence on the physical device.
	s.submitPhase6SpeechIdentityFinal(stream, questionEvent("stop", "停一下。"))
	if len(c.calls) != 0 || len(c.cancels) != 1 || s.playbackGeneration == 0 {
		t.Fatalf("stop did not fence device audio: runtime=%d cancels=%v generation=%d", len(c.calls), c.cancels, s.playbackGeneration)
	}
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("ambient", "继续说")) {
		t.Fatal("stop retained unused wake grant")
	}
	s.DeviceID = "another-device"
	s.playbackSuppressUntil = time.Time{}
	if s.consumePhase6VoiceControl(questionEvent("idle-stop", "停一下")) {
		t.Fatal("idle temporary-stop behavior changed for another device")
	}
}

func TestPhase6WakeQuestionNewCaptureDoesNotInheritOldOutputDuplicate(t *testing.T) {
	for _, completed := range []bool{false, true} {
		t.Run(fmt.Sprintf("completed_%v", completed), func(t *testing.T) {
			classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}}}
			s, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
			s.server.config.Phase6Gateway.Mode = "cutover"
			s.server.config.Phase6Gateway.ResponseProvider = "disabled"
			s.DeviceID = "f17c0a1a033ed4ad"
			s.server.config.Phase6Gateway.WakeRequiredDeviceIDs = []string{s.DeviceID}
			s.controlEpoch = 2
			s.controlChanged = nil
			stream := &phase6SpeechIdentityStream{audioEpoch: 7, streamID: "new-capture"}
			s.phase6Speech = stream
			setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
			// Idle closeout releases the legacy Turn, but the old recall retains
			// its audible output and stream-local utterance ID 1.
			s.clearSettledAgentTurnLocked()
			s.phase6TurnCompleted = completed
			s.phase6ClientTurnID = "old-client"
			transcript := phase6SemanticEOUTranscriptAccumulator{}
			transcript.Merge("1", "旧问题")
			s.phase6Recall = &phase6SemanticRecall{clientTurnID: "old-client", audioEpoch: 6, outputCommitted: true, transcript: transcript}
			c := &continuousTurnCoordinator{session: s, calls: make(chan phase6FinalASRInput, 2)}
			s.phase6 = c
			wakeQuestionHardware(t, s, 1, "keyword")
			s.submitPhase6SpeechIdentityFinal(stream, questionEvent("1", "你在干什么呢？"))
			got := receivePhase6SemanticEOUCall(t, c.calls)
			if got.AudioEpoch != 7 || got.ClientTurnID == "old-client" || got.Text != "你在干什么呢？" {
				t.Fatalf("new capture reused old question: %+v", got)
			}
		})
	}
}

func TestPhase6WakeQuestionRejectsMentionAndStaleAudio(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("1", "我们说的王道长那个页面")) {
		t.Fatal("mention authorized question")
	}
	wakeQuestionHardware(t, s, 1, "keyword")
	e := questionEvent("2", "新问题")
	e.ObservedUnixMs = time.Now().Add(-time.Minute).UnixMilli()
	if s.admitPhase6WakeQuestionLocked(stream, e) {
		t.Fatal("queued pre-wake audio accepted")
	}
	old := phase6SpeechIdentityStream{audioEpoch: stream.audioEpoch - 1, streamID: stream.streamID}
	if s.admitPhase6WakeQuestionLocked(&old, questionEvent("3", "新问题")) {
		t.Fatal("old audio grant accepted")
	}
}

func TestPhase6WakeQuestionRetainsSpeakWhenFastDecideRestored(t *testing.T) {
	var calls atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); fmt.Fprint(w, `{"decision":"SILENT"}`) }))
	defer h.Close()
	s, _ := wakeQuestionSession(t)
	s.server.config.Phase6Gateway.ResponseProvider = "fastdecide"
	s.server.config.Phase6Gateway.FastDecideEndpoint = h.URL
	s.beginPhase6ResponseDecision(t.Context(), phase6.RuntimeTurn{ClientTurnID: "warm", Text: "你好", ConnectionEpoch: 2}, nil).await(t.Context())
	v, err := s.beginPhase6ResponseDecision(t.Context(), phase6.RuntimeTurn{ClientTurnID: "question", Text: "产品有哪些", ConnectionEpoch: 2}, &phase6FinalASRInput{ExplicitWakeAdmitted: true}).await(t.Context())
	if err != nil || !v.Speak || v.Reason != "DEVICE_WAKE_COMMAND" || calls.Load() != 0 {
		t.Fatalf("restored FastDecide lost admitted wake: %+v %v calls=%d", v, err, calls.Load())
	}
}

func TestPhase6WakeQuestionSubmittedBodyRejectsNewSentenceBeforeAudio(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	wakeQuestionHardware(t, s, 1, "keyword")
	first := questionEvent("question", "你们主要提供什么产品")
	if !s.admitPhase6WakeQuestionLocked(stream, first) {
		t.Fatal("wake did not admit question")
	}
	s.phase6WakeQuestion.pendingStart = false
	s.phase6SemanticEOU.clientTurnID = "submitted"
	s.phase6SemanticEOU.latest.AudioEpoch = stream.audioEpoch
	s.phase6SemanticEOU.admitted = true
	s.phase6TurnInFlight = true
	s.agentRunID = "answering"
	s.phase6Recall = &phase6SemanticRecall{audioEpoch: stream.audioEpoch, claimed: true}
	c := &controlCoordinator{calls: make(chan phase6FinalASRInput, 2)}
	s.phase6 = c
	ambient := questionEvent("nearby", "就是开始写")
	s.updatePhase6SpeechPartial(stream, ambient)
	s.submitPhase6SpeechIdentityFinal(stream, ambient)
	if len(c.calls) != 0 || len(c.cancels) != 0 || s.agentRunID != "answering" || !s.phase6TurnInFlight {
		t.Fatalf("nearby speech replaced submitted body: calls=%d cancel=%v run=%s", len(c.calls), c.cancels, s.agentRunID)
	}
	first.Type = "utterance_correction"
	first.Text = "你们主要提供哪些产品"
	if !s.admitPhase6WakeQuestionLocked(stream, first) {
		t.Fatal("same-utterance ASR correction lost grant before audio")
	}
}

func TestPhase6WakeQuestionFillerDoesNotConsumeAttention(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	wakeQuestionHardware(t, s, 1, "keyword")
	for _, text := range []string{"嗯。", "啊", "呃，", "额", "嗯嗯"} {
		e := questionEvent("filler", text)
		e.Type = "transcript_partial"
		if s.admitPhase6WakeQuestionLocked(stream, e) {
			t.Fatalf("partial filler consumed wake: %q", text)
		}
		e.Type = "utterance_committed"
		if s.admitPhase6WakeQuestionLocked(stream, e) {
			t.Fatalf("final filler consumed wake: %q", text)
		}
	}
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("question", "嗯，介绍一下公司")) {
		t.Fatal("actual question lost pending wake")
	}
}

// Reproduce the real LS26 failure: wake arrived with a clock 5839ms ahead,
// then a correctly recognized question was fenced as explicit_wake_required.
func TestPhase6WakeQuestionClockDriftIncident(t *testing.T) {
	s, stream := wakeQuestionSession(t)
	now := time.Now()
	frame := map[string]any{"action": "wake_attention", "id": "wake-clock-drift-incident", "control_session_id": s.ID,
		"connection_epoch": s.currentControlEpoch(), "sequence": 1, "source": "keyword", "wake_word": "王道长", "occurred_unix_ms": now.Add(5839 * time.Millisecond).UnixMilli()}
	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	if !s.handlePhase6WakeAttention(data) {
		t.Fatal("wake not handled")
	}
	if s.phase6Response.wake.expiresAt.After(time.Now().Add(30 * time.Second)) {
		t.Fatal("clock drift extended server lease")
	}
	if !s.admitPhase6WakeQuestionLocked(stream, questionEvent("1", "你在睡觉吗？")) {
		t.Fatal("recognized question was fenced after hardware wake")
	}
	if !s.phase6Response.wake.expiresAt.IsZero() {
		t.Fatal("question did not consume wake")
	}
	if !s.handlePhase6WakeAttention(data) {
		t.Fatal("replay not handled")
	}
	if !s.phase6Response.wake.expiresAt.IsZero() {
		t.Fatal("replayed wake rearmed grant")
	}
	if s.admitPhase6WakeQuestionLocked(stream, questionEvent("2", "旁边的人在讲话")) {
		t.Fatal("replayed wake authorized a second question")
	}
}
