package httpapi

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/audio"
	"device-gateway/internal/robot"
)

type agentDelivery struct {
	tts              *agentv1.TtsText
	pcm              []byte
	sampleRate       uint32
	channels         uint32
	playbackDuration time.Duration
	ttsFailure       string
	streamed         bool
	finalMarker      bool
	terminal         *agentv1.RunTerminal
	// pcmPending remains shared with already queued PCM jobs. A transport
	// failure may occur after the Agent terminal built this delivery snapshot;
	// reading the shared failure before final delivery prevents FAILED from
	// being overwritten by a stale successful terminal.
	pcmPending *pendingTTSAudio
}

type pendingTTSAudio struct {
	sentence           *sentencePlaybackDeclaration
	plan               *agentv1.TtsText
	finalMarker        bool
	started            *agentv1.TtsAudioStarted
	terminal           *agentv1.TtsAudioTerminal
	nextChunk          uint64
	pcm                []byte
	audioDuration      time.Duration
	playbackTextMarked bool
	pcmStreamID        string
	pcmStreamFailure   string
	pcmFailureReported bool
	cancelled          bool
}

// turnTTSStream owns exactly one robot URL for an Agent audio epoch. Each
// sentence delivery appends to this stream; only the run terminal closes it.
type turnTTSStream struct {
	stream           *ttsStream
	audioEpoch       int64
	sampleRate       uint32
	channels         uint32
	runID            string
	url              string
	err              string
	bufferedDuration time.Duration
	bufferedText     string
}

const maxBufferedTTSAudioBytes = 32 << 20
const pcmWebSocketFrameDuration = 20 * time.Millisecond

// A TTS provider can produce frames faster than real-time while the device
// writer deliberately paces them. Keep a bounded, ordered hand-off so that
// paced media writes never block the Agent Runtime receive loop or starve the
// next sentence's synthesis stream. No Player callback releases this queue.
const pcmStreamEgressQueueCapacity = 128

// Keep enough PCM queued on the device to absorb ordinary Wi-Fi, websocket,
// EBUS, and player scheduling jitter. This budget is shared by every delivery
// in one playback generation. Resetting it for each sentence lets buffered
// audio accumulate across sentence boundaries and can overflow the device
// ring even though every individual stream obeys this limit.
const pcmStreamMaxAhead = 480 * time.Millisecond

// At 24 kHz mono S16, 900 ms ahead + the existing 400 ms startup deadline
// + one 20 ms frame is 63360 bytes, below LS26's 64 KiB receive ring.
// This changes refill headroom, not the device startup threshold.
const pcmStreamPrefetchMaxAhead = 900 * time.Millisecond

// Robot playback directives are interrupting: a new URL stops the audio that
// is currently playing. Pace URL delivery by the exact PCM duration so Agent
// sentence chunks are heard in order without requiring a firmware change.
const ttsPlaybackDispatchGuard = 150 * time.Millisecond

func (s *Session) handleAgentTTSEvent(event *agentv1.TtsAudioEvent) {
	if event == nil || event.GetReady() != nil {
		return
	}
	if failure := event.GetError(); failure != nil {
		s.server.warn(s.Context, "device_gateway.agent_tts.error", s.ID, map[string]any{"reason_code": failure.GetReasonCode()})
		return
	}
	if started := event.GetStarted(); started != nil {
		runID := strings.TrimSpace(started.GetExecution().GetRunId())
		s.agentStateMu.Lock()
		invalidReason := ""
		if reason := s.outputFailureReasonLocked(runID, started.GetDeliveryId()); reason != "" {
			s.rememberOutputFailedDeliveryLocked(started.GetDeliveryId(), reason)
			invalidReason = "output_failed_run"
		} else if s.isInterruptedPlaybackRunLocked(runID) {
			invalidReason = "interrupted_run"
		} else if s.isStalePlaybackGenerationLocked(started.GetPlaybackGeneration()) {
			invalidReason = "stale_playback_generation"
		} else if s.stalePlaybackAudioEpochLocked(runID, started.GetAudioEpoch()) {
			invalidReason = "stale_audio_epoch"
		}
		s.agentStateMu.Unlock()
		if invalidReason != "" {
			s.server.log(s.Context, "device_gateway.agent_tts.started_dropped", s.ID, map[string]any{
				"delivery_id": started.GetDeliveryId(), "run_id": runID,
				"playback_generation": started.GetPlaybackGeneration(),
				"audio_epoch":         started.GetAudioEpoch(), "reason": invalidReason,
			})
			return
		}
		s.server.log(s.Context, "device_gateway.agent_tts.started", s.ID, map[string]any{
			"delivery_id": started.GetDeliveryId(), "output_id": started.GetOutputId(),
			"sentence_seq": started.GetSentenceSeq(), "sample_rate_hz": started.GetSampleRateHz(),
			"channel_count": started.GetChannelCount(),
		})
		s.agentStateMu.Lock()
		pending := s.pendingTTS[started.GetDeliveryId()]
		if pending == nil {
			pending = &pendingTTSAudio{}
			s.pendingTTS[started.GetDeliveryId()] = pending
		}
		if pending.started == nil && (pending.plan == nil || (pending.plan.GetUtteranceId() == started.GetUtteranceId() && pending.plan.GetOutputId() == started.GetOutputId() &&
			pending.plan.GetSentenceSeq() == started.GetSentenceSeq() && pending.plan.GetAudioEpoch() == started.GetAudioEpoch())) {
			pending.started = started
		}
		plan := pending.plan
		var pcmWrite *pendingPCMStreamWrite
		if s.useWebSocketPCMStream() {
			pcmWrite = s.preparePendingPCMStreamWriteLocked(pending)
		}
		s.agentStateMu.Unlock()
		fields := ttsStartedLatencyFields(started, plan)
		s.server.latency(s.Context, "tts", "tts_audio_started", s.ID, fields)
		s.enqueuePCMStreamEgressJob(pcmStreamEgressJob{write: pcmWrite})
		return
	}
	if chunk := event.GetAudio(); chunk != nil {
		var streamStart *pendingTTSStreamStart
		var pcmWrite *pendingPCMStreamWrite
		var firstPCMFields map[string]any
		s.agentStateMu.Lock()
		if reason := s.outputFailureReasonLocked("", chunk.GetDeliveryId()); reason != "" {
			s.agentStateMu.Unlock()
			s.server.log(s.Context, "device_gateway.agent_tts.output_failed_delivery_chunk_dropped", s.ID, map[string]any{
				"delivery_id": chunk.GetDeliveryId(), "chunk_seq": chunk.GetChunkSeq(), "reason": reason,
			})
			return
		}
		pending := s.pendingTTS[chunk.GetDeliveryId()]
		blockAlign := 2
		if pending != nil && pending.started != nil && pending.started.GetChannelCount() > 0 {
			blockAlign *= int(pending.started.GetChannelCount())
		}
		if pending != nil && pending.started != nil && chunk.GetChunkSeq() == pending.nextChunk+1 && len(chunk.GetPcm()) > 0 && len(chunk.GetPcm())%blockAlign == 0 && len(pending.pcm)+len(chunk.GetPcm()) <= maxBufferedTTSAudioBytes {
			firstChunk := pending.nextChunk == 0
			pending.nextChunk = chunk.GetChunkSeq()
			pending.pcm = append(pending.pcm, chunk.GetPcm()...)
			chunkDuration := pcm16PlaybackDuration(chunk.GetPcm(), pending.started.GetSampleRateHz(), pending.started.GetChannelCount())
			pending.audioDuration += chunkDuration
			if firstChunk {
				firstPCMFields = ttsChunkLatencyFields(chunk, pending.plan, pending.started, pending.audioDuration)
			}
			if s.useSingleURLTTSStream() {
				streamStart = s.startPendingTTSStreamLocked(pending)
			} else if s.useWebSocketPCMStream() {
				pcmWrite = s.preparePendingPCMStreamWriteLocked(pending)
			}
		}
		s.agentStateMu.Unlock()
		if firstPCMFields != nil {
			s.server.latency(s.Context, "playback", "tts_first_pcm_received", s.ID, firstPCMFields)
		}
		if streamStart != nil {
			s.deliverPendingTTSStream(streamStart)
		}
		s.enqueuePCMStreamEgressJob(pcmStreamEgressJob{write: pcmWrite})
		return
	}
	terminal := event.GetTerminal()
	if terminal == nil {
		return
	}
	s.agentStateMu.Lock()
	failedReason := s.outputFailureReasonLocked("", terminal.GetDeliveryId())
	s.agentStateMu.Unlock()
	if failedReason != "" {
		s.server.log(s.Context, "device_gateway.agent_tts.output_failed_delivery_terminal_dropped", s.ID, map[string]any{
			"delivery_id": terminal.GetDeliveryId(), "state": terminal.GetState().String(),
			"total_chunks": terminal.GetTotalChunks(), "reason": failedReason,
		})
		return
	}
	s.server.log(s.Context, "device_gateway.agent_tts.terminal", s.ID, map[string]any{
		"delivery_id": terminal.GetDeliveryId(), "state": terminal.GetState().String(),
		"total_chunks": terminal.GetTotalChunks(), "reason_code": terminal.GetReasonCode(),
	})
	s.agentStateMu.Lock()
	pending := s.pendingTTS[terminal.GetDeliveryId()]
	if pending == nil {
		pending = &pendingTTSAudio{}
		s.pendingTTS[terminal.GetDeliveryId()] = pending
	}
	pending.terminal = terminal
	terminalFields := ttsTerminalLatencyFields(terminal, pending.plan, pending.started, pending.audioDuration)
	var delivery *agentDelivery
	var pcmWrite *pendingPCMStreamWrite
	var pcmEnd *pendingPCMStreamEnd
	if s.useWebSocketPCMStream() && pending.plan != nil {
		pcmWrite = s.preparePendingPCMStreamWriteLocked(pending)
		pcmEnd, delivery = s.completePendingPCMStreamLocked(terminal.GetDeliveryId(), pending)
	} else if s.useSingleURLTTSStream() && pending.plan != nil && s.liveTTS != nil && pending.plan.GetAudioEpoch() == s.liveTTS.audioEpoch {
		delete(s.pendingTTS, terminal.GetDeliveryId())
		failure := ""
		if terminal.GetState() != agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED || terminal.GetTotalChunks() != pending.nextChunk || s.liveTTS.err != "" {
			failure = "AGENT_TTS_DELIVERY_FAILED"
			if s.liveTTS.err != "" {
				failure = s.liveTTS.err
			}
		}
		delivery = &agentDelivery{tts: pending.plan, playbackDuration: pending.audioDuration, ttsFailure: failure, streamed: true}
		if isGroupModeAnnouncementRun(pending.plan.GetExecution().GetRunId()) {
			s.closeLiveTTSStreamLocked(pending.plan.GetExecution().GetRunId())
		}
	} else {
		delivery = s.completedTTSAudioLocked(terminal.GetDeliveryId(), pending)
	}
	delivery = s.attachDeferredAgentTerminalIfReadyLocked(pendingTTSRunID(pending), delivery)
	s.agentStateMu.Unlock()
	s.server.latency(s.Context, "playback", "tts_audio_terminal", s.ID, terminalFields)
	s.enqueuePCMStreamEgressJob(pcmStreamEgressJob{
		write: pcmWrite, end: pcmEnd, delivery: delivery,
	})
}

