package httpapi

import (
	"bytes"
	"context"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/audio"
	"device-gateway/internal/config"
	"device-gateway/internal/kws"
	"device-gateway/internal/phase6"
	"device-gateway/internal/ws"
	"golang.org/x/net/websocket"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestQuietGatePreservesContinuousASRAndFeedsKWS(t *testing.T) {
	s := &Session{}
	q := &s.phase6Quiet
	q.active = true
	q.ready = true
	q.frames = make(chan kws.Frame, 12)
	for i := 0; i < 60; i++ {
		if out := s.routePhase6QuietPCM(bytes.Repeat([]byte{byte(i)}, 2560)); len(out) != 2560 {
			t.Fatal("quiet PCM did not reach ASR")
		}
		select {
		case <-q.frames:
		default:
		}
	}
	if len(q.remainder) != 0 {
		t.Fatal("unbounded audio remainder")
	}
}
func TestQuietFramesRepackedWithoutPaddingLiveAudio(t *testing.T) {
	s := &Session{}
	q := &s.phase6Quiet
	q.active = true
	q.ready = true
	q.frames = make(chan kws.Frame, 12)
	for i := 0; i < 4; i++ {
		s.routePhase6QuietPCM(bytes.Repeat([]byte{1}, 640))
	}
	if len(q.frames) != 1 || len((<-q.frames).PCM) != kws.FrameBytes || len(q.remainder) != 0 {
		t.Fatal("bad frame packing")
	}
}
func TestQuietASRDoesNotReplayOrDuplicateAudio(t *testing.T) {
	s := &Session{}
	if string(s.routePhase6QuietPCM([]byte(" request"))) != " request" {
		t.Fatal("lost wake audio")
	}
	if string(s.routePhase6QuietPCM([]byte("next"))) != "next" {
		t.Fatal("duplicate replay")
	}
}
func TestQuietResetInvalidatesLateKeywordsAndDropsAudio(t *testing.T) {
	s := &Session{}
	q := &s.phase6Quiet
	q.active = true
	q.epoch = 8
	q.remainder = []byte{1}
	s.resetPhase6QuietGate()
	if s.wakePhase6QuietGate(8, "late", true) {
		t.Fatal("stale hit awakened")
	}
	if len(q.remainder) != 0 || q.active {
		t.Fatal("quiet not reset")
	}
}

func TestQuietKeywordWakeForcesExactlyOneTurnIncludingNameOnly(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "http://127.0.0.1:1")
	s.voiceConversationContextID = "conversation"
	s.audioEpoch = 5
	s.phase6Quiet.active = true
	s.phase6Quiet.epoch = 7
	// Populate an existing history so this cannot pass via FIRST_WAKE_TURN.
	s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "before", Text: "before"}, nil).await(context.Background())
	if !s.wakePhase6QuietGate(7, "keyword:大圣", true) {
		t.Fatal("not awakened")
	}
	if s.audioEpoch != 5 || s.quietKWSActive() {
		t.Fatal("continuous ASR stream was rotated")
	}
	verdict, _ := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "wake", Text: "大圣"}, nil).await(context.Background())
	if !verdict.Speak || verdict.Reason != "KWS_WAKE" {
		t.Fatal(verdict)
	}
	if s.phase6TouchPending {
		t.Fatal("wake exemption not consumed")
	}
	if s.wakePhase6QuietGate(7, "duplicate", true) {
		t.Fatal("duplicate hit accepted")
	}
	if string(s.routePhase6QuietPCM([]byte(" tail"))) != " tail" {
		t.Fatal("lost entire wake utterance")
	}
}
func TestQuietTouchWakeDropsBackgroundAndForcesNextTurn(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "")
	s.voiceConversationContextID = "conversation"
	s.phase6Quiet.active = true
	if !s.wakePhase6QuietGate(0, "touch", false) {
		t.Fatal("not awakened")
	}
	if string(s.routePhase6QuietPCM([]byte("request"))) != "request" {
		t.Fatal("background replayed on touch")
	}
	if !s.phase6TouchPending {
		t.Fatal("missing next turn exemption")
	}
}

