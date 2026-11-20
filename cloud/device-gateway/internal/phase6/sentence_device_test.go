package phase6

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"device-gateway/internal/robot"
)

func sentenceDeviceFixture(t *testing.T) (FrozenSentenceCommand, robot.PresentationAdvertisement) {
	t.Helper()
	r, i, e := sentenceBindingFixture(t)
	b, err := NewSentenceAudioBinding(r, i, e)
	if err != nil {
		t.Fatal(err)
	}
	d := SentenceDeviceContext{DeviceBootID: "boot-1", CapabilityRevision: robot.ExpressiveIntentCapabilityRevision, LogicalSessionID: b.SessionID,
		SessionGeneration: 9007199254740993, CoordinatorEpoch: 9007199254740995, ControlEpoch: b.ConnectionEpoch, MediaEpoch: 8, SentenceSeq: 11, SegmentOrder: 1}
	ad := robot.PresentationAdvertisement(`{"schema_version":"presentation-capabilities.v2","device_boot_id":"boot-1","capability_revision":"semantic-intents.v3","coordination_protocol":"multimodal.v1","semantic_tokens":{"MOTION":["AFFIRM","DISAGREE","INQUIRE","GREET","NOD","SHAKE_HEAD","TILT_HEAD"]},"segment_identity":true,"unified_cancel":true,"max_cues_per_plan":2}`)
	f, err := FreezeSentenceCommand(b, d, ad, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return f, ad
}

func executionFor(f FrozenSentenceCommand, terminal bool) SentenceDeviceExecution {
	var w SentenceDeviceSchedule
	_ = json.Unmarshal([]byte(f.Payload), &w)
	e := SentenceDeviceExecution{Action: "presentation", Event: "execution", SchemaVersion: 4, CommandID: w.CommandID, PlanID: w.PlanID, DeviceBootID: w.DeviceBootID,
		CapabilityRevision: w.CapabilityRevision, ContentVersion: w.ContentVersion, Owner: w.Owner, CueID: w.Cues[0].CueID, EventSeq: 1,
		State: "STARTED", Phase: "INITIAL", Modality: "MOTION", DeviceMonotonicMS: 10}
	if terminal {
		e.EventSeq = 2
		e.State = "COMPLETED"
		e.Phase = "TERMINAL"
		e.DeviceMonotonicMS = 20
	}
	return e
}

func receiptScope(f FrozenSentenceCommand) SentenceReceiptScope {
	return SentenceReceiptScope{f.Binding.TenantID, f.Binding.DeviceID, f.Binding.SessionID}
}

func TestSentenceDeviceWireAndIndependentGenerations(t *testing.T) {
	f, _ := sentenceDeviceFixture(t)
	if err := f.validate(); err != nil {
		t.Fatal(err)
	}
	var w SentenceDeviceSchedule
	if err := json.Unmarshal([]byte(f.Payload), &w); err != nil {
		t.Fatal(err)
	}
	if w.SchemaVersion != 2 || w.Owner.PlaybackGeneration != 17 || f.Binding.RuntimeGeneration != 2 || w.Owner.SentenceSeq != 11 ||
		w.Cues[0].SemanticToken != "AFFIRM" || w.Cues[0].ActionConstraint != "NOD" {
		t.Fatalf("wrong wire: %+v", w)
	}
	for _, absent := range []string{"resource_token", "MOTION_PREVIEW", "UI_SUBMITTED", "duration_ms", "收到"} {
		if strings.Contains(f.Payload, absent) {
			t.Fatalf("implementation/body leaked: %s", absent)
		}
	}
	if !strings.Contains(f.Payload, `"session_generation":"9007199254740993"`) {
		t.Fatal("uint64 rounded")
	}
	segment, err := f.Device.Segment(f.Binding)
	if err != nil || segment.Owner != w.Owner || segment.MediaEpoch != 8 {
		t.Fatalf("segment mismatch: %+v %v", segment, err)
	}
}

func TestSentenceDeviceFreezeRejectsInvalidAndNeverSubstitutes(t *testing.T) {
	f, ad := sentenceDeviceFixture(t)
	for _, mutation := range []func(*FrozenSentenceCommand){
		func(f *FrozenSentenceCommand) { f.Binding.Expression.ActionConstraint = "ACTION_CONSTRAINT_WAVE" },
		func(f *FrozenSentenceCommand) { f.Binding.Expression.Intent = "INTENT_NONE" },
		func(f *FrozenSentenceCommand) { f.Device.DeviceBootID = "new-boot" },
		func(f *FrozenSentenceCommand) { f.Device.MediaEpoch = 0 },
		func(f *FrozenSentenceCommand) { f.Device.SegmentOrder = 257 },
		func(f *FrozenSentenceCommand) { f.Device.SessionGeneration = 0 },
		func(f *FrozenSentenceCommand) { f.Binding.DevicePlaybackGeneration = 1 << 53 },
		func(f *FrozenSentenceCommand) { f.Binding.Expression.ValidUntilUnixMS = 1 },
	} {
		bad := f
		mutation(&bad)
		if _, err := FreezeSentenceCommand(bad.Binding, bad.Device, ad, time.Now()); err == nil {
			t.Fatalf("unsafe freeze: %+v", bad)
		}
	}
	for _, bad := range []string{strings.Replace(string(ad), `"NOD",`, "", 1), strings.Replace(string(ad), "semantic-intents.v3", "semantic-intents.v2", 1),
		strings.Replace(string(ad), `"device_boot_id":"boot-1"`, `"device_boot_id":"spoof","device_boot_id":"boot-1"`, 1)} {
		if _, err := FreezeSentenceCommand(f.Binding, f.Device, robot.PresentationAdvertisement(bad), time.Now()); err == nil {
			t.Fatal("unsupported capability accepted")
		}
	}
	changed := f
	changed.Device.ControlEpoch++
	if changed.validate() == nil {
		t.Fatal("mutated context survived immutable payload")
	}
}

func TestSentenceExecutionLifecycleScopeAndStrictJSON(t *testing.T) {
	f, _ := sentenceDeviceFixture(t)
	start, end := executionFor(f, false), executionFor(f, true)
	if err := f.ValidateExecutionPrefix(receiptScope(f), []SentenceDeviceExecution{start, end}); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*SentenceDeviceExecution){
		func(e *SentenceDeviceExecution) { e.Owner.PlaybackGeneration++ },
		func(e *SentenceDeviceExecution) { e.Owner.SessionGeneration++ },
		func(e *SentenceDeviceExecution) { e.DeviceBootID = "new-boot" },
		func(e *SentenceDeviceExecution) { e.ContentVersion = "changed" },
		func(e *SentenceDeviceExecution) { e.CueID = "undeclared" },
		func(e *SentenceDeviceExecution) { e.Modality = "EXPRESSION" },
		func(e *SentenceDeviceExecution) { e.EventSeq = 3 },
		func(e *SentenceDeviceExecution) { e.DeviceMonotonicMS = 9 },
		func(e *SentenceDeviceExecution) { e.State = "SKIPPED"; e.Phase = "INITIAL"; e.ReasonCode = "CUE_LATE" },
	} {
		bad := end
		mutate(&bad)
		if f.ValidateExecutionPrefix(receiptScope(f), []SentenceDeviceExecution{start, bad}) == nil {
			t.Fatalf("invalid prefix %+v", bad)
		}
	}
	if f.ValidateExecutionPrefix(receiptScope(f), []SentenceDeviceExecution{end}) == nil {
		t.Fatal("completion invented its own start")
	}
	if f.ValidateExecutionPrefix(SentenceReceiptScope{"other", f.Binding.DeviceID, f.Binding.SessionID}, []SentenceDeviceExecution{start}) == nil {
		t.Fatal("tenant bypass")
	}
	again := end
	again.EventSeq++
	if f.ValidateExecutionPrefix(receiptScope(f), []SentenceDeviceExecution{start, end, again}) == nil {
		t.Fatal("second terminal")
	}
	raw, _ := json.Marshal(start)
	for _, bad := range []string{
		strings.Replace(string(raw), `"action":"presentation"`, `"action":"spoof","action":"presentation"`, 1),
		strings.Replace(string(raw), `"turn_id":`, `"turn_id":"spoof","turn_id":`, 1),
		strings.Replace(string(raw), `"phase":`, `"evidence_level":"","phase":`, 1),
		strings.Replace(string(raw), `"phase":`, `"timing_mode":null,"phase":`, 1),
		strings.Replace(string(raw), `"event_seq":"1"`, `"event_seq":1`, 1),
		string(raw) + " {}", strings.Repeat(" ", 4096) + string(raw),
	} {
		if _, err := DecodeSentenceExecution([]byte(bad)); err == nil {
			t.Fatal("unsafe JSON accepted", bad)
		}
	}
}