type pendingPCMStreamWrite struct {
	tts                     *agentv1.TtsText
	streamID                string
	pcm                     []byte
	sampleRate              uint32
	channels                uint32
	start                   bool
	pending                 *pendingTTSAudio
	ownerRunID              string
	ownerAudioEpoch         int64
	ownerPlaybackGeneration uint64
	ownerControlEpoch       uint64
}

type pendingPCMStreamEnd struct {
	tts        *agentv1.TtsText
	streamID   string
	cancel     bool
	reasonCode string
	pending    *pendingTTSAudio
}

type pendingPCMStreamCancel struct {
	streamID           string
	deliveryID         string
	reasonCode         string
	playbackGeneration uint64
}

type pcmStreamEgressJob struct {
	write    *pendingPCMStreamWrite
	end      *pendingPCMStreamEnd
	delivery *agentDelivery
}

// startPCMStreamEgressForwarder owns the only asynchronous PCM writer for a
// Session. Ordering is deliberately preserved: concurrent media writers would
// make playback generations and device feedback ambiguous.
func (s *Session) startPCMStreamEgressForwarder() {
	if s == nil || s.Context == nil || s.pcmStreamEgressQueue == nil {
		return
	}
	go func() {
		for {
			select {
			case <-s.Context.Done():
				return
			case job := <-s.pcmStreamEgressQueue:
				s.deliverPCMStreamEgressJob(job)
			}
		}
	}()
}

// enqueuePCMStreamEgressJob makes TTS receipt non-blocking with respect to
// device playback. A cancelled or superseded job is still harmless: the
// existing pending.cancelled and playback-generation fences are checked by
// the delivery path before any PCM can reach the media socket.
//
// Some focused unit tests construct Session values directly. Keep their
// historical synchronous behavior when no session-owned queue exists.
func (s *Session) enqueuePCMStreamEgressJob(job pcmStreamEgressJob) {
	if job.write == nil && job.end == nil && job.delivery == nil {
		return
	}
	if s == nil || !s.useWebSocketPCMStream() || s.Context == nil || s.pcmStreamEgressQueue == nil {
		s.deliverPCMStreamEgressJob(job)
		return
	}
	select {
	case s.pcmStreamEgressQueue <- job:
	case <-s.Context.Done():
	}
}

// handleAgentTTSReady establishes a new transport epoch for speaker output.
// It is the only place where an Agent process restart may rebase the numeric
// playback generation. Player callbacks and Playback(CANCELLED) never do so.
func (s *Session) handleAgentTTSReady(runtimeEpoch uint64, ready *agentv1.TtsAudioReady) {
	if s == nil || ready == nil || runtimeEpoch == 0 {
		return
	}
	generation := ready.GetPlaybackGeneration()
	if generation == 0 {
		// Compatibility with older Agent builds that emitted an empty Ready.
		generation = 1
	}
	before := s.coordinatorSnapshot()
	coordinated := s.coordinatePlaybackEpochReady(runtimeEpoch, generation)
	if !coordinated.Accepted {
		if s.server != nil {
			s.server.log(s.Context, "device_gateway.agent_tts.ready_rejected", s.ID, map[string]any{
				"runtime_epoch": runtimeEpoch, "playback_generation": generation,
				"current_runtime_epoch": before.Runtime.Epoch, "current_playback_epoch": before.PlaybackEpoch,
			})
		}
		return
	}

	s.agentStateMu.Lock()
	previousGeneration := s.playbackGeneration
	s.playbackGeneration = generation
	s.playbackGenerationSeen = generation
	s.playbackLocalInterruptPending = false
	s.clearPlaybackPCMCandidateLocked()
	pcmCancels := s.pendingPCMStreamCancelsLocked("AGENT_TTS_EPOCH_REPLACED")
	cancelled := s.cancelAndClearPendingTTSLocked()
	s.closeLiveTTSStreamLocked("")
	if previousGeneration != generation || before.PlaybackEpoch != runtimeEpoch {
		s.signalPlaybackGenerationChangedLocked()
	}
	s.agentStateMu.Unlock()

	s.deliverPendingPCMStreamCancels(pcmCancels)
	if s.protocol == sessionProtocolXiaozhi {
		_ = s.closeXiaozhiTTSSession()
	}
	for _, tts := range cancelled {
		s.sendAgentPlaybackTelemetryAt(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED,
			"AGENT_TTS_EPOCH_REPLACED", time.Now())
	}
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.agent_tts.playback_epoch_ready", s.ID, map[string]any{
			"runtime_epoch": runtimeEpoch, "previous_playback_epoch": before.PlaybackEpoch,
			"previous_playback_generation": previousGeneration, "playback_generation": generation,
			"cancelled_tts": len(cancelled), "cancelled_pcm_streams": len(pcmCancels),
		})
	}
}

func (s *Session) deliverPCMStreamEgressJob(job pcmStreamEgressJob) {
	if s == nil {
		return
	}
	writeDropped := job.write != nil && s.dropInvalidPCMStreamWrite(job.write, "egress_dequeue")
	if !writeDropped {
		if err := s.deliverPendingPCMStreamWrite(job.write); err != nil && job.delivery != nil {
			job.delivery.ttsFailure = "ROBOT_PCM_STREAM_WRITE_FAILED"
		}
	}
	if err := s.deliverPendingPCMStreamEnd(job.end); err != nil && job.delivery != nil {
		job.delivery.ttsFailure = "ROBOT_PCM_STREAM_END_FAILED"
	}
	if job.delivery != nil {
		s.reconcilePCMStreamDeliveryFailure(job.delivery)
		s.enqueueAgentDelivery(*job.delivery)
	}
}

func (s *Session) reconcilePCMStreamDeliveryFailure(delivery *agentDelivery) {
	if s == nil || delivery == nil || delivery.pcmPending == nil {
		return
	}
	s.agentStateMu.Lock()
	failure := delivery.pcmPending.pcmStreamFailure
	s.agentStateMu.Unlock()
	if failure != "" {
		delivery.ttsFailure = failure
	}
}

func (s *Session) rememberOutputFailedDeliveryLocked(deliveryID, reason string) {
	deliveryID = strings.TrimSpace(deliveryID)
	if deliveryID == "" || strings.TrimSpace(reason) == "" {
		return
	}
	if s.outputFailedDeliveries == nil {
		s.outputFailedDeliveries = make(map[string]string)
	}
	s.outputFailedDeliveries[deliveryID] = reason
}

func (s *Session) outputFailureReasonLocked(runID, deliveryID string) string {
	if deliveryID = strings.TrimSpace(deliveryID); deliveryID != "" {
		if reason := s.outputFailedDeliveries[deliveryID]; reason != "" {
			return reason
		}
	}
	if runID = strings.TrimSpace(runID); runID != "" {
		return s.outputFailedRuns[runID]
	}
	return ""
}

func (s *Session) isOutputFailedRunLocked(runID string) bool {
	return s.outputFailureReasonLocked(runID, "") != ""
}

// fencePCMOutputRunLocked gives a Media send failure exactly one owner: the
// current output Run. All of that Run's queued and late audio is discarded so
// it cannot resume on a replacement Media epoch. The logical Session, Control
// link, capture state and later Runs are deliberately preserved.
func (s *Session) fencePCMOutputRunLocked(tts *agentv1.TtsText, primary *pendingTTSAudio,
	reason string) ([]*agentv1.TtsText, *agentv1.RunTerminal) {
	if tts == nil || tts.GetExecution() == nil || strings.TrimSpace(reason) == "" {
		return nil, nil
	}
	if primary != nil {
		primary.pcmStreamFailure = reason
		primary.cancelled = true
	}
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	deliveryID := strings.TrimSpace(tts.GetDeliveryId())
	if s.outputFailedRuns == nil {
		s.outputFailedRuns = make(map[string]string)
	}
	if runID != "" {
		s.outputFailedRuns[runID] = reason
	}
	s.rememberOutputFailedDeliveryLocked(deliveryID, reason)
	cancelled := make([]*agentv1.TtsText, 0)
	for pendingDeliveryID, pending := range s.pendingTTS {
		if pendingDeliveryID != deliveryID && (runID == "" || pendingTTSRunID(pending) != runID) {
			continue
		}
		if pending == nil {
			delete(s.pendingTTS, pendingDeliveryID)
			continue
		}
		pending.pcmStreamFailure = reason
		pending.cancelled = true
		s.rememberOutputFailedDeliveryLocked(pendingDeliveryID, reason)
		if pending.plan != nil && pendingDeliveryID != deliveryID {
			cancelled = append(cancelled, pending.plan)
		}
		delete(s.pendingTTS, pendingDeliveryID)
	}
	var deferred *agentv1.RunTerminal
	if s.deferredAgentTerminal != nil &&
		strings.TrimSpace(s.deferredAgentTerminal.GetRunId()) == runID &&
		!s.hasPendingTTSForRunLocked(runID) {
		deferred = s.deferredAgentTerminal
		s.deferredAgentTerminal = nil
	}
	return cancelled, deferred
}

type activePCMStream struct {
	opusEncoder          audio.OpusEncoder
	sampleRate, channels uint32
	pendingPCMStreamCancel
	done                chan struct{}
	cancellationStarted chan struct{}
	inputEnded          chan struct{}
	tts                 *agentv1.TtsText
	pending             *pendingTTSAudio
	playbackDuration    time.Duration
	playbackStartedAt   time.Time
	pacing              pcmStreamPacingLedger
	lastFrameSentAt     time.Time
	maxFrameGap         time.Duration
	maxMediaWrite       time.Duration
	sentFrame           bool
	nextChunkSeq        uint64
	inputEndedAt        time.Time
	cancelling          bool
	ownerControlEpoch   uint64
}

type pcmControlReplacementOutcome struct {
	failedTTS     *agentv1.TtsText
	reportFailure bool
	cancelled     []*agentv1.TtsText
	deferred      *agentv1.RunTerminal
	streamID      string
	deliveryID    string
	fromEpoch     uint64
	toEpoch       uint64
}

// prepareBrowserPCMControlReplacement fences only the browser/dev-console
// playback that was bound to the retiring control transport. The logical
// conversation and capture state survive, while the old Run cannot leak PCM
// into the replacement connection.
func (s *Session) prepareBrowserPCMControlReplacement(nextEpoch uint64) pcmControlReplacementOutcome {
	outcome := pcmControlReplacementOutcome{toEpoch: nextEpoch}
	if s == nil || s.mediaWebSocketRequired() || nextEpoch == 0 {
		return outcome
	}
	s.agentStateMu.Lock()
	active := s.activePCMStream
	if active == nil || active.cancelling {
		s.agentStateMu.Unlock()
		return outcome
	}
	outcome.failedTTS = active.tts
	outcome.streamID = active.streamID
	outcome.deliveryID = active.deliveryID
	outcome.fromEpoch = active.ownerControlEpoch
	pending := active.pending
	if current := s.pendingTTS[active.deliveryID]; current != nil &&
		current.pcmStreamID == active.streamID && pending == nil {
		pending = current
	}
	outcome.reportFailure = true
	if pending != nil {
		pending.pcmStreamFailure = "ROBOT_CONTROL_TRANSPORT_REPLACED"
		outcome.reportFailure = !pending.pcmFailureReported
		pending.pcmFailureReported = true
	}
	s.markPCMStreamCancellingLocked(active)
	cancel := active.pendingPCMStreamCancel
	cancel.reasonCode = "CONTROL_TRANSPORT_REPLACED"
	s.pendingControlPCMCancels = append(s.pendingControlPCMCancels, cancel)
	outcome.cancelled, outcome.deferred = s.fencePCMOutputRunLocked(
		active.tts, pending, "ROBOT_CONTROL_TRANSPORT_REPLACED")
	s.agentStateMu.Unlock()
	return outcome
}

