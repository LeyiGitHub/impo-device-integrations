package kws

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestQueuedAudioIsPacedAfterReady(t *testing.T) {
	times := make(chan time.Time, 4)
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		defer c.Close()
		var start any
		if websocket.JSON.Receive(c, &start) != nil {
			return
		}
		websocket.JSON.Send(c, map[string]any{"type": "ready", "session_id": "paced", "protocol_version": "kws.v1"})
		for i := 1; i <= 4; i++ {
			var pcm []byte
			if websocket.Message.Receive(c, &pcm) != nil {
				return
			}
			times <- time.Now()
			websocket.JSON.Send(c, map[string]any{"type": "result", "session_id": "paced", "frame_seq": i})
		}
	}))
	defer srv.Close()
	frames := make(chan Frame, 4)
	for i := 0; i < 4; i++ {
		frames <- Frame{PCM: make([]byte, FrameBytes)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RunContinuous(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), []string{"悟空"}, frames, func() {}, func(Event) {})
	}()
	defer func() { cancel(); <-done }()
	var first, last time.Time
	for i := 0; i < 4; i++ {
		select {
		case ts := <-times:
			if i == 0 {
				first = ts
			}
			last = ts
		case <-ctx.Done():
			t.Fatal("missing audio frames")
		}
	}
	if last.Sub(first) < 200*time.Millisecond {
		t.Fatalf("queued audio sent in a burst: %v", last.Sub(first))
	}
}

func mockKWS(t *testing.T, stream func(*websocket.Conn)) string {
	t.Helper()
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		defer c.Close()
		var start any
		if websocket.JSON.Receive(c, &start) != nil {
			return
		}
		if websocket.JSON.Send(c, map[string]any{"type": "ready", "session_id": "flow", "protocol_version": "kws.v1"}) != nil {
			return
		}
		stream(c)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func flowAck(c *websocket.Conn, seq int) error {
	return websocket.JSON.Send(c, map[string]any{"type": "result", "session_id": "flow", "frame_seq": seq, "processing_ms": 18.2})
}

func TestTwelveUnacknowledgedFramesPauseThenRecover(t *testing.T) {
	endpoint := mockKWS(t, func(c *websocket.Conn) {
		for i := 0; i < 12; i++ {
			var pcm []byte
			if websocket.Message.Receive(c, &pcm) != nil {
				return
			}
		}
		// Keep the credit window full for more than one frame interval.
		time.Sleep(160 * time.Millisecond)
		for i := 1; i <= 12; i++ {
			if flowAck(c, i) != nil {
				return
			}
		}
		var pcm []byte
		if websocket.Message.Receive(c, &pcm) != nil {
			return
		}
		flowAck(c, 13)
	})
	frames := make(chan Frame, 13)
	for i := 0; i < 13; i++ {
		frames <- Frame{PCM: make([]byte, FrameBytes)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var acknowledged uint64
	err := RunContinuous(ctx, endpoint, []string{"悟空"}, frames, func() {}, func(Event) { t.Error("false wake") }, func(e Event) {
		acknowledged = e.FrameSeq
		if e.ProcessingMS != 18.2 || e.PendingFrames > 12 {
			t.Error("missing diagnostic fields")
		}
		if e.FrameSeq == 13 {
			cancel()
		}
	})
	if acknowledged != 13 || !errors.Is(err, context.Canceled) {
		t.Fatalf("transient delay disconnected: acked=%d err=%v", acknowledged, err)
	}
}

func TestExpiredQueuedAudioIsNotSent(t *testing.T) {
	received := make(chan bool, 1)
	endpoint := mockKWS(t, func(c *websocket.Conn) {
		var pcm []byte
		received <- websocket.Message.Receive(c, &pcm) == nil
	})
	frames := make(chan Frame, 1)
	frames <- Frame{PCM: make([]byte, FrameBytes), EnqueuedAt: time.Now().Add(-2 * time.Second)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := RunContinuous(ctx, endpoint, []string{"悟空"}, frames, func() {}, func(Event) { t.Error("stale wake") })
	var failure *StreamError
	if !errors.As(err, &failure) || failure.Sent != 0 || failure.QueueAgeMS < 960 || !strings.Contains(err.Error(), "queued audio") {
		t.Fatalf("stale queue not rejected: %+v", err)
	}
	select {
	case got := <-received:
		if got {
			t.Fatal("expired audio sent")
		}
	case <-ctx.Done():
		t.Fatal("connection not closed")
	}
}

func TestFirstFrameAfterIdleHasItsOwnAckDeadline(t *testing.T) {
	endpoint := mockKWS(t, func(c *websocket.Conn) {
		var pcm []byte
		if websocket.Message.Receive(c, &pcm) != nil {
			return
		}
		time.Sleep(250 * time.Millisecond)
		flowAck(c, 1)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	frames := make(chan Frame, 1)
	acked := false
	err := RunContinuous(ctx, endpoint, []string{"悟空"}, frames, func() {
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2200 * time.Millisecond):
			}
			frames <- Frame{PCM: make([]byte, FrameBytes), EnqueuedAt: time.Now()}
		}()
	}, func(Event) {}, func(e Event) { acked = true; cancel() })
	if !acked || !errors.Is(err, context.Canceled) {
		t.Fatalf("idle counted as waiting for ack: %v", err)
	}
}

func TestCancelCauseSurvivesWebSocketClose(t *testing.T) {
	endpoint := mockKWS(t, func(c *websocket.Conn) { var pcm []byte; websocket.Message.Receive(c, &pcm) })
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cause := errors.New("test queue exhausted")
	err := RunContinuous(ctx, endpoint, []string{"悟空"}, make(chan Frame), func() { cancel(cause) }, func(Event) { t.Error("wake on canceled stream") })
	if !errors.Is(err, cause) {
		t.Fatalf("cancel reason hidden by read error: %v", err)
	}
}

func TestPacingClockDoesNotAccumulateSchedulerJitter(t *testing.T) {
	start := time.Now()
	next := nextFrameDeadline(time.Time{}, start)
	for i := 1; i <= 10000; i++ {
		next = nextFrameDeadline(next, next.Add(time.Millisecond))
		want := start.Add(time.Duration(i+1) * FrameInterval)
		if !next.Equal(want) {
			t.Fatal("clock accumulated jitter")
		}
	}
	stalled := next.Add(time.Second)
	if got := nextFrameDeadline(next, stalled); !got.Equal(stalled.Add(FrameInterval)) {
		t.Fatal("stall causes catch-up burst")
	}
}
