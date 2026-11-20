package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"device-gateway/internal/phase6"
)

func TestDebugPresentationScopedReadOnlyAndBounded(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("missing authenticated session")
	}
	session.recordRuntimePresentation(phase6.RuntimeTurn{ClientTurnID: "client-1"}, phase6.RuntimeEvent{
		Type: phase6.RuntimeEventOutput, RunID: "run-1",
		Output:       phase6.TextOutput{OutputLane: "OUTPUT_LANE_MAIN", OutputSegmentID: "segment-1", Text: "private reply"},
		Presentation: &phase6.PresentationIntent{SentenceExpression: &phase6.SentenceExpression{Intent: "INTENT_AFFIRM", ActionConstraint: "ACTION_CONSTRAINT_NOD"}},
	})
	session.recordDebugPresentation(debugPresentationEvent{Stage: "schedule_sent", RunID: "run-1", CommandID: "command-1"})
	session.recordDebugPresentation(debugPresentationEvent{Stage: "device_execution", CommandID: "command-1", State: "COMPLETED"})
	if got := session.debugPresentationSnapshot(); got[len(got)-1].RunID != "run-1" || got[len(got)-1].ClientTurnID != "client-1" {
		t.Fatal("device receipt lost the originating turn")
	}
	for i := 0; i < debugPresentationEventLimit+10; i++ {
		session.recordDebugPresentation(debugPresentationEvent{Stage: "device_execution", RunID: "run-1", CommandID: fmt.Sprintf("cmd-%d", i)})
	}
	if got := session.debugPresentationSnapshot(); len(got) != debugPresentationEventLimit || got[0].CommandID != "cmd-10" || got[len(got)-1].ClientTurnID != "client-1" {
		t.Fatalf("bounded correlated trace = %+v", got)
	}
	for _, tc := range []struct {
		path, token string
		want        int
	}{
		{"/debug/agent/presentation?session_id=" + session.ID, "bad", 401},
		{"/debug/agent/presentation", srv.config.DebugToken, 400},
		{"/debug/agent/presentation?session_id=other", srv.config.DebugToken, 409},
		{"/debug/agent/presentation?session_id=" + session.ID, srv.config.DebugToken, 200},
	} {
		r := httptest.NewRequest("GET", tc.path, nil)
		r.Header.Set("X-Debug-Token", tc.token)
		w := httptest.NewRecorder()
		srv.handleDebugPresentation(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s status=%d want=%d body=%s", tc.path, w.Code, tc.want, w.Body.String())
		}
		if tc.want == 200 {
			var body struct {
				SessionID string                   `json:"session_id"`
				Events    []debugPresentationEvent `json:"events"`
			}
			if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.SessionID != session.ID || len(body.Events) != debugPresentationEventLimit || strings.Contains(w.Body.String(), "private reply") {
				t.Fatal("scope, bound or privacy violated")
			}
		}
	}
}
