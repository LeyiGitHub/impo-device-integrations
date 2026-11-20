package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentclient"
	"device-gateway/internal/audio"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"

	"google.golang.org/grpc"
)

type ownerAudioEnrollmentTTSDataPlane struct {
	agentv1.UnimplementedAgentRuntimeDataPlaneServer
	texts chan string
}

func (s ownerAudioEnrollmentTTSDataPlane) SynthesizePrompt(
	_ context.Context,
	request *agentv1.SynthesizePromptRequest,
) (*agentv1.SynthesizePromptResponse, error) {
	s.texts <- request.GetText()
	return &agentv1.SynthesizePromptResponse{
		Pcm: make([]byte, 960), Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
	}, nil
}

func TestOwnerAudioEnrollmentWaitsForMatchingPlaybackCompletion(t *testing.T) {
	state := &ownerAudioEnrollmentState{
		sessionID: "oas-a", deliveryID: "owner_enroll_prompt_oas-a", phase: "PROMPTING",
		playback: make(chan ownerAudioEnrollmentPlayback, 2),
	}
	session := &Session{param: robot.InteractionParam{PlaybackFeedback: true}, ownerEnrollment: state}
	if !session.handleOwnerAudioEnrollmentPlayback(state.deliveryID, "started", "") {
		t.Fatal("matching playback start was not accepted")
	}
	if !session.handleOwnerAudioEnrollmentPlayback(state.deliveryID, "completed", "") {
		t.Fatal("matching playback completion was not accepted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := session.waitOwnerAudioEnrollmentPlayback(ctx, state, 10*time.Second, true); err != nil {
		t.Fatalf("wait playback: %v", err)
	}
	if session.handleOwnerAudioEnrollmentPlayback("another-delivery", "completed", "") {
		t.Fatal("stale playback completion was accepted")
	}
}

func TestOwnerAudioEnrollmentAcceptsConfirmationPlayback(t *testing.T) {
	state := &ownerAudioEnrollmentState{
		sessionID: "oas-a", deliveryID: "owner_enroll_success_oas-a", phase: "CONFIRMING",
		playback: make(chan ownerAudioEnrollmentPlayback, 1),
	}
	session := &Session{ownerEnrollment: state}
	if !session.handleOwnerAudioEnrollmentPlayback(state.deliveryID, "completed", "") {
		t.Fatal("matching confirmation completion was not accepted")
	}
}

func TestOwnerAudioEnrollmentCapturesGatewayUplinkPCM(t *testing.T) {
	state := &ownerAudioEnrollmentState{
		sessionID: "oas-a", captureID: "capture-a", phase: "PROMPTING",
		targetPCM: 8, capture: make(chan ownerAudioEnrollmentCapture, 1),
	}
	session := &Session{ownerEnrollment: state}
	session.ownerEnrollmentMode.Store(true)
	if !session.routeOwnerAudioEnrollmentPCM([]byte{9, 9, 9, 9}) {
		t.Fatal("prompt PCM was not suppressed from normal dialogue")
	}
	if len(state.capturePCM) != 0 {
		t.Fatalf("prompt echo entered enrollment sample: %v", state.capturePCM)
	}
	if !session.setOwnerAudioEnrollmentPhase(state, "CAPTURING", true) {
		t.Fatal("capture phase was not installed")
	}
	if !session.routeOwnerAudioEnrollmentPCM([]byte{1, 0, 2, 0, 3, 0}) ||
		!session.routeOwnerAudioEnrollmentPCM([]byte{4, 0, 5, 0}) {
		t.Fatal("capture PCM was not routed to enrollment")
	}
	captured, err := session.waitOwnerAudioEnrollmentCapture(context.Background(), state)
	if err != nil {
		t.Fatalf("wait enrollment capture: %v", err)
	}
	want := []byte{1, 0, 2, 0, 3, 0, 4, 0}
	if string(captured.pcm) != string(want) || captured.durationMS != 0 {
		t.Fatalf("captured PCM=%v duration=%d, want %v", captured.pcm, captured.durationMS, want)
	}
	if !session.routeOwnerAudioEnrollmentPCM([]byte{6, 0}) || len(state.capturePCM) != len(want) {
		t.Fatal("completed enrollment capture accepted trailing PCM")
	}
}

func TestOwnerAudioEnrollmentDoesNotInterceptRegisteredDialoguePCM(t *testing.T) {
	session := &Session{}
	if session.routeOwnerAudioEnrollmentPCM([]byte{1, 0}) {
		t.Fatal("normal dialogue PCM was intercepted without enrollment")
	}
}

func TestOwnerAudioEnrollmentBuildsWAVPayloadFromGatewayPCM(t *testing.T) {
	pcm := make([]byte, ownerAudioEnrollmentTargetPCMBytes(250))
	for index := range pcm {
		pcm[index] = byte(index)
	}
	payload, wavBytes, err := buildOwnerAudioEnrollmentCapturePayload("capture-a", ownerAudioEnrollmentCapture{
		pcm: pcm, durationMS: 250,
	})
	if err != nil {
		t.Fatalf("build payload: %v", err)
	}
	wav, err := base64.StdEncoding.DecodeString(payload.audioBase64)
	if err != nil {
		t.Fatalf("decode WAV base64: %v", err)
	}
	if payload.captureID != "capture-a" || payload.contentType != "audio/wav" ||
		wavBytes != len(pcm)+44 || len(wav) != wavBytes || string(wav[:4]) != "RIFF" ||
		string(wav[8:12]) != "WAVE" || string(wav[44:]) != string(pcm) {
		t.Fatalf("invalid WAV payload: id=%q type=%q wav_bytes=%d decoded=%d header=%q",
			payload.captureID, payload.contentType, wavBytes, len(wav), wav[:12])
	}
}

func TestOwnerAudioEnrollmentVoicePhaseMatchesRegistrationStep(t *testing.T) {
	tests := map[string]string{
		"PROMPTING": "OUTPUT_STREAMING", "CAPTURING": "FOLLOWUP_READY",
		"PERSISTING": "THINKING", "CONFIRMING": "OUTPUT_STREAMING", "RESUMING": "THINKING",
	}
	for enrollmentPhase, want := range tests {
		if got := ownerAudioEnrollmentVoicePhase(enrollmentPhase, "SESSION_IDLE"); got != want {
			t.Fatalf("enrollment phase %s projected %s, want %s", enrollmentPhase, got, want)
		}
	}
	if got := ownerAudioEnrollmentVoicePhase("PROMPTING", "MEDIA_RECOVERING"); got != "MEDIA_RECOVERING" {
		t.Fatalf("enrollment masked media recovery: %s", got)
	}
}

func TestOwnerAudioEnrollmentFullGatewayFlowResumesContinuousDialogue(t *testing.T) {
	texts := make(chan string, 2)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcServer := grpc.NewServer()
	agentv1.RegisterAgentRuntimeDataPlaneServer(grpcServer, ownerAudioEnrollmentTTSDataPlane{texts: texts})
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(func() {
		grpcServer.Stop()
		_ = listener.Close()
	})
	agentControl, err := agentclient.New(agentclient.Config{
		Address: listener.Addr().String(), ManagementURL: "http://127.0.0.1:1",
		WorkloadID: "device-gateway", Contract: "phoneclaw.agent.v1", RequestTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	persisted := make(chan []byte, 1)
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut ||
			r.URL.Path != "/internal/consumer/v1/devices/device_dev/owner-audio-enrollment-sessions/oas-full/capture" {
			http.NotFound(w, r)
			return
		}
		var request completeOwnerAudioEnrollmentRequestDTOForTest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode persisted capture: %v", err)
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		wav, err := base64.StdEncoding.DecodeString(request.AudioBase64)
		if err != nil || request.CaptureID != "capture_oas-full" || request.ContentType != "audio/wav" ||
			len(wav) != ownerAudioEnrollmentTargetPCMBytes(1000)+44 || string(wav[:4]) != "RIFF" {
			t.Errorf("invalid persisted capture: id=%q type=%q wav=%d err=%v",
				request.CaptureID, request.ContentType, len(wav), err)
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		persisted <- wav
		_, _ = io.WriteString(w, `{"status":"SUCCEEDED"}`)
	}))
	defer management.Close()

	cfg := testConfig()
	cfg.Phase6Gateway.SpeechIdentityHTTPURL = management.URL
	cfg.InternalToken = "test-token"
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	srv.agentControl = agentControl
	t.Cleanup(func() { _ = srv.Close() })

	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","type":"full_duplex","playback_feedback":true,"pcm_stream_playback":true,"pcm_stream_output_lane":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token, "/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	session.mu.Lock()
	session.interactionKnown = true
	session.interactionContinuous = true
	session.mu.Unlock()
	session.agentStateMu.Lock()
	session.audioEpoch = 1
	session.captureActive = true
	session.audioAwaiting = true
	session.agentStateMu.Unlock()
	session.mu.Lock()
	session.currentCodec = audio.CodecPCM16
	session.mu.Unlock()

	if !session.handleOwnerAudioEnrollmentDirective(&agentv1.OwnerAudioEnrollmentDirective{
		EnrollmentSessionId: "oas-full", PromptText: "跟我读一句话", CaptureDurationMs: 1000, AudioEpoch: 1,
	}) {
		t.Fatal("enrollment directive was not accepted")
	}
	readOwnerAudioEnrollmentPCMDelivery(t, media, "owner_enroll_prompt_oas-full")
	session.handleRobotPlayback(robot.AIUIAction{
		Action: "playback", DeliveryID: "owner_enroll_prompt_oas-full", State: "completed", ControlSessionID: session.ID,
	})
	waitForOwnerAudioEnrollmentPhase(t, session, "CAPTURING")

	pcm := make([]byte, ownerAudioEnrollmentTargetPCMBytes(1000))
	for index := 0; index < len(pcm); index += 2 {
		pcm[index] = byte(index / 2)
		pcm[index+1] = byte((index / 2) >> 8)
	}
	// Exercise the same Media-WebSocket entry point used by the physical
	// device. Enrollment has intentionally cleared audioAwaiting by this point;
	// the registration collector must still receive the frame.
	media.writeBinary(t, pcm)
	select {
	case <-persisted:
	case <-time.After(time.Second):
		t.Fatal("generated owner WAV was not persisted")
	}

	readOwnerAudioEnrollmentPCMDelivery(t, media, "owner_enroll_success_oas-full")
	session.handleRobotPlayback(robot.AIUIAction{
		Action: "playback", DeliveryID: "owner_enroll_success_oas-full", State: "completed", ControlSessionID: session.ID,
	})
	waitForOwnerAudioEnrollmentPhase(t, session, "")
	if session.ownerAudioEnrollmentActive() {
		t.Fatal("enrollment mode remained active after confirmation")
	}
	session.agentStateMu.Lock()
	audioEpoch, captureActive, audioAwaiting, audioStarted := session.audioEpoch, session.captureActive, session.audioAwaiting, session.audioStarted
	session.agentStateMu.Unlock()
	if audioEpoch != 2 || !captureActive || !audioAwaiting || audioStarted {
		t.Fatalf("normal dialogue was not rearmed: epoch=%d capture=%v awaiting=%v started=%v",
			audioEpoch, captureActive, audioAwaiting, audioStarted)
	}
	if prompt, success := <-texts, <-texts; prompt != "跟我读一句话" || success != ownerAudioEnrollmentSuccessText {
		t.Fatalf("enrollment TTS texts = %q, %q", prompt, success)
	}
}

type completeOwnerAudioEnrollmentRequestDTOForTest struct {
	CaptureID   string `json:"capture_id"`
	AudioBase64 string `json:"audio_base64"`
	ContentType string `json:"content_type"`
}

func readOwnerAudioEnrollmentPCMDelivery(t *testing.T, media *testWSClient, deliveryID string) {
	t.Helper()
	start := media.readJSON(t)
	if start["action"] != "pcm_stream" || start["event"] != "start" || start["delivery_id"] != deliveryID {
		t.Fatalf("unexpected enrollment PCM start: %+v", start)
	}
	opcode, _ := media.readFrame(t)
	if opcode != 2 {
		t.Fatalf("enrollment PCM opcode=%d, want binary", opcode)
	}
	end := media.readJSON(t)
	if end["action"] != "pcm_stream" || end["event"] != "end" || end["delivery_id"] != deliveryID {
		t.Fatalf("unexpected enrollment PCM end: %+v", end)
	}
}

func waitForOwnerAudioEnrollmentPhase(t *testing.T, session *Session, want string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		session.ownerEnrollmentMu.Lock()
		phase := ""
		if session.ownerEnrollment != nil {
			phase = session.ownerEnrollment.phase
		}
		session.ownerEnrollmentMu.Unlock()
		if phase == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("owner enrollment did not reach phase %q", want)
}

func TestOwnerAudioEnrollmentPCMUsesCorrelatedDirectStream(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"pcm_stream_output_lane":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	pcm := []byte{1, 0, 2, 0, 3, 0, 4, 0}
	if err := session.deliverOwnerAudioEnrollmentPCM(context.Background(), "owner-enroll-a", pcm, 24000, 1); err != nil {
		t.Fatalf("deliver owner enrollment PCM: %v", err)
	}
	start := media.readJSON(t)
	expectAction(t, start, "pcm_stream")
	if start["event"] != "start" || start["delivery_id"] != "owner-enroll-a" ||
		start["output_lane"] != float64(agentv1.OutputLane_OUTPUT_STATUS) {
		t.Fatalf("unexpected enrollment PCM start: %+v", start)
	}
	opcode, payload := media.readFrame(t)
	mediaEpoch, generation, chunkSeq, framedPCM := decodeTestMediaPCMEnvelope(t, payload)
	if opcode != 2 || mediaEpoch != 1 || generation != 1 || chunkSeq != 1 || string(framedPCM) != string(pcm) {
		t.Fatalf("PCM frame opcode=%d epoch=%d generation=%d chunk=%d payload=%v",
			opcode, mediaEpoch, generation, chunkSeq, framedPCM)
	}
	end := media.readJSON(t)
	expectAction(t, end, "pcm_stream")
	if end["event"] != "end" || end["stream_id"] != start["stream_id"] ||
		end["delivery_id"] != "owner-enroll-a" || end["final_sentence"] != true {
		t.Fatalf("unexpected enrollment PCM end: %+v", end)
	}
}

func TestOwnerAudioEnrollmentSuccessResumesDialogueWithoutFinish(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := NewServer(testConfig(), observability.New(io.Discard))
	state := &ownerAudioEnrollmentState{sessionID: "oas-a", captureID: "capture-a", phase: "RESUMING"}
	session := &Session{
		Context: ctx, ID: "control-a", server: server, ownerEnrollment: state,
		audioEpoch: 4, retiredAudioEpoch: 3, captureActive: true,
		interactionKnown: true, interactionContinuous: true,
	}
	session.ownerEnrollmentMode.Store(true)
	session.finishOwnerAudioEnrollment(state, "succeeded", "completed")
	if session.ownerEnrollment != nil || session.ownerAudioEnrollmentActive() {
		t.Fatal("enrollment mode was not cleared")
	}
	if session.audioEpoch != 5 || !session.captureActive || !session.audioAwaiting || session.audioStarted {
		t.Fatalf("dialogue state epoch=%d capture=%v awaiting=%v started=%v",
			session.audioEpoch, session.captureActive, session.audioAwaiting, session.audioStarted)
	}
}

func TestOwnerAudioEnrollmentPhaseDoesNotRewriteMainDialogueState(t *testing.T) {
	state := &ownerAudioEnrollmentState{
		sessionID: "oas-a", phase: "PROMPTING", targetPCM: 8,
		capture: make(chan ownerAudioEnrollmentCapture, 1),
	}
	session := &Session{
		ownerEnrollment: state, captureActive: true, audioAwaiting: false, audioStarted: false,
	}
	if !session.setOwnerAudioEnrollmentPhase(state, "CAPTURING", true) {
		t.Fatal("capture phase was not installed")
	}
	if !session.captureActive || session.audioAwaiting || session.audioStarted {
		t.Fatalf("main dialogue state was rewritten: capture=%v awaiting=%v started=%v",
			session.captureActive, session.audioAwaiting, session.audioStarted)
	}
}

func TestOwnerAudioEnrollmentRejectsPlaybackFromAnotherControlSession(t *testing.T) {
	state := &ownerAudioEnrollmentState{
		sessionID: "oas-a", deliveryID: "owner_enroll_prompt_oas-a", phase: "PROMPTING",
		playback: make(chan ownerAudioEnrollmentPlayback, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "control-current", server: NewServer(testConfig(), observability.New(io.Discard)),
		param: robot.InteractionParam{PlaybackFeedback: true}, ownerEnrollment: state,
	}
	session.handleRobotPlayback(robot.AIUIAction{
		Action: "playback", DeliveryID: state.deliveryID, State: "completed", ControlSessionID: "control-retired",
	})
	select {
	case observation := <-state.playback:
		t.Fatalf("stale observation was accepted: %#v", observation)
	default:
	}
}

func TestSupersededOwnerAudioEnrollmentCannotMutateCurrentCaptureState(t *testing.T) {
	current := &ownerAudioEnrollmentState{sessionID: "oas-current", phase: "PROMPTING"}
	stale := &ownerAudioEnrollmentState{sessionID: "oas-stale", phase: "PROMPTING"}
	session := &Session{ownerEnrollment: current}
	if session.setOwnerAudioEnrollmentPhase(stale, "CAPTURING", true) {
		t.Fatal("superseded enrollment was allowed to change phase")
	}
	if current.phase != "PROMPTING" || session.captureActive {
		t.Fatalf("current state was corrupted: phase=%q capture_active=%v", current.phase, session.captureActive)
	}
}

func TestOwnerAudioEnrollmentCaptureCompletionIsSubmitted(t *testing.T) {
	posted := make(chan struct{}, 1)
	speechIdentity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(internalTokenHeader) != "test-token" {
			t.Errorf("internal token = %q", r.Header.Get(internalTokenHeader))
		}
		if r.Method != http.MethodPut || r.URL.Path != "/internal/consumer/v1/devices/device-a/owner-audio-enrollment-sessions/oas-a/capture" {
			http.NotFound(w, r)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if body["capture_id"] != "capture-a" || body["audio_base64"] != "d2F2" || body["content_type"] != "audio/wav" {
			t.Errorf("body = %#v", body)
		}
		posted <- struct{}{}
		_, _ = io.WriteString(w, `{"status":"SUCCEEDED"}`)
	}))
	defer speechIdentity.Close()
	cfg := testConfig()
	cfg.Phase6Gateway.SpeechIdentityHTTPURL = speechIdentity.URL
	cfg.InternalToken = "test-token"
	gateway := NewServer(cfg, observability.New(io.Discard))
	err := gateway.submitOwnerAudioEnrollmentCapture(context.Background(), "device-a", "oas-a", ownerAudioEnrollmentCapturePayload{
		captureID: "capture-a", audioBase64: "d2F2", contentType: "audio/wav",
	})
	if err != nil {
		t.Fatalf("submit capture: %v", err)
	}
	<-posted
}

