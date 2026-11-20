package ws

import (
	"errors"
	"net"
	"testing"
	"time"
)

func TestReceiptWriteDoesNotWaitForWriter(t *testing.T) {
	server, peer := net.Pipe()
	defer server.Close()
	defer peer.Close()
	c := &Conn{netConn: server}
	c.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- c.TryWriteTextWithin([]byte("ack"), time.Second) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrWriteBusy) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		c.mu.Unlock()
		t.Fatal("blocked behind writer")
	}
	c.mu.Unlock()
	if err := c.TryWriteTextWithin([]byte("ack"), 0); err == nil {
		t.Fatal("unbounded write")
	}
	if err := c.TryWriteTextWithin([]byte("ack"), 10*time.Millisecond); err == nil {
		t.Fatal("stalled peer accepted")
	}
	_ = peer.SetReadDeadline(time.Now().Add(time.Second))
	var b [1]byte
	if _, err := peer.Read(b[:]); err == nil {
		t.Fatal("partial-write connection remained open")
	}
}
