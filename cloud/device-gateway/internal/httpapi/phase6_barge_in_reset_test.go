package httpapi

import (
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"testing"
	"time"
)

func TestPhase6BargeInResetsAfterASREndpoint(t *testing.T) {
	for _, submit := range []bool{true, false} {
		s := &Session{audioEpoch: 7}
		stream := &phase6SpeechIdentityStream{audioEpoch: 7}
		s.phase6Speech = stream
		for window := int64(1); window <= 2; window++ {
			now := time.Now()
			s.easyTurnV2BargeInStartedAt = now
			s.easyTurnV2BargeInUntil = now.Add(35 * time.Second)
			s.easyTurnV2BargeInAudioEpoch = 7
			s.easyTurnV2BargeInWindowID = window
			event := &speechidentityv1.RecognizeEvent{Type: "utterance_committed", ShouldSubmit: submit, ObservedUnixMs: now.Add(time.Millisecond).UnixMilli()}
			stale := &speechidentityv1.RecognizeEvent{ObservedUnixMs: now.Add(-time.Second).UnixMilli()}
			if s.completePhase6BargeIn(stream, stale) {
				t.Fatal("old endpoint reset current interrupt")
			}
			if s.completePhase6BargeIn(&phase6SpeechIdentityStream{audioEpoch: 6}, event) {
				t.Fatal("old stream reset current interrupt")
			}
			if !s.completePhase6BargeIn(stream, event) {
				t.Fatalf("endpoint did not reset window %d submit=%v", window, submit)
			}
			if !s.easyTurnV2BargeInUntil.IsZero() || s.easyTurnV2BargeInWindowID != 0 {
				t.Fatal("detector remains suspended")
			}
		}
	}
}
