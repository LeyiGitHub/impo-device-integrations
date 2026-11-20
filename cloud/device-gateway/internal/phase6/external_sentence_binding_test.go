package phase6

import "testing"

func TestExternalColdBindingDoesNotRelaxCanonicalCaptureValidation(t *testing.T) {
	r, identity, _ := sentenceBindingFixture(t)
	r.AudioEpoch, identity.AudioEpoch = 0, 0
	if _, err := NewSentenceAudioBinding(r, identity, SentenceExpression{}); err == nil {
		t.Fatal("canonical sentence accepted a zero capture epoch")
	}
	b, err := NewExternalSentenceAudioBinding(r, identity)
	if err != nil || b.AudioEpoch != 0 || b.DevicePlaybackGeneration == 0 {
		t.Fatal("external audio-only declaration invented capture")
	}
	if b.Validate() == nil {
		t.Fatal("external declaration became canonical dispatch authority")
	}
	runtime := RuntimeTurn{Text: "连接成功", TextSHA256: stableHash("连接成功"), AudioEpoch: 0, InputRevision: 1, ConnectionEpoch: 1}
	if runtime.ValidateFinalOnly() == nil {
		t.Fatal("canonical ASR accepted a zero capture epoch")
	}
	r.ScreenExpression = "not-plain-output"
	if _, err := NewExternalSentenceAudioBinding(r, identity); err == nil {
		t.Fatal("external binding authorized canonical presentation")
	}
}
