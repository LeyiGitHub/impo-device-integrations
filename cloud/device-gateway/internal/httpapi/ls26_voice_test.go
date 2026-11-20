package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/deviceregistry"
	"device-gateway/internal/ls26control"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
)

const voiceBase = ls26Base + "/voice"

func voiceFixture(t *testing.T, synthesis string, enabled bool) (*Server, *httptest.Server, *ls26MemoryStore, *Session, *testWSClient, *testWSClient) {
	return voiceFixtureEpoch(t, synthesis, enabled, 1)
}

func voiceFixtureEpoch(t *testing.T, synthesis string, enabled bool, audioEpoch int64) (*Server, *httptest.Server, *ls26MemoryStore, *Session, *testWSClient, *testWSClient) {
	return voiceFixtureEpochConfigured(t, synthesis, enabled, audioEpoch, nil)
}

func voiceFixtureEpochConfigured(t *testing.T, synthesis string, enabled bool, audioEpoch int64, configure func(*config.Config)) (*Server, *httptest.Server, *ls26MemoryStore, *Session, *testWSClient, *testWSClient) {
	t.Helper()
	cfg := testConfig()
	cfg.LS26SpeechEnabled = enabled
	cfg.Phase6Gateway.SpeechSynthesisAddress = synthesis
	if configure != nil {
		configure(&cfg)
	}
	cfg.LS26ControlGrantFile = filepath.Join(t.TempDir(), "grant.json")
	g := ls26TestGrant()
	g.AllowSpeechSay = true
	ls26WriteGrant(t, cfg.LS26ControlGrantFile, g)
	store := &ls26MemoryStore{records: map[string]ls26control.Operation{}}
	registry := ls26OwnedRegistry{Registry: deviceregistry.Static{Binding: cfg.Binding}}
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{LS26ControlStore: store, DeviceRegistry: registry, AccountBindingVerifier: registry})
	t.Cleanup(func() { _ = srv.Close() })
	hs := httptest.NewServer(srv.Routes())
	t.Cleanup(hs.Close)
	param := base64.StdEncoding.EncodeToString([]byte(`{"scene":"main","mcp":"true","pcm_stream_playback":true,"media_websocket":true,"playback_feedback":true,"urgent_playback_stop":true}`))
	control := dialRobotWSPath(t, hs.URL, issueTokenForTest(t), "/v1/interaction?param="+url.QueryEscape(param))
	t.Cleanup(control.close)
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	session := srv.latestSession("tenant_dev", "device_dev")
	media := dialBoundMediaWS(t, hs.URL, issueTokenForTest(t), connected, 1)
	t.Cleanup(media.close)
	// media_sync is deliberately written before attachMedia publishes the
	// connection and LinkUp. Receiving it is not the fixture readiness barrier.
	// Wait for the real attachment before freezing any request epoch/fence;
	// never retry or manufacture the output-owner transition under test.
	mediaReadyDeadline := time.Now().Add(3 * time.Second)
	for {
		session.mediaMu.RLock()
		attached := session.mediaConn != nil && session.mediaEpoch == 1
		session.mediaMu.RUnlock()
		snapshot := session.coordinatorSnapshot()
		if attached && snapshot.Media.State == voicecoord.LinkUp && snapshot.Media.Epoch == 1 {
			break
		}
		if !time.Now().Before(mediaReadyDeadline) {
			t.Fatalf("voice fixture media not ready: attached=%v coordinator=%+v", attached, snapshot)
		}
		time.Sleep(time.Millisecond)
	}
	session.setMCPCatalog(map[string]MCPTool{"ls.get_device_info": {Name: "ls.get_device_info"}}, time.Now())
	srv.ls26CatalogEpochs.Store(session.ID, session.currentControlEpoch())
	session.agentStateMu.Lock()
	session.audioEpoch = audioEpoch
	session.agentStateMu.Unlock()
	if audioEpoch > 0 {
		session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventAudioStarted, AudioEpoch: audioEpoch})
	}
	return srv, hs, store, session, control, media
}
func voiceRequest(t *testing.T, srv *Server, s *Session, id string) ls26control.Request {
	t.Helper()
	c, _, e := srv.ls26VoiceCurrent(context.Background(), ls26VoiceGrant())
	if e != nil {
		t.Fatal(e)
	}
	r := ls26Request(s, id, "speaker.say")
	r.Arguments = map[string]any{"text": "连接成功"}
	r.TextSHA256 = phase6BytesHash([]byte("连接成功"))
	r.VoiceContextVersion = c.VoiceContextVersion
	r.AudioEpoch = c.AudioEpoch
	r.MediaEpoch = c.MediaEpoch
	r.SessionGeneration = c.SessionGeneration
	r.CoordinatorEpoch = c.CoordinatorEpoch
	return r
}
func ls26VoiceGrant() ls26control.Grant { g := ls26TestGrant(); g.AllowSpeechSay = true; return g }
func voiceOperation(t *testing.T, body map[string]any) ls26control.Operation {
	t.Helper()
	raw, _ := json.Marshal(body["operation"])
	var op ls26control.Operation
	if err := json.Unmarshal(raw, &op); err != nil {
		t.Fatal(err)
	}
	return op
}
func waitVoiceOperation(t *testing.T, store *ls26MemoryStore, id string, check func(ls26control.Operation) bool) ls26control.Operation {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	var op ls26control.Operation
	for time.Now().Before(until) {
		op, _ = store.Get(context.Background(), id)
		if check(op) {
			return op
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("operation condition unmet: %+v speech=%+v", op, op.Speech)
	return op
}

func TestLS26VoiceTextExactValidation(t *testing.T) {
	for _, text := range []string{"连接成功", "hello, world!", strings.Repeat("好", 80)} {
		if !ls26VoiceText(text, "device") {
			t.Errorf("rejected plain text %q", text)
		}
	}
	for _, text := range []string{"", " 连接成功", "连接成功\n", "a\u200bb", "https://example.com", "<speak>x</speak>", "**x**", strings.Repeat("好", 81), "&amp;", string([]byte{0xff})} {
		if ls26VoiceText(text, "device") {
			t.Errorf("accepted %q", text)
		}
	}
}
func TestLS26VoiceOffAndMissingMediaFailClosed(t *testing.T) {
	srv, hs, _, s, _, _ := voiceFixture(t, "127.0.0.1:1", false)
	status, body := ls26HTTP(t, hs.URL, "GET", voiceBase+"/context", nil, ls26TestToken)
	if status != 200 || body["say_supported"] != false {
		t.Fatalf("off context: %d %+v", status, body)
	}
	req := voiceRequest(t, srv, s, "off")
	status, _ = ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", req, ls26TestToken)
	if status != 403 {
		t.Fatalf("off POST %d", status)
	}
	srv.config.LS26SpeechEnabled = true
	s.mediaMu.Lock()
	old := s.mediaConn
	s.mediaConn = nil
	s.mediaMu.Unlock()
	c, _, _ := srv.ls26VoiceCurrent(context.Background(), ls26VoiceGrant())
	s.mediaMu.Lock()
	s.mediaConn = old
	s.mediaMu.Unlock()
	if c.SaySupported {
		t.Fatal("nil media advertised speech")
	}
}
func TestLS26VoiceRealQueueAndStrictDeviceReceipt(t *testing.T) {
	for _, epoch := range []int64{0, 1} {
		t.Run(fmt.Sprint(epoch), func(t *testing.T) { testLS26VoiceRealQueueAndStrictDeviceReceipt(t, epoch) })
	}
}
func testLS26VoiceRealQueueAndStrictDeviceReceipt(t *testing.T, epoch int64) {
	testLS26VoicePreparedQueueAndReceipt(t, epoch, nil)
}

// Use the actual recovery/retirement transitions, rather than manufacturing a
// matched canonical AudioEpoch as the ordinary fixture does. External speech
// observes capture boundaries; it must never invent an ASR collecting event.
func TestLS26VoiceObservedCaptureFenceAfterRecoveryAndRetirement(t *testing.T) {
	for _, name := range []string{"media-recovered-before-asr", "retired-idle"} {
		t.Run(name, func(t *testing.T) {
			epoch := int64(0)
			if name == "retired-idle" {
				epoch = 1
			}
			testLS26VoicePreparedQueueAndReceipt(t, epoch, func(t *testing.T, s *Session) {
				if name == "retired-idle" {
					s.retireCurrentAgentAudioEpoch()
					if !s.staleAgentAudioEpoch(1) {
						t.Fatal("ordinary Agent capture was not retired")
					}
					s.agentStateMu.Lock()
					ordinaryStale := s.stalePlaybackAudioEpochLocked("ordinary-agent-run", 1)
					forgedStale := s.stalePlaybackAudioEpochLocked(ls26VoicePrefix+"run_forged", 1)
					s.agentStateMu.Unlock()
					if !ordinaryStale || !forgedStale {
						t.Fatal("retired capture or forged external prefix bypassed its real lease")
					}
					return
				}
				ls26RecoverObservedCaptureBeforeASR(t, s)
			})
		})
	}
}

func ls26RecoverObservedCaptureBeforeASR(t *testing.T, s *Session) {
	t.Helper()
	s.mu.Lock()
	s.interactionKnown, s.interactionContinuous = true, true
	s.mu.Unlock()
	s.mediaMu.Lock()
	media := s.mediaConn
	s.mediaConn = nil
	s.mediaMu.Unlock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaDisconnected, LinkEpoch: 1})
	s.suspendAgentAudioForMediaRecovery("simulated_peer_closed")
	s.mediaMu.Lock()
	s.mediaConn, s.mediaEpoch = media, 2
	s.mediaMu.Unlock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaConnected, LinkEpoch: 2})
	if epoch, resumed := s.resumeContinuousAgentAudioAfterMediaRecovery("simulated_media_connected"); !resumed || epoch != 1 {
		t.Fatalf("actual recovery transition = %d/%v", epoch, resumed)
	}
	if s.coordinatorSnapshot().AudioEpoch != 0 {
		t.Fatal("recovery invented a canonical ASR event")
	}
}

