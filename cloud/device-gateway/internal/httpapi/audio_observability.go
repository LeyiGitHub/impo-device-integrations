package httpapi

import (
	"encoding/binary"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
)

const (
	audioAcceptedLogInterval         = time.Second
	asrExpectedMaxSentenceSilence    = 350 * time.Millisecond
	asrEndpointSlowThreshold         = 500 * time.Millisecond
	playbackDistanceAnalysisWindow   = 100 * time.Millisecond
	playbackDistanceMinAudioDuration = 100 * time.Millisecond
	playbackDistanceMaxFrameAge      = 200 * time.Millisecond
	pcm16AnalysisFrameBytes          = 640 // 20 ms at 16 kHz, mono, signed PCM16.
	pcm16FullScale                   = 32768.0
	pcm16SilenceDBFS                 = -96.0
	pcm16ClipThreshold               = 32760
	playbackNearFieldMinActiveRatio  = 0.35
	playbackNearFieldMinSpeechDBFS   = -44.0
	playbackNearFieldMinPeakDBFS     = -31.0
	// The physical LS26 classifies normal speech at roughly one arm's length
	// as mid even when the 100 ms window is continuous and has a strong peak.
	// Keep rejecting ordinary mid-field conversation, but allow this stricter
	// sustained-mid shape to reach the independent VAD + ASR gates.
	playbackMidFieldMinActiveRatio = 0.80
	playbackMidFieldMinSpeechDBFS  = -30.0
	playbackMidFieldMinPeakDBFS    = -18.0
	playbackNearFieldPolicyVersion = "processed_pcm_rolling_100ms.v6"
	asrEndpointPolicyVersion       = "processed_pcm_last_active_20ms.v1"
)

type pcmLevelAccumulator struct {
	sampleCount  int64
	sumSquares   float64
	peakAbsolute int32
	clipped      int64
	zeroSamples  int64
	frameRMSDBFS []float64
}

type pcmLevelSummary struct {
	sampleCount             int64
	durationMS              int64
	rmsDBFS                 float64
	peakDBFS                float64
	estimatedNoiseFloorDBFS float64
	estimatedSpeechDBFS     float64
	estimatedSNRDB          float64
	clippingRatio           float64
	zeroSampleRatio         float64
	activeFrameRatio        float64
	relativeLoudness        string
	relativeDistanceHint    string
	audioQuality            string
}

type acceptedAudioLogWindow struct {
	startedAt           time.Time
	lastAt              time.Time
	inputCodec          string
	frameCount          int64
	inputBytes          int64
	pcm16Bytes          int64
	playbackGuardFrames int64
	levels              pcmLevelAccumulator
}

type acceptedAudioLogSnapshot struct {
	inputCodec          string
	frameCount          int64
	inputBytes          int64
	pcm16Bytes          int64
	playbackGuardFrames int64
	window              time.Duration
	reason              string
	levels              pcmLevelSummary
}

type asrEndpointTrace struct {
	audioEpoch               int64
	lastAudioAt              time.Time
	lastEffectiveSpeechEndAt time.Time
	lastEffectiveSpeech      pcmLevelSummary
}

type asrEndpointSnapshot struct {
	audioEpoch                      int64
	lastAudioAt                     time.Time
	lastEffectiveSpeechEndAt        time.Time
	lastEffectiveSpeech             pcmLevelSummary
	lastAudioToFinal                time.Duration
	lastEffectiveSpeechToFinal      time.Duration
	hasLastAudio                    bool
	hasLastEffectiveSpeech          bool
	exceededExpectedSentenceSilence bool
	exceededSlowEndpointThreshold   bool
}

const semanticEOUVADSilenceMSEvidenceKey = "semantic_eou_vad_silence_ms"

type playbackDistanceFrame struct {
	observedAt time.Time
	levels     pcmLevelAccumulator
}

type playbackDistanceWindow struct {
	frames []playbackDistanceFrame
}

