package robot

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSentenceCapabilityHandshakeOwnership(t *testing.T) {
	raw := `{"schema_version":"presentation-capabilities.v2","device_boot_id":"boot-1","capability_revision":"semantic-intents.v3","coordination_protocol":"multimodal.v1","semantic_tokens":{"MOTION":["NOD","SHAKE_HEAD","TILT_HEAD","AFFIRM","DISAGREE","INQUIRE","GREET"]},"segment_identity":true,"unified_cancel":true,"max_cues_per_plan":2}`
	var p InteractionParam
	if err := json.Unmarshal([]byte(`{"scene":"main","presentation":`+raw+`}`), &p); err != nil {
		t.Fatal(err)
	}
	caps, ok := p.Presentation.Snapshot()
	if !ok || !caps.ExpressiveIntents() || !p.Presentation.CanResume() {
		t.Fatalf("capability dropped %+v", p)
	}
	caps.SemanticTokens["MOTION"][0] = "FAKE"
	fresh, _ := p.Presentation.Snapshot()
	if !fresh.ExpressiveIntents() {
		t.Fatal("snapshot aliases session")
	}
	data, _ := json.Marshal(p)
	var roundtrip InteractionParam
	if err := json.Unmarshal(data, &roundtrip); err != nil || roundtrip != p {
		t.Fatal("roundtrip mismatch", err)
	}
	for _, bad := range []string{
		strings.Replace(raw, `"device_boot_id":"boot-1"`, `"device_boot_id":"spoof","device_boot_id":"boot-1"`, 1),
		strings.Replace(raw, `"MOTION":`, `"MOTION":[],"MOTION":`, 1),
		strings.Replace(raw, `"schema_version":`, `"timing_mode":"TTS_SEGMENT","schema_version":`, 1),
		strings.Replace(raw, `"NOD",`, `"NOD","NOD",`, 1),
		raw + " {}",
	} {
		var a PresentationAdvertisement
		if json.Unmarshal([]byte(bad), &a) == nil {
			t.Fatal("unsafe declaration", bad)
		}
	}
	var future PresentationAdvertisement
	if err := json.Unmarshal([]byte(`{"schema_version":"future.v1","counter":9007199254740993}`), &future); err != nil || future.CanResume() || !strings.Contains(string(future), "9007199254740993") {
		t.Fatal("future version bypass", err)
	}
	if !(PresentationAdvertisement("")).CanResume() {
		t.Fatal("legacy behavior changed")
	}
}
