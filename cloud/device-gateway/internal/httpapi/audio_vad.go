package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"golang.org/x/net/websocket"
)

const (
	audioVADFrameDuration     = 20 * time.Millisecond
	audioVADQueueBudget       = playbackAudioVADFreshness
	audioVADFrameBytes        = audioVADSampleRate * audioVADBytesPerSample * int(audioVADFrameDuration/time.Millisecond) / 1000
	audioVADQueueCapacity     = int(audioVADQueueBudget / audioVADFrameDuration)
	audioVADMaxResponseBytes  = 16 << 10
	audioVADReconnectDelay    = 250 * time.Millisecond
	audioVADDialTimeout       = 500 * time.Millisecond
	audioVADWriteTimeout      = time.Second
	playbackAudioVADFreshness = 400 * time.Millisecond
	audioVADSampleRate        = 16000
	audioVADBytesPerSample    = 2
	audioVADEncoding          = "pcm_s16le"
	audioVADPolicyVersion     = "silero_streaming_is_speech.v1"
	audioVADPendingFrameLimit = 256
	humanSpeechGateWait       = 1200 * time.Millisecond
	humanSpeechEvidenceMaxAge = 2 * time.Second
	humanSpeechRunMaxMS       = 600_000
	humanSpeechDecisionTTL    = 10 * time.Second
	humanSpeechDecisionLimit  = 32
	humanSpeechEvidenceLimit  = 256
	audioVADBackpressureLimit = 64
	humanSpeechRangeLeadMS    = 160
	humanSpeechRangeTrailMS   = 400
	humanSpeechVerifyTimeout  = 2500 * time.Millisecond
	humanSpeechVerifyLeadMS   = 320
	humanSpeechVerifyTrailMS  = 400
	humanSpeechVerifyMaxMS    = 15_000
	humanSpeechVerifyPipeline = 24
	dialogueVADWindowBase     = int64(1 << 60)
)

const (
	humanSpeechStatusEvidenceKey         = "human_speech_status"
	humanSpeechSourceEvidenceKey         = "human_speech_source"
	humanSpeechPolicyEvidenceKey         = "human_speech_policy_version"
	humanSpeechAudioEpochEvidenceKey     = "human_speech_audio_epoch"
	humanSpeechWindowIDEvidenceKey       = "human_speech_window_id"
	humanSpeechConnectionEvidenceKey     = "human_speech_connection"
	humanSpeechSequenceEvidenceKey       = "human_speech_sequence"
	humanSpeechProbabilityEvidenceKey    = "human_speech_probability"
	humanSpeechRunMSEvidenceKey          = "human_speech_run_ms"
	humanSpeechAudioStartMSEvidenceKey   = "human_speech_audio_start_ms"
	humanSpeechAudioEndMSEvidenceKey     = "human_speech_audio_end_ms"
	humanSpeechObservedAtEvidenceKey     = "human_speech_observed_unix_ms"
	humanSpeechUtteranceIDEvidenceKey    = "human_speech_utterance_id"
	humanSpeechFallbackReasonEvidenceKey = "human_speech_fallback_reason"
	humanSpeechAcceptedEvidenceValue     = "ACCEPTED"
	humanSpeechTurnDetectorSourceValue   = "turn-detector"
	humanSpeechASRFallbackSourceValue    = "speech-identity-asr-fallback"
	humanSpeechASRFallbackPolicyValue    = "vad_infrastructure_fallback.v1"
)

// audioVADObservation is deliberately speaker-neutral. Silero establishes
// that playback-window PCM contains sustained speech; owner authorization
// remains the responsibility of the existing Speech Identity evidence gate.
type audioVADObservation struct {
	WindowID          int64
	Connection        uint64
	Sequence          uint64
	IsSpeech          bool
	RawIsSpeech       bool
	SpeechProbability float64
	SpeechRunMS       float64
	SilenceRunMS      float64
	AudioStartMS      int64
	AudioEndMS        int64
	ObservedAt        time.Time
}

type audioVADWireEvent struct {
	Type              string  `json:"type"`
	Sequence          uint64  `json:"sequence"`
	IsSpeech          bool    `json:"is_speech"`
	RawIsSpeech       bool    `json:"raw_is_speech"`
	SpeechProbability float64 `json:"speech_probability"`
	SpeechRunMS       float64 `json:"speech_run_ms"`
	SilenceRunMS      float64 `json:"silence_run_ms"`
}

type queuedAudioVADFrame struct {
	windowID     int64
	audioStartMS int64
	audioEndMS   int64
	pcm          []byte
}

type receivedAudioVADEvent struct {
	event audioVADWireEvent
	err   error
}

// streamingAudioVAD is a bounded sidecar. Enqueue never waits for network I/O.
// Short uplink bursts are absorbed by an audio-duration budget; if the budget
// is exhausted, the oldest VAD-only frame is replaced without changing the
// Agent audio lifecycle. The sidecar observes every configured microphone
// stream, but never gates PCM delivery to ASR.
type streamingAudioVAD struct {
	ctx           context.Context
	cancel        context.CancelFunc
	endpoint      string
	origin        string
	frames        chan queuedAudioVADFrame
	done          chan struct{}
	onObservation func(audioVADObservation)
	onUnavailable func(error)
	closeOnce     sync.Once
}

type humanSpeechProof struct {
	AudioEpoch     int64
	UtteranceID    string
	Observation    audioVADObservation
	FallbackReason string
}

type humanSpeechDecision struct {
	Proof     humanSpeechProof
	Reason    string
	DecidedAt time.Time
}

type humanSpeechAudioRange struct {
	StartMS int64
	EndMS   int64
	Timed   bool
}

type isolatedHumanSpeechStats struct {
	Frames           int
	VADEvents        int
	StableEvents     int
	MaxProbability   float64
	MaxSpeechRunMS   float64
	SampleDurationMS int64
	VerifierDuration time.Duration
}

func newStreamingAudioVAD(
	parent context.Context,
	baseURL string,
	sessionID string,
	onObservation func(audioVADObservation),
	onUnavailable func(error),
) (*streamingAudioVAD, error) {
	endpoint, origin, err := audioVADWebSocketEndpoint(baseURL, sessionID)
	if err != nil {
		return nil, err
	}
	if endpoint == "" {
		return nil, nil
	}
	ctx, cancel := context.WithCancel(parent)
	stream := &streamingAudioVAD{
		ctx: ctx, cancel: cancel, endpoint: endpoint, origin: origin,
		frames: make(chan queuedAudioVADFrame, audioVADQueueCapacity), done: make(chan struct{}),
		onObservation: onObservation, onUnavailable: onUnavailable,
	}
	go stream.run()
	return stream, nil
}

func audioVADWebSocketEndpoint(baseURL, sessionID string) (string, string, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return "", "", nil
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return "", "", errors.New("invalid Audio VAD URL")
	}
	originScheme := "http"
	switch strings.ToLower(parsed.Scheme) {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
		originScheme = "https"
	case "ws":
	case "wss":
		originScheme = "https"
	default:
		return "", "", errors.New("invalid Audio VAD URL scheme")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/audio/vad/ws"
	parsed.Fragment = ""
	query := parsed.Query()
	query.Set("session_id", strings.TrimSpace(sessionID))
	query.Set("sample_rate", fmt.Sprintf("%d", audioVADSampleRate))
	query.Set("encoding", audioVADEncoding)
	parsed.RawQuery = query.Encode()
	return parsed.String(), originScheme + "://" + parsed.Host, nil
}

func (s *streamingAudioVAD) Enqueue(windowID, audioStartByte int64, pcm []byte) (accepted bool, droppedFrames []queuedAudioVADFrame) {
	if s == nil || s.ctx == nil || s.frames == nil || cap(s.frames) == 0 || windowID <= 0 || len(pcm) == 0 {
		return false, nil
	}
	for offset := 0; offset < len(pcm); offset += audioVADFrameBytes {
		end := min(offset+audioVADFrameBytes, len(pcm))
		frameStartByte := audioStartByte + int64(offset)
		frameEndByte := audioStartByte + int64(end)
		frame := queuedAudioVADFrame{
			windowID: windowID, audioStartMS: audioVADMilliseconds(frameStartByte, false),
			audioEndMS: audioVADMilliseconds(frameEndByte, true), pcm: append([]byte(nil), pcm[offset:end]...),
		}
		for {
			select {
			case <-s.ctx.Done():
				return false, droppedFrames
			case s.frames <- frame:
				accepted = true
				goto nextFrame
			default:
			}
			// The queue is full. Keep the newest acoustic evidence and evict
			// exactly one old VAD-only frame. A concurrent consumer can make
			// the receive miss; in that case the send loop simply retries.
			select {
			case <-s.ctx.Done():
				return false, droppedFrames
			case dropped := <-s.frames:
				dropped.pcm = nil
				droppedFrames = append(droppedFrames, dropped)
			default:
			}
		}
	nextFrame:
	}
	return accepted, droppedFrames
}

