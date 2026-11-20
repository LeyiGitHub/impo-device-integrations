package phase6

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCoordinatorProcessesPCMThroughFinalTypedTurnTTSPlaybackAndEffectTerminals(t *testing.T) {
	scope := validScope()
	capability := FixtureCapability(scope, DeviceClassReachy)
	logs := &bytes.Buffer{}
	speech := &fakeSpeechIdentity{}
	runtime := &fakeRuntime{
		events: []RuntimeEvent{
			{
				Type: RuntimeEventOutput,
				Output: TextOutput{
					OutputID:        "output-1",
					OutputSegmentID: "segment-1",
					Text:            "业务回复正文不应进入结构化日志",
					Final:           true,
				},
				Presentation: &PresentationIntent{
					IntentID:         "presentation-1",
					ScreenExpression: "smile",
					VoiceStyle:       "BRIGHT",
					MotionCue:        "wave",
					Confidence:       0.91,
					ValidUntilUnixMS: time.Now().Add(time.Minute).UnixMilli(),
				},
			},
			{
				Type: RuntimeEventAgentTerminal,
				AgentTerminal: &TerminalRecord{
					Kind:            TerminalKindAgent,
					Status:          TerminalStatusCompleted,
					ReasonCode:      "agent_completed",
					OutputID:        "output-1",
					OutputSegmentID: "segment-1",
					Generation:      1,
					ConnectionEpoch: scope.ConnectionEpoch,
				},
			},
		},
	}
	synthesis := &fakeSynthesis{chunks: []PCMFrame{{Seq: 1, PCM: []byte{1, 2, 3}, SampleRate: 24_000, Channels: 1, Codec: "pcm_s16le"}}}
	playback := &fakePlayback{}
	ledger := NewTerminalLedger()
	coordinator := NewCoordinator(Coordinator{
		Speech:       speech,
		Runtime:      runtime,
		Synthesis:    synthesis,
		Playback:     playback,
		Capabilities: staticCapabilities{snapshot: capability},
		Adapter:      NewReachyFixtureAdapter(ledger),
		Terminals:    ledger,
		Surfaces:     NewSurfaceStore(),
		Logger:       slog.New(slog.NewJSONHandler(logs, nil)),
	})

	result, err := coordinator.ProcessPCM(context.Background(), ProcessPCMRequest{
		Scope:      scope,
		AudioEpoch: 9,
		Frames: []PCMFrame{
			{Seq: 1, PCM: []byte{4, 5, 6}, Codec: "pcm_s16le", SampleRate: 16_000, Channels: 1},
		},
	})
	if err != nil {
		t.Fatalf("ProcessPCM returned error: %v", err)
	}
	if speech.requests == 0 {
		t.Fatal("Speech Identity was not called")
	}
	if runtime.turn.ContainsPCMBytes {
		t.Fatal("Runtime received a turn marked with PCM bytes")
	}
	if runtime.turn.Text != "用户 final typed turn 文本" || runtime.turn.AudioEpoch != 9 {
		t.Fatalf("runtime turn = %+v, want final text/audio epoch", runtime.turn)
	}
	if synthesis.intent.SemanticVoiceStyle != "BRIGHT" || synthesis.intent.Text != "业务回复正文不应进入结构化日志" {
		t.Fatalf("speech intent = %+v, want typed response text and semantic voice style", synthesis.intent)
	}
	if len(playback.request.Chunks) != 1 || string(playback.request.Chunks[0].PCM) != string([]byte{1, 2, 3}) {
		t.Fatalf("playback chunks = %+v, want synthesized PCM chunk", playback.request.Chunks)
	}
	assertOneTerminal(t, result.AgentTerminals, TerminalKindAgent, TerminalStatusCompleted)
	assertOneTerminal(t, result.TTSTerminals, TerminalKindTTS, TerminalStatusCompleted)
	assertOneTerminal(t, result.PlaybackTerminals, TerminalKindPlayback, TerminalStatusCompleted)
	assertOneTerminal(t, result.DeviceEffectTerminals, TerminalKindDeviceEffect, TerminalStatusCompleted)
	if !result.DeviceEffectTerminals[0].Unevaluable || !strings.Contains(result.RealDeviceEvidenceNote, "UNEVALUABLE") {
		t.Fatalf("real device evidence = terminal %+v note %q, want UNEVALUABLE fixture evidence", result.DeviceEffectTerminals[0], result.RealDeviceEvidenceNote)
	}
	if len(result.SurfaceEvents) < 4 || result.SurfaceRevision == 0 {
		t.Fatalf("surface events = %d revision = %d, want versioned events", len(result.SurfaceEvents), result.SurfaceRevision)
	}
	for _, event := range result.SurfaceEvents {
		if event.Version != SurfaceEventVersion {
			t.Fatalf("surface event version = %q, want %q", event.Version, SurfaceEventVersion)
		}
	}
	logOutput := logs.String()
	for _, field := range []string{"trace_id", "request_id", "run_id", "turn_id", "policy", "status", "duration_ms"} {
		if !strings.Contains(logOutput, field) {
			t.Fatalf("structured logs missing %q: %s", field, logOutput)
		}
	}
	for _, body := range []string{"用户 final typed turn 文本", "业务回复正文不应进入结构化日志"} {
		if strings.Contains(logOutput, body) {
			t.Fatalf("structured logs leaked body %q: %s", body, logOutput)
		}
	}
}

