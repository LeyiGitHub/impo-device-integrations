package httpapi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/observability"
	"golang.org/x/net/websocket"
)

func TestOrdinaryPCMContinuesToASRWhenHumanSpeechVADUnavailable(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	started := make(chan int64, 1)
	audio := make(chan []byte, 2)
	voice := &idleVoiceSession{started: started, audio: audio}
	vadContext, cancelVAD := context.WithCancel(context.Background())
	cancelVAD()
	session := &Session{
		Context: context.Background(), ID: "ordinary-pcm-vad-bypass", server: server, agent: voice,
		audioVAD:               &streamingAudioVAD{ctx: vadContext, frames: make(chan queuedAudioVADFrame, 1)},
		humanSpeechGateEnabled: true, audioAwaiting: true, audioEpoch: 7, audioIdleTimeout: time.Minute,
	}
	defer session.disarmAgentAudioIdle()

	speech := constantPCM16(320, 4096)
	silence := make([]byte, 640)
	session.handlePCM("pcm16", len(speech), speech)
	session.handlePCM("pcm16", len(silence), silence)

	select {
	case epoch := <-started:
		if epoch != 7 {
			t.Fatalf("audio epoch=%d, want 7", epoch)
		}
	case <-time.After(time.Second):
		t.Fatal("ordinary PCM did not start the continuous ASR stream")
	}
	for index, want := range [][]byte{speech, silence} {
		select {
		case got := <-audio:
			if string(got) != string(want) {
				t.Fatalf("ASR frame %d differs: got %d bytes, want %d", index, len(got), len(want))
			}
		case <-time.After(time.Second):
			t.Fatalf("ordinary ASR frame %d was blocked by playback VAD", index)
		}
	}
}

func TestOrdinaryPCMIsMirroredIntoDialogueVADWindow(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := &streamingAudioVAD{ctx: ctx, frames: make(chan queuedAudioVADFrame, 1)}
	session := &Session{
		Context: t.Context(), audioVAD: stream, humanSpeechGateEnabled: true,
		audioEpoch: 7,
	}
	pcm := constantPCM16(320, 2048)
	session.enqueueAudioVAD(pcm, false)

	select {
	case frame := <-stream.frames:
		if frame.windowID <= dialogueVADWindowBase || string(frame.pcm) != string(pcm) {
			t.Fatalf("dialogue VAD frame = window %d, bytes %d", frame.windowID, len(frame.pcm))
		}
		if session.audioVADAudioEpoch != 7 || session.audioVADPlaybackWindowID != 0 {
			t.Fatalf("dialogue VAD scope = epoch %d, playback window %d", session.audioVADAudioEpoch, session.audioVADPlaybackWindowID)
		}
	case <-time.After(time.Second):
		t.Fatal("ordinary PCM was not mirrored into the human-speech VAD window")
	}
}

func TestAudioVADTimelineSurvivesPlaybackWindowChangesWithinOneEpoch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := &streamingAudioVAD{ctx: ctx, frames: make(chan queuedAudioVADFrame, 3)}
	session := &Session{Context: t.Context(), audioVAD: stream, humanSpeechGateEnabled: true, audioEpoch: 7}
	pcm := constantPCM16(320, 2048)

	session.enqueueAudioVAD(pcm, false)
	session.agentStateMu.Lock()
	session.playbackSuppressUntil = time.Now().Add(time.Second)
	session.agentStateMu.Unlock()
	session.enqueueAudioVAD(pcm, true)
	session.agentStateMu.Lock()
	session.playbackSuppressUntil = time.Time{}
	session.agentStateMu.Unlock()
	session.enqueueAudioVAD(pcm, false)

	wantRanges := [][2]int64{{0, 20}, {20, 40}, {40, 60}}
	var priorWindow int64
	for index, want := range wantRanges {
		select {
		case frame := <-stream.frames:
			if frame.audioStartMS != want[0] || frame.audioEndMS != want[1] {
				t.Fatalf("frame %d audio range = [%d,%d], want [%d,%d]", index, frame.audioStartMS, frame.audioEndMS, want[0], want[1])
			}
			if index > 0 && frame.windowID == priorWindow {
				t.Fatalf("frame %d retained prior playback/dialogue window %d", index, frame.windowID)
			}
			priorWindow = frame.windowID
		case <-time.After(time.Second):
			t.Fatalf("missing VAD frame %d", index)
		}
	}
}

