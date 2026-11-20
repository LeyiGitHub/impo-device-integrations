package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/voicecoord"
	"device-gateway/internal/ws"
)

func TestDebugInputModeAuthAndStrictTarget(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	srv.config.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	s := srv.latestActiveSession()
	call := func(method, path, body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-Debug-Token", token)
		w := httptest.NewRecorder()
		srv.handleDebugInputMode(w, r)
		return w
	}
	payload := fmt.Sprintf(`{"session_id":%q,"enabled":true}`, s.ID)
	if w := call("POST", "/", payload, "wrong"); w.Code != 401 {
		t.Fatalf("unauthorized: %d", w.Code)
	}
	for _, body := range []string{`{"enabled":true}`, `{"session_id":"unknown","enabled":true}`, fmt.Sprintf(`{"session_id":%q}`, s.ID), payload + `{}`, fmt.Sprintf(`{"session_id":%q,"enabled":true,"device_id":"other"}`, s.ID)} {
		if w := call("POST", "/", body, srv.config.DebugToken); w.Code < 400 {
			t.Fatalf("accepted invalid selector: %s", body)
		}
	}
	for i := 0; i < 2; i++ {
		w := call("POST", "/", payload, srv.config.DebugToken)
		if w.Code != 200 || !s.debugVoiceBlocked() {
			t.Fatalf("enable: %d %s", w.Code, w.Body.String())
		}
	}
	w := call("GET", "/?session_id="+s.ID, "", srv.config.DebugToken)
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["enabled"] != true || result["device_id"] != s.DeviceID || result["hardware_microphone_muted"] != false {
		t.Fatal(result)
	}
	w = call("POST", "/", strings.Replace(payload, "true", "false", 1), srv.config.DebugToken)
	if w.Code != 200 || s.debugVoiceBlocked() {
		t.Fatal("disable failed")
	}
}

