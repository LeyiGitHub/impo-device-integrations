package phase6

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCoordinatorSlowPresentationDoesNotBlockLaterOutputOrAgentTerminal(t *testing.T) {
	for _, kind := range []RuntimeEventType{RuntimeEventPresentation, RuntimeEventOutput} {
		t.Run(string(kind), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			scope := validScope()
			store := NewMemoryStore()
			adapter := &blockedPresentationAdapter{entered: make(chan struct{}), release: make(chan struct{})}
			progressed := make(chan struct{})
			var synthesis SpeechSynthesisPort = &fakeSynthesis{chunks: []PCMFrame{{Seq: 1, PCM: []byte{1, 0}, SampleRate: 24_000, Channels: 1}}}
			if kind == RuntimeEventOutput {
				synthesis = presentationFirstSynthesis{SpeechSynthesisPort: synthesis, started: adapter.entered}
			}
			coordinator := NewCoordinator(Coordinator{
				Speech: &fakeSpeechIdentity{},
				Runtime: presentationRuntimeScript(func(ctx context.Context, _ RuntimeTurn, emit func(RuntimeEvent) error) error {
					if err := emit(RuntimeEvent{Type: kind,
						Output:       TextOutput{OutputID: "first", OutputSegmentID: "first-segment", Text: "first", Final: true},
						Presentation: &PresentationIntent{IntentID: "first-intent", MotionCue: "wave", ValidUntilUnixMS: time.Now().Add(time.Minute).UnixMilli()},
					}); err != nil {
						return err
					}
					select {
					case <-adapter.entered:
					case <-ctx.Done():
						return ctx.Err()
					}
					if err := emit(RuntimeEvent{Type: RuntimeEventOutput,
						Output: TextOutput{OutputID: "second", OutputSegmentID: "second-segment", Text: "second", Final: true},
					}); err != nil {
						return err
					}
					if err := emit(RuntimeEvent{Type: RuntimeEventAgentTerminal, AgentTerminal: &TerminalRecord{
						Kind: TerminalKindAgent, Status: TerminalStatusCompleted, Generation: 1,
					}}); err != nil {
						return err
					}
					close(progressed)
					return nil
				}),
				Synthesis: synthesis,
				Playback:  &fakePlayback{}, Capabilities: staticCapabilities{snapshot: FixtureCapability(scope, DeviceClassReachy)},
				Adapter: adapter, Terminals: store, Surfaces: store, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
			})
			type outcome struct {
				result ProcessResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := coordinator.ProcessPCM(ctx, ProcessPCMRequest{Scope: scope, AudioEpoch: 1, Frames: []PCMFrame{{Seq: 1, PCM: []byte{1, 0}}}})
				done <- outcome{result, err}
			}()
			select {
			case <-progressed:
			case <-time.After(500 * time.Millisecond):
				cancel()
				<-done
				t.Fatal("blocked presentation prevented later output and Agent terminal processing")
			}
			terminals, err := store.Terminals(ctx, TerminalKindAgent)
			if err != nil || len(terminals) != 1 || terminals[0].Status != TerminalStatusCompleted {
				t.Fatalf("Agent terminal before effect release = %+v err=%v", terminals, err)
			}
			close(adapter.release)
			got := <-done
			if got.err != nil {
				t.Fatal(got.err)
			}
			assertOneTerminal(t, got.result.DeviceEffectTerminals, TerminalKindDeviceEffect, TerminalStatusCompleted)
		})
	}
}

type presentationFirstSynthesis struct {
	SpeechSynthesisPort
	started <-chan struct{}
}

func (s presentationFirstSynthesis) Synthesize(ctx context.Context, intent SpeechIntent, emit func(PCMFrame) error) (TerminalRecord, error) {
	select {
	case <-s.started:
	case <-ctx.Done():
		return TerminalRecord{}, ctx.Err()
	}
	return s.SpeechSynthesisPort.Synthesize(ctx, intent, emit)
}

type presentationRuntimeScript func(context.Context, RuntimeTurn, func(RuntimeEvent) error) error

func (f presentationRuntimeScript) RunFinalTurn(ctx context.Context, turn RuntimeTurn, emit func(RuntimeEvent) error) error {
	return f(ctx, turn, emit)
}

