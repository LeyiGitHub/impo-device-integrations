package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "device-gateway/api/gen/canonical/common/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/attention"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
)

func TestPhase6FastDecideEncodesMissingAliasesAsEmptyArray(t *testing.T) {
	requests := make(chan json.RawMessage, 1)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			TargetAliases json.RawMessage `json:"target_aliases"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode Fast Decide request: %v", err)
		}
		requests <- payload.TargetAliases
		fmt.Fprint(w, `{"decision":"SPEAK","should_speak":true}`)
	}))
	defer hs.Close()

	s := responseTestSession(t, "fastdecide", hs.URL)
	s.followupLatest.ResponseDecisionTargetAliases = nil
	// The first wake turn is intentionally exempt from Fast Decide.
	if _, err := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "first", Text: "你好"}, nil).await(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "second", Text: "继续"}, nil).await(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := string(<-requests); got != "[]" {
		t.Fatalf("target_aliases = %s, want []", got)
	}
}

func TestPhase6FastDecideCarriesPreviousChoiceForFiller(t *testing.T) {
	requests := make(chan struct {
		choice string
		text   string
	}, 2)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Choice string `json:"choice"`
			Turns  []struct {
				Text string `json:"text"`
			} `json:"turns"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode Fast Decide request: %v", err)
		}
		text := ""
		if len(payload.Turns) > 0 {
			text = payload.Turns[len(payload.Turns)-1].Text
		}
		requests <- struct {
			choice string
			text   string
		}{payload.Choice, text}
		fmt.Fprint(w, `{"decision":"SILENT","should_speak":false}`)
	}))
	defer hs.Close()

	s := responseTestSession(t, "fastdecide", hs.URL)
	// The first turn uses the existing first-turn bypass and therefore does not
	// establish a FastDecide choice.
	if _, err := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "first", Text: "你好"}, nil).await(context.Background()); err != nil {
		t.Fatal(err)
	}
	prior, err := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "prior", Text: "小周帮我开个窗"}, nil).await(context.Background())
	if err != nil || prior.Speak {
		t.Fatalf("prior verdict: %+v %v", prior, err)
	}
	filler, err := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "filler", Text: "哦，嗯……"}, nil).await(context.Background())
	if err != nil || filler.Speak {
		t.Fatalf("filler verdict: %+v %v", filler, err)
	}

	firstRequest := <-requests
	secondRequest := <-requests
	if firstRequest.choice != "" || firstRequest.text != "小周帮我开个窗" {
		t.Fatalf("prior request: %+v", firstRequest)
	}
	if secondRequest.choice != "SILENT" || secondRequest.text != "哦，嗯……" {
		t.Fatalf("filler request: %+v", secondRequest)
	}
}

