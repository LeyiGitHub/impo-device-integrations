package voiceadmission

import (
	"testing"
	"time"
)

func TestDecideDoesNotDependOnRemoteOrPhysicalState(t *testing.T) {
	tests := []struct {
		name string
		in   Candidate
		want Action
	}{
		{name: "accepted", in: Candidate{Text: "继续", Revision: 1, ProviderShouldSubmit: true}, want: Admit},
		{name: "interrupt", in: Candidate{Text: "闭嘴", Revision: 1, InterruptEvidence: true}, want: Interrupt},
		{name: "explicit override", in: Candidate{Text: "停", Revision: 1, AdmissionOverride: true}, want: Admit},
		{name: "bounded semantic hold", in: Candidate{Text: "我想", Revision: 1, QualitySemanticSignal: true}, want: Hold},
		{name: "rejected", in: Candidate{Text: "噪声", Revision: 1}, want: Reject},
		{name: "empty", in: Candidate{Revision: 1, ProviderShouldSubmit: true}, want: Reject},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Decide(test.in); got.Action != test.want {
				t.Fatalf("Decide(%+v) = %+v, want action %v", test.in, got, test.want)
			}
		})
	}
}

func TestDecideBoundsSemanticHold(t *testing.T) {
	for _, test := range []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{name: "default", want: DefaultHold},
		{name: "caller shorter", in: 500 * time.Millisecond, want: 500 * time.Millisecond},
		{name: "capped", in: 30 * time.Second, want: MaxHold},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := Decide(Candidate{
				Text: "我想", Revision: 1, QualitySemanticSignal: true, RequestedHold: test.in,
			})
			if got.Action != Hold || got.HoldFor != test.want {
				t.Fatalf("Decide hold = %+v, want HOLD for %s", got, test.want)
			}
		})
	}
}