func TestHumanSpeechGateCarriesPlaybackEvidenceAcrossInterruptWindow(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := &streamingAudioVAD{ctx: ctx, frames: make(chan queuedAudioVADFrame, 2)}
	session := &Session{
		Context: t.Context(), audioVAD: stream, humanSpeechGateEnabled: true, audioEpoch: 7,
	}
	pcm := constantPCM16(320, 4096)
	session.agentStateMu.Lock()
	session.playbackSuppressUntil = time.Now().Add(time.Second)
	session.agentStateMu.Unlock()
	session.enqueueAudioVAD(pcm, true)
	session.audioVADMu.Lock()
	playbackWindowID := session.audioVADWindowID
	session.audioVADMu.Unlock()
	session.observeAudioVAD(audioVADObservation{
		WindowID: playbackWindowID, Connection: 1, Sequence: 2840, IsSpeech: true,
		SpeechProbability: 0.69, SpeechRunMS: 128, AudioStartMS: 56780, AudioEndMS: 56800,
		ObservedAt: time.Now(),
	})
	session.audioVADMu.Lock()
	_, partialMatched := session.matchingHumanSpeechObservationLocked(humanSpeechAudioRange{
		StartMS: 55940, EndMS: 56420, Timed: true,
	})
	session.audioVADMu.Unlock()
	if !partialMatched {
		t.Fatal("stable playback speech did not match the interrupted utterance's early ASR range")
	}

	// A confirmed barge-in stops playback, but ASR continues the same audio
	// epoch and commits the utterance only after the playback window is gone.
	session.agentStateMu.Lock()
	session.playbackSuppressUntil = time.Time{}
	session.agentStateMu.Unlock()
	session.enqueueAudioVAD(pcm, false)
	session.audioVADMu.Lock()
	dialogueWindowID := session.audioVADWindowID
	evidenceCount := len(session.audioVADEvidence)
	session.audioVADMu.Unlock()
	if dialogueWindowID == playbackWindowID || evidenceCount != 1 {
		t.Fatalf("interrupt window transition = playback %d, dialogue %d, evidence %d", playbackWindowID, dialogueWindowID, evidenceCount)
	}

	result := &agentv1.ASRResult{
		UtteranceId: "interrupted-utterance", Words: []*agentv1.WordTiming{{StartTimeMs: 56380, EndTimeMs: 61700}},
	}
	proof, reason, accepted := session.requireHumanSpeechForASR(t.Context(), 7, result, true)
	if !accepted || reason != "human_speech_stable" || proof.Observation.WindowID != playbackWindowID {
		t.Fatalf("cross-window proof = (%+v, %q, %v)", proof, reason, accepted)
	}

	// A genuinely new ASR stream remains a hard fence and cannot inherit the
	// interrupted utterance's evidence.
	session.agentStateMu.Lock()
	session.audioEpoch = 8
	session.agentStateMu.Unlock()
	session.enqueueAudioVAD(pcm, false)
	session.audioVADMu.Lock()
	evidenceCount = len(session.audioVADEvidence)
	session.audioVADMu.Unlock()
	if evidenceCount != 0 {
		t.Fatalf("new audio epoch retained %d old speech observations", evidenceCount)
	}
}

func TestAudioVADWebSocketEndpointUsesProductionStreamContract(t *testing.T) {
	endpoint, origin, err := audioVADWebSocketEndpoint(
		"https://turn.example/base/?log_frames=true&log_every_n=1", "device 1/session")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "wss" || parsed.Host != "turn.example" || parsed.Path != "/base/audio/vad/ws" {
		t.Fatalf("endpoint = %q", endpoint)
	}
	if parsed.Query().Get("session_id") != "device 1/session" ||
		parsed.Query().Get("sample_rate") != "16000" || parsed.Query().Get("encoding") != "pcm_s16le" ||
		parsed.Query().Get("log_frames") != "true" || parsed.Query().Get("log_every_n") != "1" {
		t.Fatalf("endpoint query = %q", parsed.RawQuery)
	}
	if origin != "https://turn.example" {
		t.Fatalf("origin = %q", origin)
	}
}

func TestAudioVADSpeechClassification(t *testing.T) {
	now := time.Now()
	base := audioVADObservation{
		WindowID: 1, Connection: 1, Sequence: 1, ObservedAt: now,
		SpeechProbability: 0.75, SpeechRunMS: 96,
	}
	tests := []struct {
		name string
		edit func(*audioVADObservation)
		want string
	}{
		{name: "not speech", edit: func(value *audioVADObservation) { value.SpeechProbability = 0 }, want: "not_speech"},
		{name: "unstable speech", edit: func(value *audioVADObservation) { value.RawIsSpeech = true }, want: "unstable_speech"},
		{name: "stable speech", edit: func(value *audioVADObservation) { value.IsSpeech = true }, want: "stable_speech"},
		{name: "invalid probability", edit: func(value *audioVADObservation) {
			value.IsSpeech = true
			value.SpeechProbability = 0
		}, want: "invalid_speech_probability"},
		{name: "invalid speech run", edit: func(value *audioVADObservation) {
			value.IsSpeech = true
			value.SpeechRunMS = 0
		}, want: "invalid_speech_run"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			observation := base
			if test.edit != nil {
				test.edit(&observation)
			}
			if got := audioVADSpeechClassification(observation); got != test.want {
				t.Fatalf("classification = %q, want %q", got, test.want)
			}
		})
	}
}