func (w *acceptedAudioLogWindow) add(
	now time.Time,
	inputCodec string,
	inputBytes int,
	pcm []byte,
	playbackGuard bool,
) (acceptedAudioLogSnapshot, bool) {
	if w.startedAt.IsZero() {
		w.startedAt = now
		w.inputCodec = inputCodec
	} else if w.inputCodec != inputCodec {
		w.inputCodec = "mixed"
	}
	w.lastAt = now
	w.frameCount++
	w.inputBytes += int64(inputBytes)
	w.pcm16Bytes += int64(len(pcm))
	w.levels.addPCM(pcm)
	if playbackGuard {
		w.playbackGuardFrames++
	}
	if now.Sub(w.startedAt) < audioAcceptedLogInterval {
		return acceptedAudioLogSnapshot{}, false
	}
	return w.take("interval")
}

func (w *acceptedAudioLogWindow) take(reason string) (acceptedAudioLogSnapshot, bool) {
	if w.frameCount == 0 {
		return acceptedAudioLogSnapshot{}, false
	}
	snapshot := acceptedAudioLogSnapshot{
		inputCodec:          w.inputCodec,
		frameCount:          w.frameCount,
		inputBytes:          w.inputBytes,
		pcm16Bytes:          w.pcm16Bytes,
		playbackGuardFrames: w.playbackGuardFrames,
		window:              w.lastAt.Sub(w.startedAt),
		reason:              reason,
		levels:              w.levels.summary(),
	}
	*w = acceptedAudioLogWindow{}
	return snapshot, true
}

func (s *Session) recordAcceptedAudio(inputCodec string, inputBytes int, pcm []byte, playbackGuard bool) {
	if s == nil {
		return
	}
	now := time.Now()
	audioEpoch := s.currentAudioEpoch()
	s.audioLogMu.Lock()
	snapshot, ready := s.audioLogWindow.add(now, inputCodec, inputBytes, pcm, playbackGuard)
	lastEffectiveSpeechAt := s.asrEndpointTrace.observe(now, audioEpoch, pcm)
	s.audioLogMu.Unlock()
	semanticEOUVoiceActivity := s.semanticEOUVoiceActivityEvidence(now, audioEpoch, pcm, playbackGuard)
	// Keep distance estimation as playback observability only. Stable VAD owns
	// interruption at every distance, so this metric must not gate or trigger
	// playback control.
	s.playbackDistanceMu.Lock()
	s.playbackDistanceWindow.add(now, pcm, playbackGuard)
	s.playbackDistanceMu.Unlock()
	// A semantic HOLD may only be refreshed by locally credible user speech.
	// A single frame above the raw ASR activity floor is deliberately not
	// sufficient: low-level far-field noise otherwise postpones the bounded
	// fallback forever while ASR has no new text.
	if !playbackGuard && !lastEffectiveSpeechAt.IsZero() && semanticEOUVoiceActivity {
		s.refreshPhase6SemanticEOUVoiceActivity(lastEffectiveSpeechAt, audioEpoch)
		s.refreshPendingSemanticEOUVoiceActivity(lastEffectiveSpeechAt, audioEpoch)
	}
	if ready {
		s.emitAcceptedAudioLog(snapshot)
	}
}

// semanticEOUVoiceActivityEvidence only debounces inbound acoustic activity.
// It deliberately does not classify distance: refreshPendingSemanticEOUVoiceActivity
// performs the authoritative stable-Silero check for this exact audio epoch.
func (s *Session) semanticEOUVoiceActivityEvidence(
	now time.Time,
	audioEpoch int64,
	pcm []byte,
	playbackGuard bool,
) bool {
	if s == nil || audioEpoch <= 0 {
		return false
	}
	s.semanticEOUActivityMu.Lock()
	defer s.semanticEOUActivityMu.Unlock()

	if s.semanticEOUActivityAudioEpoch != audioEpoch {
		s.semanticEOUActivityAudioEpoch = audioEpoch
		s.semanticEOUActivityWindow.reset()
	}
	if playbackGuard {
		s.semanticEOUActivityWindow.reset()
		return false
	}
	s.semanticEOUActivityWindow.observe(now, pcm)
	_, _, ready := s.semanticEOUActivityWindow.summary(now)
	return ready
}

