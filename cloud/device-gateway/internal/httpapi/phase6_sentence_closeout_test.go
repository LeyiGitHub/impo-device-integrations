package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
)

type sentenceCloseoutTestStore struct {
	*sentenceEgressTestStore
	handoffMu  sync.Mutex
	handoffs   []phase6.SentenceHandoff
	handoffErr error
}

func TestMergedInterruptPathsCancelSentenceButPreserveNewGeneration(t *testing.T) {
	for _, path := range []string{"local", "easy_turn", "supersession"} {
		t.Run(path, func(t *testing.T) {
			s, _, w, frame, control, media := sentenceEgressFixture(t)
			if _, err := s.writeSentencePCMStart(w, frame); err != nil {
				t.Fatal(err)
			}
			control.readJSON(t)
			media.readJSON(t)
			old := w.pending.sentence
			future := *old
			future.binding.DevicePlaybackGeneration += 100
			future.binding.RunID = "replacement"
			s.agentStateMu.Lock()
			s.agentRunID = old.binding.RunID
			s.sentenceIssued["future-plan"] = &future
			s.agentStateMu.Unlock()
			s.markPlaybackAudioWindow(time.Minute, "正在播放")
			switch path {
			case "local":
				s.advanceLocalPlaybackGeneration("USER_BARGE_IN")
			case "easy_turn":
				s.agentStateMu.Lock()
				window := s.easyTurnV2WindowID
				s.agentStateMu.Unlock()
				s.handleEasyTurnV2Decision(window, easyTurnV2WireEvent{Type: "interrupt", ShouldInterrupt: true})
			case "supersession":
				s.detachPhase6Execution("NEW_SPEECH_SUPERSEDES_TURN", false)
			}
			if got := control.readJSON(t); got["event"] != "cancel" {
				t.Fatalf("old sentence not cancelled: %v", got)
			}
			s.agentStateMu.Lock()
			defer s.agentStateMu.Unlock()
			if len(s.sentenceIssued) != 1 || s.sentenceIssued["future-plan"] != &future {
				t.Fatal("interruption lost the new generation or retained the old plan")
			}
		})
	}
}

func TestSentenceSameConnectionBargeStandbyWakeKeepsOldFence(t *testing.T) {
	s, store, w, frame, control, media := sentenceEgressFixture(t)
	if !s.ensureLogicalVoiceSessionActive("test_wake") {
		t.Fatal("activate")
	}
	originalControl, originalMedia := s.conn, s.mediaConn
	if _, err := s.writeSentencePCMStart(w, frame); err != nil {
		t.Fatal(err)
	}
	control.readJSON(t)
	media.readJSON(t)
	old := w.pending.sentence
	s.advanceLocalPlaybackGeneration("USER_BARGE_IN")
	if got := control.readJSON(t); got["event"] != "cancel" {
		t.Fatal(got)
	}
	newOutput := func(run string) *sentencePlaybackDeclaration {
		scope := *old.handoff.Terminal.OriginalScope
		scope.RunID = run
		scope.TurnID = run + "-turn"
		e := old.binding.Expression
		r := phase6.PlaybackRequest{Scope: scope, OutputID: "main", OutputSegmentID: "main:first", DeliveryID: run + "-tts", Text: "新的回答。", Generation: 1, AudioEpoch: 3, StartedUnixMS: time.Now().UnixMilli(), SentenceExpression: &e,
			SentenceCapability: phase6.CapabilitySnapshot{SnapshotID: "snap", ContentSHA256: "hash", TenantID: s.TenantID, DeviceID: s.DeviceID, SessionID: s.ID, ConnectionEpoch: 7}}
		r.SentenceCapability.CapabilityCards = []phase6.DeviceCapabilityCard{phase6.SentenceExpressionCapabilityCard()}
		tts, err := s.phase6PhysicalPlaybackTTS(r)
		if err != nil {
			t.Fatal(err)
		}
		p := &pendingTTSAudio{plan: tts}
		s.agentStateMu.Lock()
		s.pendingTTS[tts.DeliveryId] = p
		s.activePCMStream = &activePCMStream{tts: tts, pending: p, done: make(chan struct{}), cancellationStarted: make(chan struct{}), inputEnded: make(chan struct{}), pendingPCMStreamCancel: pendingPCMStreamCancel{streamID: run, deliveryID: tts.DeliveryId, playbackGeneration: tts.PlaybackGeneration}}
		s.agentStateMu.Unlock()
		if err = s.declareSentencePlayback(r, tts); err != nil {
			t.Fatal(err)
		}
		write := &pendingPCMStreamWrite{tts: tts, streamID: run, pending: p, ownerRunID: run, ownerAudioEpoch: 3, ownerPlaybackGeneration: tts.PlaybackGeneration, start: true, pcm: []byte{1, 2}}
		store.mu.Lock()
		store.command = nil
		store.mu.Unlock() // fixture accepts the next distinct command
		f := robot.PCMStreamStartFrame("", "", run, tts.DeliveryId, 16000, 1, tts.PlaybackGeneration, true, false, 0)
		if _, err = s.writeSentencePCMStart(write, f); err != nil {
			t.Fatal(err)
		}
		if got := control.readJSON(t); got["event"] != "schedule" {
			t.Fatal(got)
		}
		if got := media.readJSON(t); got["presentation_segment"] == nil {
			t.Fatal(got)
		}
		return p.sentence
	}
	next := newOutput("after-barge")
	if next.binding.RuntimeGeneration != 1 || next.binding.DevicePlaybackGeneration <= old.binding.DevicePlaybackGeneration {
		t.Fatal("generation namespaces merged")
	}
	s.advanceLocalPlaybackGeneration("CONVERSATION_ENDED")
	control.readJSON(t)
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventBeginSessionEnd, Reason: "test_standby"})
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventFinishSessionEnd, Reason: "test_standby"})
	if !s.ensureLogicalVoiceSessionActive("test_rewake") {
		t.Fatal("rewake")
	}
	woke := newOutput("after-wake")
	if woke.device.SessionGeneration == next.device.SessionGeneration || s.conn != originalControl || s.mediaConn != originalMedia {
		t.Fatal("not same-connection new logical session")
	}
	for _, stale := range []*sentencePlaybackDeclaration{old, next} {
		if err := s.writeSentenceMedia(stale, []byte{1, 2}, true); !errors.Is(err, phase6.ErrSentenceDeviceContext) {
			t.Fatal("old audio escaped", err)
		}
	}
	if err := s.writeSentenceMedia(woke, []byte{3, 4}, true); err != nil {
		t.Fatal("new answer rejected", err)
	}
	if op, _ := media.readFrame(t); op != 2 {
		t.Fatal("new audio not sent")
	}
}