func TestStreamingAudioVADSendsBinaryPCMAndPublishesStableSpeech(t *testing.T) {
	receivedPCM := make(chan []byte, 1)
	serverErrors := make(chan error, 1)
	server := httptest.NewServer(websocket.Handler(func(connection *websocket.Conn) {
		if err := websocket.JSON.Send(connection, map[string]any{"type": "ready"}); err != nil {
			serverErrors <- err
			return
		}
		var reset string
		if err := websocket.Message.Receive(connection, &reset); err != nil {
			serverErrors <- err
			return
		}
		var control map[string]string
		if err := json.Unmarshal([]byte(reset), &control); err != nil || control["type"] != "reset" {
			if err == nil {
				err = &unexpectedAudioVADControlError{value: reset}
			}
			serverErrors <- err
			return
		}
		var pcm []byte
		if err := websocket.Message.Receive(connection, &pcm); err != nil {
			serverErrors <- err
			return
		}
		receivedPCM <- append([]byte(nil), pcm...)
		if err := websocket.JSON.Send(connection, audioVADWireEvent{
			Type: "vad", Sequence: 1, IsSpeech: true, RawIsSpeech: true,
			SpeechProbability: 0.93, SpeechRunMS: 128,
		}); err != nil {
			serverErrors <- err
		}
	}))
	defer server.Close()

	observations := make(chan audioVADObservation, 1)
	stream, err := newStreamingAudioVAD(t.Context(), server.URL, "device-session", func(observation audioVADObservation) {
		observations <- observation
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	pcm := []byte{1, 0, 2, 0, 3, 0}
	if accepted, _ := stream.Enqueue(42, int64(audioVADSampleRate*audioVADBytesPerSample), pcm); !accepted {
		t.Fatal("Enqueue() rejected available VAD stream")
	}

	select {
	case got := <-receivedPCM:
		if string(got) != string(pcm) {
			t.Fatalf("PCM = %v, want %v", got, pcm)
		}
	case err := <-serverErrors:
		t.Fatal(err)
	case <-time.After(time.Second):
		t.Fatal("VAD server did not receive PCM")
	}
	select {
	case observation := <-observations:
		if observation.WindowID != 42 || !observation.IsSpeech || !observation.RawIsSpeech ||
			observation.Sequence != 1 || observation.SpeechProbability != 0.93 || observation.SpeechRunMS != 128 ||
			observation.AudioStartMS != 1000 || observation.AudioEndMS != 1001 {
			t.Fatalf("observation = %+v", observation)
		}
	case err := <-serverErrors:
		t.Fatal(err)
	case <-time.After(time.Second):
		t.Fatal("VAD observation was not published")
	}
}

func TestHumanSpeechGateFallsBackToFreshSileroForCurrentFinal(t *testing.T) {
	connections := make(chan struct{}, 2)
	serverErrors := make(chan error, 1)
	vadServer := httptest.NewServer(websocket.Handler(func(connection *websocket.Conn) {
		connections <- struct{}{}
		if err := websocket.JSON.Send(connection, map[string]any{"type": "ready"}); err != nil {
			serverErrors <- err
			return
		}
		var reset string
		if err := websocket.Message.Receive(connection, &reset); err != nil {
			serverErrors <- err
			return
		}
		var control map[string]string
		if err := json.Unmarshal([]byte(reset), &control); err != nil || control["type"] != "reset" {
			if err == nil {
				err = &unexpectedAudioVADControlError{value: reset}
			}
			serverErrors <- err
			return
		}
		var sequence uint64
		for {
			var pcm []byte
			if err := websocket.Message.Receive(connection, &pcm); err != nil {
				return
			}
			sequence++
			speech := false
			for _, value := range pcm {
				if value != 0 {
					speech = true
					break
				}
			}
			event := map[string]any{
				"type": "vad", "sequence": sequence, "is_speech": speech,
				"raw_is_speech": speech, "speech_probability": 0.01,
				"speech_run_ms": 0, "silence_run_ms": 320,
			}
			if speech {
				event["speech_probability"] = 0.91
				event["speech_run_ms"] = 120
				event["silence_run_ms"] = 0
			}
			if err := websocket.JSON.Send(connection, event); err != nil {
				return
			}
		}
	}))
	defer vadServer.Close()

	cfg := testConfig()
	cfg.AudioVADURL = vadServer.URL
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: t.Context(), ID: "fresh-silero-final", DeviceID: "device-1", server: server,
		humanSpeechGateEnabled: true, audioEpoch: 3,
		audioVAD: &streamingAudioVAD{}, audioVADAudioEpoch: 3,
		audioVADWindowID: dialogueVADWindowBase + 1, audioVADProcessedEndMS: 2400,
		chatAudioPCM: gatewayTestPCMSeconds(3), humanSpeechDecisions: make(map[string]humanSpeechDecision),
	}
	result := &agentv1.ASRResult{
		Type: "utterance_committed", UtteranceId: "utterance-65", Revision: 1,
		Text: "你继续说", ShouldSubmit: true, QualityStatus: "ACCEPTED",
		Words: []*agentv1.WordTiming{{Text: "你继续说", StartTimeMs: 1000, EndTimeMs: 1800}},
	}

	proof, reason, accepted := session.requireHumanSpeechForASR(t.Context(), 3, result, true)
	if !accepted || reason != "human_speech_isolated_stable" {
		t.Fatalf("isolated proof = (%+v, %q, %v)", proof, reason, accepted)
	}
	if proof.AudioEpoch != 3 || proof.UtteranceID != "utterance-65" ||
		proof.Observation.SpeechProbability != 0.91 || proof.Observation.SpeechRunMS != 120 {
		t.Fatalf("isolated proof = %+v", proof)
	}
	if _, cachedReason, cached := session.requireHumanSpeechForASR(t.Context(), 3, result, true); !cached || cachedReason != reason {
		t.Fatalf("cached isolated proof = (%q, %v)", cachedReason, cached)
	}
	if got := len(connections); got != 1 {
		t.Fatalf("isolated verifier connections = %d, want 1", got)
	}
	select {
	case err := <-serverErrors:
		t.Fatal(err)
	default:
	}
}

func TestHumanSpeechGateDoesNotFreshVerifyNoiseLikeSingleLatinFinal(t *testing.T) {
	cfg := testConfig()
	cfg.AudioVADURL = "http://127.0.0.1:1"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: t.Context(), ID: "single-latin-noise", server: server,
		humanSpeechGateEnabled: true, audioEpoch: 3,
		audioVAD: &streamingAudioVAD{}, audioVADAudioEpoch: 3,
		audioVADWindowID: dialogueVADWindowBase + 1, audioVADProcessedEndMS: 2400,
		chatAudioPCM: gatewayTestPCMSeconds(3),
	}
	result := &agentv1.ASRResult{
		Type: "utterance_committed", UtteranceId: "noise-okay", Revision: 1,
		Text: "Okay", ShouldSubmit: true, QualityStatus: "ACCEPTED",
		Words: []*agentv1.WordTiming{{Text: "Okay", StartTimeMs: 1000, EndTimeMs: 1800}},
	}

	if _, reason, accepted := session.requireHumanSpeechForASR(t.Context(), 3, result, true); accepted || reason != "human_speech_not_confirmed" {
		t.Fatalf("single Latin noise gate = (%q, %v)", reason, accepted)
	}
}

