package httpapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/robot"
)

func playbackVoiceprintBypass(payload *robot.TokenPayload) { payload.DisableVoiceprint = true }

func TestLocalVADAndASRDoNotStopPlaybackWhenEasyTurnV2OwnsInterruption(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"urgent_playback_stop":true,"media_websocket":true}`))
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t, playbackVoiceprintBypass),
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	cancelled := make(chan capturedAgentCancel, 1)
	session.agentMu.Lock()
	session.agent = &pcmBargeInVoiceSession{cancelled: cancelled}
	session.agentMu.Unlock()
	session.agentStateMu.Lock()
	session.agentRunID = "run-old"
	session.agentGeneration = 7
	session.playbackGeneration = 11
	session.playbackGenerationSeen = 11
	session.setAudioVAD(closedTestAudioVAD())
	session.agentStateMu.Unlock()
	session.markPlaybackAudioWindow(30*time.Second, "正在播放")
	stale := &agentv1.ASRResult{
		Type: "identity_final", Text: "上一句", Revision: 1,
		IdentityEvidenceMode: "voiceprint_bypass", QualityStatus: "ACCEPTED",
		ObservedUnixMs: time.Now().UnixMilli(),
	}
	session.maybeInterruptPlaybackOnEarlyBargeIn(stale, stale.GetText())
	triggerStablePlaybackVAD(session, 0.91)
	session.agentStateMu.Lock()
	if session.playbackLocalInterruptPending || session.playbackGeneration != 11 {
		session.agentStateMu.Unlock()
		t.Fatal("stable VAD interrupted before realtime transcript content")
	}
	session.agentStateMu.Unlock()

	filler := &agentv1.ASRResult{
		Type: "transcript_partial", Text: "嗯", Revision: 1,
		QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
	}
	session.maybeInterruptPlaybackOnEarlyBargeIn(filler, filler.GetText())
	filler.Text = "嗯嗯"
	filler.Revision = 2
	session.maybeInterruptPlaybackOnEarlyBargeIn(filler, filler.GetText())
	filler.Text = "嗯嗯啊"
	filler.Revision = 3
	session.maybeInterruptPlaybackOnEarlyBargeIn(filler, filler.GetText())
	session.agentStateMu.Lock()
	if session.playbackLocalInterruptPending || session.playbackGeneration != 11 {
		session.agentStateMu.Unlock()
		t.Fatal("filler-only realtime transcript interrupted playback")
	}
	session.agentStateMu.Unlock()

	fragment := &agentv1.ASRResult{
		Type: "transcript_partial", Text: "恩", Revision: 4,
		QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
	}
	session.maybeInterruptPlaybackOnEarlyBargeIn(fragment, fragment.GetText())
	session.agentStateMu.Lock()
	if session.playbackLocalInterruptPending || session.playbackGeneration != 11 {
		session.agentStateMu.Unlock()
		t.Fatal("unknown one-character realtime transcript interrupted playback")
	}
	session.agentStateMu.Unlock()

	meaningful := &agentv1.ASRResult{
		Type: "transcript_partial", Text: "恩我想问一下", Revision: 5,
		QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
	}
	session.maybeInterruptPlaybackOnEarlyBargeIn(meaningful, meaningful.GetText())
	session.agentStateMu.Lock()
	interrupted := session.playbackLocalInterruptPending || session.playbackGeneration != 11
	session.agentStateMu.Unlock()
	if interrupted {
		t.Fatal("local VAD/ASR stopped playback while Easy-Turn V2 is configured")
	}
	select {
	case request := <-cancelled:
		t.Fatalf("local VAD/ASR unexpectedly cancelled Agent run: %+v", request)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestDistanceAndASRDoNotInterruptWithoutStableVAD(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(`{"scene":"main","urgent_playback_stop":true,"urgent_playback_duck":true}`))
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t, playbackVoiceprintBypass),
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	session.agentStateMu.Lock()
	session.playbackGeneration = 8
	session.playbackGenerationSeen = 8
	session.setAudioVAD(closedTestAudioVAD())
	session.agentStateMu.Unlock()
	session.markPlaybackAudioWindow(30*time.Second, "正在播放")
	nearPCM := constantPCM16(1600, 8192)
	session.recordAcceptedAudio("pcm16", len(nearPCM), nearPCM, true)
	partial := &agentv1.ASRResult{
		Type: "transcript_partial", Text: "等一下", Revision: 1,
		QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
	}
	session.maybeInterruptPlaybackOnEarlyBargeIn(partial, partial.GetText())
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.playbackLocalInterruptPending || session.playbackGeneration != 8 {
		t.Fatal("distance or ASR changed playback without stable VAD")
	}
}

func TestStableVADInterruptsAtEveryDistance(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","urgent_playback_stop":true}`))
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t, playbackVoiceprintBypass),
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	for index, amplitude := range []int16{8192, 2048, 512} {
		session := srv.latestSession("tenant_dev", "device_dev")
		session.agentStateMu.Lock()
		session.playbackGeneration = uint64(21 + index*2)
		session.playbackGenerationSeen = session.playbackGeneration
		session.playbackLocalInterruptPending = false
		session.playbackEarlySilenced = false
		session.setAudioVAD(closedTestAudioVAD())
		session.agentStateMu.Unlock()
		session.markPlaybackAudioWindow(30*time.Second, "正在播放")
		primePlaybackDistance(session, amplitude)
		triggerStablePlaybackVAD(session, 0.91)
		partial := &agentv1.ASRResult{
			Type: "transcript_partial", Text: "我想问一下", Revision: 1,
			QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
		}
		session.maybeInterruptPlaybackOnEarlyBargeIn(partial, partial.GetText())
		stop := client.readJSON(t)
		if stop["data"].(map[string]any)["intent"] != "STOP" {
			t.Fatalf("distance amplitude %d did not stop: %+v", amplitude, stop)
		}
	}
}

