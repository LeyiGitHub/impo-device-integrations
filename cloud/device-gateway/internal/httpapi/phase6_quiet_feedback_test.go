package httpapi

import (
	"device-gateway/internal/phase6"
	"reflect"
	"testing"
)

func TestPhase6QuietFeedbackUsesSameContractForExplicitAndPolicySilence(t *testing.T) {
	s := responseFeedbackTestSession()
	plan, reason, ok := s.phase6QuietFeedbackPlan("quiet")
	if !ok {
		t.Fatal(reason)
	}
	actions, unsupported := phase6PresentationActions(s, phase6.CapabilitySnapshot{}, phase6.PresentationIntent{IntentID: "quiet", DeviceEffect: deviceResponseFeedbackSemantic})
	if len(unsupported) != 0 || len(actions) != 1 {
		t.Fatalf("actions=%v unsupported=%v", actions, unsupported)
	}
	if !reflect.DeepEqual(actions[0].Arguments, deviceResponseFeedbackArguments(plan)) {
		t.Fatal("two different quiet feedback contracts")
	}
	if plan.playbackGeneration != 8 {
		t.Fatal("playback fence lost")
	}
}

func TestPhase6QuietAndRepliesHaveOrderedFences(t *testing.T) {
	s := responseFeedbackTestSession()
	request := phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "before"}, Generation: 1}
	before, err := s.phase6PhysicalPlaybackTTS(request)
	if err != nil {
		t.Fatal(err)
	}
	quiet, _, ok := s.phase6QuietFeedbackPlan("silent-1")
	if !ok {
		t.Fatal("quiet unavailable")
	}
	if quiet.playbackGeneration <= before.GetPlaybackGeneration() {
		t.Fatal("quiet not newer than audio")
	}
	if err := s.validatePhase6PhysicalPlayback(before); err == nil {
		t.Fatal("late old audio survived silence")
	}
	same, _, _ := s.phase6QuietFeedbackPlan("silent-1")
	if same.playbackGeneration != quiet.playbackGeneration {
		t.Fatal("duplicate advanced fence")
	}
	request.Scope.RunID = "after"
	after, err := s.phase6PhysicalPlaybackTTS(request)
	if err != nil {
		t.Fatal(err)
	}
	if after.GetPlaybackGeneration() <= quiet.playbackGeneration {
		t.Fatal("delayed silence could override reply")
	}
	segment, err := s.phase6PhysicalPlaybackTTS(request)
	if err != nil || segment.GetPlaybackGeneration() != after.GetPlaybackGeneration() {
		t.Fatal("segment fence changed")
	}
	later, _, _ := s.phase6QuietFeedbackPlan("silent-2")
	if later.playbackGeneration <= after.GetPlaybackGeneration() {
		t.Fatal("next silence stale")
	}
}

func TestIgnoredFeedbackIsNotAccepted(t *testing.T) {
	for _, result := range []map[string]any{
		{"structuredContent": map[string]any{"status": "ignored", "reason": "stale_generation"}},
		{"content": `{"status":"ignored","reason":"stale_generation"}`},
	} {
		if ignoredFeedbackReason(result) != "stale_generation" {
			t.Fatal("ignored response lost")
		}
	}
	if ignoredFeedbackReason(map[string]any{"structuredContent": map[string]any{"status": "accepted"}}) != "" {
		t.Fatal("accepted feedback rejected")
	}
}