func (presentationRuntimeScript) CancelRuntimeTurn(context.Context, CancelRequest) error { return nil }

type blockedPresentationAdapter struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	calls   atomic.Int32
}

func (*blockedPresentationAdapter) Name() string { return "blocked_presentation" }

func (*blockedPresentationAdapter) PresentationExecutionIdentity(intent PresentationIntent, exec ExecutionRef) (string, string) {
	id := stableID("test-presentation", exec.Scope.SessionID, exec.OutputSegmentID, exec.Generation, intent.IntentID)
	return id, id
}

func (a *blockedPresentationAdapter) ExecutePresentation(ctx context.Context, _ CapabilitySnapshot, _ PresentationIntent, exec ExecutionRef) (DeviceEffectResult, error) {
	a.calls.Add(1)
	a.once.Do(func() { close(a.entered) })
	select {
	case <-a.release:
		return DeviceEffectResult{Terminal: terminalFromExecution(TerminalKindDeviceEffect, TerminalStatusCompleted, "test_effect_completed", exec, time.Now())}, nil
	case <-ctx.Done():
		return DeviceEffectResult{}, ctx.Err()
	}
}

func TestPresentationQueueFullExpiredAndReplayKeepDurableDispositions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	scope := validScope()
	store := NewMemoryStore()
	if err := store.SetConnectionEpoch(ctx, scope.SessionID, scope.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	adapter := &blockedPresentationAdapter{entered: make(chan struct{}), release: make(chan struct{})}
	c := NewCoordinator(Coordinator{Adapter: adapter, Terminals: store, Surfaces: store, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	turn := FinalTurn{Scope: scope, Revision: 1, AudioEpoch: 1}
	q := c.startPresentationQueue(ctx)
	var result ProcessResult
	first := NewRuntimeDeliveryReceipt()
	if err := q.submit(ctx, &result, turn, CapabilitySnapshot{}, TextOutput{OutputID: "first", OutputSegmentID: "first"}, PresentationIntent{IntentID: "first"}, first); err != nil {
		t.Fatal(err)
	}
	select {
	case <-adapter.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for i := 0; i < presentationQueueCapacity; i++ {
		id := fmt.Sprintf("expired-%d", i)
		if err := q.submit(ctx, &result, turn, CapabilitySnapshot{}, TextOutput{OutputID: id, OutputSegmentID: id}, PresentationIntent{IntentID: id, ValidUntilUnixMS: time.Now().Add(-time.Second).UnixMilli()}, NewRuntimeDeliveryReceipt()); err != nil {
			t.Fatal(err)
		}
	}
	full := NewRuntimeDeliveryReceipt()
	output := TextOutput{OutputID: "full", OutputSegmentID: "full"}
	intent := PresentationIntent{IntentID: "full-intent", MotionCue: "wave"}
	if err := q.submit(ctx, &result, turn, CapabilitySnapshot{}, output, intent, full); err != nil {
		t.Fatal(err)
	}
	if ready, err := full.Result(ctx, false); !ready || err != nil {
		t.Fatalf("full receipt ready=%v err=%v", ready, err)
	}
	stored, err := store.Terminals(ctx, TerminalKindDeviceEffect)
	if err != nil || len(stored) != 1 || stored[0].Status != TerminalStatusSkipped {
		t.Fatalf("full terminal=%+v err=%v", stored, err)
	}
	close(adapter.release)
	q.finish(&result)
	if got := adapter.calls.Load(); got != 1 {
		t.Fatalf("adapter calls=%d, expired/full work must not execute", got)
	}
	if len(result.DeviceEffectTerminals) != presentationQueueCapacity+2 {
		t.Fatalf("effect terminal count=%d", len(result.DeviceEffectTerminals))
	}
	// Replay after an uncheckpointed connection loss keeps the full disposition,
	// while the same semantic effect on a different segment is distinct work.
	replay := c.startPresentationQueue(ctx)
	var replayResult ProcessResult
	if err := replay.submit(ctx, &replayResult, turn, CapabilitySnapshot{}, output, intent, NewRuntimeDeliveryReceipt()); err != nil {
		t.Fatal(err)
	}
	output.OutputID, output.OutputSegmentID = "next", "next"
	if err := replay.submit(ctx, &replayResult, turn, CapabilitySnapshot{}, output, intent, NewRuntimeDeliveryReceipt()); err != nil {
		t.Fatal(err)
	}
	replay.finish(&replayResult)
	if got := adapter.calls.Load(); got != 2 {
		t.Fatalf("calls after replay and different segment=%d, want 2", got)
	}
}

func TestPresentationQueueCancellationPersistsTerminalBeforeCompletingReceipt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scope := validScope()
	store := NewMemoryStore()
	if err := store.SetConnectionEpoch(ctx, scope.SessionID, scope.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	adapter := &blockedPresentationAdapter{entered: make(chan struct{}), release: make(chan struct{})}
	c := NewCoordinator(Coordinator{Adapter: adapter, Terminals: store, Surfaces: store, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	q := c.startPresentationQueue(ctx)
	var result ProcessResult
	receipt := NewRuntimeDeliveryReceipt()
	if err := q.submit(ctx, &result, FinalTurn{Scope: scope, Revision: 1, AudioEpoch: 1}, CapabilitySnapshot{}, TextOutput{OutputID: "cancel", OutputSegmentID: "cancel"}, PresentationIntent{IntentID: "cancel"}, receipt); err != nil {
		t.Fatal(err)
	}
	<-adapter.entered
	cancel()
	q.finish(&result)
	assertOneTerminal(t, result.DeviceEffectTerminals, TerminalKindDeviceEffect, TerminalStatusCancelled)
	if ready, err := receipt.Result(context.Background(), false); !ready || err != nil {
		t.Fatalf("cancel receipt=%v %v", ready, err)
	}
	terminals, err := store.Terminals(context.Background(), TerminalKindDeviceEffect)
	if err != nil || len(terminals) != 1 {
		t.Fatalf("durable cancel terminals=%+v err=%v", terminals, err)
	}
}

func TestPresentationQueueReplaysCompletedTerminalAfterExpiryAndConnectionChange(t *testing.T) {
	testPresentationCompletedReplay(t, NewMemoryStore())
}

func TestPresentationQueueReplaysCompletedTerminalAfterMySQLReopen(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("DEVICE_GATEWAY_TEST_MYSQL_DSN is not configured")
	}
	store, err := OpenMySQLStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	testPresentationCompletedReplay(t, store, func() DurableStore {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		store, err = OpenMySQLStore(context.Background(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		return store
	})
}

func testPresentationCompletedReplay(t *testing.T, store DurableStore, reopen ...func() DurableStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	scope := validScope()
	scope.SessionID = fmt.Sprintf("replay-%d", time.Now().UnixNano())
	if err := store.SetConnectionEpoch(ctx, scope.SessionID, scope.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	adapter := &blockedPresentationAdapter{entered: make(chan struct{}), release: make(chan struct{})}
	close(adapter.release)
	c := NewCoordinator(Coordinator{Adapter: adapter, Terminals: store, Surfaces: store, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	turn := FinalTurn{Scope: scope, Revision: 1, AudioEpoch: 1}
	output := TextOutput{OutputID: "completed", OutputSegmentID: "completed"}
	intent := PresentationIntent{IntentID: "completed"}
	q := c.startPresentationQueue(ctx)
	var result ProcessResult
	if err := q.submit(ctx, &result, turn, CapabilitySnapshot{}, output, intent, NewRuntimeDeliveryReceipt()); err != nil {
		t.Fatal(err)
	}
	q.finish(&result)
	assertOneTerminal(t, result.DeviceEffectTerminals, TerminalKindDeviceEffect, TerminalStatusCompleted)
	if len(reopen) > 0 {
		store = reopen[0]()
		c.Terminals, c.Surfaces = store, store
	}
	turn.Scope.ConnectionEpoch++
	if err := store.SetConnectionEpoch(ctx, scope.SessionID, turn.Scope.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	intent.ValidUntilUnixMS = time.Now().Add(-time.Second).UnixMilli()
	replay := c.startPresentationQueue(ctx)
	var replayed ProcessResult
	receipt := NewRuntimeDeliveryReceipt()
	if err := replay.submit(ctx, &replayed, turn, CapabilitySnapshot{}, output, intent, receipt); err != nil {
		t.Fatal(err)
	}
	replay.finish(&replayed)
	assertOneTerminal(t, replayed.DeviceEffectTerminals, TerminalKindDeviceEffect, TerminalStatusCompleted)
	if adapter.calls.Load() != 1 || replayed.DeviceEffectTerminals[0].CommandID != result.DeviceEffectTerminals[0].CommandID {
		t.Fatalf("replayed effect changed identity or executed again: %+v calls=%d", replayed, adapter.calls.Load())
	}
	if ready, err := receipt.Result(ctx, false); !ready || err != nil {
		t.Fatalf("replay receipt ready=%v err=%v", ready, err)
	}
}

type failingPresentationTerminalStore struct {
	*MemoryStore
	err error
}

func (s failingPresentationTerminalStore) Record(context.Context, TerminalRecord) (TerminalRecord, bool, error) {
	return TerminalRecord{}, false, s.err
}

func TestPresentationQueuePersistenceFailureDoesNotCompleteSuccessfulReceipt(t *testing.T) {
	ctx := context.Background()
	store := failingPresentationTerminalStore{MemoryStore: NewMemoryStore(), err: errors.New("terminal unavailable")}
	adapter := &blockedPresentationAdapter{entered: make(chan struct{}), release: make(chan struct{})}
	close(adapter.release)
	c := NewCoordinator(Coordinator{Adapter: adapter, Terminals: store, Surfaces: store, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	q := c.startPresentationQueue(ctx)
	var result ProcessResult
	receipt := NewRuntimeDeliveryReceipt()
	if err := q.submit(ctx, &result, FinalTurn{Scope: validScope(), Revision: 1}, CapabilitySnapshot{}, TextOutput{OutputID: "failed", OutputSegmentID: "failed"}, PresentationIntent{IntentID: "failed"}, receipt); err != nil {
		t.Fatal(err)
	}
	q.finish(&result)
	if ready, err := receipt.Result(ctx, false); !ready || !errors.Is(err, store.err) {
		t.Fatalf("persistence failure receipt ready=%v err=%v", ready, err)
	}
}

type presentationDispositionAdapter struct {
	status TerminalStatus
	err    error
}

func (presentationDispositionAdapter) Name() string { return "presentation_disposition" }
func (a presentationDispositionAdapter) ExecutePresentation(_ context.Context, _ CapabilitySnapshot, _ PresentationIntent, exec ExecutionRef) (DeviceEffectResult, error) {
	return DeviceEffectResult{Terminal: terminalFromExecution(TerminalKindDeviceEffect, a.status, "test_disposition", exec, time.Now())}, a.err
}

func TestPresentationQueueOnlyFinalDurableDispositionsAcknowledgeDelivery(t *testing.T) {
	for _, test := range []struct {
		name   string
		status TerminalStatus
		err    error
		ready  bool
	}{
		{name: "unsupported", status: TerminalStatusDowngraded, ready: true},
		{name: "device_failed", status: TerminalStatusFailed, err: errors.New("device failed"), ready: true},
		{name: "accepted_is_not_terminal", status: TerminalStatusAccepted},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := NewMemoryStore()
			c := NewCoordinator(Coordinator{Adapter: presentationDispositionAdapter{status: test.status, err: test.err}, Terminals: store, Surfaces: store, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
			q := c.startPresentationQueue(context.Background())
			var result ProcessResult
			receipt := NewRuntimeDeliveryReceipt()
			if err := q.submit(context.Background(), &result, FinalTurn{Scope: validScope(), Revision: 1}, CapabilitySnapshot{}, TextOutput{OutputID: "disposition", OutputSegmentID: "disposition"}, PresentationIntent{IntentID: "disposition"}, receipt); err != nil {
				t.Fatal(err)
			}
			q.finish(&result)
			ready, err := receipt.Result(context.Background(), false)
			if !ready || (err == nil) != test.ready {
				t.Fatalf("receipt ready=%v err=%v; want success=%v", ready, err, test.ready)
			}
		})
	}
}