func (trace *asrEndpointTrace) observe(now time.Time, audioEpoch int64, pcm []byte) time.Time {
	if trace.audioEpoch != audioEpoch {
		*trace = asrEndpointTrace{audioEpoch: audioEpoch}
	}
	trace.lastAudioAt = now
	trailingSilence, levels, active := lastEffectiveSpeechFrame(pcm)
	if !active {
		return time.Time{}
	}
	trace.lastEffectiveSpeechEndAt = now.Add(-trailingSilence)
	trace.lastEffectiveSpeech = levels
	return trace.lastEffectiveSpeechEndAt
}

func (trace asrEndpointTrace) snapshot(now time.Time, audioEpoch int64) asrEndpointSnapshot {
	snapshot := asrEndpointSnapshot{audioEpoch: audioEpoch}
	if trace.audioEpoch != audioEpoch {
		return snapshot
	}
	snapshot.lastAudioAt = trace.lastAudioAt
	snapshot.lastEffectiveSpeechEndAt = trace.lastEffectiveSpeechEndAt
	snapshot.lastEffectiveSpeech = trace.lastEffectiveSpeech
	if !trace.lastAudioAt.IsZero() {
		snapshot.hasLastAudio = true
		snapshot.lastAudioToFinal = nonNegativeDuration(now.Sub(trace.lastAudioAt))
	}
	if !trace.lastEffectiveSpeechEndAt.IsZero() {
		snapshot.hasLastEffectiveSpeech = true
		snapshot.lastEffectiveSpeechToFinal = nonNegativeDuration(now.Sub(trace.lastEffectiveSpeechEndAt))
		snapshot.exceededExpectedSentenceSilence = snapshot.lastEffectiveSpeechToFinal > asrExpectedMaxSentenceSilence
		snapshot.exceededSlowEndpointThreshold = snapshot.lastEffectiveSpeechToFinal > asrEndpointSlowThreshold
	}
	return snapshot
}

func lastEffectiveSpeechFrame(pcm []byte) (time.Duration, pcmLevelSummary, bool) {
	usable := len(pcm) - len(pcm)%2
	totalSamples := usable / 2
	lastActiveEndSample := 0
	var lastActive pcmLevelSummary
	for start := 0; start < usable; start += pcm16AnalysisFrameBytes {
		end := minInt(start+pcm16AnalysisFrameBytes, usable)
		var levels pcmLevelAccumulator
		levels.addPCMFrame(pcm[start:end])
		summary := levels.summary()
		if summary.rmsDBFS < -45 {
			continue
		}
		lastActiveEndSample = end / 2
		lastActive = summary
	}
	if lastActiveEndSample == 0 {
		return 0, pcmLevelSummary{}, false
	}
	trailingSamples := totalSamples - lastActiveEndSample
	return time.Duration(trailingSamples) * time.Second / chatAudioSampleRateHz, lastActive, true
}

func nonNegativeDuration(value time.Duration) time.Duration {
	if value < 0 {
		return 0
	}
	return value
}

