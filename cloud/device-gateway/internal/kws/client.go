// Package kws implements the kws.v1 window protocol. Audio never falls back to ASR.
package kws

import (
	"context"
	"fmt"
	"golang.org/x/net/websocket"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	FrameBytes       = 2560
	FrameInterval    = 80 * time.Millisecond
	MaxPendingFrames = 12
	MaxQueueAge      = MaxPendingFrames * FrameInterval
	ackTimeout       = 2 * time.Second
)

// EnqueuedAt is the local arrival time, not a provider/acoustic timestamp.
type Frame struct {
	PCM        []byte
	EnqueuedAt time.Time
}

type StreamError struct {
	Err                                      error
	Phase                                    string
	Sent, Acked                              uint64
	QueueFrames                              int
	OldestPendingMS, QueueAgeMS, ConnectedMS int64
}

func (e *StreamError) Error() string { return e.Err.Error() }
func (e *StreamError) Unwrap() error { return e.Err }

// Event is deliberately distinct from a speech/response decision.
type Event struct {
	Type          string  `json:"type"`
	Detected      bool    `json:"detected"`
	Keyword       string  `json:"keyword"`
	EventID       string  `json:"event_id"`
	SessionID     string  `json:"session_id"`
	FrameSeq      uint64  `json:"frame_seq"`
	Protocol      string  `json:"protocol_version"`
	Code          string  `json:"code"`
	ProcessingMS  float64 `json:"processing_ms"`
	RoundTripMS   int64   `json:"-"`
	QueueAgeMS    int64   `json:"-"`
	PendingFrames uint64  `json:"-"`
}

func Keywords(values []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		n := len([]rune(v))
		valid := n > 0 && n <= 40
		for _, r := range v {
			if !unicode.Is(unicode.Han, r) && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == ' ') {
				valid = false
			}
		}
		if valid && !seen[v] && len(out) < 16 {
			out = append(out, v)
			seen[v] = true
		}
	}
	return out
}

// Run opens one detection window. Callers own reconnection and must drop old
// queued frames on failure. A maximum of twelve sent frames may be unacknowledged.
func Run(ctx context.Context, endpoint string, keywords []string, frames <-chan Frame, ready func(), hit func(Event), observers ...func(Event)) error {
	return run(ctx, endpoint, keywords, frames, ready, hit, true, observers...)
}