func (s *Session) finalizeBrowserPCMControlReplacement(outcome pcmControlReplacementOutcome) {
	if s == nil || outcome.failedTTS == nil {
		return
	}
	if outcome.reportFailure {
		s.coordinateOutputTerminal(outcome.failedTTS, true, "ROBOT_CONTROL_TRANSPORT_REPLACED")
		s.sendAgentPlayback(outcome.failedTTS, agentv1.PlaybackState_PLAYBACK_FAILED,
			"ROBOT_CONTROL_TRANSPORT_REPLACED")
	}
	for _, cancelledTTS := range outcome.cancelled {
		s.sendAgentPlayback(cancelledTTS, agentv1.PlaybackState_PLAYBACK_CANCELLED,
			"OUTPUT_FAILED_TO_SEND")
	}
	if outcome.deferred != nil {
		s.enqueueAgentDelivery(agentDelivery{terminal: outcome.deferred})
	}
	if s.server != nil {
		s.server.warn(s.Context, "device_gateway.agent_tts.control_transport_replaced", s.ID, map[string]any{
			"stream_id": outcome.streamID, "delivery_id": outcome.deliveryID,
			"previous_control_epoch": outcome.fromEpoch, "control_epoch": outcome.toEpoch,
		})
	}
}

// flushBrowserPCMControlReplacement runs only after the replacement's
// connected frame. This preserves protocol ordering while making cancellation
// explicit to browser players that retain local state across reconnects.
func (s *Session) flushBrowserPCMControlReplacement(controlEpoch uint64) {
	if s == nil || s.mediaWebSocketRequired() || controlEpoch == 0 {
		return
	}
	s.agentStateMu.Lock()
	cancels := append([]pendingPCMStreamCancel(nil), s.pendingControlPCMCancels...)
	s.pendingControlPCMCancels = nil
	s.agentStateMu.Unlock()
	s.deliverPendingPCMStreamCancels(cancels)
}

const pcmStreamControlWriteTimeout = 300 * time.Millisecond

// markCancellingLocked changes the active stream from normal output to local
// cancellation. Waiters are notified immediately; done closes when Gateway
// releases the slot and never waits for a device callback.
func (s *Session) markPCMStreamCancellingLocked(active *activePCMStream) {
	if active == nil || active.cancelling {
		return
	}
	active.cancelling = true
	if active.cancellationStarted != nil {
		close(active.cancellationStarted)
	}
}

func (s *Session) useWebSocketPCMStream() bool {
	return s != nil && s.param.PlaybackFeedback && s.param.PCMStreamPlayback
}

func (s *Session) preparePendingPCMStreamWriteLocked(pending *pendingTTSAudio) *pendingPCMStreamWrite {
	if pending == nil || pending.plan == nil || pending.started == nil || len(pending.pcm) == 0 ||
		pending.pcmStreamFailure != "" {
		return nil
	}
	sampleRate := pending.started.GetSampleRateHz()
	channels := pending.started.GetChannelCount()
	blockAlign := int(channels) * 2
	if sampleRate < 8000 || sampleRate > 48000 || channels < 1 || channels > 2 ||
		blockAlign <= 0 || len(pending.pcm)%blockAlign != 0 {
		pending.pcmStreamFailure = "AGENT_TTS_INVALID_PCM"
		return nil
	}
	start := pending.pcmStreamID == ""
	if start {
		pending.pcmStreamID = newID("pcm-stream")
	}
	write := &pendingPCMStreamWrite{
		tts: pending.plan, streamID: pending.pcmStreamID, pcm: pending.pcm,
		sampleRate: sampleRate, channels: channels, start: start, pending: pending,
	}
	// Agent Runtime TTS is owned by the Run/generation that was current when its
	// PCM was accepted. The asynchronous egress queue is deliberately allowed to
	// outlive RunTerminal: a completed producer must not truncate audio that is
	// already accepted for the current playback generation.
	write.ownerRunID = strings.TrimSpace(pending.plan.GetExecution().GetRunId())
	write.ownerAudioEpoch = pending.plan.GetAudioEpoch()
	write.ownerPlaybackGeneration = pending.plan.GetPlaybackGeneration()
	pending.pcm = nil
	return write
}

func (s *Session) invalidPCMStreamWriteReasonLocked(write *pendingPCMStreamWrite) string {
	if write == nil || write.tts == nil {
		return "invalid_write"
	}
	if isExternalSpeechRun(write.ownerRunID) && !s.externalSpeechOwned(write.ownerRunID) {
		return "external_speech_owner_changed"
	}
	if s.phase6RecalledRuns[write.ownerRunID] {
		return "semantic_recall_cancelled"
	}
	if write.pending != nil && write.pending.cancelled {
		return "pending_cancelled"
	}
	if write.ownerAudioEpoch > 0 && s.audioEpoch > 0 && write.ownerAudioEpoch != s.audioEpoch {
		return "audio_epoch_changed"
	}
	if s.stalePlaybackAudioEpochLocked(write.ownerRunID, write.ownerAudioEpoch) {
		return "stale_audio_epoch"
	}
	if s.isStalePlaybackGenerationLocked(write.ownerPlaybackGeneration) {
		return "stale_playback_generation"
	}
	if s.isInterruptedPlaybackRunLocked(write.ownerRunID) {
		return "interrupted_run"
	}
	if s.isOutputFailedRunLocked(write.ownerRunID) {
		return "output_failed_run"
	}
	// Do not compare ownerRunID with the mutable agentRunID here. RunTerminal
	// clears agentRunID before the paced PCM egress necessarily drains. Real
	// supersession is fenced by audio epoch, playback generation and the
	// interrupted-run set above; treating normal Run completion as supersession
	// drops the last sentence and leaves the Coordinator output open.
	return ""
}

func pcmStreamWriteCancellationReason(reason string) string {
	switch reason {
	case "stale_playback_generation":
		return "STALE_PLAYBACK_GENERATION"
	case "audio_epoch_changed", "stale_audio_epoch":
		return "STALE_AUDIO_EPOCH"
	case "interrupted_run":
		return "INTERRUPTED_PLAYBACK_RUN"
	case "output_failed_run":
		return "OUTPUT_FAILED_TO_SEND"
	case "superseded_run":
		return "SUPERSEDED_AGENT_RUN"
	default:
		return "PCM_STREAM_EGRESS_CANCELLED"
	}
}

func (s *Session) logInvalidPCMStreamWrite(write *pendingPCMStreamWrite, stage, reason string) {
	if s == nil || s.server == nil || write == nil || write.tts == nil || reason == "" {
		return
	}
	s.server.log(s.Context, "device_gateway.agent_tts.pcm_stream_egress_dropped", s.ID, map[string]any{
		"stage": stage, "reason": reason,
		"run_id": write.ownerRunID, "current_run_id": s.currentAgentRunID(),
		"delivery_id": write.tts.GetDeliveryId(), "stream_id": write.streamID,
		"audio_epoch":         write.ownerAudioEpoch,
		"playback_generation": write.ownerPlaybackGeneration,
	})
}

func (s *Session) dropInvalidPCMStreamWrite(write *pendingPCMStreamWrite, stage string) bool {
	if s == nil || write == nil || write.tts == nil {
		return write != nil
	}
	s.agentStateMu.Lock()
	reason := s.invalidPCMStreamWriteReasonLocked(write)
	s.agentStateMu.Unlock()
	if reason == "" {
		return false
	}
	s.logInvalidPCMStreamWrite(write, stage, reason)
	if !s.hasDeliveredTTS(write.tts.GetDeliveryId()) {
		s.sendAgentPlayback(write.tts, agentv1.PlaybackState_PLAYBACK_CANCELLED,
			pcmStreamWriteCancellationReason(reason))
	}
	return true
}

// cancelInvalidActivePCMStream handles the narrow race where ownership changes
// after START was sent but before all PCM frames were written. Generation
// advancement normally sends this cancellation first; this fallback makes the
// media fence self-contained when a Run is superseded without that ordering.
func (s *Session) cancelInvalidActivePCMStream(write *pendingPCMStreamWrite, stage string) bool {
	if s == nil || write == nil || write.tts == nil {
		return true
	}
	var cancel *pendingPCMStreamCancel
	s.agentStateMu.Lock()
	reason := s.invalidPCMStreamWriteReasonLocked(write)
	active := s.activePCMStream
	if reason != "" && active != nil && active.streamID == write.streamID &&
		active.deliveryID == write.tts.GetDeliveryId() && !active.cancelling {
		value := active.pendingPCMStreamCancel
		value.reasonCode = pcmStreamWriteCancellationReason(reason)
		s.markPCMStreamCancellingLocked(active)
		cancel = &value
	}
	s.agentStateMu.Unlock()
	if reason == "" {
		return false
	}
	s.logInvalidPCMStreamWrite(write, stage, reason)
	if cancel != nil {
		s.deliverPendingPCMStreamCancels([]pendingPCMStreamCancel{*cancel})
	}
	return true
}

func (s *Session) cancelAndClearPendingTTSLocked() []*agentv1.TtsText {
	cancelled := make([]*agentv1.TtsText, 0, len(s.pendingTTS))
	for _, pending := range s.pendingTTS {
		if pending == nil {
			continue
		}
		pending.cancelled = true
		if pending.plan != nil {
			cancelled = append(cancelled, pending.plan)
		}
	}
	s.pendingTTS = make(map[string]*pendingTTSAudio)
	s.deferredAgentTerminal = nil
	return cancelled
}

func (s *Session) completePendingPCMStreamLocked(deliveryID string, pending *pendingTTSAudio) (*pendingPCMStreamEnd, *agentDelivery) {
	if pending == nil || pending.plan == nil || pending.terminal == nil {
		return nil, nil
	}
	delete(s.pendingTTS, deliveryID)
	failure := pending.pcmStreamFailure
	if pending.terminal.GetState() != agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED ||
		pending.terminal.GetTotalChunks() != pending.nextChunk || pending.nextChunk == 0 ||
		pending.started == nil || pending.pcmStreamID == "" {
		failure = "AGENT_TTS_DELIVERY_FAILED"
	}
	var end *pendingPCMStreamEnd
	if pending.pcmStreamID != "" {
		end = &pendingPCMStreamEnd{
			tts: pending.plan, streamID: pending.pcmStreamID,
			cancel: failure != "", reasonCode: failure, pending: pending,
		}
		if failure != "" && s.activePCMStream != nil &&
			s.activePCMStream.deliveryID == deliveryID &&
			s.activePCMStream.streamID == pending.pcmStreamID {
			s.markPCMStreamCancellingLocked(s.activePCMStream)
		}
	}
	return end, &agentDelivery{
		tts: pending.plan, playbackDuration: pending.audioDuration,
		ttsFailure: failure, streamed: true, pcmPending: pending,
	}
}

