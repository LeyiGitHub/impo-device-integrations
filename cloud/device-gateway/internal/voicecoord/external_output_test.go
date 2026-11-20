package voicecoord

import "testing"

func TestColdExternalAcquireUsesObservedInputFenceAndExactRevocationEffect(t *testing.T) {
	s := activeState(t)
	for _, e := range []Event{{Kind: EventControlConnected, LinkEpoch: 2}, {Kind: EventMediaConnected, LinkEpoch: 4}} {
		s = Reduce(s, e).State
	}
	acquire := Event{Kind: EventExternalOutputAcquire, OwnerID: "cold", ResponseID: "cold-run", OutputID: "output", OutputGeneration: 5, AudioEpoch: 0, LinkEpoch: 4}
	result := Reduce(s, acquire)
	if !result.Accepted || result.State.AudioEpoch != 0 || result.State.ExternalOwnerID != "cold" {
		t.Fatal("cold output manufactured or rejected capture")
	}
	boundary := Reduce(result.State, Event{Kind: EventExternalInputBoundary})
	if !boundary.Accepted || boundary.State.AudioEpoch != 0 || boundary.State.ExternalOwnerID != "" || len(boundary.Effects) != 1 || boundary.Effects[0].Kind != EffectRevokeExternalOutput || boundary.Effects[0].ResponseID != "cold-run" {
		t.Fatal("observed input did not revoke the exact output atomically")
	}
	if Reduce(boundary.State, acquire).Accepted {
		t.Fatal("stale context reacquired cold output after observed wake")
	}
	acquire.ExternalInputFence = boundary.State.ExternalInputFence
	acquire.OutputGeneration++
	if !Reduce(boundary.State, acquire).Accepted {
		t.Fatal("fresh idle fence remained unusable")
	}
}

func TestExternalOutputAdmissionAndRevocation(t *testing.T) {
	s := activeState(t)
	for _, e := range []Event{{Kind: EventControlConnected, LinkEpoch: 2}, {Kind: EventMediaConnected, LinkEpoch: 4}, {Kind: EventAudioStarted, AudioEpoch: 3}} {
		s = Reduce(s, e).State
	}
	acquire := Event{Kind: EventExternalOutputAcquire, OwnerID: "op", ResponseID: "run", OutputID: "output", OutputGeneration: 5, AudioEpoch: 3, LinkEpoch: 4}
	for _, apply := range []func(*Snapshot){func(s *Snapshot) { s.Media.State = LinkDown }, func(s *Snapshot) { s.TurnState = WorkRunning }, func(s *Snapshot) { s.ResponseState = ResponseStreaming }, func(s *Snapshot) { s.OutputState = OutputOpen }} {
		busy := s
		apply(&busy)
		r := Reduce(busy, acquire)
		if r.Accepted || r.State.OutputGeneration != busy.OutputGeneration {
			t.Fatalf("busy acquire changed fence: %+v", r)
		}
	}
	r := Reduce(s, acquire)
	if !r.Accepted || r.State.ExternalOwnerID != "op" || r.State.OutputGeneration != 5 {
		t.Fatalf("not acquired: %+v", r)
	}
	s = r.State
	if Reduce(s, acquire).Accepted {
		t.Fatal("double acquire")
	}
	if Reduce(s, Event{Kind: EventExternalOutputRelease, OwnerID: "different"}).Accepted {
		t.Fatal("wrong owner released")
	}
	for _, e := range []Event{{Kind: EventTurnCollecting, AudioEpoch: 3, TurnID: "human"}, {Kind: EventMediaDisconnected, LinkEpoch: 4}, {Kind: EventControlDisconnected, LinkEpoch: 2}, {Kind: EventAudioStarted, AudioEpoch: 4}} {
		r := Reduce(s, e)
		if !r.Accepted || r.State.ExternalOwnerID != "" {
			t.Fatalf("event %s did not revoke: %+v", e.Kind, r)
		}
	}
	r = Reduce(s, Event{Kind: EventExternalOutputRelease, OwnerID: "op"})
	if !r.Accepted || r.State.ExternalOwnerID != "" || r.State.OutputGeneration != 5 {
		t.Fatalf("release reset fence: %+v", r)
	}
}