func TestStableVADConsumesFreshUtteranceBoundASRPartial(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","urgent_playback_stop":true}`))
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t, playbackVoiceprintBypass),
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	cancelled := make(chan capturedAgentCancel, 1)
	session.agentMu.Lock()
	session.agent = &pcmBargeInVoiceSession{cancelled: cancelled}
	session.agentMu.Unlock()
	session.agentStateMu.Lock()
	session.agentRunID = "run-staggered-vad"
	session.agentGeneration = 17
	session.playbackGeneration = 41
	session.playbackGenerationSeen = 41
	session.setAudioVAD(closedTestAudioVAD())
	session.agentStateMu.Unlock()
	session.markPlaybackAudioWindow(30*time.Second, "正在播放")
	primeMidPlaybackDistance(session)

	partial := &agentv1.ASRResult{
		Type: "transcript_partial", UtteranceId: "utterance-staggered-vad", Text: "停一下", Revision: 1,
		QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
	}
	session.maybeInterruptPlaybackOnEarlyBargeIn(partial, partial.GetText())
	session.agentStateMu.Lock()
	if session.playbackLocalInterruptPending || session.playbackGeneration != 41 {
		session.agentStateMu.Unlock()
		t.Fatal("ASR partial interrupted before stable VAD evidence")
	}
	windowID := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()
	session.audioVADMu.Lock()
	session.audioVADWindowID = windowID
	session.audioVADMu.Unlock()
	session.observeAudioVAD(audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 1,
		IsSpeech: true, RawIsSpeech: true, SpeechProbability: 0.91,
		SpeechRunMS: 128, ObservedAt: time.Now(),
	})
	stop := client.readJSON(t)
	data := stop["data"].(map[string]any)
	if data["intent"] != "STOP" || data["reason_code"] != playbackPCMNearBargeInReason {
		t.Fatalf("fresh pre-VAD ASR evidence did not send direct STOP: %+v", stop)
	}
	select {
	case request := <-cancelled:
		if request.runID != "run-staggered-vad" || request.generation != 17 {
			t.Fatalf("staggered VAD cancellation = %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("staggered VAD evidence did not cancel the interrupted Agent run")
	}
}

func TestEasyTurnV2IgnoresLocalPreVADTranscriptContent(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","urgent_playback_stop":true}`))
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t),
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	// The fixture already disables voiceprint by policy. Do not mutate the
	// immutable connection flag while initial runtime config is reading it.
	if session.voiceprintEnabledForSession() {
		t.Fatal("fixture must not filter transcripts by voiceprint")
	}
	session.agentStateMu.Lock()
	session.playbackGeneration = 51
	session.playbackGenerationSeen = 51
	session.setAudioVAD(closedTestAudioVAD())
	session.agentStateMu.Unlock()
	session.markPlaybackAudioWindow(30*time.Second, "正在播放")

	meaningful := &agentv1.ASRResult{
		Type: "transcript_partial", UtteranceId: "utterance-old", Text: "我想问", Revision: 1,
		QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
	}
	session.maybeInterruptPlaybackOnEarlyBargeIn(meaningful, meaningful.GetText())
	filler := &agentv1.ASRResult{
		Type: "transcript_partial", UtteranceId: "utterance-new", Text: "嗯", Revision: 1,
		QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
	}
	session.maybeInterruptPlaybackOnEarlyBargeIn(filler, filler.GetText())
	triggerStablePlaybackVAD(session, 0.91)

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.playbackLocalInterruptPending || session.playbackGeneration != 51 {
		t.Fatal("local pre-VAD transcript content interrupted Easy-Turn V2 playback")
	}
}

