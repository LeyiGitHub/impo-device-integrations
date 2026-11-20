package httpapi

import (
	"bufio"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"device-gateway/internal/phase6"
	"device-gateway/internal/ws"
)

// Hold a real WS writer in a Ping write, without relying on TCP buffer size
// or goroutine scheduling to manufacture contention with audio/END.
type sentenceGateConn struct {
	net.Conn
	entered, release chan struct{}
	once             sync.Once
}

func (c *sentenceGateConn) Write(p []byte) (int, error) {
	if len(p) > 0 && p[0] == 0x89 {
		c.once.Do(func() { close(c.entered); <-c.release })
	}
	return c.Conn.Write(p)
}

type sentenceGateHijacker struct {
	http.ResponseWriter
	gate chan *sentenceGateConn
}

func (w sentenceGateHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := w.ResponseWriter.(http.Hijacker).Hijack()
	if err != nil {
		return nil, nil, err
	}
	g := &sentenceGateConn{Conn: c, entered: make(chan struct{}), release: make(chan struct{})}
	w.gate <- g
	return g, rw, nil
}

func sentenceBusyMedia(t *testing.T, s *Session, d *sentencePlaybackDeclaration) (*testWSClient, func()) {
	t.Helper()
	connected := make(chan *ws.Conn, 1)
	gates := make(chan *sentenceGateConn, 1)
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := ws.Accept(sentenceGateHijacker{w, gates}, r)
		if err == nil {
			connected <- c
		}
	}))
	t.Cleanup(h.Close)
	client := dialRobotWSPath(t, h.URL, "", "/test")
	c, gate := <-connected, <-gates
	t.Cleanup(func() { client.close(); _ = c.Close() })
	var once sync.Once
	release := func() { once.Do(func() { close(gate.release) }) }
	t.Cleanup(release)
	s.mediaMu.Lock()
	s.mediaConn = c
	s.mediaMu.Unlock()
	d.media = c
	d.started = true
	pingDone := make(chan error, 1)
	go func() { pingDone <- c.WritePing([]byte("ping")) }()
	select {
	case <-gate.entered:
	case <-time.After(time.Second):
		t.Fatal("writer did not enter")
	}
	return client, func() {
		release()
		select {
		case err := <-pingDone:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("ping did not finish")
		}
	}
}

func TestSentenceMediaContentionRetriesExactlyOnceOnWire(t *testing.T) {
	for _, binary := range []bool{true, false} {
		t.Run(map[bool]string{true: "audio", false: "end"}[binary], func(t *testing.T) {
			s, _, w, _, _, _ := sentenceEgressFixture(t)
			client, release := sentenceBusyMedia(t, s, w.pending.sentence)
			payload := []byte("test-frame")
			done := make(chan error, 1)
			go func() { done <- s.writeSentenceMedia(w.pending.sentence, payload, binary) }()
			select {
			case err := <-done:
				t.Fatalf("transient busy became terminal: %v", err)
			case <-time.After(15 * time.Millisecond):
			}
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if op, _ := client.readFrame(t); op != 9 {
				t.Fatalf("expected ping, got %d", op)
			}
			want := byte(1)
			if binary {
				want = 2
			}
			if op, p := client.readFrame(t); op != want || string(p) != string(payload) {
				t.Fatal(op, string(p))
			}
			assertNoDeviceWebSocketFrame(t, client)
		})
	}
}

