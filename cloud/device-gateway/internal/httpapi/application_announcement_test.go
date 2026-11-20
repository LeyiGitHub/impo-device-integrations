package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
)

func TestApplicationAnnouncementRequiresInternalIdentityAndLiveDevice(t *testing.T) {
	cfg := testConfig()
	cfg.InternalToken = "application-internal-secret"
	server := NewServer(cfg, observability.New(io.Discard))
	handler := server.Routes()
	body := `{"event_id":"event-1","activity_id":"sample","activity_session_id":"session-1","tenant_id":"tenant-1","product_id":"product-1","device_id":"device-1","instruction":"这是可信象棋事件，请自然说一句。"}`
	for _, tc := range []struct {
		token string
		want  int
	}{{"", http.StatusUnauthorized}, {"wrong", http.StatusUnauthorized}, {"application-internal-secret", http.StatusServiceUnavailable}} {
		request := httptest.NewRequest(http.MethodPost, "/internal/gateway/v1/application-announcements", strings.NewReader(body))
		request.Header.Set("X-Internal-Token", tc.token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Fatalf("token=%q status=%d body=%s", tc.token, response.Code, response.Body.String())
		}
	}
}

func TestApplicationAnnouncementBusyUsesCanonicalTurnState(t *testing.T) {
	cfg := testConfig()
	cfg.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	server := NewServer(cfg, observability.New(io.Discard))
	session := &Session{server: server, agentRunID: "legacy-run-id"}
	if session.applicationAnnouncementBusy() {
		t.Fatal("stale legacy run ID must not block a canonical application announcement")
	}
	session.phase6TurnInFlight = true
	if !session.applicationAnnouncementBusy() {
		t.Fatal("active canonical turn must block application announcement")
	}
	session.phase6TurnInFlight = false
	server.config.Phase6Gateway.Mode = config.Phase6GatewayModeDisabled
	if !session.applicationAnnouncementBusy() {
		t.Fatal("active legacy run must block application announcement")
	}
}

func TestApplicationAnnouncementUsesCurrentNonRetiredAudioEpoch(t *testing.T) {
	s := &Session{audioEpoch: 7, retiredAudioEpoch: 6}
	epoch, err := s.applicationAnnouncementAudioEpoch()
	if err != nil || epoch != 7 {
		t.Fatalf("epoch=%d err=%v", epoch, err)
	}
	if _, err := s.phase6PhysicalPlaybackTTS(phase6.PlaybackRequest{AudioEpoch: 1}); err == nil {
		t.Fatal("retired event audio must not be accepted and silently discarded")
	}
	s.retiredAudioEpoch = 7
	if _, err := s.applicationAnnouncementAudioEpoch(); err == nil {
		t.Fatal("standby must not be bypassed with a synthetic audio epoch")
	}
}

func TestApplicationAnnouncementPlaybackFeedbackCorrelatesDelivery(t *testing.T) {
	feedback := make(chan ownerAudioEnrollmentPlayback, 1)
	server := NewServer(testConfig(), observability.New(io.Discard))
	session := &Session{server: server, applicationPlayback: map[string]applicationPlaybackReceipt{"move-event": {feedback: feedback, key: "move-key", digest: "move-digest"}}}
	if session.handleApplicationAnnouncementPlayback("different-event", "completed", "") {
		t.Fatal("unrelated playback must not complete announcement")
	}
	if !session.handleApplicationAnnouncementPlayback("move-event", "completed", "") {
		t.Fatal("announcement feedback was not matched")
	}
	select {
	case observation := <-feedback:
		if observation.state != "completed" {
			t.Fatalf("unexpected state %q", observation.state)
		}
	default:
		t.Fatal("matched playback feedback was not delivered")
	}
	if got := server.applicationAnnouncements["move-key"]; got != "move-digest" {
		t.Fatalf("completed playback receipt not recorded: %q", got)
	}
}

func TestApplicationAnnouncementStartedPreventsReplay(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	feedback := make(chan ownerAudioEnrollmentPlayback, 1)
	session := &Session{server: server, applicationPlayback: map[string]applicationPlaybackReceipt{"move-event": {feedback: feedback, key: "move-key", digest: "move-digest"}}}
	if !session.handleApplicationAnnouncementPlayback("move-event", "started", "") {
		t.Fatal("started feedback was not matched")
	}
	if got := server.applicationAnnouncements["move-key"]; got != "move-digest" {
		t.Fatalf("started playback must prevent replay: %q", got)
	}
}

func TestApplicationEventUsesCanonicalEventModalityWithoutSpeechEvidence(t *testing.T) {
	turn := phase6.RuntimeTurn{
		FinalTurnID: "final-event", ConversationID: "conversation", ClientTurnID: "event-turn",
		RequestID: "request", TraceID: "trace", TenantID: "tenant", SubjectID: "subject",
		DeviceID: "device", SessionID: "session", RunID: "run", TurnID: "turn",
		Text: "trusted chess event", TextSHA256: phase6TextHash("trusted chess event"), InputSHA256: phase6TextHash("trusted chess event"),
		Modality: phase6.RuntimeInputModalityEvent, AudioEpoch: 1, InputRevision: 1,
		IdempotencyKey: "event-key", ConnectionEpoch: 1, SurfaceID: "surface",
	}
	command, err := phase6GatewayTurnCommand(turn, "gateway", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	wire := command.GetTurn()
	if wire.GetModality().String() != "INPUT_MODALITY_EVENT" || wire.GetSpeech() != nil {
		t.Fatalf("application event wire contract = modality %s speech %#v", wire.GetModality(), wire.GetSpeech())
	}
}

func TestApplicationEventRunAcceptedAtQueueBoundary(t *testing.T) {
	result := phase6.ProcessResult{
		SurfaceRevision:   7,
		AgentTerminals:    []phase6.TerminalRecord{{Status: phase6.TerminalStatusCompleted}},
		TTSTerminals:      []phase6.TerminalRecord{{Status: phase6.TerminalStatusCompleted}},
		PlaybackTerminals: []phase6.TerminalRecord{{Status: phase6.TerminalStatusAccepted}},
	}
	if !applicationEventRunAccepted(result) {
		t.Fatal("accepted playback queue must acknowledge the application event")
	}
	result.PlaybackTerminals[0].Status = phase6.TerminalStatusCompleted
	if !applicationEventRunAccepted(result) {
		t.Fatal("completed playback must acknowledge the application event")
	}
}

func TestApplicationEventRunAcceptedForDurableIdempotentReplay(t *testing.T) {
	result := phase6.ProcessResult{
		SurfaceRevision: 8,
		AgentTerminals:  []phase6.TerminalRecord{{Status: phase6.TerminalStatusCompleted}},
	}
	if !applicationEventRunAccepted(result) {
		t.Fatal("durable idempotent replay must acknowledge the already processed event")
	}
	result.DeliveryErrors = []string{"playback rejected"}
	if applicationEventRunAccepted(result) {
		t.Fatal("delivery errors must fail acknowledgement")
	}
}

func TestApplicationEventRunAcceptedRequiresCompletedAgent(t *testing.T) {
	result := phase6.ProcessResult{
		SurfaceRevision:   9,
		AgentTerminals:    []phase6.TerminalRecord{{Status: phase6.TerminalStatusFailed}},
		TTSTerminals:      []phase6.TerminalRecord{{Status: phase6.TerminalStatusCompleted}},
		PlaybackTerminals: []phase6.TerminalRecord{{Status: phase6.TerminalStatusAccepted}},
	}
	if applicationEventRunAccepted(result) {
		t.Fatal("failed Agent run must not acknowledge the application event")
	}
}