func TestDebugInputModeDropsVoiceKeepsTextAndResumes(t *testing.T) {
	s, calls := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	t.Cleanup(s.cancel)
	s.setDebugTextOnly(true)
	before := s.server.audioFramesSeen.Load()
	s.handleBinary(make([]byte, 320))
	s.mediaMu.Lock()
	s.mediaEpoch = 1
	s.mediaConn = &ws.Conn{}
	s.mediaMu.Unlock()
	s.enqueueMediaAudio(1, make([]byte, 320))
	s.handlePCM("pcm", 320, make([]byte, 320))
	s.observePCM("pcm", 320, make([]byte, 320))
	if s.server.audioFramesSeen.Load() != before {
		t.Fatal("filtered voice was decoded")
	}
	input := phase6FinalASRInput{ClientTurnID: "voice", Text: "噪声", AudioEpoch: 7, Revision: 1}
	s.queuePhase6SemanticEOU(input)
	s.processPhase6FinalASR(context.Background(), input)
	select {
	case <-calls:
		t.Fatal("voice reached coordinator")
	default:
	}
	turn, err := s.startDebugAgentTurn("请只说十五")
	if err != nil || turn == "" {
		t.Fatalf("text rejected: %s %v", turn, err)
	}
	select {
	case got := <-calls:
		if got.ClientTurnID != turn || got.Text != "请只说十五" {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("text blocked with voice")
	}
	s.setDebugTextOnly(false)
	input.ClientTurnID = "restored-voice"
	s.processPhase6FinalASR(context.Background(), input)
	select {
	case got := <-calls:
		if got.ClientTurnID != input.ClientTurnID {
			t.Fatal(got)
		}
	default:
		t.Fatal("voice not restored")
	}
}

func TestDebugInputModeFencesDelayedSidecarsAndIsSessionLocal(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	other, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	t.Cleanup(s.cancel)
	t.Cleanup(other.cancel)
	s.agentStateMu.Lock()
	s.easyTurnV2WindowID = 8
	s.agentStateMu.Unlock()
	s.audioVADMu.Lock()
	s.audioVADWindowID = 9
	s.audioVADMu.Unlock()
	s.setDebugTextOnly(true)
	if other.debugVoiceBlocked() {
		t.Fatal("another device was affected")
	}
	for _, enabled := range []bool{true, false} {
		s.setDebugTextOnly(enabled)
		s.observeAudioVAD(audioVADObservation{WindowID: 9, IsSpeech: true})
		s.handleEasyTurnV2Decision(8, easyTurnV2WireEvent{Type: "interrupt", ShouldInterrupt: true})
		s.audioVADMu.Lock()
		accepted := s.audioVADLatest.IsSpeech
		s.audioVADMu.Unlock()
		if accepted {
			t.Fatal("old VAD was reused")
		}
		s.agentStateMu.Lock()
		interrupted := s.easyTurnV2BargeInWindowID == 8
		s.agentStateMu.Unlock()
		if interrupted {
			t.Fatal("old interruption was reused")
		}
	}
	if s.debugInputGeneration.Load() != 2 {
		t.Fatal("idempotent set rotated generation")
	}
}

func TestDebugInputModeProductionUnavailable(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.server.config.Environment = "prod"
	w := httptest.NewRecorder()
	s.server.handleDebugInputMode(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}

func TestDebugTextOnlyDoesNotProjectCapture(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	t.Cleanup(s.cancel)
	s.agentStateMu.Lock()
	s.captureActive, s.audioAwaiting, s.audioStarted = true, true, true
	s.agentStateMu.Unlock()
	s.setDebugTextOnly(true)
	if s.voiceStateProjectionData()["capture_active"] != false {
		t.Fatal("text mode projected capture")
	}
	s.setDebugTextOnly(false)
	if s.voiceStateProjectionData()["capture_active"] != false {
		t.Fatal("disable reactivated old capture")
	}
}

func TestDebugAgentExitStrictAndPreservesTextMode(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	srv.config.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	s := srv.latestActiveSession()
	s.setDebugTextOnly(true)
	call := func(body, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("X-Debug-Token", token)
		w := httptest.NewRecorder()
		srv.handleDebugAgentExit(w, r)
		return w
	}
	payload := fmt.Sprintf(`{"session_id":%q}`, s.ID)
	if call(payload, "wrong").Code != 401 {
		t.Fatal("missing auth")
	}
	for _, body := range []string{`{}`, `{"session_id":"unknown"}`, payload + `{}`, fmt.Sprintf(`{"session_id":%q,"device_id":"other"}`, s.ID)} {
		if call(body, srv.config.DebugToken).Code < 400 {
			t.Fatal("accepted invalid target")
		}
	}
	s.agentStateMu.Lock()
	s.debugTurnPending = true
	s.debugTurnID = "reserved"
	s.agentTurnID = "reserved"
	s.agentStateMu.Unlock()
	for i := 0; i < 2; i++ {
		if w := call(payload, srv.config.DebugToken); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	if !s.debugVoiceBlocked() || s.coordinatorSnapshot().SessionState != voicecoord.SessionEnded {
		t.Fatal("exit lost input mode or failed to end")
	}
	s.agentStateMu.Lock()
	suppressed := s.phase6SupersededClientTurns["reserved"]
	pending := s.debugTurnPending
	s.agentStateMu.Unlock()
	if suppressed != "CONVERSATION_ENDED" || pending {
		t.Fatal("queued text not fenced")
	}
}

func TestDebugTextAdmissionReservationReleasedOnFailure(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	t.Cleanup(s.cancel)
	entered, release := make(chan struct{}), make(chan struct{})
	s.phase6 = &voiceBudgetCoordinator{process: func(ctx context.Context, _ phase6FinalASRInput) error {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return errors.New("test failure")
	}}
	if _, err := s.startDebugAgentTurn("first"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("not started")
	}
	if _, err := s.startDebugAgentTurn("second"); !errors.Is(err, errDebugAgentTurnBusy) {
		t.Fatalf("concurrent request not rejected: %v", err)
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		s.agentStateMu.Lock()
		pending := s.debugTurnPending
		s.agentStateMu.Unlock()
		if !pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("failed turn left console busy")
		}
		time.Sleep(time.Millisecond)
	}
}