func TestQuietGateEndToEndMockKeywordKeepsASRContinuous(t *testing.T) {
	server := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		defer c.Close()
		var start map[string]any
		if websocket.JSON.Receive(c, &start) != nil {
			return
		}
		websocket.JSON.Send(c, map[string]any{"type": "ready", "protocol_version": "kws.v1", "session_id": "kws-test"})
		var pcm []byte
		if websocket.Message.Receive(c, &pcm) != nil {
			return
		}
		websocket.JSON.Send(c, map[string]any{"type": "keyword", "session_id": "kws-test", "frame_seq": 1, "detected": true, "keyword": "大圣", "event_id": "kws-test:1"})
	}))
	defer server.Close()
	s := responseTestSession(t, "fastdecide", "")
	s.server.config.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	s.server.config.Phase6Gateway.KWSURL = "ws" + strings.TrimPrefix(server.URL, "http")
	s.captureActive = true
	s.audioEpoch = 1
	s.voiceConversationContextID = "dialogue"
	s.phase6ClientTurnID = "silent"
	s.enterPhase6QuietGate(1, "silent")
	defer s.resetPhase6QuietGate()
	if !s.quietKWSActive() {
		t.Fatal("not gated")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.phase6Quiet.mu.Lock()
		ready := s.phase6Quiet.ready
		s.phase6Quiet.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("KWS never ready")
		}
		time.Sleep(time.Millisecond)
	}
	pcm := bytes.Repeat([]byte{3}, kws.FrameBytes)
	if !bytes.Equal(s.routePhase6QuietPCM(pcm), pcm) {
		t.Fatal("ASR stopped before detection")
	}
	for s.quietKWSActive() {
		if time.Now().After(deadline) {
			t.Fatal("KWS did not wake")
		}
		time.Sleep(time.Millisecond)
	}
	if got := s.routePhase6QuietPCM([]byte{4, 4}); !bytes.Equal(got, []byte{4, 4}) {
		t.Fatal("wake audio was lost")
	}
	s.agentStateMu.Lock()
	pending := s.phase6TouchPending
	reason := s.phase6WakeReason
	s.agentStateMu.Unlock()
	if !pending || reason != "KWS_WAKE" {
		t.Fatal("first turn not admitted")
	}
}

func TestQuietRealMediaEntryFeedsBothKWSAndASR(t *testing.T) {
	events := make(chan *speechidentityv1.AudioFrame, 8)
	address := startPhase6SpeechIdentityServer(t, &phase6SpeechIdentityContractFake{events: events, finalOnStop: true})
	s := responseTestSession(t, "fastdecide", "")
	s.server.config.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	s.server.config.Phase6Gateway.SpeechIdentityAddress = address
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Context = ctx
	defer s.closePhase6SpeechIdentity("test_done")
	s.mediaEpoch = 1
	s.mediaConn = &ws.Conn{}
	s.currentCodec = audio.CodecPCM16
	s.audioEpoch = 1
	s.audioAwaiting = true
	q := &s.phase6Quiet
	q.active = true
	q.ready = true
	q.frames = make(chan kws.Frame, 12)
	pcm := bytes.Repeat([]byte{1, 0}, 320)
	for i := 0; i < 4; i++ {
		s.enqueueMediaAudio(1, pcm)
	}
	select {
	case got := <-q.frames:
		if len(got.PCM) != 2560 {
			t.Fatal("bad KWS frame")
		}
	case <-time.After(time.Second):
		t.Fatal("media never reached KWS")
	}
	for i := 0; i < 4; i++ {
		select {
		case got := <-events:
			if !bytes.Equal(got.Pcm, pcm) {
				t.Fatal("ASR audio changed")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("media stopped before ASR")
		}
	}
}

func TestQuietASRKeywordFallbackKeepsOriginalText(t *testing.T) {
	for _, text := range []string{"大圣", "悟空，帮我查天气", "你好孙悟空"} {
		s := responseTestSession(t, "fastdecide", "")
		s.followupLatest.WakeWords = []string{"悟空"}
		s.voiceConversationContextID = "dialogue"
		s.audioEpoch = 5
		s.phase6Quiet.active = true
		if s.admitQuietTranscript("utterance_committed", "小周帮我拿文件") {
			t.Fatal("background admitted")
		}
		if s.admitQuietTranscript("transcript_partial", text) {
			t.Fatal("unstable partial woke")
		}
		if !s.admitQuietTranscript("utterance_committed", text) || s.quietKWSActive() {
			t.Fatal("local keyword failed")
		}
		if s.audioEpoch != 5 || s.phase6WakeReason != "ASR_KEYWORD_WAKE" {
			t.Fatal("wake lost stream or reason")
		}
		verdict, _ := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "wake", Text: text}, nil).await(context.Background())
		if !verdict.Speak || verdict.Reason != "ASR_KEYWORD_WAKE" {
			t.Fatal(verdict)
		}
		if s.phase6Response.history[0].Text != text {
			t.Fatal("wake word stripped")
		}
	}
}