func pendingTTSRunID(pending *pendingTTSAudio) string {
	if pending == nil {
		return ""
	}
	if pending.plan != nil {
		return strings.TrimSpace(pending.plan.GetExecution().GetRunId())
	}
	if pending.started != nil {
		return strings.TrimSpace(pending.started.GetExecution().GetRunId())
	}
	return ""
}

func (s *Session) hasPendingTTSForRunLocked(runID string) bool {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return false
	}
	for _, pending := range s.pendingTTS {
		if pending != nil && !pending.cancelled && pendingTTSRunID(pending) == runID {
			return true
		}
	}
	return false
}

func (s *Session) attachDeferredAgentTerminalIfReadyLocked(runID string, delivery *agentDelivery) *agentDelivery {
	terminal := s.deferredAgentTerminal
	if terminal == nil || strings.TrimSpace(terminal.GetRunId()) != strings.TrimSpace(runID) || s.hasPendingTTSForRunLocked(runID) {
		return delivery
	}
	s.deferredAgentTerminal = nil
	if delivery == nil {
		delivery = &agentDelivery{}
	}
	delivery.terminal = terminal
	return delivery
}

// devicePCMFinalSentence separates an Agent output boundary from the physical
// player boundary. QUICK_BRIDGE is a complete logical output, but when it wins
// arbitration MAIN follows on the same playback generation. Keeping the
// device stream non-final lets firmware reuse its open decoder, PA and buffer.
// If MAIN never arrives, the device's bounded continuation timeout closes the
// stream locally; no playback feedback is required to unblock the Agent.
func devicePCMFinalSentence(tts *agentv1.TtsText) bool {
	return tts != nil && tts.GetFinalSentence() && tts.GetLane() != agentv1.OutputLane_OUTPUT_QUICK_BRIDGE
}

