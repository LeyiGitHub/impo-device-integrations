package ws

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAcceptRejectsUnsupportedVersion(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/ws", nil)
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Connection", "keep-alive, Upgrade")
	request.Header.Set("Sec-WebSocket-Key", "MDEyMzQ1Njc4OWFiY2RlZg==")
	request.Header.Set("Sec-WebSocket-Version", "12")
	response := httptest.NewRecorder()

	_, err := Accept(response, request)
	if err == nil {
		t.Fatal("Accept() error = nil, want unsupported version")
	}
	if response.Code != http.StatusUpgradeRequired || response.Header().Get("Sec-WebSocket-Version") != "13" {
		t.Fatalf("response = %d version %q", response.Code, response.Header().Get("Sec-WebSocket-Version"))
	}
}

func TestAcceptRejectsMalformedKey(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/ws", nil)
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Sec-WebSocket-Key", "not-a-valid-key")
	request.Header.Set("Sec-WebSocket-Version", "13")
	response := httptest.NewRecorder()

	_, err := Accept(response, request)
	if err == nil {
		t.Fatal("Accept() error = nil, want malformed key")
	}
	if response.Code != http.StatusBadRequest {
		t.Fatalf("response status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}

func TestReadReassemblesFragmentedTextMessage(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		writeMaskedFrame(client, false, 1, []byte(`{"act`))
		writeMaskedFrame(client, true, 0, []byte(`ion"}`))
	}()

	messageType, payload, err := conn.Read()
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if messageType != MessageText {
		t.Fatalf("message type = %d, want %d", messageType, MessageText)
	}
	if got, want := string(payload), `{"action"}`; got != want {
		t.Fatalf("payload = %q, want %q", got, want)
	}
	<-done
}

func TestReadRejectsContinuationWithoutInitialFrame(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	go func() {
		writeMaskedFrame(client, true, 0, []byte("x"))
		_, _ = ioReadCloseFrame(client)
	}()

	_, _, err := conn.Read()
	if err == nil || err.Error() != "unexpected websocket continuation frame" {
		t.Fatalf("Read() error = %v, want unexpected continuation error", err)
	}
}

func TestReadProtocolViolationDoesNotProactivelyClosePeer(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		writeMaskedFrame(client, true, 0, []byte("x"))
	}()
	_, _, err := conn.Read()
	if err == nil || err.Error() != "unexpected websocket continuation frame" {
		t.Fatalf("Read() error = %v, want unexpected continuation error", err)
	}
	<-done

	if err := client.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, _, err = readServerFrame(client)
	_ = client.SetReadDeadline(time.Time{})
	var networkErr net.Error
	if !errors.As(err, &networkErr) || !networkErr.Timeout() {
		t.Fatalf("protocol violation proactively closed peer: %v", err)
	}
}

func TestReadRejectsUnmaskedClientFrame(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	go func() {
		_, _ = client.Write([]byte{0x81, 1, 'x'})
		_, _ = ioReadCloseFrame(client)
	}()

	_, _, err := conn.Read()
	if !errors.Is(err, ErrUnmaskedClientFrame) {
		t.Fatalf("Read() error = %v, want %v", err, ErrUnmaskedClientFrame)
	}
}

func TestReadRejectsFrameBeforeAllocatingPayloadOverLimit(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server), maxFramePayload: 8}
	go func() {
		header := []byte{0x82, 0x80 | 126, 0, 9}
		_, _ = client.Write(header)
		_, _ = ioReadCloseFrame(client)
	}()

	_, _, err := conn.Read()
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("Read() error = %v, want %v", err, ErrFrameTooLarge)
	}
}

func TestReadRejectsFragmentedMessageOverLimit(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server), maxFramePayload: 8, maxMessageSize: 6}
	go func() {
		writeMaskedFrame(client, false, 1, []byte("abcd"))
		writeMaskedFrame(client, true, 0, []byte("efgh"))
		_, _ = ioReadCloseFrame(client)
	}()

	_, _, err := conn.Read()
	if !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("Read() error = %v, want %v", err, ErrMessageTooLarge)
	}
}