func TestCoordinatorDeliversPersistedSurfaceAndStreamsPCMWithoutBuffering(t *testing.T) {
	scope := validScope()
	store := NewMemoryStore()
	surfaceOutput := &fakeSurfaceOutput{}
	playback := &fakeStreamingPlayback{}
	coordinator := NewCoordinator(Coordinator{
		Speech: &fakeSpeechIdentity{},
		Runtime: &fakeRuntime{events: []RuntimeEvent{
			{Type: RuntimeEventSurface, Surface: &SurfaceEvent{
				Type: SurfaceEventOutput, UserVisible: true, Text: "增量", SegmentRevision: 1,
			}},
			{Type: RuntimeEventOutput, Output: TextOutput{
				OutputID: "output-stream", OutputSegmentID: "segment-stream", Text: "最终回复", Final: true, SuppressSurface: true,
			}},
		}},
		Synthesis: &fakeSynthesis{chunks: []PCMFrame{
			{Seq: 1, PCM: []byte{1, 0, 2, 0}, SampleRate: 24_000, Channels: 1, Codec: "pcm_s16le"},
			{Seq: 2, PCM: []byte{3, 0, 4, 0}, SampleRate: 24_000, Channels: 1, Codec: "pcm_s16le"},
		}},
		Playback:      playback,
		Capabilities:  staticCapabilities{snapshot: FixtureCapability(scope, DeviceClassSpeaker)},
		Adapter:       NewSpeakerFixtureAdapter(store),
		Terminals:     store,
		Surfaces:      store,
		SurfaceOutput: surfaceOutput,
		Logger:        slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
	})

	result, err := coordinator.ProcessPCM(context.Background(), ProcessPCMRequest{
		Scope: scope, AudioEpoch: 4, Frames: []PCMFrame{{Seq: 1, PCM: []byte{1, 0}}},
	})
	if err != nil {
		t.Fatalf("ProcessPCM() error = %v", err)
	}
	if len(surfaceOutput.events) != 1 || surfaceOutput.events[0].Revision == 0 || surfaceOutput.events[0].Text != "增量" {
		t.Fatalf("live surface events = %+v, want persisted incremental event", surfaceOutput.events)
	}
	outputSurfaces := 0
	for _, event := range result.SurfaceEvents {
		if event.Type == SurfaceEventOutput {
			outputSurfaces++
		}
	}
	if outputSurfaces != 1 {
		t.Fatalf("output surfaces = %d, want Runtime SurfaceEvent as the only text projection", outputSurfaces)
	}
	if playback.beginCalls != 1 || playback.stream == nil || len(playback.stream.frames) != 2 {
		t.Fatalf("streaming playback = begin %d stream %+v, want two frames", playback.beginCalls, playback.stream)
	}
	if playback.fallbackCalls != 0 {
		t.Fatalf("buffered Playback.Play calls = %d, want streaming path only", playback.fallbackCalls)
	}
	assertOneTerminal(t, result.TTSTerminals, TerminalKindTTS, TerminalStatusCompleted)
	assertOneTerminal(t, result.PlaybackTerminals, TerminalKindPlayback, TerminalStatusCompleted)
}

func TestCoordinatorUsesRuntimeEnvelopeScopeForSurfaceCorrelation(t *testing.T) {
	scope := validScope()
	scope.SurfaceID = "surface-1"
	store := NewMemoryStore()
	surfaceOutput := &fakeSurfaceOutput{}
	coordinator := NewCoordinator(Coordinator{Surfaces: store, SurfaceOutput: surfaceOutput})
	result := ProcessResult{}

	err := coordinator.handleRuntimeEvent(
		context.Background(),
		&result,
		FinalTurn{Scope: scope, Revision: 3},
		CapabilitySnapshot{},
		RuntimeEvent{
			Type:   RuntimeEventSurface,
			RunID:  "runtime-run",
			TurnID: "runtime-turn",
			Surface: &SurfaceEvent{
				Type: SurfaceEventOutput, SurfaceEventID: "surface-event-1",
				SessionID: scope.SessionID, RunID: "pre-runtime-run", TurnID: "pre-runtime-turn",
				Text: "runtime delta", UserVisible: true,
			},
		},
	)
	if err != nil {
		t.Fatalf("handleRuntimeEvent() error = %v", err)
	}
	if len(result.SurfaceEvents) != 1 {
		t.Fatalf("surface events = %+v, want one persisted Runtime surface", result.SurfaceEvents)
	}
	got := result.SurfaceEvents[0]
	if got.RunID != "runtime-run" || got.TurnID != "runtime-turn" || got.TraceID != scope.TraceID {
		t.Fatalf("surface correlation = %+v, want authoritative Runtime envelope scope", got)
	}
	if len(surfaceOutput.events) != 1 || surfaceOutput.events[0].Revision != got.Revision {
		t.Fatalf("live surface events = %+v, want the persisted correlated surface", surfaceOutput.events)
	}
}

