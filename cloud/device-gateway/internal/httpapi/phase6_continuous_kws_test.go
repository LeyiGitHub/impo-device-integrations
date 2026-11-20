package httpapi

import (
	"context"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/kws"
	"device-gateway/internal/phase6"
	"encoding/json"
	"fmt"
	"golang.org/x/net/websocket"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func setupContinuousKWSTest(s *Session) {
	s.captureActive = true
	s.audioEpoch = 7
	q := &s.phase6Quiet
	q.running = true
	q.ready = true
	q.detectorGeneration = 1
	q.detectorAudioEpoch = 7
	q.frameEnds = map[uint64]int64{}
}
func TestContinuousKWSAudioOwnership(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "")
	setupContinuousKWSTest(s)
	s.phase6Quiet.frameEnds[1] = 2560
	s.handlePhase6KWSHit(1, 0, kws.Event{FrameSeq: 1, Keyword: "悟空"})
	first := s.bindPhase6KWSTurn("first", 2560)
	if !phase6KWSMatched(first) {
		t.Fatal("early keyword lost before ASR final")
	}
	if s.bindPhase6KWSTurn("first", 5120) != first {
		t.Fatal("recall lost same-turn KWS grant")
	}
	second := s.bindPhase6KWSTurn("second", 7680)
	if phase6KWSMatched(second) {
		t.Fatal("previous grant leaked into next turn")
	}
	s.phase6Quiet.frameEnds[2] = 5120
	s.handlePhase6KWSHit(1, 0, kws.Event{FrameSeq: 2, Keyword: "悟空"})
	if phase6KWSMatched(second) {
		t.Fatal("late old audio granted new turn")
	}
	s.phase6Quiet.frameEnds[3] = 7680
	s.captureActive = false
	s.handlePhase6KWSHit(1, 0, kws.Event{FrameSeq: 3, Keyword: "悟空"})
	if phase6KWSMatched(second) {
		t.Fatal("sleep accepted a late hit")
	}
	s.captureActive = true
	s.phase6Quiet.frameEnds[4] = 7680
	s.handlePhase6KWSHit(0, 0, kws.Event{FrameSeq: 4, Keyword: "悟空"})
	if phase6KWSMatched(second) {
		t.Fatal("old connection granted turn")
	}
}

func TestContinuousKWSWinsPendingFastDecideWithoutWaiting(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		fmt.Fprint(w, `{"decision":"SILENT"}`)
	}))
	defer func() { once.Do(func() { close(release) }); hs.Close() }()
	s := responseTestSession(t, "fastdecide", hs.URL)
	s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "warm", Text: "你好"}, nil).await(context.Background())
	setupContinuousKWSTest(s)
	input := &phase6FinalASRInput{AudioEpoch: 7, KWSAudioEnd: 2560}
	f := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "current", Text: "你每天做些什么"}, input)
	<-entered
	s.phase6Quiet.mu.Lock()
	s.phase6Quiet.frameEnds[1] = 2560
	s.phase6Quiet.mu.Unlock()
	s.handlePhase6KWSHit(1, 0, kws.Event{FrameSeq: 1, Keyword: "悟空"})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	v, err := f.await(ctx)
	once.Do(func() { close(release) })
	if err != nil || !v.Speak || v.Reason != "KWS_WAKE" {
		t.Fatalf("KWS did not win: %+v %v", v, err)
	}
	<-f.done
	v, err = f.await(ctx)
	if err != nil || !v.Speak {
		t.Fatal("late FastDecide overwrote KWS")
	}
}

