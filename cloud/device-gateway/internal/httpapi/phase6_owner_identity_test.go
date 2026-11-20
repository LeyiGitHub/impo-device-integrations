package httpapi

import (
	"context"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPhase6IdentitySidecarSnapshotAndFences(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "")
	s.server.config.Phase6Gateway.SpeakerIdentityEnabled = true
	stream := &phase6SpeechIdentityStream{audioEpoch: 3, streamID: "s"}
	s.phase6Speech = stream
	event := &speechidentityv1.RecognizeEvent{UtteranceId: "u", Revision: 1, Text: "你接着说", SpeakerIdentityReason: "SPEAKER_IDENTITY_PENDING"}
	input := &phase6FinalASRInput{AudioEpoch: 3, SpeechIdentityFinal: event}
	if got := s.phase6ResolvedResponseSpeaker(input); got != "主人" {
		t.Fatal(got)
	}
	resolved := &speechidentityv1.RecognizeEvent{UtteranceId: "u", Revision: 1, Text: event.Text, SpeakerSummary: "NON_OWNER", SpeakerIdentityReason: "SPEAKER_COMPARE_OK"}
	s.recordPhase6SpeakerIdentity(stream, resolved)
	if got := s.phase6ResolvedResponseSpeaker(input); got != "非主人" {
		t.Fatal(got)
	}
	input.AudioEpoch = 4
	if got := s.phase6ResolvedResponseSpeaker(input); got != "主人" {
		t.Fatal("cross-epoch evidence", got)
	}
	input.AudioEpoch = 3
	event.Revision = 2
	if got := s.phase6ResolvedResponseSpeaker(input); got != "主人" {
		t.Fatal("cross-revision evidence", got)
	}
	// A superseded stream cannot publish evidence into its replacement.
	s.phase6Speech = &phase6SpeechIdentityStream{audioEpoch: 4, streamID: "new"}
	resolved.Revision = 2
	s.recordPhase6SpeakerIdentity(stream, resolved)
	if stream.identityResults[phase6IdentityKey(resolved)] != nil {
		t.Fatal("stale publication")
	}
}
func TestPhase6IdentityMajorityMatchesV1(t *testing.T) {
	e := &speechidentityv1.RecognizeEvent{Text: "1234567890", SpeakerSummary: "NON_OWNER", SpeakerIdentitySegments: []*speechidentityv1.SpeakerIdentitySegment{
		{StartTimeMs: 0, EndTimeMs: 400, SpeakerRole: speechidentityv1.SpeakerRole_SPEAKER_ROLE_NON_OWNER},
		{StartTimeMs: 400, EndTimeMs: 1000, SpeakerRole: speechidentityv1.SpeakerRole_SPEAKER_ROLE_UNKNOWN},
	}}
	if got := phase6AggregateIdentity(e); got != "UNKNOWN" {
		t.Fatal(got)
	}
	e.SpeakerIdentitySegments[0].EndTimeMs = 700
	e.SpeakerIdentitySegments[1].StartTimeMs = 700
	if got := phase6AggregateIdentity(e); got != "NON_OWNER" {
		t.Fatal(got)
	}
}
func TestPhase6OwnerPreflightDoesNotEnrollOnFailure(t *testing.T) {
	for _, status := range []int{503, 401} {
		hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"status":"MISSING"}`)
		}))
		s := responseTestSession(t, "fastdecide", "")
		s.Context = context.Background()
		s.audioEpoch = 1
		s.server.config.Phase6Gateway.SpeakerIdentityEnabled = true
		s.server.config.Phase6Gateway.SpeechIdentityHTTPURL = hs.URL
		if err := s.preparePhase6OwnerIdentity(1); err == nil {
			t.Fatal("accepted failed lookup")
		}
		if s.ownerEnrollmentMode.Load() {
			t.Fatal("enrolled on lookup failure")
		}
		hs.Close()
	}
}

func TestPhase6OwnerPromptUsesSpeechSynthesis(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "")
	s.server.config.Phase6Gateway.SpeechSynthesisAddress = startPhase6SynthesisServer(t, &phase6SynthesisContractFake{})
	result, err := s.synthesizePhase6OwnerPrompt(context.Background(), "请朗读一句话", "owner-test")
	if err != nil || len(result.GetPcm()) == 0 || result.GetSampleRateHz() == 0 {
		t.Fatalf("prompt err=%v result=%v", err, result)
	}
}
