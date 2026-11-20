package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"golang.org/x/net/websocket"
	"google.golang.org/protobuf/proto"
)

const (
	easyTurnV2SampleRate        = 16000
	easyTurnV2BytesPerSample    = 2
	easyTurnV2FrameDuration     = 80 * time.Millisecond
	easyTurnV2FrameBytes        = easyTurnV2SampleRate * easyTurnV2BytesPerSample * int(easyTurnV2FrameDuration/time.Millisecond) / 1000
	easyTurnV2QueueCapacity     = 8
	easyTurnV2MaxResponseBytes  = 16 << 10
	easyTurnV2DialTimeout       = 1500 * time.Millisecond
	easyTurnV2WriteTimeout      = time.Second
	easyTurnV2ReconnectDelay    = 500 * time.Millisecond
	easyTurnV2BlockedWindowKeep = 16
)

// easyTurnV2WireEvent intentionally contains only the playback-control fields
// exposed by V2. Gateway's existing ASR, semantic EOU and LLM submission paths
// continue to own all transcript handling.
type easyTurnV2WireEvent struct {
	Type            string `json:"type"`
	UtteranceID     uint64 `json:"utterance_id"`
	ShouldInterrupt bool   `json:"should_interrupt"`
	Final           bool   `json:"final"`
	Text            string `json:"text"`
	Code            string `json:"code"`
	Retryable       bool   `json:"retryable"`
}

type queuedEasyTurnV2Frame struct {
	windowID int64
	pcm      []byte
}

type receivedEasyTurnV2Event struct {
	event easyTurnV2WireEvent
	err   error
}

type easyTurnV2Control struct {
	windowID               int64
	resetAfterInterruption bool
}

// streamingEasyTurnV2 is an isolated best-effort sidecar. Its queues and
// socket never backpressure microphone forwarding to Agent Service.
type streamingEasyTurnV2 struct {
	ctx      context.Context
	cancel   context.CancelFunc
	endpoint string
	origin   string
	frames   chan queuedEasyTurnV2Frame
	controls chan easyTurnV2Control
	done     chan struct{}

	mu             sync.Mutex
	inputWindowID  int64
	inputRemainder []byte
	blockedWindows map[int64]struct{}
	resetGate      bool

	onDecision    func(int64, easyTurnV2WireEvent)
	onFrameSent   func(int64, int, time.Time)
	onReset       func(int64, string)
	onUnavailable func(error)
	closeOnce     sync.Once
}

func newStreamingEasyTurnV2(
	parent context.Context,
	endpoint string,
	onDecision func(int64, easyTurnV2WireEvent),
	onFrameSent func(int64, int, time.Time),
	onReset func(int64, string),
	onUnavailable func(error),
) (*streamingEasyTurnV2, error) {
	endpoint, origin, err := easyTurnV2WebSocketEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	if endpoint == "" {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(parent)
	stream := &streamingEasyTurnV2{
		ctx: ctx, cancel: cancel, endpoint: endpoint, origin: origin,
		frames:   make(chan queuedEasyTurnV2Frame, easyTurnV2QueueCapacity),
		controls: make(chan easyTurnV2Control, easyTurnV2QueueCapacity), done: make(chan struct{}),
		blockedWindows: make(map[int64]struct{}), onDecision: onDecision, onFrameSent: onFrameSent, onReset: onReset, onUnavailable: onUnavailable,
	}
	go stream.run()
	return stream, nil
}

func easyTurnV2WebSocketEndpoint(value string) (string, string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", "", nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return "", "", errors.New("invalid Easy-Turn V2 URL")
	}
	originScheme := "http"
	switch strings.ToLower(parsed.Scheme) {
	case "ws":
	case "wss":
		originScheme = "https"
	default:
		return "", "", errors.New("Easy-Turn V2 URL must use ws or wss")
	}
	parsed.Fragment = ""
	return parsed.String(), originScheme + "://" + parsed.Host, nil
}

// Enqueue repacks arbitrary Gateway PCM packet sizes into V2's recommended
// 80 ms binary frames. It returns immediately even when the remote service is
// unavailable or its bounded queue is full.
func (s *streamingEasyTurnV2) Enqueue(windowID int64, pcm []byte) (accepted bool, replacedFrames int) {
	if s == nil || s.ctx == nil || windowID <= 0 || len(pcm) == 0 {
		return false, 0
	}

	var frames []queuedEasyTurnV2Frame
	s.mu.Lock()
	if _, blocked := s.blockedWindows[windowID]; blocked {
		s.mu.Unlock()
		return false, 0
	}
	if s.inputWindowID != windowID {
		s.inputWindowID = windowID
		s.inputRemainder = nil
	}
	s.inputRemainder = append(s.inputRemainder, pcm...)
	// The PCM has been accepted into the sidecar even when it has not yet
	// accumulated a complete 80 ms V2 frame. Treat that normal buffering as a
	// success so 20 ms device packets do not generate misleading drop logs.
	accepted = true
	for len(s.inputRemainder) >= easyTurnV2FrameBytes {
		frame := queuedEasyTurnV2Frame{
			windowID: windowID,
			pcm:      append([]byte(nil), s.inputRemainder[:easyTurnV2FrameBytes]...),
		}
		frames = append(frames, frame)
		s.inputRemainder = s.inputRemainder[easyTurnV2FrameBytes:]
	}
	s.mu.Unlock()

	for _, frame := range frames {
		for {
			select {
			case <-s.ctx.Done():
				return accepted, replacedFrames
			case s.frames <- frame:
				accepted = true
				goto sent
			default:
			}
			// Retain fresh audio for the decision sidecar while deliberately
			// discarding only its oldest queued frame. Agent ASR never shares
			// this queue.
			select {
			case <-s.ctx.Done():
				return accepted, replacedFrames
			case <-s.frames:
				replacedFrames++
			default:
			}
		}
	sent:
	}
	return accepted, replacedFrames
}

