package ws

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	MessageText   = 1
	MessageBinary = 2

	defaultMaxFramePayloadBytes   = 1 << 20
	defaultMaxMessagePayloadBytes = 4 << 20
	maxControlFramePayloadBytes   = 125
	defaultWriteTimeout           = 10 * time.Second
	controlWriteTimeout           = 2 * time.Second
	closeHandshakeTimeout         = 500 * time.Millisecond
)

var (
	ErrClosed              = errors.New("websocket closed")
	ErrUnmaskedClientFrame = errors.New("websocket client frame is not masked")
	ErrFrameTooLarge       = errors.New("websocket frame payload exceeds limit")
	ErrMessageTooLarge     = errors.New("websocket message payload exceeds limit")
)

type Conn struct {
	netConn         net.Conn
	reader          *bufio.Reader
	mu              sync.Mutex
	closeOnce       sync.Once
	closeSent       bool
	fragmentOpcode  byte
	fragmentPayload []byte
	maxFramePayload uint64
	maxMessageSize  int
	readTimeout     time.Duration
	writeTimeout    time.Duration
}

func Accept(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if r.Method != http.MethodGet {
		http.Error(w, "websocket upgrade requires GET", http.StatusMethodNotAllowed)
		return nil, errors.New("websocket upgrade requires GET")
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!headerHasToken(r.Header.Values("Connection"), "upgrade") {
		http.Error(w, "missing websocket upgrade", http.StatusBadRequest)
		return nil, errors.New("missing websocket upgrade")
	}
	if strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		http.Error(w, "unsupported websocket version", http.StatusUpgradeRequired)
		return nil, errors.New("unsupported websocket version")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	decodedKey, decodeErr := base64.StdEncoding.DecodeString(key)
	if decodeErr != nil || len(decodedKey) != 16 {
		http.Error(w, "invalid websocket key", http.StatusBadRequest)
		return nil, errors.New("invalid websocket key")
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket unsupported", http.StatusInternalServerError)
		return nil, errors.New("hijacker unsupported")
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return nil, err
	}
	acceptKey := acceptKey(key)
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\n")
	_, _ = fmt.Fprintf(rw, "Upgrade: websocket\r\n")
	_, _ = fmt.Fprintf(rw, "Connection: Upgrade\r\n")
	_, _ = fmt.Fprintf(rw, "Sec-WebSocket-Accept: %s\r\n\r\n", acceptKey)
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &Conn{netConn: conn, reader: rw.Reader}, nil
}

func (c *Conn) Read() (int, []byte, error) {
	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return 0, nil, err
		}
		switch opcode {
		case 0:
			if c.fragmentOpcode == 0 {
				return c.readProtocolError("unexpected websocket continuation frame")
			}
			if len(payload) > c.messagePayloadLimit()-len(c.fragmentPayload) {
				return 0, nil, ErrMessageTooLarge
			}
			c.fragmentPayload = append(c.fragmentPayload, payload...)
			if !fin {
				continue
			}
			messageType := c.fragmentOpcode
			message := c.fragmentPayload
			c.fragmentOpcode = 0
			c.fragmentPayload = nil
			if messageType == 1 {
				return MessageText, message, nil
			}
			return MessageBinary, message, nil
		case 1:
			if c.fragmentOpcode != 0 {
				return c.readProtocolError("websocket message started before previous fragmented message completed")
			}
			if fin {
				return MessageText, payload, nil
			}
			c.fragmentOpcode = opcode
			c.fragmentPayload = append(c.fragmentPayload[:0], payload...)
		case 2:
			if c.fragmentOpcode != 0 {
				return c.readProtocolError("websocket message started before previous fragmented message completed")
			}
			if fin {
				return MessageBinary, payload, nil
			}
			c.fragmentOpcode = opcode
			c.fragmentPayload = append(c.fragmentPayload[:0], payload...)
		case 8:
			if !fin {
				return c.readProtocolError("fragmented websocket close frame")
			}
			if err := validateClosePayload(payload); err != nil {
				return c.readProtocolError(err.Error())
			}
			c.writeCloseBestEffort(payload)
			return 0, nil, ErrClosed
		case 9:
			if !fin {
				return c.readProtocolError("fragmented websocket ping frame")
			}
			if err := c.writeFrameWithin(10, payload, controlWriteTimeout); err != nil {
				return 0, nil, fmt.Errorf("websocket pong write failed: %w", err)
			}
		case 10:
			if !fin {
				return c.readProtocolError("fragmented websocket pong frame")
			}
			continue
		default:
			return c.readProtocolError(fmt.Sprintf("unsupported websocket opcode %d", opcode))
		}
	}
}

