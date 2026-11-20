package kws

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/net/websocket"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestKeywords(t *testing.T) {
	got := Keywords([]string{"大圣", "大圣", "悟空1", "你好，悟空", "孙悟空", "Reachy Mini"})
	if strings.Join(got, "|") != "大圣|孙悟空|Reachy Mini" {
		t.Fatal(got)
	}
}
func TestStreamReadyFramesAndKeyword(t *testing.T) {
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		defer c.Close()
		var start map[string]any
		if websocket.JSON.Receive(c, &start) != nil {
			return
		}
		if start["encoding"] != "pcm_s16le" {
			t.Error(start)
		}
		websocket.JSON.Send(c, map[string]any{"type": "ready", "session_id": "s", "protocol_version": "kws.v1"})
		for i := 1; i <= 2; i++ {
			var pcm []byte
			if websocket.Message.Receive(c, &pcm) != nil {
				return
			}
			if len(pcm) != FrameBytes {
				t.Error(len(pcm))
			}
			typ := "result"
			if i == 2 {
				typ = "keyword"
			}
			websocket.JSON.Send(c, map[string]any{"type": typ, "session_id": "s", "frame_seq": i, "detected": i == 2, "keyword": "大圣", "event_id": "s:1"})
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	frames := make(chan Frame, 2)
	hits := 0
	err := Run(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), []string{"大圣"}, frames, func() { frames <- Frame{PCM: make([]byte, FrameBytes)}; frames <- Frame{PCM: make([]byte, FrameBytes)} }, func(e Event) { hits++ })
	if err != nil || hits != 1 {
		t.Fatalf("%v hits=%d", err, hits)
	}
}
func TestBusyNeverWakes(t *testing.T) {
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		defer c.Close()
		var v any
		websocket.JSON.Receive(c, &v)
		websocket.JSON.Send(c, map[string]any{"type": "error", "code": "busy"})
	}))
	defer srv.Close()
	err := Run(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), []string{"大圣"}, make(chan Frame), func() { t.Error("ready on busy") }, func(Event) { t.Error("wake on busy") })
	if err == nil {
		t.Fatal("busy accepted")
	}
}
func TestBacklogIsBounded(t *testing.T) {
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		defer c.Close()
		var v any
		websocket.JSON.Receive(c, &v)
		websocket.JSON.Send(c, map[string]any{"type": "ready", "session_id": "s", "protocol_version": "kws.v1"})
		for {
			var b []byte
			if websocket.Message.Receive(c, &b) != nil {
				return
			}
		}
	}))
	defer srv.Close()
	frames := make(chan Frame, 13)
	for i := 0; i < 13; i++ {
		frames <- Frame{PCM: make([]byte, FrameBytes)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := Run(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), []string{"大圣"}, frames, func() {}, func(Event) { t.Error("unexpected wake") })
	var failure *StreamError
	if !errors.As(err, &failure) || !strings.Contains(err.Error(), "acknowledgement timeout") || failure.Sent != 12 || failure.Acked != 0 {
		t.Fatalf("unacknowledged audio was not bounded at 12 frames: %+v", err)
	}
}

func TestContinuousStreamKeepsConnectionAfterRepeatedKeywords(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		defer c.Close()
		var start any
		if websocket.JSON.Receive(c, &start) != nil {
			return
		}
		websocket.JSON.Send(c, map[string]any{"type": "ready", "session_id": "s", "protocol_version": "kws.v1"})
		for i := 1; i <= 3; i++ {
			var pcm []byte
			if websocket.Message.Receive(c, &pcm) != nil {
				return
			}
			if len(pcm) != FrameBytes {
				t.Error("bad frame")
			}
			typ := "keyword"
			if i == 2 {
				typ = "result"
			}
			websocket.JSON.Send(c, map[string]any{"type": typ, "session_id": "s", "frame_seq": i, "detected": i != 2, "keyword": "大圣", "event_id": fmt.Sprintf("s:%d", i)})
		}
		<-ctx.Done()
	}))
	defer srv.Close()
	frames := make(chan Frame, 3)
	hits := 0
	_ = RunContinuous(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), []string{"大圣"}, frames, func() {
		for i := 0; i < 3; i++ {
			frames <- Frame{PCM: make([]byte, FrameBytes)}
		}
	}, func(Event) {
		hits++
		if hits == 2 {
			cancel()
		}
	})
	if hits != 2 {
		t.Fatalf("continuous connection stopped after %d hits", hits)
	}
}