func (s *Session) emitASREndpointFinal(result *agentv1.ASRResult) {
	if s == nil || s.server == nil || result == nil {
		return
	}
	now := time.Now()
	audioEpoch := s.currentAudioEpoch()
	s.audioLogMu.Lock()
	snapshot := s.asrEndpointTrace.snapshot(now, audioEpoch)
	s.audioLogMu.Unlock()
	fields := map[string]any{
		"tenant_id":                        s.TenantID,
		"product_id":                       s.ProductID,
		"device_id":                        s.DeviceID,
		"robot_device_id":                  s.RobotDeviceID,
		"audio_epoch":                      audioEpoch,
		"revision":                         result.GetRevision(),
		"provider":                         result.GetProvider(),
		"text_bytes":                       len(strings.TrimSpace(result.GetText())),
		"expected_max_sentence_silence_ms": asrExpectedMaxSentenceSilence.Milliseconds(),
		"slow_threshold_ms":                asrEndpointSlowThreshold.Milliseconds(),
		"policy_version":                   asrEndpointPolicyVersion,
		"has_last_audio":                   snapshot.hasLastAudio,
		"has_last_effective_speech":        snapshot.hasLastEffectiveSpeech,
	}
	if snapshot.hasLastAudio {
		fields["last_audio_to_asr_final_ms"] = snapshot.lastAudioToFinal.Milliseconds()
		fields["last_audio_observed_unix_ms"] = snapshot.lastAudioAt.UnixMilli()
	}
	if snapshot.hasLastEffectiveSpeech {
		fields["last_effective_speech_to_asr_final_ms"] = snapshot.lastEffectiveSpeechToFinal.Milliseconds()
		fields["last_effective_speech_observed_unix_ms"] = snapshot.lastEffectiveSpeechEndAt.UnixMilli()
		fields["exceeded_expected_sentence_silence"] = snapshot.exceededExpectedSentenceSilence
		addPCMLevelLogFields(fields, snapshot.lastEffectiveSpeech)
	}
	if snapshot.exceededSlowEndpointThreshold {
		s.server.warn(s.Context, "device_gateway.agent_audio.endpoint_slow", s.ID, fields)
		return
	}
	s.server.log(s.Context, "device_gateway.agent_audio.endpoint_final", s.ID, fields)
}

// annotateSemanticEOUVADSilence carries the measured trailing-silence duration
// with the transcript revision. Agent must give Turn Detector the observation
// for this exact endpoint instead of substituting the configured maximum
// sentence silence, which can turn a partial finalized during active speech
// into a false semantic COMPLETE.
func (s *Session) annotateSemanticEOUVADSilence(evidence *agentv1.TranscriptEvidence) {
	s.annotateSemanticEOUVADSilenceAt(evidence, time.Now())
}

func (s *Session) annotateSemanticEOUVADSilenceAt(evidence *agentv1.TranscriptEvidence, now time.Time) {
	if s == nil || evidence == nil {
		return
	}
	value, ok := s.phase6SemanticEOUVADSilenceMS(s.currentAudioEpoch(), now)
	if !ok {
		return
	}
	if evidence.Attributes == nil {
		evidence.Attributes = make(map[string]string)
	}
	evidence.Attributes[semanticEOUVADSilenceMSEvidenceKey] = strconv.Itoa(value)
}

func (s *Session) flushAcceptedAudioLog(reason string) {
	if s == nil {
		return
	}
	s.audioLogMu.Lock()
	snapshot, ready := s.audioLogWindow.take(reason)
	s.audioLogMu.Unlock()
	if ready {
		s.emitAcceptedAudioLog(snapshot)
	}
}

func (s *Session) emitAcceptedAudioLog(snapshot acceptedAudioLogSnapshot) {
	if s == nil || s.server == nil {
		return
	}
	fields := map[string]any{
		"tenant_id":             s.TenantID,
		"product_id":            s.ProductID,
		"device_id":             s.DeviceID,
		"robot_device_id":       s.RobotDeviceID,
		"audio_epoch":           s.currentAudioEpoch(),
		"audio_input_codec":     snapshot.inputCodec,
		"audio_codec":           "pcm16",
		"frame_count":           snapshot.frameCount,
		"audio_bytes":           snapshot.inputBytes,
		"pcm16_bytes":           snapshot.pcm16Bytes,
		"playback_guard_frames": snapshot.playbackGuardFrames,
		"window_ms":             snapshot.window.Milliseconds(),
		"flush_reason":          snapshot.reason,
	}
	addPCMLevelLogFields(fields, snapshot.levels)
	s.server.log(s.Context, "device_gateway.audio.accepted_summary", s.ID, fields)
}

func (a *pcmLevelAccumulator) addPCM(pcm []byte) {
	usable := len(pcm) - len(pcm)%2
	for start := 0; start < usable; start += pcm16AnalysisFrameBytes {
		end := minInt(start+pcm16AnalysisFrameBytes, usable)
		a.addPCMFrame(pcm[start:end])
	}
}