func TestExternalObservedCaptureEpochNeverAdvancesCanonicalASR(t *testing.T) {
	s := activeState(t)
	for _, e := range []Event{{Kind: EventControlConnected, LinkEpoch: 2}, {Kind: EventMediaConnected, LinkEpoch: 4}, {Kind: EventExternalInputBoundary}} {
		s = Reduce(s, e).State
	}
	acquire := Event{Kind: EventExternalOutputAcquire, OwnerID: "observed", ResponseID: "run", OutputID: "output", OutputGeneration: 5, AudioEpoch: 7, LinkEpoch: 4, ExternalInputFence: s.ExternalInputFence}
	owned := Reduce(s, acquire)
	if !owned.Accepted || owned.State.AudioEpoch != 0 || owned.State.ExternalAudioEpoch != 7 {
		t.Fatal("external owner rejected real observed capture or invented ASR", owned)
	}
	start := Event{Kind: EventExternalOutputStart, OwnerID: "observed", ResponseID: "run", OutputID: "output", OutputGeneration: 5, AudioEpoch: 7, ExternalInputFence: s.ExternalInputFence}
	for _, modify := range []func(*Event){func(e *Event) { e.AudioEpoch = 0 }, func(e *Event) { e.ExternalInputFence++ }, func(e *Event) { e.OwnerID = "other" }, func(e *Event) { e.OutputID = "other" }} {
		bad := start
		modify(&bad)
		if Reduce(owned.State, bad).Accepted {
			t.Fatal("unfrozen external start accepted", bad)
		}
	}
	if !Reduce(owned.State, start).Accepted {
		t.Fatal("exact frozen external start rejected")
	}
	for _, boundary := range []Event{{Kind: EventExternalInputBoundary}, {Kind: EventAudioStarted, AudioEpoch: 1}, {Kind: EventMediaDisconnected, LinkEpoch: 4}, {Kind: EventControlDisconnected, LinkEpoch: 2}, {Kind: EventInterrupt, OutputGeneration: 6}} {
		r := Reduce(owned.State, boundary)
		if !r.Accepted || r.State.ExternalOwnerID != "" || r.State.ExternalAudioEpoch != 0 || Reduce(r.State, start).Accepted {
			t.Fatal("boundary retained or revived external lease", boundary, r)
		}
	}
}

func TestEndedExternalOutputRequiresInternalAuthorizationAndKeepsASREnded(t *testing.T) {
	s := activeState(t)
	for _, e := range []Event{{Kind: EventControlConnected, LinkEpoch: 2}, {Kind: EventMediaConnected, LinkEpoch: 4}, {Kind: EventBeginSessionEnd}, {Kind: EventFinishSessionEnd}} {
		s = Reduce(s, e).State
	}
	acquire := Event{Kind: EventExternalOutputAcquire, OwnerID: "standalone", ResponseID: "run", OutputID: "output", OutputGeneration: s.OutputGeneration + 1, AudioEpoch: 7, LinkEpoch: 4, ExternalInputFence: s.ExternalInputFence, ExpectedSessionGeneration: s.SessionGeneration, ExpectedCoordinatorEpoch: s.CoordinatorEpoch, ExpectedControlEpoch: 2}
	if Reduce(s, acquire).Accepted {
		t.Fatal("unauthorized ended external output accepted")
	}
	acquire.AuthorizedStandalone = true
	for _, modify := range []func(*Event){func(e *Event) { e.ExpectedSessionGeneration++ }, func(e *Event) { e.ExpectedCoordinatorEpoch++ }, func(e *Event) { e.ExpectedControlEpoch++ }, func(e *Event) { e.ExpectedSessionGeneration = 0 }} {
		bad := acquire
		modify(&bad)
		if Reduce(s, bad).Accepted {
			t.Fatal("unfrozen ended admission accepted", bad)
		}
	}
	owned := Reduce(s, acquire)
	if !owned.Accepted || !owned.State.ExternalStandalone || owned.State.SessionState != SessionEnded || owned.State.AudioEpoch != 0 || owned.State.SessionGeneration != s.SessionGeneration {
		t.Fatal("standalone output reopened dialogue", owned)
	}
	for _, e := range []Event{{Kind: EventAudioStarted, AudioEpoch: 8}, {Kind: EventTurnCollecting, AudioEpoch: 7, TurnID: "ordinary"}, {Kind: EventOutputOpened, OutputID: "ordinary"}} {
		if Reduce(owned.State, e).Accepted {
			t.Fatal("standalone output admitted ordinary ASR or Agent work", e)
		}
	}
	start := Event{Kind: EventExternalOutputStart, OwnerID: "standalone", ResponseID: "run", OutputID: "output", OutputGeneration: acquire.OutputGeneration, AudioEpoch: 7, ExternalInputFence: s.ExternalInputFence}
	if !Reduce(owned.State, start).Accepted {
		t.Fatal("exact standalone start rejected")
	}
	for _, e := range []Event{{Kind: EventExternalInputBoundary}, {Kind: EventMediaDisconnected, LinkEpoch: 4}, {Kind: EventControlDisconnected, LinkEpoch: 2}, {Kind: EventActivateSession, SessionGeneration: s.SessionGeneration + 1, CoordinatorEpoch: s.CoordinatorEpoch}} {
		r := Reduce(owned.State, e)
		if !r.Accepted || r.State.ExternalOwnerID != "" || r.State.ExternalStandalone || len(r.Effects) != 1 || r.Effects[0].Kind != EffectRevokeExternalOutput || r.Effects[0].ResponseID != "run" || Reduce(r.State, start).Accepted {
			t.Fatal("boundary failed to revoke exact standalone owner", e, r)
		}
	}
	ending := s
	ending.SessionState = SessionEnding
	if Reduce(ending, acquire).Accepted {
		t.Fatal("ENDING admitted a standalone output")
	}
}