func TestIsolatedHumanSpeechVerificationIsDisabledInsidePlaybackGuard(t *testing.T) {
	cfg := testConfig()
	cfg.AudioVADURL = "http://127.0.0.1:1"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	now := time.Now()
	session := &Session{Context: t.Context(), server: server}
	session.playbackSuppressFrom = now.Add(-time.Second)
	session.playbackSuppressUntil = now.Add(time.Second)
	result := &agentv1.ASRResult{
		Type: "utterance_committed", Text: "你继续说", Revision: 1,
		ShouldSubmit: true, QualityStatus: "ACCEPTED", ObservedUnixMs: now.UnixMilli(),
	}
	audioRange := humanSpeechAudioRange{StartMS: 1000, EndMS: 1800, Timed: true}
	if session.isolatedHumanSpeechEligible(result, audioRange) {
		t.Fatal("playback-window ASR was eligible for isolated verification")
	}
}

func TestStreamingAudioVADBurstKeepsLatestAudioWithoutRejectingSession(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := &streamingAudioVAD{
		ctx:    ctx,
		frames: make(chan queuedAudioVADFrame, audioVADQueueCapacity),
	}
	frameCount := audioVADQueueCapacity + 20
	pcm := make([]byte, frameCount*audioVADFrameBytes)
	for index := 0; index < frameCount; index++ {
		binary.LittleEndian.PutUint32(pcm[index*audioVADFrameBytes:], uint32(index))
	}

	accepted, droppedFrames := stream.Enqueue(9, 0, pcm)
	if !accepted {
		t.Fatal("burst PCM was rejected")
	}
	if len(droppedFrames) != 20 {
		t.Fatalf("replaced frames=%d, want 20", len(droppedFrames))
	}
	if first, last := droppedFrames[0], droppedFrames[len(droppedFrames)-1]; first.windowID != 9 || first.audioStartMS != 0 || first.audioEndMS != 20 ||
		last.windowID != 9 || last.audioStartMS != 380 || last.audioEndMS != 400 {
		t.Fatalf("dropped audio ranges=%+v...%+v, want 0-400ms", first, last)
	}
	if got := len(stream.frames); got != audioVADQueueCapacity {
		t.Fatalf("queued frames=%d, want %d", got, audioVADQueueCapacity)
	}
	first := <-stream.frames
	if got := binary.LittleEndian.Uint32(first.pcm); got != 20 {
		t.Fatalf("first retained frame=%d, want 20", got)
	}
	var last queuedAudioVADFrame
	for len(stream.frames) > 0 {
		last = <-stream.frames
	}
	if got := binary.LittleEndian.Uint32(last.pcm); got != uint32(frameCount-1) {
		t.Fatalf("last retained frame=%d, want %d", got, frameCount-1)
	}
}