func TestConfiguredLocalVADBlocksMidFieldFinalStopForMovementFalsePositive(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","urgent_playback_stop":true}`))
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t),
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	session.agentStateMu.Lock()
	session.playbackGeneration = 26
	session.playbackGenerationSeen = 26
	session.setAudioVAD(closedTestAudioVAD())
	session.agentStateMu.Unlock()
	session.markPlaybackAudioWindow(30*time.Second, "正在播放")
	primeMidPlaybackDistance(session)
	session.agentStateMu.Lock()
	windowID := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()
	session.audioVADMu.Lock()
	session.audioVADWindowID = windowID
	session.audioVADLatest = audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 1,
		SpeechProbability: 0.018, SilenceRunMS: 7936, ObservedAt: time.Now(),
	}
	session.audioVADMu.Unlock()
	final := asrCommitted("停一下", 1, true)
	final.GetAsr().DecisionReason = "voiceprint_not_configured"
	final.GetAsr().IdentityEvidenceMode = "voiceprint_bypass"

	session.handleAgentAudioEvent(final)

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.playbackGeneration != 26 || session.playbackLocalInterruptPending || session.playbackEarlySilenced {
		t.Fatal("mid-field final ASR bypassed the configured local is_speech supplement")
	}
}

func TestStableLocalVADAndASRSendDirectStop(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","urgent_playback_stop":true}`))
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t),
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	cancelled := make(chan capturedAgentCancel, 1)
	session.agentMu.Lock()
	session.agent = &pcmBargeInVoiceSession{cancelled: cancelled}
	session.agentMu.Unlock()
	session.agentStateMu.Lock()
	session.agentRunID = "run-owner-vad"
	session.agentGeneration = 9
	session.playbackGeneration = 31
	session.playbackGenerationSeen = 31
	session.setAudioVAD(closedTestAudioVAD())
	session.agentStateMu.Unlock()
	session.markPlaybackAudioWindow(30*time.Second, "正在播放")
	primeNearPlaybackDistance(session)
	triggerStablePlaybackVAD(session, 0.91)

	owner := &agentv1.ASRResult{
		Type: "identity_evidence", Text: "停一下", Revision: 1, Identity: "OWNER_CONFIRMED",
		QualityStatus: "ACCEPTED", VoiceprintScore: 0.81, OwnerScore: 0.81,
		EffectiveThreshold: 0.35, ObservedUnixMs: time.Now().UnixMilli(),
	}
	session.maybeInterruptPlaybackOnEarlyBargeIn(owner, owner.GetText())
	stop := client.readJSON(t)
	data := stop["data"].(map[string]any)
	if data["intent"] != "STOP" || data["reason_code"] != playbackPCMNearBargeInReason {
		t.Fatalf("confirmed speech did not send a direct STOP: %+v", stop)
	}
	select {
	case request := <-cancelled:
		if request.runID != "run-owner-vad" || request.generation != 9 || request.reason != playbackPCMNearAgentCancelReason {
			t.Fatalf("owner-confirmed cancellation = %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("owner-confirmed direct STOP did not cancel the old Agent run")
	}
}

func primeStablePlaybackVAD(session *Session) {
	session.agentStateMu.Lock()
	windowID := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()
	session.audioVADMu.Lock()
	session.audioVADWindowID = windowID
	session.audioVADLatest = audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: 1,
		IsSpeech: true, RawIsSpeech: true, SpeechProbability: 0.91,
		SpeechRunMS: 128, ObservedAt: time.Now(),
	}
	session.audioVADMu.Unlock()
}

