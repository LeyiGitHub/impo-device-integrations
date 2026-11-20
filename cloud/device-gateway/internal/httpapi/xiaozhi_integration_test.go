package httpapi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentbridge"
	"device-gateway/internal/audio"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
	"google.golang.org/protobuf/proto"
)

func TestXiaozhiWebSocketRejectsUntrustedDeviceBinding(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodGet, "/xiaozhi/v1/ws", nil)
	request.Header.Set("Authorization", "Bearer "+issueTokenForTest(t))
	request.Header.Set("Device-Id", "attacker-controlled-device")
	request.Header.Set("Protocol-Version", "1")
	response := httptest.NewRecorder()

	srv.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "invalid_device_binding" {
		t.Fatalf("unexpected response: %+v", body)
	}
}

func TestXiaozhiHelloAndOpusUplink(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	client.writeText(t, `{
		"type":"hello",
		"version":1,
		"features":{"mcp":false},
		"transport":"websocket",
		"audio_params":{"format":"opus","sample_rate":16000,"channels":1,"frame_duration":60}
	}`)
	hello := client.readJSON(t)
	if hello["type"] != "hello" || hello["transport"] != "websocket" {
		t.Fatalf("unexpected hello: %+v", hello)
	}
	audioParams, ok := hello["audio_params"].(map[string]any)
	if !ok || audioParams["format"] != "opus" || audioParams["sample_rate"] != float64(24000) {
		t.Fatalf("unexpected output audio params: %+v", hello["audio_params"])
	}
	session := srv.latestActiveSession()
	if session == nil || session.protocol != sessionProtocolXiaozhi || session.RobotDeviceID != "robot_dev" {
		t.Fatalf("unexpected trusted session: %+v", session)
	}

	client.writeText(t, `{"type":"listen","state":"start","mode":"manual"}`)
	pcm := make([]byte, robot.XiaozhiInputSampleRate*2*robot.XiaozhiFrameDurationMS/1000)
	for index := 0; index < len(pcm)/2; index++ {
		binary.LittleEndian.PutUint16(pcm[index*2:], uint16(int16((index%40-20)*100)))
	}
	packets, err := audio.EncodeOpusPCM(pcm, robot.XiaozhiInputSampleRate, 1, robot.XiaozhiFrameDurationMS)
	if err != nil {
		t.Fatal(err)
	}
	client.writeBinary(t, packets[0])
	eventually(t, func() bool { return srv.audioFramesSeen.Load() == 1 })
}