func (a *pcmLevelAccumulator) addPCMFrame(pcm []byte) {
	samples := len(pcm) / 2
	if samples == 0 {
		return
	}
	var frameSumSquares float64
	for offset := 0; offset+1 < len(pcm); offset += 2 {
		sample := int32(int16(binary.LittleEndian.Uint16(pcm[offset : offset+2])))
		absolute := sample
		if absolute < 0 {
			absolute = -absolute
		}
		square := float64(sample) * float64(sample)
		frameSumSquares += square
		a.sumSquares += square
		a.sampleCount++
		if absolute > a.peakAbsolute {
			a.peakAbsolute = absolute
		}
		if absolute >= pcm16ClipThreshold {
			a.clipped++
		}
		if sample == 0 {
			a.zeroSamples++
		}
	}
	frameRMS := math.Sqrt(frameSumSquares / float64(samples))
	a.frameRMSDBFS = append(a.frameRMSDBFS, amplitudeDBFS(frameRMS))
}

func (a *pcmLevelAccumulator) merge(other pcmLevelAccumulator) {
	a.sampleCount += other.sampleCount
	a.sumSquares += other.sumSquares
	if other.peakAbsolute > a.peakAbsolute {
		a.peakAbsolute = other.peakAbsolute
	}
	a.clipped += other.clipped
	a.zeroSamples += other.zeroSamples
	a.frameRMSDBFS = append(a.frameRMSDBFS, other.frameRMSDBFS...)
}

func (a pcmLevelAccumulator) summary() pcmLevelSummary {
	if a.sampleCount == 0 {
		return pcmLevelSummary{}
	}
	frameLevels := append([]float64(nil), a.frameRMSDBFS...)
	sort.Float64s(frameLevels)
	noiseFloor := percentile(frameLevels, 0.20)
	speechLevel := percentile(frameLevels, 0.80)
	activeFrames := 0
	for _, level := range frameLevels {
		if level >= -45 {
			activeFrames++
		}
	}
	activeRatio := ratio(int64(activeFrames), int64(len(frameLevels)))
	clippingRatio := ratio(a.clipped, a.sampleCount)
	summary := pcmLevelSummary{
		sampleCount:             a.sampleCount,
		durationMS:              a.sampleCount * 1000 / chatAudioSampleRateHz,
		rmsDBFS:                 amplitudeDBFS(math.Sqrt(a.sumSquares / float64(a.sampleCount))),
		peakDBFS:                amplitudeDBFS(float64(a.peakAbsolute)),
		estimatedNoiseFloorDBFS: noiseFloor,
		estimatedSpeechDBFS:     speechLevel,
		estimatedSNRDB:          clampFloat(speechLevel-noiseFloor, 0, 60),
		clippingRatio:           clippingRatio,
		zeroSampleRatio:         ratio(a.zeroSamples, a.sampleCount),
		activeFrameRatio:        activeRatio,
	}
	summary.relativeLoudness = classifyRelativeLoudness(speechLevel, activeRatio)
	summary.relativeDistanceHint = classifyRelativeDistance(speechLevel, activeRatio)
	summary.audioQuality = classifyAudioQuality(summary)
	return summary
}

func summarizePCM16(pcm []byte) pcmLevelSummary {
	var accumulator pcmLevelAccumulator
	accumulator.addPCM(pcm)
	return accumulator.summary()
}

func (w *playbackDistanceWindow) add(now time.Time, pcm []byte, playbackGuard bool) {
	if !playbackGuard {
		w.reset()
		return
	}
	w.observe(now, pcm)
}

func (w *playbackDistanceWindow) reset() {
	w.frames = nil
}

func (w *playbackDistanceWindow) observe(now time.Time, pcm []byte) {
	usable := len(pcm) - len(pcm)%2
	for start := 0; start < usable; start += pcm16AnalysisFrameBytes {
		end := minInt(start+pcm16AnalysisFrameBytes, usable)
		var levels pcmLevelAccumulator
		levels.addPCMFrame(pcm[start:end])
		if levels.sampleCount == 0 {
			continue
		}
		w.frames = append(w.frames, playbackDistanceFrame{observedAt: now, levels: levels})
	}
	w.trimToAnalysisWindow()
}

