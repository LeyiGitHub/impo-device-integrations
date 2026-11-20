package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

func TestAcceptedAudioLogWindowAggregatesFrames(t *testing.T) {
	startedAt := time.Date(2026, time.July, 22, 10, 0, 0, 0, time.UTC)
	pcm := constantPCM16(320, 8192)
	var window acceptedAudioLogWindow
	if _, ready := window.add(startedAt, "pcm16", 640, pcm, false); ready {
		t.Fatal("first frame flushed before the aggregation interval")
	}
	snapshot, ready := window.add(startedAt.Add(time.Second), "pcm16", 640, pcm, true)
	if !ready {
		t.Fatal("aggregation interval did not flush")
	}
	if snapshot.frameCount != 2 || snapshot.inputBytes != 1280 || snapshot.pcm16Bytes != 1280 {
		t.Fatalf("unexpected aggregate: %+v", snapshot)
	}
	if snapshot.playbackGuardFrames != 1 || snapshot.window != time.Second || snapshot.reason != "interval" {
		t.Fatalf("unexpected aggregate metadata: %+v", snapshot)
	}
	if math.Abs(snapshot.levels.rmsDBFS-(-12.0412)) > 0.01 || snapshot.levels.relativeDistanceHint != "near" {
		t.Fatalf("unexpected level summary: %+v", snapshot.levels)
	}
}

func TestAcceptedAudioSummaryCarriesAuthenticatedSessionIdentity(t *testing.T) {
	var output bytes.Buffer
	server := NewServer(testConfig(), observability.New(&output, "debug"))
	defer server.Close()
	binding := config.Binding{
		TenantID: "tenant-auth", ProductID: "product-auth",
		DeviceID: "device-auth", RobotDeviceID: "robot-auth",
	}
	session := newSession(context.Background(), server, binding, nil, robot.InteractionParam{}, "http://gateway.test")
	defer session.shutdown()
	contextFields := server.logFields(session.Context, session.ID, nil)
	if contextFields["tenant_id"] != binding.TenantID || contextFields["product_id"] != binding.ProductID ||
		contextFields["device_id"] != binding.DeviceID || contextFields["robot_device_id"] != binding.RobotDeviceID {
		t.Fatalf("session context identity is incomplete without registration: %+v", contextFields)
	}

	pcm := constantPCM16(320, 8192)
	session.recordAcceptedAudio("pcm16", 640, pcm, false)
	session.recordAcceptedAudio("pcm16", 640, pcm, true)
	if output.Len() != 0 {
		t.Fatalf("audio frames were logged before an interval or explicit flush: %s", output.String())
	}
	session.flushAcceptedAudioLog("test_flush")

	record := findLogRecord(t, output.Bytes(), "device_gateway.audio.accepted_summary")
	if record["tenant_id"] != binding.TenantID || record["product_id"] != binding.ProductID ||
		record["device_id"] != binding.DeviceID || record["robot_device_id"] != binding.RobotDeviceID {
		t.Fatalf("summary identity = %+v, want binding %+v", record, binding)
	}
	if record["frame_count"] != float64(2) || record["playback_guard_frames"] != float64(1) ||
		record["flush_reason"] != "test_flush" {
		t.Fatalf("unexpected summary counters: %+v", record)
	}
	if record["relative_loudness"] != "clear" || record["relative_distance_hint"] != "near" ||
		record["relative_distance_basis"] != "processed_pcm_amplitude_only" ||
		record["audio_quality"] != "usable" {
		t.Fatalf("unexpected level fields: %+v", record)
	}
	if rms, _ := record["rms_dbfs"].(float64); math.Abs(rms-(-12.041)) > 0.001 {
		t.Fatalf("rms_dbfs = %v, want -12.041", record["rms_dbfs"])
	}
}

func TestPCMLevelSummaryDetectsSilenceAndClipping(t *testing.T) {
	silence := summarizePCM16(make([]byte, 640))
	if silence.relativeLoudness != "silence_or_gated" || silence.relativeDistanceHint != "unknown" ||
		silence.audioQuality != "no_signal_or_gated" || silence.zeroSampleRatio != 1 {
		t.Fatalf("unexpected silence summary: %+v", silence)
	}

	clipped := summarizePCM16(constantPCM16(320, 32767))
	if clipped.audioQuality != "clipping" || clipped.clippingRatio != 1 ||
		clipped.relativeDistanceHint != "near" {
		t.Fatalf("unexpected clipped summary: %+v", clipped)
	}
}