func TestHumanSpeechBackpressureOnlyAffectsOverlappingAudioRange(t *testing.T) {
	const audioEpoch = int64(18)
	windowID := dialogueVADWindowBase + 23
	session := &Session{
		Context: t.Context(), humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioEpoch: audioEpoch, audioVADAudioEpoch: audioEpoch, audioVADWindowID: windowID,
		audioVADProcessedEndMS:     6000,
		audioVADBackpressureRanges: []humanSpeechAudioRange{{StartMS: 1000, EndMS: 1100, Timed: true}},
	}
	overlapping := humanSpeechAudioRange{StartMS: 1050, EndMS: 1200, Timed: true}
	if _, reason, accepted := session.requireHumanSpeechInRange(t.Context(), audioEpoch, "overlap", overlapping, false); accepted || reason != "human_speech_detector_backpressure" {
		t.Fatalf("overlapping range = (%q, %v), want detector backpressure", reason, accepted)
	}
	later := humanSpeechAudioRange{StartMS: 4000, EndMS: 4500, Timed: true}
	if _, reason, accepted := session.requireHumanSpeechInRange(t.Context(), audioEpoch, "later", later, false); accepted || reason != "human_speech_not_confirmed" {
		t.Fatalf("later range = (%q, %v), want completed negative", reason, accepted)
	}
}

type unexpectedAudioVADControlError struct {
	value string
}

func (e *unexpectedAudioVADControlError) Error() string {
	return "unexpected Audio VAD control frame: " + e.value
}

func TestPlaybackAudioVADSpeechRequiresCurrentFreshStableResult(t *testing.T) {
	now := time.Now()
	session := &Session{audioVAD: &streamingAudioVAD{}}
	session.markPlaybackAudioWindow(3*time.Second, "正在播放")
	session.agentStateMu.Lock()
	windowID := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()
	session.audioVADWindowID = windowID
	session.audioVADLatest = audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 3, IsSpeech: true,
		SpeechProbability: 0.88, SpeechRunMS: 96, ObservedAt: now,
	}

	if observation, reason, ok := session.playbackAudioVADEvidence(now.Add(20 * time.Millisecond)); !ok ||
		!observation.IsSpeech || reason != "vad_stable_speech" {
		t.Fatalf("fresh stable speech = (%+v, %v)", observation, ok)
	}
	fields := map[string]any{}
	session.addPlaybackAudioVADLogFields(fields, now.Add(20*time.Millisecond))
	if fields["vad_evidence_reason"] != "vad_stable_speech" || fields["vad_confirmed_speech"] != true ||
		fields["vad_sequence"] != uint64(3) || fields["vad_age_ms"] != int64(20) {
		t.Fatalf("VAD log fields = %+v", fields)
	}
	session.audioVADLatest.ObservedAt = now.Add(-playbackAudioVADFreshness - time.Millisecond)
	if _, reason, ok := session.playbackAudioVADEvidence(now); ok || reason != "vad_stale_observation" {
		t.Fatalf("stale VAD observation = (%v, %q), want rejected stale evidence", ok, reason)
	}
	session.audioVADLatest = audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 4, RawIsSpeech: true, ObservedAt: now,
	}
	if _, reason, ok := session.playbackAudioVADEvidence(now); ok || reason != "vad_unstable_speech" {
		t.Fatalf("raw single-frame VAD = (%v, %q), want rejected unstable evidence", ok, reason)
	}
}

func TestHumanSpeechGateBindsStableObservationToUtterance(t *testing.T) {
	now := time.Now()
	windowID := dialogueVADWindowBase + 4
	session := &Session{
		Context: t.Context(), humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioEpoch: 7, audioVADAudioEpoch: 7, audioVADWindowID: windowID,
		audioVADConfirmed: audioVADObservation{
			WindowID: windowID, Connection: 2, Sequence: 18, IsSpeech: true,
			SpeechProbability: 0.93, SpeechRunMS: 128, ObservedAt: now,
		},
	}
	proof, reason, accepted := session.requireHumanSpeech(t.Context(), 7, "utterance-a", false)
	if !accepted || reason != "human_speech_stable" {
		t.Fatalf("stable speech = accepted %v, reason %q", accepted, reason)
	}
	evidence := &agentv1.TranscriptEvidence{Attributes: map[string]string{}}
	annotateHumanSpeechEvidence(evidence, proof)
	if evidence.Attributes[humanSpeechStatusEvidenceKey] != humanSpeechAcceptedEvidenceValue ||
		evidence.Attributes[humanSpeechAudioEpochEvidenceKey] != "7" ||
		evidence.Attributes[humanSpeechUtteranceIDEvidenceKey] != "utterance-a" ||
		evidence.Attributes[humanSpeechConnectionEvidenceKey] != "2" ||
		evidence.Attributes[humanSpeechSequenceEvidenceKey] != "18" {
		t.Fatalf("human-speech evidence = %+v", evidence.Attributes)
	}

	// A correction for the same utterance reuses the immutable decision.
	if cached, cachedReason, ok := session.requireHumanSpeech(t.Context(), 7, "utterance-a", false); !ok ||
		cachedReason != "human_speech_stable" || cached.Observation.Sequence != 18 {
		t.Fatalf("cached correction proof = (%+v, %q, %v)", cached, cachedReason, ok)
	}
	// A different utterance may not consume the same VAD result.
	if _, nextReason, ok := session.requireHumanSpeech(t.Context(), 7, "utterance-b", false); ok || nextReason != "human_speech_not_fresh" {
		t.Fatalf("reused cross-utterance proof = (%q, %v)", nextReason, ok)
	}

	session.observeAudioVAD(audioVADObservation{
		WindowID: windowID, Connection: 2, Sequence: 19, IsSpeech: true,
		SpeechProbability: 0.91, SpeechRunMS: 148, ObservedAt: time.Now(),
	})
	if proof, nextReason, ok := session.requireHumanSpeech(t.Context(), 7, "utterance-b", false); !ok ||
		nextReason != "human_speech_stable" || proof.Observation.Sequence != 19 {
		t.Fatalf("new utterance proof = (%+v, %q, %v)", proof, nextReason, ok)
	}
}