// Suspend immediately fences the interrupted playback window. It deliberately
// does not reset the remote V2 state: the matching ASR final must first enter
// Gateway's normal EOU/LLM path, as required by the V2 protocol.
func (s *streamingEasyTurnV2) Suspend(windowID int64) {
	if s == nil || windowID <= 0 {
		return
	}
	s.mu.Lock()
	s.blockedWindows[windowID] = struct{}{}
	if s.inputWindowID == windowID {
		s.inputRemainder = nil
	}
	if len(s.blockedWindows) > easyTurnV2BlockedWindowKeep {
		for id := range s.blockedWindows {
			if id != windowID {
				delete(s.blockedWindows, id)
				break
			}
		}
	}
	s.mu.Unlock()
}

// ResetAfterInterruption is called after Gateway handles an ASR endpoint or
// accepts a replacement Phase6 input and retires the old playback owner.
// It is asynchronous so reset latency can never delay Agent TTFT.
func (s *streamingEasyTurnV2) ResetAfterInterruption(windowID int64) {
	if s == nil || windowID <= 0 {
		return
	}
	// Install the gate before queueing the worker command. This closes the
	// select-loop race where a fresh TTS frame could otherwise be sent between
	// ASR completion and the worker receiving its reset control.
	s.mu.Lock()
	s.resetGate = true
	s.mu.Unlock()
	control := easyTurnV2Control{windowID: windowID, resetAfterInterruption: true}
	select {
	case <-s.ctx.Done():
		return
	case s.controls <- control:
		return
	default:
		// A reset must not be lost merely because the optional sidecar worker is
		// briefly sending a frame. Do not block the ASR/LLM caller on that work.
		go func() {
			select {
			case <-s.ctx.Done():
			case s.controls <- control:
			}
		}()
	}
}

func (s *streamingEasyTurnV2) resetGateActive() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	active := s.resetGate
	s.mu.Unlock()
	return active
}

func (s *streamingEasyTurnV2) clearResetGate() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.resetGate = false
	s.mu.Unlock()
}

func (s *streamingEasyTurnV2) frameBlocked(windowID int64) bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	_, blocked := s.blockedWindows[windowID]
	s.mu.Unlock()
	return blocked
}

func (s *streamingEasyTurnV2) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.cancel()
		<-s.done
	})
}