func TestReadEchoesClosePayload(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	payload := closePayload(1000, "done")
	type frameResult struct {
		opcode  byte
		payload []byte
		err     error
	}
	response := make(chan frameResult, 1)
	go func() {
		writeMaskedFrame(client, true, 8, payload)
		opcode, echoed, err := readServerFrame(client)
		response <- frameResult{opcode: opcode, payload: echoed, err: err}
	}()

	_, _, err := conn.Read()
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("Read() error = %v, want %v", err, ErrClosed)
	}
	result := <-response
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.opcode != 8 || !bytes.Equal(result.payload, payload) {
		t.Fatalf("close response = opcode %d payload %v, want %v", result.opcode, result.payload, payload)
	}
}

func TestReadRepliesToPingBeforeReturningNextMessage(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	done := make(chan error, 1)
	go func() {
		writeMaskedFrame(client, true, 9, []byte("alive"))
		opcode, payload, err := readServerFrame(client)
		if err != nil {
			done <- err
			return
		}
		if opcode != 10 || !bytes.Equal(payload, []byte("alive")) {
			done <- errors.New("unexpected pong frame")
			return
		}
		writeMaskedFrame(client, true, 1, []byte("next"))
		done <- nil
	}()

	messageType, payload, err := conn.Read()
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if messageType != MessageText || string(payload) != "next" {
		t.Fatalf("Read() = type %d payload %q, want text next", messageType, payload)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReadRejectsInvalidClosePayload(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	go func() {
		writeMaskedFrame(client, true, 8, []byte{1})
		_, _, _ = readServerFrame(client)
	}()

	_, _, err := conn.Read()
	if err == nil || err.Error() != "websocket close payload has an incomplete status code" {
		t.Fatalf("Read() error = %v, want invalid close payload", err)
	}
}

func TestReadTimeoutDetectsInactivePeer(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	if err := conn.SetReadTimeout(20 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	_, _, err := conn.Read()
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("Read() error = %v, want timeout", err)
	}
}

func TestWriteBinaryUsesBinaryOpcode(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})
	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	done := make(chan error, 1)
	go func() {
		done <- conn.WriteBinary([]byte{1, 2, 3, 4})
	}()
	opcode, payload, err := readServerFrame(client)
	if err != nil {
		t.Fatal(err)
	}
	if opcode != 2 || !bytes.Equal(payload, []byte{1, 2, 3, 4}) {
		t.Fatalf("frame opcode=%d payload=%v, want binary PCM", opcode, payload)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestWriteTimeoutBoundsStalledPeer(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})

	conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
	conn.SetWriteTimeout(20 * time.Millisecond)
	started := time.Now()
	err := conn.WriteBinary([]byte{1, 2, 3, 4})
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("WriteBinary() error = %v, want timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("WriteBinary() elapsed = %s, want bounded write", elapsed)
	}
}

func writeMaskedFrame(conn net.Conn, fin bool, opcode byte, payload []byte) {
	first := opcode
	if fin {
		first |= 0x80
	}
	mask := [4]byte{1, 2, 3, 4}
	header := []byte{first}
	switch {
	case len(payload) < 126:
		header = append(header, 0x80|byte(len(payload)))
	case len(payload) <= 65535:
		header = append(header, 0x80|126, byte(len(payload)>>8), byte(len(payload)))
	default:
		header = append(header, 0x80|127)
		extended := make([]byte, 8)
		binary.BigEndian.PutUint64(extended, uint64(len(payload)))
		header = append(header, extended...)
	}
	frame := append(header, mask[:]...)
	for index, value := range payload {
		frame = append(frame, value^mask[index%len(mask)])
	}
	_, _ = conn.Write(frame)
}

func ioReadCloseFrame(conn net.Conn) ([]byte, error) {
	buffer := make([]byte, 4)
	_, err := io.ReadFull(conn, buffer)
	return buffer, err
}

func readServerFrame(conn net.Conn) (byte, []byte, error) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(conn, header); err != nil {
		return 0, nil, err
	}
	payloadLen := uint64(header[1] & 0x7f)
	switch payloadLen {
	case 126:
		extended := make([]byte, 2)
		if _, err := io.ReadFull(conn, extended); err != nil {
			return 0, nil, err
		}
		payloadLen = uint64(binary.BigEndian.Uint16(extended))
	case 127:
		extended := make([]byte, 8)
		if _, err := io.ReadFull(conn, extended); err != nil {
			return 0, nil, err
		}
		payloadLen = binary.BigEndian.Uint64(extended)
	}
	payload := make([]byte, payloadLen)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return 0, nil, err
	}
	return header[0] & 0x0f, payload, nil
}
