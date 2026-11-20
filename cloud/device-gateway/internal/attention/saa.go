// Package attention observes a copy of ingress PCM. It never controls capture,
// ASR, interruption, playback, or the device lifecycle.
package attention

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

type Config struct {
	Broker, Token string
	Threshold     float64
}
type Key struct{ DeviceID, SessionID, StreamID string }
type Evidence struct {
	Class         int     `json:"class"`
	Samples       int     `json:"samples"`
	HumanSamples  int     `json:"human_samples"`
	DeviceSamples int     `json:"device_samples"`
	Confidence    float64 `json:"confidence"`
	Reason        string  `json:"reason"`
}
type prediction struct {
	start, end int64
	class      int
	confidence float64
}
type Manager struct {
	mu      sync.Mutex
	cfg     Config
	streams map[Key]*Stream
}
type Stream struct {
	mu               sync.Mutex
	key              Key
	cfg              Config
	ctx              context.Context
	cancel           context.CancelFunc
	queue            chan []byte
	sentMS           int64
	inputMS          int64
	inputBytes       int64
	lastPredictionMS int64
	predictions      []prediction
	valid            bool
	warmed           bool
	lastUsed         time.Time
}

func New(cfg Config) *Manager { return &Manager{cfg: cfg, streams: make(map[Key]*Stream)} }
func (m *Manager) Open(ctx context.Context, key Key) *Stream {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for k, s := range m.streams {
		s.mu.Lock()
		expired := now.Sub(s.lastUsed) > 2*time.Minute
		s.mu.Unlock()
		if expired {
			s.Close()
			delete(m.streams, k)
		}
	}
	if old := m.streams[key]; old != nil {
		old.Close()
	}
	if len(m.streams) >= 128 {
		return nil
	}
	child, cancel := context.WithCancel(ctx)
	s := &Stream{key: key, cfg: m.cfg, ctx: child, cancel: cancel, queue: make(chan []byte, 256), lastUsed: now}
	m.streams[key] = s
	go s.run()
	return s
}
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.streams {
		s.Close()
	}
	m.streams = make(map[Key]*Stream)
	return nil
}
func (s *Stream) Close() {
	if s != nil {
		s.mu.Lock()
		s.valid = false
		s.mu.Unlock()
		s.cancel()
	}
}

// Feed is bounded and non-blocking. A dropped chunk invalidates the observer:
// continuing with a compressed sample clock could assign another turn's label.
func (s *Stream) Feed(pcm []byte) {
	if s == nil || len(pcm) == 0 {
		return
	}
	select {
	case <-s.ctx.Done():
		return
	default:
	}
	s.mu.Lock()
	s.inputBytes += int64(len(pcm))
	s.inputMS = s.inputBytes / 32
	s.lastUsed = time.Now()
	s.mu.Unlock()
	select {
	case s.queue <- append([]byte(nil), pcm...):
	default:
		s.invalidate("audio_queue_overflow")
		s.cancel()
	}
}
func (s *Stream) log(phase, reason string, args ...any) {
	fields := []any{"keyword", "SAA_TRACE", "phase", phase, "device_id", s.key.DeviceID, "session_id", s.key.SessionID, "stream_id", s.key.StreamID, "reason", reason}
	slog.Info("SAA_TRACE "+phase, append(fields, args...)...)
}
func (s *Stream) invalidate(reason string) {
	s.mu.Lock()
	s.valid = false
	s.mu.Unlock()
	s.log("unavailable", reason)
}

