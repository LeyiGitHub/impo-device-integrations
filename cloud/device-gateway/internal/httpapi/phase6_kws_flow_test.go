package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/kws"
	"golang.org/x/net/websocket"
)

func TestKWSHandshakeDoesNotQueueOrCancelAndPreservesASR(t *testing.T) {
	s := &Session{}
	q := &s.phase6Quiet
	q.running = true
	q.frames = make(chan kws.Frame, 12)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	q.connectionCancel = cancel
	pcm := bytes.Repeat([]byte{1}, kws.FrameBytes)
	for i := 0; i < 30; i++ {
		if !bytes.Equal(s.routePhase6QuietPCM(pcm), pcm) {
			t.Fatal("ASR audio changed during handshake")
		}
	}
	if ctx.Err() != nil {
		t.Fatal("handshake canceled by microphone audio")
	}
	if len(q.frames) != 0 || len(q.remainder) != 0 {
		t.Fatal("queued stale audio before ready")
	}
	if q.totalBytes != int64(30*len(pcm)) {
		t.Fatal("ASR/KWS audio ownership watermark lost")
	}
}

func waitKWS(t *testing.T, s *Session, check func(*phase6QuietGate) bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		s.phase6Quiet.mu.Lock()
		ok := check(&s.phase6Quiet)
		s.phase6Quiet.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("KWS condition timed out")
}

func TestKWSSlowHandshakeAndReconnectKeepLiveAudioAndWake(t *testing.T) {
	var connects atomic.Int32
	arrived := make(chan byte, 4)
	hs := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		defer c.Close()
		id := connects.Add(1)
		var start any
		if websocket.JSON.Receive(c, &start) != nil {
			return
		}
		if id == 1 {
			time.Sleep(1200 * time.Millisecond)
		}
		sid := fmt.Sprintf("connection-%d", id)
		if websocket.JSON.Send(c, map[string]any{"type": "ready", "protocol_version": "kws.v1", "session_id": sid}) != nil {
			return
		}
		var pcm []byte
		if websocket.Message.Receive(c, &pcm) != nil {
			return
		}
		arrived <- pcm[0]
		if id == 1 {
			return
		} // A real socket close must reconnect with fresh audio.
		websocket.JSON.Send(c, map[string]any{"type": "keyword", "session_id": sid, "frame_seq": 1, "detected": true, "keyword": "悟空", "event_id": sid + ":1"})
		websocket.Message.Receive(c, &pcm)
	}))
	defer hs.Close()
	s := responseTestSession(t, "fastdecide", "")
	s.server.config.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	s.server.config.Phase6Gateway.KWSURL = "ws" + strings.TrimPrefix(hs.URL, "http")
	s.followupLatest.WakeWords = []string{"悟空"}
	s.captureActive = true
	s.audioEpoch = 7
	defer s.resetPhase6QuietGate()
	s.routePhase6QuietPCM(bytes.Repeat([]byte{1}, kws.FrameBytes))
	// Real-time capture continues through a handshake longer than the old queue capacity.
	for i := 0; i < 14; i++ {
		pcm := bytes.Repeat([]byte{1}, kws.FrameBytes)
		if !bytes.Equal(s.routePhase6QuietPCM(pcm), pcm) {
			t.Fatal("ASR interrupted")
		}
		time.Sleep(kws.FrameInterval)
	}
	waitKWS(t, s, func(q *phase6QuietGate) bool { return q.ready })
	if connects.Load() != 1 {
		t.Fatal("slow handshake caused reconnect")
	}
	s.routePhase6QuietPCM(bytes.Repeat([]byte{2}, kws.FrameBytes))
	select {
	case v := <-arrived:
		if v != 2 {
			t.Fatal("pre-ready audio replayed")
		}
	case <-time.After(time.Second):
		t.Fatal("no live frame")
	}
	waitKWS(t, s, func(q *phase6QuietGate) bool { return !q.ready })
	for i := 0; i < 20; i++ {
		s.routePhase6QuietPCM(bytes.Repeat([]byte{3}, kws.FrameBytes))
	}
	waitKWS(t, s, func(q *phase6QuietGate) bool { return q.ready && q.connectionGeneration == 2 })
	s.enterPhase6QuietGate(7, "")
	s.routePhase6QuietPCM(bytes.Repeat([]byte{4}, kws.FrameBytes))
	select {
	case v := <-arrived:
		if v != 4 {
			t.Fatal("disconnected audio replayed")
		}
	case <-time.After(time.Second):
		t.Fatal("no reconnected frame")
	}
	waitKWS(t, s, func(q *phase6QuietGate) bool { return !q.active })
	if connects.Load() != 2 {
		t.Fatal("wake opened extra connection")
	}
}

func TestKWSOldConnectionHitCannotConsumeNewFrameOrWake(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "")
	setupContinuousKWSTest(s)
	q := &s.phase6Quiet
	q.connectionGeneration = 2
	q.active = true
	q.frameEnds[1] = kws.FrameBytes
	s.handlePhase6KWSHit(1, 1, kws.Event{FrameSeq: 1, Keyword: "悟空"})
	if !q.active || q.frameEnds[1] != kws.FrameBytes || len(q.pendingHits) != 0 {
		t.Fatal("old connection accepted")
	}
	s.handlePhase6KWSHit(1, 2, kws.Event{FrameSeq: 1, Keyword: "悟空"})
	if q.active {
		t.Fatal("current connection cannot wake immediately")
	}
}

func TestKWSQueueOverflowPreservesASRAndRecordsCause(t *testing.T) {
	s := &Session{}
	q := &s.phase6Quiet
	q.running = true
	q.ready = true
	q.frames = make(chan kws.Frame, 12)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	q.connectionCancel = cancel
	pcm := make([]byte, kws.FrameBytes)
	for i := 0; i < 13; i++ {
		if !bytes.Equal(s.routePhase6QuietPCM(pcm), pcm) {
			t.Fatal("overflow stopped ASR")
		}
	}
	if ctx.Err() == nil || !strings.Contains(context.Cause(ctx).Error(), "send queue full") {
		t.Fatal("missing explicit overflow cause")
	}
	if q.ready || q.frames != nil || len(q.frameEnds) != 0 {
		t.Fatal("overflow kept stale stream state")
	}
}

func TestKWSReconnectBackoffIsBounded(t *testing.T) {
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second} {
		if got := phase6KWSRetryDelay(i + 1); got != want {
			t.Fatalf("attempt %d: %v", i+1, got)
		}
	}
}
