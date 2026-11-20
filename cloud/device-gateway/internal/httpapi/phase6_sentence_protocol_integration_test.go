package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	commonv1 "device-gateway/api/gen/canonical/common/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
)

// Loopback Control/Media + real MySQL + canonical Runtime RPC. The device is a
// protocol test double; this is not evidence of a physical speaker/motor.
func TestMySQLSentenceProtocolScheduleReceiptRestartAndRuntimeOutbox(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated MySQL not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, _, w, frame, control, media := sentenceEgressFixture(t)
	store, err := phase6.OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s.server.phase6Store = store
	d := w.pending.sentence
	if err = store.SetConnectionEpoch(ctx, s.ID, d.binding.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	if _, err = s.writeSentencePCMStart(w, frame); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(control.readJSON(t))
	var plan phase6.SentenceDeviceSchedule
	if err = json.Unmarshal(raw, &plan); err != nil || plan.Event != "schedule" {
		t.Fatal(string(raw), err)
	}
	if start := media.readJSON(t); start["presentation_segment"] == nil {
		t.Fatal("audio owner missing", start)
	}
	accept, stop := s.sentenceExecutionInbox(d.control, d.device.ControlEpoch)
	defer stop()
	seq := uint64(0)
	for _, cue := range plan.Cues {
		for _, phase := range []string{"INITIAL", "TERMINAL"} {
			seq++
			state := "STARTED"
			if phase == "TERMINAL" {
				state = "COMPLETED"
			}
			e := phase6.SentenceDeviceExecution{Action: "presentation", Event: "execution", SchemaVersion: 4, CommandID: plan.CommandID, PlanID: plan.PlanID, DeviceBootID: plan.DeviceBootID,
				CapabilityRevision: plan.CapabilityRevision, ContentVersion: plan.ContentVersion, Owner: plan.Owner, CueID: cue.CueID, EventSeq: seq, State: state, Phase: phase, Modality: cue.Modality, DeviceMonotonicMS: seq * 10}
			raw, _ := json.Marshal(e)
			if !accept(raw) {
				t.Fatal("receipt not routed")
			}
			ack := control.readJSON(t)
			if ack["event"] != "execution_ack" || ack["status"] != "STORED" {
				t.Fatal(ack)
			}
		}
	}
	// Simulate recovery before the queued Runtime event's presentation callback:
	// send-time ownership alone must suffice, even with a newer connection fence.
	if err = store.SetConnectionEpoch(ctx, s.ID, d.binding.ConnectionEpoch+1); err != nil {
		t.Fatal(err)
	}
	reopen, err := phase6.OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopen.Close()
	if _, err = reopen.ReconcileSentenceHandoffs(ctx, 100); err != nil {
		t.Fatal(err)
	}
	terminal, found, err := reopen.FindTerminal(ctx, phase6.TerminalLookup{Kind: phase6.TerminalKindDeviceEffect, SessionID: s.ID, CommandID: plan.CommandID, Generation: d.binding.RuntimeGeneration})
	if err != nil || !found || terminal.Status != phase6.TerminalStatusCompleted {
		t.Fatalf("%+v %v %v", terminal, found, err)
	}
	if err = reopen.MarkRuntimeTerminalAttempt(ctx, terminal, "test-recovery", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	runtime := &phase6RuntimeContractFake{deviceEffectTerminals: make(chan *gatewayv1.DeviceEffectTerminal, 128)}
	s.server.config.AgentRuntime.Enabled = true
	s.server.config.AgentRuntime.Address = startPhase6GatewayRuntimeServer(t, runtime)
	s.server.phase6Store = reopen
	s.server.flushPhase6RuntimeTerminalOutbox(ctx)
	matched := false
	for !matched {
		select {
		case got := <-runtime.deviceEffectTerminals:
			if got.EffectId != plan.CommandID {
				continue
			} // other isolated-test pending records
			if got.GetTerminal().GetStatus() != commonv1.ActionStatus_ACTION_STATUS_SUCCEEDED || got.GetTerminal().GetTerminalGeneration() != d.binding.RuntimeGeneration {
				t.Fatal(got)
			}
			matched = true
		case <-ctx.Done():
			t.Fatal("no canonical Runtime receipt")
		}
	}
	pending, err := reopen.PendingRuntimeTerminals(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range pending {
		if r.CommandID == plan.CommandID {
			t.Fatal("acknowledged Runtime terminal still pending")
		}
	}
}