func (s *sentenceCloseoutTestStore) RegisterSentenceHandoff(_ context.Context, h phase6.SentenceHandoff) error {
	s.handoffMu.Lock()
	defer s.handoffMu.Unlock()
	s.handoffs = append(s.handoffs, h)
	return s.handoffErr
}
func (s *sentenceCloseoutTestStore) ReconcileSentenceHandoffs(context.Context, int) (int, error) {
	return 0, nil
}

func fullSentenceAdvertisement(t *testing.T) robot.PresentationAdvertisement {
	t.Helper()
	caps, _ := expressiveAdvertisement(t).Snapshot()
	caps.SemanticTokens["EXPRESSION"] = []string{"NEUTRAL", "HAPPY", "SAD", "STRESS", "ANGRY", "CONFUSED", "CURIOUS", "SURPRISED"}
	raw, _ := json.Marshal(caps)
	var ad robot.PresentationAdvertisement
	if err := json.Unmarshal(raw, &ad); err != nil {
		t.Fatal(err)
	}
	return ad
}

func TestSentenceCapabilityRequiresRolloutFullCatalogAndOriginalLiveLinks(t *testing.T) {
	s, store, _, _, _, _ := sentenceEgressFixture(t)
	s.server.phase6Store = &sentenceCloseoutTestStore{sentenceEgressTestStore: store}
	s.param.Presentation = fullSentenceAdvertisement(t)
	motion := cadenceMotionTool(0)
	business := MCPTool{Name: "device.volume", InputSchema: map[string]any{"type": "object"}}
	s.setMCPCatalog(map[string]MCPTool{motion.Name: motion, business.Name: business}, time.Now())
	catalog, _ := s.server.deviceMCPCapabilitySnapshot(s)
	card, screens := s.sentenceCapabilityCard(7)
	if card == nil || card.CapabilityKey != phase6.SentenceExpressionVersion || len(screens) != 8 {
		t.Fatal(card, screens)
	}
	scope := phase6.Scope{TenantID: s.TenantID, DeviceID: s.DeviceID, SessionID: s.ID, ConnectionEpoch: 7}
	snapshot, err := (phase6SessionCapabilities{s}).Resolve(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.CapabilityCards) < 2 {
		t.Fatal("lost preexisting voice/screen capability cards")
	}
	if snapshot.DeviceCatalogVersion != catalog.CatalogVersion || len(snapshot.DeviceTools) != 1 || snapshot.DeviceTools[0].Name != business.Name || snapshot.DeviceTools[0].Version != catalog.CatalogVersion {
		t.Fatalf("presentation double-owned or business tools broken: %+v", snapshot.DeviceTools)
	}
	for _, change := range []func(){func() { s.server.sentenceEgressEnabled = false }, func() { s.param.MediaWebSocket = false }, func() { s.param.VoiceStateSnapshot = false }, func() { s.param.Presentation = expressiveAdvertisement(t) }} {
		s.server.sentenceEgressEnabled = true
		s.param.MediaWebSocket = true
		s.param.VoiceStateSnapshot = true
		s.param.Presentation = fullSentenceAdvertisement(t)
		change()
		if card, _ := s.sentenceCapabilityCard(7); card != nil {
			t.Fatal("unsafe capability advertisement")
		}
	}
	s.param.Presentation = fullSentenceAdvertisement(t)
	if card, _ := s.sentenceCapabilityCard(8); card != nil {
		t.Fatal("stale control snapshot")
	}
}