func TestXiaozhiListenStartPreservesOnlyActiveContinuousTurn(t *testing.T) {
	t.Run("continuous active turn", func(t *testing.T) {
		server := NewServer(testConfig(), observability.New(io.Discard))
		defer server.Close()
		plan := testTTSPlan("xiaozhi-listen-restart", "delivery-pending", 17)
		session := &Session{
			Context:                      context.Background(),
			ID:                           "session-xiaozhi-listen-restart",
			server:                       server,
			protocol:                     sessionProtocolXiaozhi,
			interactionKnown:             true,
			interactionContinuous:        true,
			interactionRuntimeConfigured: true,
			audioEpoch:                   8,
			audioStarted:                 true,
			agentTurnID:                  "turn-active",
			agentRunID:                   plan.GetExecution().GetRunId(),
			agentGeneration:              4,
			playbackGeneration:           17,
			playbackGenerationSeen:       17,
			xiaozhiTTSOpen:               true,
			xiaozhiTTSRunID:              plan.GetExecution().GetRunId(),
			xiaozhiTTSPlaybackGeneration: 17,
			xiaozhiTTSNextPacketAt:       time.Now().Add(time.Second),
			xiaozhiTTSDrainUntil:         time.Now().Add(2 * time.Second),
			deliveredTTS:                 map[string]struct{}{},
			pendingTTS: map[string]*pendingTTSAudio{
				plan.GetDeliveryId(): {plan: plan},
			},
		}
		generationChanged := session.playbackGenerationChangeSignal()

		session.handleXiaozhiListen(robot.XiaozhiMessage{State: "start", Mode: "manual"})

		session.agentStateMu.Lock()
		if session.agentTurnID != "turn-active" ||
			session.agentRunID != plan.GetExecution().GetRunId() ||
			session.agentGeneration != 4 {
			t.Fatalf("active turn was reset: turn=%q run=%q generation=%d",
				session.agentTurnID, session.agentRunID, session.agentGeneration)
		}
		if session.playbackGeneration != 17 || session.playbackGenerationSeen != 17 {
			t.Fatalf("playback generation changed: current=%d seen=%d",
				session.playbackGeneration, session.playbackGenerationSeen)
		}
		if session.xiaozhiTTSOpen || session.xiaozhiTTSRunID != "" ||
			session.xiaozhiTTSPlaybackGeneration != 0 ||
			!session.xiaozhiTTSNextPacketAt.IsZero() || !session.xiaozhiTTSDrainUntil.IsZero() {
			t.Fatalf("stale Xiaozhi TTS session was preserved: open=%v run=%q generation=%d next=%v drain=%v",
				session.xiaozhiTTSOpen, session.xiaozhiTTSRunID,
				session.xiaozhiTTSPlaybackGeneration, session.xiaozhiTTSNextPacketAt,
				session.xiaozhiTTSDrainUntil)
		}
		if pending := session.pendingTTS[plan.GetDeliveryId()]; pending == nil || pending.plan != plan {
			t.Fatalf("pending TTS was cleared or replaced: %+v", pending)
		}
		if session.audioEpoch != 9 || !session.captureActive || !session.audioAwaiting || session.audioStarted {
			t.Fatalf("capture state = epoch %d active %v awaiting %v started %v",
				session.audioEpoch, session.captureActive, session.audioAwaiting, session.audioStarted)
		}
		session.agentStateMu.Unlock()
		select {
		case <-generationChanged:
			t.Fatal("continuous listen restart invalidated the playback generation")
		default:
		}
	})

	t.Run("non-continuous turn", func(t *testing.T) {
		server := NewServer(testConfig(), observability.New(io.Discard))
		defer server.Close()
		plan := testTTSPlan("xiaozhi-listen-reset", "delivery-old", 9)
		session := &Session{
			Context:                      context.Background(),
			ID:                           "session-xiaozhi-listen-reset",
			server:                       server,
			protocol:                     sessionProtocolXiaozhi,
			interactionKnown:             true,
			interactionContinuous:        false,
			interactionRuntimeConfigured: true,
			audioEpoch:                   3,
			agentTurnID:                  "turn-old",
			agentRunID:                   plan.GetExecution().GetRunId(),
			agentGeneration:              2,
			playbackGeneration:           9,
			playbackGenerationSeen:       9,
			deliveredTTS:                 map[string]struct{}{},
			pendingTTS: map[string]*pendingTTSAudio{
				plan.GetDeliveryId(): {plan: plan},
			},
		}

		session.handleXiaozhiListen(robot.XiaozhiMessage{State: "start", Mode: "manual"})

		session.agentStateMu.Lock()
		defer session.agentStateMu.Unlock()
		if session.agentTurnID != "" || session.agentRunID != "" || session.agentGeneration != 0 {
			t.Fatalf("non-continuous turn was preserved: turn=%q run=%q generation=%d",
				session.agentTurnID, session.agentRunID, session.agentGeneration)
		}
		if session.playbackGeneration != 0 || session.playbackGenerationSeen != 0 {
			t.Fatalf("non-continuous playback generation was preserved: current=%d seen=%d",
				session.playbackGeneration, session.playbackGenerationSeen)
		}
		if len(session.pendingTTS) != 0 {
			t.Fatalf("non-continuous pending TTS was preserved: %d", len(session.pendingTTS))
		}
		if session.audioEpoch != 4 || !session.captureActive || !session.audioAwaiting || session.audioStarted {
			t.Fatalf("capture state = epoch %d active %v awaiting %v started %v",
				session.audioEpoch, session.captureActive, session.audioAwaiting, session.audioStarted)
		}
	})

	t.Run("interrupted continuous turn", func(t *testing.T) {
		server := NewServer(testConfig(), observability.New(io.Discard))
		defer server.Close()
		plan := testTTSPlan("xiaozhi-listen-interrupted", "delivery-interrupted", 21)
		runID := plan.GetExecution().GetRunId()
		session := &Session{
			Context:                      context.Background(),
			ID:                           "session-xiaozhi-listen-interrupted",
			server:                       server,
			protocol:                     sessionProtocolXiaozhi,
			interactionKnown:             true,
			interactionContinuous:        true,
			interactionRuntimeConfigured: true,
			audioEpoch:                   12,
			agentTurnID:                  "turn-interrupted",
			agentRunID:                   runID,
			agentGeneration:              5,
			playbackGeneration:           21,
			playbackGenerationSeen:       21,
			playbackInterruptedRunID:     runID,
			deliveredTTS:                 map[string]struct{}{},
			pendingTTS: map[string]*pendingTTSAudio{
				plan.GetDeliveryId(): {plan: plan},
			},
		}

		session.handleXiaozhiListen(robot.XiaozhiMessage{State: "start", Mode: "manual"})

		session.agentStateMu.Lock()
		defer session.agentStateMu.Unlock()
		if session.agentTurnID != "" || session.agentRunID != "" || session.agentGeneration != 0 {
			t.Fatalf("interrupted continuous turn was preserved: turn=%q run=%q generation=%d",
				session.agentTurnID, session.agentRunID, session.agentGeneration)
		}
		if session.playbackInterruptedRunID != "" || len(session.pendingTTS) != 0 {
			t.Fatalf("interrupted delivery state was preserved: run=%q pending=%d",
				session.playbackInterruptedRunID, len(session.pendingTTS))
		}
		if session.audioEpoch != 13 || !session.captureActive || !session.audioAwaiting || session.audioStarted {
			t.Fatalf("capture state = epoch %d active %v awaiting %v started %v",
				session.audioEpoch, session.captureActive, session.audioAwaiting, session.audioStarted)
		}
	})
}