func (c *Conn) readProtocolError(message string) (int, []byte, error) {
	// A malformed inbound frame is recorded by the caller and terminates this
	// reader, but it must not make Gateway proactively send a Close frame. The
	// device owns reconnection after a local parser failure; business/session
	// state must not be escalated into a server-initiated transport reset.
	return 0, nil, errors.New(message)
}

func (c *Conn) WriteText(payload []byte) error {
	return c.writeFrame(1, payload)
}

// WriteTextWithin sends one text frame with a call-scoped deadline. Recovery
// paths use this so a stalled peer cannot delay mandatory session teardown.
func (c *Conn) WriteTextWithin(payload []byte, timeout time.Duration) error {
	return c.writeFrameWithin(1, payload, timeout)
}

var ErrWriteBusy = errors.New("websocket writer busy")

// TryWriteTextWithin never waits behind an existing writer. Optional receipt
// ACKs may be retried by their sender; they must not hold up Control teardown.
func (c *Conn) TryWriteTextWithin(payload []byte, timeout time.Duration) error {
	return c.tryWriteFrameWithin(1, payload, timeout)
}

func (c *Conn) TryWriteBinaryWithin(payload []byte, timeout time.Duration) error {
	return c.tryWriteFrameWithin(2, payload, timeout)
}

func (c *Conn) tryWriteFrameWithin(opcode byte, payload []byte, timeout time.Duration) error {
	if timeout <= 0 {
		return errors.New("positive write timeout required")
	}
	if !c.mu.TryLock() {
		return ErrWriteBusy
	}
	defer c.mu.Unlock()
	err := c.writeFrameLocked(opcode, payload, timeout)
	if err != nil {
		_ = c.Close()
	} // A partial frame cannot safely be followed by another.
	return err
}

func (c *Conn) WriteBinary(payload []byte) error {
	return c.writeFrame(2, payload)
}

func (c *Conn) WritePing(payload []byte) error {
	if len(payload) > maxControlFramePayloadBytes {
		return errors.New("websocket ping payload exceeds limit")
	}
	return c.writeFrameWithin(9, payload, controlWriteTimeout)
}

func (c *Conn) WriteClose() error {
	return c.writeFrameWithin(8, nil, closeHandshakeTimeout)
}

// SetReadTimeout starts and refreshes an inactivity deadline after every
// complete inbound frame, including ping and pong control frames.
func (c *Conn) SetReadTimeout(timeout time.Duration) error {
	c.readTimeout = timeout
	return c.refreshReadDeadline()
}

// SetWriteTimeout bounds application data writes. Control frames use their
// own shorter deadline so a stalled peer cannot indefinitely block heartbeat
// traffic behind the connection write lock.
func (c *Conn) SetWriteTimeout(timeout time.Duration) {
	c.writeTimeout = timeout
}

// Shutdown starts a normal close handshake. The read loop gets a short grace
// period to consume the peer's close response before the transport is forced
// closed, so shutdown remains bounded even when the peer has disappeared.
func (c *Conn) Shutdown() error {
	if c == nil || c.netConn == nil {
		return nil
	}
	writeErr := c.writeFrameWithin(8, closePayload(1001, "server shutdown"), 100*time.Millisecond)
	_ = c.netConn.SetReadDeadline(time.Now().Add(closeHandshakeTimeout))
	if writeErr != nil {
		return errors.Join(writeErr, c.Close())
	}
	time.AfterFunc(closeHandshakeTimeout, func() {
		_ = c.Close()
	})
	return nil
}

func (c *Conn) Close() error {
	if c == nil || c.netConn == nil {
		return nil
	}
	var closeErr error
	c.closeOnce.Do(func() {
		closeErr = c.netConn.Close()
	})
	return closeErr
}