func TestSentenceMediaContentionRechecksFencesWithoutHoldingLocks(t *testing.T) {
	for _, mode := range []string{"barge_in", "media_epoch", "control_epoch", "session_generation", "coordinator_epoch", "audio_epoch", "output_failure", "context_cancel"} {
		t.Run(mode, func(t *testing.T) {
			s, _, w, _, _, _ := sentenceEgressFixture(t)
			client, release := sentenceBusyMedia(t, s, w.pending.sentence)
			done := make(chan error, 1)
			go func() { done <- s.writeSentenceMedia(w.pending.sentence, []byte("old audio"), true) }()
			select {
			case err := <-done:
				t.Fatalf("did not retry: %v", err)
			case <-time.After(10 * time.Millisecond):
			}
			changed := make(chan struct{})
			go func() {
				s.logicalSessionMu.Lock()
				defer s.logicalSessionMu.Unlock()
				s.agentStateMu.Lock()
				defer s.agentStateMu.Unlock()
				s.controlMu.Lock()
				defer s.controlMu.Unlock()
				s.mediaMu.Lock()
				defer s.mediaMu.Unlock()
				switch mode {
				case "barge_in":
					s.playbackGeneration++
				case "media_epoch":
					s.mediaEpoch++
				case "control_epoch":
					s.controlEpoch++
				case "session_generation":
					s.sessionGeneration.Add(1)
				case "coordinator_epoch":
					s.coordinatorEpoch++
				case "audio_epoch":
					s.audioEpoch++
				case "output_failure":
					s.fencePCMOutputRunLocked(w.tts, w.pending, "TEST_FAILURE")
				case "context_cancel":
					s.cancel()
				}
				close(changed)
			}()
			select {
			case <-changed:
			case <-time.After(50 * time.Millisecond):
				t.Fatal("retry held ownership locks")
			}
			select {
			case err := <-done:
				if !errors.Is(err, phase6.ErrSentenceDeviceContext) {
					t.Fatal(err)
				}
			case <-time.After(50 * time.Millisecond):
				t.Fatal("fence did not stop retry")
			}
			release()
			if op, _ := client.readFrame(t); op != 9 {
				t.Fatal(op)
			}
			assertNoDeviceWebSocketFrame(t, client)
		})
	}
}

func TestSentenceMediaContentionHasBoundedBudget(t *testing.T) {
	s, _, w, _, _, _ := sentenceEgressFixture(t)
	client, release := sentenceBusyMedia(t, s, w.pending.sentence)
	start := time.Now()
	err := s.writeSentenceMedia(w.pending.sentence, []byte("audio"), true)
	if !errors.Is(err, ws.ErrWriteBusy) {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < sentenceMediaWriteBudget || elapsed > 500*time.Millisecond {
		t.Fatal(elapsed)
	}
	release()
	if op, _ := client.readFrame(t); op != 9 {
		t.Fatal(op)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestSentenceMediaContentionActualPCMRunNotFenced(t *testing.T) {
	s, _, w, _, _, _ := sentenceEgressFixture(t)
	client, release := sentenceBusyMedia(t, s, w.pending.sentence)
	done := make(chan error, 1)
	go func() {
		sent, err := s.deliverPCMStreamWireFrame(w, []byte{1, 2, 3, 4}, 4, false, 20*time.Millisecond)
		if !sent && err == nil {
			err = errors.New("frame silently dropped")
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("busy fenced a live Run: %v", err)
	case <-time.After(15 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if op, _ := client.readFrame(t); op != 9 {
		t.Fatal(op)
	}
	op, payload := client.readFrame(t)
	if op != 2 || len(payload) != mediaPCMHeaderSize+4 || binary.BigEndian.Uint64(payload[24:32]) != 1 {
		t.Fatal("lost or changed frame sequence", op, payload)
	}
	s.agentStateMu.Lock()
	failed := s.isOutputFailedRunLocked(w.tts.GetExecution().GetRunId())
	seq := s.activePCMStream.nextChunkSeq
	s.agentStateMu.Unlock()
	if failed || seq != 1 {
		t.Fatal("retry fenced Run or consumed extra sequence", failed, seq)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestSentenceMediaContentionDoesNotRetrySocketFailure(t *testing.T) {
	s, _, w, frame, _, _ := sentenceEgressFixture(t)
	if _, err := s.writeSentencePCMStart(w, frame); err != nil {
		t.Fatal(err)
	}
	_ = w.pending.sentence.media.Close()
	start := time.Now()
	err := s.writeSentenceMedia(w.pending.sentence, []byte{1, 2}, true)
	if err == nil || errors.Is(err, ws.ErrWriteBusy) {
		t.Fatal(err)
	}
	if time.Since(start) >= sentenceMediaWriteBudget {
		t.Fatal("retried a real socket failure")
	}
}