func TestHumanSpeechGateWaitsForDelayedStableObservation(t *testing.T) {
	windowID := dialogueVADWindowBase + 8
	session := &Session{
		Context: t.Context(), humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioEpoch: 9, audioVADAudioEpoch: 9, audioVADWindowID: windowID,
		audioVADConfirmed: audioVADObservation{WindowID: windowID},
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		session.observeAudioVAD(audioVADObservation{
			WindowID: windowID, Connection: 1, Sequence: 5, IsSpeech: true,
			SpeechProbability: 0.87, SpeechRunMS: 112, ObservedAt: time.Now(),
		})
	}()
	started := time.Now()
	proof, reason, accepted := session.requireHumanSpeech(t.Context(), 9, "utterance-delayed", true)
	if !accepted || reason != "human_speech_stable" || proof.Observation.Sequence != 5 {
		t.Fatalf("delayed speech = (%+v, %q, %v)", proof, reason, accepted)
	}
	if elapsed := time.Since(started); elapsed < 15*time.Millisecond || elapsed >= humanSpeechGateWait {
		t.Fatalf("bounded VAD wait = %v", elapsed)
	}
}

func TestHumanSpeechGateKeepsLastCompleteStableObservation(t *testing.T) {
	now := time.Now()
	windowID := dialogueVADWindowBase + 81
	session := &Session{
		Context: t.Context(), humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioEpoch: 9, audioVADAudioEpoch: 9, audioVADWindowID: windowID,
		audioVADLatest:    audioVADObservation{WindowID: windowID},
		audioVADConfirmed: audioVADObservation{WindowID: windowID},
	}
	stable := audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 5, IsSpeech: true,
		SpeechProbability: 0.75, SpeechRunMS: 96, ObservedAt: now,
	}
	session.observeAudioVAD(stable)
	// Some detector events retain is_speech but omit the accumulated run. Such
	// an incomplete snapshot must not overwrite the proof already latched for
	// this dialogue window.
	session.observeAudioVAD(audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 6, IsSpeech: true,
		SpeechProbability: 0.81, SpeechRunMS: 0, ObservedAt: now.Add(20 * time.Millisecond),
	})
	session.observeAudioVAD(audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 7, IsSpeech: false,
		SpeechProbability: 0.12, SilenceRunMS: 64, ObservedAt: now.Add(40 * time.Millisecond),
	})

	proof, reason, accepted := session.requireHumanSpeech(t.Context(), 9, "utterance-latched", false)
	if !accepted || reason != "human_speech_stable" {
		t.Fatalf("latched speech = accepted %v, reason %q", accepted, reason)
	}
	if proof.Observation.Sequence != stable.Sequence || proof.Observation.SpeechRunMS != stable.SpeechRunMS {
		t.Fatalf("latched proof = %+v, want sequence %d run %.0f", proof.Observation, stable.Sequence, stable.SpeechRunMS)
	}
}

func TestHumanSpeechGateBoundsMissingObservationWait(t *testing.T) {
	windowID := dialogueVADWindowBase + 9
	session := &Session{
		Context: t.Context(), humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioEpoch: 10, audioVADAudioEpoch: 10, audioVADWindowID: windowID,
		audioVADConfirmed: audioVADObservation{WindowID: windowID},
	}
	started := time.Now()
	if _, reason, accepted := session.requireHumanSpeech(t.Context(), 10, "utterance-timeout", true); accepted ||
		reason != "human_speech_connection_missing" {
		t.Fatalf("missing speech = accepted %v, reason %q", accepted, reason)
	}
	if elapsed := time.Since(started); elapsed < humanSpeechGateWait-25*time.Millisecond || elapsed > humanSpeechGateWait+250*time.Millisecond {
		t.Fatalf("missing-observation wait = %v, want about %v", elapsed, humanSpeechGateWait)
	}

	// A timeout is not cached as a permanent rejection. A late stable result
	// can still authorize a later correction for the same utterance.
	session.observeAudioVAD(audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 1, IsSpeech: true,
		SpeechProbability: 0.9, SpeechRunMS: 120, ObservedAt: time.Now(),
	})
	if _, reason, accepted := session.requireHumanSpeech(t.Context(), 10, "utterance-timeout", false); !accepted ||
		reason != "human_speech_stable" {
		t.Fatalf("late correction speech = accepted %v, reason %q", accepted, reason)
	}
}