func TestXiaozhiHeartbeatIncludesApplicationDataFrame(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketPingInterval = 20 * time.Millisecond
	cfg.WebSocketPongTimeout = 100 * time.Millisecond
	_, httpServer := newTestHTTPServerWithConfig(t, cfg)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	hello := completeXiaozhiHello(t, client, false)

	for {
		opcode, payload := client.readFrame(t)
		switch opcode {
		case 9:
			client.writeFrame(t, 10, payload)
		case 1:
			var frame map[string]any
			if err := json.Unmarshal(payload, &frame); err != nil {
				t.Fatal(err)
			}
			if frame["type"] != "ping" {
				t.Fatalf("unexpected heartbeat data frame: %+v", frame)
			}
			if frame["session_id"] != hello["session_id"] {
				t.Fatalf("heartbeat session=%v, want %v", frame["session_id"], hello["session_id"])
			}
			return
		default:
			t.Fatalf("unexpected heartbeat opcode=%d payload=%v", opcode, payload)
		}
	}
}

func TestXiaozhiMCPUsesJSONRPCEnvelope(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	completeXiaozhiHello(t, client, false)

	if _, err := srv.DispatchMCPCommand("command-xiaozhi", "tools/call", map[string]any{
		"name": "audio_speaker_set_volume", "arguments": map[string]any{"volume": 30},
	}); err != nil {
		t.Fatal(err)
	}
	frame := client.readJSON(t)
	if frame["type"] != "mcp" {
		t.Fatalf("unexpected MCP frame: %+v", frame)
	}
	payload, ok := frame["payload"].(map[string]any)
	if !ok || payload["jsonrpc"] != "2.0" || payload["id"] != "command-xiaozhi" || payload["method"] != "tools/call" {
		t.Fatalf("unexpected MCP payload: %+v", frame["payload"])
	}
	client.writeText(t, `{"type":"mcp","payload":{"jsonrpc":"2.0","id":"command-xiaozhi","result":{"tool":"audio_speaker_set_volume","content":"ok"}}}`)
	eventually(t, func() bool {
		command, ok := srv.commands.Get("tenant_dev", "command-xiaozhi")
		return ok && command.Terminal()
	})
}