func responseTestSession(t *testing.T, provider, endpoint string) *Session {
	t.Helper()
	cfg := testConfig()
	cfg.Phase6Gateway.ResponseProvider = provider
	cfg.Phase6Gateway.FastDecideEndpoint = endpoint
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{})
	t.Cleanup(func() { server.Close() })
	return &Session{Context: context.Background(), ID: "session", DeviceID: "device", server: server, followupLatest: followupWindowConfig{ResponseDecisionTargetSpeaker: "孙悟空", ResponseDecisionTargetAliases: []string{"大圣"}}}
}
func TestPhase6ResponseHistoryBypassAndSilent(t *testing.T) {
	var calls atomic.Int32
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"decision":"SILENT","should_speak":false}`)
	}))
	defer httpServer.Close()
	s := responseTestSession(t, "fastdecide", httpServer.URL)
	for i := 0; i < 40; i++ {
		turn := phase6.RuntimeTurn{ClientTurnID: fmt.Sprint(i), Text: "小周帮我开个窗"}
		f := s.beginPhase6ResponseDecision(context.Background(), turn, nil)
		v, err := f.await(context.Background())
		if err != nil || v.Speak != (i == 0) {
			t.Fatalf("turn %d: %+v %v", i, v, err)
		}
		if s.beginPhase6ResponseDecision(context.Background(), turn, nil) != f {
			t.Fatal("duplicate decision")
		}
	}
	if calls.Load() != 39 || len(s.phase6Response.history) != 16 {
		t.Fatalf("calls=%d history=%d", calls.Load(), len(s.phase6Response.history))
	}
	v, _ := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "alias", Text: "大圣，你在吗"}, nil).await(context.Background())
	if !v.Speak || v.Reason != "WAKE_ALIAS_MATCH" || calls.Load() != 39 {
		t.Fatalf("alias %+v", v)
	}
	s.voiceConversationContextID = "new-wake"
	v, _ = s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "new", Text: "讲故事"}, nil).await(context.Background())
	if !v.Speak || v.Reason != "FIRST_WAKE_TURN" {
		t.Fatal(v)
	}
}
func TestPhase6SAAUnavailableNeverCallsFastDecide(t *testing.T) {
	var calls atomic.Int32
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer hs.Close()
	s := responseTestSession(t, "saa", hs.URL)
	for i := 0; i < 1000; i++ {
		v, err := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: fmt.Sprint(i), Text: "完整正文"}, nil).await(context.Background())
		if err != nil || !v.Speak {
			t.Fatalf("%+v %v", v, err)
		}
	}
	if calls.Load() != 0 || len(s.phase6Response.calls) > 128 {
		t.Fatal("provider leak or unbounded cache")
	}
}
func TestPhase6FastDecideFailOpen(t *testing.T) {
	for _, body := range []string{`{}`, `broken`, `{"decision":"SILENT","should_speak":true}`, `{"decision":"SPEAK"}`} {
		hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
		speak, _ := phase6CallFastDecide(context.Background(), hs.URL, []byte(`{}`))
		hs.Close()
		if !speak {
			t.Fatal(body)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	speak, _ := phase6CallFastDecide(ctx, "http://127.0.0.1:1", nil)
	if !speak {
		t.Fatal("failure must fail open")
	}
}
func TestPhase6AttentionRangeMergesOnlySameStream(t *testing.T) {
	manager := attention.New(attention.Config{})
	a := phase6FinalASRInput{Attention: manager, AttentionKey: attention.Key{StreamID: "one"}, AudioStartMS: 10, AudioEndMS: 500}
	b := a
	b.AudioStartMS = 600
	b.AudioEndMS = 1000
	mergePhase6AttentionRange(a, &b)
	if b.AudioStartMS != 10 || b.AudioEndMS != 1000 {
		t.Fatal(b)
	}
	b.AttentionKey.StreamID = "two"
	mergePhase6AttentionRange(a, &b)
	if b.Attention != nil {
		t.Fatal("cross-stream evidence")
	}
}

type responseRuntimeFake struct {
	phase6RuntimeContractFake
	cancelled chan *gatewayv1.CancelRuntimeTurnRequest
	reject    bool
}

func (f *responseRuntimeFake) OpenRuntimeTurn(stream gatewayv1.GatewayRuntimeService_OpenRuntimeTurnServer) error {
	command, err := stream.Recv()
	if err != nil {
		return err
	}
	return stream.Send(&gatewayv1.GatewayRuntimeEvent{Context: &commonv1.RequestContext{RunId: "canonical-run", TurnId: command.GetTurn().GetFinalTurnId()}, Body: &gatewayv1.GatewayRuntimeEvent_RuntimeAccepted{RuntimeAccepted: &gatewayv1.RuntimeAccepted{RunId: "canonical-run", TurnId: command.GetTurn().GetFinalTurnId(), Generation: 7}}})
}
func (f *responseRuntimeFake) CancelRuntimeTurn(ctx context.Context, r *gatewayv1.CancelRuntimeTurnRequest) (*commonv1.Ack, error) {
	f.cancelled <- r
	return &commonv1.Ack{Accepted: !f.reject}, nil
}
func TestPhase6ResponseSilentCancelsCanonicalRunWithoutOutput(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprint(reject), func(t *testing.T) {
			f := &responseRuntimeFake{cancelled: make(chan *gatewayv1.CancelRuntimeTurnRequest, 1), reject: reject}
			address := startPhase6GatewayRuntimeServer(t, f)
			hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"decision":"SILENT"}`) }))
			defer hs.Close()
			s := responseTestSession(t, "fastdecide", hs.URL)
			s.server.config.AgentRuntime.Address = address
			// First wake is intentionally exempt.
			s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "first", Text: "hello"}, nil).await(context.Background())
			turn := phase6.RuntimeTurn{SessionID: s.ID, ClientTurnID: "second", FinalTurnID: "final", RunID: "provisional", TurnID: "final", Text: "小周开窗", TextSHA256: phase6TextHash("小周开窗"), AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1}
			port := phase6CanonicalRuntimePort{session: s, surfaces: phase6.NewMemoryStore()}
			var terminals, outputs int
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := port.RunFinalTurn(ctx, turn, func(e phase6.RuntimeEvent) error {
				if e.Type == phase6.RuntimeEventOutput {
					outputs++
				}
				if e.AgentTerminal != nil {
					terminals++
					if e.AgentTerminal.Status != phase6.TerminalStatusCancelled {
						t.Fatal(e.AgentTerminal)
					}
				}
				return nil
			})
			if (err != nil) != reject || outputs != 0 || (!reject && terminals != 1) {
				t.Fatalf("err=%v outputs=%d terminals=%d", err, outputs, terminals)
			}
			select {
			case r := <-f.cancelled:
				if r.RunId != "canonical-run" || r.ExpectedGeneration != 7 {
					t.Fatal(r)
				}
			default:
				t.Fatal("not cancelled")
			}
			if !reject {
				// The next question captures the previous silent Run for cleanup.
				// It must not cancel Runtime's already-advanced generation again.
				if err := port.CancelRuntimeTurn(ctx, phase6.CancelRequest{Scope: phase6.Scope{RunID: "canonical-run"}, RuntimeGeneration: 7, ReasonCode: "new_input"}); err != nil {
					t.Fatal(err)
				}
				select {
				case r := <-f.cancelled:
					t.Fatalf("silent Run cancelled twice: %v", r)
				default:
				}
			}
		})
	}
}