func TestTranscriptEvidencePreservesSpeakerIdentityForFastDecide(t *testing.T) {
	input := &agentv1.ASRResult{
		UtteranceId: "utterance-1", QualityStatus: "ACCEPTED", SpeakerSummary: agentv1.SpeakerRole_SPEAKER_ROLE_NON_OWNER,
		SpeakerIdentityReason:   "SPEAKER_IDENTITY_OK",
		SpeakerIdentitySegments: []*agentv1.SpeakerIdentitySegment{{StartTimeMs: 20, EndTimeMs: 900, ClusterId: "3d:4", Role: agentv1.SpeakerRole_SPEAKER_ROLE_NON_OWNER, Text: "旁边的人在聊天"}},
	}
	evidence := transcriptEvidence(input, "fallback", "")
	if evidence.GetSpeakerSummary() != agentv1.SpeakerRole_SPEAKER_ROLE_NON_OWNER || evidence.GetSpeakerIdentityReason() != "SPEAKER_IDENTITY_OK" || len(evidence.GetSpeakerIdentitySegments()) != 1 || evidence.GetSpeakerIdentitySegments()[0].GetClusterId() != "3d:4" || evidence.GetSpeakerIdentitySegments()[0].GetText() != "旁边的人在聊天" {
		t.Fatalf("evidence = %#v", evidence)
	}
	input.SpeakerIdentitySegments[0].ClusterId = "mutated"
	if evidence.GetSpeakerIdentitySegments()[0].GetClusterId() != "3d:4" {
		t.Fatal("speaker identity segments were not cloned")
	}
}