func TestXiaozhiVoiceTurnDoesNotWaitForMissingMCPCatalog(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.DialTimeout = 2 * time.Second
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	runtime := &xiaozhiVoiceTestRuntime{opened: make(chan struct{}), session: voice}
	srv.agent = runtime

	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	select {
	case <-runtime.opened:
	case <-time.After(time.Second):
		t.Fatal("Agent Runtime stream was not attached")
	}
	completeXiaozhiHello(t, client, true)

	initial := client.readJSON(t)
	initialPayload, ok := initial["payload"].(map[string]any)
	if !ok || initial["type"] != "mcp" || initialPayload["method"] != "initialize" {
		t.Fatalf("unexpected initial MCP prewarm: %+v", initial)
	}
	client.writeText(t, fmt.Sprintf(
		`{"type":"mcp","payload":{"jsonrpc":"2.0","id":%q,"error":{"code":-32000,"message":"catalog unavailable"}}}`,
		initialPayload["id"],
	))

	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("Xiaozhi session not registered")
	}
	eventually(t, func() bool { return !session.mcpCatalogRefreshInFlight.Load() })

	startedAt := time.Now()
	session.handleAgentAudioEvent(asrCommitted("讲个笑话", 1, true))
	if elapsed := time.Since(startedAt); elapsed >= 500*time.Millisecond {
		t.Fatalf("voice turn waited %s for the missing MCP catalog", elapsed)
	}
	select {
	case turnID := <-voice.voiceTurnStarted:
		if turnID == "" {
			t.Fatal("voice turn started without an id")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("voice turn did not start while MCP catalog refreshed in background")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "讲个笑话" || !revision.GetIsFinal() {
			t.Fatalf("unexpected input revision: %+v", revision)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("final transcript was not submitted immediately")
	}
	if attributes := session.agentTurnAttributes(context.Background()); attributes["mcp_catalog_version"] != "" {
		t.Fatalf("missing catalog was incorrectly attached to the turn: %+v", attributes)
	}

	var refresh map[string]any
	for attempts := 0; attempts < 3; attempts++ {
		frame := client.readJSON(t)
		payload, _ := frame["payload"].(map[string]any)
		if frame["type"] == "mcp" && payload["method"] == "initialize" {
			refresh = frame
			break
		}
	}
	if refresh == nil {
		t.Fatal("missing MCP catalog was not refreshed in the background")
	}
}

func TestXiaozhiAbortInvalidatesQueuedAndLatePlayback(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		stopped:  make(chan string, 1),
		cancels:  make(chan string, 1),
		playback: make(chan *agentv1.Playback, 1),
	}
	oldPlan := testTTSPlan("xiaozhi-abort", "delivery-old", 73)
	session := &Session{
		Context:                context.Background(),
		ID:                     "session-xiaozhi-abort-test",
		server:                 server,
		agent:                  voice,
		protocol:               sessionProtocolXiaozhi,
		audioEpoch:             1,
		audioAwaiting:          true,
		audioStarted:           true,
		captureActive:          true,
		agentTurnID:            "turn-xiaozhi-abort",
		agentRunID:             oldPlan.GetExecution().GetRunId(),
		agentGeneration:        1,
		playbackGeneration:     73,
		playbackGenerationSeen: 73,
		deliveredTTS:           map[string]struct{}{},
		pendingTTS: map[string]*pendingTTSAudio{
			oldPlan.GetDeliveryId(): {plan: oldPlan},
		},
	}
	generationChanged := session.playbackGenerationChangeSignal()

	session.handleXiaozhiAbort("")

	select {
	case <-generationChanged:
	case <-time.After(time.Second):
		t.Fatal("Xiaozhi abort did not wake the in-flight playback worker")
	}
	select {
	case reason := <-voice.stopped:
		if reason != "DEVICE_CANCELLED" {
			t.Fatalf("stop reason=%q, want DEVICE_CANCELLED", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("Xiaozhi abort did not stop audio capture")
	}
	select {
	case reason := <-voice.cancels:
		if reason != "DEVICE_CANCELLED" {
			t.Fatalf("cancel reason=%q, want DEVICE_CANCELLED", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("Xiaozhi abort did not cancel the active Agent run")
	}
	select {
	case playback := <-voice.playback:
		if playback.GetState() != agentv1.PlaybackState_PLAYBACK_CANCELLED ||
			playback.GetReasonCode() != "DEVICE_CANCELLED" {
			t.Fatalf("playback feedback=%+v, want DEVICE_CANCELLED cancellation", playback)
		}
	case <-time.After(time.Second):
		t.Fatal("Xiaozhi abort did not cancel queued playback")
	}

	session.agentStateMu.Lock()
	if session.playbackGeneration != 74 {
		t.Fatalf("playback generation=%d, want 74", session.playbackGeneration)
	}
	if session.playbackInterruptedRunID != oldPlan.GetExecution().GetRunId() {
		t.Fatalf("interrupted run=%q, want %q",
			session.playbackInterruptedRunID, oldPlan.GetExecution().GetRunId())
	}
	if len(session.pendingTTS) != 0 {
		t.Fatalf("pending TTS was not cleared: %d", len(session.pendingTTS))
	}
	session.agentStateMu.Unlock()

	latePlan := testTTSPlan("xiaozhi-abort", "delivery-late", 73)
	session.recordAgentTTSPlan(latePlan)
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if len(session.pendingTTS) != 0 {
		t.Fatalf("late playback from interrupted run was queued: %d", len(session.pendingTTS))
	}
}

type xiaozhiVoiceTestRuntime struct {
	opened  chan struct{}
	session agentbridge.Session
}

func (r *xiaozhiVoiceTestRuntime) Open(context.Context, agentbridge.Scope, agentbridge.Callbacks) (agentbridge.Session, error) {
	close(r.opened)
	return r.session, nil
}

func (*xiaozhiVoiceTestRuntime) Close() error { return nil }

func TestXiaozhiTTSUsesOpusBinaryFrames(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	completeXiaozhiHello(t, client, false)
	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("Xiaozhi session not registered")
	}
	pcm := make([]byte, robot.XiaozhiOutputSampleRate*2*robot.XiaozhiFrameDurationMS/1000)
	tts := &agentv1.TtsText{
		Text: "你好，小智。", DeliveryId: "delivery-xiaozhi",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, FinalSentence: true,
	}
	if duration := session.deliverAgentTTS(tts, pcm, robot.XiaozhiOutputSampleRate, 1, ""); duration < 50*time.Millisecond || duration > 60*time.Millisecond {
		t.Fatalf("duration = %s, want about 60ms", duration)
	}
	if start := client.readJSON(t); start["type"] != "tts" || start["state"] != "start" {
		t.Fatalf("unexpected TTS start: %+v", start)
	}
	if sentence := client.readJSON(t); sentence["state"] != "sentence_start" || sentence["text"] != "你好，小智。" {
		t.Fatalf("unexpected sentence start: %+v", sentence)
	}
	opcode, packet := client.readFrame(t)
	if opcode != 2 || len(packet) == 0 {
		t.Fatalf("unexpected Opus frame: opcode=%d bytes=%d", opcode, len(packet))
	}
	decoder, err := audio.NewOpusDecoder(robot.XiaozhiOutputSampleRate, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	decoded, err := decoder.Decode(packet)
	if err != nil || len(decoded) != len(pcm) {
		t.Fatalf("decode downlink: bytes=%d err=%v", len(decoded), err)
	}
	if stop := client.readJSON(t); stop["state"] != "stop" {
		t.Fatalf("unexpected TTS stop: %+v", stop)
	}
}

func TestXiaozhiTTSKeepsOneSessionAcrossQuickAndMain(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	completeXiaozhiHello(t, client, false)
	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("Xiaozhi session not registered")
	}

	pcm := make([]byte, robot.XiaozhiOutputSampleRate*2*robot.XiaozhiFrameDurationMS/1000)
	execution := &agentv1.ExecutionRef{RunId: "run-xiaozhi-session", Generation: 1}
	quick := &agentv1.TtsText{
		Text: "这个笑话得慢慢来。", DeliveryId: "delivery-xiaozhi-quick",
		Lane: agentv1.OutputLane_OUTPUT_QUICK_BRIDGE, Execution: execution,
	}
	main := &agentv1.TtsText{
		Text: "拖延症小组把会议推迟到明天了。", DeliveryId: "delivery-xiaozhi-main",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, FinalSentence: true, Execution: execution,
	}

	session.deliverAgentTTS(quick, pcm, robot.XiaozhiOutputSampleRate, 1, "")
	session.deliverAgentTTS(main, pcm, robot.XiaozhiOutputSampleRate, 1, "")

	if start := client.readJSON(t); start["type"] != "tts" || start["state"] != "start" {
		t.Fatalf("unexpected TTS start: %+v", start)
	}
	if sentence := client.readJSON(t); sentence["state"] != "sentence_start" || sentence["text"] != quick.GetText() {
		t.Fatalf("unexpected Quick sentence: %+v", sentence)
	}
	if opcode, packet := client.readFrame(t); opcode != 2 || len(packet) == 0 {
		t.Fatalf("unexpected Quick Opus frame: opcode=%d bytes=%d", opcode, len(packet))
	}
	if opcode, packet := client.readFrame(t); opcode != 2 || len(packet) == 0 {
		t.Fatalf("unexpected Quick sentence-gap frame: opcode=%d bytes=%d", opcode, len(packet))
	}
	if sentence := client.readJSON(t); sentence["state"] != "sentence_start" || sentence["text"] != main.GetText() {
		t.Fatalf("unexpected Main sentence: %+v", sentence)
	}
	if opcode, packet := client.readFrame(t); opcode != 2 || len(packet) == 0 {
		t.Fatalf("unexpected Main Opus frame: opcode=%d bytes=%d", opcode, len(packet))
	}
	if stop := client.readJSON(t); stop["state"] != "stop" {
		t.Fatalf("unexpected final TTS stop: %+v", stop)
	}
}

func TestXiaozhiTTSWorkerAddsOnePacketSentenceGap(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	completeXiaozhiHello(t, client, false)
	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("Xiaozhi session not registered")
	}

	const firstPacketCount = xiaozhiTTSPrebufferPackets + 3
	const secondPacketCount = 3
	firstPCM := make([]byte, robot.XiaozhiOutputSampleRate*2*robot.XiaozhiFrameDurationMS*firstPacketCount/1000)
	secondPCM := make([]byte, robot.XiaozhiOutputSampleRate*2*robot.XiaozhiFrameDurationMS*secondPacketCount/1000)
	execution := &agentv1.ExecutionRef{RunId: "run-xiaozhi-continuous-pacing", Generation: 1}
	first := &agentv1.TtsText{
		Text: "第一句连续播放。", DeliveryId: "delivery-xiaozhi-continuous-1",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, SentenceSeq: 1, Execution: execution,
	}
	second := &agentv1.TtsText{
		Text: "第二句不要留空档。", DeliveryId: "delivery-xiaozhi-continuous-2",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, SentenceSeq: 2, FinalSentence: true, Execution: execution,
	}

	startedAt := time.Now()
	session.enqueueAgentDelivery(agentDelivery{
		tts: first, pcm: firstPCM, sampleRate: robot.XiaozhiOutputSampleRate, channels: 1,
	})
	session.enqueueAgentDelivery(agentDelivery{
		tts: second, pcm: secondPCM, sampleRate: robot.XiaozhiOutputSampleRate, channels: 1,
	})

	if start := client.readJSON(t); start["state"] != "start" {
		t.Fatalf("unexpected TTS start: %+v", start)
	}
	if sentence := client.readJSON(t); sentence["text"] != first.GetText() {
		t.Fatalf("unexpected first sentence: %+v", sentence)
	}
	for index := 0; index < firstPacketCount; index++ {
		if opcode, payload := client.readFrame(t); opcode != 2 || len(payload) == 0 {
			t.Fatalf("first packet %d: opcode=%d bytes=%d", index, opcode, len(payload))
		}
	}
	if opcode, payload := client.readFrame(t); opcode != 2 || len(payload) == 0 {
		t.Fatalf("sentence-gap packet: opcode=%d bytes=%d", opcode, len(payload))
	}
	if sentence := client.readJSON(t); sentence["text"] != second.GetText() {
		t.Fatalf("unexpected second sentence: %+v", sentence)
	}
	if opcode, payload := client.readFrame(t); opcode != 2 || len(payload) == 0 {
		t.Fatalf("first continuation packet: opcode=%d bytes=%d", opcode, len(payload))
	}
	firstContinuationAt := time.Since(startedAt)
	if firstContinuationAt < 250*time.Millisecond || firstContinuationAt > 550*time.Millisecond {
		t.Fatalf("first continuation packet arrived after %s, want one 60ms sentence-gap packet", firstContinuationAt)
	}
	for index := 1; index < secondPacketCount; index++ {
		if opcode, payload := client.readFrame(t); opcode != 2 || len(payload) == 0 {
			t.Fatalf("continuation packet %d: opcode=%d bytes=%d", index, opcode, len(payload))
		}
	}
	if stop := client.readJSON(t); stop["state"] != "stop" {
		t.Fatalf("unexpected TTS stop: %+v", stop)
	}
}

func TestXiaozhiFinalTTSFailureClosesOpenSession(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	completeXiaozhiHello(t, client, false)
	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("Xiaozhi session not registered")
	}

	pcm := make([]byte, robot.XiaozhiOutputSampleRate*2*robot.XiaozhiFrameDurationMS/1000)
	execution := &agentv1.ExecutionRef{RunId: "run-xiaozhi-final-failure", Generation: 1}
	first := &agentv1.TtsText{
		Text: "主体语音已经播放。", DeliveryId: "delivery-xiaozhi-before-failure",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, SentenceSeq: 1, Execution: execution,
	}
	failedFinal := &agentv1.TtsText{
		Text: "」", DeliveryId: "delivery-xiaozhi-final-failure",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, SentenceSeq: 2, FinalSentence: true, Execution: execution,
	}

	session.deliverAgentTTS(first, pcm, robot.XiaozhiOutputSampleRate, 1, "")
	if start := client.readJSON(t); start["state"] != "start" {
		t.Fatalf("unexpected TTS start: %+v", start)
	}
	if sentence := client.readJSON(t); sentence["text"] != first.GetText() {
		t.Fatalf("unexpected sentence: %+v", sentence)
	}
	if opcode, payload := client.readFrame(t); opcode != 2 || len(payload) == 0 {
		t.Fatalf("unexpected Opus frame: opcode=%d bytes=%d", opcode, len(payload))
	}
	if opcode, payload := client.readFrame(t); opcode != 2 || len(payload) == 0 {
		t.Fatalf("unexpected sentence-gap frame: opcode=%d bytes=%d", opcode, len(payload))
	}

	failureStartedAt := time.Now()
	session.deliverAgentTTS(
		failedFinal,
		nil,
		robot.XiaozhiOutputSampleRate,
		1,
		"AGENT_TTS_DELIVERY_FAILED",
	)
	if stop := client.readJSON(t); stop["state"] != "stop" {
		t.Fatalf("final TTS failure did not close session: %+v", stop)
	}
	if elapsed := time.Since(failureStartedAt); elapsed < 80*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("final TTS failure drained queued audio for %s, want about 120ms", elapsed)
	}
	session.agentStateMu.Lock()
	open := session.xiaozhiTTSOpen
	session.agentStateMu.Unlock()
	if open {
		t.Fatal("Xiaozhi TTS session remained open after final synthesis failure")
	}
}

