package phase6

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func sentenceBindingFixture(t *testing.T) (PlaybackRequest, PlaybackAudioIdentity, SentenceExpression) {
	t.Helper()
	scope := validScope()
	scope.TenantID = "tenant-1"
	request := PlaybackRequest{Scope: scope, OutputID: "main", OutputSegmentID: "main:first", DeliveryID: "tts-1", Text: "收到。", Generation: 2, AudioEpoch: 3}
	identity := PlaybackAudioIdentity{DeliveryID: "tts-1", RunID: scope.RunID, TurnID: scope.TurnID, OutputID: "main", TextSHA256: stableHash(request.Text), RuntimeGeneration: 2, DevicePlaybackGeneration: 17, AudioEpoch: 3}
	expression := SentenceExpression{ContractVersion: SentenceExpressionVersion, Intent: "INTENT_AFFIRM", ActionConstraint: "ACTION_CONSTRAINT_NOD", ValidUntilUnixMS: time.Now().Add(time.Minute).UnixMilli()}
	return request, identity, expression
}

func TestSentenceAudioBindingFrozenIdentityAndReplay(t *testing.T) {
	request, identity, expression := sentenceBindingFixture(t)
	b, err := NewSentenceAudioBinding(request, identity, expression)
	if err != nil {
		t.Fatal(err)
	}
	if b.RuntimeGeneration != 2 || b.DevicePlaybackGeneration != 17 {
		t.Fatal("generation namespaces mixed")
	}
	store := NewMemoryStore()
	ctx := context.Background()
	if err := store.SetConnectionEpoch(ctx, b.SessionID, b.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	if _, dup, err := store.FreezeSentenceBinding(ctx, b); err != nil || dup {
		t.Fatalf("first: %v %v", dup, err)
	}
	if replay, dup, err := store.FreezeSentenceBinding(ctx, b); err != nil || !dup || replay != b {
		t.Fatalf("replay changed: %+v %v %v", replay, dup, err)
	}
	nextRequest, nextIdentity := request, identity
	nextRequest.Scope.RunID = "after-wake"
	nextIdentity.RunID = "after-wake"
	nextRequest.DeliveryID = "new-delivery"
	nextIdentity.DeliveryID = "new-delivery"
	nextIdentity.DevicePlaybackGeneration = 18
	next, err := NewSentenceAudioBinding(nextRequest, nextIdentity, expression)
	if err != nil {
		t.Fatal(err)
	}
	if _, dup, err := store.FreezeSentenceBinding(ctx, next); err != nil || dup {
		t.Fatalf("fresh run in same connection rejected: %v %v", dup, err)
	}
	for _, mutate := range []func(*SentenceAudioBinding){
		func(b *SentenceAudioBinding) { b.Expression.ValidUntilUnixMS++ },
		func(b *SentenceAudioBinding) { b.Expression.ActionConstraint = "ACTION_CONSTRAINT_TILT_HEAD" },
		func(b *SentenceAudioBinding) { b.DevicePlaybackGeneration++ },
		func(b *SentenceAudioBinding) { b.RuntimeGeneration++ },
		func(b *SentenceAudioBinding) { b.AudioEpoch++ },
		func(b *SentenceAudioBinding) { b.DeliveryID = "tts-relabelled" },
		func(b *SentenceAudioBinding) {
			b.TextSHA256 = stableHash("changed")
			b.ContentVersion = "sentence_" + stableHash(b.TenantID, b.DeviceID, b.SessionID, b.RunID, b.OutputSegmentID, b.TextSHA256)
		},
	} {
		changed := b
		mutate(&changed)
		if _, _, err := store.FreezeSentenceBinding(ctx, changed); !errors.Is(err, ErrSentenceBindingConflict) {
			t.Fatalf("changed binding accepted: %+v %v", changed, err)
		}
	}
	if err := store.SetConnectionEpoch(ctx, b.SessionID, b.ConnectionEpoch+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.FreezeSentenceBinding(ctx, b); !errors.Is(err, ErrStaleConnectionEpoch) {
		t.Fatalf("old connection: %v", err)
	}
	changed := b
	changed.ConnectionEpoch++
	if _, _, err := store.FreezeSentenceBinding(ctx, changed); !errors.Is(err, ErrSentenceBindingConflict) {
		t.Fatalf("reconnect relabelled old sentence: %v", err)
	}
}

type failingSentenceStore struct{ *MemoryStore }

func (failingSentenceStore) FreezeSentenceBinding(context.Context, SentenceAudioBinding) (SentenceAudioBinding, bool, error) {
	return SentenceAudioBinding{}, false, errors.New("injected database unavailable")
}

func TestSentenceExecutionFenceRejectsMissingStaleCancelledAndFailedPersistence(t *testing.T) {
	for _, mode := range []string{"missing", "stale", "cancelled", "store_failure", "mismatch"} {
		t.Run(mode, func(t *testing.T) {
			r, i, e := sentenceBindingFixture(t)
			b, err := NewSentenceAudioBinding(r, i, e)
			if err != nil {
				t.Fatal(err)
			}
			store := NewMemoryStore()
			ctx := context.Background()
			_ = store.SetConnectionEpoch(ctx, b.SessionID, b.ConnectionEpoch)
			adapter := &recordingPresentationAdapter{}
			coordinator := NewCoordinator(Coordinator{Terminals: store, Surfaces: store, Adapter: adapter})
			exec := ExecutionRef{Scope: r.Scope, ActionID: "effect", OutputID: r.OutputID, OutputSegmentID: r.OutputSegmentID, DeliveryID: r.DeliveryID, Generation: r.Generation, AudioEpoch: r.AudioEpoch, SentenceBinding: &b}
			want := TerminalStatusUnevaluable
			switch mode {
			case "missing":
				exec.SentenceBinding = nil
			case "stale":
				_ = store.SetConnectionEpoch(ctx, b.SessionID, b.ConnectionEpoch+1)
				want = TerminalStatusCancelled
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = TerminalStatusCancelled
			case "store_failure":
				coordinator.Terminals = failingSentenceStore{store}
			case "mismatch":
				b.RunID = "foreign"
				want = TerminalStatusFailed
			}
			var result ProcessResult
			_, err = coordinator.executePresentation(ctx, &result, CapabilitySnapshot{}, PresentationIntent{SentenceExpression: &e}, exec)
			if mode == "stale" {
				// The terminal ledger independently fences old connections too;
				// never retarget a cancellation report onto the replacement one.
				if !errors.Is(err, ErrStaleConnectionEpoch) || len(result.DeviceEffectTerminals) != 0 || adapter.exec.OutputID != "" {
					t.Fatalf("stale result escaped isolation: %+v %v", result, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertOneTerminal(t, result.DeviceEffectTerminals, TerminalKindDeviceEffect, want)
			if adapter.exec.OutputID != "" {
				t.Fatal("unsafe effect reached adapter")
			}
		})
	}
}

func TestSentenceAudioBindingRejectsForeignStreamAndConcurrentMutation(t *testing.T) {
	r, identity, e := sentenceBindingFixture(t)
	for _, mutate := range []func(*PlaybackAudioIdentity){func(i *PlaybackAudioIdentity) { i.RunID = "foreign" }, func(i *PlaybackAudioIdentity) { i.DeliveryID = "foreign" }, func(i *PlaybackAudioIdentity) { i.OutputID = "foreign" }, func(i *PlaybackAudioIdentity) { i.TextSHA256 = stableHash("wrong") }, func(i *PlaybackAudioIdentity) { i.RuntimeGeneration++ }, func(i *PlaybackAudioIdentity) { i.AudioEpoch++ }} {
		other := identity
		mutate(&other)
		if _, err := NewSentenceAudioBinding(r, other, e); !errors.Is(err, ErrSentenceBindingConflict) {
			t.Fatalf("foreign stream: %v", err)
		}
	}
	b, err := NewSentenceAudioBinding(r, identity, e)
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemoryStore()
	ctx := context.Background()
	_ = store.SetConnectionEpoch(ctx, b.SessionID, b.ConnectionEpoch)
	var wg sync.WaitGroup
	for n := 0; n < 32; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := store.FreezeSentenceBinding(ctx, b); err != nil {
				t.Errorf("concurrent replay: %v", err)
			}
		}()
	}
	wg.Wait()
	if len(store.sentenceBindings) != 1 {
		t.Fatal("duplicate rows")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := store.FreezeSentenceBinding(ctx, b); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

type sentenceStreamPlayback struct {
	fakePlayback
	stream *sentenceTestStream
}
type sentenceTestStream struct{ fakePlaybackStream }

func (p *sentenceStreamPlayback) BeginStream(_ context.Context, r PlaybackRequest, _ PCMFrame) (PlaybackStream, error) {
	p.stream = &sentenceTestStream{fakePlaybackStream: fakePlaybackStream{request: r}}
	return p.stream, nil
}
func (s *sentenceTestStream) SentenceAudioIdentity() (PlaybackAudioIdentity, error) {
	if len(s.frames) == 0 {
		return PlaybackAudioIdentity{}, ErrMissingPort
	}
	r := s.request
	return PlaybackAudioIdentity{DeliveryID: r.DeliveryID, RunID: r.Scope.RunID, TurnID: r.Scope.TurnID, OutputID: r.OutputID, TextSHA256: stableHash(r.Text), RuntimeGeneration: r.Generation, DevicePlaybackGeneration: 42, AudioEpoch: r.AudioEpoch}, nil
}

func TestSentenceBindingOccursOnlyAfterRealPCMAndBeforeAdapter(t *testing.T) {
	for _, mode := range []string{"pcm", "empty", "expired", "unbound", "store_failure"} {
		t.Run(mode, func(t *testing.T) {
			request, _, expression := sentenceBindingFixture(t)
			if mode == "expired" {
				expression.ValidUntilUnixMS = time.Now().Add(-time.Second).UnixMilli()
			}
			store := NewMemoryStore()
			adapter := &recordingPresentationAdapter{}
			stream := &sentenceStreamPlayback{}
			var playback PlaybackPort = stream
			if mode == "unbound" {
				playback = &fakeStreamingPlayback{}
			}
			chunks := []PCMFrame{{Seq: 1, PCM: []byte{1, 0}, SampleRate: 24000, Channels: 1, Codec: "pcm_s16le"}, {Seq: 2, PCM: []byte{2, 0}, SampleRate: 24000, Channels: 1, Codec: "pcm_s16le"}}
			if mode == "empty" {
				chunks = nil
			}
			coordinator := NewCoordinator(Coordinator{Speech: &fakeSpeechIdentity{}, Runtime: &fakeRuntime{events: []RuntimeEvent{{Type: RuntimeEventOutput,
				Output:       TextOutput{OutputID: request.OutputID, OutputSegmentID: request.OutputSegmentID, Text: request.Text, Final: true},
				Presentation: &PresentationIntent{IntentID: "intent", ValidUntilUnixMS: time.Now().Add(time.Minute).UnixMilli(), SentenceExpression: &expression}}}},
				Synthesis: &fakeSynthesis{chunks: chunks}, Playback: playback, Capabilities: staticCapabilities{snapshot: FixtureCapability(request.Scope, DeviceClassSpeaker)}, Adapter: adapter, Terminals: store, Surfaces: store})
			if mode == "store_failure" {
				coordinator.Terminals = failingSentenceStore{store}
			}
			result, err := coordinator.ProcessPCM(context.Background(), ProcessPCMRequest{Scope: request.Scope, AudioEpoch: 3, Frames: []PCMFrame{{Seq: 1, PCM: []byte{1, 0}}}})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "pcm" {
				if stream.stream.request.SentenceExpression == nil || *stream.stream.request.SentenceExpression != expression || stream.stream.request.SentenceExpression == &expression {
					t.Fatal("sentence declaration absent or aliased before first PCM enqueue")
				}
				if adapter.exec.SentenceBinding == nil || adapter.exec.SentenceBinding.DevicePlaybackGeneration != 42 || adapter.exec.SentenceBinding.DeliveryID != stream.stream.request.DeliveryID || len(store.sentenceBindings) != 1 {
					t.Fatalf("missing original binding: %+v", adapter.exec)
				}
				assertOneTerminal(t, result.DeviceEffectTerminals, TerminalKindDeviceEffect, TerminalStatusCompleted)
			} else {
				if adapter.exec.SentenceBinding != nil || adapter.exec.OutputID != "" || len(store.sentenceBindings) != 0 {
					t.Fatal("adapter invoked without live binding")
				}
				want := TerminalStatusUnevaluable
				if mode == "expired" {
					want = TerminalStatusTimedOut
				}
				assertOneTerminal(t, result.DeviceEffectTerminals, TerminalKindDeviceEffect, want)
			}
			if mode != "empty" {
				assertOneTerminal(t, result.PlaybackTerminals, TerminalKindPlayback, TerminalStatusCompleted)
			}
		})
	}
}