func (s *Session) deliverPendingPCMStreamWrite(write *pendingPCMStreamWrite) error {
	if write == nil || write.tts == nil || len(write.pcm) == 0 {
		return nil
	}
	if s.dropInvalidPCMStreamWrite(write, "before_write") {
		return nil
	}
	if write.start {
		// Physical player readiness is device-local. Waiting for player health or a
		// playback ACK here made an unrelated lost callback block every later
		// response. A connected Media link plus a valid generation fence is the
		// complete server-side admission rule.
		if !s.coordinateOutputOpen(write.tts) {
			s.server.warn(s.Context, "device_gateway.voice_coordinator.output_start_rejected", s.ID, map[string]any{
				"run_id": write.ownerRunID, "delivery_id": write.tts.GetDeliveryId(),
				"stream_id": write.streamID, "audio_epoch": write.ownerAudioEpoch,
				"playback_generation": write.ownerPlaybackGeneration,
			})
			s.failPendingPCMStream(write, "COORDINATOR_OUTPUT_REJECTED", nil)
			return nil
		}
		if !s.reserveActivePCMStream(write) {
			return nil
		}
		cid, rid := s.currentInteractionIDs()
		physicalFinalSentence := devicePCMFinalSentence(write.tts)
		frame := robot.PCMStreamStartFrame(cid, rid, write.streamID,
			write.tts.GetDeliveryId(), write.sampleRate, write.channels,
			write.tts.GetPlaybackGeneration(), physicalFinalSentence,
			s.param.PCMStreamOutputLane, uint32(write.tts.GetLane()))
		s.agentStateMu.Lock()
		active := s.activePCMStream
		if active != nil && active.opusEncoder != nil {
			frame = robot.OpusStreamStartFrame(cid, rid, write.streamID, write.tts.GetDeliveryId(), write.sampleRate, write.channels, write.tts.GetPlaybackGeneration(), physicalFinalSentence, s.param.PCMStreamOutputLane, uint32(write.tts.GetLane()), 20)
		}
		// 字幕跟随已通过输出仲裁的同一句音频 START，避免提前展示旧回复。
		frame["caption_text"] = write.tts.GetText()
		invalidReason := s.invalidPCMStreamWriteReasonLocked(write)
		if active == nil || active.cancelling || invalidReason != "" ||
			active.streamID != write.streamID || active.deliveryID != write.tts.GetDeliveryId() {
			if invalidReason != "" && active != nil && active.streamID == write.streamID &&
				active.deliveryID == write.tts.GetDeliveryId() {
				s.clearActivePCMStreamLocked(active.deliveryID, active.streamID)
			}
			s.agentStateMu.Unlock()
			if invalidReason != "" {
				s.logInvalidPCMStreamWrite(write, "before_start_frame", invalidReason)
			}
			return nil
		}
		// TTS dispatch, not device playback feedback, closes recall.
		if !s.commitPhase6RecallOutputLocked(write.ownerRunID) {
			s.agentStateMu.Unlock()
			return nil
		}
		s.agentStateMu.Unlock()
		controlEpoch, err := s.writeSentencePCMStart(write, frame)
		if err != nil {
			s.failPendingPCMStream(write, "ROBOT_PCM_STREAM_START_FAILED", err)
			return err
		}
		write.ownerControlEpoch = controlEpoch
		s.agentStateMu.Lock()
		active = s.activePCMStream
		if active != nil && active.streamID == write.streamID &&
			active.deliveryID == write.tts.GetDeliveryId() {
			active.ownerControlEpoch = controlEpoch
		}
		s.agentStateMu.Unlock()
		if s.cancelInvalidActivePCMStream(write, "after_start_frame") {
			return nil
		}
		s.agentStateMu.Lock()
		active = s.activePCMStream
		if active == nil || active.cancelling ||
			active.streamID != write.streamID || active.deliveryID != write.tts.GetDeliveryId() {
			s.agentStateMu.Unlock()
			return nil
		}
		pacingCarryAhead := active.pacing.queuedAhead
		s.deliveredTTS[write.tts.GetDeliveryId()] = struct{}{}
		s.agentStateMu.Unlock()
		s.setDeviceEmotionForTTS(write.tts, "pcm_stream_start", false)
		s.sendAgentPlayback(write.tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
		s.server.latency(s.Context, "playback", "tts_pcm_stream_started", s.ID,
			ttsTextLatencyFields(write.tts, map[string]any{
				"encoding":  frame["format"].(map[string]any)["encoding"],
				"stream_id": write.streamID, "sample_rate_hz": write.sampleRate,
				"channel_count":           write.channels,
				"physical_final_sentence": physicalFinalSentence,
				"pcm_frame_ms":            pcmWebSocketFrameDuration.Milliseconds(),
				"pcm_max_ahead_ms":        s.pcmStreamAheadBudget(write).Milliseconds(),
				"pcm_carry_ahead_ms":      durationMS(pacingCarryAhead),
			}))
	}
	if !s.mediaWebSocketRequired() && write.ownerControlEpoch == 0 {
		s.agentStateMu.Lock()
		if active := s.activePCMStream; active != nil && active.streamID == write.streamID &&
			active.deliveryID == write.tts.GetDeliveryId() {
			write.ownerControlEpoch = active.ownerControlEpoch
		}
		s.agentStateMu.Unlock()
	}
	if handled, err := s.deliverOpusStreamWrite(write); handled {
		return err
	}
	blockAlign := int(write.channels) * 2
	frameBytes := pcmStreamFrameBytes(write.sampleRate, write.channels)
	if frameBytes <= 0 || frameBytes%blockAlign != 0 {
		s.failPendingPCMStream(write, "AGENT_TTS_INVALID_PCM", nil)
		return nil
	}
	for offset := 0; offset < len(write.pcm); offset += frameBytes {
		end := offset + frameBytes
		if end > len(write.pcm) {
			end = len(write.pcm)
		}
		framePCM := write.pcm[offset:end]
		frameDuration := pcm16PlaybackDuration(framePCM, write.sampleRate, write.channels)
		if sent, err := s.deliverPCMStreamWireFrame(write, framePCM, len(framePCM), false, frameDuration); !sent || err != nil {
			return err
		}
	}
	if s.cancelInvalidActivePCMStream(write, "before_playback_record") {
		return nil
	}
	duration := pcm16PlaybackDuration(write.pcm, write.sampleRate, write.channels)
	s.recordPCMStreamPlaybackAudio(write, duration)
	return nil
}

func pcmStreamFrameBytes(sampleRate, channels uint32) int {
	if sampleRate == 0 || channels == 0 {
		return 0
	}
	bytesPerSecond := uint64(sampleRate) * uint64(channels) * 2
	return int(bytesPerSecond * uint64(pcmWebSocketFrameDuration/time.Millisecond) / 1000)
}

type pcmStreamPacingLedger struct {
	updatedAt   time.Time
	queuedAhead time.Duration
}

func (s *Session) pcmStreamAheadBudget(write *pendingPCMStreamWrite) time.Duration {
	if s == nil || s.server == nil || write == nil || write.sampleRate != 24000 || write.channels != 1 || !s.param.PCMStreamPlayback {
		return pcmStreamMaxAhead
	}
	for _, id := range s.server.config.PCMStreamPrefetchDeviceIDs {
		if id != "" && id == s.DeviceID {
			return pcmStreamPrefetchMaxAhead
		}
	}
	return pcmStreamMaxAhead
}

// rebased returns the amount of PCM that may still be queued at now. Elapsed
// wall time can consume existing debt, but debt is clamped at zero so a quiet
// gap can never become credit for a later Quick/Main delivery.
func (ledger pcmStreamPacingLedger) rebased(now time.Time) pcmStreamPacingLedger {
	if now.IsZero() {
		return ledger
	}
	if ledger.updatedAt.IsZero() {
		ledger.updatedAt = now
		ledger.queuedAhead = 0
		return ledger
	}
	elapsed := now.Sub(ledger.updatedAt)
	if elapsed > 0 {
		if elapsed >= ledger.queuedAhead {
			ledger.queuedAhead = 0
		} else {
			ledger.queuedAhead -= elapsed
		}
		ledger.updatedAt = now
	}
	return ledger
}

func (ledger pcmStreamPacingLedger) delay(now time.Time, nextFrame, maxAhead time.Duration) time.Duration {
	ledger = ledger.rebased(now)
	delay := ledger.queuedAhead + nextFrame - maxAhead
	if delay < 0 {
		return 0
	}
	return delay
}

func (ledger pcmStreamPacingLedger) recorded(now time.Time, duration time.Duration) pcmStreamPacingLedger {
	ledger = ledger.rebased(now)
	if duration > 0 {
		ledger.queuedAhead += duration
	}
	return ledger
}

// waitForPCMStreamWriteBudget bounds the amount of audio queued ahead of real
// time. The wait is interruptible by the independent near-field cancellation
// path, so pacing cannot delay an urgent stop.
func (s *Session) waitForPCMStreamWriteBudget(write *pendingPCMStreamWrite, nextFrame time.Duration) bool {
	if s == nil || write == nil || write.tts == nil || nextFrame <= 0 {
		return false
	}
	for {
		s.agentStateMu.Lock()
		active := s.activePCMStream
		if active == nil || active.cancelling || s.invalidPCMStreamWriteReasonLocked(write) != "" ||
			active.streamID != write.streamID || active.deliveryID != write.tts.GetDeliveryId() {
			s.agentStateMu.Unlock()
			return false
		}
		pacing := active.pacing
		done := active.done
		cancellationStarted := active.cancellationStarted
		var sessionDone <-chan struct{}
		if s.Context != nil {
			sessionDone = s.Context.Done()
		}
		s.agentStateMu.Unlock()

		if pacing.updatedAt.IsZero() {
			return true
		}
		delay := pacing.delay(time.Now(), nextFrame, s.pcmStreamAheadBudget(write))
		if delay <= 0 {
			return true
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-done:
			timer.Stop()
			return false
		case <-cancellationStarted:
			timer.Stop()
			return false
		case <-sessionDone:
			timer.Stop()
			return false
		}
	}
}

func (s *Session) recordPCMStreamFrameSent(write *pendingPCMStreamWrite, duration time.Duration) {
	if s == nil || write == nil || write.tts == nil || duration <= 0 {
		return
	}
	now := time.Now()
	firstFrame := false
	queuedAhead := time.Duration(0)
	s.agentStateMu.Lock()
	active := s.activePCMStream
	if active != nil && !active.cancelling &&
		active.streamID == write.streamID && active.deliveryID == write.tts.GetDeliveryId() {
		if !active.sentFrame {
			firstFrame = true
		}
		active.pacing = active.pacing.recorded(now, duration)
		if !active.lastFrameSentAt.IsZero() && now.Sub(active.lastFrameSentAt) > active.maxFrameGap {
			active.maxFrameGap = now.Sub(active.lastFrameSentAt)
		}
		active.lastFrameSentAt = now
		active.sentFrame = true
		queuedAhead = active.pacing.queuedAhead
		if generation, audioEpoch := write.tts.GetPlaybackGeneration(), write.tts.GetAudioEpoch(); generation != 0 && s.pcmPacingGeneration == generation &&
			s.pcmPacingAudioEpoch == audioEpoch {
			s.pcmPacingLedger = active.pacing
		}
	}
	s.agentStateMu.Unlock()
	maxAhead := s.pcmStreamAheadBudget(write)
	if queuedAhead > maxAhead && s.server != nil {
		s.server.warn(s.Context, "device_gateway.agent_tts.pcm_pacing_invariant_exceeded", s.ID,
			ttsTextLatencyFields(write.tts, map[string]any{
				"stream_id": write.streamID, "pcm_queued_ahead_ms": durationMS(queuedAhead),
				"pcm_max_ahead_ms": maxAhead.Milliseconds(),
			}))
	}
	// The frame crossed the Media link successfully, so this is real downlink
	// audio activity rather than queued model output.
	s.refreshFollowupWindowForAudio(now, "downlink_tts_pcm")
	if firstFrame && s.server != nil {
		s.server.latency(s.Context, "playback", "tts_pcm_first_frame_sent", s.ID,
			ttsTextLatencyFields(write.tts, map[string]any{
				"stream_id": write.streamID, "pcm_frame_ms": durationMS(duration),
				"pcm_queued_ahead_ms": durationMS(queuedAhead),
			}))
	}
}

// recordPCMStreamPlaybackAudio keeps a cumulative duration for the stream.
// Direct PCM chunks are normally produced much faster than the speaker can
// play them, so treating every chunk as an independent window makes the
// gateway believe playback ended as soon as the final network frame is sent.
func (s *Session) recordPCMStreamPlaybackAudio(write *pendingPCMStreamWrite, duration time.Duration) {
	if s == nil || write == nil || write.tts == nil || duration <= 0 {
		return
	}
	s.agentStateMu.Lock()
	active := s.activePCMStream
	if active == nil || active.cancelling ||
		active.streamID != write.streamID || active.deliveryID != write.tts.GetDeliveryId() {
		s.agentStateMu.Unlock()
		return
	}
	active.playbackDuration += duration
	s.extendStreamingPlaybackWindowLocked(time.Now(), duration, write.tts.GetText())
	s.agentStateMu.Unlock()
}

func (s *Session) failPendingPCMStream(write *pendingPCMStreamWrite, reason string, cause error) {
	if write == nil || write.tts == nil {
		return
	}
	var cancelled []*agentv1.TtsText
	var deferred *agentv1.RunTerminal
	s.agentStateMu.Lock()
	pending := write.pending
	if current := s.pendingTTS[write.tts.GetDeliveryId()]; current != nil &&
		current.pcmStreamID == write.streamID {
		if pending == nil {
			pending = current
		}
		if current.pcmStreamFailure == "" {
			current.pcmStreamFailure = reason
		}
	}
	failureReported := false
	if pending != nil {
		if pending.pcmStreamFailure == "" {
			pending.pcmStreamFailure = reason
		}
		failureReported = pending.pcmFailureReported
		pending.pcmFailureReported = true
	}
	active := s.activePCMStream
	activeMatches := active != nil && active.streamID == write.streamID &&
		active.deliveryID == write.tts.GetDeliveryId()
	if reason == "ROBOT_PCM_STREAM_START_FAILED" || reason == "ROBOT_PCM_STREAM_WRITE_FAILED" {
		cancelled, deferred = s.fencePCMOutputRunLocked(write.tts, pending, reason)
	}
	s.clearActivePCMStreamLocked(write.tts.GetDeliveryId(), write.streamID)
	s.agentStateMu.Unlock()
	s.cancelSentenceRun(write.tts.GetExecution().GetRunId())
	if !failureReported && (pending != nil || activeMatches) {
		s.coordinateOutputTerminal(write.tts, true, reason)
		s.sendAgentPlayback(write.tts, agentv1.PlaybackState_PLAYBACK_FAILED, reason)
	}
	for _, cancelledTTS := range cancelled {
		s.sendAgentPlayback(cancelledTTS, agentv1.PlaybackState_PLAYBACK_CANCELLED, "OUTPUT_FAILED_TO_SEND")
	}
	if deferred != nil {
		s.enqueueAgentDelivery(agentDelivery{terminal: deferred})
	}
	if cause != nil {
		s.server.warn(s.Context, "device_gateway.agent_tts.pcm_stream_write_failed", s.ID, map[string]any{
			"delivery_id": write.tts.GetDeliveryId(), "stream_id": write.streamID,
			"reason_code": reason, "error": cause.Error(),
		})
	}
	// The failed Run is fenced, but Media replacement and player recovery remain
	// transport-local. No Control or Session teardown happens here.
}

func (s *Session) deliverPendingPCMStreamEnd(end *pendingPCMStreamEnd) error {
	if end == nil || end.tts == nil || end.streamID == "" {
		return nil
	}
	// The PCM egress worker may still hold an old terminal job when a barge-in
	// advances playback generation. Never let that late END/CANCEL touch the
	// newly-owned media stream; the interrupt path already sent the one valid
	// cancellation for the old active stream.
	s.agentStateMu.Lock()
	active := s.activePCMStream
	stale := s.stalePlaybackAudioEpochLocked(end.tts.GetExecution().GetRunId(), end.tts.GetAudioEpoch()) ||
		s.isStalePlaybackGenerationLocked(end.tts.GetPlaybackGeneration()) ||
		s.isInterruptedPlaybackRunLocked(end.tts.GetExecution().GetRunId()) ||
		s.isOutputFailedRunLocked(end.tts.GetExecution().GetRunId())
	matchesActive := active != nil && active.streamID == end.streamID &&
		active.deliveryID == end.tts.GetDeliveryId()
	ownerControlEpoch := uint64(0)
	if matchesActive {
		ownerControlEpoch = active.ownerControlEpoch
	}
	if matchesActive && !end.cancel && active.cancelling {
		stale = true
	}
	s.agentStateMu.Unlock()
	if stale || !matchesActive {
		return nil
	}
	if !end.cancel {
		if err := s.flushOpusStream(end); err != nil {
			return err
		}
		// Flushing can wait for the playback budget. A barge-in during that
		// wait must not publish a late END for an already cancelled stream.
		s.agentStateMu.Lock()
		active = s.activePCMStream
		valid := active != nil && !active.cancelling && active.streamID == end.streamID &&
			active.deliveryID == end.tts.GetDeliveryId() &&
			!s.stalePlaybackAudioEpochLocked(end.tts.GetExecution().GetRunId(), end.tts.GetAudioEpoch()) &&
			!s.isStalePlaybackGenerationLocked(end.tts.GetPlaybackGeneration()) &&
			!s.isInterruptedPlaybackRunLocked(end.tts.GetExecution().GetRunId()) &&
			!s.isOutputFailedRunLocked(end.tts.GetExecution().GetRunId())
		s.agentStateMu.Unlock()
		if !valid {
			return nil
		}
	}
	physicalFinalSentence := devicePCMFinalSentence(end.tts)
	frame := robot.PCMStreamEndFrame(end.streamID, end.tts.GetDeliveryId(),
		physicalFinalSentence)
	event := "device_gateway.agent_tts.pcm_stream_ended"
	transport := "media"
	var err error
	if end.cancel {
		event = "device_gateway.agent_tts.pcm_stream_cancelled"
		transport, err = s.writePCMStreamCancel(pendingPCMStreamCancel{
			streamID: end.streamID, deliveryID: end.tts.GetDeliveryId(),
			reasonCode:         end.reasonCode,
			playbackGeneration: end.tts.GetPlaybackGeneration(),
		})
	} else {
		if end.pending != nil && end.pending.sentence != nil {
			var encoded []byte
			encoded, err = json.Marshal(frame)
			if err == nil {
				err = s.writeSentenceMedia(end.pending.sentence, encoded, false)
			}
		} else {
			_, err = s.writePCMStreamJSON(frame, ownerControlEpoch)
		}
	}
	if err != nil {
		if errors.Is(err, ErrMCPStaleConnection) {
			if s.server != nil {
				s.server.log(s.Context, "device_gateway.agent_tts.pcm_stream_terminal_fenced", s.ID, map[string]any{
					"stream_id": end.streamID, "delivery_id": end.tts.GetDeliveryId(),
					"reason": "control_epoch_changed",
				})
			}
			return nil
		}
		failure := "ROBOT_PCM_STREAM_END_FAILED"
		if end.cancel {
			failure = "ROBOT_PCM_STREAM_CANCEL_FAILED"
		}
		s.agentStateMu.Lock()
		failureReported := end.pending != nil && end.pending.pcmFailureReported
		if end.pending != nil {
			if end.pending.pcmStreamFailure == "" {
				end.pending.pcmStreamFailure = failure
			}
			end.pending.pcmFailureReported = true
		}
		s.clearActivePCMStreamLocked(end.tts.GetDeliveryId(), end.streamID)
		s.agentStateMu.Unlock()
		if end.cancel {
			s.server.warn(s.Context, "device_gateway.agent_tts.pcm_stream_cancel_write_failed", s.ID, map[string]any{
				"stream_id": end.streamID, "delivery_id": end.tts.GetDeliveryId(),
				"reason_code": end.reasonCode, "transport": transport, "error": err.Error(),
				"media_preserved": transport != "media", "control_preserved": true,
			})
		}
		if !failureReported {
			s.coordinateOutputTerminal(end.tts, true, failure)
			s.sendAgentPlayback(end.tts, agentv1.PlaybackState_PLAYBACK_FAILED, failure)
		}
		return err
	}
	// EOS/CANCEL written to the transport is the logical Output terminal. Do
	// not retain a remote player lock while waiting for a physical callback.
	s.agentStateMu.Lock()
	playbackDuration := 20 * time.Millisecond
	var maxFrameGap, maxMediaWrite time.Duration
	if active := s.activePCMStream; active != nil && active.streamID == end.streamID &&
		active.deliveryID == end.tts.GetDeliveryId() {
		if active.playbackDuration > playbackDuration {
			playbackDuration = active.playbackDuration
		}
		maxFrameGap, maxMediaWrite = active.maxFrameGap, active.maxMediaWrite
	}
	s.clearActivePCMStreamLocked(end.tts.GetDeliveryId(), end.streamID)
	s.agentStateMu.Unlock()
	if !end.cancel {
		s.coordinateOutputTerminal(end.tts, false, "output_eos_written")
		s.forceEstimatedPlaybackCompletion(end.tts, playbackDuration)
	}
	// Keep per-segment timing visible at the deployed info level only for
	// devices explicitly enrolled in the prefetch experiment.
	logTerminal := s.server.log
	for _, id := range s.server.config.PCMStreamPrefetchDeviceIDs {
		if id != "" && id == s.DeviceID {
			logTerminal = s.server.trace
			break
		}
	}
	logTerminal(s.Context, event, s.ID, map[string]any{
		"stream_id": end.streamID, "delivery_id": end.tts.GetDeliveryId(),
		"reason_code": end.reasonCode, "transport": transport,
		"physical_final_sentence": physicalFinalSentence,
		"pcm_max_frame_gap_ms":    durationMS(maxFrameGap),
		"pcm_max_media_write_ms":  durationMS(maxMediaWrite),
	})
	return nil
}

func (s *Session) pendingPCMStreamCancelsLocked(reasonCode string) []pendingPCMStreamCancel {
	if s.activePCMStream == nil {
		return nil
	}
	cancel := s.activePCMStream.pendingPCMStreamCancel
	cancel.reasonCode = reasonCode
	if s.activePCMStream.tts != nil {
		cancel.playbackGeneration = s.activePCMStream.tts.GetPlaybackGeneration()
	}
	s.markPCMStreamCancellingLocked(s.activePCMStream)
	return []pendingPCMStreamCancel{cancel}
}

func (s *Session) deliverPendingPCMStreamCancels(cancels []pendingPCMStreamCancel) {
	for _, cancel := range cancels {
		transport, err := s.writePCMStreamCancel(cancel)
		s.agentStateMu.Lock()
		active := s.activePCMStream
		var cancelledTTS *agentv1.TtsText
		if active != nil && active.streamID == cancel.streamID && active.deliveryID == cancel.deliveryID {
			cancelledTTS = active.tts
			s.clearActivePCMStreamLocked(cancel.deliveryID, cancel.streamID)
		}
		s.agentStateMu.Unlock()
		if err != nil {
			// A failed Control command is delivery-local. When legacy devices put
			// cancellation on Media, the Media writer itself retires only the exact
			// failed transport because a partial WebSocket frame cannot be reused.
			s.server.warn(s.Context, "device_gateway.agent_tts.pcm_stream_cancel_write_failed", s.ID, map[string]any{
				"stream_id": cancel.streamID, "delivery_id": cancel.deliveryID,
				"reason_code": cancel.reasonCode, "transport": transport,
				"error": err.Error(), "media_preserved": transport != "media", "control_preserved": true,
			})
			if cancelledTTS != nil {
				s.coordinateOutputTerminal(cancelledTTS, true, "cancel_write_failed")
			}
			continue
		}
		s.server.log(s.Context, "device_gateway.agent_tts.pcm_stream_cancel_sent", s.ID, map[string]any{
			"stream_id": cancel.streamID, "delivery_id": cancel.deliveryID,
			"reason_code": cancel.reasonCode, "transport": transport,
		})
		if cancelledTTS != nil {
			// Cancellation is terminal for this local delivery even when the remote
			// PlaybackCancelled telemetry never returns. Explicit interruption has
			// already moved the Coordinator to CANCELLED, in which case this stale
			// failure is safely rejected by the reducer.
			s.coordinateOutputTerminal(cancelledTTS, true, "pcm_stream_cancelled")
		}
	}
}

func (s *Session) writePCMStreamCancel(cancel pendingPCMStreamCancel) (string, error) {
	if s != nil && isExternalSpeechDelivery(cancel.deliveryID) {
		if value, ok := s.externalSpeech.Load(cancel.deliveryID); ok {
			go s.revokeExternalSpeech(value.(*ls26SpeechLease).op.Speech.RunID, "speech_local_cancel_unknown")
		}
		return "external_fenced", nil
	}
	if s != nil && s.param.PCMStreamControl {
		return "control", s.writeJSONWithin(robot.PCMStreamCancelControlFrame(
			cancel.streamID, cancel.deliveryID, cancel.reasonCode,
			cancel.playbackGeneration), pcmStreamControlWriteTimeout)
	}
	return "media", s.writeMediaJSON(robot.PCMStreamCancelFrame(
		cancel.streamID, cancel.deliveryID, cancel.reasonCode))
}

func (s *Session) reserveActivePCMStream(write *pendingPCMStreamWrite) bool {
	if write == nil || write.tts == nil {
		return false
	}
	deliveryID := write.tts.GetDeliveryId()
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.Context != nil && s.Context.Err() != nil || s.invalidPCMStreamWriteReasonLocked(write) != "" {
		return false
	}
	if active := s.activePCMStream; active != nil {
		if active.streamID == write.streamID && active.deliveryID == deliveryID && !active.cancelling {
			return true
		}
		// The egress worker is ordered, so reaching a new START means the former
		// logical Output has already ended or was fenced. Never convert missing
		// physical feedback into a server-side lock.
		if s.server != nil {
			s.server.warn(s.Context, "device_gateway.agent_tts.stale_output_slot_released", s.ID, map[string]any{
				"old_stream_id": active.streamID, "old_delivery_id": active.deliveryID,
				"new_stream_id": write.streamID, "new_delivery_id": deliveryID,
			})
		}
		s.clearActivePCMStreamLocked(active.deliveryID, active.streamID)
	}
	// Preserve bounded queued-ahead debt across Quick/Main deliveries. Rebase it
	// at every handoff: a short continuation keeps its real debt, while a long
	// idle gap drains to zero instead of accumulating wall-clock send credit.
	// Generation changes still reset locally and never wait for device feedback.
	generation := write.tts.GetPlaybackGeneration()
	audioEpoch := write.tts.GetAudioEpoch()
	if generation == 0 || generation != s.pcmPacingGeneration || audioEpoch != s.pcmPacingAudioEpoch {
		s.pcmPacingAudioEpoch = audioEpoch
		s.pcmPacingGeneration = generation
		s.pcmPacingLedger = pcmStreamPacingLedger{}
	} else {
		s.pcmPacingLedger = s.pcmPacingLedger.rebased(time.Now())
	}
	var encoder audio.OpusEncoder
	if s.useOpusDownlink(write.sampleRate, write.channels) {
		var err error
		encoder, err = audio.NewOpusEncoder(int(write.sampleRate), int(write.channels), 20)
		if err != nil {
			s.server.warn(s.Context, "device_gateway.opus.encoder_fallback", s.ID, map[string]any{"error": err.Error()})
		}
	}
	s.activePCMStream = &activePCMStream{
		opusEncoder: encoder, sampleRate: write.sampleRate, channels: write.channels,
		pendingPCMStreamCancel: pendingPCMStreamCancel{
			streamID: write.streamID, deliveryID: deliveryID,
			playbackGeneration: generation,
		},
		done: make(chan struct{}), cancellationStarted: make(chan struct{}),
		inputEnded: make(chan struct{}), tts: write.tts, pending: write.pending,
		pacing: s.pcmPacingLedger,
	}
	return true
}

func (s *Session) clearActivePCMStreamLocked(deliveryID, streamID string) {
	active := s.activePCMStream
	if active == nil ||
		(deliveryID != "" && active.deliveryID != deliveryID) ||
		(streamID != "" && active.streamID != streamID) {
		return
	}
	if active.opusEncoder != nil {
		active.opusEncoder.Close()
	}
	close(active.done)
	s.activePCMStream = nil
}

type pendingTTSStreamStart struct {
	tts    *agentv1.TtsText
	stream *ttsStream
}

func (s *Session) useSingleURLTTSStream() bool {
	// Playback-feedback clients use either direct PCM frames or complete
	// per-delivery URLs. Physical devices without feedback retain the single URL
	// stream, which starts downloading as soon as the first PCM arrives.
	// Xiaozhi has no AIUI URL-result message: it requires TTS state frames plus
	// binary Opus packets, so its PCM must remain buffered for deliverXiaozhiTTS.
	return s.protocol != sessionProtocolXiaozhi &&
		s.devConsoleSessionID == "" &&
		!s.playbackFeedbackEnabled() &&
		s.server.config.TTSDeliveryMode == "single_url_stream"
}

// startPendingTTSStreamLocked appends a delivery's available PCM to the single
// stream for this audio epoch. It returns a WebSocket action only for the
// first delivery, when the robot has not received the URL yet.
func (s *Session) startPendingTTSStreamLocked(pending *pendingTTSAudio) *pendingTTSStreamStart {
	if pending == nil || pending.plan == nil || pending.started == nil || len(pending.pcm) == 0 {
		return nil
	}
	duration := pcm16PlaybackDuration(pending.pcm, pending.started.GetSampleRateHz(), pending.started.GetChannelCount())
	playbackText := ""
	if !pending.playbackTextMarked {
		playbackText = pending.plan.GetText()
		pending.playbackTextMarked = true
	}
	if live := s.liveTTS; live != nil {
		if live.audioEpoch != pending.plan.GetAudioEpoch() || live.runID != pending.plan.GetExecution().GetRunId() {
			return nil
		}
		if live.sampleRate != pending.started.GetSampleRateHz() || live.channels != pending.started.GetChannelCount() {
			live.err = "ROBOT_STREAM_FORMAT_CHANGED"
			return nil
		}
		if !live.stream.Append(pending.pcm) {
			live.err = "AGENT_TTS_STREAM_TOO_LARGE"
			live.stream.Close()
			s.server.ttsStreams.RemoveWhenClosed(live.stream.id)
			return nil
		}
		pending.pcm = nil
		if live.url == "" {
			live.bufferedDuration += duration
			live.bufferedText = appendPlaybackGuardText(live.bufferedText, playbackText)
		} else {
			s.extendStreamingPlaybackWindowLocked(time.Now(), duration, playbackText)
		}
		return nil
	}
	stream, err := s.server.ttsStreams.Create(pending.started.GetSampleRateHz(), pending.started.GetChannelCount())
	if err != nil {
		return nil
	}
	stream.AttachTrace(s.ttsStreamTraceForPlan(pending.plan))
	stream.Append(pending.pcm)
	pending.pcm = nil
	s.liveTTS = &turnTTSStream{
		stream: stream, audioEpoch: pending.plan.GetAudioEpoch(), sampleRate: pending.started.GetSampleRateHz(),
		channels: pending.started.GetChannelCount(), runID: pending.plan.GetExecution().GetRunId(),
		bufferedDuration: duration, bufferedText: playbackText,
	}
	return &pendingTTSStreamStart{tts: pending.plan, stream: stream}
}

func (s *Session) deliverPendingTTSStream(start *pendingTTSStreamStart) {
	if start == nil || start.tts == nil || start.stream == nil {
		return
	}
	s.agentStateMu.Lock()
	allowed := s.commitPhase6RecallOutputLocked(start.tts.GetExecution().GetRunId())
	s.agentStateMu.Unlock()
	if !allowed {
		return
	}
	url, err := s.server.SendTTSStreamResult(s.ID, "", start.stream.id)
	s.agentStateMu.Lock()
	if s.liveTTS == nil || s.liveTTS.stream != start.stream {
		s.agentStateMu.Unlock()
		return
	}
	if err != nil {
		s.liveTTS.err = "ROBOT_DELIVERY_FAILED"
		start.stream.Close()
	} else {
		s.liveTTS.url = url
		s.extendStreamingPlaybackWindowLocked(time.Now(), s.liveTTS.bufferedDuration, s.liveTTS.bufferedText)
		s.liveTTS.bufferedDuration = 0
		s.liveTTS.bufferedText = ""
	}
	s.agentStateMu.Unlock()
	if err != nil {
		s.server.warn(s.Context, "device_gateway.tts.stream_delivery_failed", s.ID, map[string]any{
			"delivery_id": start.tts.GetDeliveryId(), "error": err.Error(),
		})
		return
	}
	s.server.latency(s.Context, "playback", "tts_stream_url_sent", s.ID, ttsTextLatencyFields(start.tts, map[string]any{
		"stream_id": start.stream.id,
	}))
	s.server.log(s.Context, "device_gateway.agent_tts.stream_started", s.ID, map[string]any{
		"run_id": start.tts.GetExecution().GetRunId(), "output_id": start.tts.GetOutputId(),
		"delivery_id": start.tts.GetDeliveryId(), "tts_url": url,
	})
}

func (s *Session) closeLiveTTSStream(runID string) {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	s.closeLiveTTSStreamLocked(runID)
}

func (s *Session) closeLiveTTSStreamLocked(runID string) {
	if s.liveTTS == nil || (runID != "" && s.liveTTS.runID != runID) {
		return
	}
	stream := s.liveTTS.stream
	s.liveTTS = nil
	stream.Close()
	s.server.ttsStreams.RemoveWhenClosed(stream.id)
}

func (s *Session) completedTTSAudioLocked(deliveryID string, pending *pendingTTSAudio) *agentDelivery {
	if pending == nil || pending.plan == nil || pending.terminal == nil {
		return nil
	}
	delete(s.pendingTTS, deliveryID)
	if pending.terminal.GetState() != agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED || pending.terminal.GetTotalChunks() != pending.nextChunk || len(pending.pcm) == 0 || pending.started == nil {
		return &agentDelivery{tts: pending.plan, ttsFailure: "AGENT_TTS_DELIVERY_FAILED"}
	}
	return &agentDelivery{
		tts: pending.plan, pcm: pending.pcm,
		sampleRate: pending.started.GetSampleRateHz(), channels: pending.started.GetChannelCount(),
		playbackDuration: pending.audioDuration,
	}
}

func (s *Session) dropInterruptedRunDelivery(tts *agentv1.TtsText, stage string) bool {
	if tts == nil {
		return false
	}
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	if !s.interruptedPlaybackRun(runID) {
		return false
	}
	deliveryID := strings.TrimSpace(tts.GetDeliveryId())
	s.server.log(s.Context, "device_gateway.agent_tts.interrupted_run_delivery_dropped", s.ID, map[string]any{
		"run_id": runID, "delivery_id": deliveryID, "stage": stage,
		"playback_generation": tts.GetPlaybackGeneration(),
	})
	if deliveryID != "" && !s.hasDeliveredTTS(deliveryID) {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, "INTERRUPTED_PLAYBACK_RUN")
	}
	return true
}