func TestXiaozhiFinalTTSFailureDrainsInheritedShortContinuation(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	completeXiaozhiHello(t, client, false)
	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("Xiaozhi session not registered")
	}

	const firstPCMFrameCount = xiaozhiTTSPrebufferPackets + 1
	const shortPCMFrameCount = 1
	firstPCM := make(
		[]byte,
		robot.XiaozhiOutputSampleRate*2*robot.XiaozhiFrameDurationMS*firstPCMFrameCount/1000,
	)
	shortPCM := make(
		[]byte,
		robot.XiaozhiOutputSampleRate*2*robot.XiaozhiFrameDurationMS*shortPCMFrameCount/1000,
	)
	execution := &agentv1.ExecutionRef{RunId: "run-xiaozhi-short-continuation-failure", Generation: 1}
	first := &agentv1.TtsText{
		Text: "第一句先建立设备播放缓冲。", DeliveryId: "delivery-xiaozhi-buffered-first",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, SentenceSeq: 1, Execution: execution,
	}
	shortContinuation := &agentv1.TtsText{
		Text: "好。", DeliveryId: "delivery-xiaozhi-short-continuation",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, SentenceSeq: 2, Execution: execution,
	}
	failedFinal := &agentv1.TtsText{
		Text: "」", DeliveryId: "delivery-xiaozhi-after-short-continuation-failure",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, SentenceSeq: 3, FinalSentence: true, Execution: execution,
	}

	session.deliverAgentTTS(first, firstPCM, robot.XiaozhiOutputSampleRate, 1, "")
	session.deliverAgentTTS(shortContinuation, shortPCM, robot.XiaozhiOutputSampleRate, 1, "")

	if start := client.readJSON(t); start["state"] != "start" {
		t.Fatalf("unexpected TTS start: %+v", start)
	}
	if sentence := client.readJSON(t); sentence["text"] != first.GetText() {
		t.Fatalf("unexpected first sentence: %+v", sentence)
	}
	for index := 0; index < firstPCMFrameCount+1; index++ {
		if opcode, payload := client.readFrame(t); opcode != 2 || len(payload) == 0 {
			t.Fatalf("first sentence packet %d: opcode=%d bytes=%d", index, opcode, len(payload))
		}
	}
	if sentence := client.readJSON(t); sentence["text"] != shortContinuation.GetText() {
		t.Fatalf("unexpected short continuation: %+v", sentence)
	}
	for index := 0; index < shortPCMFrameCount+1; index++ {
		if opcode, payload := client.readFrame(t); opcode != 2 || len(payload) == 0 {
			t.Fatalf("short continuation packet %d: opcode=%d bytes=%d", index, opcode, len(payload))
		}
	}

	failureStartedAt := time.Now()
	session.deliverAgentTTS(
		failedFinal,
		nil,
		robot.XiaozhiOutputSampleRate,
		1,
		"AGENT_TTS_DELIVERY_FAILED",
	)
	if stop := client.readJSON(t); stop["state"] != "stop" {
		t.Fatalf("final TTS failure did not close session: %+v", stop)
	}
	if elapsed := time.Since(failureStartedAt); elapsed < 280*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("final TTS failure drained inherited audio for %s, want about 360ms", elapsed)
	}
}