func (s *streamingEasyTurnV2) run() {
	defer close(s.done)

	var (
		connection    *websocket.Conn
		received      <-chan receivedEasyTurnV2Event
		receiveClose  context.CancelFunc
		ready         bool
		currentWindow int64
		desiredWindow int64
		resetPending  bool
		resetRequired bool
		resetWindowID int64
		pending       []queuedEasyTurnV2Frame
		retryAt       time.Time
		unavailable   bool
	)
	closeConnection := func() {
		if receiveClose != nil {
			receiveClose()
		}
		if connection != nil {
			_ = connection.Close()
		}
		connection = nil
		received = nil
		receiveClose = nil
		ready = false
		currentWindow = 0
		resetPending = false
		resetRequired = false
		resetWindowID = 0
		s.clearResetGate()
	}
	defer closeConnection()
	discardFrames := func() {
		for {
			select {
			case <-s.frames:
			default:
				return
			}
		}
	}
	notifyUnavailable := func(cause error) {
		if unavailable || s.ctx.Err() != nil || s.onUnavailable == nil {
			return
		}
		unavailable = true
		s.onUnavailable(cause)
	}
	markUnavailable := func(cause error) {
		closeConnection()
		discardFrames()
		pending = nil
		desiredWindow = 0
		retryAt = time.Now().Add(easyTurnV2ReconnectDelay)
		notifyUnavailable(cause)
	}
	startConnection := func() bool {
		if delay := time.Until(retryAt); delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-s.ctx.Done():
				return false
			case <-timer.C:
			}
		}
		var err error
		connection, err = s.dial()
		if err != nil {
			markUnavailable(fmt.Errorf("dial Easy-Turn V2: %w", err))
			return false
		}
		unavailable = false
		receiveClose, received = startEasyTurnV2Receiver(s.ctx, connection)
		return true
	}
	sendReset := func() error {
		if connection == nil {
			return errors.New("Easy-Turn V2 connection is unavailable")
		}
		return sendEasyTurnV2Control(connection, map[string]string{"type": "reset"})
	}
	sendFrame := func(frame queuedEasyTurnV2Frame) error {
		if connection == nil {
			return errors.New("Easy-Turn V2 connection is unavailable")
		}
		_ = connection.SetWriteDeadline(time.Now().Add(easyTurnV2WriteTimeout))
		err := websocket.Message.Send(connection, frame.pcm)
		_ = connection.SetWriteDeadline(time.Time{})
		return err
	}
	flushPending := func() bool {
		if !ready || resetPending || resetRequired || s.resetGateActive() || desiredWindow <= 0 || currentWindow != desiredWindow {
			return true
		}
		for len(pending) > 0 {
			frame := pending[0]
			pending[0] = queuedEasyTurnV2Frame{}
			pending = pending[1:]
			if frame.windowID != currentWindow || s.frameBlocked(frame.windowID) {
				continue
			}
			if err := sendFrame(frame); err != nil {
				markUnavailable(fmt.Errorf("send Easy-Turn V2 PCM: %w", err))
				return false
			}
			if s.onFrameSent != nil {
				s.onFrameSent(frame.windowID, len(frame.pcm), time.Now())
			}
		}
		return true
	}
	beginWindow := func(windowID int64) bool {
		if windowID <= 0 || s.frameBlocked(windowID) {
			return true
		}
		if desiredWindow != windowID {
			desiredWindow = windowID
			pending = nil
		}
		if !ready || resetPending || resetRequired || s.resetGateActive() {
			return true
		}
		if currentWindow == desiredWindow {
			return true
		}
		// A false V2 result intentionally keeps the same remote context. New
		// local playback windows therefore do not issue reset; only a confirmed
		// interruption reaches the reset path below.
		currentWindow = desiredWindow
		return true
	}

	for {
		select {
		case <-s.ctx.Done():
			return
		case control := <-s.controls:
			if !control.resetAfterInterruption {
				continue
			}
			if control.windowID == currentWindow {
				currentWindow = 0
			}
			if control.windowID == desiredWindow || s.frameBlocked(control.windowID) {
				if desiredWindow == control.windowID {
					desiredWindow = 0
				}
				// Preserve a fresh playback window that may have been queued in
				// the tiny interval between the ASR completion and this worker
				// consuming its reset command. Only PCM from the interrupted
				// window is invalid after reset.
				retained := pending[:0]
				for _, frame := range pending {
					if frame.windowID != control.windowID {
						retained = append(retained, frame)
					}
				}
				pending = retained
			}
			// Do not send any additional PCM until the server confirms this reset.
			// A newly-started TTS window may arrive while the acknowledgement is in
			// flight; it remains pending and is flushed only after that ack.
			resetRequired = true
			resetWindowID = control.windowID
			if ready && !resetPending {
				if err := sendReset(); err != nil {
					markUnavailable(fmt.Errorf("reset Easy-Turn V2 after interruption: %w", err))
					continue
				}
				resetPending = true
				if s.onReset != nil {
					s.onReset(resetWindowID, "requested")
				}
			}
		case result, ok := <-received:
			if !ok {
				markUnavailable(errors.New("Easy-Turn V2 response stream closed"))
				continue
			}
			if result.err != nil {
				markUnavailable(fmt.Errorf("receive Easy-Turn V2 event: %w", result.err))
				continue
			}
			event := result.event
			switch event.Type {
			case "ready":
				ready = true
				if resetRequired && !resetPending {
					if err := sendReset(); err != nil {
						markUnavailable(fmt.Errorf("reset Easy-Turn V2 after ready: %w", err))
						continue
					}
					resetPending = true
					if s.onReset != nil {
						s.onReset(resetWindowID, "requested")
					}
				} else if desiredWindow > 0 && !s.frameBlocked(desiredWindow) && currentWindow != desiredWindow && !resetPending && !s.resetGateActive() {
					currentWindow = desiredWindow
					flushPending()
				}
			case "reset":
				if resetPending {
					resetPending = false
					resetRequired = false
					if s.onReset != nil {
						s.onReset(resetWindowID, "acknowledged")
					}
					resetWindowID = 0
					s.clearResetGate()
					if desiredWindow > 0 && !s.frameBlocked(desiredWindow) {
						currentWindow = desiredWindow
						flushPending()
					}
				}
			case "interrupt", "result":
				if s.onDecision != nil {
					s.onDecision(currentWindow, event)
				}
			case "error":
				notifyUnavailable(fmt.Errorf("Easy-Turn V2 service error: %s", strings.TrimSpace(event.Code)))
			}
		case frame := <-s.frames:
			if s.frameBlocked(frame.windowID) {
				continue
			}
			if connection == nil && !startConnection() {
				// The frame is V2-only and must never delay or affect ordinary
				// audio forwarding. A later playback PCM frame will retry.
				continue
			}
			if !beginWindow(frame.windowID) {
				continue
			}
			if frame.windowID == desiredWindow {
				pending = append(pending, frame)
			}
			flushPending()
		}
	}
}

func (s *streamingEasyTurnV2) dial() (*websocket.Conn, error) {
	config, err := websocket.NewConfig(s.endpoint, s.origin)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, easyTurnV2DialTimeout)
	defer cancel()
	connection, err := config.DialContext(ctx)
	if err != nil {
		return nil, err
	}
	connection.MaxPayloadBytes = easyTurnV2MaxResponseBytes
	return connection, nil
}