func (s *Session) dropOutputFailedRunDelivery(tts *agentv1.TtsText, stage string) bool {
	if tts == nil || tts.GetExecution() == nil {
		return false
	}
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	deliveryID := strings.TrimSpace(tts.GetDeliveryId())
	s.agentStateMu.Lock()
	reason := s.outputFailureReasonLocked(runID, deliveryID)
	s.agentStateMu.Unlock()
	if reason == "" {
		return false
	}
	s.server.log(s.Context, "device_gateway.agent_tts.output_failed_run_delivery_dropped", s.ID, map[string]any{
		"run_id": runID, "delivery_id": deliveryID, "stage": stage,
		"reason": reason, "playback_generation": tts.GetPlaybackGeneration(),
	})
	return true
}

func (s *Session) dropStalePlaybackDelivery(tts *agentv1.TtsText, stage string) bool {
	if tts == nil || !s.stalePlaybackGeneration(tts.GetPlaybackGeneration()) {
		return false
	}
	s.server.log(s.Context, "device_gateway.agent_tts.stale_delivery_dropped", s.ID, map[string]any{
		"run_id": tts.GetExecution().GetRunId(), "delivery_id": tts.GetDeliveryId(),
		"playback_generation": tts.GetPlaybackGeneration(), "stage": stage,
	})
	if !s.hasDeliveredTTS(tts.GetDeliveryId()) {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, "STALE_PLAYBACK_GENERATION")
	}
	return true
}