func TestXiaozhiTTSClosesSessionFromDelayedFinalMarker(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	completeXiaozhiHello(t, client, false)
	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("Xiaozhi session not registered")
	}

	pcm := make([]byte, robot.XiaozhiOutputSampleRate*2*robot.XiaozhiFrameDurationMS/1000)
	tts := &agentv1.TtsText{
		Text: "最后一句先到，结束标记随后到。", DeliveryId: "delivery-xiaozhi-final-marker",
		Lane: agentv1.OutputLane_OUTPUT_MAIN,
		Execution: &agentv1.ExecutionRef{
			RunId: "run-xiaozhi-final-marker",
		},
	}
	session.deliverAgentTTS(tts, pcm, robot.XiaozhiOutputSampleRate, 1, "")

	if start := client.readJSON(t); start["type"] != "tts" || start["state"] != "start" {
		t.Fatalf("unexpected TTS start: %+v", start)
	}
	if sentence := client.readJSON(t); sentence["state"] != "sentence_start" || sentence["text"] != tts.GetText() {
		t.Fatalf("unexpected sentence start: %+v", sentence)
	}
	if opcode, packet := client.readFrame(t); opcode != 2 || len(packet) == 0 {
		t.Fatalf("unexpected Opus frame: opcode=%d bytes=%d", opcode, len(packet))
	}
	if opcode, packet := client.readFrame(t); opcode != 2 || len(packet) == 0 {
		t.Fatalf("unexpected sentence-gap frame: opcode=%d bytes=%d", opcode, len(packet))
	}

	marker := proto.Clone(tts).(*agentv1.TtsText)
	marker.Text = ""
	marker.FinalSentence = true
	session.recordAgentTTSPlan(marker)

	if stop := client.readJSON(t); stop["state"] != "stop" {
		t.Fatalf("unexpected final-marker TTS stop: %+v", stop)
	}
}