func (c *Conn) readFrame() (bool, byte, []byte, error) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(c.reader, header); err != nil {
		return false, 0, nil, err
	}
	fin := header[0]&0x80 != 0
	opcode := header[0] & 0x0f
	if header[0]&0x70 != 0 {
		return false, 0, nil, errors.New("websocket reserved bits are not supported")
	}
	masked := header[1]&0x80 != 0
	payloadLen := uint64(header[1] & 0x7f)
	switch payloadLen {
	case 126:
		extended := make([]byte, 2)
		if _, err := io.ReadFull(c.reader, extended); err != nil {
			return false, 0, nil, err
		}
		payloadLen = uint64(binary.BigEndian.Uint16(extended))
	case 127:
		extended := make([]byte, 8)
		if _, err := io.ReadFull(c.reader, extended); err != nil {
			return false, 0, nil, err
		}
		payloadLen = binary.BigEndian.Uint64(extended)
		if payloadLen&(uint64(1)<<63) != 0 {
			return false, 0, nil, errors.New("websocket payload length is invalid")
		}
	}
	if !masked {
		return false, 0, nil, ErrUnmaskedClientFrame
	}
	if opcode >= 8 && payloadLen > maxControlFramePayloadBytes {
		return false, 0, nil, errors.New("websocket control frame payload exceeds limit")
	}
	if payloadLen > c.framePayloadLimit() {
		return false, 0, nil, ErrFrameTooLarge
	}
	var mask [4]byte
	if _, err := io.ReadFull(c.reader, mask[:]); err != nil {
		return false, 0, nil, err
	}
	payload := make([]byte, payloadLen)
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		return false, 0, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	if err := c.refreshReadDeadline(); err != nil {
		return false, 0, nil, err
	}
	return fin, opcode, payload, nil
}

func (c *Conn) refreshReadDeadline() error {
	if c.readTimeout <= 0 {
		return c.netConn.SetReadDeadline(time.Time{})
	}
	return c.netConn.SetReadDeadline(time.Now().Add(c.readTimeout))
}

func (c *Conn) framePayloadLimit() uint64 {
	if c.maxFramePayload > 0 {
		return c.maxFramePayload
	}
	return defaultMaxFramePayloadBytes
}

func (c *Conn) messagePayloadLimit() int {
	if c.maxMessageSize > 0 {
		return c.maxMessageSize
	}
	return defaultMaxMessagePayloadBytes
}

func (c *Conn) writeFrame(opcode byte, payload []byte) error {
	timeout := c.writeTimeout
	if timeout <= 0 {
		timeout = defaultWriteTimeout
	}
	return c.writeFrameWithin(opcode, payload, timeout)
}

func (c *Conn) writeFrameWithin(opcode byte, payload []byte, timeout time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writeFrameLocked(opcode, payload, timeout)
}

func (c *Conn) writeFrameLocked(opcode byte, payload []byte, timeout time.Duration) error {
	if timeout > 0 {
		if err := c.netConn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}
		defer c.netConn.SetWriteDeadline(time.Time{})
	}
	if c.closeSent {
		if opcode == 8 {
			return nil
		}
		return ErrClosed
	}
	if opcode == 8 {
		c.closeSent = true
	}
	header := []byte{0x80 | opcode}
	switch {
	case len(payload) < 126:
		header = append(header, byte(len(payload)))
	case len(payload) <= 65535:
		header = append(header, 126, byte(len(payload)>>8), byte(len(payload)))
	default:
		header = append(header, 127)
		extended := make([]byte, 8)
		binary.BigEndian.PutUint64(extended, uint64(len(payload)))
		header = append(header, extended...)
	}
	if _, err := c.netConn.Write(header); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	_, err := c.netConn.Write(payload)
	return err
}

func (c *Conn) writeCloseBestEffort(payload []byte) {
	_ = c.writeFrameWithin(8, payload, 100*time.Millisecond)
}

func closePayload(code uint16, reason string) []byte {
	payload := []byte{byte(code >> 8), byte(code)}
	return append(payload, []byte(reason)...)
}

func validateClosePayload(payload []byte) error {
	if len(payload) == 0 {
		return nil
	}
	if len(payload) == 1 {
		return errors.New("websocket close payload has an incomplete status code")
	}
	code := binary.BigEndian.Uint16(payload[:2])
	if !validCloseCode(code) {
		return fmt.Errorf("websocket close status code %d is invalid", code)
	}
	if !utf8.Valid(payload[2:]) {
		return errors.New("websocket close reason is not valid UTF-8")
	}
	return nil
}

func validCloseCode(code uint16) bool {
	if code >= 3000 && code <= 4999 {
		return true
	}
	if code < 1000 || code > 1014 {
		return false
	}
	switch code {
	case 1004, 1005, 1006:
		return false
	default:
		return true
	}
}

func headerHasToken(values []string, token string) bool {
	for _, value := range values {
		for _, candidate := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(candidate), token) {
				return true
			}
		}
	}
	return false
}

func acceptKey(key string) string {
	const magic = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	sum := sha1.Sum([]byte(key + magic))
	return base64.StdEncoding.EncodeToString(sum[:])
}