func testLS26VoicePreparedQueueAndReceipt(t *testing.T, epoch int64, prepare func(*testing.T, *Session)) {
	texts := make(chan string, 4)
	address := startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: texts})
	srv, hs, store, s, _, media := voiceFixtureEpoch(t, address, true, epoch)
	if prepare != nil {
		prepare(t, s)
	}
	canonicalAudio := s.coordinatorSnapshot().AudioEpoch
	current, _, contextErr := srv.ls26VoiceCurrent(context.Background(), ls26VoiceGrant())
	if contextErr != nil || !current.SaySupported || current.Busy {
		t.Fatalf("fresh external idle capture unavailable: %+v %v", current, contextErr)
	}
	req := voiceRequest(t, srv, s, "say-once")
	store.onReserve = func() {
		select {
		case <-texts:
			t.Error("TTS preceded durable Reserve")
		default:
		}
	}
	code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", req, ls26TestToken)
	if code != 202 {
		t.Fatalf("POST %d %+v", code, body)
	}
	op := voiceOperation(t, body)
	if op.Speech == nil || op.Speech.PlaybackGeneration == 0 {
		t.Fatal("missing durable delivery")
	}
	select {
	case got := <-texts:
		if got != "连接成功" {
			t.Fatalf("text rewritten %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("no synthesis")
	}
	if prepare != nil {
		probe := waitVoiceOperation(t, store, req.ActionID, func(op ls26control.Operation) bool {
			return op.Status == "unknown" || speechTrue(op.Speech.LocalStreamSent)
		})
		if probe.Status == "unknown" {
			t.Fatalf("prepared playback failed before queued EOS: %+v", probe)
		}
	}
	start := media.readJSON(t)
	expectAction(t, start, "pcm_stream")
	opcode, _ := media.readFrame(t)
	if opcode != 2 {
		t.Fatalf("audio opcode %d", opcode)
	}
	end := media.readJSON(t)
	expectAction(t, end, "pcm_stream")
	op = waitVoiceOperation(t, store, req.ActionID, func(op ls26control.Operation) bool { return op.Speech != nil && speechTrue(op.Speech.LocalStreamSent) })
	if op.Status == "completed" || speechTrue(op.ExecutionCompleted) {
		t.Fatal("local EOS became physical completion")
	}
	good := robot.AIUIAction{Transport: "media", DeliveryID: op.Speech.DeliveryID, ControlSessionID: s.ID, MediaEpoch: req.MediaEpoch, PlaybackGeneration: op.Speech.PlaybackGeneration, State: "completed"}
	for _, modify := range []func(*robot.AIUIAction){func(a *robot.AIUIAction) { a.ControlSessionID = "wrong" }, func(a *robot.AIUIAction) { a.MediaEpoch++ }, func(a *robot.AIUIAction) { a.PlaybackGeneration++ }, func(a *robot.AIUIAction) { a.Transport = "control" }} {
		bad := good
		modify(&bad)
		s.handleRobotPlayback(bad)
	}
	op, _ = store.Get(context.Background(), req.ActionID)
	if speechTrue(op.Speech.DeviceCompleted) {
		t.Fatal("wrong receipt accepted")
	}
	s.handleRobotPlayback(good)
	op = waitVoiceOperation(t, store, req.ActionID, func(op ls26control.Operation) bool { return op.Status == "completed" })
	if !speechTrue(op.ExecutionCompleted) || op.CompletionScope != "device_playback_completed" {
		t.Fatalf("missing physical evidence %+v", op)
	}
	if len(s.agentPlayback) != 0 {
		t.Fatal("external receipt entered Agent ledger")
	}
	if s.coordinatorSnapshot().AudioEpoch != canonicalAudio {
		t.Fatal("external playback changed canonical ASR epoch")
	}
	code, body = ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", req, ls26TestToken)
	if code != 200 || voiceOperation(t, body).Status != "completed" {
		t.Fatalf("original lookup %d %+v", code, body)
	}
	select {
	case <-texts:
		t.Fatal("duplicate replayed TTS")
	case <-time.After(30 * time.Millisecond):
	}
}

func TestLS26VoiceBusyRejectPreservesAgentFence(t *testing.T) {
	srv, hs, store, s, _, _ := voiceFixture(t, "127.0.0.1:1", true)
	req := voiceRequest(t, srv, s, "busy")
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventTurnCollecting, AudioEpoch: 1, TurnID: "existing-agent-turn"})
	s.agentStateMu.Lock()
	before := s.playbackGeneration
	s.agentStateMu.Unlock()
	code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", req, ls26TestToken)
	if code != 409 {
		t.Fatalf("busy %d", code)
	}
	s.agentStateMu.Lock()
	after := s.playbackGeneration
	s.agentStateMu.Unlock()
	if before != after {
		t.Fatalf("busy changed playback fence %d→%d", before, after)
	}
	if _, err := store.Get(context.Background(), req.ActionID); err != ls26control.ErrNotFound {
		t.Fatal("busy reserved a command")
	}
}
func TestLS26VoiceUnknownNeverReplaysAndGetSurvivesProcessLoss(t *testing.T) {
	for _, epoch := range []int64{0, 1} {
		t.Run(fmt.Sprint(epoch), func(t *testing.T) { testLS26VoiceUnknownNeverReplays(t, epoch) })
	}
}
func testLS26VoiceUnknownNeverReplays(t *testing.T, epoch int64) {
	texts := make(chan string, 4)
	address := startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: texts, omitCompleted: true})
	srv, hs, store, s, _, _ := voiceFixtureEpoch(t, address, true, epoch)
	req := voiceRequest(t, srv, s, "unknown")
	code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", req, ls26TestToken)
	if code != 202 {
		t.Fatalf("POST %d %+v", code, body)
	}
	waitVoiceOperation(t, store, req.ActionID, func(op ls26control.Operation) bool { return op.Status == "unknown" })
	<-texts
	for i := 0; i < 2; i++ {
		code, body = ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", req, ls26TestToken)
		if code != 200 || voiceOperation(t, body).Status != "unknown" {
			t.Fatalf("retry %d %+v", code, body)
		}
	}
	code, body = ls26HTTP(t, hs.URL, "GET", voiceBase+"/operations/"+req.ActionID, nil, ls26TestToken)
	if code != 200 || voiceOperation(t, body).Status != "unknown" {
		t.Fatalf("GET %d %+v", code, body)
	}
	select {
	case <-texts:
		t.Fatal("unknown replayed")
	case <-time.After(25 * time.Millisecond):
	}
	until := time.Now().Add(time.Second)
	for s.externalSpeechCount.Load() != 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if s.externalSpeechCount.Load() != 0 {
		t.Fatal("terminal leaked admission capacity")
	}
	op, _ := store.Get(context.Background(), req.ActionID)
	op.Status = "accepted"
	_ = store.Finish(context.Background(), op)
	code, body = ls26HTTP(t, hs.URL, "GET", voiceBase+"/operations/"+req.ActionID, nil, ls26TestToken)
	if code != 200 || voiceOperation(t, body).Status != "unknown" {
		t.Fatal("lost process treated as accepted/replayable")
	}
}
func TestLS26VoiceFailedPersistenceCannotClaimCompletion(t *testing.T) {
	srv, _, store, s, _, _ := voiceFixture(t, "127.0.0.1:1", true)
	req := voiceRequest(t, srv, s, "persist-fail")
	run, output, delivery := ls26SpeechIDs(ls26VoiceGrant(), req)
	snapshot := s.coordinatorSnapshot()
	generation := snapshot.OutputGeneration + 1
	if !s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalOutputAcquire, OwnerID: req.ActionID, ResponseID: run, OutputID: output, OutputGeneration: generation, AudioEpoch: int64(req.AudioEpoch), LinkEpoch: req.MediaEpoch, ExternalInputFence: snapshot.ExternalInputFence}).Accepted {
		t.Fatalf("persistence fixture did not acquire its real output owner: request_media=%d before=%+v after=%+v", req.MediaEpoch, snapshot, s.coordinatorSnapshot())
	}
	op := ls26control.Operation{Request: req, Scope: ls26VoiceGrant().Scope, GrantID: "grant-test", Fingerprint: "test", Status: "accepted", Speech: &ls26control.Speech{Owner: "impo", RunID: run, OutputID: output, DeliveryID: delivery, TextSHA256: req.TextSHA256, PlaybackGeneration: generation, LocalStreamSent: speechBool(true)}}
	if _, _, err := store.Reserve(context.Background(), op); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lease := &ls26SpeechLease{op: op, session: s, control: s.controlConnection(), ctx: ctx, cancel: cancel, declaration: &sentencePlaybackDeclaration{externalSpeech: true, started: true}, inputFence: snapshot.ExternalInputFence}
	s.externalSpeech.Store(run, lease)
	s.externalSpeech.Store(delivery, lease)
	store.mu.Lock()
	store.finishError = true
	store.mu.Unlock()
	s.handleExternalSpeechFeedback(robot.AIUIAction{Transport: "media", ControlSessionID: s.ID, DeliveryID: delivery, MediaEpoch: req.MediaEpoch, PlaybackGeneration: generation, State: "completed"})
	got := lease.snapshot()
	if got.Status != "unknown" || speechTrue(got.ExecutionCompleted) {
		t.Fatalf("uncommitted terminal exposed %+v", got)
	}
	durable, _ := store.Get(context.Background(), req.ActionID)
	if durable.Status != "accepted" || speechTrue(durable.Speech.DeviceCompleted) {
		t.Fatal("fake store aliased uncommitted receipt")
	}
	if srv.ls26VoiceProjection(durable).Status != "unknown" {
		t.Fatal("restart exposed uncommitted terminal")
	}
}
func TestLS26VoiceDeadlineAndGrantAreAdmissionFences(t *testing.T) {
	srv, hs, store, s, _, _ := voiceFixture(t, "127.0.0.1:1", true)
	for _, change := range []func(*ls26control.Request){func(r *ls26control.Request) {
		r.DeadlineAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	}, func(r *ls26control.Request) {
		r.DeadlineAt = time.Now().Add(21 * time.Second).UTC().Format(time.RFC3339Nano)
	}, func(r *ls26control.Request) { r.MediaEpoch++ }, func(r *ls26control.Request) { r.TextSHA256 = strings.Repeat("0", 64) }} {
		r := voiceRequest(t, srv, s, "invalid")
		change(&r)
		code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken)
		if code < 400 {
			t.Fatalf("invalid admitted %d", code)
		}
	}
	g := ls26VoiceGrant()
	g.ExpiresAt = time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
	ls26WriteGrant(t, srv.config.LS26ControlGrantFile, g)
	r := voiceRequest(t, srv, s, "expiry")
	code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken)
	if code != 403 {
		t.Fatalf("beyond grant %d", code)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.records) != 0 {
		t.Fatal("failed admission reserved effect")
	}
}