func TestCoordinatorPersistsAndDeliversPresentationSurfaceContract(t *testing.T) {
	scope := validScope()
	scope.SurfaceID = "surface-1"
	store := NewMemoryStore()
	surfaceOutput := &fakeSurfaceOutput{}
	adapter := &recordingPresentationAdapter{}
	coordinator := NewCoordinator(Coordinator{
		Adapter: adapter, Terminals: store, Surfaces: store, SurfaceOutput: surfaceOutput,
	})
	result := ProcessResult{}
	presentation := PresentationIntent{
		IntentID: "presentation-event-1", ScreenExpression: "SCREEN_EXPRESSION_HAPPY",
		MotionCue: "MOTION_CUE_ATTEND", Confidence: 0.91, PolicyVersion: GatewayPolicyVersion,
	}

	err := coordinator.handleRuntimeEvent(
		context.Background(),
		&result,
		FinalTurn{Scope: scope, Revision: 7, AudioEpoch: 4},
		FixtureCapability(scope, DeviceClassTablet),
		RuntimeEvent{
			Type:         RuntimeEventPresentation,
			Output:       TextOutput{OutputID: "output-1", OutputSegmentID: "segment-1", Final: true},
			Presentation: &presentation,
		},
	)
	if err != nil {
		t.Fatalf("handleRuntimeEvent() error = %v", err)
	}
	if len(surfaceOutput.events) != 1 {
		t.Fatalf("live surface events = %+v, want one presentation projection", surfaceOutput.events)
	}
	got := surfaceOutput.events[0]
	if got.Type != SurfaceEventPresentation || got.SurfaceEventID != presentation.IntentID ||
		got.SurfaceID != scope.SurfaceID || got.SurfaceKind != "SURFACE_KIND_DEVICE" ||
		got.Operation != "SURFACE_OPERATION_APPEND" || got.SegmentRevision != 7 ||
		!got.UserVisible || got.ModelVisible || got.Revision == 0 {
		t.Fatalf("presentation surface = %+v, want complete user-visible device contract", got)
	}
	if got.RunID != scope.RunID || got.TurnID != scope.TurnID || got.OutputID != "output-1" ||
		got.OutputSegmentID != "segment-1" || got.Presentation == nil || got.Presentation.IntentID != presentation.IntentID {
		t.Fatalf("presentation surface correlation = %+v, want source intent/output scope", got)
	}
	if adapter.intent.IntentID != presentation.IntentID || adapter.exec.OutputSegmentID != "segment-1" {
		t.Fatalf("physical adapter input = intent %+v exec %+v", adapter.intent, adapter.exec)
	}
	persisted, err := store.Resume(context.Background(), scope.SessionID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(persisted) < 1 || persisted[0].SurfaceEventID != got.SurfaceEventID || persisted[0].Revision != got.Revision {
		t.Fatalf("persisted surfaces = %+v, want presentation before live projection", persisted)
	}
}

func TestCoordinatorDoesNotCallRuntimeForNonAdmittedSpeech(t *testing.T) {
	scope := validScope()
	speech := &fakeSpeechIdentity{reject: true}
	runtime := &fakeRuntime{}
	store := NewMemoryStore()
	coordinator := NewCoordinator(Coordinator{
		Speech:       speech,
		Runtime:      runtime,
		Synthesis:    &fakeSynthesis{},
		Playback:     &fakePlayback{},
		Capabilities: staticCapabilities{snapshot: FixtureCapability(scope, DeviceClassSpeaker)},
		Adapter:      NewSpeakerFixtureAdapter(store),
		Terminals:    store,
		Surfaces:     store,
		Logger:       slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
	})

	result, err := coordinator.ProcessPCM(context.Background(), ProcessPCMRequest{
		Scope:      scope,
		AudioEpoch: 1,
		Frames:     []PCMFrame{{Seq: 1, PCM: []byte{1}}},
	})
	if err != nil {
		t.Fatalf("ProcessPCM returned error: %v", err)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want 0 for non-admitted speech", runtime.calls)
	}
	if result.TypedTurn.Text != "" {
		t.Fatalf("typed turn = %+v, want empty when speech is not admitted", result.TypedTurn)
	}
}

func TestCoordinatorKeepsAgentTerminalIndependentWhenTTSTimesOut(t *testing.T) {
	scope := validScope()
	timeoutErr := context.DeadlineExceeded
	store := NewMemoryStore()
	coordinator := NewCoordinator(Coordinator{
		Speech: &fakeSpeechIdentity{},
		Runtime: &fakeRuntime{events: []RuntimeEvent{
			{
				Type: RuntimeEventAgentTerminal,
				AgentTerminal: &TerminalRecord{
					Kind:            TerminalKindAgent,
					Status:          TerminalStatusCompleted,
					ReasonCode:      "agent_completed",
					OutputID:        "output-1",
					OutputSegmentID: "segment-1",
					Generation:      1,
					ConnectionEpoch: scope.ConnectionEpoch,
				},
			},
			{
				Type:   RuntimeEventOutput,
				Output: TextOutput{OutputID: "output-1", OutputSegmentID: "segment-1", Text: "可播放文本", Final: true},
			},
		}},
		Synthesis:    &fakeSynthesis{err: timeoutErr, terminalStatus: TerminalStatusTimedOut, reason: "deadline_exceeded"},
		Playback:     &fakePlayback{},
		Capabilities: staticCapabilities{snapshot: FixtureCapability(scope, DeviceClassSpeaker)},
		Adapter:      NewSpeakerFixtureAdapter(store),
		Terminals:    store,
		Surfaces:     store,
		Logger:       slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
	})

	result, err := coordinator.ProcessPCM(context.Background(), ProcessPCMRequest{
		Scope:      scope,
		AudioEpoch: 2,
		Frames:     []PCMFrame{{Seq: 1, PCM: []byte{1}}},
	})
	if err != nil {
		t.Fatalf("ProcessPCM error = %v, want nil because TTS terminal is isolated from Agent terminal", err)
	}
	assertOneTerminal(t, result.AgentTerminals, TerminalKindAgent, TerminalStatusCompleted)
	assertOneTerminal(t, result.TTSTerminals, TerminalKindTTS, TerminalStatusTimedOut)
	if len(result.PlaybackTerminals) != 0 {
		t.Fatalf("playback terminals = %+v, want none after TTS timeout", result.PlaybackTerminals)
	}
}

func TestCoordinatorDoesNotTreatSynthesisCompletionWithoutPCMAsPlaybackSuccess(t *testing.T) {
	scope := validScope()
	store := NewMemoryStore()
	playback := &fakePlayback{}
	coordinator := NewCoordinator(Coordinator{
		Speech: &fakeSpeechIdentity{},
		Runtime: &fakeRuntime{events: []RuntimeEvent{{
			Type:   RuntimeEventOutput,
			Output: TextOutput{OutputID: "output-no-pcm", OutputSegmentID: "segment-no-pcm", Text: "必须有真实音频", Final: true},
		}}},
		Synthesis:    &fakeSynthesis{terminalStatus: TerminalStatusCompleted, reason: "provider_completed"},
		Playback:     playback,
		Capabilities: staticCapabilities{snapshot: FixtureCapability(scope, DeviceClassSpeaker)},
		Adapter:      NewSpeakerFixtureAdapter(store),
		Terminals:    store,
		Surfaces:     store,
		Logger:       slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
	})

	result, err := coordinator.ProcessPCM(context.Background(), ProcessPCMRequest{
		Scope: scope, AudioEpoch: 3, Frames: []PCMFrame{{Seq: 1, PCM: []byte{1}}},
	})
	if err != nil {
		t.Fatalf("ProcessPCM() error = %v, delivery failure should remain separate from Agent run", err)
	}
	assertOneTerminal(t, result.TTSTerminals, TerminalKindTTS, TerminalStatusFailed)
	if len(result.PlaybackTerminals) != 0 {
		t.Fatalf("playback terminals = %+v, want none without synthesized PCM", result.PlaybackTerminals)
	}
	if playback.request.DeliveryID != "" {
		t.Fatalf("Playback.Play received request without PCM: %+v", playback.request)
	}
	if len(result.DeliveryErrors) != 1 || !strings.Contains(result.DeliveryErrors[0], "without PCM") {
		t.Fatalf("delivery errors = %+v, want no-PCM failure", result.DeliveryErrors)
	}
}

func TestFixtureAdaptersDeterministicallyDowngradeUnsupportedEffects(t *testing.T) {
	scope := validScope()
	ledger := NewTerminalLedger()
	speaker := NewSpeakerFixtureAdapter(ledger)
	tablet := NewTabletFixtureAdapter(ledger)
	reachy := NewReachyFixtureAdapter(ledger)
	intent := PresentationIntent{IntentID: "p1", ScreenExpression: "smile", MotionCue: "wave"}
	exec := ExecutionRef{
		Scope:           scope,
		ActionID:        "effect-1",
		OutputID:        "output-1",
		OutputSegmentID: "segment-1",
		Generation:      3,
		AudioEpoch:      4,
		IdempotencyKey:  "effect-idem-1",
	}

	speakerResult1, err := speaker.ExecutePresentation(context.Background(), FixtureCapability(scope, DeviceClassSpeaker), intent, exec)
	if err != nil {
		t.Fatalf("speaker ExecutePresentation returned error: %v", err)
	}
	speakerResult2, err := speaker.ExecutePresentation(context.Background(), FixtureCapability(scope, DeviceClassSpeaker), intent, exec)
	if err != nil {
		t.Fatalf("speaker duplicate ExecutePresentation returned error: %v", err)
	}
	if speakerResult1.Terminal.Status != TerminalStatusDowngraded || speakerResult1.Terminal.ReasonCode != "unsupported_effect_downgraded" {
		t.Fatalf("speaker terminal = %+v, want deterministic downgrade", speakerResult1.Terminal)
	}
	if speakerResult1.Terminal.CommandID != speakerResult2.Terminal.CommandID {
		t.Fatalf("speaker downgrade command id changed: %s vs %s", speakerResult1.Terminal.CommandID, speakerResult2.Terminal.CommandID)
	}
	if len(speakerResult1.Commands) != 0 {
		t.Fatalf("speaker commands = %+v, want no private device commands", speakerResult1.Commands)
	}

	tabletResult, err := tablet.ExecutePresentation(context.Background(), FixtureCapability(scope, DeviceClassTablet), intent, exec)
	if err != nil {
		t.Fatalf("tablet ExecutePresentation returned error: %v", err)
	}
	if tabletResult.Terminal.Status != TerminalStatusDowngraded || len(tabletResult.Commands) != 1 || len(tabletResult.UnsupportedEffects) != 1 {
		t.Fatalf("tablet result = %+v, want screen command plus motion downgrade", tabletResult)
	}
	if tabletResult.Commands[0].EffectKind != "screen_expression" || tabletResult.Commands[0].SemanticValue != "smile" {
		t.Fatalf("tablet command = %+v, want semantic screen expression command", tabletResult.Commands[0])
	}

	reachyResult, err := reachy.ExecutePresentation(context.Background(), FixtureCapability(scope, DeviceClassReachy), intent, exec)
	if err != nil {
		t.Fatalf("reachy ExecutePresentation returned error: %v", err)
	}
	if reachyResult.Terminal.Status != TerminalStatusCompleted || len(reachyResult.Commands) != 2 || len(reachyResult.UnsupportedEffects) != 0 {
		t.Fatalf("reachy result = %+v, want complete screen+motion fixture commands", reachyResult)
	}
	if !reachyResult.Terminal.Unevaluable {
		t.Fatalf("reachy fixture terminal = %+v, want real-device evidence marked UNEVALUABLE", reachyResult.Terminal)
	}
}

func TestTerminalLedgerIsolatesCancelReconnectAndLateResults(t *testing.T) {
	scope := validScope()
	ledger := NewTerminalLedger()
	if err := ledger.SetConnectionEpoch(context.Background(), scope.SessionID, scope.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	base := TerminalRecord{
		Kind:            TerminalKindTTS,
		OutputID:        "output-1",
		OutputSegmentID: "segment-1",
		DeliveryID:      "delivery-1",
		Generation:      7,
		ConnectionEpoch: scope.ConnectionEpoch,
		AudioEpoch:      8,
	}.WithScope(scope)

	cancelled, _, err := ledger.CancelTerminal(context.Background(), base, "barge_in", now)
	if err != nil {
		t.Fatalf("CancelTerminal returned error: %v", err)
	}
	lateComplete := cancelled
	lateComplete.Status = TerminalStatusCompleted
	lateComplete.ReasonCode = "provider_completed_late"
	_, _, err = ledger.Record(context.Background(), lateComplete)
	if !errors.Is(err, ErrTerminalAlreadyFinal) {
		t.Fatalf("late terminal error = %v, want terminal already final", err)
	}

	if err := ledger.SetConnectionEpoch(context.Background(), scope.SessionID, scope.ConnectionEpoch+1); err != nil {
		t.Fatal(err)
	}
	stale := TerminalRecord{
		Kind:            TerminalKindPlayback,
		Status:          TerminalStatusCompleted,
		ReasonCode:      "playback_completed_late",
		OutputID:        "output-1",
		OutputSegmentID: "segment-1",
		DeliveryID:      "delivery-2",
		Generation:      7,
		ConnectionEpoch: scope.ConnectionEpoch,
		AudioEpoch:      8,
	}.WithScope(scope)
	_, _, err = ledger.Record(context.Background(), stale)
	if !errors.Is(err, ErrStaleConnectionEpoch) {
		t.Fatalf("stale epoch error = %v, want stale connection epoch", err)
	}
}

func TestCommandLedgerIdempotentDuplicateAndConflict(t *testing.T) {
	ledger := NewTerminalLedger()
	command := DeviceCommand{
		CommandID:            "cmd-1",
		SessionID:            "session-1",
		IdempotencyKey:       "idem-1",
		ProductAdapter:       "tablet.fixture.v1",
		CapabilitySnapshotID: "caps-1",
		EffectKind:           "screen_expression",
		SemanticValue:        "smile",
		Generation:           3,
		ConnectionEpoch:      2,
	}
	first, duplicate, err := ledger.ReserveCommand(context.Background(), command)
	if err != nil || duplicate {
		t.Fatalf("first ReserveCommand = %+v duplicate %v error %v, want success without duplicate", first, duplicate, err)
	}
	second, duplicate, err := ledger.ReserveCommand(context.Background(), command)
	if err != nil || !duplicate || second.CommandID != first.CommandID {
		t.Fatalf("duplicate ReserveCommand = %+v duplicate %v error %v, want duplicate same command", second, duplicate, err)
	}
	command.SemanticValue = "angry"
	_, _, err = ledger.ReserveCommand(context.Background(), command)
	if !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflict ReserveCommand error = %v, want idempotency conflict", err)
	}
}

func TestSurfaceStoreResumesByRevision(t *testing.T) {
	store := NewSurfaceStore()
	scope := validScope()
	for _, text := range []string{"one", "two", "three"} {
		if _, err := store.Append(context.Background(), SurfaceEvent{
			Type:      SurfaceEventOutput,
			RequestID: scope.RequestID,
			TraceID:   scope.TraceID,
			DeviceID:  scope.DeviceID,
			SessionID: scope.SessionID,
			RunID:     scope.RunID,
			TurnID:    scope.TurnID,
			Text:      text,
		}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := store.Resume(context.Background(), scope.SessionID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("resume events = %d, want 2", len(events))
	}
	if events[0].Revision != 2 || events[0].Text != "two" || events[0].Version != SurfaceEventVersion {
		t.Fatalf("first resumed event = %+v, want revision 2 text two version %s", events[0], SurfaceEventVersion)
	}
	events[0].Text = "mutated"
	again, err := store.Resume(context.Background(), scope.SessionID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if again[0].Text != "two" {
		t.Fatalf("surface store returned mutable event copy: %+v", again[0])
	}
}

func validScope() Scope {
	return Scope{
		RequestID:       "request-1",
		TraceID:         "trace-1",
		DeviceID:        "device-1",
		SessionID:       "session-1",
		RunID:           "run-1",
		TurnID:          "turn-1",
		IdempotencyKey:  "idem-1",
		ConnectionEpoch: 2,
	}
}

type staticCapabilities struct {
	snapshot CapabilitySnapshot
	err      error
}

func (s staticCapabilities) Resolve(context.Context, Scope) (CapabilitySnapshot, error) {
	if s.err != nil {
		return CapabilitySnapshot{}, s.err
	}
	return s.snapshot, nil
}

type fakeSpeechIdentity struct {
	mu       sync.Mutex
	requests int
	reject   bool
}

func (s *fakeSpeechIdentity) FinalTurn(_ context.Context, request SpeechRequest) (FinalTurn, error) {
	s.mu.Lock()
	s.requests++
	s.mu.Unlock()
	submit := !s.reject
	if len(request.Frames) > 0 && len(request.Frames[0].PCM) == 0 {
		return FinalTurn{}, errors.New("speech identity received empty PCM")
	}
	return FinalTurn{
		Scope:         request.Scope,
		AudioEpoch:    request.AudioEpoch,
		Revision:      1,
		UtteranceID:   "utterance-1",
		Text:          "用户 final typed turn 文本",
		ContentSHA256: stableHash("用户 final typed turn 文本"),
		EOUReason:     "semantic_eou",
		VoiceIdentity: VoiceIdentity{
			SpeakerID:  "owner",
			Decision:   "OWNER_CONFIRMED",
			Confidence: 0.97,
		},
		ShouldSubmit:  submit,
		PolicyVersion: GatewayPolicyVersion,
		Capability:    request.Capability,
	}, nil
}

type fakeRuntime struct {
	mu            sync.Mutex
	calls         int
	cancelCalls   int
	turn          RuntimeTurn
	cancelRequest CancelRequest
	events        []RuntimeEvent
	err           error
	cancelErr     error
}

func (r *fakeRuntime) RunFinalTurn(_ context.Context, turn RuntimeTurn, emit func(RuntimeEvent) error) error {
	r.mu.Lock()
	r.calls++
	r.turn = turn
	events := append([]RuntimeEvent(nil), r.events...)
	err := r.err
	r.mu.Unlock()
	if err := turn.ValidateFinalOnly(); err != nil {
		return err
	}
	for _, event := range events {
		if err := emit(event); err != nil {
			return err
		}
	}
	return err
}

func (r *fakeRuntime) CancelRuntimeTurn(_ context.Context, request CancelRequest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancelCalls++
	r.cancelRequest = request
	return r.cancelErr
}

func TestCoordinatorCancelAfterCompletedAgentPreservesTerminal(t *testing.T) {
	scope := validScope()
	store := NewMemoryStore()
	completed := TerminalRecord{Kind: TerminalKindAgent, ActionID: "agent_run", Generation: 2,
		Status: TerminalStatusCompleted, ReasonCode: "completed", ConnectionEpoch: scope.ConnectionEpoch,
	}.WithScope(scope)
	if _, _, err := store.Record(context.Background(), completed); err != nil {
		t.Fatal(err)
	}
	coordinator := NewCoordinator(Coordinator{Runtime: &fakeRuntime{}, Synthesis: &fakeSynthesis{}, Playback: &fakePlayback{}, Terminals: store})
	terminals, err := coordinator.Cancel(context.Background(), CancelRequest{
		Scope: scope, DeliveryID: "delivery-still-playing", Generation: 4, RuntimeGeneration: 2, ReasonCode: "session_ended",
	})
	if err != nil || len(terminals) != 2 {
		t.Fatalf("cancel after completion: terminals=%+v error=%v", terminals, err)
	}
	if _, _, err := store.Record(context.Background(), completed); err != nil {
		t.Fatalf("completed agent terminal changed: %v", err)
	}
	for _, terminal := range terminals {
		if terminal.Kind == TerminalKindAgent || terminal.Status != TerminalStatusCancelled {
			t.Fatalf("unexpected cancellation terminal: %+v", terminal)
		}
	}
}

func TestCoordinatorCancelUsesCanonicalRuntimeAndOnlyRecordsAddressableTerminals(t *testing.T) {
	scope := validScope()
	runtime := &fakeRuntime{}
	store := NewMemoryStore()
	coordinator := NewCoordinator(Coordinator{
		Runtime: runtime, Synthesis: &fakeSynthesis{}, Playback: &fakePlayback{}, Terminals: store,
	})
	terminals, err := coordinator.Cancel(context.Background(), CancelRequest{
		Scope: scope, DeliveryID: "delivery-1", Generation: 4, RuntimeGeneration: 2, ReasonCode: "barge_in",
	})
	if err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	if runtime.cancelCalls != 1 || runtime.cancelRequest.RuntimeGeneration != 2 {
		t.Fatalf("Runtime cancel = calls %d request %+v", runtime.cancelCalls, runtime.cancelRequest)
	}
	if len(terminals) != 3 {
		t.Fatalf("cancel terminals = %+v, want agent, TTS and playback only", terminals)
	}
	for _, terminal := range terminals {
		if terminal.Status != TerminalStatusCancelled || terminalIdentity(terminal) == "" {
			t.Fatalf("cancel terminal = %+v, want addressable cancelled terminal", terminal)
		}
		if terminal.Kind == TerminalKindDeviceEffect {
			t.Fatalf("device effect terminal without command id = %+v", terminal)
		}
	}
}

type fakeSynthesis struct {
	mu             sync.Mutex
	intent         SpeechIntent
	chunks         []PCMFrame
	err            error
	terminalStatus TerminalStatus
	reason         string
}

func (s *fakeSynthesis) Synthesize(_ context.Context, intent SpeechIntent, emit func(PCMFrame) error) (TerminalRecord, error) {
	s.mu.Lock()
	s.intent = intent
	chunks := clonePCMFrames(s.chunks)
	err := s.err
	status := s.terminalStatus
	reason := s.reason
	s.mu.Unlock()
	if status == "" {
		status = TerminalStatusCompleted
	}
	if reason == "" {
		reason = "tts_completed"
	}
	for _, chunk := range chunks {
		if emit != nil {
			if err := emit(chunk); err != nil {
				return TerminalRecord{}, err
			}
		}
	}
	totalBytes := 0
	for _, chunk := range chunks {
		totalBytes += len(chunk.PCM)
	}
	return TerminalRecord{
		Kind:            TerminalKindTTS,
		Status:          status,
		ReasonCode:      reason,
		OutputID:        intent.OutputID,
		OutputSegmentID: intent.OutputSegmentID,
		DeliveryID:      intent.DeliveryID,
		Generation:      intent.PlaybackGeneration,
		ConnectionEpoch: intent.Scope.ConnectionEpoch,
		AudioEpoch:      intent.AudioEpoch,
		TotalChunks:     uint64(len(chunks)),
		TotalBytes:      totalBytes,
	}.WithScope(intent.Scope), err
}

func (s *fakeSynthesis) Cancel(context.Context, CancelRequest) error { return nil }

type fakePlayback struct {
	mu      sync.Mutex
	request PlaybackRequest
	err     error
}

func (p *fakePlayback) Play(_ context.Context, request PlaybackRequest) (TerminalRecord, error) {
	p.mu.Lock()
	p.request = request
	err := p.err
	p.mu.Unlock()
	totalBytes := 0
	for _, chunk := range request.Chunks {
		totalBytes += len(chunk.PCM)
	}
	status := TerminalStatusCompleted
	reason := "playback_completed"
	if err != nil {
		status = TerminalStatusFailed
		reason = "playback_failed"
	}
	return TerminalRecord{
		Kind:            TerminalKindPlayback,
		Status:          status,
		ReasonCode:      reason,
		OutputID:        request.OutputID,
		OutputSegmentID: request.OutputSegmentID,
		DeliveryID:      request.DeliveryID,
		Generation:      request.Generation,
		ConnectionEpoch: request.Scope.ConnectionEpoch,
		AudioEpoch:      request.AudioEpoch,
		TotalChunks:     uint64(len(request.Chunks)),
		TotalBytes:      totalBytes,
	}.WithScope(request.Scope), err
}

func (p *fakePlayback) Cancel(context.Context, CancelRequest) error { return nil }

type fakeSurfaceOutput struct {
	events []SurfaceEvent
}

func (p *fakeSurfaceOutput) Deliver(_ context.Context, event SurfaceEvent) error {
	p.events = append(p.events, event)
	return nil
}

type recordingPresentationAdapter struct {
	intent PresentationIntent
	exec   ExecutionRef
}

func (a *recordingPresentationAdapter) Name() string { return "recording-presentation" }

func (a *recordingPresentationAdapter) ExecutePresentation(
	_ context.Context,
	_ CapabilitySnapshot,
	intent PresentationIntent,
	exec ExecutionRef,
) (DeviceEffectResult, error) {
	a.intent = intent
	a.exec = exec
	return DeviceEffectResult{Terminal: terminalFromExecution(
		TerminalKindDeviceEffect,
		TerminalStatusCompleted,
		"presentation_applied",
		exec,
		time.Now().UTC(),
	)}, nil
}

type fakeStreamingPlayback struct {
	beginCalls    int
	fallbackCalls int
	stream        *fakePlaybackStream
}

func (p *fakeStreamingPlayback) BeginStream(_ context.Context, request PlaybackRequest, _ PCMFrame) (PlaybackStream, error) {
	p.beginCalls++
	p.stream = &fakePlaybackStream{request: request}
	return p.stream, nil
}

func (p *fakeStreamingPlayback) Play(_ context.Context, _ PlaybackRequest) (TerminalRecord, error) {
	p.fallbackCalls++
	return TerminalRecord{}, errors.New("buffered playback path must not be used")
}

func (p *fakeStreamingPlayback) Cancel(context.Context, CancelRequest) error { return nil }

type fakePlaybackStream struct {
	request PlaybackRequest
	frames  []PCMFrame
}

func (s *fakePlaybackStream) Write(_ context.Context, frame PCMFrame) error {
	s.frames = append(s.frames, clonePCMFrames([]PCMFrame{frame})[0])
	return nil
}

func (s *fakePlaybackStream) Finish(_ context.Context, status TerminalStatus, reason string) (TerminalRecord, error) {
	totalBytes := 0
	for _, frame := range s.frames {
		totalBytes += len(frame.PCM)
	}
	return TerminalRecord{
		Kind: TerminalKindPlayback, Status: status, ReasonCode: reason,
		OutputID: s.request.OutputID, OutputSegmentID: s.request.OutputSegmentID,
		DeliveryID: s.request.DeliveryID, Generation: s.request.Generation,
		AudioEpoch: s.request.AudioEpoch, TotalChunks: uint64(len(s.frames)), TotalBytes: totalBytes,
	}.WithScope(s.request.Scope), nil
}

func assertOneTerminal(t *testing.T, terminals []TerminalRecord, kind TerminalKind, status TerminalStatus) {
	t.Helper()
	if len(terminals) != 1 {
		t.Fatalf("%s terminals = %d, want 1: %+v", kind, len(terminals), terminals)
	}
	if terminals[0].Kind != kind || terminals[0].Status != status {
		t.Fatalf("terminal = %+v, want kind %s status %s", terminals[0], kind, status)
	}
}

func TestCoordinatorPreservesPlaybackContinuation(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		for _, continuation := range []bool{true, false} {
			synthesis := &fakeSynthesis{chunks: []PCMFrame{{Seq: 1, PCM: []byte{1, 2}, SampleRate: 24000, Channels: 1}}}
			buffered, stream := &fakePlayback{}, &fakeStreamingPlayback{}
			var playback PlaybackPort = buffered
			if streaming {
				playback = stream
			}
			c := NewCoordinator(Coordinator{Synthesis: synthesis, Playback: playback, Terminals: NewTerminalLedger(), Surfaces: NewSurfaceStore()})
			output := TextOutput{OutputID: "output-1", OutputSegmentID: "segment-1", Text: "一句话。", Final: true, ContinuePlayback: continuation}
			err := c.synthesizeAndPlay(context.Background(), &ProcessResult{}, FinalTurn{Scope: validScope(), Revision: 1, AudioEpoch: 1}, output, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := buffered.request
			if streaming {
				if stream.stream == nil {
					t.Fatal("stream not started")
				}
				got = stream.stream.request
			}
			if got.ContinuePlayback != continuation || synthesis.intent.FinalSentence == continuation {
				t.Fatalf("streaming=%v continuation=%v: playback=%+v intent=%+v", streaming, continuation, got, synthesis.intent)
			}
		}
	}
}

func TestCoordinatorRecoversSpeechBindingWithoutRevivingDeviceEffects(t *testing.T) {
	t.Parallel()
	original := validScope()
	replacement := original
	replacement.ConnectionEpoch++
	ledger := NewTerminalLedger()
	if err := ledger.SetConnectionEpoch(context.Background(), original.SessionID, replacement.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	synthesis := &fakeSynthesis{chunks: []PCMFrame{{Seq: 1, PCM: []byte{1, 2}, SampleRate: 24000, Channels: 1}}}
	playback := &fakePlayback{}
	c := NewCoordinator(Coordinator{Synthesis: synthesis, Playback: playback, Capabilities: staticCapabilities{snapshot: FixtureCapability(replacement, DeviceClassReachy)}, Terminals: ledger, Surfaces: NewMemoryStore(), Adapter: NewReachyFixtureAdapter(ledger)})
	input := FinalTurn{Scope: original, AudioEpoch: 3, Revision: 1}
	event := RuntimeEvent{Type: RuntimeEventOutput, Output: TextOutput{OutputID: "output", OutputSegmentID: "segment", Text: "重新连上后继续回答", Final: true}, Presentation: &PresentationIntent{MotionCue: "wave"}, DeliveryBinding: &RuntimeDeliveryBinding{Scope: replacement, AudioEpoch: 5}}
	result := ProcessResult{}
	if err := c.handleRuntimeEvent(context.Background(), &result, input, FixtureCapability(original, DeviceClassReachy), event); err != nil {
		t.Fatal(err)
	}
	if len(result.DeliveryErrors) != 0 || playback.request.Scope.ConnectionEpoch != replacement.ConnectionEpoch || playback.request.AudioEpoch != 5 || playback.request.Scope.RunID != original.RunID || len(result.DeviceEffectTerminals) != 0 {
		t.Fatalf("result=%+v playback=%+v", result, playback.request)
	}
	terminal := TerminalRecord{Status: TerminalStatusCompleted, ConnectionEpoch: original.ConnectionEpoch, Generation: 1}
	if err := c.handleRuntimeEvent(context.Background(), &result, input, FixtureCapability(original, DeviceClassReachy), RuntimeEvent{Type: RuntimeEventAgentTerminal, AgentTerminal: &terminal, DeliveryBinding: event.DeliveryBinding}); err != nil {
		t.Fatal(err)
	}
	if len(result.AgentTerminals) != 1 || result.AgentTerminals[0].ConnectionEpoch != replacement.ConnectionEpoch {
		t.Fatalf("terminals=%+v", result.AgentTerminals)
	}
	event.DeliveryBinding.Scope.DeviceID = "another-device"
	if err := c.handleRuntimeEvent(context.Background(), &result, input, FixtureCapability(original, DeviceClassReachy), event); !errors.Is(err, ErrScopeMismatch) {
		t.Fatalf("cross-device recovery err=%v", err)
	}
}
