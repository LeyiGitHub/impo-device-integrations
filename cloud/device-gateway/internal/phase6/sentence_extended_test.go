package phase6

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/robot"
)

func TestExtendedIntentFreezeAndReceiptRoundTrip(t *testing.T) {
	base, old := sentenceDeviceFixture(t)
	for _, intent := range []string{"THANK", "COMFORT", "CELEBRATE", "LISTEN", "THINK"} {
		for _, revision := range []string{robot.ExpressiveIntentCapabilityRevision, robot.ExtendedIntentCapabilityRevision} {
			b, d := base.Binding, base.Device
			b.Expression.Intent, b.Expression.ActionConstraint = "INTENT_"+intent, "ACTION_CONSTRAINT_UNSPECIFIED"
			d.CapabilityRevision = revision
			ad := robot.PresentationAdvertisement(strings.Replace(string(old), robot.ExpressiveIntentCapabilityRevision, revision, 1))
			ad = robot.PresentationAdvertisement(strings.Replace(string(ad), `"GREET",`, `"GREET","THANK","COMFORT","CELEBRATE","LISTEN","THINK",`, 1))
			f, err := FreezeSentenceCommand(b, d, ad, time.UnixMilli(base.FrozenUnixMS))
			allowed := revision == robot.ExtendedIntentCapabilityRevision && intent != "LISTEN" && intent != "THINK"
			if !allowed {
				if err == nil {
					t.Fatalf("unauthorized %s/%s", revision, intent)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			if f.Advertisement == "" {
				t.Fatal("extended frozen catalog was not retained")
			}
			if err := f.validate(); err != nil {
				t.Fatal(err)
			}
			var schedule SentenceDeviceSchedule
			if json.Unmarshal([]byte(f.Payload), &schedule) != nil || schedule.Cues[0].SemanticToken != intent || schedule.Cues[0].Anchor != "AUDIO_STARTED" {
				t.Fatal(f.Payload)
			}
			receipt, _ := json.Marshal(executionFor(f, true))
			if _, err := DecodeSentenceExecution(receipt); err != nil {
				t.Fatal(err)
			}
			missing := robot.PresentationAdvertisement(strings.Replace(string(ad), `"`+intent+`",`, "", 1))
			if _, err := FreezeSentenceCommand(b, d, missing, time.UnixMilli(base.FrozenUnixMS)); err == nil {
				t.Fatal("missing token accepted")
			}
		}
	}
	if err := base.validate(); err != nil {
		t.Fatalf("old frozen record changed: %v", err)
	}
}