func (w *playbackDistanceWindow) summary(now time.Time) (pcmLevelSummary, string, bool) {
	if len(w.frames) == 0 {
		return pcmLevelSummary{}, "distance_audio_missing", false
	}
	lastFrameAt := w.frames[len(w.frames)-1].observedAt
	if now.Sub(lastFrameAt) > playbackDistanceMaxFrameAge {
		return pcmLevelSummary{}, "distance_audio_stale", false
	}
	var levels pcmLevelAccumulator
	for _, frame := range w.frames {
		levels.merge(frame.levels)
	}
	summary := levels.summary()
	if time.Duration(summary.durationMS)*time.Millisecond < playbackDistanceMinAudioDuration {
		return summary, "distance_audio_insufficient", false
	}
	return summary, "", true
}

func (w *playbackDistanceWindow) trimToAnalysisWindow() {
	maxSamples := int64(playbackDistanceAnalysisWindow) * chatAudioSampleRateHz / int64(time.Second)
	var samples int64
	for _, frame := range w.frames {
		samples += frame.levels.sampleCount
	}
	for len(w.frames) > 0 && samples > maxSamples {
		samples -= w.frames[0].levels.sampleCount
		w.frames = w.frames[1:]
	}
}

func (s *Session) playbackDistanceDecision() (pcmLevelSummary, string, bool) {
	if s == nil {
		return pcmLevelSummary{}, "distance_audio_missing", false
	}
	now := time.Now()
	s.playbackDistanceMu.Lock()
	summary, reason, ready := s.playbackDistanceWindow.summary(now)
	s.playbackDistanceMu.Unlock()
	if !ready {
		return summary, reason, false
	}
	if allowed, _ := playbackNearFieldEvidence(summary); !allowed {
		return summary, "distance_not_near", false
	}
	return summary, "distance_near", true
}

// playbackNearFieldEvidence normally requires an explicit near classification.
// A mid classification is accepted only when the whole rolling window is
// sustained speech with a near-boundary level and peak. This covers normal
// arm's-length commands on the physical device without restoring the old
// isolated-peak behaviour for distant conversation. The remaining checks require:
//   - enough active frames to reject isolated impulses;
//   - sustained speech above the device noise-gated floor;
//   - a near-field peak to reject uniformly weak far-field audio.
func playbackNearFieldEvidence(summary pcmLevelSummary) (bool, string) {
	switch {
	case summary.relativeDistanceHint == "mid":
		if summary.activeFrameRatio < playbackMidFieldMinActiveRatio ||
			summary.estimatedSpeechDBFS < playbackMidFieldMinSpeechDBFS ||
			summary.peakDBFS < playbackMidFieldMinPeakDBFS {
			return false, "relative_distance_mid"
		}
		return true, "sustained_mid_field_evidence"
	case summary.relativeDistanceHint == "far":
		return false, "relative_distance_far"
	case summary.relativeDistanceHint == "unknown":
		return false, "relative_distance_unknown"
	case summary.activeFrameRatio < playbackNearFieldMinActiveRatio:
		return false, "active_ratio_below_threshold"
	case summary.estimatedSpeechDBFS < playbackNearFieldMinSpeechDBFS:
		return false, "speech_level_below_threshold"
	case summary.peakDBFS < playbackNearFieldMinPeakDBFS:
		return false, "peak_level_below_threshold"
	default:
		return true, "near_field_evidence"
	}
}

func (s *Session) addPlaybackDistanceLogFields(fields map[string]any) {
	if fields == nil {
		return
	}
	summary, reason, allowed := s.playbackDistanceDecision()
	fields["playback_distance_allowed"] = allowed
	fields["playback_distance_reason"] = reason
	if summary.sampleCount == 0 {
		return
	}
	fields["playback_distance_hint"] = summary.relativeDistanceHint
	fields["playback_distance_audio_duration_ms"] = summary.durationMS
	fields["playback_distance_estimated_speech_dbfs"] = roundAudioMetric(summary.estimatedSpeechDBFS)
	fields["playback_distance_peak_dbfs"] = roundAudioMetric(summary.peakDBFS)
	fields["playback_distance_active_frame_ratio"] = roundAudioMetric(summary.activeFrameRatio)
	fields["playback_distance_zero_sample_ratio"] = roundAudioMetric(summary.zeroSampleRatio)
	_, evidenceReason := playbackNearFieldEvidence(summary)
	fields["playback_distance_evidence_reason"] = evidenceReason
	fields["playback_distance_basis"] = "processed_pcm_peak_speech_activity"
	fields["playback_distance_policy_version"] = playbackNearFieldPolicyVersion
	fields["playback_distance_confidence"] = "low"
}