func TestLS26VoiceFrozenWritersRejectReplacementMedia(t *testing.T) {
	s, _, write, frame, _, _ := sentenceEgressFixture(t)
	run := ls26VoicePrefix + "run_review"
	write.tts.Execution.RunId = run
	write.ownerRunID = run
	write.pending.sentence.externalSpeech = true
	write.pending.sentence.binding.RunID = run
	declaration := write.pending.sentence
	for _, event := range []voicecoord.Event{{Kind: voicecoord.EventControlConnected, LinkEpoch: 7}, {Kind: voicecoord.EventMediaConnected, LinkEpoch: 9}, {Kind: voicecoord.EventAudioStarted, AudioEpoch: 3}, {Kind: voicecoord.EventExternalOutputAcquire, OwnerID: "review-action", ResponseID: run, OutputID: write.tts.OutputId, OutputGeneration: write.tts.PlaybackGeneration, AudioEpoch: 3, LinkEpoch: 9}} {
		if !s.dispatchCoordinator(event).Accepted {
			t.Fatal("fixture owner not acquired")
		}
	}
	snapshot := s.coordinatorSnapshot()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	op := ls26control.Operation{Request: ls26control.Request{ActionID: "review-action", SessionID: s.ID, ConnectionEpoch: 7, MediaEpoch: 9, AudioEpoch: 3, SessionGeneration: snapshot.SessionGeneration, CoordinatorEpoch: snapshot.CoordinatorEpoch}, Speech: &ls26control.Speech{RunID: run, OutputID: write.tts.OutputId, DeliveryID: write.tts.DeliveryId, PlaybackGeneration: write.tts.PlaybackGeneration}}
	s.server.ls26Operations = &ls26MemoryStore{records: map[string]ls26control.Operation{}}
	lease := &ls26SpeechLease{session: s, control: declaration.control, media: declaration.media, ctx: ctx, cancel: cancel, op: op}
	s.externalSpeech.Store(run, lease)
	if !s.externalSpeechCurrent(run) {
		t.Fatal("fixture was not current before replacement")
	}
	replacement, client := sentenceSocket(t)
	// Model replacement after the producer's successful ownership check but
	// before the frozen writer acquires the actual connection locks.
	s.mediaMu.Lock()
	s.mediaConn = replacement
	s.mediaEpoch = 10
	s.mediaMu.Unlock()
	if _, err := s.writeSentencePCMStart(write, frame); err == nil {
		t.Fatal("old START crossed into replacement media")
	}
	declaration.started = true
	if err := s.writeSentenceMedia(declaration, []byte{1, 2}, true); err == nil {
		t.Fatal("old PCM crossed into replacement media")
	}
	if err := s.writeSentenceMedia(declaration, []byte(`{"event":"end"}`), false); err == nil {
		t.Fatal("old END crossed into replacement media")
	}
	_ = client.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := client.reader.Peek(1); err == nil {
		t.Fatal("replacement received stale speech bytes")
	}
}
