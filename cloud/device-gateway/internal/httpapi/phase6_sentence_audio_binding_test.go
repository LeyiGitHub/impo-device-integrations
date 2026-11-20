package httpapi

import (
	"testing"

	"device-gateway/internal/phase6"
)

func TestPhase6SentenceAudioIdentityKeepsOriginalDeviceFence(t *testing.T) {
	s := &Session{playbackGeneration: 15}
	r := phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "old", TurnID: "turn"}, OutputID: "main", OutputSegmentID: "main:first", Text: "收到。", DeliveryID: "delivery", Generation: 2, AudioEpoch: 3}
	tts, err := s.phase6PhysicalPlaybackTTS(r)
	if err != nil {
		t.Fatal(err)
	}
	stream := &phase6SessionPlaybackStream{session: s, request: r, tts: tts}
	if _, err := stream.SentenceAudioIdentity(); err == nil {
		t.Fatal("identity available before PCM")
	}
	stream.chunks = 1
	identity, err := stream.SentenceAudioIdentity()
	if err != nil || identity.DevicePlaybackGeneration != 16 || identity.RuntimeGeneration != 2 || identity.AudioEpoch != 3 || identity.DeliveryID != "delivery" || identity.TextSHA256 != phase6TextHash(r.Text) {
		t.Fatalf("identity=%+v err=%v", identity, err)
	}
	s.agentStateMu.Lock()
	s.playbackGeneration = 17
	s.playbackGenerationSeen = 17
	s.playbackInterruptedRunID = "old"
	s.agentStateMu.Unlock()
	if _, err := stream.SentenceAudioIdentity(); err == nil {
		t.Fatal("interrupted old stream acquired binding")
	}
	r.Scope.RunID = "new"
	r.DeliveryID = "new-delivery"
	next, err := s.phase6PhysicalPlaybackTTS(r)
	if err != nil {
		t.Fatal(err)
	}
	newStream := &phase6SessionPlaybackStream{session: s, request: r, tts: next, chunks: 1}
	newIdentity, err := newStream.SentenceAudioIdentity()
	if err != nil || newIdentity.DevicePlaybackGeneration != 18 || newIdentity.RuntimeGeneration != 2 {
		t.Fatalf("new run=%+v %v", newIdentity, err)
	}
	if _, err := stream.SentenceAudioIdentity(); err == nil {
		t.Fatal("new wake resurrected old stream")
	}
}