func triggerStablePlaybackVAD(session *Session, probability float64) {
	session.agentStateMu.Lock()
	windowID := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()
	session.audioVADMu.Lock()
	session.audioVADWindowID = windowID
	session.audioVADMu.Unlock()
	session.observeAudioVAD(audioVADObservation{
		WindowID: windowID, Connection: 1, Sequence: uint64(time.Now().UnixNano()),
		IsSpeech: true, RawIsSpeech: true, SpeechProbability: probability,
		SpeechRunMS: 128, AudioStartMS: 0, AudioEndMS: 128, ObservedAt: time.Now(),
	})
}

func closedTestAudioVAD() *streamingAudioVAD {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	close(done)
	return &streamingAudioVAD{ctx: ctx, cancel: cancel, done: done}
}

func TestLocalPlaybackInterruptUsesUrgentControlBeforePCMStreamCleanup(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"urgent_playback_stop":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	client := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	connected := client.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	tts := &agentv1.TtsText{DeliveryId: "delivery-urgent-stop", PlaybackGeneration: 0}
	session.agentStateMu.Lock()
	session.activePCMStream = &activePCMStream{
		pendingPCMStreamCancel: pendingPCMStreamCancel{
			streamID: "stream-urgent-stop", deliveryID: tts.GetDeliveryId(),
		},
		done:                make(chan struct{}),
		cancellationStarted: make(chan struct{}),
		tts:                 tts,
	}
	session.agentStateMu.Unlock()
	session.markPlaybackAudioWindow(30*time.Second, "正在播放")

	go session.interruptRobotPlayback("", "pcm_near_field")

	stop := client.readJSON(t)
	expectAction(t, stop, "playback_interrupt")
	data := stop["data"].(map[string]any)
	if data["intent"] != "STOP" || data["reason_code"] != "pcm_near_field" ||
		data["playback_generation"] != float64(2) {
		t.Fatalf("unexpected urgent stop: %+v", stop)
	}
	cancel := media.readJSON(t)
	expectAction(t, cancel, "pcm_stream")
	if cancel["event"] != "cancel" || cancel["stream_id"] != "stream-urgent-stop" {
		t.Fatalf("unexpected PCM cleanup: %+v", cancel)
	}
}

func TestLocalPlaybackInterruptSendsOfficialStopToolOnly(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.setMCPCatalog(map[string]MCPTool{
		"ls.playback_control": {Name: "ls.playback_control"},
	}, time.Now())
	session.markPlaybackAudioWindow(30*time.Second, "我正在播报一段很长的故事。")
	go session.interruptRobotPlayback("不想听了", "local_barge_in_test")

	_ = client.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		message := client.readJSON(t)
		if message["action"] == "result" {
			t.Fatalf("standard playback STOP must not also send an IAT interrupt: %+v", message)
		}
		if message["action"] != "mcp" {
			continue
		}
		data := message["data"].(map[string]any)
		switch data["method"] {
		case "initialize":
			client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, data["id"]))
		case "tools/list":
			client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"ls.playback_control"}]}}`, data["id"]))
		case "tools/call":
			params := data["params"].(map[string]any)
			if params["name"] != "ls.playback_control" || params["arguments"].(map[string]any)["intent"] != "STOP" {
				t.Fatalf("expected playback STOP call, got %+v", data)
			}
			srv.tts.mu.RLock()
			stored := len(srv.tts.objects)
			srv.tts.mu.RUnlock()
			if stored != 0 {
				t.Fatalf("standard playback STOP must not enqueue synthetic silence, stored %d TTS objects", stored)
			}
			client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":"执行成功","tool":"ls.playback_control"}}`, data["id"]))
			return
		}
	}
}
