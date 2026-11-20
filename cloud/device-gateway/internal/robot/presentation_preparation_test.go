package robot

import (
	"encoding/json"
	"testing"
)

func TestSentencePreparationCapabilityRoundTrip(t *testing.T) {
	for _, protocol := range []string{"", "emoji-preparation.v1", "unknown"} {
		caps := PresentationCapabilities{SchemaVersion: SemanticCapabilitiesVersion, DeviceBootID: "boot",
			CapabilityRevision: LocalEmojiCapabilityRevision, CoordinationProtocol: "multimodal.v1",
			SegmentIdentity: true, UnifiedCancel: true, MaxCuesPerPlan: 2, PreparationProtocol: protocol}
		raw, _ := json.Marshal(caps)
		var a PresentationAdvertisement
		err := json.Unmarshal(raw, &a)
		if protocol == "unknown" {
			if err == nil {
				t.Fatal("unknown preparation protocol accepted")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		got, ok := a.Snapshot()
		if !ok || got.PreparationProtocol != protocol {
			t.Fatal("negotiation lost", got)
		}
		caps.CapabilityRevision = ExtendedIntentCapabilityRevision
		caps.SemanticTokens = map[string][]string{"MOTION": {"NOD"}}
		raw, _ = json.Marshal(caps)
		err = json.Unmarshal(raw, &a)
		if protocol != "" && err == nil {
			t.Fatal("hint protocol accepted for non-emoji device")
		}
	}
}