func TestXiaozhiTTSPacesPacketsToFitDeviceDecodeQueue(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialXiaozhiWS(t, httpServer.URL)
	defer client.close()
	completeXiaozhiHello(t, client, false)
	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("Xiaozhi session not registered")
	}

	const packetCount = xiaozhiTTSPrebufferPackets + 3
	pcm := make([]byte, robot.XiaozhiOutputSampleRate*2*robot.XiaozhiFrameDurationMS*packetCount/1000)
	tts := &agentv1.TtsText{
		Text: "这是一段需要节流发送的测试音频。", DeliveryId: "delivery-xiaozhi-paced",
		Lane: agentv1.OutputLane_OUTPUT_MAIN, FinalSentence: true,
	}

	startedAt := time.Now()
	remaining := session.deliverAgentTTS(tts, pcm, robot.XiaozhiOutputSampleRate, 1, "")
	elapsed := time.Since(startedAt)

	wantStreamDuration := time.Duration(packetCount-xiaozhiTTSPrebufferPackets) * xiaozhiTTSPacketInterval
	if elapsed < wantStreamDuration-10*time.Millisecond {
		t.Fatalf("stream elapsed = %s, want at least %s", elapsed, wantStreamDuration)
	}
	wantRemaining := time.Duration(xiaozhiTTSPrebufferPackets) * xiaozhiTTSPacketInterval
	if remaining <= 0 || remaining > wantRemaining+10*time.Millisecond {
		t.Fatalf("remaining playback = %s, want within (0, %s]", remaining, wantRemaining)
	}
	if accounted := elapsed + remaining; accounted < time.Duration(packetCount)*xiaozhiTTSPacketInterval-10*time.Millisecond ||
		accounted > time.Duration(packetCount)*xiaozhiTTSPacketInterval+10*time.Millisecond {
		t.Fatalf("stream elapsed + remaining playback = %s, want about %s", accounted, time.Duration(packetCount)*xiaozhiTTSPacketInterval)
	}

	if start := client.readJSON(t); start["type"] != "tts" || start["state"] != "start" {
		t.Fatalf("unexpected TTS start: %+v", start)
	}
	if sentence := client.readJSON(t); sentence["state"] != "sentence_start" {
		t.Fatalf("unexpected sentence start: %+v", sentence)
	}
	for index := 0; index < packetCount; index++ {
		opcode, packet := client.readFrame(t)
		if opcode != 2 || len(packet) == 0 {
			t.Fatalf("packet %d: opcode=%d bytes=%d", index, opcode, len(packet))
		}
	}
	if stop := client.readJSON(t); stop["state"] != "stop" {
		t.Fatalf("unexpected TTS stop: %+v", stop)
	}
}

func dialXiaozhiWS(t *testing.T, serverURL string) *testWSClient {
	t.Helper()
	client := dialRobotWSPathWithHeaders(t, serverURL, issueTokenForTest(t), "/xiaozhi/v1/ws", map[string]string{
		"Device-Id":        "ROBOT_DEV",
		"Client-Id":        "xiaozhi-client-test",
		"Protocol-Version": "1",
	})
	if err := client.conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return client
}

func completeXiaozhiHello(t *testing.T, client *testWSClient, mcp bool) map[string]any {
	t.Helper()
	enabled := "false"
	if mcp {
		enabled = "true"
	}
	client.writeText(t, `{"type":"hello","version":1,"features":{"mcp":`+enabled+`},"transport":"websocket","audio_params":{"format":"opus","sample_rate":16000,"channels":1,"frame_duration":60}}`)
	return client.readJSON(t)
}