func TestSentenceNoDispatchBeforeDurableHandoff(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			s, store, w, frame, _, media := sentenceEgressFixture(t)
			if missing {
				w.pending.sentence.handoff = nil
			} else {
				s.server.phase6Store.(*sentenceCloseoutTestStore).handoffErr = errors.New("storage unavailable")
			}
			if _, err := s.writeSentencePCMStart(w, frame); err != nil {
				t.Fatal(err)
			}
			if store.command != nil {
				t.Fatal("dispatched without recoverable owner")
			}
			if start := media.readJSON(t); start["presentation_segment"] == nil {
				t.Fatal("companion failure blocked speech")
			}
		})
	}
}

func TestSentenceHandoffStoresOwnershipWithoutImmediateDeviceTerminal(t *testing.T) {
	s, store, w, _, _, _ := sentenceEgressFixture(t)
	durable := &sentenceCloseoutTestStore{sentenceEgressTestStore: store}
	s.server.phase6Store = durable
	b := w.pending.sentence.binding
	scope := phase6.Scope{RequestID: "request", TraceID: "trace", IdempotencyKey: "idem", TenantID: b.TenantID, DeviceID: b.DeviceID, SessionID: b.SessionID, RunID: b.RunID, TurnID: b.TurnID, ConnectionEpoch: b.ConnectionEpoch}
	exec := phase6.ExecutionRef{Scope: scope, SentenceBinding: &b, OutputID: b.OutputID, OutputSegmentID: b.OutputSegmentID, Generation: b.RuntimeGeneration, AudioEpoch: b.AudioEpoch, StartedUnixMS: time.Now().UnixMilli()}
	cap := phase6.CapabilitySnapshot{SnapshotID: "snap", ContentSHA256: "hash", TenantID: b.TenantID, DeviceID: b.DeviceID, SessionID: b.SessionID, ConnectionEpoch: b.ConnectionEpoch, ConnectionEpochToken: "original-epoch-token"}
	adapter := phase6SessionProductAdapter{session: s}
	cap.CapabilityCards = []phase6.DeviceCapabilityCard{phase6.SentenceExpressionCapabilityCard()}
	intent := phase6.PresentationIntent{SentenceExpression: &b.Expression}
	handled, err := adapter.HandoffSentencePresentation(context.Background(), cap, intent, exec)
	if !handled || err != nil || len(durable.handoffs) != 1 {
		t.Fatal(handled, err)
	}
	h := durable.handoffs[0]
	if h.Terminal.Status != "" || h.Terminal.ConnectionEpochToken != "original-epoch-token" || phase6TerminalScope(h.Terminal) != scope {
		t.Fatal(h)
	}
	durable.handoffErr = errors.New("db unavailable")
	if _, err := adapter.HandoffSentencePresentation(context.Background(), cap, intent, exec); err == nil {
		t.Fatal("failed persistence acknowledged")
	}
}

func TestSentenceCancelRunLeavesNewRunAndMediaReplacementCancelsOldPlan(t *testing.T) {
	s, _, w, frame, control, media := sentenceEgressFixture(t)
	if _, err := s.writeSentencePCMStart(w, frame); err != nil {
		t.Fatal(err)
	}
	control.readJSON(t)
	media.readJSON(t)
	s.cancelSentenceRun("another-run")
	s.agentStateMu.Lock()
	n := len(s.sentenceIssued)
	s.agentStateMu.Unlock()
	if n != 1 {
		t.Fatal("new run cancelled old unrelated plan")
	}
	s.detachMedia(w.pending.sentence.media, "test_disconnect")
	if got := control.readJSON(t); got["event"] != "cancel" {
		t.Fatal(got)
	}
	s.agentStateMu.Lock()
	n = len(s.sentenceIssued)
	s.agentStateMu.Unlock()
	if n != 0 {
		t.Fatal("plan retained after cancellation")
	}
}
