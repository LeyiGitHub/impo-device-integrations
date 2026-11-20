package robot

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestExtendedSentenceCapabilityNegotiation(t *testing.T) {
	for _, revision := range []string{ExpressiveIntentCapabilityRevision, ExtendedIntentCapabilityRevision} {
		var ad PresentationAdvertisement
		err := json.Unmarshal([]byte(`{"schema_version":"presentation-capabilities.v2","device_boot_id":"boot","capability_revision":"`+revision+`","coordination_protocol":"multimodal.v1","semantic_tokens":{"MOTION":["AFFIRM","DISAGREE","INQUIRE","GREET","NOD","SHAKE_HEAD","TILT_HEAD","THANK","COMFORT","CELEBRATE","LISTEN","THINK"]},"segment_identity":true,"unified_cancel":true,"max_cues_per_plan":2}`), &ad)
		if err != nil {
			t.Fatal(err)
		}
		caps, ok := ad.Snapshot()
		if !ok || !caps.ExpressiveIntents() || !SemanticResultRevision(revision) {
			t.Fatal("revision rejected")
		}
		want := []string(nil)
		if revision == ExtendedIntentCapabilityRevision {
			want = []string{"THANK", "COMFORT", "CELEBRATE"}
		}
		if !slices.Equal(caps.SentenceIntentExtensions(), want) {
			t.Fatal(caps.SentenceIntentExtensions())
		}
	}
}