// Snapshot never waits. The provider currently has no sample timestamps;
// received predictions are indexed by the sent-audio watermark (an estimate,
// not provider alignment). Strictly limit lookups to the supplied ASR span.
func (m *Manager) Snapshot(key Key, start, end int64) Evidence {
	m.mu.Lock()
	s := m.streams[key]
	m.mu.Unlock()
	if s == nil {
		return Evidence{Reason: "SAA_STREAM_MISSING"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.valid || time.Since(s.lastUsed) > 2*time.Minute {
		return Evidence{Reason: "SAA_STREAM_UNAVAILABLE"}
	}
	if !s.warmed {
		return Evidence{Reason: "SAA_WARMING_UP"}
	}
	if start < 0 || end <= start || end > s.inputMS+100 {
		return Evidence{Reason: "SAA_AUDIO_RANGE_MISSING"}
	}
	e := Evidence{Reason: "SAA_NO_SPEECH_EVIDENCE"}
	var human, device int64
	for _, p := range s.predictions {
		overlap := min(end, p.end) - max(start, p.start)
		if overlap <= 0 || (p.class != 1 && p.class != 2) {
			continue
		}
		e.Samples++
		e.Confidence += p.confidence
		if p.class == 2 {
			device += overlap
			e.DeviceSamples++
		} else {
			human += overlap
			e.HumanSamples++
		}
	}
	if e.Samples == 0 {
		return e
	}
	e.Confidence /= float64(e.Samples)
	// Sparse, tied or conflicting evidence must not strand a turn in silence.
	if human+device < 200 || human == device {
		e.Reason = "SAA_INCONCLUSIVE"
		return e
	}
	e.Class = 1
	if device > human {
		e.Class = 2
	}
	e.Reason = "SAA_OK"
	return e
}

func (s *Stream) run() {
	defer s.cancel()
	if err := s.connectAndRun(); err != nil {
		s.invalidate(err.Error())
	}
}
func (s *Stream) connectAndRun() error {
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	body := bytes.NewBufferString(`{"server_profile":"audio_only"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.cfg.Broker, "/")+"/allocate", body)
	if err != nil {
		return errors.New("allocate_invalid_url")
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return errors.New("allocate_connection_failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("allocate_http_%d", resp.StatusCode)
	}
	var target struct {
		URL string `json:"url"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&target) != nil {
		return errors.New("allocate_invalid_response")
	}
	u, err := url.Parse(target.URL)
	if err != nil || u.Scheme != "wss" || u.Host == "" || u.User != nil {
		return errors.New("allocate_invalid_websocket")
	}
	config, err := websocket.NewConfig(target.URL, "https://attentionlabs.ai")
	if err != nil {
		return errors.New("websocket_config_failed")
	}
	config.Protocol = []string{s.cfg.Token}
	conn, err := config.DialContext(ctx)
	if err != nil {
		return errors.New("websocket_connect_failed")
	}
	defer conn.Close()
	conn.MaxPayloadBytes = 8 << 20
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-s.ctx.Done():
			conn.Close()
		case <-finished:
		}
	}()
	if err := websocket.JSON.Send(conn, map[string]any{"action": "set_threshold", "value": s.cfg.Threshold}); err != nil {
		return errors.New("websocket_config_send_failed")
	}
	s.mu.Lock()
	s.valid = s.ctx.Err() == nil
	s.mu.Unlock()
	s.log("connected", "audio_only")
	readErr := make(chan error, 1)
	go func() { readErr <- s.read(conn) }()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var pending []byte
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case err := <-readErr:
			return err
		case <-ticker.C:
			conn.SetWriteDeadline(time.Now().Add(time.Second))
			if websocket.JSON.Send(conn, map[string]any{"action": "ping", "ts": float64(time.Now().UnixMilli())}) != nil {
				return errors.New("heartbeat_send_failed")
			}
		case pcm := <-s.queue:
			pending = append(pending, pcm...)
			for len(pending) >= 3200 {
				conn.SetWriteDeadline(time.Now().Add(time.Second))
				if websocket.Message.Send(conn, append([]byte{1}, pending[:3200]...)) != nil {
					return errors.New("audio_send_failed")
				}
				pending = pending[3200:]
				s.mu.Lock()
				s.sentMS += 100
				s.mu.Unlock()
			}
		}
	}
}
func (s *Stream) read(conn *websocket.Conn) error {
	for {
		conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		var event struct {
			Type       string  `json:"type"`
			Class      *int    `json:"class"`
			Display    *int    `json:"display_class"`
			Confidence float64 `json:"confidence"`
			Responding bool    `json:"responding"`
		}
		if websocket.JSON.Receive(conn, &event) != nil {
			return errors.New("websocket_receive_failed")
		}
		if event.Type == "error" {
			return errors.New("provider_error")
		}
		if event.Type == "warmup_complete" {
			s.mu.Lock()
			s.warmed = true
			s.mu.Unlock()
			s.log("warmup_complete", "ready")
			continue
		}
		if event.Type != "prediction" {
			continue
		}
		cls := event.Display
		if cls == nil {
			cls = event.Class
		}
		if cls == nil || *cls < 0 || *cls > 2 || event.Responding {
			continue
		}
		s.mu.Lock()
		if !s.warmed {
			s.mu.Unlock()
			continue
		}
		end := s.sentMS
		start := max(s.lastPredictionMS, end-500)
		s.lastPredictionMS = end
		if end > start {
			s.predictions = append(s.predictions, prediction{start, end, *cls, event.Confidence})
			if len(s.predictions) > 2400 {
				s.predictions = append([]prediction(nil), s.predictions[len(s.predictions)-2400:]...)
			}
		}
		s.mu.Unlock()
		s.log("prediction", "client_audio_watermark_estimate", "class", *cls, "confidence", event.Confidence, "start_ms", start, "end_ms", end)
	}
}