func startEasyTurnV2Receiver(parent context.Context, connection *websocket.Conn) (context.CancelFunc, <-chan receivedEasyTurnV2Event) {
	ctx, cancel := context.WithCancel(parent)
	results := make(chan receivedEasyTurnV2Event, 1)
	go func() {
		defer close(results)
		for {
			var event easyTurnV2WireEvent
			if err := websocket.JSON.Receive(connection, &event); err != nil {
				select {
				case results <- receivedEasyTurnV2Event{err: err}:
				case <-ctx.Done():
				}
				return
			}
			select {
			case results <- receivedEasyTurnV2Event{event: event}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return cancel, results
}

func sendEasyTurnV2Control(connection *websocket.Conn, value map[string]string) error {
	if connection == nil {
		return errors.New("Easy-Turn V2 connection is unavailable")
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_ = connection.SetWriteDeadline(time.Now().Add(easyTurnV2WriteTimeout))
	err = websocket.Message.Send(connection, string(payload))
	_ = connection.SetWriteDeadline(time.Time{})
	return err
}

func (s *Session) easyTurnV2PlaybackInterruptEnabled() bool {
	return s != nil && s.server != nil && strings.TrimSpace(s.server.config.EasyTurnV2URL) != ""
}

// Local playback windows fence delayed V2 decisions. They are intentionally
// distinct from remote reset boundaries: a remote reset happens only after a
// confirmed interruption has reached the normal ASR dialogue path.
func (s *Session) advanceEasyTurnV2PlaybackWindowLocked() int64 {
	s.easyTurnV2DeferredASR = nil
	s.easyTurnV2DeferredWindowID = 0
	s.easyTurnV2DeferredAudioEpoch = 0
	s.easyTurnV2DeferredAt = time.Time{}
	s.easyTurnV2WindowID++
	if s.easyTurnV2WindowID <= 0 {
		s.easyTurnV2WindowID = 1
	}
	s.easyTurnV2WindowRunID = strings.TrimSpace(s.agentRunID)
	s.easyTurnV2WindowRunGen = s.agentGeneration
	s.easyTurnV2WindowPlayGen = s.playbackGeneration
	s.easyTurnV2WindowAudioEpoch = s.audioEpoch
	s.easyTurnV2InputStartedAt = time.Time{}
	s.easyTurnV2FirstFrameSentAt = time.Time{}
	s.easyTurnV2FramesSent = 0
	return s.easyTurnV2WindowID
}

func (s *Session) advanceEasyTurnV2PlaybackWindowForInterruptionLocked() int64 {
	s.easyTurnV2WindowID++
	if s.easyTurnV2WindowID <= 0 {
		s.easyTurnV2WindowID = 1
	}
	s.easyTurnV2WindowRunID = strings.TrimSpace(s.agentRunID)
	s.easyTurnV2WindowRunGen = s.agentGeneration
	s.easyTurnV2WindowPlayGen = s.playbackGeneration
	s.easyTurnV2WindowAudioEpoch = s.audioEpoch
	s.easyTurnV2InputStartedAt = time.Time{}
	s.easyTurnV2FirstFrameSentAt = time.Time{}
	s.easyTurnV2FramesSent = 0
	return s.easyTurnV2WindowID
}

func (s *Session) ensureEasyTurnV2PlaybackWindowLocked() int64 {
	if s.easyTurnV2WindowID <= 0 ||
		s.easyTurnV2WindowRunID != strings.TrimSpace(s.agentRunID) ||
		s.easyTurnV2WindowRunGen != s.agentGeneration ||
		s.easyTurnV2WindowPlayGen != s.playbackGeneration ||
		s.easyTurnV2WindowAudioEpoch != s.audioEpoch {
		return s.advanceEasyTurnV2PlaybackWindowLocked()
	}
	return s.easyTurnV2WindowID
}

// easyTurnV2RunOutputInFlightLocked reports whether a decision still belongs
// to the Agent output lifecycle that opened its Easy-Turn window. Physical
// playback may be briefly idle between sentence deliveries even though the
// same Run is still generating or has queued TTS. That gap remains
// interruptible until the delivery worker settles the Run and clears it.
func (s *Session) easyTurnV2RunOutputInFlightLocked(windowID int64) bool {
	if !s.easyTurnV2WindowOwnerMatchesLocked(windowID) {
		return false
	}
	runID := strings.TrimSpace(s.easyTurnV2WindowRunID)
	return runID != "" && !s.isInterruptedPlaybackRunLocked(runID)
}

func (s *Session) easyTurnV2WindowOwnerMatchesLocked(windowID int64) bool {
	return windowID > 0 && s.easyTurnV2WindowID == windowID &&
		s.easyTurnV2WindowRunID == strings.TrimSpace(s.agentRunID) &&
		s.easyTurnV2WindowRunGen == s.agentGeneration &&
		s.easyTurnV2WindowPlayGen == s.playbackGeneration &&
		s.easyTurnV2WindowAudioEpoch == s.audioEpoch
}

func (s *Session) configureEasyTurnV2() error {
	if !s.easyTurnV2PlaybackInterruptEnabled() {
		return nil
	}
	stream, err := newStreamingEasyTurnV2(
		s.Context, s.server.config.EasyTurnV2URL, s.handleEasyTurnV2Decision, s.observeEasyTurnV2FrameSent,
		s.observeEasyTurnV2Reset, s.markEasyTurnV2Unavailable,
	)
	if err != nil {
		return err
	}
	s.easyTurnV2Mu.Lock()
	s.easyTurnV2 = stream
	s.easyTurnV2Mu.Unlock()
	s.server.log(s.Context, "device_gateway.easy_turn_v2.configured", s.ID, map[string]any{
		"endpoint": s.server.config.EasyTurnV2URL, "sample_rate": easyTurnV2SampleRate,
		"encoding": "pcm_s16le", "frame_ms": easyTurnV2FrameDuration.Milliseconds(),
	})
	return nil
}

func (s *Session) currentEasyTurnV2() *streamingEasyTurnV2 {
	if s == nil {
		return nil
	}
	s.easyTurnV2Mu.Lock()
	stream := s.easyTurnV2
	s.easyTurnV2Mu.Unlock()
	return stream
}

func (s *Session) closeEasyTurnV2() {
	if stream := s.currentEasyTurnV2(); stream != nil {
		stream.Close()
	}
}

// enqueueEasyTurnV2PCM only forwards audio while Gateway has an active TTS
// playback window. It never changes ordinary PCM forwarding or VAD admission.
func (s *Session) enqueueEasyTurnV2PCM(pcm []byte) {
	if s == nil || len(pcm) == 0 {
		return
	}
	stream := s.currentEasyTurnV2()
	if stream == nil {
		return
	}
	now := time.Now()
	var inputStartedFields map[string]any
	s.agentStateMu.Lock()
	alreadyInterrupted := !s.easyTurnV2BargeInUntil.IsZero() && now.Before(s.easyTurnV2BargeInUntil) &&
		s.easyTurnV2BargeInAudioEpoch == s.audioEpoch
	active := s.playbackActiveLocked(now) && !s.playbackEarlySilenced && !s.playbackLocalInterruptPending && !alreadyInterrupted
	windowID := int64(0)
	if active {
		windowID = s.ensureEasyTurnV2PlaybackWindowLocked()
		if s.easyTurnV2InputStartedAt.IsZero() {
			s.easyTurnV2InputStartedAt = now
			inputStartedFields = map[string]any{
				"window_id": windowID, "audio_epoch": s.audioEpoch,
				"playback_generation": s.playbackGeneration, "input_pcm_bytes": len(pcm),
			}
		}
	}
	s.agentStateMu.Unlock()
	if windowID <= 0 {
		return
	}
	if inputStartedFields != nil {
		s.server.trace(s.Context, "device_gateway.easy_turn_v2.playback_input_started", s.ID, inputStartedFields)
	}
	accepted, replaced := stream.Enqueue(windowID, pcm)
	if replaced > 0 && s.server != nil {
		s.server.trace(s.Context, "device_gateway.easy_turn_v2.backpressure", s.ID, map[string]any{
			"replaced_frames": replaced, "frame_ms": easyTurnV2FrameDuration.Milliseconds(),
		})
	}
	if !accepted && s.server != nil {
		s.server.trace(s.Context, "device_gateway.easy_turn_v2.frame_not_enqueued", s.ID, map[string]any{
			"window_id": windowID,
		})
	}
}

func (s *Session) observeEasyTurnV2FrameSent(windowID int64, pcmBytes int, sentAt time.Time) {
	if s == nil || s.server == nil || windowID <= 0 || sentAt.IsZero() {
		return
	}
	s.agentStateMu.Lock()
	if s.easyTurnV2WindowID != windowID {
		s.agentStateMu.Unlock()
		return
	}
	s.easyTurnV2FramesSent++
	frameNumber := s.easyTurnV2FramesSent
	inputStartedAt := s.easyTurnV2InputStartedAt
	firstFrame := s.easyTurnV2FirstFrameSentAt.IsZero()
	if firstFrame {
		s.easyTurnV2FirstFrameSentAt = sentAt
	}
	audioEpoch := s.audioEpoch
	playbackGeneration := s.playbackGeneration
	s.agentStateMu.Unlock()
	if !firstFrame {
		return
	}
	fields := map[string]any{
		"window_id": windowID, "audio_epoch": audioEpoch, "playback_generation": playbackGeneration,
		"pcm_bytes": pcmBytes, "frame_ms": easyTurnV2FrameDuration.Milliseconds(), "frame_number": frameNumber,
	}
	if !inputStartedAt.IsZero() {
		fields["input_to_first_frame_ms"] = durationMS(sentAt.Sub(inputStartedAt))
	}
	s.server.trace(s.Context, "device_gateway.easy_turn_v2.first_pcm_frame_sent", s.ID, fields)
	s.server.latency(s.Context, "easy_turn_v2", "first_pcm_frame_sent", s.ID, fields)
}

func (s *Session) markEasyTurnV2Unavailable(err error) {
	if s == nil || s.server == nil || err == nil {
		return
	}
	s.server.warn(s.Context, "device_gateway.easy_turn_v2.unavailable", s.ID, map[string]any{
		"error": err.Error(), "normal_dialogue_unchanged": true,
	})
}

func (s *Session) observeEasyTurnV2Reset(windowID int64, phase string) {
	if s == nil || s.server == nil || windowID <= 0 {
		return
	}
	now := time.Now()
	fields := map[string]any{"window_id": windowID}
	s.agentStateMu.Lock()
	switch phase {
	case "requested":
		s.easyTurnV2ResetWindowID = windowID
		s.easyTurnV2ResetRequestedAt = now
	case "acknowledged":
		if s.easyTurnV2ResetWindowID == windowID && !s.easyTurnV2ResetRequestedAt.IsZero() {
			fields["reset_ack_ms"] = durationMS(now.Sub(s.easyTurnV2ResetRequestedAt))
		}
		s.easyTurnV2ResetWindowID = 0
		s.easyTurnV2ResetRequestedAt = time.Time{}
	}
	s.agentStateMu.Unlock()
	if phase == "acknowledged" {
		s.server.trace(s.Context, "device_gateway.easy_turn_v2.reset_acknowledged", s.ID, fields)
		s.server.latency(s.Context, "easy_turn_v2", "reset_acknowledged", s.ID, fields)
		return
	}
	s.server.trace(s.Context, "device_gateway.easy_turn_v2.reset_requested", s.ID, fields)
}

// handleEasyTurnV2Decision is the only new source that may call the existing
// device playback stop path. A false decision is purely observational. A true
// decision immediately stops the matching active playback without waiting for
// local VAD, ASR or semantic admission. Those systems keep their dialogue roles
// but cannot authorize or veto a playback interruption.
func (s *Session) handleEasyTurnV2Decision(windowID int64, event easyTurnV2WireEvent) {
	if s == nil || s.server == nil || (event.Type != "interrupt" && event.Type != "result") {
		return
	}
	s.debugInputMu.RLock()
	defer s.debugInputMu.RUnlock()
	if s.debugVoiceBlocked() {
		return
	}
	now := time.Now()
	s.agentStateMu.Lock()
	inputStartedAt := s.easyTurnV2InputStartedAt
	firstFrameSentAt := s.easyTurnV2FirstFrameSentAt
	framesSent := s.easyTurnV2FramesSent
	audioEpoch := s.audioEpoch
	playbackGeneration := s.playbackGeneration
	currentWindowID := s.easyTurnV2WindowID
	ownerMatches := s.easyTurnV2WindowOwnerMatchesLocked(windowID)
	physicalPlaybackActive := s.playbackActiveLocked(now)
	runOutputInFlight := s.easyTurnV2RunOutputInFlightLocked(windowID)
	fields := map[string]any{
		"event_type": event.Type, "utterance_id": event.UtteranceID,
		"should_interrupt": event.ShouldInterrupt, "final": event.Final,
		"result_text": event.Text, "result_text_bytes": len(event.Text),
		"window_id": windowID, "current_window_id": currentWindowID,
		"audio_epoch": audioEpoch, "playback_generation": playbackGeneration,
		"frames_sent": framesSent, "physical_playback_active": physicalPlaybackActive,
		"run_output_in_flight": runOutputInFlight,
		"window_owner_matches": ownerMatches,
		"window_run_id":        s.easyTurnV2WindowRunID, "current_run_id": s.agentRunID,
		"window_playback_generation": s.easyTurnV2WindowPlayGen,
	}
	if !inputStartedAt.IsZero() {
		fields["input_to_model_event_ms"] = durationMS(now.Sub(inputStartedAt))
	}
	if !firstFrameSentAt.IsZero() {
		fields["first_frame_to_model_event_ms"] = durationMS(now.Sub(firstFrameSentAt))
	}
	windowMatches := currentWindowID == windowID
	if !event.ShouldInterrupt {
		s.agentStateMu.Unlock()
		if !windowMatches {
			fields["disposition"] = "ignored_stale_or_inactive_playback"
		} else {
			fields["disposition"] = "continue_playback"
		}
		s.server.trace(s.Context, "device_gateway.easy_turn_v2.model_event", s.ID, fields)
		s.server.latency(s.Context, "easy_turn_v2", "model_event", s.ID, fields)
		return
	}

	active := (physicalPlaybackActive || runOutputInFlight) && !s.playbackEarlySilenced &&
		!s.playbackLocalInterruptPending && ownerMatches
	runID := strings.TrimSpace(s.easyTurnV2WindowRunID)
	runGeneration := s.easyTurnV2WindowRunGen
	var deferredASR *agentv1.AudioStreamEvent
	deferredMatches := s.easyTurnV2DeferredASR != nil && s.easyTurnV2DeferredWindowID == windowID &&
		s.easyTurnV2DeferredAudioEpoch == audioEpoch && time.Since(s.easyTurnV2DeferredAt) <= 35*time.Second
	semanticHandoff := !active && ownerMatches && deferredMatches
	if active || semanticHandoff {
		// This one-shot marker lets the ordinary final-ASR submission path
		// supersede the cancelled turn. It is not an ASR stop condition.
		s.easyTurnV2BargeInUntil = now.Add(35 * time.Second)
		s.easyTurnV2BargeInStartedAt = now
		s.easyTurnV2BargeInAudioEpoch = audioEpoch
		s.easyTurnV2BargeInWindowID = windowID
		if deferredMatches {
			deferredASR = proto.Clone(s.easyTurnV2DeferredASR).(*agentv1.AudioStreamEvent)
			if result := deferredASR.GetAsr(); result != nil {
				s.easyTurnV2BargeInDeferredID = strings.TrimSpace(result.GetUtteranceId())
				s.easyTurnV2BargeInDeferredRev = result.GetRevision()
				s.easyTurnV2BargeInDeferredAtMS = result.GetObservedUnixMs()
			}
			s.easyTurnV2DeferredASR = nil
			s.easyTurnV2DeferredWindowID = 0
			s.easyTurnV2DeferredAudioEpoch = 0
			s.easyTurnV2DeferredAt = time.Time{}
		}
	}
	var stopGeneration uint64
	var cancelled []*agentv1.TtsText
	var pcmCancels []pendingPCMStreamCancel
	if active {
		stopGeneration, cancelled, pcmCancels = s.advanceLocalPlaybackGenerationLocked("easy_turn_v2_should_interrupt", "", runID)
	}
	s.agentStateMu.Unlock()
	if !active {
		if semanticHandoff {
			fields["disposition"] = "accepted_asr_handoff_without_active_output"
			fields["deferred_asr_released"] = true
			s.server.trace(s.Context, "device_gateway.easy_turn_v2.model_event", s.ID, fields)
			s.server.latency(s.Context, "easy_turn_v2", "model_event", s.ID, fields)
			if stream := s.currentEasyTurnV2(); stream != nil {
				stream.Suspend(windowID)
			}
			go s.resetEasyTurnV2AfterBargeInTimeout(windowID, audioEpoch)
			go s.handleAgentAudioEvent(deferredASR)
			return
		}
		fields["disposition"] = "ignored_stale_or_inactive_playback"
		fields["reset_requested"] = true
		s.server.trace(s.Context, "device_gateway.easy_turn_v2.model_event", s.ID, fields)
		s.server.latency(s.Context, "easy_turn_v2", "model_event", s.ID, fields)
		// A terminal true result closes the remote utterance even when its local
		// playback owner has already settled. Reset it before accepting another
		// window; otherwise subsequent PCM can be attached to a completed remote
		// decision and no further true/false events are emitted.
		if stream := s.currentEasyTurnV2(); stream != nil {
			stream.ResetAfterInterruption(windowID)
		}
		return
	}

	fields["disposition"] = "accepted_stop"
	s.server.trace(s.Context, "device_gateway.easy_turn_v2.model_event", s.ID, fields)
	s.server.latency(s.Context, "easy_turn_v2", "model_event", s.ID, fields)
	if stream := s.currentEasyTurnV2(); stream != nil {
		stream.Suspend(windowID)
	}
	// A missing ASR endpoint must not leave the sidecar permanently fenced.
	// This is a recovery guard only; normal reset is triggered after the ASR
	// final is handed to Agent below.
	go s.resetEasyTurnV2AfterBargeInTimeout(windowID, audioEpoch)
	stopStartedAt := time.Now()
	followupWindowReset := s.resetFollowupWindowAfterPlaybackInterruption(stopStartedAt, windowID, audioEpoch, runID)
	s.logLocalPlaybackGeneration("easy_turn_v2_should_interrupt", stopGeneration, len(cancelled))
	s.cancelSentenceSchedules(stopGeneration)
	s.dispatchPlaybackInterruption("", "easy_turn_v2_should_interrupt", stopGeneration, cancelled, pcmCancels, s.server.config.Phase6Gateway.Cutover())
	stopFields := map[string]any{
		"window_id": windowID, "utterance_id": event.UtteranceID,
		"model_event_to_stop_ms": durationMS(time.Since(stopStartedAt)),
		"should_interrupt":       true, "playback_generation_before_stop": playbackGeneration,
		"followup_window_reset": followupWindowReset,
	}
	s.server.trace(s.Context, "device_gateway.easy_turn_v2.playback_stop_dispatched", s.ID, stopFields)
	s.server.latency(s.Context, "easy_turn_v2", "playback_stop_dispatched", s.ID, stopFields)
	if runtime := s.voiceAgentSession(); runtime != nil && runID != "" && runGeneration > 0 {
		go s.cancelAgentRun(runtime, runID, runGeneration, "EASY_TURN_V2_SHOULD_INTERRUPT")
	}
	if deferredASR != nil {
		s.server.log(s.Context, "device_gateway.easy_turn_v2.deferred_asr_released", s.ID, map[string]any{
			"window_id": windowID, "audio_epoch": audioEpoch,
			"utterance_id": deferredASR.GetAsr().GetUtteranceId(),
			"revision":     deferredASR.GetAsr().GetRevision(),
		})
		go s.handleAgentAudioEvent(deferredASR)
	}
}

// deferEasyTurnV2PlaybackASR handles the inverse ordering from the usual
// interruption flow: ASR can finalize before Easy-Turn has revised its live
// decision to should_interrupt=true. Keep that endpoint out of dialogue and
// follow-up control until the authoritative decision arrives. A new playback
// window discards the pending endpoint as playback leakage.
func (s *Session) deferEasyTurnV2PlaybackASR(event *agentv1.AudioStreamEvent, result *agentv1.ASRResult) bool {
	if s == nil || event == nil || result == nil || !s.easyTurnV2PlaybackInterruptEnabled() ||
		strings.TrimSpace(result.GetText()) == "" || result.GetRevision() == 0 {
		return false
	}
	switch strings.TrimSpace(result.GetType()) {
	case "utterance_committed", "utterance_correction":
	default:
		return false
	}
	if s.hasEasyTurnV2BargeInFinal(result) {
		return false
	}
	active, playbackText := s.playbackGuardActiveForResult(result)
	if !active {
		return false
	}
	text := strings.TrimSpace(result.GetText())
	if !explicitPlaybackInterruptText(text) && !s.explicitFollowupPlaybackControl(text) &&
		!transcriptEchoesPlayback(text, playbackText) {
		return false
	}
	now := time.Now()
	s.agentStateMu.Lock()
	windowID := s.easyTurnV2WindowID
	audioEpoch := s.audioEpoch
	if windowID <= 0 {
		s.agentStateMu.Unlock()
		return false
	}
	current := s.easyTurnV2DeferredASR.GetAsr()
	if current == nil || current.GetUtteranceId() != result.GetUtteranceId() || current.GetRevision() <= result.GetRevision() {
		s.easyTurnV2DeferredASR = proto.Clone(event).(*agentv1.AudioStreamEvent)
		s.easyTurnV2DeferredWindowID = windowID
		s.easyTurnV2DeferredAudioEpoch = audioEpoch
		s.easyTurnV2DeferredAt = now
	}
	s.agentStateMu.Unlock()
	s.server.log(s.Context, "device_gateway.easy_turn_v2.asr_deferred", s.ID, map[string]any{
		"window_id": windowID, "audio_epoch": audioEpoch,
		"utterance_id": result.GetUtteranceId(), "revision": result.GetRevision(),
		"text_bytes": len(text),
	})
	return true
}

// hasEasyTurnV2BargeInFinal reports whether the current ASR endpoint belongs
// to a live V2-confirmed interruption. It does not consume the marker: that
// happens only after the existing dialogue path has accepted or rejected the
// endpoint, so V2 reset cannot race normal Agent submission.
func (s *Session) hasEasyTurnV2BargeInFinal(result *agentv1.ASRResult) bool {
	if s == nil {
		return false
	}
	now := time.Now()
	s.agentStateMu.Lock()
	deferredMatch := result != nil && s.easyTurnV2BargeInDeferredRev == result.GetRevision() &&
		s.easyTurnV2BargeInDeferredAtMS == result.GetObservedUnixMs() &&
		(s.easyTurnV2BargeInDeferredID == "" || s.easyTurnV2BargeInDeferredID == strings.TrimSpace(result.GetUtteranceId()))
	matched := !s.easyTurnV2BargeInUntil.IsZero() && now.Before(s.easyTurnV2BargeInUntil) &&
		s.easyTurnV2BargeInAudioEpoch == s.audioEpoch && s.easyTurnV2BargeInWindowID > 0 &&
		(result == nil || result.GetObservedUnixMs() <= 0 || !resultObservedTime(result).Before(s.easyTurnV2BargeInStartedAt) || deferredMatch)
	s.agentStateMu.Unlock()
	return matched
}

// completeEasyTurnV2BargeIn sends reset only after the matching ASR endpoint was
// handled by Gateway's unchanged dialogue policy. It is strictly sidecar work
// and never waits for the V2 acknowledgement on the Agent/TTFT path.
func (s *Session) completeEasyTurnV2BargeIn(result *agentv1.ASRResult, outcome string) bool {
	if s == nil {
		return false
	}
	now := time.Now()
	s.agentStateMu.Lock()
	deferredMatch := result != nil && s.easyTurnV2BargeInDeferredRev == result.GetRevision() &&
		s.easyTurnV2BargeInDeferredAtMS == result.GetObservedUnixMs() &&
		(s.easyTurnV2BargeInDeferredID == "" || s.easyTurnV2BargeInDeferredID == strings.TrimSpace(result.GetUtteranceId()))
	matched := !s.easyTurnV2BargeInUntil.IsZero() && now.Before(s.easyTurnV2BargeInUntil) &&
		s.easyTurnV2BargeInAudioEpoch == s.audioEpoch && s.easyTurnV2BargeInWindowID > 0 &&
		(result == nil || result.GetObservedUnixMs() <= 0 || !resultObservedTime(result).Before(s.easyTurnV2BargeInStartedAt) || deferredMatch)
	windowID := s.easyTurnV2BargeInWindowID
	audioEpoch := s.easyTurnV2BargeInAudioEpoch
	if matched {
		s.easyTurnV2BargeInUntil = time.Time{}
		s.easyTurnV2BargeInStartedAt = time.Time{}
		s.easyTurnV2BargeInAudioEpoch = 0
		s.easyTurnV2BargeInWindowID = 0
		s.easyTurnV2BargeInDeferredID = ""
		s.easyTurnV2BargeInDeferredRev = 0
		s.easyTurnV2BargeInDeferredAtMS = 0
	}
	s.agentStateMu.Unlock()
	if !matched {
		return false
	}
	s.markFollowupPlaybackInterruptionASRHandled(windowID, audioEpoch)
	if stream := s.currentEasyTurnV2(); stream != nil {
		stream.ResetAfterInterruption(windowID)
	}
	if s.server != nil {
		s.server.trace(s.Context, "device_gateway.easy_turn_v2.interruption_completed", s.ID, map[string]any{
			"window_id": windowID, "audio_epoch": audioEpoch, "outcome": outcome,
		})
	}
	return matched
}

func (s *Session) resetEasyTurnV2AfterBargeInTimeout(windowID, audioEpoch int64) {
	timer := time.NewTimer(35 * time.Second)
	defer timer.Stop()
	select {
	case <-s.Context.Done():
		return
	case <-timer.C:
	}
	s.agentStateMu.Lock()
	matched := s.easyTurnV2BargeInWindowID == windowID && s.easyTurnV2BargeInAudioEpoch == audioEpoch && windowID > 0
	if matched {
		s.easyTurnV2BargeInUntil = time.Time{}
		s.easyTurnV2BargeInStartedAt = time.Time{}
		s.easyTurnV2BargeInAudioEpoch = 0
		s.easyTurnV2BargeInWindowID = 0
	}
	s.agentStateMu.Unlock()
	if !matched {
		return
	}
	s.markFollowupPlaybackInterruptionASRHandled(windowID, audioEpoch)
	if stream := s.currentEasyTurnV2(); stream != nil {
		stream.ResetAfterInterruption(windowID)
	}
	if s.server != nil {
		s.server.warn(s.Context, "device_gateway.easy_turn_v2.interruption_reset_timeout", s.ID, map[string]any{
			"window_id": windowID, "audio_epoch": audioEpoch, "timeout_ms": 35000,
		})
	}
}
