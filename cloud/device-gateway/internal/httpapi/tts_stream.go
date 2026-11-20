package httpapi

import (
	"context"
	"sync"
	"time"

	"device-gateway/internal/audio"
)

const maxTTSStreamBytes = 64 << 20

// ttsStream is deliberately small: it is a one-consumer, append-only bridge
// from Agent's PCM chunks to the robot's single HTTP GET. The HTTP handler
// holds the response open until Close is called, producing chunked HTTP/1.1
// output without a Content-Length header.
type ttsStream struct {
	id          string
	contentType string
	header      []byte

	mu      sync.Mutex
	chunks  [][]byte
	bytes   int
	closed  bool
	changed chan struct{}
	trace   ttsStreamTrace
}

type ttsStreamTrace struct {
	SessionID          string
	DeviceID           string
	RunID              string
	TurnID             string
	OutputID           string
	DeliveryID         string
	Lane               string
	AudioEpoch         int64
	PlaybackGeneration uint64
}

func newTTSStream(id string, sampleRate, channels uint32) (*ttsStream, error) {
	header, err := audio.PCM16StreamingWAVHeader(int(sampleRate), int(channels))
	if err != nil {
		return nil, err
	}
	return &ttsStream{
		id:          id,
		contentType: "audio/wav",
		header:      header,
		changed:     make(chan struct{}),
	}, nil
}

func (s *ttsStream) Append(pcm []byte) bool {
	if s == nil || len(pcm) == 0 {
		return false
	}
	copyPCM := append([]byte(nil), pcm...)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if len(pcm) > maxTTSStreamBytes-s.bytes {
		return false
	}
	s.chunks = append(s.chunks, copyPCM)
	s.bytes += len(copyPCM)
	s.signalLocked()
	return true
}

func (s *ttsStream) AttachTrace(trace ttsStreamTrace) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trace.RunID == "" {
		s.trace = trace
	}
}

func (s *ttsStream) Trace() ttsStreamTrace {
	if s == nil {
		return ttsStreamTrace{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.trace
}

func (t ttsStreamTrace) fields(streamID string) map[string]any {
	return map[string]any{
		"stream_id":           streamID,
		"run_id":              t.RunID,
		"turn_id":             t.TurnID,
		"output_id":           t.OutputID,
		"delivery_id":         t.DeliveryID,
		"lane":                t.Lane,
		"audio_epoch":         t.AudioEpoch,
		"playback_generation": t.PlaybackGeneration,
		"device_id":           t.DeviceID,
		"gateway_session_id":  t.SessionID,
		"playback_chain":      "ls26_http_stream",
	}
}

func (s *ttsStream) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		s.signalLocked()
	}
}

func (s *ttsStream) signalLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// Next waits for chunk index and reports EOF only after the producer closes
// the stream. Returned PCM has already been copied by Append and is immutable.
func (s *ttsStream) Next(ctx context.Context, index int) ([]byte, int, bool) {
	for {
		s.mu.Lock()
		if index < len(s.chunks) {
			chunk := s.chunks[index]
			s.mu.Unlock()
			return chunk, index + 1, false
		}
		if s.closed {
			s.mu.Unlock()
			return nil, index, true
		}
		changed := s.changed
		s.mu.Unlock()

		select {
		case <-ctx.Done():
			return nil, index, true
		case <-changed:
		}
	}
}

type ttsStreamStore struct {
	mu      sync.RWMutex
	streams map[string]*ttsStream
}

func newTTSStreamStore() *ttsStreamStore {
	return &ttsStreamStore{streams: make(map[string]*ttsStream)}
}

func (s *ttsStreamStore) Create(sampleRate, channels uint32) (*ttsStream, error) {
	stream, err := newTTSStream(newID("tts-stream"), sampleRate, channels)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.streams[stream.id] = stream
	s.mu.Unlock()
	return stream, nil
}

func (s *ttsStreamStore) Get(id string) (*ttsStream, bool) {
	s.mu.RLock()
	stream, ok := s.streams[id]
	s.mu.RUnlock()
	return stream, ok
}

func (s *ttsStreamStore) RemoveWhenClosed(id string) {
	// Keep a completed stream briefly: the firmware may open the advertised URL
	// just after Agent sends its terminal event.
	time.AfterFunc(30*time.Second, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		stream := s.streams[id]
		if stream == nil {
			return
		}
		stream.mu.Lock()
		closed := stream.closed
		stream.mu.Unlock()
		if closed {
			delete(s.streams, id)
		}
	})
}