func TestPhase6QuietControlUsesFastDecideAndSharedWakeBypass(t *testing.T) {
	var calls atomic.Int32
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "闭嘴") {
			t.Error("stop context missing from FastDecide history")
		}
		fmt.Fprint(w, `{"decision":"SILENT","should_speak":false}`)
	}))
	defer httpServer.Close()
	s := responseTestSession(t, "fastdecide", httpServer.URL)
	s.recordPhase6QuietControl("闭嘴", "stop")
	decide := func(id, text string) phase6ResponseVerdict {
		v, err := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: id, Text: text}, nil).await(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := decide("ordinary", "我们出去吧"); v.Speak || v.Reason != "FAST_DECIDE_OK" {
		t.Fatalf("ordinary %+v", v)
	}
	if v := decide("name", "大圣"); !v.Speak || v.Reason != "WAKE_ALIAS_MATCH" {
		t.Fatalf("name %+v", v)
	}
	s.phase6TouchPending = true
	s.phase6TouchContext = s.ID
	if v := decide("touch", "继续"); !v.Speak || v.Reason != "TOUCH_ATTENTION" {
		t.Fatalf("touch %+v", v)
	}
	if v := decide("after-touch", "旁人聊天"); v.Speak {
		t.Fatalf("touch exemption persisted: %+v", v)
	}
	if calls.Load() != 2 {
		t.Fatalf("FastDecide calls=%d", calls.Load())
	}
}

func TestPhase6FastDecideResponseTracePreservesProviderBody(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		reason string
	}{
		{200, `{"decision":"SILENT","should_speak":false,"decision_source":"model_score","total_ms":42}`, "FAST_DECIDE_OK"},
		{503, `{"error":"unavailable"}`, "FAST_DECIDE_HTTP_ERROR"},
		{200, `invalid-json`, "FAST_DECIDE_INVALID_RESPONSE"},
	} {
		t.Run(fmt.Sprint(tc.status, tc.reason), func(t *testing.T) {
			hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer hs.Close()
			calls := 0
			phase6CallFastDecide(context.Background(), hs.URL, []byte(`{}`), func(status int, body []byte, reason string) {
				calls++
				if status != tc.status || string(body) != tc.body || reason != tc.reason {
					t.Fatalf("response trace: status=%d body=%s reason=%s", status, body, reason)
				}
			})
			if calls != 1 {
				t.Fatalf("trace count=%d", calls)
			}
		})
	}
}