func (s *Session) dropStaleAudioEpochDelivery(tts *agentv1.TtsText, stage string) bool {
	if tts == nil {
		return false
	}
	s.agentStateMu.Lock()
	stale := s.stalePlaybackAudioEpochLocked(tts.GetExecution().GetRunId(), tts.GetAudioEpoch())
	s.agentStateMu.Unlock()
	if !stale {
		return false
	}
	s.server.log(s.Context, "device_gateway.agent_tts.stale_audio_epoch_delivery_dropped", s.ID, map[string]any{
		"run_id": tts.GetExecution().GetRunId(), "delivery_id": tts.GetDeliveryId(),
		"tts_audio_epoch": tts.GetAudioEpoch(), "current_audio_epoch": s.currentAudioEpoch(), "stage": stage,
	})
	if !s.hasDeliveredTTS(tts.GetDeliveryId()) {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, "STALE_AUDIO_EPOCH")
	}
	return true
}

func (s *Session) deliverAgentEvents() {
	var playbackReadyAt time.Time
	var playbackAudioEpoch int64
	for {
		select {
		case <-s.Context.Done():
			return
		case delivery := <-s.agentQueue:
			if delivery.tts != nil {
				if s.dropOutputFailedRunDelivery(delivery.tts, "before_delivery") ||
					s.dropInterruptedRunDelivery(delivery.tts, "before_delivery") ||
					s.dropStalePlaybackDelivery(delivery.tts, "before_delivery") ||
					s.dropStaleAudioEpochDelivery(delivery.tts, "before_delivery") {
					// The interrupted sentence no longer owns the speaker. Do not
					// make the superseding Quick reply wait for its old estimate.
					playbackReadyAt = time.Time{}
					if delivery.terminal != nil {
						s.deliverAgentTerminal(delivery.terminal)
					}
					continue
				}
				if delivery.finalMarker {
					// A final marker can race behind the sentence's audio terminal on
					// the independent Runtime and TTS streams. It carries no audio, but
					// it is still authoritative for closing the logical Output after the
					// already-written non-final Segment.
					s.coordinateOutputTerminal(delivery.tts, false, "output_final_marker")
					if s.protocol == sessionProtocolXiaozhi {
						s.deliverXiaozhiTTSFinalMarker(delivery.tts)
					}
					continue
				}
				if delivery.streamed {
					s.deliverAgentTTSStreamResult(delivery.tts, delivery.ttsFailure)
					if delivery.terminal != nil {
						s.deliverAgentTerminal(delivery.terminal)
					}
					continue
				}
				audioEpoch := delivery.tts.GetAudioEpoch()
				if audioEpoch != playbackAudioEpoch {
					playbackAudioEpoch = audioEpoch
					playbackReadyAt = time.Time{}
				}
				generationChanged := s.playbackGenerationChangeSignal()
				if delivery.ttsFailure == "" && len(delivery.pcm) > 0 && !s.waitForEstimatedSpeakerDrain(playbackReadyAt, generationChanged) {
					return
				}
				if s.dropOutputFailedRunDelivery(delivery.tts, "after_pacing_wait") ||
					s.dropInterruptedRunDelivery(delivery.tts, "after_pacing_wait") ||
					s.dropStalePlaybackDelivery(delivery.tts, "after_pacing_wait") ||
					s.dropStaleAudioEpochDelivery(delivery.tts, "after_pacing_wait") {
					// A barge-in may occur while this sentence is pacing. Clearing
					// the deadline lets the next-generation reply dispatch now.
					playbackReadyAt = time.Time{}
					if delivery.terminal != nil {
						s.deliverAgentTerminal(delivery.terminal)
					}
					continue
				}
				if duration := s.deliverAgentTTS(delivery.tts, delivery.pcm, delivery.sampleRate, delivery.channels, delivery.ttsFailure); duration > 0 {
					if s.protocol == sessionProtocolXiaozhi {
						// Xiaozhi packet pacing is continuous across sentence
						// deliveries. A second generic duration wait would drain
						// the device buffer and create an audible sentence gap.
						playbackReadyAt = time.Time{}
					} else {
						playbackReadyAt = time.Now().Add(duration + ttsPlaybackDispatchGuard)
					}
				}
			}
			if delivery.terminal != nil {
				s.deliverAgentTerminal(delivery.terminal)
			}
		}
	}
}

func (s *Session) deliverAgentTTSStreamResult(tts *agentv1.TtsText, failure string) {
	if tts == nil {
		return
	}
	if s.dropOutputFailedRunDelivery(tts, "stream_terminal") ||
		s.dropInterruptedRunDelivery(tts, "stream_terminal") ||
		s.dropStalePlaybackDelivery(tts, "stream_terminal") ||
		s.dropStaleAudioEpochDelivery(tts, "stream_terminal") {
		return
	}
	if failure != "" {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_FAILED, failure)
		return
	}
	s.setDeviceEmotionForTTS(tts, "tts_stream_delivered", true)
	s.server.log(s.Context, "device_gateway.agent_tts.stream_delivered", s.ID, map[string]any{
		"run_id": tts.GetExecution().GetRunId(), "output_id": tts.GetOutputId(), "delivery_id": tts.GetDeliveryId(),
	})
	s.server.latency(s.Context, "playback", "tts_stream_terminal_delivered", s.ID, ttsTextLatencyFields(tts, map[string]any{
		"terminal_state": "accepted",
	}))
	s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
}

// waitForEstimatedSpeakerDrain is local pacing for legacy URL deliveries. It
// is based only on the previously dispatched PCM duration and never waits for
// PlaybackStarted/Completed or any other remote acknowledgement. Direct PCM
// streaming uses the Media receive window instead.
func (s *Session) waitForEstimatedSpeakerDrain(readyAt time.Time, generationChanged <-chan struct{}) bool {
	delay := time.Until(readyAt)
	if readyAt.IsZero() || delay <= 0 {
		return true
	}
	s.server.log(s.Context, "device_gateway.agent_tts.pacing_wait", s.ID, map[string]any{"delay_ms": delay.Milliseconds()})
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-generationChanged:
		s.server.log(s.Context, "device_gateway.agent_tts.pacing_interrupted", s.ID, nil)
		return true
	case <-s.Context.Done():
		return false
	}
}

func (s *Session) hasDeliveredTTS(deliveryID string) bool {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	_, ok := s.deliveredTTS[strings.TrimSpace(deliveryID)]
	return ok
}

