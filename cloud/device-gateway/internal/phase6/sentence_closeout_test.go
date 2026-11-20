package phase6

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"device-gateway/internal/robot"
)

func sentenceCombinedFixture(t *testing.T) (FrozenSentenceCommand, robot.PresentationAdvertisement) {
	t.Helper()
	f, ad := sentenceDeviceFixture(t)
	caps, _ := ad.Snapshot()
	caps.SemanticTokens["EXPRESSION"] = []string{"HAPPY", "NEUTRAL"}
	raw, _ := json.Marshal(caps)
	if err := json.Unmarshal(raw, &ad); err != nil {
		t.Fatal(err)
	}
	f.Binding.ScreenExpression = "SCREEN_EXPRESSION_HAPPY"
	f, err := FreezeSentenceCommand(f.Binding, f.Device, ad, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return f, ad
}

func TestSentenceCombinedOutcomeRequiresBothCues(t *testing.T) {
	f, ad := sentenceCombinedFixture(t)
	var plan SentenceDeviceSchedule
	_ = json.Unmarshal([]byte(f.Payload), &plan)
	if len(plan.Cues) != 2 || plan.Cues[1].SemanticToken != "HAPPY" {
		t.Fatal(plan)
	}
	if plan.Cues[1].HoldMS != 3000 || plan.Cues[1].HandoffPolicy != "HOLD_UNTIL_NEXT_SEGMENT" || plan.Cues[0].HoldMS != 0 || plan.Cues[0].HandoffPolicy != "" {
		t.Fatal("expression must include firmware hold contract; motion must omit it")
	}
	start, end := executionFor(f, false), executionFor(f, true)
	expression := start
	expression.CueID = plan.Cues[1].CueID
	expression.Modality = "EXPRESSION"
	expression.EventSeq = 3
	expression.DeviceMonotonicMS = 21
	expressionEnd := expression
	expressionEnd.Phase = "TERMINAL"
	expressionEnd.State = "COMPLETED"
	expressionEnd.EventSeq = 4
	expressionEnd.DeviceMonotonicMS = 22
	for _, events := range [][]SentenceDeviceExecution{{start, end}, {start, end, expression}} {
		out, err := SummarizeSentenceExecution(f, receiptScope(f), events)
		if err != nil || out.Closed {
			t.Fatalf("premature terminal: %+v %v", out, err)
		}
	}
	out, err := SummarizeSentenceExecution(f, receiptScope(f), []SentenceDeviceExecution{start, end, expression, expressionEnd})
	if err != nil || !out.Closed || out.Status != TerminalStatusCompleted {
		t.Fatalf("%+v %v", out, err)
	}
	expressionEnd.State = "CANCELLED"
	expressionEnd.ReasonCode = "CANCELLED"
	out, err = SummarizeSentenceExecution(f, receiptScope(f), []SentenceDeviceExecution{start, end, expression, expressionEnd})
	if err != nil || !out.Closed || out.Status != TerminalStatusCancelled {
		t.Fatalf("%+v %v", out, err)
	}
	// NONE can still carry emotion, but never gains an invented motion.
	f.Binding.Expression.Intent = "INTENT_NONE"
	f.Binding.Expression.ActionConstraint = "ACTION_CONSTRAINT_UNSPECIFIED"
	f, err = FreezeSentenceCommand(f.Binding, f.Device, ad, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(f.Payload), &plan)
	if len(plan.Cues) != 1 || plan.Cues[0].Modality != "EXPRESSION" {
		t.Fatal(plan)
	}
	if err = f.validate(); err != nil {
		t.Fatal(err)
	}
}

func handoffFor(t *testing.T, f FrozenSentenceCommand) SentenceHandoff {
	t.Helper()
	scope := validScope()
	b := f.Binding
	scope.TenantID = b.TenantID
	scope.DeviceID = b.DeviceID
	scope.SessionID = b.SessionID
	scope.RunID = b.RunID
	scope.TurnID = b.TurnID
	scope.ConnectionEpoch = b.ConnectionEpoch
	cap := FixtureCapability(scope, DeviceClassReachy)
	cap.TenantID = b.TenantID
	cap.ContentSHA256 = "snapshot-hash"
	cap.CapabilityCards = []DeviceCapabilityCard{SentenceExpressionCapabilityCard()}
	exec := ExecutionRef{Scope: scope, SentenceBinding: &b, OutputID: b.OutputID, OutputSegmentID: b.OutputSegmentID, Generation: b.RuntimeGeneration, AudioEpoch: b.AudioEpoch, StartedUnixMS: time.Now().UnixMilli()}
	h, err := NewSentenceHandoff(cap, PresentationIntent{SentenceExpression: &b.Expression, ScreenExpression: b.ScreenExpression}, exec)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestSentenceHandoffKeepsOriginalScopeAndIndependentDeadline(t *testing.T) {
	f, _ := sentenceDeviceFixture(t)
	h := handoffFor(t, f)
	if err := h.validate(); err != nil {
		t.Fatal(err)
	}
	if h.DeadlineUnixMS < f.Binding.Expression.ValidUntilUnixMS+20000 || h.Terminal.OriginalScope.TenantID != f.Binding.TenantID {
		t.Fatal(h)
	}
	h.Binding.DeviceID = "other"
	if h.validate() == nil {
		t.Fatal("foreign binding accepted")
	}
}

type handoffTestAdapter struct {
	ProductAdapter
	calls   int
	fail    error
	block   <-chan struct{}
	entered chan struct{}
}

func (a *handoffTestAdapter) HandoffSentencePresentation(ctx context.Context, _ CapabilitySnapshot, _ PresentationIntent, _ ExecutionRef) (bool, error) {
	a.calls++
	if a.entered != nil {
		select {
		case a.entered <- struct{}{}:
		default:
		}
	}
	if a.block != nil {
		select {
		case <-a.block:
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
	return true, a.fail
}

func TestSentenceHandoffBypassesLegacyQueueTerminal(t *testing.T) {
	f, _ := sentenceDeviceFixture(t)
	h := handoffFor(t, f)
	store := NewMemoryStore()
	adapter := &handoffTestAdapter{}
	c := NewCoordinator(Coordinator{Adapter: adapter, Terminals: store, Surfaces: store})
	q := c.startPresentationQueue(context.Background())
	result := ProcessResult{}
	turn := FinalTurn{Scope: *h.Terminal.OriginalScope, Revision: f.Binding.RuntimeGeneration, AudioEpoch: f.Binding.AudioEpoch}
	intent := PresentationIntent{SentenceExpression: &f.Binding.Expression}
	err := q.submit(context.Background(), &result, turn, FixtureCapability(turn.Scope, DeviceClassReachy), TextOutput{OutputID: f.Binding.OutputID, OutputSegmentID: f.Binding.OutputSegmentID}, intent, nil, &f.Binding)
	q.finish(&result)
	if err != nil || adapter.calls != 1 || len(result.DeviceEffectTerminals) != 0 {
		t.Fatalf("handoff fabricated terminal: %+v %v calls=%d", result, err, adapter.calls)
	}
}

func TestSentenceSlowHandoffDoesNotBlockTTSSubmit(t *testing.T) {
	f, _ := sentenceDeviceFixture(t)
	h := handoffFor(t, f)
	store := NewMemoryStore()
	release := make(chan struct{})
	adapter := &handoffTestAdapter{block: release, entered: make(chan struct{}, 1)}
	c := NewCoordinator(Coordinator{Adapter: adapter, Terminals: store, Surfaces: store})
	q := c.startPresentationQueue(context.Background())
	result := ProcessResult{}
	turn := FinalTurn{Scope: *h.Terminal.OriginalScope, Revision: f.Binding.RuntimeGeneration, AudioEpoch: f.Binding.AudioEpoch}
	started := time.Now()
	err := q.submit(context.Background(), &result, turn, FixtureCapability(turn.Scope, DeviceClassReachy), TextOutput{OutputID: f.Binding.OutputID, OutputSegmentID: f.Binding.OutputSegmentID}, PresentationIntent{SentenceExpression: &f.Binding.Expression}, nil, &f.Binding)
	elapsed := time.Since(started)
	close(release)
	q.finish(&result)
	if err != nil || elapsed > 250*time.Millisecond {
		t.Fatalf("TTS waited for handoff store: %v %v", elapsed, err)
	}
	if len(result.DeviceEffectTerminals) != 0 {
		t.Fatal("handoff became fake terminal")
	}
}
