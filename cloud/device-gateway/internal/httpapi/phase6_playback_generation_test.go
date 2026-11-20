package httpapi

import (
	"device-gateway/internal/phase6"
	"strings"
	"testing"
)

func TestPhase6PlaybackRejectsOutputFailedDuringMediaLoss(t *testing.T) {
	s := &Session{}
	request := phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "failed-run"}, AudioEpoch: 8, Generation: 1}
	tts, err := s.phase6PhysicalPlaybackTTS(request)
	if err != nil {
		t.Fatal(err)
	}
	s.outputFailedRuns = map[string]string{"failed-run": "ROBOT_MEDIA_DISCONNECTED"}
	if err := s.validatePhase6PhysicalPlayback(tts); err == nil || !strings.Contains(err.Error(), "ROBOT_MEDIA_DISCONNECTED") {
		t.Fatalf("already-started PCM must surface its failure: %v", err)
	}
	if _, err := s.phase6PhysicalPlaybackTTS(request); err == nil || !strings.Contains(err.Error(), "ROBOT_MEDIA_DISCONNECTED") {
		t.Fatalf("late segment must fail rather than be silently discarded: %v", err)
	}
	request.Scope.RunID = "next-run"
	if _, err := s.phase6PhysicalPlaybackTTS(request); err != nil {
		t.Fatalf("media loss must not fence the next run: %v", err)
	}
}

func TestPhase6PlaybackAfterInterruptUsesDeviceFence(t *testing.T) {
	s := &Session{playbackGeneration: 1}
	request := phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "old"}, Generation: 1}
	old, err := s.phase6PhysicalPlaybackTTS(request)
	if err != nil || old.GetPlaybackGeneration() != 2 {
		t.Fatalf("first: %v %v", old, err)
	}
	s.playbackGeneration = 3
	s.playbackGenerationSeen = 3
	s.playbackInterruptedRunID = "old"
	s.playbackLocalInterruptPending = true
	if err := s.validatePhase6PhysicalPlayback(old); err == nil {
		t.Fatal("old PCM survived")
	}
	if _, err := s.phase6PhysicalPlaybackTTS(request); err == nil {
		t.Fatal("old run resurrected")
	}
	request.Scope.RunID = "new"
	next, err := s.phase6PhysicalPlaybackTTS(request)
	if err != nil || next.GetPlaybackGeneration() != 4 {
		t.Fatalf("new: %v %v", next, err)
	}
	if s.playbackLocalInterruptPending {
		t.Fatal("replacement playback did not acknowledge interrupt")
	}
	if next.GetExecution().GetGeneration() != 1 {
		t.Fatal("Runtime revision changed")
	}
	if err := s.validatePhase6PhysicalPlayback(next); err != nil {
		t.Fatal(err)
	}
	s.playbackGeneration = 5
	s.playbackInterruptedRunID = "another"
	if _, err := s.phase6PhysicalPlaybackTTS(request); err == nil {
		t.Fatal("late output relabelled")
	}
	request.Scope.RunID = "third"
	third, err := s.phase6PhysicalPlaybackTTS(request)
	if err != nil || third.GetPlaybackGeneration() != 6 {
		t.Fatalf("third: %v %v", third, err)
	}
}