func TestHumanSpeechGateRejectsStaleCrossEpochAndAcceptsReconnectSequenceReset(t *testing.T) {
	now := time.Now()
	windowID := dialogueVADWindowBase + 12
	session := &Session{
		Context: t.Context(), humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioEpoch: 11, audioVADAudioEpoch: 11, audioVADWindowID: windowID,
		audioVADConfirmed: audioVADObservation{
			WindowID: windowID, Connection: 3, Sequence: 20, IsSpeech: true,
			SpeechProbability: 0.9, SpeechRunMS: 120, ObservedAt: now.Add(-humanSpeechEvidenceMaxAge - time.Millisecond),
		},
	}
	if _, reason, ok := session.requireHumanSpeech(t.Context(), 11, "stale", false); ok || reason != "human_speech_stale_observation" {
		t.Fatalf("stale proof = (%q, %v)", reason, ok)
	}
	session.audioVADConfirmed.ObservedAt = now
	if _, reason, ok := session.requireHumanSpeech(t.Context(), 12, "cross-epoch", false); ok || reason != "human_speech_audio_epoch_mismatch" {
		t.Fatalf("cross-epoch proof = (%q, %v)", reason, ok)
	}
	if _, reason, ok := session.requireHumanSpeech(t.Context(), 11, "before-reconnect", false); !ok || reason != "human_speech_stable" {
		t.Fatalf("pre-reconnect proof = (%q, %v)", reason, ok)
	}

	// Disconnect invalidates the old latch. A new connection may restart its
	// server-side sequence at one and is still fresh because the connection
	// generation advanced.
	session.invalidateAudioVAD()
	if _, reason, ok := session.requireHumanSpeech(t.Context(), 11, "during-reconnect", false); ok || reason != "human_speech_detector_unavailable" {
		t.Fatalf("invalidated proof = (%q, %v)", reason, ok)
	}
	session.observeAudioVAD(audioVADObservation{
		WindowID: windowID, Connection: 4, Sequence: 1, IsSpeech: true,
		SpeechProbability: 0.92, SpeechRunMS: 130, ObservedAt: time.Now(),
	})
	if proof, reason, ok := session.requireHumanSpeech(t.Context(), 11, "after-reconnect", false); !ok ||
		reason != "human_speech_stable" || proof.Observation.Connection != 4 || proof.Observation.Sequence != 1 {
		t.Fatalf("post-reconnect proof = (%+v, %q, %v)", proof, reason, ok)
	}
}

func TestHumanSpeechGateMatchesOnlyTheCurrentASRAudioRange(t *testing.T) {
	now := time.Now()
	windowID := dialogueVADWindowBase + 19
	session := &Session{
		Context: t.Context(), humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioEpoch: 15, audioVADAudioEpoch: 15, audioVADWindowID: windowID,
	}
	session.observeAudioVAD(audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 10, IsSpeech: true,
		SpeechProbability: 0.92, SpeechRunMS: 160, AudioStartMS: 1080, AudioEndMS: 1100, ObservedAt: now,
	})
	session.observeAudioVAD(audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 20, IsSpeech: true,
		SpeechProbability: 0.89, SpeechRunMS: 180, AudioStartMS: 3080, AudioEndMS: 3100, ObservedAt: now,
	})

	first := &agentv1.ASRResult{UtteranceId: "first", Words: []*agentv1.WordTiming{{StartTimeMs: 900, EndTimeMs: 1200}}}
	proof, reason, accepted := session.requireHumanSpeechForASR(t.Context(), 15, first, false)
	if !accepted || reason != "human_speech_stable" || proof.Observation.Sequence != 10 {
		t.Fatalf("first range proof = (%+v, %q, %v)", proof, reason, accepted)
	}

	between := &agentv1.ASRResult{UtteranceId: "between", Words: []*agentv1.WordTiming{{StartTimeMs: 1700, EndTimeMs: 1900}}}
	if _, reason, accepted := session.requireHumanSpeechForASR(t.Context(), 15, between, true); accepted || reason != "human_speech_not_confirmed" {
		t.Fatalf("unmatched range = (%q, %v), want completed negative", reason, accepted)
	}

	second := &agentv1.ASRResult{UtteranceId: "second", Words: []*agentv1.WordTiming{{StartTimeMs: 2850, EndTimeMs: 3200}}}
	proof, reason, accepted = session.requireHumanSpeechForASR(t.Context(), 15, second, false)
	if !accepted || reason != "human_speech_stable" || proof.Observation.Sequence != 20 {
		t.Fatalf("second range proof = (%+v, %q, %v)", proof, reason, accepted)
	}
}