func TestFastDecideRecallRechecksFullTextAndDeduplicatesRevision(t *testing.T) {
	var texts []string
	var histories [][]phase6ResponseTurn
	var mu sync.Mutex
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Turns []phase6ResponseTurn `json:"turns"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		texts = append(texts, body.Turns[len(body.Turns)-1].Text)
		histories = append(histories, body.Turns)
		mu.Unlock()
		fmt.Fprint(w, `{"decision":"SILENT"}`)
	}))
	defer hs.Close()
	s := responseTestSession(t, "fastdecide", hs.URL)
	s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "warm", Text: "你好"}, nil).await(context.Background())
	old := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "root", Text: "没有没有"}, nil)
	old.await(context.Background())
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "new", rootClientTurnID: "root"}
	turn := phase6.RuntimeTurn{ClientTurnID: "new", Text: "没有没有，悟空你继续说。"}
	// Avoid alias bypass: the actual address in a later fragment is still model input.
	s.followupLatest = followupWindowConfig{}
	next := s.beginPhase6ResponseDecision(context.Background(), turn, nil)
	next.await(context.Background())
	if next == old {
		t.Fatal("old decision reused")
	}
	if s.beginPhase6ResponseDecision(context.Background(), turn, nil) != next {
		t.Fatal("duplicate requested again")
	}
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "same", rootClientTurnID: "root"}
	turn.ClientTurnID = "same"
	if s.beginPhase6ResponseDecision(context.Background(), turn, nil) != next {
		t.Fatal("same recalled text not reused")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(histories) != 2 || len(histories[1]) != 2 || histories[1][0].Text != "你好" {
		t.Fatalf("recall duplicated history: %+v", histories)
	}
	if len(texts) != 2 || texts[1] != turn.Text {
		t.Fatalf("requests=%v", texts)
	}
}

func TestFastDecideLateOriginalCannotReplaceRecalledVerdict(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Turns []phase6ResponseTurn `json:"turns"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if body.Turns[len(body.Turns)-1].Text == "半句" {
			close(started)
			<-release
			fmt.Fprint(w, `{"decision":"SPEAK"}`)
			return
		}
		fmt.Fprint(w, `{"decision":"SILENT"}`)
	}))
	defer hs.Close()
	var releaseOnce sync.Once
	releaseOld := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseOld()
	s := responseTestSession(t, "fastdecide", hs.URL)
	s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "warm", Text: "你好"}, nil).await(context.Background())
	old := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "root", Text: "半句"}, nil)
	<-started
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "new", rootClientTurnID: "root"}
	next := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "new", Text: "半句补成完整话"}, nil)
	v, err := next.await(context.Background())
	if err != nil || v.Speak || next == old {
		t.Fatalf("new=%+v %v", v, err)
	}
	releaseOld()
	if oldVerdict, err := old.await(context.Background()); err != nil || !oldVerdict.Speak {
		t.Fatalf("old=%+v err=%v", oldVerdict, err)
	}
	// Late completion writes only its own future; root points at the new revision.
	s.phase6Response.mu.Lock()
	latest := s.phase6Response.calls["root"]
	s.phase6Response.mu.Unlock()
	if latest != next {
		t.Fatal("root still owns old request")
	}
}