func addPCMLevelLogFields(fields map[string]any, summary pcmLevelSummary) {
	if summary.sampleCount == 0 {
		return
	}
	fields["audio_sample_count"] = summary.sampleCount
	fields["audio_duration_ms"] = summary.durationMS
	fields["rms_dbfs"] = roundAudioMetric(summary.rmsDBFS)
	fields["peak_dbfs"] = roundAudioMetric(summary.peakDBFS)
	fields["estimated_noise_floor_dbfs"] = roundAudioMetric(summary.estimatedNoiseFloorDBFS)
	fields["estimated_speech_level_dbfs"] = roundAudioMetric(summary.estimatedSpeechDBFS)
	fields["estimated_snr_db"] = roundAudioMetric(summary.estimatedSNRDB)
	fields["snr_estimation"] = "frame_percentile_heuristic"
	fields["clipping_ratio"] = roundAudioMetric(summary.clippingRatio)
	fields["zero_sample_ratio"] = roundAudioMetric(summary.zeroSampleRatio)
	fields["active_frame_ratio"] = roundAudioMetric(summary.activeFrameRatio)
	fields["relative_loudness"] = summary.relativeLoudness
	fields["relative_distance_hint"] = summary.relativeDistanceHint
	fields["relative_distance_basis"] = "processed_pcm_amplitude_only"
	fields["relative_distance_confidence"] = "low"
	fields["audio_quality"] = summary.audioQuality
}

func amplitudeDBFS(amplitude float64) float64 {
	if amplitude <= 0 {
		return pcm16SilenceDBFS
	}
	return math.Max(pcm16SilenceDBFS, 20*math.Log10(amplitude/pcm16FullScale))
}

func percentile(sorted []float64, fraction float64) float64 {
	if len(sorted) == 0 {
		return pcm16SilenceDBFS
	}
	index := int(math.Round(float64(len(sorted)-1) * clampFloat(fraction, 0, 1)))
	return sorted[index]
}

func ratio(numerator, denominator int64) float64 {
	if denominator <= 0 {
		return 0
	}
	return float64(numerator) / float64(denominator)
}

func clampFloat(value, minimum, maximum float64) float64 {
	return math.Min(maximum, math.Max(minimum, value))
}

func roundAudioMetric(value float64) float64 {
	return math.Round(value*1000) / 1000
}

func classifyRelativeLoudness(speechDBFS, activeRatio float64) string {
	if activeRatio < 0.10 {
		return "silence_or_gated"
	}
	switch {
	case speechDBFS >= -10:
		return "very_loud"
	case speechDBFS >= -22:
		return "clear"
	case speechDBFS >= -35:
		return "quiet"
	case speechDBFS >= -48:
		return "very_quiet"
	default:
		return "silence_or_gated"
	}
}

func classifyRelativeDistance(speechDBFS, activeRatio float64) string {
	if activeRatio < 0.20 || speechDBFS < -48 {
		return "unknown"
	}
	switch {
	case speechDBFS >= -18:
		return "near"
	case speechDBFS >= -32:
		return "mid"
	default:
		return "far"
	}
}

func classifyAudioQuality(summary pcmLevelSummary) string {
	switch {
	case summary.activeFrameRatio < 0.10:
		return "no_signal_or_gated"
	case summary.clippingRatio >= 0.005:
		return "clipping"
	case summary.estimatedSpeechDBFS < -42:
		return "too_quiet"
	case summary.estimatedSpeechDBFS >= -8:
		return "too_loud"
	default:
		return "usable"
	}
}