// Test double only; production claims and observations use MySQL transactions.
type sentenceMemoryJournal struct {
	mu      sync.Mutex
	command *FrozenSentenceCommand
	events  []SentenceDeviceExecution
	fail    bool
	onClaim func()
}

func (m *sentenceMemoryJournal) ClaimSentenceCommand(ctx context.Context, f FrozenSentenceCommand) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return false, ErrMissingPort
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if m.command != nil {
		if *m.command != f {
			return false, ErrSentenceBindingConflict
		}
		return true, nil
	}
	m.command = &f
	if m.onClaim != nil {
		m.onClaim()
	}
	return false, nil
}
func (m *sentenceMemoryJournal) RecordSentenceExecution(ctx context.Context, scope SentenceReceiptScope, e SentenceDeviceExecution) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return false, ErrMissingPort
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if m.command == nil {
		return false, ErrSentenceExecutionConflict
	}
	if e.EventSeq > 0 && e.EventSeq <= uint64(len(m.events)) {
		if m.events[e.EventSeq-1] != e {
			return false, ErrSentenceExecutionConflict
		}
		return true, m.command.ValidateExecutionPrefix(scope, m.events)
	}
	all := append(append([]SentenceDeviceExecution(nil), m.events...), e)
	if err := m.command.ValidateExecutionPrefix(scope, all); err != nil {
		return false, err
	}
	m.events = all
	return false, nil
}