func TestFastDecideRecallRetainsExplicitWakeGrant(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "http://127.0.0.1:1")
	s.voiceConversationContextID = "dialogue"
	s.phase6TouchPending = true
	s.phase6TouchContext = "dialogue"
	s.phase6WakeReason = "KWS_WAKE"
	old := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "root", Text: "大圣"}, nil)
	old.await(context.Background())
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "new", rootClientTurnID: "root"}
	next := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "new", Text: "大圣，帮我查天气"}, nil)
	v, err := next.await(context.Background())
	if err != nil || !v.Speak || v.Reason != "KWS_WAKE" {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestLS26UplinkResponseDecisionFallbackIsTargetOnly(t *testing.T) {
	for _, provider := range []string{"", "disabled"} {
		for _, tc := range []struct {
			name            string
			enabled, target bool
		}{{"enabled_target", true, true}, {"disabled_target", false, true}, {"other_device", true, false}} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				s := responseTestSession(t, provider, "http://127.0.0.1:1")
				s.server.ls26UplinkRobot = "target"
				s.server.config.LS26UplinkEnabled = tc.enabled
				s.RobotDeviceID = "other"
				if tc.target {
					s.RobotDeviceID = "target"
				}
				turn := phase6.RuntimeTurn{ClientTurnID: "first", Text: "你好"}
				future := s.beginPhase6ResponseDecision(t.Context(), turn, nil)
				if (future != nil) != (tc.enabled && tc.target) {
					t.Fatal("incorrect decision scope")
				}
				if future != nil {
					if _, err := future.await(t.Context()); err != nil {
						t.Fatal(err)
					}
					s.appendPhase6ResponseAssistant(turn, "收到")
					s.phase6Response.mu.Lock()
					n := len(s.phase6Response.history)
					s.phase6Response.mu.Unlock()
					if n != 2 {
						t.Fatal("effective decision lost assistant history", n)
					}
				}
				if s.server.config.Phase6Gateway.ResponseProvider != provider || s.phase6ResponseDecisionConfig().FastDecideEndpoint != "http://127.0.0.1:1" {
					t.Fatal("shared configuration mutated")
				}
			})
		}
	}
	s := responseTestSession(t, "saa", "http://127.0.0.1:1")
	s.server.ls26UplinkRobot = "target"
	s.RobotDeviceID = "target"
	s.server.config.LS26UplinkEnabled = true
	if s.phase6ResponseDecisionConfig().ResponseProvider != "saa" {
		t.Fatal("explicit provider replaced")
	}
}

func TestLS26UplinkResponseDecisionFallbackPreservesExplicitWake(t *testing.T) {
	var calls atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); http.Error(w, "unavailable", 503) }))
	defer h.Close()
	s, _ := wakeQuestionSession(t)
	s.server.config.Phase6Gateway.ResponseProvider = "disabled"
	s.server.config.Phase6Gateway.FastDecideEndpoint = h.URL
	s.server.ls26UplinkRobot = "target"
	s.RobotDeviceID = "target"
	s.server.config.LS26UplinkEnabled = true
	future := s.beginPhase6ResponseDecision(t.Context(), phase6.RuntimeTurn{ClientTurnID: "question", Text: "产品有哪些", ConnectionEpoch: 2}, &phase6FinalASRInput{ExplicitWakeAdmitted: true})
	if future == nil {
		t.Fatal("target decision missing")
	}
	verdict, err := future.await(t.Context())
	if err != nil || verdict.Reason != "DEVICE_WAKE_COMMAND" || !uplinkVerdictAdmitted(verdict) || calls.Load() != 0 {
		t.Fatal(verdict, err, calls.Load())
	}
}

func TestLS26UplinkResponseDecisionFallbackEndpointFailureRejectsAdmission(t *testing.T) {
	var calls atomic.Int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); http.Error(w, "unavailable", 503) }))
	defer h.Close()
	s := responseTestSession(t, "disabled", h.URL)
	s.server.ls26UplinkRobot = "target"
	s.RobotDeviceID = "target"
	s.server.config.LS26UplinkEnabled = true
	if _, err := s.beginPhase6ResponseDecision(t.Context(), phase6.RuntimeTurn{ClientTurnID: "first", Text: "你好"}, nil).await(t.Context()); err != nil {
		t.Fatal(err)
	}
	verdict, err := s.beginPhase6ResponseDecision(t.Context(), phase6.RuntimeTurn{ClientTurnID: "second", Text: "这是普通文本"}, nil).await(t.Context())
	if err != nil || verdict.Reason != "FAST_DECIDE_HTTP_ERROR" || uplinkVerdictAdmitted(verdict) || calls.Load() != 1 {
		t.Fatal(verdict, err, calls.Load())
	}
}