func audioVADMilliseconds(byteOffset int64, roundUp bool) int64 {
	if byteOffset <= 0 {
		return 0
	}
	bytesPerSecond := int64(audioVADSampleRate * audioVADBytesPerSample)
	numerator := byteOffset * 1000
	if roundUp {
		numerator += bytesPerSecond - 1
	}
	return numerator / bytesPerSecond
}

func (s *streamingAudioVAD) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.cancel()
		<-s.done
	})
}

func (s *streamingAudioVAD) run() {
	defer close(s.done)
	var (
		connection           *websocket.Conn
		received             <-chan receivedAudioVADEvent
		receiveCancel        context.CancelFunc
		windowID             int64
		connectionGeneration uint64
		retryAt              time.Time
		unavailableNotified  bool
		pendingFrames        []queuedAudioVADFrame
	)
	closeConnection := func() {
		if receiveCancel != nil {
			receiveCancel()
		}
		if connection != nil {
			_ = connection.Close()
		}
		connection = nil
		received = nil
		receiveCancel = nil
		windowID = 0
		pendingFrames = nil
	}
	defer closeConnection()
	discardQueuedFrames := func() {
		for {
			select {
			case <-s.frames:
			default:
				return
			}
		}
	}
	notifyUnavailable := func(cause error) {
		if unavailableNotified || s.onUnavailable == nil || s.ctx.Err() != nil {
			return
		}
		unavailableNotified = true
		s.onUnavailable(cause)
	}
	markUnavailable := func(cause error) {
		closeConnection()
		discardQueuedFrames()
		retryAt = time.Now().Add(audioVADReconnectDelay)
		notifyUnavailable(cause)
	}
	startConnection := func() bool {
		var err error
		connection, err = s.dial()
		if err != nil {
			markUnavailable(fmt.Errorf("dial Audio VAD: %w", err))
			return false
		}
		unavailableNotified = false
		connectionGeneration++
		receiveCancel, received = startAudioVADReceiver(s.ctx, connection)
		return true
	}
	// Establish the VAD stream when the device session is created, not on the
	// first spoken frame. This removes connection setup from first-utterance
	// latency while retaining the bounded queue during a reconnect.
	startConnection()

	for {
		select {
		case <-s.ctx.Done():
			return
		case result, ok := <-received:
			if !ok {
				markUnavailable(errors.New("Audio VAD response stream closed"))
				continue
			}
			if result.err != nil {
				markUnavailable(fmt.Errorf("receive Audio VAD event: %w", result.err))
				continue
			}
			if result.event.Type != "vad" || s.onObservation == nil {
				continue
			}
			var sourceFrame queuedAudioVADFrame
			if len(pendingFrames) > 0 {
				sourceFrame = pendingFrames[0]
				pendingFrames[0] = queuedAudioVADFrame{}
				pendingFrames = pendingFrames[1:]
			}
			observationWindowID := sourceFrame.windowID
			if observationWindowID <= 0 {
				observationWindowID = windowID
			}
			s.onObservation(audioVADObservation{
				WindowID: observationWindowID, Connection: connectionGeneration, Sequence: result.event.Sequence,
				IsSpeech: result.event.IsSpeech, RawIsSpeech: result.event.RawIsSpeech,
				SpeechProbability: result.event.SpeechProbability, SpeechRunMS: result.event.SpeechRunMS,
				SilenceRunMS: result.event.SilenceRunMS, AudioStartMS: sourceFrame.audioStartMS,
				AudioEndMS: sourceFrame.audioEndMS, ObservedAt: time.Now(),
			})
		case frame := <-s.frames:
			if connection == nil {
				if delay := time.Until(retryAt); delay > 0 {
					timer := time.NewTimer(delay)
					select {
					case <-s.ctx.Done():
						if !timer.Stop() {
							<-timer.C
						}
						return
					case <-timer.C:
					}
				}
				if !startConnection() {
					continue
				}
			}
			if frame.windowID != windowID {
				if err := sendAudioVADReset(connection); err != nil {
					markUnavailable(fmt.Errorf("reset Audio VAD window: %w", err))
					continue
				}
				windowID = frame.windowID
			}
			if len(pendingFrames) >= audioVADPendingFrameLimit {
				markUnavailable(errors.New("Audio VAD response backlog exceeded bounded limit"))
				continue
			}
			_ = connection.SetWriteDeadline(time.Now().Add(audioVADWriteTimeout))
			if err := websocket.Message.Send(connection, frame.pcm); err != nil {
				markUnavailable(fmt.Errorf("send Audio VAD PCM: %w", err))
				continue
			}
			_ = connection.SetWriteDeadline(time.Time{})
			pendingFrames = append(pendingFrames, frame)
		}
	}
}

func (s *streamingAudioVAD) dial() (*websocket.Conn, error) {
	config, err := websocket.NewConfig(s.endpoint, s.origin)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, audioVADDialTimeout)
	defer cancel()
	connection, err := config.DialContext(ctx)
	if err != nil {
		return nil, err
	}
	connection.MaxPayloadBytes = audioVADMaxResponseBytes
	return connection, nil
}

func startAudioVADReceiver(parent context.Context, connection *websocket.Conn) (context.CancelFunc, <-chan receivedAudioVADEvent) {
	ctx, cancel := context.WithCancel(parent)
	return cancel, receiveAudioVADEvents(ctx, connection)
}

