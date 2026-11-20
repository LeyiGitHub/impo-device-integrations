package ls26control

import (
	"encoding/json"
	"testing"
)

func TestVoiceZeroCaptureRoundTripPreservesVolumeWireShape(t *testing.T) {
	o := Operation{Request: Request{ToolName: "speaker.say", AudioEpoch: 0}, Speech: &Speech{AudioEpoch: 0}}
	raw, err := json.Marshal(o)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil || string(fields["audio_epoch"]) != "0" {
		t.Fatal("cold operation omitted zero capture evidence")
	}
	var reloaded Operation
	if json.Unmarshal(raw, &reloaded) != nil || reloaded.AudioEpoch != 0 || reloaded.Speech == nil || reloaded.Speech.AudioEpoch != 0 {
		t.Fatal("cold persisted evidence changed on reload")
	}
	o.Speech = nil
	o.ToolName = "ls.get_device_info"
	raw, _ = json.Marshal(o)
	fields = nil
	_ = json.Unmarshal(raw, &fields)
	if _, found := fields["audio_epoch"]; found {
		t.Fatal("volume-only wire schema changed")
	}
}