// RunContinuous keeps the server's automatically reset window after a hit.
func RunContinuous(ctx context.Context, endpoint string, keywords []string, frames <-chan Frame, ready func(), hit func(Event), observers ...func(Event)) error {
	return run(ctx, endpoint, keywords, frames, ready, hit, false, observers...)
}
func run(ctx context.Context, endpoint string, keywords []string, frames <-chan Frame, ready func(), hit func(Event), stopOnHit bool, observers ...func(Event)) (runErr error) {
	started := time.Now()
	phase := "dial"
	var sent, acked uint64
	var sentAt [MaxPendingFrames]time.Time
	var queueAge [MaxPendingFrames]int64
	var lastQueueAge int64
	defer func() {
		if runErr == nil {
			return
		}
		if ctx.Err() != nil {
			runErr = context.Cause(ctx)
		}
		oldest := int64(0)
		if sent > acked {
			oldest = time.Since(sentAt[acked%MaxPendingFrames]).Milliseconds()
		}
		runErr = &StreamError{Err: runErr, Phase: phase, Sent: sent, Acked: acked, QueueFrames: len(frames), OldestPendingMS: oldest, QueueAgeMS: lastQueueAge, ConnectedMS: time.Since(started).Milliseconds()}
	}()
	if len(keywords) == 0 {
		return fmt.Errorf("no valid KWS keywords")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "ws" && u.Scheme != "wss") {
		return fmt.Errorf("invalid KWS endpoint")
	}
	scheme := "http"
	if u.Scheme == "wss" {
		scheme = "https"
	}
	cfg, err := websocket.NewConfig(endpoint, scheme+"://"+u.Host)
	if err != nil {
		return err
	}
	dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := cfg.DialContext(dialCtx)
	if err != nil {
		return err
	}
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
		}
	}()
	conn.MaxPayloadBytes = 8192
	phase = "start"
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err = websocket.JSON.Send(conn, map[string]any{"type": "start", "keywords": keywords, "group_id": "wake", "sample_rate": 16000, "channels": 1, "encoding": "pcm_s16le", "frame_ms": 80, "fifo_ms": 1000}); err != nil {
		return err
	}
	var initial Event
	if err = websocket.JSON.Receive(conn, &initial); err != nil {
		return err
	}
	if initial.Type != "ready" || initial.Protocol != "kws.v1" || initial.SessionID == "" {
		return fmt.Errorf("KWS start: %s %s", initial.Type, initial.Code)
	}
	conn.SetDeadline(time.Time{})
	phase = "stream"
	ready()
	type received struct {
		event Event
		err   error
	}
	events := make(chan received, 16)
	go func() {
		for {
			var e Event
			err := websocket.JSON.Receive(conn, &e)
			select {
			case events <- received{e, err}:
			case <-done:
				return
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	timer := time.NewTicker(100 * time.Millisecond)
	defer timer.Stop()
	pace := time.NewTimer(time.Hour)
	pace.Stop()
	defer pace.Stop()
	canSend := true // First live frame is immediate; later frames never catch up in bursts.
	var nextSend time.Time
	handle := func(received received) (bool, error) {
		if received.err != nil {
			return false, received.err
		}
		e := received.event
		if e.Type == "error" {
			return false, fmt.Errorf("KWS error: %s", e.Code)
		}
		if e.Type != "result" && e.Type != "keyword" {
			return false, fmt.Errorf("unexpected KWS event %s", e.Type)
		}
		if e.SessionID != initial.SessionID || e.FrameSeq != acked+1 || e.FrameSeq > sent {
			return false, fmt.Errorf("invalid KWS acknowledgement")
		}
		idx := acked % MaxPendingFrames
		e.RoundTripMS = time.Since(sentAt[idx]).Milliseconds()
		e.QueueAgeMS = queueAge[idx]
		acked = e.FrameSeq
		e.PendingFrames = sent - acked
		if e.Detected {
			valid := false
			for _, k := range keywords {
				valid = valid || k == e.Keyword
			}
			if e.Type != "keyword" || e.EventID == "" || !valid {
				return false, fmt.Errorf("invalid KWS keyword event")
			}
		}
		for _, observe := range observers {
			observe(e)
		}
		if e.Detected {
			hit(e)
			return stopOnHit, nil
		}
		return false, nil
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Consume acknowledgements already received before considering another send.
		select {
		case received := <-events:
			if done, err := handle(received); done || err != nil {
				return err
			}
			continue
		default:
		}
		var input <-chan Frame
		if canSend && sent-acked < MaxPendingFrames {
			input = frames
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			if sent > acked && time.Since(sentAt[acked%MaxPendingFrames]) > ackTimeout {
				return fmt.Errorf("KWS acknowledgement timeout")
			}
		case <-pace.C:
			canSend = true
		case received := <-events:
			if done, err := handle(received); done || err != nil {
				return err
			}
		case frame, ok := <-input:
			if !ok {
				return fmt.Errorf("KWS audio stream closed")
			}
			if len(frame.PCM) != FrameBytes {
				return fmt.Errorf("invalid KWS frame length")
			}
			lastQueueAge = 0
			if !frame.EnqueuedAt.IsZero() {
				lastQueueAge = time.Since(frame.EnqueuedAt).Milliseconds()
				if time.Since(frame.EnqueuedAt) > MaxQueueAge {
					return fmt.Errorf("KWS queued audio exceeds 960ms")
				}
			}
			conn.SetWriteDeadline(time.Now().Add(time.Second))
			sentAt[sent%MaxPendingFrames] = time.Now()
			queueAge[sent%MaxPendingFrames] = lastQueueAge
			if err := websocket.Message.Send(conn, frame.PCM); err != nil {
				return err
			}
			sent++
			canSend = false
			nextSend = nextFrameDeadline(nextSend, time.Now())
			pace.Reset(time.Until(nextSend))
		}
	}
}

// Preserve the 80ms clock across small scheduler jitter, instead of adding
// that jitter to every frame forever. After a stall, rebase rather than burst.
func nextFrameDeadline(previous, now time.Time) time.Time {
	planned := previous.Add(FrameInterval)
	if previous.IsZero() || planned.Before(now.Add(FrameInterval-5*time.Millisecond)) {
		return now.Add(FrameInterval)
	}
	return planned
}