func (s *Session) deliverAgentTTS(tts *agentv1.TtsText, pcm []byte, sampleRate, channels uint32, failure string) time.Duration {
	if tts == nil || strings.TrimSpace(tts.GetText()) == "" {
		return 0
	}
	deliveryID := strings.TrimSpace(tts.GetDeliveryId())
	if deliveryID == "" {
		s.server.warn(s.Context, "device_gateway.agent_runtime.tts_invalid", s.ID, map[string]any{"reason": "missing_delivery_id"})
		return 0
	}
	s.agentStateMu.Lock()
	if _, duplicate := s.deliveredTTS[deliveryID]; duplicate {
		s.agentStateMu.Unlock()
		return 0
	}
	outputFailedRun := s.isOutputFailedRunLocked(tts.GetExecution().GetRunId())
	interruptedRun := s.isInterruptedPlaybackRunLocked(tts.GetExecution().GetRunId())
	staleGeneration := s.isStalePlaybackGenerationLocked(tts.GetPlaybackGeneration())
	staleAudioEpoch := s.stalePlaybackAudioEpochLocked(tts.GetExecution().GetRunId(), tts.GetAudioEpoch())
	if outputFailedRun || interruptedRun || staleGeneration || staleAudioEpoch {
		s.agentStateMu.Unlock()
		reason := "OUTPUT_FAILED_TO_SEND"
		event := "device_gateway.agent_tts.output_failed_run_delivery_dropped"
		if interruptedRun {
			reason = "INTERRUPTED_PLAYBACK_RUN"
			event = "device_gateway.agent_tts.interrupted_run_delivery_dropped"
		} else if staleGeneration {
			reason = "STALE_PLAYBACK_GENERATION"
			event = "device_gateway.agent_tts.stale_delivery_dropped"
		} else if staleAudioEpoch {
			reason = "STALE_AUDIO_EPOCH"
			event = "device_gateway.agent_tts.stale_audio_epoch_delivery_dropped"
		}
		s.server.log(s.Context, event, s.ID, map[string]any{
			"run_id": tts.GetExecution().GetRunId(), "delivery_id": deliveryID,
			"playback_generation": tts.GetPlaybackGeneration(), "tts_audio_epoch": tts.GetAudioEpoch(),
			"current_audio_epoch": s.currentAudioEpoch(), "stage": "at_delivery",
		})
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, reason)
		return 0
	}
	if failure == "" && len(pcm) > 0 && !s.commitPhase6RecallOutputLocked(tts.GetExecution().GetRunId()) {
		s.agentStateMu.Unlock()
		return 0
	}
	s.deliveredTTS[deliveryID] = struct{}{}
	s.agentStateMu.Unlock()

	if failure != "" {
		if s.protocol == sessionProtocolXiaozhi {
			s.closeXiaozhiTTSAfterTerminalFailure(tts, failure)
		}
		s.server.warn(s.Context, "device_gateway.agent_tts.delivery_failed", s.ID, map[string]any{
			"run_id": tts.GetExecution().GetRunId(), "output_id": tts.GetOutputId(),
			"delivery_id": deliveryID, "reason_code": failure,
		})
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_FAILED, failure)
		return 0
	}
	if s.protocol == sessionProtocolXiaozhi {
		return s.deliverXiaozhiTTS(tts, pcm, sampleRate, channels)
	}
	wrapped, err := audio.PCM16WAV(pcm, int(sampleRate), int(channels))
	if err != nil {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_FAILED, "AGENT_TTS_INVALID_PCM")
		return 0
	}
	s.setDeviceEmotionForTTS(tts, "tts_deliver", true)
	if s.playbackFeedbackEnabled() {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	}
	ttsURL, err := s.server.SendTTSResultForDelivery(s.ID, "", deliveryID, wrapped, "audio/wav")
	if err != nil {
		s.server.warn(s.Context, "device_gateway.tts.delivery_failed", s.ID, map[string]any{
			"run_id": tts.GetExecution().GetRunId(), "output_id": tts.GetOutputId(), "error": err.Error(),
		})
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_FAILED, "ROBOT_DELIVERY_FAILED")
		return 0
	}
	s.server.log(s.Context, "device_gateway.agent_tts.delivered", s.ID, map[string]any{
		"run_id": tts.GetExecution().GetRunId(), "output_id": tts.GetOutputId(),
		"delivery_id": deliveryID, "pcm_bytes": len(pcm), "tts_url": ttsURL,
	})
	duration := pcm16PlaybackDuration(pcm, sampleRate, channels)
	s.server.latency(s.Context, "playback", "tts_url_sent", s.ID, ttsTextLatencyFields(tts, map[string]any{
		"pcm_bytes":         len(pcm),
		"audio_duration_ms": durationMS(duration),
	}))
	if !s.playbackFeedbackEnabled() {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	}
	// Playback callbacks may refine observability, but the logical delivery
	// must converge even when every callback is lost.
	s.forceEstimatedPlaybackCompletion(tts, duration+ttsPlaybackDispatchGuard)
	s.markPlaybackAudioWindow(duration, tts.GetText())
	return duration
}

func pcm16PlaybackDuration(pcm []byte, sampleRate, channels uint32) time.Duration {
	bytesPerSecond := uint64(sampleRate) * uint64(channels) * 2
	if len(pcm) == 0 || bytesPerSecond == 0 {
		return 0
	}
	nanoseconds := (uint64(len(pcm))*uint64(time.Second) + bytesPerSecond - 1) / bytesPerSecond
	return time.Duration(nanoseconds)
}

func (s *Session) deliverAgentTerminal(terminal *agentv1.RunTerminal) {
	if terminal == nil {
		return
	}
	terminalRunID := strings.TrimSpace(terminal.GetRunId())
	currentRunID := s.currentAgentRunID()
	if terminalRunID == "" || terminalRunID != currentRunID {
		s.server.log(s.Context, "device_gateway.agent_runtime.stale_terminal_ignored", s.ID, map[string]any{
			"terminal_run_id": terminalRunID,
			"current_run_id":  currentRunID,
			"turn_id":         terminal.GetTurnId(),
			"status":          terminal.GetStatus().String(),
		})
		return
	}
	s.server.log(s.Context, "device_gateway.agent_runtime.terminal", s.ID, map[string]any{
		"run_id": terminalRunID, "turn_id": terminal.GetTurnId(), "status": terminal.GetStatus().String(),
	})
	// Turn was closed when RunTerminal entered from Agent Runtime. The ordered
	// delivery path closes only the Response plan after its accepted TTS work has
	// reached a local terminal.
	s.coordinateResponseTerminal(terminalRunID, terminal.GetStatus().String())
	if terminal.GetStatus() != agentv1.RunStatus_RUN_COMPLETED {
		// In continuous mode a failed or cancelled turn is not a failed audio
		// session. Only an actual failure on a non-continuous interaction keeps
		// the established top-level error frame.
		if terminal.GetStatus() == agentv1.RunStatus_RUN_FAILED && !s.currentInteractionContinuous() {
			_ = s.writeJSON(robot.ErrorFrame("502", "agent run failed"))
		}
		// Listening is a device base interaction state derived from its player
		// and capture lifecycle. Do not send it through the temporary MCP emotion
		// lease: it can be suppressed by an old expression and cannot prove that
		// the physical PCM player has stopped.
		terminalReason := "agent_terminal_cancelled"
		if terminal.GetStatus() == agentv1.RunStatus_RUN_FAILED {
			terminalReason = "agent_terminal_failed"
		}
		s.settleFollowupRunWithoutPlayback(terminalRunID, terminalReason)
		s.finishOrRearmAgentAudio(terminalReason)
		s.writeDevConsoleRuntimeEvent("turn_settled", map[string]any{
			"run_id": terminalRunID, "turn_id": terminal.GetTurnId(), "status": terminal.GetStatus().String(),
		})
		return
	}
	// See the failure branch above: Agent terminal is not physical playback
	// evidence, so it must not compete with a device expression lease for the
	// listening UI state.
	s.markFollowupRunCompleted(terminalRunID, time.Now())
	if !s.followupRunAwaitingLocalDrain(terminalRunID) && !s.startFollowupWindowAfterRun(terminalRunID) {
		s.settleFollowupRunWithoutPlayback(terminalRunID, "no_completed_playback")
	}
	s.finishOrRearmAgentAudio("agent_terminal")
	// Delivery reaches this point after every accepted direct-PCM segment has a
	// local Gateway terminal (EOS/cancel/send failure). It does not wait for a
	// physical playback callback.
	s.writeDevConsoleRuntimeEvent("turn_settled", map[string]any{
		"run_id": terminalRunID, "turn_id": terminal.GetTurnId(), "status": terminal.GetStatus().String(),
	})
}

func (s *Session) deliverPCMStreamWireFrame(write *pendingPCMStreamWrite, framePCM []byte, decodedPCMBytes int, compressed bool, frameDuration time.Duration) (bool, error) {
	if !s.waitForPCMStreamWriteBudget(write, frameDuration) {
		s.cancelInvalidActivePCMStream(write, "pacing_wait")
		return false, nil
	}
	if s.cancelInvalidActivePCMStream(write, "before_pcm_frame") {
		return false, nil
	}
	s.agentStateMu.Lock()
	active := s.activePCMStream
	if active == nil || active.cancelling ||
		active.streamID != write.streamID || active.deliveryID != write.tts.GetDeliveryId() {
		s.agentStateMu.Unlock()
		return false, nil
	}
	if s.invalidPCMStreamWriteReasonLocked(write) != "" || !s.commitPhase6RecallOutputLocked(write.ownerRunID) {
		s.agentStateMu.Unlock()
		return false, nil
	}
	active.nextChunkSeq++
	chunkSeq := active.nextChunkSeq
	var sentence *sentencePlaybackDeclaration
	if write.pending != nil {
		sentence = write.pending.sentence
	}
	s.agentStateMu.Unlock()
	writeStarted := time.Now()
	err := s.writeMediaAudioFrame(framePCM, decodedPCMBytes, compressed, write.tts.GetPlaybackGeneration(), chunkSeq,
		write.ownerControlEpoch, sentence)
	writeDuration := time.Since(writeStarted)
	if err != nil {
		if errors.Is(err, ErrMCPStaleConnection) {
			s.logInvalidPCMStreamWrite(write, "control_epoch_replaced", "control_epoch_changed")
			return false, nil
		}
		s.failPendingPCMStream(write, "ROBOT_PCM_STREAM_WRITE_FAILED", err)
		return false, err
	}
	// Device receive-window reports are telemetry, never a dialogue or
	// delivery gate. Local pacing above and the bounded WebSocket write below
	// are the only PCM backpressure authorities.
	s.recordMediaWindowWrite(decodedPCMBytes)
	s.coordinateOutputChunk(write.tts, chunkSeq)
	if s.cancelInvalidActivePCMStream(write, "after_pcm_frame") {
		return false, nil
	}
	s.agentStateMu.Lock()
	active = s.activePCMStream
	if active != nil && active.streamID == write.streamID && active.deliveryID == write.tts.GetDeliveryId() && writeDuration > active.maxMediaWrite {
		active.maxMediaWrite = writeDuration
	}
	valid := active != nil && !active.cancelling &&
		active.streamID == write.streamID && active.deliveryID == write.tts.GetDeliveryId()
	s.agentStateMu.Unlock()
	if !valid {
		return false, nil
	}
	s.recordPCMStreamFrameSent(write, frameDuration)
	return true, nil
}