func TestASREndpointTraceUsesLastEffectiveFrameInsidePCMChunk(t *testing.T) {
	now := time.Date(2026, time.July, 30, 16, 30, 0, 0, time.UTC)
	pcm := append(constantPCM16(320, 4096), make([]byte, 4*pcm16AnalysisFrameBytes)...)
	var trace asrEndpointTrace
	trace.observe(now, 7, pcm)

	finalAt := now.Add(900 * time.Millisecond)
	snapshot := trace.snapshot(finalAt, 7)
	if !snapshot.hasLastAudio || !snapshot.hasLastEffectiveSpeech {
		t.Fatalf("endpoint trace missed PCM evidence: %+v", snapshot)
	}
	if got, want := snapshot.lastAudioToFinal, 900*time.Millisecond; got != want {
		t.Fatalf("last audio to final = %v, want %v", got, want)
	}
	if got, want := snapshot.lastEffectiveSpeechToFinal, 980*time.Millisecond; got != want {
		t.Fatalf("last effective speech to final = %v, want %v", got, want)
	}
	if !snapshot.exceededExpectedSentenceSilence || !snapshot.exceededSlowEndpointThreshold {
		t.Fatalf("slow endpoint was not classified: %+v", snapshot)
	}
}

func TestASREndpointTraceDoesNotReusePreviousAudioEpoch(t *testing.T) {
	now := time.Now()
	var trace asrEndpointTrace
	trace.observe(now, 3, constantPCM16(320, 4096))
	snapshot := trace.snapshot(now.Add(time.Second), 4)
	if snapshot.hasLastAudio || snapshot.hasLastEffectiveSpeech {
		t.Fatalf("previous audio epoch leaked into endpoint evidence: %+v", snapshot)
	}
}

func TestSemanticEOUVADSilenceEvidenceUsesMeasuredEndpointSilence(t *testing.T) {
	now := time.Date(2026, time.August, 6, 14, 12, 56, 0, time.UTC)
	session := &Session{audioEpoch: 7}
	session.asrEndpointTrace.observe(now, 7, constantPCM16(320, 4096))
	evidence := &agentv1.TranscriptEvidence{}

	session.annotateSemanticEOUVADSilenceAt(evidence, now.Add(4*time.Millisecond))

	if got := evidence.GetAttributes()[semanticEOUVADSilenceMSEvidenceKey]; got != "4" {
		t.Fatalf("semantic EOU VAD silence evidence = %q, want 4", got)
	}
}

