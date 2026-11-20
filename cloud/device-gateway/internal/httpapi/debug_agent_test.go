package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/phase6"
)

type recordingDebugPhase6Coordinator struct {
	inputs chan phase6FinalASRInput
}

func TestDebugInterruptRequiresExplicitAuthenticatedSession(t *testing.T) {
	srv, _ := newTestHTTPServer(t)
	for _, tc := range []struct {
		body, token string
		want        int
	}{
		{`{"text":"next"}`, srv.config.DebugToken, 400},
		{`{"text":"next","session_id":"other"}`, "wrong", 401},
		{`{"text":"next","session_id":"other","device_id":"spoof"}`, srv.config.DebugToken, 400},
		{`{"text":"next","session_id":"other"}{}`, srv.config.DebugToken, 400},
	} {
		r := httptest.NewRequest("POST", "/debug/agent/interrupt", strings.NewReader(tc.body))
		r.Header.Set("X-Debug-Token", tc.token)
		w := httptest.NewRecorder()
		srv.handleDebugAgentInterrupt(w, r)
		if w.Code != tc.want {
			t.Fatalf("status=%d want=%d", w.Code, tc.want)
		}
	}
}

func TestDebugRetirementReleasesAdmissionAndLateCleanupKeepsNewOwner(t *testing.T) {
	for _, reason := range []string{"USER_BARGE_IN", "CONVERSATION_ENDED"} {
		t.Run(reason, func(t *testing.T) {
			s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
			t.Cleanup(s.cancel)
			entered := make(chan phase6FinalASRInput, 2)
			releaseOld, releaseNew := make(chan struct{}), make(chan struct{})
			defer close(releaseNew)
			s.phase6 = &voiceBudgetCoordinator{process: func(_ context.Context, input phase6FinalASRInput) error {
				entered <- input
				if input.Text == "old" {
					<-releaseOld
				} else {
					<-releaseNew
				}
				return errors.New("test completion")
			}}
			old, err := s.startDebugAgentTurn("old")
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("old not admitted")
			}
			s.phase6AdmissionMu.Lock()
			s.retireDebugTextOwner(reason)
			s.phase6AdmissionMu.Unlock()
			newID, err := s.startDebugAgentTurn("new")
			if err != nil {
				t.Fatalf("replacement blocked: %v", err)
			}
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("new not admitted")
			}
			close(releaseOld)
			// Let obsolete completion run after the replacement owns admission.
			time.Sleep(30 * time.Millisecond)
			s.agentStateMu.Lock()
			ok := s.debugTurnPending && s.debugTurnID == newID && s.phase6TurnInFlight && s.phase6ClientTurnID == newID && s.phase6SupersededClientTurns[old] == reason
			s.agentStateMu.Unlock()
			if !ok {
				t.Fatal("obsolete completion released/replaced current ownership")
			}
			if _, err := s.startDebugAgentTurn("third"); !errors.Is(err, errDebugAgentTurnBusy) {
				t.Fatal("normal send bypassed reservation")
			}
		})
	}
}

func TestDebugInterruptReplacesPendingTurnWithoutEndingConversation(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	srv.config.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	s := srv.latestActiveSession()
	coordinator := &recordingDebugPhase6Coordinator{inputs: make(chan phase6FinalASRInput, 1)}
	s.phase6 = coordinator
	s.setDebugTextOnly(true)
	s.agentStateMu.Lock()
	s.debugTurnID, s.debugTurnPending = "queued-old", true
	s.agentStateMu.Unlock()
	r := httptest.NewRequest("POST", "/debug/agent/interrupt", strings.NewReader(fmt.Sprintf(`{"session_id":%q,"text":"只回答十五"}`, s.ID)))
	r.Header.Set("X-Debug-Token", srv.config.DebugToken)
	w := httptest.NewRecorder()
	srv.handleDebugAgentInterrupt(w, r)
	if w.Code != 202 {
		t.Fatal(w.Body.String())
	}
	select {
	case input := <-coordinator.inputs:
		if input.Text != "只回答十五" {
			t.Fatal("replacement text changed")
		}
	case <-time.After(time.Second):
		t.Fatal("replacement not admitted")
	}
	s.agentStateMu.Lock()
	reason := s.phase6SupersededClientTurns["queued-old"]
	s.agentStateMu.Unlock()
	if reason != "USER_BARGE_IN" || !s.debugVoiceBlocked() {
		t.Fatal("lost supersession fence or text-only mode")
	}
}

func (c *recordingDebugPhase6Coordinator) ProcessFinalASR(_ context.Context, input phase6FinalASRInput) (phase6.ProcessResult, error) {
	c.inputs <- input
	return phase6.ProcessResult{}, nil
}

func (*recordingDebugPhase6Coordinator) CancelActive(context.Context, string) ([]phase6.TerminalRecord, error) {
	return nil, nil
}

func TestDebugAgentTurnUsesActiveDeviceAgentSession(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	agent := newCallbackAgentRuntime()
	srv.agent = agent
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	select {
	case <-agent.opened:
	case <-time.After(time.Second):
		t.Fatal("Agent Runtime stream was not attached")
	}

	request, err := http.NewRequest(
		http.MethodPost,
		httpServer.URL+"/debug/agent/turn",
		strings.NewReader(`{"text":"把小猫耳朵换成兔子耳朵"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Debug-Token", srv.config.DebugToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusAccepted)
	}

	select {
	case turn := <-agent.turns:
		if turn.Text != "把小猫耳朵换成兔子耳朵" {
			t.Fatalf("turn text = %q", turn.Text)
		}
	case <-time.After(time.Second):
		t.Fatal("exact debug text was not sent to Agent Runtime")
	}
}

func TestDebugAgentTurnUsesPhase6CoordinatorAfterCutover(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	srv.config.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("active Gateway session is missing")
	}
	coordinator := &recordingDebugPhase6Coordinator{inputs: make(chan phase6FinalASRInput, 1)}
	session.phase6 = coordinator

	request, err := http.NewRequest(
		http.MethodPost,
		httpServer.URL+"/debug/agent/turn",
		strings.NewReader(`{"text":"请逐句介绍杭州"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Debug-Token", srv.config.DebugToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusAccepted)
	}

	select {
	case input := <-coordinator.inputs:
		if input.Text != "请逐句介绍杭州" || input.AudioEpoch <= 0 || input.Revision == 0 {
			t.Fatalf("Phase 6 input = %#v", input)
		}
		if input.EOUReason != "debug_text_final" || input.ClientTurnID == "" || input.UtteranceID == "" {
			t.Fatalf("Phase 6 correlation is incomplete: %#v", input)
		}
	case <-time.After(time.Second):
		t.Fatal("debug text was not submitted to the Phase 6 coordinator")
	}
}