func receiveAudioVADEvents(ctx context.Context, connection *websocket.Conn) <-chan receivedAudioVADEvent {
	results := make(chan receivedAudioVADEvent, 1)
	go func() {
		defer close(results)
		for {
			var event audioVADWireEvent
			if err := websocket.JSON.Receive(connection, &event); err != nil {
				select {
				case results <- receivedAudioVADEvent{err: err}:
				case <-ctx.Done():
				}
				return
			}
			select {
			case results <- receivedAudioVADEvent{event: event}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return results
}

func sendAudioVADReset(connection *websocket.Conn) error {
	if connection == nil {
		return errors.New("Audio VAD connection is unavailable")
	}
	payload, err := json.Marshal(map[string]string{"type": "reset"})
	if err != nil {
		return err
	}
	_ = connection.SetWriteDeadline(time.Now().Add(audioVADWriteTimeout))
	err = websocket.Message.Send(connection, string(payload))
	_ = connection.SetWriteDeadline(time.Time{})
	return err
}

func (s *Session) configureAudioVAD() error {
	if s == nil || s.server == nil || strings.TrimSpace(s.server.config.AudioVADURL) == "" {
		return nil
	}
	stream, err := newStreamingAudioVAD(
		s.Context, s.server.config.AudioVADURL, s.DeviceID+"-"+s.ID,
		s.observeAudioVAD, s.markAudioVADUnavailable,
	)
	if err != nil {
		return err
	}
	s.setAudioVAD(stream)
	if stream != nil {
		parsedEndpoint, _ := url.Parse(stream.endpoint)
		fields := map[string]any{
			"endpoint":       stream.endpoint,
			"sample_rate":    audioVADSampleRate,
			"encoding":       audioVADEncoding,
			"frame_ms":       audioVADFrameDuration.Milliseconds(),
			"log_frames":     "",
			"log_every_n":    "",
			"policy_version": audioVADPolicyVersion,
		}
		if parsedEndpoint != nil {
			fields["log_frames"] = parsedEndpoint.Query().Get("log_frames")
			fields["log_every_n"] = parsedEndpoint.Query().Get("log_every_n")
		}
		s.server.log(s.Context, "device_gateway.agent_audio.audio_vad_configured", s.ID, fields)
	}
	return nil
}

func (s *Session) setAudioVAD(stream *streamingAudioVAD) {
	if s == nil {
		return
	}
	s.audioVADMu.Lock()
	s.audioVAD = stream
	s.audioVADMu.Unlock()
}

func (s *Session) currentAudioVAD() *streamingAudioVAD {
	if s == nil {
		return nil
	}
	s.audioVADMu.Lock()
	stream := s.audioVAD
	s.audioVADMu.Unlock()
	return stream
}

func (s *Session) closeAudioVAD() {
	if stream := s.currentAudioVAD(); stream != nil {
		stream.Close()
	}
}

func (s *Session) enqueueAudioVAD(pcm []byte, playbackGuard bool) {
	if s == nil || len(pcm) == 0 {
		return
	}
	stream := s.currentAudioVAD()
	if stream == nil {
		return
	}
	audioEpoch := s.currentAudioEpoch()
	if audioEpoch <= 0 {
		return
	}
	now := time.Now()
	s.agentStateMu.Lock()
	playbackActive := playbackGuard && s.playbackActiveLocked(now)
	var playbackWindowID int64
	if playbackActive {
		playbackWindowID = s.ensurePlaybackBargeInWindowLocked()
	}
	s.agentStateMu.Unlock()
	if playbackGuard && !playbackActive {
		return
	}

	s.audioVADMu.Lock()
	windowID := playbackWindowID
	if windowID <= 0 {
		if s.audioVADWindowID > 0 && s.audioVADAudioEpoch == audioEpoch && s.audioVADPlaybackWindowID == 0 {
			windowID = s.audioVADWindowID
		} else {
			s.audioVADNextDialogueWindowID++
			windowID = dialogueVADWindowBase + s.audioVADNextDialogueWindowID
		}
	}
	if s.audioVADWindowID != windowID || s.audioVADAudioEpoch != audioEpoch || s.audioVADPlaybackWindowID != playbackWindowID {
		audioEpochChanged := s.audioVADAudioEpoch != audioEpoch
		s.audioVADWindowID = windowID
		s.audioVADAudioEpoch = audioEpoch
		s.audioVADPlaybackWindowID = playbackWindowID
		if audioEpochChanged {
			s.audioVADEnqueuedBytes = 0
			s.audioVADProcessedEndMS = 0
			s.audioVADEvidence = nil
		}
		s.audioVADBackpressureRanges = nil
		s.audioVADLatest = audioVADObservation{WindowID: windowID}
		s.audioVADConfirmed = audioVADObservation{WindowID: windowID}
		s.audioVADConsumedConnection = 0
		s.audioVADConsumedSequence = 0
		s.notifyAudioVADChangedLocked()
	}
	audioStartByte := s.audioVADEnqueuedBytes
	s.audioVADEnqueuedBytes += int64(len(pcm))
	s.audioVADMu.Unlock()
	accepted, droppedFrames := stream.Enqueue(windowID, audioStartByte, pcm)
	currentWindowDroppedFrames := 0
	if len(droppedFrames) > 0 {
		s.audioVADMu.Lock()
		if s.audioVADWindowID == windowID {
			for _, droppedFrame := range droppedFrames {
				if droppedFrame.windowID != windowID {
					continue
				}
				currentWindowDroppedFrames++
				s.appendAudioVADBackpressureRangeLocked(humanSpeechAudioRange{
					StartMS: droppedFrame.audioStartMS,
					EndMS:   droppedFrame.audioEndMS,
					Timed:   true,
				})
			}
			if currentWindowDroppedFrames > 0 {
				s.notifyAudioVADChangedLocked()
			}
		}
		s.audioVADMu.Unlock()
	}
	if len(droppedFrames) > 0 && s.server != nil {
		scope := "dialogue"
		if playbackWindowID > 0 {
			scope = "playback"
		}
		s.server.trace(s.Context, "device_gateway.agent_audio.vad_backpressure", s.ID, map[string]any{
			"replaced_frames":                len(droppedFrames),
			"current_window_replaced_frames": currentWindowDroppedFrames,
			"queue_budget_ms":                audioVADQueueBudget.Milliseconds(),
			"dropped_audio_start_ms":         droppedFrames[0].audioStartMS,
			"dropped_audio_end_ms":           droppedFrames[len(droppedFrames)-1].audioEndMS,
			"scope":                          scope,
		})
	}
	if !accepted {
		s.invalidateAudioVAD()
	}
}

func (s *Session) appendAudioVADBackpressureRangeLocked(audioRange humanSpeechAudioRange) {
	if s == nil || !audioRange.Timed || audioRange.EndMS <= audioRange.StartMS {
		return
	}
	count := len(s.audioVADBackpressureRanges)
	if count > 0 {
		last := &s.audioVADBackpressureRanges[count-1]
		if audioRange.StartMS <= last.EndMS {
			if audioRange.EndMS > last.EndMS {
				last.EndMS = audioRange.EndMS
			}
			return
		}
	}
	s.audioVADBackpressureRanges = append(s.audioVADBackpressureRanges, audioRange)
	if len(s.audioVADBackpressureRanges) > audioVADBackpressureLimit {
		s.audioVADBackpressureRanges = append(
			[]humanSpeechAudioRange(nil),
			s.audioVADBackpressureRanges[len(s.audioVADBackpressureRanges)-audioVADBackpressureLimit:]...,
		)
	}
}

func (s *Session) audioVADBackpressureOverlapsLocked(audioRange humanSpeechAudioRange) bool {
	if s == nil || !audioRange.Timed {
		return false
	}
	startMS := max(int64(0), audioRange.StartMS-humanSpeechRangeLeadMS)
	endMS := audioRange.EndMS + humanSpeechRangeTrailMS
	for _, droppedRange := range s.audioVADBackpressureRanges {
		if droppedRange.EndMS >= startMS && droppedRange.StartMS <= endMS {
			return true
		}
	}
	return false
}

// enqueuePlaybackAudioVAD is retained as the playback-specific test and call
// boundary. Production PCM now uses enqueueAudioVAD for both playback and
// ordinary dialogue.
func (s *Session) enqueuePlaybackAudioVAD(pcm []byte) {
	s.enqueueAudioVAD(pcm, true)
}

func (s *Session) observeAudioVAD(observation audioVADObservation) {
	if s == nil || observation.WindowID <= 0 {
		return
	}
	s.debugInputMu.RLock()
	defer s.debugInputMu.RUnlock()
	if s.debugVoiceBlocked() {
		return
	}
	s.audioVADMu.Lock()
	if observation.WindowID != s.audioVADWindowID {
		currentWindowID := s.audioVADWindowID
		playbackWindow := s.audioVADPlaybackWindowID > 0
		previousSpeech := s.audioVADLatest.IsSpeech
		processedEndMS := s.audioVADProcessedEndMS
		s.audioVADMu.Unlock()
		s.logAudioVADValidation(observation, currentWindowID, playbackWindow,
			previousSpeech, processedEndMS, "window_mismatch")
		return
	}
	previousSpeech := s.audioVADLatest.IsSpeech
	previousConnection := s.audioVADLatest.Connection
	playbackWindow := s.audioVADPlaybackWindowID > 0
	wasUnavailable := s.audioVADUnavailable
	if observation.Connection < previousConnection ||
		(observation.Connection == previousConnection && observation.Sequence <= s.audioVADLatest.Sequence) {
		currentWindowID := s.audioVADWindowID
		processedEndMS := s.audioVADProcessedEndMS
		s.audioVADMu.Unlock()
		s.logAudioVADValidation(observation, currentWindowID, playbackWindow,
			previousSpeech, processedEndMS, "stale_sequence")
		return
	}
	s.audioVADLatest = observation
	s.audioVADUnavailable = false
	if observation.AudioEndMS > s.audioVADProcessedEndMS {
		s.audioVADProcessedEndMS = observation.AudioEndMS
	}
	// The Turn Detector can emit an is_speech transition without carrying a
	// complete accumulated-run snapshot on every following event. Keep the
	// last complete stable observation for this window: an incomplete positive
	// or a later silence event must not erase speech that was already proven.
	stableHumanSpeech := validStableHumanSpeechObservation(observation)
	if stableHumanSpeech {
		s.audioVADConfirmed = observation
		s.audioVADEvidence = append(s.audioVADEvidence, observation)
		if overflow := len(s.audioVADEvidence) - humanSpeechEvidenceLimit; overflow > 0 {
			copy(s.audioVADEvidence, s.audioVADEvidence[overflow:])
			clear(s.audioVADEvidence[len(s.audioVADEvidence)-overflow:])
			s.audioVADEvidence = s.audioVADEvidence[:len(s.audioVADEvidence)-overflow]
		}
	}
	s.notifyAudioVADChangedLocked()
	currentWindowID := s.audioVADWindowID
	processedEndMS := s.audioVADProcessedEndMS
	s.audioVADMu.Unlock()
	s.logAudioVADValidation(observation, currentWindowID, playbackWindow,
		previousSpeech, processedEndMS, "accepted")
	if stableHumanSpeech {
		// Silero's stable is_speech result is the authoritative dialogue-window
		// renewal signal. It may renew repeatedly during genuinely long speech,
		// while raw PCM energy and ambient noise cannot keep the session alive.
		s.refreshFollowupWindowForAudio(observation.ObservedAt, "uplink_stable_human_speech")
	}
	if s.quietKWSActive() {
		return // Valid audio may renew the idle clock, never semantic admission.
	}
	if wasUnavailable && s.server != nil {
		s.server.log(s.Context, "device_gateway.agent_audio.audio_vad_recovered", s.ID, map[string]any{
			"connection": observation.Connection, "sequence": observation.Sequence,
			"audio_epoch": s.currentAudioEpoch(), "processed_end_ms": observation.AudioEndMS,
		})
	}
	if !previousSpeech && observation.IsSpeech && s.server != nil {
		scope := "dialogue"
		if playbackWindow {
			scope = "playback"
		}
		s.server.trace(s.Context, "device_gateway.agent_audio.vad_speech_started", s.ID, map[string]any{
			"policy_version": audioVADPolicyVersion, "sequence": observation.Sequence,
			"speech_probability": observation.SpeechProbability, "speech_run_ms": observation.SpeechRunMS,
			"scope": scope,
		})
	}
	if observation.IsSpeech && !s.easyTurnV2PlaybackInterruptEnabled() {
		s.observePlaybackBargeInVAD(observation)
	}
}

// logAudioVADValidation records the detector response and the exact local
// eligibility calculation for every VAD observation. It is intentionally a
// debug event: log_frames/log_every_n control the remote detector diagnostics,
// while this event makes Gateway-side validation independently observable.
// Neither this logger nor speech_probability introduces a decision threshold;
// playback interruption continues to use the detector's stable is_speech bit.
func (s *Session) logAudioVADValidation(
	observation audioVADObservation,
	currentWindowID int64,
	playbackWindow bool,
	previousSpeech bool,
	processedEndMS int64,
	disposition string,
) {
	if s == nil || s.server == nil {
		return
	}
	now := time.Now()
	s.agentStateMu.Lock()
	playbackActive := s.playbackActiveLocked(now)
	playbackGeneration := s.playbackGeneration
	localInterruptPending := s.playbackLocalInterruptPending
	audioEpoch := s.audioEpoch
	s.agentStateMu.Unlock()

	stableSpeech := validStableHumanSpeechObservation(observation)
	transition := "silence"
	switch {
	case !previousSpeech && observation.IsSpeech:
		transition = "speech_started"
	case previousSpeech && observation.IsSpeech:
		transition = "speech_continued"
	case previousSpeech && !observation.IsSpeech:
		transition = "speech_ended"
	}
	scope := "dialogue"
	if playbackWindow {
		scope = "playback"
	}
	fields := map[string]any{
		"policy_version":                        audioVADPolicyVersion,
		"scope":                                 scope,
		"disposition":                           disposition,
		"speech_classification":                 audioVADSpeechClassification(observation),
		"transition":                            transition,
		"decision_field":                        "is_speech",
		"gateway_probability_threshold_applied": false,
		"is_speech":                             observation.IsSpeech,
		"raw_is_speech":                         observation.RawIsSpeech,
		"speech_probability":                    observation.SpeechProbability,
		"speech_run_ms":                         observation.SpeechRunMS,
		"silence_run_ms":                        observation.SilenceRunMS,
		"stable_human_speech":                   stableSpeech,
		"playback_interrupt_candidate":          disposition == "accepted" && playbackWindow && playbackActive && stableSpeech && !localInterruptPending,
		"playback_active":                       playbackActive,
		"playback_local_interrupt_pending":      localInterruptPending,
		"playback_generation":                   playbackGeneration,
		"audio_epoch":                           audioEpoch,
		"window_id":                             observation.WindowID,
		"current_window_id":                     currentWindowID,
		"window_match":                          observation.WindowID == currentWindowID,
		"connection":                            observation.Connection,
		"sequence":                              observation.Sequence,
		"audio_start_ms":                        observation.AudioStartMS,
		"audio_end_ms":                          observation.AudioEndMS,
		"audio_duration_ms":                     maxInt64(0, observation.AudioEndMS-observation.AudioStartMS),
		"processed_end_ms":                      processedEndMS,
	}
	if !observation.ObservedAt.IsZero() {
		fields["observation_age_ms"] = now.Sub(observation.ObservedAt).Milliseconds()
	}
	s.server.log(s.Context, "device_gateway.agent_audio.vad_validation", s.ID, fields)
}

func audioVADSpeechClassification(observation audioVADObservation) string {
	switch {
	case observation.WindowID <= 0:
		return "invalid_window"
	case observation.Connection == 0:
		return "invalid_connection"
	case observation.Sequence == 0:
		return "invalid_sequence"
	case observation.ObservedAt.IsZero():
		return "missing_observed_at"
	case !observation.IsSpeech && observation.RawIsSpeech:
		return "unstable_speech"
	case !observation.IsSpeech:
		return "not_speech"
	case math.IsNaN(observation.SpeechProbability) || math.IsInf(observation.SpeechProbability, 0) ||
		observation.SpeechProbability <= 0 || observation.SpeechProbability > 1:
		return "invalid_speech_probability"
	case math.IsNaN(observation.SpeechRunMS) || math.IsInf(observation.SpeechRunMS, 0) ||
		observation.SpeechRunMS <= 0 || observation.SpeechRunMS > humanSpeechRunMaxMS:
		return "invalid_speech_run"
	default:
		return "stable_speech"
	}
}

func validStableHumanSpeechObservation(observation audioVADObservation) bool {
	return observation.WindowID > 0 && observation.Connection > 0 && observation.Sequence > 0 &&
		observation.IsSpeech && !observation.ObservedAt.IsZero() &&
		!math.IsNaN(observation.SpeechProbability) && !math.IsInf(observation.SpeechProbability, 0) &&
		observation.SpeechProbability > 0 && observation.SpeechProbability <= 1 &&
		!math.IsNaN(observation.SpeechRunMS) && !math.IsInf(observation.SpeechRunMS, 0) &&
		observation.SpeechRunMS > 0 && observation.SpeechRunMS <= humanSpeechRunMaxMS
}

func (s *Session) invalidateAudioVAD() {
	s.markAudioVADUnavailable(nil)
}

func (s *Session) markAudioVADUnavailable(cause error) {
	if s == nil {
		return
	}
	s.audioVADMu.Lock()
	windowID := s.audioVADWindowID
	s.audioVADUnavailable = true
	s.audioVADLatest = audioVADObservation{WindowID: windowID}
	s.audioVADConfirmed = audioVADObservation{WindowID: windowID}
	s.notifyAudioVADChangedLocked()
	s.audioVADMu.Unlock()
	if cause != nil && s.server != nil {
		s.server.warn(s.Context, "device_gateway.agent_audio.audio_vad_unavailable", s.ID, map[string]any{
			"error": cause.Error(), "audio_epoch": s.currentAudioEpoch(),
		})
	}
}

func (s *Session) notifyAudioVADChangedLocked() {
	if s.audioVADChanged != nil {
		close(s.audioVADChanged)
	}
	s.audioVADChanged = make(chan struct{})
}

func (s *Session) audioVADChangedLocked() <-chan struct{} {
	if s.audioVADChanged == nil {
		s.audioVADChanged = make(chan struct{})
	}
	return s.audioVADChanged
}

func humanSpeechDecisionKey(audioEpoch int64, utteranceID string) string {
	return strconv.FormatInt(audioEpoch, 10) + "\x00" + strings.TrimSpace(utteranceID)
}

func (s *Session) pruneHumanSpeechDecisionsLocked(now time.Time) {
	for key, decision := range s.humanSpeechDecisions {
		if now.Sub(decision.DecidedAt) > humanSpeechDecisionTTL {
			delete(s.humanSpeechDecisions, key)
		}
	}
	for len(s.humanSpeechDecisions) >= humanSpeechDecisionLimit {
		var oldestKey string
		var oldestAt time.Time
		for key, decision := range s.humanSpeechDecisions {
			if oldestKey == "" || decision.DecidedAt.Before(oldestAt) {
				oldestKey, oldestAt = key, decision.DecidedAt
			}
		}
		delete(s.humanSpeechDecisions, oldestKey)
	}
}

// requireHumanSpeechForASR binds detector evidence to the ASR utterance's
// stream-relative audio interval. The detector and ASR receive the same PCM
// epoch, so this remains correct when network delivery is delayed and avoids
// borrowing speech evidence from a later utterance.
func (s *Session) requireHumanSpeechForASR(
	ctx context.Context,
	audioEpoch int64,
	result *agentv1.ASRResult,
	wait bool,
) (humanSpeechProof, string, bool) {
	if result == nil {
		return humanSpeechProof{}, "human_speech_asr_result_missing", false
	}
	startMS, endMS, timed := chatAudioTimingBounds(result.GetWords(), result.GetSpeakerWindows())
	audioRange := humanSpeechAudioRange{
		StartMS: startMS, EndMS: endMS, Timed: timed,
	}
	proof, reason, accepted := s.requireHumanSpeechInRange(ctx, audioEpoch, result.GetUtteranceId(), audioRange, wait)
	if accepted || !wait || !s.isolatedHumanSpeechEligible(result, audioRange) {
		return proof, reason, accepted
	}
	proof, verifyReason, accepted := s.verifyIsolatedHumanSpeech(ctx, audioEpoch, result, audioRange)
	if accepted {
		return proof, verifyReason, true
	}
	// Keep the primary gate reason stable for repair policy and existing
	// diagnostics. The isolated verifier emits its own detailed result event.
	return humanSpeechProof{}, reason, false
}

// bindPlaybackVADBargeInHumanSpeech carries the exact stable VAD observation
// that qualified the interruption candidate across the playback->dialogue VAD
// reset. It is scoped to one audio epoch and binds to the first overlapping ASR
// utterance, so the final revision cannot be rejected merely because the
// realtime VAD window changed while interruption evidence was being resolved.
func (s *Session) bindPlaybackVADBargeInHumanSpeech(result *agentv1.ASRResult) (humanSpeechProof, string, bool) {
	if s == nil || result == nil || !s.humanSpeechGateEnabled || strings.TrimSpace(result.GetText()) == "" {
		return humanSpeechProof{}, "", false
	}
	now := time.Now()
	audioEpoch := s.currentAudioEpoch()
	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	if audioEpoch <= 0 || utteranceID == "" {
		return humanSpeechProof{}, "", false
	}
	s.agentStateMu.Lock()
	observation := s.playbackVADBargeInObservation
	latchMatched := !s.playbackVADBargeInUntil.IsZero() && !now.After(s.playbackVADBargeInUntil) &&
		s.playbackVADBargeInAudioEpoch == audioEpoch &&
		(s.playbackVADBargeInUtteranceID == "" || s.playbackVADBargeInUtteranceID == utteranceID) &&
		validStableHumanSpeechObservation(observation)
	scopeMatched := s.playbackActiveLocked(now) &&
		observation.WindowID > 0 && observation.WindowID == s.playbackBargeInWindowID &&
		s.audioEpoch == audioEpoch && validStableHumanSpeechObservation(observation)
	matched := latchMatched || scopeMatched
	if matched {
		startMS, endMS, timed := chatAudioTimingBounds(result.GetWords(), result.GetSpeakerWindows())
		if timed && endMS > startMS && observation.AudioEndMS > 0 {
			matchStartMS := maxInt64(0, startMS-humanSpeechRangeLeadMS)
			matchEndMS := endMS + humanSpeechRangeTrailMS
			speechStartMS := maxInt64(0, observation.AudioEndMS-int64(math.Ceil(observation.SpeechRunMS)))
			matched = observation.AudioEndMS >= matchStartMS && speechStartMS <= matchEndMS
		}
	}
	if matched {
		s.playbackVADBargeInUtteranceID = utteranceID
		s.playbackVADBargeInUntil = now.Add(playbackPCMNearBargeInCommitWindow)
		// Keep the existing terminal repair latch correlated to the same ASR
		// utterance. It remains a fallback only when no usable final arrives.
		if s.playbackPCMNearAudioEpoch == 0 || s.playbackPCMNearAudioEpoch == audioEpoch {
			s.playbackPCMNearAudioEpoch = audioEpoch
			s.playbackPCMNearUtteranceID = utteranceID
			s.playbackPCMNearBargeInUntil = now.Add(playbackPCMNearBargeInCommitWindow)
		}
	}
	s.agentStateMu.Unlock()
	if !matched {
		return humanSpeechProof{}, "", false
	}

	const reason = "human_speech_playback_vad_latched"
	proof := humanSpeechProof{AudioEpoch: audioEpoch, UtteranceID: utteranceID, Observation: observation}
	key := humanSpeechDecisionKey(audioEpoch, utteranceID)
	s.audioVADMu.Lock()
	s.pruneHumanSpeechDecisionsLocked(now)
	if s.humanSpeechDecisions == nil {
		s.humanSpeechDecisions = make(map[string]humanSpeechDecision)
	}
	s.humanSpeechDecisions[key] = humanSpeechDecision{Proof: proof, Reason: reason, DecidedAt: now}
	if humanSpeechObservationNewer(observation, s.audioVADConsumedConnection, s.audioVADConsumedSequence) {
		s.audioVADConsumedConnection = observation.Connection
		s.audioVADConsumedSequence = observation.Sequence
	}
	s.audioVADMu.Unlock()
	return proof, reason, true
}

func (s *Session) isolatedHumanSpeechEligible(result *agentv1.ASRResult, audioRange humanSpeechAudioRange) bool {
	if s == nil || s.server == nil || strings.TrimSpace(s.server.config.AudioVADURL) == "" || result == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(result.GetType())) {
	case "utterance_committed", "utterance_correction":
	default:
		return false
	}
	text := strings.TrimSpace(result.GetText())
	if !result.GetShouldSubmit() || result.GetRevision() == 0 || text == "" ||
		!strings.EqualFold(strings.TrimSpace(result.GetQualityStatus()), "ACCEPTED") ||
		!audioRange.Timed || audioRange.EndMS <= audioRange.StartMS ||
		normalizedSpeechRuneCount(text) < 2 || isSingleLatinSpeechToken(text) {
		return false
	}
	guarded, _ := s.playbackGuardActiveForResult(result)
	return !guarded
}

func (s *Session) verifyIsolatedHumanSpeech(
	ctx context.Context,
	audioEpoch int64,
	result *agentv1.ASRResult,
	audioRange humanSpeechAudioRange,
) (humanSpeechProof, string, bool) {
	const acceptedReason = "human_speech_isolated_stable"
	if s == nil || result == nil {
		return humanSpeechProof{}, "human_speech_isolated_result_missing", false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sample := s.copyChatAudioSample(result.GetWords(), result.GetSpeakerWindows())
	stats := isolatedHumanSpeechStats{SampleDurationMS: sample.DurationMS}
	if len(sample.PCM) == 0 {
		s.logIsolatedHumanSpeechVerification(result, audioEpoch, audioRange, stats, "human_speech_isolated_audio_missing", nil, false)
		return humanSpeechProof{}, "human_speech_isolated_audio_missing", false
	}
	if sample.DurationMS > humanSpeechVerifyMaxMS {
		s.logIsolatedHumanSpeechVerification(result, audioEpoch, audioRange, stats, "human_speech_isolated_audio_too_long", nil, false)
		return humanSpeechProof{}, "human_speech_isolated_audio_too_long", false
	}

	s.audioVADMu.Lock()
	windowID := s.audioVADWindowID
	windowEpoch := s.audioVADAudioEpoch
	s.audioVADMu.Unlock()
	if windowID <= 0 || windowEpoch != audioEpoch || s.currentAudioEpoch() != audioEpoch {
		s.logIsolatedHumanSpeechVerification(result, audioEpoch, audioRange, stats, "human_speech_isolated_epoch_mismatch", nil, false)
		return humanSpeechProof{}, "human_speech_isolated_epoch_mismatch", false
	}

	verifyCtx, cancel := context.WithTimeout(ctx, humanSpeechVerifyTimeout)
	defer cancel()
	started := time.Now()
	observation, stats, err := verifyPCMWithFreshAudioVAD(
		verifyCtx,
		s.server.config.AudioVADURL,
		fmt.Sprintf("%s-isolated-%d-%d", s.ID, audioEpoch, started.UnixNano()),
		windowID,
		audioRange,
		sample,
	)
	stats.VerifierDuration = time.Since(started)
	if err != nil {
		s.logIsolatedHumanSpeechVerification(result, audioEpoch, audioRange, stats, "human_speech_isolated_verifier_error", err, false)
		return humanSpeechProof{}, "human_speech_isolated_verifier_error", false
	}
	if !validStableHumanSpeechObservation(observation) {
		s.logIsolatedHumanSpeechVerification(result, audioEpoch, audioRange, stats, "human_speech_isolated_not_confirmed", nil, false)
		return humanSpeechProof{}, "human_speech_isolated_not_confirmed", false
	}
	if s.currentAudioEpoch() != audioEpoch {
		s.logIsolatedHumanSpeechVerification(result, audioEpoch, audioRange, stats, "human_speech_isolated_epoch_changed", nil, false)
		return humanSpeechProof{}, "human_speech_isolated_epoch_changed", false
	}

	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	proof := humanSpeechProof{AudioEpoch: audioEpoch, UtteranceID: utteranceID, Observation: observation}
	now := time.Now()
	key := humanSpeechDecisionKey(audioEpoch, utteranceID)
	s.audioVADMu.Lock()
	if s.audioVADAudioEpoch != audioEpoch {
		s.audioVADMu.Unlock()
		s.logIsolatedHumanSpeechVerification(result, audioEpoch, audioRange, stats, "human_speech_isolated_epoch_changed", nil, false)
		return humanSpeechProof{}, "human_speech_isolated_epoch_changed", false
	}
	s.pruneHumanSpeechDecisionsLocked(now)
	if s.humanSpeechDecisions == nil {
		s.humanSpeechDecisions = make(map[string]humanSpeechDecision)
	}
	s.humanSpeechDecisions[key] = humanSpeechDecision{Proof: proof, Reason: acceptedReason, DecidedAt: now}
	// Isolated connection sequence numbers have their own namespace. Do not
	// advance the realtime stream's consumed cursor or mutate its VAD state.
	s.audioVADMu.Unlock()
	s.logIsolatedHumanSpeechVerification(result, audioEpoch, audioRange, stats, acceptedReason, nil, true)
	return proof, acceptedReason, true
}

func verifyPCMWithFreshAudioVAD(
	ctx context.Context,
	baseURL string,
	sessionID string,
	windowID int64,
	audioRange humanSpeechAudioRange,
	sample chatAudioSample,
) (audioVADObservation, isolatedHumanSpeechStats, error) {
	stats := isolatedHumanSpeechStats{SampleDurationMS: sample.DurationMS}
	endpoint, origin, err := audioVADWebSocketEndpoint(baseURL, sessionID)
	if err != nil {
		return audioVADObservation{}, stats, err
	}
	if endpoint == "" {
		return audioVADObservation{}, stats, errors.New("Audio VAD endpoint is empty")
	}
	config, err := websocket.NewConfig(endpoint, origin)
	if err != nil {
		return audioVADObservation{}, stats, err
	}
	connection, err := config.DialContext(ctx)
	if err != nil {
		return audioVADObservation{}, stats, fmt.Errorf("dial isolated Audio VAD: %w", err)
	}
	defer connection.Close()
	connection.MaxPayloadBytes = audioVADMaxResponseBytes
	if deadline, ok := ctx.Deadline(); ok {
		_ = connection.SetDeadline(deadline)
	}
	if err := sendAudioVADReset(connection); err != nil {
		return audioVADObservation{}, stats, fmt.Errorf("reset isolated Audio VAD: %w", err)
	}

	leadBytes := pcmByteOffset(humanSpeechVerifyLeadMS)
	trailBytes := pcmByteOffset(humanSpeechVerifyTrailMS)
	pcm := make([]byte, leadBytes+len(sample.PCM)+trailBytes)
	copy(pcm[leadBytes:], sample.PCM)
	inFlight := 0
	receiveVAD := func() (audioVADObservation, bool, error) {
		for {
			var event audioVADWireEvent
			if err := websocket.JSON.Receive(connection, &event); err != nil {
				return audioVADObservation{}, false, err
			}
			if event.Type != "vad" {
				continue
			}
			stats.VADEvents++
			stats.MaxProbability = math.Max(stats.MaxProbability, event.SpeechProbability)
			stats.MaxSpeechRunMS = math.Max(stats.MaxSpeechRunMS, event.SpeechRunMS)
			observation := audioVADObservation{
				WindowID: windowID, Connection: 1, Sequence: event.Sequence,
				IsSpeech: event.IsSpeech, RawIsSpeech: event.RawIsSpeech,
				SpeechProbability: event.SpeechProbability, SpeechRunMS: event.SpeechRunMS,
				SilenceRunMS: event.SilenceRunMS, AudioStartMS: audioRange.StartMS,
				AudioEndMS: audioRange.EndMS, ObservedAt: time.Now(),
			}
			if validStableHumanSpeechObservation(observation) {
				stats.StableEvents++
				return observation, true, nil
			}
			return observation, false, nil
		}
	}
	for offset := 0; offset < len(pcm); offset += audioVADFrameBytes {
		end := min(offset+audioVADFrameBytes, len(pcm))
		writeDeadline := time.Now().Add(audioVADWriteTimeout)
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(writeDeadline) {
			writeDeadline = deadline
		}
		_ = connection.SetWriteDeadline(writeDeadline)
		if err := websocket.Message.Send(connection, pcm[offset:end]); err != nil {
			return audioVADObservation{}, stats, fmt.Errorf("send isolated Audio VAD PCM: %w", err)
		}
		stats.Frames++
		inFlight++
		if inFlight < humanSpeechVerifyPipeline {
			continue
		}
		observation, accepted, err := receiveVAD()
		if err != nil {
			return audioVADObservation{}, stats, fmt.Errorf("receive isolated Audio VAD event: %w", err)
		}
		inFlight--
		if accepted {
			return observation, stats, nil
		}
	}
	for inFlight > 0 {
		observation, accepted, err := receiveVAD()
		if err != nil {
			return audioVADObservation{}, stats, fmt.Errorf("drain isolated Audio VAD event: %w", err)
		}
		inFlight--
		if accepted {
			return observation, stats, nil
		}
	}
	return audioVADObservation{}, stats, nil
}

func (s *Session) logIsolatedHumanSpeechVerification(
	result *agentv1.ASRResult,
	audioEpoch int64,
	audioRange humanSpeechAudioRange,
	stats isolatedHumanSpeechStats,
	reason string,
	cause error,
	accepted bool,
) {
	if s == nil || s.server == nil {
		return
	}
	fields := map[string]any{
		"accepted": accepted, "reason": reason, "audio_epoch": audioEpoch,
		"utterance_id": result.GetUtteranceId(), "revision": result.GetRevision(),
		"text_bytes":   len(strings.TrimSpace(result.GetText())),
		"asr_start_ms": audioRange.StartMS, "asr_end_ms": audioRange.EndMS,
		"sample_duration_ms": stats.SampleDurationMS, "verifier_duration_ms": stats.VerifierDuration.Milliseconds(),
		"frames": stats.Frames, "vad_events": stats.VADEvents, "stable_events": stats.StableEvents,
		"max_speech_probability": stats.MaxProbability, "max_speech_run_ms": stats.MaxSpeechRunMS,
	}
	if cause != nil {
		fields["error"] = cause.Error()
	}
	s.server.log(s.Context, "device_gateway.agent_audio.human_speech_isolated_verification", s.ID, fields)
}

// requireHumanSpeech is the compatibility path for legacy transcripts that do
// not carry word or speaker-window timings. It still consumes one fresh proof
// from the current audio epoch and never crosses a dialogue window.
func (s *Session) requireHumanSpeech(ctx context.Context, audioEpoch int64, utteranceID string, wait bool) (humanSpeechProof, string, bool) {
	return s.requireHumanSpeechInRange(ctx, audioEpoch, utteranceID, humanSpeechAudioRange{}, wait)
}

func (s *Session) requireHumanSpeechInRange(
	ctx context.Context,
	audioEpoch int64,
	utteranceID string,
	audioRange humanSpeechAudioRange,
	wait bool,
) (humanSpeechProof, string, bool) {
	if s == nil || !s.humanSpeechGateEnabled {
		return humanSpeechProof{}, "human_speech_gate_disabled", true
	}
	utteranceID = strings.TrimSpace(utteranceID)
	if audioEpoch <= 0 {
		return humanSpeechProof{}, "human_speech_audio_epoch_missing", false
	}
	if utteranceID == "" {
		return humanSpeechProof{}, "human_speech_utterance_id_missing", false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := humanSpeechDecisionKey(audioEpoch, utteranceID)
	deadline := time.Now().Add(humanSpeechGateWait)
	for {
		now := time.Now()
		s.audioVADMu.Lock()
		if decision, ok := s.humanSpeechDecisions[key]; ok {
			age := now.Sub(decision.DecidedAt)
			if age >= 0 && age <= humanSpeechDecisionTTL {
				s.audioVADMu.Unlock()
				return decision.Proof, decision.Reason, true
			}
			delete(s.humanSpeechDecisions, key)
		}
		observation := audioVADObservation{}
		reason := "human_speech_missing_observation"
		accepted := false
		terminal := false
		if s.audioVAD == nil {
			reason = "human_speech_vad_unavailable"
		} else if s.audioVADAudioEpoch != audioEpoch {
			reason = "human_speech_audio_epoch_mismatch"
		} else if s.audioVADWindowID <= 0 {
			reason = "human_speech_window_missing"
		} else if audioRange.Timed {
			observation, accepted = s.matchingHumanSpeechObservationLocked(audioRange)
			backpressureOverlaps := s.audioVADBackpressureOverlapsLocked(audioRange)
			switch {
			case accepted:
				reason = "human_speech_stable"
			case backpressureOverlaps:
				reason = "human_speech_detector_backpressure"
				terminal = true
			case s.audioVADProcessedEndMS >= audioRange.EndMS+humanSpeechRangeTrailMS:
				reason = "human_speech_not_confirmed"
				terminal = true
			case s.audioVADUnavailable:
				reason = "human_speech_detector_unavailable"
			default:
				reason = "human_speech_detector_pending"
			}
		} else {
			observation = s.audioVADConfirmed
			switch {
			case s.audioVADUnavailable:
				reason = "human_speech_detector_unavailable"
			case observation.WindowID == 0 || observation.WindowID != s.audioVADWindowID:
				reason = "human_speech_window_mismatch"
			case observation.Connection == 0:
				reason = "human_speech_connection_missing"
			case observation.Sequence == 0:
				reason = "human_speech_sequence_missing"
			case !humanSpeechObservationNewer(observation, s.audioVADConsumedConnection, s.audioVADConsumedSequence):
				reason = "human_speech_not_fresh"
			case observation.ObservedAt.IsZero() || now.Sub(observation.ObservedAt) < 0 || now.Sub(observation.ObservedAt) > humanSpeechEvidenceMaxAge:
				reason = "human_speech_stale_observation"
			case !validStableHumanSpeechObservation(observation):
				reason = "human_speech_not_confirmed"
			default:
				accepted = true
				reason = "human_speech_stable"
			}
		}
		if accepted {
			proof := humanSpeechProof{AudioEpoch: audioEpoch, UtteranceID: utteranceID, Observation: observation}
			s.audioVADConsumedConnection = observation.Connection
			s.audioVADConsumedSequence = observation.Sequence
			s.pruneHumanSpeechDecisionsLocked(now)
			if s.humanSpeechDecisions == nil {
				s.humanSpeechDecisions = make(map[string]humanSpeechDecision)
			}
			s.humanSpeechDecisions[key] = humanSpeechDecision{Proof: proof, Reason: reason, DecidedAt: now}
			s.audioVADMu.Unlock()
			return proof, reason, true
		}
		changed := s.audioVADChangedLocked()
		if !wait || terminal || !now.Before(deadline) {
			if wait && !terminal && !now.Before(deadline) && audioRange.Timed {
				switch {
				case s.audioVADBackpressureOverlapsLocked(audioRange):
					reason = "human_speech_detector_backpressure"
				case s.audioVADUnavailable:
					reason = "human_speech_detector_unavailable"
				case s.audioVADProcessedEndMS == 0:
					reason = "human_speech_detector_unresponsive"
				default:
					reason = "human_speech_detector_lagging"
				}
			}
			s.audioVADMu.Unlock()
			return humanSpeechProof{}, reason, false
		}
		s.audioVADMu.Unlock()

		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return humanSpeechProof{}, "human_speech_context_cancelled", false
		case <-changed:
			if !timer.Stop() {
				<-timer.C
			}
		case <-timer.C:
		}
	}
}

func humanSpeechObservationNewer(observation audioVADObservation, connection, sequence uint64) bool {
	return observation.Connection > connection ||
		(observation.Connection == connection && observation.Sequence > sequence)
}

func (s *Session) matchingHumanSpeechObservationLocked(audioRange humanSpeechAudioRange) (audioVADObservation, bool) {
	if !audioRange.Timed || audioRange.EndMS <= audioRange.StartMS {
		return audioVADObservation{}, false
	}
	matchStartMS := maxInt64(0, audioRange.StartMS-humanSpeechRangeLeadMS)
	matchEndMS := audioRange.EndMS + humanSpeechRangeTrailMS
	for _, observation := range s.audioVADEvidence {
		// Playback interruption changes the VAD reset window but does not start a
		// new ASR audio epoch. Stream-relative timing remains authoritative across
		// that boundary, so evidence from the playback sub-window may authorize
		// the same utterance's later committed result.
		if observation.AudioEndMS <= 0 ||
			!humanSpeechObservationNewer(observation, s.audioVADConsumedConnection, s.audioVADConsumedSequence) ||
			!validStableHumanSpeechObservation(observation) {
			continue
		}
		speechStartMS := maxInt64(0, observation.AudioEndMS-int64(math.Ceil(observation.SpeechRunMS)))
		if observation.AudioEndMS >= matchStartMS && speechStartMS <= matchEndMS {
			return observation, true
		}
	}
	return audioVADObservation{}, false
}

func (s *Session) cachedHumanSpeechProof(audioEpoch int64, utteranceID string) (humanSpeechProof, bool) {
	if s == nil || !s.humanSpeechGateEnabled {
		return humanSpeechProof{}, false
	}
	now := time.Now()
	key := humanSpeechDecisionKey(audioEpoch, utteranceID)
	s.audioVADMu.Lock()
	decision, ok := s.humanSpeechDecisions[key]
	if ok {
		age := now.Sub(decision.DecidedAt)
		if age < 0 || age > humanSpeechDecisionTTL {
			delete(s.humanSpeechDecisions, key)
			ok = false
		}
	}
	s.audioVADMu.Unlock()
	return decision.Proof, ok
}

func annotateHumanSpeechEvidence(evidence *agentv1.TranscriptEvidence, proof humanSpeechProof) {
	if evidence == nil || proof.AudioEpoch <= 0 || proof.UtteranceID == "" {
		return
	}
	if evidence.Attributes == nil {
		evidence.Attributes = make(map[string]string)
	}
	if proof.FallbackReason != "" {
		evidence.Attributes[humanSpeechStatusEvidenceKey] = humanSpeechAcceptedEvidenceValue
		evidence.Attributes[humanSpeechSourceEvidenceKey] = humanSpeechASRFallbackSourceValue
		evidence.Attributes[humanSpeechPolicyEvidenceKey] = humanSpeechASRFallbackPolicyValue
		evidence.Attributes[humanSpeechAudioEpochEvidenceKey] = strconv.FormatInt(proof.AudioEpoch, 10)
		evidence.Attributes[humanSpeechObservedAtEvidenceKey] = strconv.FormatInt(proof.Observation.ObservedAt.UnixMilli(), 10)
		evidence.Attributes[humanSpeechUtteranceIDEvidenceKey] = proof.UtteranceID
		evidence.Attributes[humanSpeechFallbackReasonEvidenceKey] = proof.FallbackReason
		return
	}
	if proof.Observation.WindowID <= 0 {
		return
	}
	evidence.Attributes[humanSpeechStatusEvidenceKey] = humanSpeechAcceptedEvidenceValue
	evidence.Attributes[humanSpeechSourceEvidenceKey] = humanSpeechTurnDetectorSourceValue
	evidence.Attributes[humanSpeechPolicyEvidenceKey] = audioVADPolicyVersion
	evidence.Attributes[humanSpeechAudioEpochEvidenceKey] = strconv.FormatInt(proof.AudioEpoch, 10)
	evidence.Attributes[humanSpeechWindowIDEvidenceKey] = strconv.FormatInt(proof.Observation.WindowID, 10)
	evidence.Attributes[humanSpeechConnectionEvidenceKey] = strconv.FormatUint(proof.Observation.Connection, 10)
	evidence.Attributes[humanSpeechSequenceEvidenceKey] = strconv.FormatUint(proof.Observation.Sequence, 10)
	evidence.Attributes[humanSpeechProbabilityEvidenceKey] = strconv.FormatFloat(proof.Observation.SpeechProbability, 'f', -1, 64)
	evidence.Attributes[humanSpeechRunMSEvidenceKey] = strconv.FormatFloat(proof.Observation.SpeechRunMS, 'f', -1, 64)
	if proof.Observation.AudioEndMS > 0 {
		evidence.Attributes[humanSpeechAudioStartMSEvidenceKey] = strconv.FormatInt(proof.Observation.AudioStartMS, 10)
		evidence.Attributes[humanSpeechAudioEndMSEvidenceKey] = strconv.FormatInt(proof.Observation.AudioEndMS, 10)
	}
	evidence.Attributes[humanSpeechObservedAtEvidenceKey] = strconv.FormatInt(proof.Observation.ObservedAt.UnixMilli(), 10)
	evidence.Attributes[humanSpeechUtteranceIDEvidenceKey] = proof.UtteranceID
}

func (s *Session) annotateCachedHumanSpeechEvidence(evidence *agentv1.TranscriptEvidence, audioEpoch int64, utteranceID string) {
	if proof, ok := s.cachedHumanSpeechProof(audioEpoch, utteranceID); ok {
		annotateHumanSpeechEvidence(evidence, proof)
	}
}

// cacheHumanSpeechInfrastructureFallback preserves an accepted ASR final only
// when the detector transport itself failed. It never overrides a real
// vad_not_speech decision, empty text, rejected ASR quality, or identity/echo
// policy. Agent revalidates this versioned evidence and transcript quality.
func (s *Session) cacheHumanSpeechInfrastructureFallback(audioEpoch int64, result *agentv1.ASRResult, reason string) bool {
	if s == nil || result == nil || audioEpoch <= 0 || !humanSpeechDetectorInfrastructureFailure(reason) ||
		!result.GetShouldSubmit() || result.GetRevision() == 0 || strings.TrimSpace(result.GetText()) == "" ||
		!strings.EqualFold(strings.TrimSpace(result.GetQualityStatus()), "ACCEPTED") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(result.GetType())) {
	case "utterance_committed", "utterance_correction":
	default:
		return false
	}
	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	if utteranceID == "" {
		return false
	}
	now := time.Now()
	proof := humanSpeechProof{
		AudioEpoch: audioEpoch, UtteranceID: utteranceID,
		Observation: audioVADObservation{ObservedAt: now}, FallbackReason: strings.TrimSpace(reason),
	}
	key := humanSpeechDecisionKey(audioEpoch, utteranceID)
	s.audioVADMu.Lock()
	s.pruneHumanSpeechDecisionsLocked(now)
	if s.humanSpeechDecisions == nil {
		s.humanSpeechDecisions = make(map[string]humanSpeechDecision)
	}
	s.humanSpeechDecisions[key] = humanSpeechDecision{Proof: proof, Reason: reason, DecidedAt: now}
	s.audioVADMu.Unlock()
	if s.server != nil {
		s.server.warn(s.Context, "device_gateway.agent_audio.human_speech_infrastructure_fallback", s.ID, map[string]any{
			"reason": reason, "audio_epoch": audioEpoch, "utterance_id": utteranceID,
			"revision": result.GetRevision(), "text_bytes": len(strings.TrimSpace(result.GetText())),
		})
	}
	return true
}

func (s *Session) logHumanSpeechGateDecision(result *agentv1.ASRResult, stage, reason string, accepted bool) {
	if s == nil || s.server == nil || !s.humanSpeechGateEnabled {
		return
	}
	fields := map[string]any{
		"stage": stage, "accepted": accepted, "reason": reason,
		"audio_epoch": s.currentAudioEpoch(), "utterance_id": result.GetUtteranceId(),
		"revision": result.GetRevision(), "asr_type": result.GetType(),
		"text_bytes": len(strings.TrimSpace(result.GetText())),
	}
	startMS, endMS, timed := chatAudioTimingBounds(result.GetWords(), result.GetSpeakerWindows())
	audioRange := humanSpeechAudioRange{StartMS: startMS, EndMS: endMS, Timed: timed}
	s.audioVADMu.Lock()
	fields["asr_timed"] = timed
	fields["asr_audio_start_ms"] = startMS
	fields["asr_audio_end_ms"] = endMS
	fields["vad_processed_end_ms"] = s.audioVADProcessedEndMS
	fields["vad_unavailable"] = s.audioVADUnavailable
	fields["vad_backpressure"] = s.audioVADBackpressureOverlapsLocked(audioRange)
	fields["vad_backpressure_range_count"] = len(s.audioVADBackpressureRanges)
	fields["vad_stable_evidence_count"] = len(s.audioVADEvidence)
	s.audioVADMu.Unlock()
	if accepted {
		s.server.trace(s.Context, "device_gateway.agent_audio.human_speech_gate_accepted", s.ID, fields)
		return
	}
	s.server.log(s.Context, "device_gateway.agent_audio.human_speech_gate_rejected", s.ID, fields)
}

func (s *Session) playbackAudioVADEvidence(now time.Time) (audioVADObservation, string, bool) {
	if s == nil || s.currentAudioVAD() == nil {
		return audioVADObservation{}, "vad_not_configured", false
	}
	s.agentStateMu.Lock()
	active := s.playbackActiveLocked(now)
	var windowID int64
	if active {
		windowID = s.ensurePlaybackBargeInWindowLocked()
	}
	s.agentStateMu.Unlock()
	if !active || windowID <= 0 {
		return audioVADObservation{}, "vad_not_in_playback_window", false
	}
	s.audioVADMu.Lock()
	observation := s.audioVADLatest
	s.audioVADMu.Unlock()
	age := now.Sub(observation.ObservedAt)
	switch {
	case observation.WindowID != windowID:
		return observation, "vad_window_mismatch", false
	case observation.ObservedAt.IsZero():
		return observation, "vad_missing_observation", false
	case age < 0:
		return observation, "vad_future_observation", false
	case age > playbackAudioVADFreshness:
		return observation, "vad_stale_observation", false
	case !observation.IsSpeech && observation.RawIsSpeech:
		return observation, "vad_unstable_speech", false
	case !observation.IsSpeech:
		return observation, "vad_not_speech", false
	default:
		return observation, "vad_stable_speech", true
	}
}

func (s *Session) addPlaybackAudioVADLogFields(fields map[string]any, now time.Time) {
	if fields == nil {
		return
	}
	observation, reason, confirmed := s.playbackAudioVADEvidence(now)
	fields["vad_policy_version"] = audioVADPolicyVersion
	fields["vad_configured"] = s != nil && s.currentAudioVAD() != nil
	fields["vad_evidence_reason"] = reason
	fields["vad_confirmed_speech"] = confirmed
	fields["vad_is_speech"] = observation.IsSpeech
	fields["vad_raw_is_speech"] = observation.RawIsSpeech
	fields["vad_speech_probability"] = observation.SpeechProbability
	fields["vad_speech_run_ms"] = observation.SpeechRunMS
	fields["vad_silence_run_ms"] = observation.SilenceRunMS
	fields["vad_connection"] = observation.Connection
	fields["vad_sequence"] = observation.Sequence
	if !observation.ObservedAt.IsZero() {
		fields["vad_age_ms"] = now.Sub(observation.ObservedAt).Milliseconds()
	}
}