type sentenceTestEgress struct {
	calls int
	err   error
}

func (e *sentenceTestEgress) SendSentenceSchedule(_ context.Context, _ FrozenSentenceCommand) error {
	e.calls++
	return e.err
}

func TestSentenceOneShotDispatchAndDurableAck(t *testing.T) {
	for _, mode := range []string{"normal", "ambiguous_write", "store_down", "expired", "cancelled_during_store", "expired_during_store", "stale_egress"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := sentenceDeviceFixture(t)
			journal := &sentenceMemoryJournal{}
			egress := &sentenceTestEgress{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			now := time.UnixMilli(f.FrozenUnixMS)
			switch mode {
			case "ambiguous_write":
				egress.err = errors.New("ambiguous write")
			case "stale_egress":
				egress.err = ErrSentenceDeviceContext
			case "store_down":
				journal.fail = true
			case "expired":
				now = time.UnixMilli(f.Binding.Expression.ValidUntilUnixMS)
			case "cancelled_during_store":
				journal.onClaim = cancel
			case "expired_during_store":
				journal.onClaim = func() { now = time.UnixMilli(f.Binding.Expression.ValidUntilUnixMS) }
			}
			sent, err := DispatchSentenceCommand(ctx, journal, egress, f, func() time.Time { return now })
			if (err == nil) != (mode == "normal") || sent != (mode == "normal") {
				t.Fatalf("sent=%v err=%v", sent, err)
			}
			calls := egress.calls
			if _, err := DispatchSentenceCommand(ctx, journal, egress, f, func() time.Time { return now }); mode == "normal" && err != nil {
				t.Fatal(err)
			}
			if egress.calls != calls {
				t.Fatal("replay resent command")
			}
			if mode != "normal" && mode != "ambiguous_write" && mode != "stale_egress" && calls != 0 {
				t.Fatal("fence failed")
			}
		})
	}
	f, _ := sentenceDeviceFixture(t)
	journal := &sentenceMemoryJournal{}
	_, _ = journal.ClaimSentenceCommand(context.Background(), f)
	for _, terminal := range []bool{false, true} {
		e := executionFor(f, terminal)
		raw, _ := json.Marshal(e)
		ack, err := PersistSentenceExecution(context.Background(), journal, receiptScope(f), raw)
		if err != nil || ack.Status != "STORED" || ack.Event != "execution_ack" || ack.State != e.State {
			t.Fatalf("ack=%+v err=%v", ack, err)
		}
		ack, err = PersistSentenceExecution(context.Background(), journal, receiptScope(f), raw)
		if err != nil || ack.Status != "DUPLICATE" {
			t.Fatalf("duplicate ack=%+v err=%v", ack, err)
		}
	}
	journal.fail = true
	raw, _ := json.Marshal(executionFor(f, false))
	if ack, err := PersistSentenceExecution(context.Background(), journal, receiptScope(f), raw); err == nil || ack.Status != "" {
		t.Fatal("positive ack without storage")
	}
}

func TestSentenceConcurrentDispatchClaimsOnlyOnce(t *testing.T) {
	f, _ := sentenceDeviceFixture(t)
	journal := &sentenceMemoryJournal{}
	var mu sync.Mutex
	sends := 0
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each caller gets its own transport, emulating independent workers.
			e := &sentenceTestEgress{}
			_, err := DispatchSentenceCommand(context.Background(), journal, e, f, time.Now)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			sends += e.calls
			mu.Unlock()
		}()
	}
	wg.Wait()
	if sends != 1 {
		t.Fatalf("sent %d times", sends)
	}
}