func TestHumanSpeechGateWaitsForMatchingAudioWatermark(t *testing.T) {
	windowID := dialogueVADWindowBase + 20
	session := &Session{
		Context: t.Context(), humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioEpoch: 16, audioVADAudioEpoch: 16, audioVADWindowID: windowID, audioVADProcessedEndMS: 900,
	}
	result := &agentv1.ASRResult{
		UtteranceId: "watermark", Words: []*agentv1.WordTiming{{StartTimeMs: 1000, EndTimeMs: 1500}},
	}
	go func() {
		time.Sleep(25 * time.Millisecond)
		session.observeAudioVAD(audioVADObservation{
			WindowID: windowID, Connection: 1, Sequence: 75, IsSpeech: true,
			SpeechProbability: 0.86, SpeechRunMS: 180, AudioStartMS: 1480, AudioEndMS: 1500, ObservedAt: time.Now(),
		})
	}()
	started := time.Now()
	proof, reason, accepted := session.requireHumanSpeechForASR(t.Context(), 16, result, true)
	if !accepted || reason != "human_speech_stable" || proof.Observation.Sequence != 75 {
		t.Fatalf("watermark proof = (%+v, %q, %v)", proof, reason, accepted)
	}
	if elapsed := time.Since(started); elapsed < 20*time.Millisecond || elapsed >= humanSpeechGateWait {
		t.Fatalf("watermark wait = %v", elapsed)
	}
}

func TestStableHumanSpeechObservationRenewsFollowupWindow(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 51, 60, 20, "悟空")
	startedAt := time.Now().Add(-5 * time.Second)
	observedAt := startedAt.Add(2 * time.Second)
	session.followupGateMu.Lock()
	session.followupWindow = followupWindow{
		ID: 3, Generation: 3, Config: cloneFollowupWindowConfig(session.followupLatest),
		StartedAt: startedAt, OpenUntil: startedAt.Add(12 * time.Second), ExpiresAt: startedAt.Add(60 * time.Second),
	}
	session.followupGateMu.Unlock()
	session.audioVADMu.Lock()
	session.audioVADWindowID = 9
	session.audioVADAudioEpoch = 2
	session.audioVADMu.Unlock()

	session.observeAudioVAD(audioVADObservation{
		WindowID: 9, Connection: 1, Sequence: 1, IsSpeech: true, RawIsSpeech: true,
		SpeechProbability: 0.78, SpeechRunMS: 96, ObservedAt: observedAt,
	})

	session.followupGateMu.Lock()
	got := session.followupWindow
	session.followupGateMu.Unlock()
	if !got.StartedAt.Equal(observedAt) || !got.ExpiresAt.Equal(observedAt.Add(60*time.Second)) {
		t.Fatalf("stable human speech did not renew window: %+v", got)
	}
}

func TestHumanSpeechDetectorFailureReasonsAreSeparatedFromNegativeClassification(t *testing.T) {
	for _, reason := range []string{
		"human_speech_vad_unavailable", "human_speech_detector_unavailable",
		"human_speech_detector_unresponsive", "human_speech_detector_lagging",
		"human_speech_detector_backpressure",
	} {
		if !humanSpeechDetectorInfrastructureFailure(reason) {
			t.Fatalf("%q should be an infrastructure failure", reason)
		}
	}
	if humanSpeechDetectorInfrastructureFailure("human_speech_not_confirmed") {
		t.Fatal("a completed negative classification must not be reported as infrastructure failure")
	}
}

func TestHumanSpeechInfrastructureFallbackRequiresAcceptedNonemptyFinal(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: t.Context(), ID: "human-speech-fallback", server: server,
		humanSpeechGateEnabled: true, humanSpeechDecisions: make(map[string]humanSpeechDecision),
	}
	result := &agentv1.ASRResult{
		Type: "utterance_committed", Text: "请继续回答", Revision: 3,
		UtteranceId: "fallback-1", ShouldSubmit: true, QualityStatus: "ACCEPTED",
	}
	if !session.cacheHumanSpeechInfrastructureFallback(7, result, "human_speech_detector_backpressure") {
		t.Fatal("accepted ASR final was not preserved during detector backpressure")
	}
	evidence := &agentv1.TranscriptEvidence{Attributes: map[string]string{"transcript_quality_status": "ACCEPTED"}}
	session.annotateCachedHumanSpeechEvidence(evidence, 7, "fallback-1")
	if got := evidence.GetAttributes()[humanSpeechSourceEvidenceKey]; got != humanSpeechASRFallbackSourceValue {
		t.Fatalf("fallback evidence source=%q", got)
	}
	if got := evidence.GetAttributes()[humanSpeechFallbackReasonEvidenceKey]; got != "human_speech_detector_backpressure" {
		t.Fatalf("fallback evidence reason=%q", got)
	}

	result.Text = ""
	if session.cacheHumanSpeechInfrastructureFallback(7, result, "human_speech_detector_backpressure") {
		t.Fatal("empty transcript used infrastructure fallback")
	}
	result.Text = "请继续回答"
	result.QualityStatus = "REJECTED"
	if session.cacheHumanSpeechInfrastructureFallback(7, result, "human_speech_detector_backpressure") {
		t.Fatal("quality-rejected transcript used infrastructure fallback")
	}
	result.QualityStatus = "ACCEPTED"
	if session.cacheHumanSpeechInfrastructureFallback(7, result, "human_speech_not_confirmed") {
		t.Fatal("a real vad_not_speech decision used infrastructure fallback")
	}
}