func TestEffectiveSpeechRefreshesPendingSemanticEOUWithoutTranscript(t *testing.T) {
	server := NewServer(testConfig(), observability.New(&bytes.Buffer{}, "debug"))
	defer server.Close()
	voice := &semanticActivityVoiceSession{activities: make(chan *agentv1.InputRevision, 2)}
	session := &Session{
		Context: context.Background(), ID: "semantic-vad-activity", server: server, agent: voice,
		audioEpoch: 4, agentTurnAudioEpoch: 4, agentTurnID: "turn-held", agentRevision: 6,
		agentTurnLastFinalAt: time.Now().Add(-time.Second), deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	pcm := constantPCM16(320, 8192)
	for range 5 { // 100 ms: enough sustained audio for the local activity debounce.
		session.recordAcceptedAudio("pcm16", len(pcm), pcm, false)
	}

	select {
	case activity := <-voice.activities:
		if !activity.GetVoiceActivity() || activity.GetText() != "" || activity.GetClientTurnId() != "turn-held" ||
			activity.GetAudioEpoch() != 4 || activity.GetRevision() != 7 {
			t.Fatalf("unexpected voice activity: %+v", activity)
		}
	case <-time.After(time.Second):
		t.Fatal("effective speech did not refresh the pending semantic turn")
	}

	// Repeated PCM frames are rate-limited and playback-protected audio never
	// acts as a user-speech signal.
	session.recordAcceptedAudio("pcm16", len(pcm), pcm, false)
	session.recordAcceptedAudio("pcm16", len(pcm), pcm, true)
	select {
	case duplicate := <-voice.activities:
		t.Fatalf("unexpected duplicate activity: %+v", duplicate)
	case <-time.After(250 * time.Millisecond):
	}
}

func TestFarFieldAudioCanRefreshPendingSemanticEOU(t *testing.T) {
	server := NewServer(testConfig(), observability.New(&bytes.Buffer{}, "debug"))
	defer server.Close()
	voice := &semanticActivityVoiceSession{activities: make(chan *agentv1.InputRevision, 1)}
	session := &Session{
		Context: context.Background(), ID: "semantic-vad-far-field", server: server, agent: voice,
		audioEpoch: 5, agentTurnAudioEpoch: 5, agentTurnID: "turn-held", agentRevision: 9,
		agentTurnLastFinalAt: time.Now().Add(-time.Second), deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	// Distance is diagnostic only. In production the subsequent stable-Silero
	// proof is authoritative, so this local debounce must not reject far speech.
	pcm := constantPCM16(320, 512)
	for range 5 {
		session.recordAcceptedAudio("pcm16", len(pcm), pcm, false)
	}

	select {
	case activity := <-voice.activities:
		if !activity.GetVoiceActivity() || activity.GetClientTurnId() != "turn-held" {
			t.Fatalf("unexpected far-field semantic activity: %+v", activity)
		}
	case <-time.After(time.Second):
		t.Fatal("far-field activity was still blocked by the removed distance gate")
	}
}

type semanticActivityVoiceSession struct {
	idleVoiceSession
	activities chan *agentv1.InputRevision
}

func (s *semanticActivityVoiceSession) SemanticEOUVoiceActivity(_ context.Context, clientTurnID string, audioEpoch int64, revision uint64) error {
	s.activities <- &agentv1.InputRevision{ClientTurnId: clientTurnID, AudioEpoch: audioEpoch, Revision: revision, VoiceActivity: true}
	return nil
}

func TestPlaybackDistanceWindowUsesAvailableRollingAudioWithoutWaitingForFullWindow(t *testing.T) {
	now := time.Now()
	var window playbackDistanceWindow

	window.add(now, constantPCM16(1280, 8192), true) // 80 ms.
	if _, reason, ready := window.summary(now); ready || reason != "distance_audio_insufficient" {
		t.Fatalf("80 ms distance summary = ready %v reason %q, want insufficient", ready, reason)
	}

	window.add(now.Add(20*time.Millisecond), constantPCM16(320, 8192), true)
	summary, reason, ready := window.summary(now.Add(20 * time.Millisecond))
	if !ready || reason != "" || summary.relativeDistanceHint != "near" || summary.durationMS != 100 {
		t.Fatalf("100 ms distance summary = ready %v reason %q summary %+v", ready, reason, summary)
	}

	if _, reason, ready := window.summary(now.Add(250 * time.Millisecond)); ready || reason != "distance_audio_stale" {
		t.Fatalf("stale distance summary = ready %v reason %q, want stale", ready, reason)
	}
}

func TestPlaybackDistanceWindowForgetsEarlierFarAudio(t *testing.T) {
	now := time.Now()
	var window playbackDistanceWindow

	window.add(now, constantPCM16(1600, 512), true)
	far, reason, ready := window.summary(now)
	if !ready || reason != "" || far.relativeDistanceHint != "far" || far.durationMS != 100 {
		t.Fatalf("far window = ready %v reason %q summary %+v", ready, reason, far)
	}

	window.add(now.Add(100*time.Millisecond), constantPCM16(1600, 8192), true)
	near, reason, ready := window.summary(now.Add(100 * time.Millisecond))
	if !ready || reason != "" || near.relativeDistanceHint != "near" || near.durationMS != 100 {
		t.Fatalf("next near window = ready %v reason %q summary %+v", ready, reason, near)
	}
}

func TestPCMNearFieldDoesNotInterruptPlaybackWithoutASRText(t *testing.T) {
	var output bytes.Buffer
	server := NewServer(testConfig(), observability.New(&output, "debug"))
	defer server.Close()
	cancelled := make(chan capturedAgentCancel, 2)
	voice := &pcmBargeInVoiceSession{cancelled: cancelled}
	session := &Session{
		Context:                context.Background(),
		ID:                     "session-pcm-near-barge-in-test",
		server:                 server,
		agent:                  voice,
		agentTurnID:            "turn-old",
		agentRunID:             "run-old",
		agentGeneration:        7,
		playbackGeneration:     11,
		playbackGenerationSeen: 11,
		pendingTTS:             map[string]*pendingTTSAudio{},
		deliveredTTS:           map[string]struct{}{},
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")

	farPCM := constantPCM16(1600, 512)
	session.recordAcceptedAudio("pcm16", len(farPCM), farPCM, true)
	session.agentStateMu.Lock()
	generationAfterFar := session.playbackGeneration
	pendingAfterFar := session.playbackLocalInterruptPending
	session.agentStateMu.Unlock()
	if generationAfterFar != 11 || pendingAfterFar {
		t.Fatalf("far window interrupted playback: generation=%d pending=%v", generationAfterFar, pendingAfterFar)
	}

	nearPCM := constantPCM16(1600, 8192)
	session.recordAcceptedAudio("pcm16", len(nearPCM), nearPCM, true)
	session.agentStateMu.Lock()
	generationAfterNear := session.playbackGeneration
	pendingAfterNear := session.playbackLocalInterruptPending
	session.agentStateMu.Unlock()
	if generationAfterNear != 11 || pendingAfterNear {
		t.Fatalf("near PCM changed playback without ASR text: generation=%d pending=%v",
			generationAfterNear, pendingAfterNear)
	}

	select {
	case request := <-cancelled:
		t.Fatalf("near PCM cancelled Agent run without ASR text: %+v", request)
	default:
	}

}

type capturedAgentCancel struct {
	runID      string
	generation uint64
	reason     string
}

type pcmBargeInVoiceSession struct {
	idleVoiceSession
	cancelled chan capturedAgentCancel
}

func (s *pcmBargeInVoiceSession) Cancel(_ context.Context, runID string, generation uint64, reason string) error {
	s.cancelled <- capturedAgentCancel{runID: runID, generation: generation, reason: reason}
	return nil
}

func TestPlaybackNearFieldEvidenceRejectsFarSpeechWithIsolatedStrongPeaks(t *testing.T) {
	// This models the false interruption observed on the physical device:
	// sustained speech is classified as far, while a few isolated peaks are
	// strong enough to pass the old peak/activity-only policy.
	var pcm []byte
	for range 5 {
		pcm = append(pcm, constantPCM16(320, 0)...)
	}
	for range 15 {
		pcm = append(pcm, constantPCM16(320, 320)...)
	}
	for range 5 {
		pcm = append(pcm, constantPCM16(320, 1400)...)
	}
	summary := summarizePCM16(pcm)
	if summary.relativeDistanceHint != "far" {
		t.Fatalf("diagnostic distance hint=%q, want far", summary.relativeDistanceHint)
	}
	if allowed, reason := playbackNearFieldEvidence(summary); allowed || reason != "relative_distance_far" {
		t.Fatalf("far speech evidence=(%v,%q), summary=%+v", allowed, reason, summary)
	}
}

func TestPlaybackNearFieldEvidenceRejectsObservedDistantColleagueMidWindow(t *testing.T) {
	summary := pcmLevelSummary{
		relativeDistanceHint: "mid",
		estimatedSpeechDBFS:  -29.874,
		peakDBFS:             -19.634,
		activeFrameRatio:     0.625,
	}
	if allowed, reason := playbackNearFieldEvidence(summary); allowed || reason != "relative_distance_mid" {
		t.Fatalf("observed distant colleague evidence=(%v,%q), summary=%+v", allowed, reason, summary)
	}
}

func TestPlaybackNearFieldEvidenceAcceptsSustainedStrongMidFieldCommand(t *testing.T) {
	// Matches the failed physical-device barge-in: ASR text and stable VAD were
	// both present, but a normal arm's-length command was classified as mid.
	summary := pcmLevelSummary{
		relativeDistanceHint: "mid",
		estimatedSpeechDBFS:  -27.720,
		peakDBFS:             -17.575,
		activeFrameRatio:     1.0,
	}
	if allowed, reason := playbackNearFieldEvidence(summary); !allowed || reason != "sustained_mid_field_evidence" {
		t.Fatalf("sustained mid-field evidence=(%v,%q), summary=%+v", allowed, reason, summary)
	}
}

func TestPlaybackNearFieldEvidenceAcceptsOnlyNearSpeech(t *testing.T) {
	summary := summarizePCM16(constantPCM16(3200, 8192))
	if summary.relativeDistanceHint != "near" {
		t.Fatalf("diagnostic distance hint=%q, want near", summary.relativeDistanceHint)
	}
	if allowed, reason := playbackNearFieldEvidence(summary); !allowed || reason != "near_field_evidence" {
		t.Fatalf("near-field evidence=(%v,%q), summary=%+v", allowed, reason, summary)
	}
}

func TestPlaybackNearFieldEvidenceRejectsUniformlyWeakFarAudio(t *testing.T) {
	summary := summarizePCM16(constantPCM16(3200, 512))
	if allowed, reason := playbackNearFieldEvidence(summary); allowed || reason != "relative_distance_far" {
		t.Fatalf("uniform weak far-field evidence=(%v,%q), summary=%+v", allowed, reason, summary)
	}
}

func TestPlaybackDistanceWindowResetsOutsidePlayback(t *testing.T) {
	now := time.Now()
	var window playbackDistanceWindow
	window.add(now, constantPCM16(3200, 8192), true)
	window.add(now.Add(20*time.Millisecond), constantPCM16(320, 0), false)
	if _, reason, ready := window.summary(now.Add(20 * time.Millisecond)); ready || reason != "distance_audio_missing" {
		t.Fatalf("reset distance summary = ready %v reason %q, want missing", ready, reason)
	}
}

func TestUtteranceAudioLevelSummaryCarriesTurnCorrelation(t *testing.T) {
	var output bytes.Buffer
	server := NewServer(testConfig(), observability.New(&output, "debug"))
	defer server.Close()
	binding := config.Binding{
		TenantID: "tenant-levels", ProductID: "product-levels",
		DeviceID: "device-levels", RobotDeviceID: "robot-levels",
	}
	session := newSession(context.Background(), server, binding, nil, robot.InteractionParam{}, "http://gateway.test")
	defer session.shutdown()

	pcm := constantPCM16(1600, 4096)
	session.emitUtteranceAudioLevelSummary("turn-audio-1", 12, chatAudioSample{
		PCM: pcm, DurationMS: durationMSFromPCM(len(pcm)),
	})

	record := findLogRecord(t, output.Bytes(), "device_gateway.chat_audio.level_summary")
	if record["client_turn_id"] != "turn-audio-1" || record["device_id"] != binding.DeviceID ||
		record["sample_duration_ms"] != float64(100) || record["audio_duration_ms"] != float64(100) {
		t.Fatalf("unexpected utterance level correlation: %+v", record)
	}
	if record["relative_loudness"] != "clear" || record["relative_distance_hint"] != "mid" ||
		record["audio_quality"] != "usable" {
		t.Fatalf("unexpected utterance level fields: %+v", record)
	}
}

func TestTokenIssuedLogCarriesResolvedIdentity(t *testing.T) {
	var output bytes.Buffer
	server := NewServer(testConfig(), observability.New(&output, "debug"))
	httpServer := httptest.NewServer(server.Routes())
	defer httpServer.Close()
	defer server.Close()

	curtime := time.Now().Unix()
	body := fmt.Sprintf(
		`{"productId":"product_dev","deviceId":"robot_dev","curtime":%d,"checksum":"%s"}`,
		curtime,
		robot.ExpectedChecksum("robot-secret", "robot_dev", curtime),
	)
	response, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("token status = %d, want %d", response.StatusCode, http.StatusOK)
	}

	record := findLogRecord(t, output.Bytes(), "device_gateway.token.issued")
	if record["tenant_id"] != "tenant_dev" || record["product_id"] != "product_dev" ||
		record["device_id"] != "device_dev" || record["robot_device_id"] != "robot_dev" {
		t.Fatalf("token log identity is incomplete: %+v", record)
	}
}

func findLogRecord(t *testing.T, data []byte, event string) map[string]any {
	t.Helper()
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		var record map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatalf("decode log record: %v", err)
		}
		if record["event"] == event {
			return record
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan log records: %v", err)
	}
	t.Fatalf("event %q was not logged", event)
	return nil
}

func constantPCM16(samples int, value int16) []byte {
	pcm := make([]byte, samples*2)
	for offset := 0; offset < len(pcm); offset += 2 {
		binary.LittleEndian.PutUint16(pcm[offset:offset+2], uint16(value))
	}
	return pcm
}

func primePlaybackDistance(session *Session, amplitude int16) {
	pcm := constantPCM16(3200, amplitude)
	session.playbackDistanceMu.Lock()
	session.playbackDistanceWindow.add(time.Now(), pcm, true)
	session.playbackDistanceMu.Unlock()
}

func primeNearPlaybackDistance(session *Session) {
	primePlaybackDistance(session, 8192)
	if session.currentAudioVAD() == nil {
		session.setAudioVAD(closedTestAudioVAD())
	}
	primeStablePlaybackVAD(session)
}

func primeMidPlaybackDistance(session *Session) {
	pcm := make([]byte, 0, 1600*2)
	for i := 0; i < 4; i++ {
		pcm = append(pcm, constantPCM16(320, 3000)...)
	}
	pcm = append(pcm, constantPCM16(320, 6000)...)
	session.playbackDistanceMu.Lock()
	session.playbackDistanceWindow.add(time.Now(), pcm, true)
	session.playbackDistanceMu.Unlock()
}

func primeFarPlaybackDistance(session *Session) {
	primePlaybackDistance(session, 512)
}
