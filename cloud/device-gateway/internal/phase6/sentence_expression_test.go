package phase6

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestSentenceExpressionDTOAndPersistenceRetainIndependentExpiry(t *testing.T) {
	intent := PresentationIntent{VoiceStyle: "VOICE_STYLE_BRIGHT", ValidUntilUnixMS: 30000,
		SentenceExpression: &SentenceExpression{ContractVersion: SentenceExpressionVersion, Intent: "INTENT_AFFIRM", ActionConstraint: "ACTION_CONSTRAINT_NOD", ValidUntilUnixMS: 1234}}
	b, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	var restored PresentationIntent
	if err := json.Unmarshal(b, &restored); err != nil {
		t.Fatal(err)
	}
	dto := presentationDTO(restored)
	if dto.SentenceExpression == nil || dto.SentenceExpression.ValidUntilUnixMS != 1234 || dto.SentenceExpression.ActionConstraint != "ACTION_CONSTRAINT_NOD" || dto.ValidUntilUnixMS != 30000 {
		t.Fatalf("lost sentence/voice distinction: %+v", dto)
	}
	if presentationDTO(PresentationIntent{}).SentenceExpression != nil {
		t.Fatal("legacy absence became explicit NONE")
	}
}

type unavailableSentenceAdapter struct{}

func (unavailableSentenceAdapter) Name() string { return "unavailable-sentence-test" }
func (unavailableSentenceAdapter) ExecutePresentation(_ context.Context, _ CapabilitySnapshot, _ PresentationIntent, exec ExecutionRef) (DeviceEffectResult, error) {
	terminal := terminalFromExecution(TerminalKindDeviceEffect, TerminalStatusUnevaluable, "sentence_expression_scheduler_unavailable", exec, time.Now())
	terminal.Unevaluable = true
	return DeviceEffectResult{Terminal: terminal}, nil
}

func TestSentenceExpressionUnavailableDoesNotStopSpeech(t *testing.T) {
	scope := validScope()
	store := NewMemoryStore()
	synthesis := &fakeSynthesis{chunks: []PCMFrame{{Seq: 1, PCM: []byte{1, 0}, SampleRate: 24000, Channels: 1, Codec: "pcm_s16le"}}}
	playback := &fakePlayback{}
	coordinator := NewCoordinator(Coordinator{
		Speech: &fakeSpeechIdentity{},
		Runtime: &fakeRuntime{events: []RuntimeEvent{{Type: RuntimeEventOutput,
			Output: TextOutput{OutputID: "main", OutputSegmentID: "main:first", Text: "收到。", Final: true},
			Presentation: &PresentationIntent{IntentID: "intent", ValidUntilUnixMS: time.Now().Add(time.Minute).UnixMilli(),
				SentenceExpression: &SentenceExpression{ContractVersion: SentenceExpressionVersion, Intent: "INTENT_AFFIRM", ActionConstraint: "ACTION_CONSTRAINT_NOD", ValidUntilUnixMS: time.Now().Add(time.Second).UnixMilli()}},
		}}},
		Synthesis: synthesis, Playback: playback, Capabilities: staticCapabilities{snapshot: FixtureCapability(scope, DeviceClassSpeaker)},
		Adapter: unavailableSentenceAdapter{}, Terminals: store, Surfaces: store,
	})
	result, err := coordinator.ProcessPCM(context.Background(), ProcessPCMRequest{Scope: scope, AudioEpoch: 3, Frames: []PCMFrame{{Seq: 1, PCM: []byte{1, 0}}}})
	if err != nil {
		t.Fatal(err)
	}
	assertOneTerminal(t, result.TTSTerminals, TerminalKindTTS, TerminalStatusCompleted)
	assertOneTerminal(t, result.PlaybackTerminals, TerminalKindPlayback, TerminalStatusCompleted)
	assertOneTerminal(t, result.DeviceEffectTerminals, TerminalKindDeviceEffect, TerminalStatusUnevaluable)
	if synthesis.intent.Text != "收到。" || synthesis.intent.Presentation.SentenceExpression == nil || len(playback.request.Chunks) != 1 {
		t.Fatal("effect unavailability changed speech or lost metadata")
	}
}

func TestSpeechBoundarySurvivesCoordinator(t *testing.T) {
	for _, final := range []bool{false, true} {
		scope := validScope()
		store := NewMemoryStore()
		synthesis := &fakeSynthesis{chunks: []PCMFrame{{Seq: 1, PCM: []byte{1, 0}, SampleRate: 24000, Channels: 1, Codec: "pcm_s16le"}}}
		playback := &fakePlayback{}
		output := TextOutput{OutputLane: "SPEECH_OUTPUT_LANE_MAIN", OutputID: "main", OutputSegmentID: "segment", Text: "收到。", Final: final}
		c := NewCoordinator(Coordinator{Speech: &fakeSpeechIdentity{}, Runtime: &fakeRuntime{events: []RuntimeEvent{{Type: RuntimeEventOutput, Output: output}}}, Synthesis: synthesis, Playback: playback, Capabilities: staticCapabilities{snapshot: FixtureCapability(scope, DeviceClassSpeaker)}, Adapter: unavailableSentenceAdapter{}, Terminals: store, Surfaces: store})
		if _, err := c.ProcessPCM(context.Background(), ProcessPCMRequest{Scope: scope, AudioEpoch: 3, Frames: []PCMFrame{{Seq: 1, PCM: []byte{1, 0}}}}); err != nil {
			t.Fatal(err)
		}
		if synthesis.intent.OutputLane != output.OutputLane || synthesis.intent.FinalSentence != final || playback.request.OutputLane != output.OutputLane || playback.request.ContinuePlayback == final {
			t.Fatal("coordinator erased speech boundary")
		}
	}
}
