package phase6

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSentenceAudioOnlyBindingNeverAuthorizesSchedule(t *testing.T) {
	f, ad := sentenceDeviceFixture(t)
	f.Binding.Expression = SentenceExpression{}
	if err := f.Binding.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Device.Segment(f.Binding); err != nil {
		t.Fatal(err)
	}
	if _, err := FreezeSentenceCommand(f.Binding, f.Device, ad, time.Now()); err == nil {
		t.Fatal("audio-only declaration authorized action")
	}
}

func TestSentenceOutcomeRequiresActualDeviceTerminal(t *testing.T) {
	f, _ := sentenceDeviceFixture(t)
	start, end := executionFor(f, false), executionFor(f, true)
	for _, tc := range []struct {
		events []SentenceDeviceExecution
		closed bool
		status TerminalStatus
	}{
		{nil, false, TerminalStatusUnevaluable}, {[]SentenceDeviceExecution{start}, false, TerminalStatusAccepted},
		{[]SentenceDeviceExecution{start, end}, true, TerminalStatusCompleted},
	} {
		out, err := SummarizeSentenceExecution(f, receiptScope(f), tc.events)
		if err != nil || out.Closed != tc.closed || out.Status != tc.status {
			t.Fatalf("%+v %v", out, err)
		}
		if len(out.Events) > 0 {
			out.Events[0].State = "spoof"
			if tc.events[0].State == "spoof" {
				t.Fatal("aliased journal")
			}
		}
	}
	for _, tc := range []struct {
		state, reason string
		status        TerminalStatus
	}{
		{"CANCELLED", "CANCELLED", TerminalStatusCancelled}, {"SKIPPED", "CUE_LATE", TerminalStatusSkipped}, {"FAILED", "EXECUTION_FAILED", TerminalStatusFailed},
	} {
		e := start
		e.State = tc.state
		e.ReasonCode = tc.reason
		out, err := SummarizeSentenceExecution(f, receiptScope(f), []SentenceDeviceExecution{e})
		if err != nil || !out.Closed || out.Status != tc.status {
			t.Fatalf("%+v %v", out, err)
		}
		if _, err := SummarizeSentenceExecution(f, receiptScope(f), []SentenceDeviceExecution{e, end}); err == nil {
			t.Fatal("non-start gained completion")
		}
	}
	if _, err := SummarizeSentenceExecution(f, receiptScope(f), []SentenceDeviceExecution{end}); err == nil {
		t.Fatal("completion without start")
	}
}

func TestSentenceCancelKeepsOriginalOwner(t *testing.T) {
	f, _ := sentenceDeviceFixture(t)
	raw, err := EncodeSentencePlanCancel(f)
	if err != nil {
		t.Fatal(err)
	}
	var cancel struct {
		Action, Event, Scope, Reason string
		Owner                        SentenceContextOwner
		PlanID                       string `json:"plan_id"`
	}
	if json.Unmarshal(raw, &cancel) != nil || cancel.Action != "presentation" || cancel.Event != "cancel" || cancel.Scope != "PLAN" || cancel.Owner.LogicalSessionID != f.Binding.SessionID || cancel.Owner.SessionGeneration != f.Device.SessionGeneration {
		t.Fatal(string(raw))
	}
}
