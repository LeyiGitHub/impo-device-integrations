package voicecoord

import "testing"

func TestDeviceIdleReactivationKeepsLiveLinksAndPlaybackEpoch(t *testing.T) {
	s := activeState(t)
	s.Control = LinkSnapshot{State: LinkUp, Epoch: 2}
	s.Media = LinkSnapshot{State: LinkUp, Epoch: 3}
	s.Runtime = LinkSnapshot{State: LinkUp, Epoch: 4}
	s.PlaybackEpoch = 4
	s = Reduce(s, Event{Kind: EventBeginSessionEnd}).State
	s = Reduce(s, Event{Kind: EventFinishSessionEnd}).State
	r := Reduce(s, Event{Kind: EventMediaDisconnected, LinkEpoch: 3})
	if !r.Accepted || r.State.SessionState != SessionEnded || r.State.Media.State != LinkDown {
		t.Fatal("closed session lost transport update")
	}
	r = Reduce(r.State, Event{Kind: EventActivateSession, SessionGeneration: s.SessionGeneration + 1, CoordinatorEpoch: s.CoordinatorEpoch})
	if !r.Accepted || r.State.Media.State != LinkDown || r.State.Runtime.State != LinkUp || r.State.PlaybackEpoch != 4 {
		t.Fatal("wake lost current link/playback facts")
	}
	if Reduce(r.State, Event{Kind: EventBeginSessionEnd, SessionGeneration: s.SessionGeneration}).Accepted {
		t.Fatal("stale callback ended new session")
	}
}
