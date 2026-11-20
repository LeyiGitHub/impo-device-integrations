package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
)

func expressiveAdvertisement(t *testing.T) robot.PresentationAdvertisement {
	t.Helper()
	var ad robot.PresentationAdvertisement
	err := json.Unmarshal([]byte(`{"schema_version":"presentation-capabilities.v2","device_boot_id":"boot-1","capability_revision":"semantic-intents.v3","coordination_protocol":"multimodal.v1","semantic_tokens":{"MOTION":["AFFIRM","DISAGREE","INQUIRE","GREET","NOD","SHAKE_HEAD","TILT_HEAD"]},"segment_identity":true,"unified_cancel":true,"max_cues_per_plan":2}`), &ad)
	if err != nil {
		t.Fatal(err)
	}
	return ad
}

func TestSentenceContextTracksLogicalGenerationNotRuntime(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	s := newSession(context.Background(), server, server.config.Binding, nil, robot.InteractionParam{VoiceStateSnapshot: true, Presentation: expressiveAdvertisement(t)}, "http://gateway.test")
	defer s.shutdown()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventControlConnected, LinkEpoch: 7})
	first := s.sentenceContextAdvertisement(7)
	if first == nil || first.Owner.LogicalSessionID != s.ID || first.Owner.SessionGeneration != s.sessionGeneration.Load() || first.ControlEpoch != 7 {
		t.Fatalf("wrong context %+v", first)
	}
	projection := s.voiceStateProjectionData()
	projected, ok := projection["presentation_context"].(*phase6.SentenceContextAdvertisement)
	if !ok || *projected != *first || projection["session_generation"] != projected.Owner.SessionGeneration {
		t.Fatalf("projection mismatch %+v", projection)
	}
	// An owner observed after standby/wake is explicit; never copied from a
	// Runtime run revision or an unrelated audio epoch.
	next := s.sentenceContextForOwner(8, first.Owner.SessionGeneration+1, first.Owner.CoordinatorEpoch)
	if next == nil || next.Owner == first.Owner || first.ControlEpoch != 7 {
		t.Fatal("owner alias or stale generation")
	}
	b, _ := json.Marshal(next)
	if !strings.Contains(string(b), `"control_epoch":"8"`) {
		t.Fatal("wire integer precision", string(b))
	}
	for _, param := range []robot.InteractionParam{{}, {VoiceStateSnapshot: true}, {Presentation: expressiveAdvertisement(t)}} {
		legacy := &Session{protocol: sessionProtocolAIUI, param: param}
		if legacy.sentenceContextForOwner(1, 2, 3) != nil {
			t.Fatal("unnegotiated context")
		}
	}
}