func TestFastDecideNoKWSWaitAndAllUserHistoryOwner(t *testing.T) {
	requests := make(chan []phase6ResponseTurn, 1)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Turns []phase6ResponseTurn `json:"turns"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		requests <- body.Turns
		fmt.Fprint(w, `{"decision":"SILENT"}`)
	}))
	defer hs.Close()
	s := responseTestSession(t, "fastdecide", hs.URL)
	s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "warm", Text: "之前的问题"}, nil).await(context.Background())
	s.phase6Response.history[0].Speaker = "非主人"
	s.phase6Response.history = append(s.phase6Response.history, phase6ResponseTurn{key: "assistant:warm", Speaker: "孙悟空", Text: "之前的回复"})
	setupContinuousKWSTest(s)
	f := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "current", Text: "你每天做什么"}, &phase6FinalASRInput{AudioEpoch: 7, KWSAudioEnd: 2560, SpeechIdentityFinal: &speechidentityv1.RecognizeEvent{SpeakerSummary: "NON_OWNER"}})
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	v, err := f.await(ctx)
	if err != nil || v.Speak {
		t.Fatalf("waited for KWS or ignored SILENT: %+v %v", v, err)
	}
	turns := <-requests
	if len(turns) != 3 || turns[0].Speaker != "主人" || turns[1].Speaker != "孙悟空" || turns[2].Speaker != "主人" {
		t.Fatalf("wrong role normalization: %+v", turns)
	}
}

func TestContinuousKWSLateSilentReplaysOriginalOnce(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}}}, time.Second)
	setupContinuousKWSTest(s)
	s.server.config.Phase6Gateway.RequestTimeout = 5 * time.Second
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	c := &recallCoordinator{session: s, calls: make(chan phase6FinalASRInput, 5), cancels: make(chan string, 5)}
	s.phase6 = c
	defer func() {
		s.agentStateMu.Lock()
		if s.phase6Recall != nil && s.phase6Recall.cancel != nil {
			s.phase6Recall.cancel()
		}
		s.agentStateMu.Unlock()
	}()
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	s.phase6Quiet.totalBytes = 2560
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "1", Text: "你今天去哪里", Revision: 1, ShouldSubmit: true})
	first := receivePhase6SemanticEOUCall(t, c.calls)
	s.bindPhase6KWSTurn(first.ClientTurnID, 2560)
	s.finishPhase6Turn(first)
	s.phase6Quiet.active = true
	s.armPhase6SilentRecall(first.ClientTurnID, time.Now().Add(-2*time.Second))
	s.settlePhase6SilentKWS(first.ClientTurnID)
	s.phase6Quiet.mu.Lock()
	s.phase6Quiet.frameEnds[1] = 2560
	s.phase6Quiet.mu.Unlock()
	s.handlePhase6KWSHit(1, 0, kws.Event{FrameSeq: 1, Keyword: "悟空"})
	second := receivePhase6SemanticEOUCall(t, c.calls)
	if second.Text != first.Text || second.ClientTurnID == first.ClientTurnID || second.EOUReason != "kws_late_silent_recall" {
		t.Fatalf("invalid replay: %+v", second)
	}
	s.phase6Quiet.mu.Lock()
	ticket := s.phase6Quiet.ticket
	s.phase6Quiet.mu.Unlock()
	s.resumePhase6SilentKWS(ticket)
	select {
	case <-c.calls:
		t.Fatal("duplicate replay")
	case <-time.After(30 * time.Millisecond):
	}
	s.agentStateMu.Lock()
	root := s.phase6Recall.rootClientTurnID
	s.agentStateMu.Unlock()
	if root != first.ClientTurnID {
		t.Fatal("replay appended a new logical history turn")
	}
}

func TestContinuousKWSNormalAudioAndQuietShareConnection(t *testing.T) {
	var connects atomic.Int32
	hs := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		connects.Add(1)
		defer c.Close()
		var start any
		if websocket.JSON.Receive(c, &start) != nil {
			return
		}
		websocket.JSON.Send(c, map[string]any{"type": "ready", "session_id": "continuous", "protocol_version": "kws.v1"})
		for i := 1; ; i++ {
			var pcm []byte
			if websocket.Message.Receive(c, &pcm) != nil {
				return
			}
			websocket.JSON.Send(c, map[string]any{"type": "keyword", "session_id": "continuous", "frame_seq": i, "detected": true, "keyword": "大圣", "event_id": fmt.Sprintf("continuous:%d", i)})
		}
	}))
	defer hs.Close()
	s := responseTestSession(t, "fastdecide", "")
	s.server.config.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	s.server.config.Phase6Gateway.KWSURL = "ws" + strings.TrimPrefix(hs.URL, "http")
	s.captureActive = true
	s.audioEpoch = 7
	defer s.resetPhase6QuietGate()
	pcm := make([]byte, kws.FrameBytes)
	s.routePhase6QuietPCM(pcm) // Starts detection; ASR alone receives pre-ready audio.
	wait := func(check func() bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for !check() {
			if time.Now().After(deadline) {
				t.Fatal("condition timed out")
			}
			time.Sleep(time.Millisecond)
		}
	}
	wait(func() bool {
		s.phase6Quiet.mu.Lock()
		defer s.phase6Quiet.mu.Unlock()
		return s.phase6Quiet.ready
	})
	s.routePhase6QuietPCM(pcm)
	wait(func() bool {
		s.phase6Quiet.mu.Lock()
		defer s.phase6Quiet.mu.Unlock()
		return len(s.phase6Quiet.pendingHits) == 1
	})
	ticket := s.bindPhase6KWSTurn("first", int64(2*len(pcm)))
	if !phase6KWSMatched(ticket) {
		t.Fatal("normal dialogue audio missed KWS")
	}
	s.enterPhase6QuietGate(7, "")
	s.routePhase6QuietPCM(pcm)
	wait(func() bool { return !s.quietKWSActive() })
	if connects.Load() != 1 {
		t.Fatal("quiet transition opened a second connection")
	}
	s.phase6Quiet.mu.Lock()
	running := s.phase6Quiet.running
	s.phase6Quiet.mu.Unlock()
	if !running {
		t.Fatal("wake stopped continuous detector")
	}
}
