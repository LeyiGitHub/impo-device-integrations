package robot

import (
	"encoding/json"
	"testing"
)

func TestDirectEmojiAdvertisementWhitelistAndDuplicates(t *testing.T) {
	caps := PresentationCapabilities{SchemaVersion: SemanticCapabilitiesVersion, DeviceBootID: "boot", CapabilityRevision: EmojiPerformanceCapabilityRevision, CoordinationProtocol: "multimodal.v1", SegmentIdentity: true, UnifiedCancel: true, MaxCuesPerPlan: 2}
	for _, kind := range []string{"all", "unknown", "intent", "state", "duplicate", "old_revision"} {
		t.Run(kind, func(t *testing.T) {
			c := caps
			var tokens []string
			for emoji := range DirectEmojiMeanings {
				tokens = append(tokens, emoji)
			}
			switch kind {
			case "unknown":
				tokens = []string{"💥"}
			case "intent":
				tokens = []string{"AFFIRM"}
			case "state":
				tokens = []string{"😴"}
			case "duplicate":
				tokens = []string{"🎉", "🎉"}
			case "old_revision":
				c.CapabilityRevision = ExtendedIntentCapabilityRevision
			}
			c.SemanticTokens = map[string][]string{"MOTION": tokens}
			raw, _ := json.Marshal(c)
			var ad PresentationAdvertisement
			err := json.Unmarshal(raw, &ad)
			if (err == nil) != (kind == "all") {
				t.Fatal(kind, err)
			}
		})
	}
}

func TestLocalEmojiAdvertisementContainsNoDeviceList(t *testing.T) {
	caps := PresentationCapabilities{SchemaVersion: SemanticCapabilitiesVersion, DeviceBootID: "boot",
		CapabilityRevision: LocalEmojiCapabilityRevision, CoordinationProtocol: "multimodal.v1",
		SegmentIdentity: true, UnifiedCancel: true, MaxCuesPerPlan: 2,
		SemanticTokens: map[string][]string{}}
	raw, _ := json.Marshal(caps)
	var ad PresentationAdvertisement
	if err := json.Unmarshal(raw, &ad); err != nil {
		t.Fatal(err)
	}
	snapshot, ok := ad.Snapshot()
	if !ok || !snapshot.ExpressiveIntents() || len(snapshot.SemanticTokens["MOTION"]) != 0 {
		t.Fatal(snapshot)
	}
	caps.SemanticTokens["MOTION"] = []string{"🎉"}
	raw, _ = json.Marshal(caps)
	if err := json.Unmarshal(raw, &ad); err == nil {
		t.Fatal("v2 must not persist a per-device emoji list")
	}
	for _, revision := range []string{EmojiPerformanceCapabilityRevision, ExtendedIntentCapabilityRevision} {
		caps.CapabilityRevision, caps.SemanticTokens = revision, map[string][]string{}
		raw, _ = json.Marshal(caps)
		if err := json.Unmarshal(raw, &ad); err == nil {
			t.Fatal("empty vocabulary is only valid for local emoji v2", revision)
		}
	}
}
