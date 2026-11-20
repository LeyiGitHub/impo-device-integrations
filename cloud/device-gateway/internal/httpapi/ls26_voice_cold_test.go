package httpapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/ls26control"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
)

func coldVerifiedWake(t *testing.T, s *Session) {
	t.Helper()
	now := time.Now()
	f := deviceObservationFrame{Action: "device_event", ID: "real-wake", ControlSessionID: s.ID, ConnectionEpoch: s.currentControlEpoch(), Sequence: 1,
		EventType: "device.wake", EventVersion: 1, ResourceKey: "microphone", Resources: []deviceObservedResource{{Key: "microphone", State: "ready"}},
		Attributes: map[string]string{"source": "button"}, OccurredUnixMS: now.UnixMilli(), ExpiresUnixMS: now.Add(30 * time.Second).UnixMilli()}
	if reason := s.recordPhase6WakeAdmission(f, now); reason != "" {
		t.Fatal("synthetic authenticated wake fixture rejected", reason)
	}
}

func TestLS26ColdContextPreservesZeroAndRequiresExplicitRequestField(t *testing.T) {
	srv, hs, store, s, _, media := voiceFixtureEpoch(t, "unneeded.invalid:1", true, 0)
	code, body := ls26HTTP(t, hs.URL, "GET", voiceBase+"/context", nil, ls26TestToken)
	if code != 200 || body["audio_epoch"] != float64(0) || body["audio_epoch_semantics"] != ls26CaptureFenceSemantics || body["cold_idle_supported"] != true || body["say_supported"] != true || body["busy"] != false || s.currentAudioEpoch() != 0 || s.coordinatorSnapshot().AudioEpoch != 0 {
		t.Fatal("cold context invented capture or rejected real idle", code, body)
	}
	r := voiceRequest(t, srv, s, "explicit-cold")
	raw, _ := json.Marshal(r)
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	for _, invalid := range []any{nil, false, -1, 0.5, "0"} {
		fields["audio_epoch"] = invalid
		if status, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", fields, ls26TestToken); status != 400 {
			t.Fatal("invalid or null cold field accepted", status)
		}
	}
	delete(fields, "audio_epoch")
	if status, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", fields, ls26TestToken); status != 400 {
		t.Fatal("missing epoch silently defaulted to cold idle")
	}
	if len(store.records) != 0 {
		t.Fatal("invalid request reserved speech")
	}
	assertNoDeviceWebSocketFrame(t, media)
}

func TestLS26ColdVerifiedWakeInvalidatesOldContextWithoutInventingCapture(t *testing.T) {
	srv, hs, store, s, _, _ := voiceFixtureEpoch(t, "unneeded.invalid:1", true, 0)
	r := voiceRequest(t, srv, s, "wake-stale")
	coldVerifiedWake(t, s)
	if s.currentAudioEpoch() != 0 || s.coordinatorSnapshot().AudioEpoch != 0 {
		t.Fatal("wake fabricated capture epoch")
	}
	if code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 409 {
		t.Fatal("old context reacquired output after hardware wake", code)
	}
	c, _, _ := srv.ls26VoiceCurrent(context.Background(), ls26VoiceGrant())
	if !c.Busy || c.VoiceContextVersion == r.VoiceContextVersion || len(store.records) != 0 {
		t.Fatal("pending real wake not protected")
	}
}

func TestLS26ColdInputBoundariesCancelBeforeFirstPCM(t *testing.T) {
	testLS26InputBoundariesCancelBeforeFirstPCM(t, false)
}

func TestLS26RecoveredInputBoundariesCancelBeforeFirstPCM(t *testing.T) {
	testLS26InputBoundariesCancelBeforeFirstPCM(t, true)
}

func testLS26InputBoundariesCancelBeforeFirstPCM(t *testing.T, recovered bool) {
	for name, boundary := range map[string]func(*testing.T, *Session){
		"wake": coldVerifiedWake,
		"start": func(t *testing.T, s *Session) {
			s.handleStart(robot.AIUIAction{Params: robot.AIUIParams{DataType: "audio", AUE: "raw"}})
		},
		"retire": func(t *testing.T, s *Session) { s.retireCurrentAgentAudioEpoch() },
		"generation": func(t *testing.T, s *Session) {
			s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventInterrupt, OutputGeneration: 10, Reason: "new_generation"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			texts, gate := make(chan string, 2), make(chan struct{})
			address := startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: texts, beforePCM: gate})
			srv, hs, store, s, _, media := voiceFixtureEpoch(t, address, true, 0)
			if recovered {
				ls26RecoverObservedCaptureBeforeASR(t, s)
			}
			r := voiceRequest(t, srv, s, "pre-pcm-"+name)
			if code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 202 {
				t.Fatal(code, body)
			}
			select {
			case <-texts:
			case <-time.After(time.Second):
				t.Fatal("synthesis did not begin")
			}
			boundary(t, s)
			close(gate)
			op := waitVoiceOperation(t, store, r.ActionID, func(op ls26control.Operation) bool { return op.Status == "unknown" })
			if op.DispatchedAt != "" || speechTrue(op.Speech.LocalStreamSent) || speechTrue(op.ExecutionCompleted) {
				t.Fatal("pre-PCM cancellation dispatched or completed")
			}
			code, body := ls26HTTP(t, hs.URL, "GET", voiceBase+"/operations/"+r.ActionID, nil, ls26TestToken)
			got := voiceOperation(t, body)
			if code != 200 || got.Status != "unknown" || got.AudioEpoch != r.AudioEpoch || got.Speech.AudioEpoch != r.AudioEpoch || body["operation"].(map[string]any)["audio_epoch"] != float64(r.AudioEpoch) {
				t.Fatal("original cold evidence was lost or relabelled", code, body)
			}
			if code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 200 || voiceOperation(t, body).Status != "unknown" {
				t.Fatal("unknown original operation replayed", code, body)
			}
			assertNoDeviceWebSocketFrame(t, media)
			select {
			case <-texts:
				t.Fatal("duplicate synthesis")
			default:
			}
		})
	}
}

func TestLS26ColdWakeDuringPCMStopsOriginalOwnerAndRejectsLateCompletion(t *testing.T) {
	texts, gate := make(chan string, 2), make(chan struct{})
	address := startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: texts, afterPCM: gate})
	srv, hs, store, s, control, media := voiceFixtureEpoch(t, address, true, 0)
	r := voiceRequest(t, srv, s, "mid-pcm-wake")
	code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken)
	if code != 202 {
		t.Fatal(code, body)
	}
	op := voiceOperation(t, body)
	<-texts
	expectAction(t, media.readJSON(t), "pcm_stream")
	if opcode, _ := media.readFrame(t); opcode != 2 {
		t.Fatal("missing first PCM")
	}
	coldVerifiedWake(t, s)
	stop := control.readJSON(t)
	expectAction(t, stop, "playback_interrupt")
	close(gate)
	waitVoiceOperation(t, store, r.ActionID, func(op ls26control.Operation) bool { return op.Status == "unknown" })
	s.handleRobotPlayback(robot.AIUIAction{Transport: "media", State: "completed", DeliveryID: op.Speech.DeliveryID, ControlSessionID: s.ID, MediaEpoch: r.MediaEpoch, PlaybackGeneration: op.Speech.PlaybackGeneration})
	latest, _ := store.Get(context.Background(), r.ActionID)
	if latest.Status != "unknown" || speechTrue(latest.ExecutionCompleted) || s.currentAudioEpoch() != 0 || s.coordinatorSnapshot().ExternalOwnerID != "" {
		t.Fatal("displaced cold owner completed or changed microphone epoch")
	}
}

func TestLS26ColdWakeAfterEOSNeverPromotesLateDeviceCompletion(t *testing.T) {
	testLS26WakeAfterEOSNeverPromotesLateDeviceCompletion(t, false)
}

func TestLS26RecoveredWakeAfterEOSNeverPromotesLateDeviceCompletion(t *testing.T) {
	testLS26WakeAfterEOSNeverPromotesLateDeviceCompletion(t, true)
}

func testLS26WakeAfterEOSNeverPromotesLateDeviceCompletion(t *testing.T, recovered bool) {
	texts := make(chan string, 2)
	address := startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: texts})
	srv, hs, store, s, control, media := voiceFixtureEpoch(t, address, true, 0)
	if recovered {
		ls26RecoverObservedCaptureBeforeASR(t, s)
	}
	r := voiceRequest(t, srv, s, "eos-late-wake")
	if code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 202 {
		t.Fatal(code, body)
	}
	<-texts
	expectAction(t, media.readJSON(t), "pcm_stream")
	if opcode, _ := media.readFrame(t); opcode != 2 {
		t.Fatal("no PCM")
	}
	expectAction(t, media.readJSON(t), "pcm_stream")
	op := waitVoiceOperation(t, store, r.ActionID, func(op ls26control.Operation) bool { return op.Speech != nil && speechTrue(op.Speech.LocalStreamSent) })
	coldVerifiedWake(t, s)
	expectAction(t, control.readJSON(t), "playback_interrupt")
	s.handleRobotPlayback(robot.AIUIAction{Transport: "media", State: "completed", DeliveryID: op.Speech.DeliveryID, ControlSessionID: s.ID, MediaEpoch: r.MediaEpoch, PlaybackGeneration: op.Speech.PlaybackGeneration})
	op = waitVoiceOperation(t, store, r.ActionID, func(op ls26control.Operation) bool { return op.Status == "unknown" })
	if speechTrue(op.ExecutionCompleted) || speechTrue(op.Speech.DeviceCompleted) {
		t.Fatal("late old completion resurrected revoked output")
	}
	if code, body := ls26HTTP(t, hs.URL, "GET", voiceBase+"/operations/"+r.ActionID, nil, ls26TestToken); code != 200 || voiceOperation(t, body).Status != "unknown" {
		t.Fatal("original unknown status not stable", code, body)
	}
}

// A new authenticated outbound intent is independent from a finished listening
// conversation. It must not reopen ASR, change the advertised generation, or
// revive the first durable operation.
func TestLS26StandaloneAfterRealConversationEndIsReadOnlyAndSequential(t *testing.T) {
	texts := make(chan string, 4)
	address := startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: texts})
	srv, hs, store, s, _, media := voiceFixtureEpoch(t, address, true, 1)
	initialGeneration := s.sessionGeneration.Load()
	var first ls26control.Operation
	for index, text := range []string{"连接成功", "欢迎回家"} {
		if index == 1 {
			s.endContinuousConversation("simulated_explicit_conversation_end", "")
			before := s.coordinatorSnapshot()
			if before.SessionState != voicecoord.SessionEnded || !s.staleAgentAudioEpoch(1) {
				t.Fatal("actual conversation-end transition did not retire capture and end ASR")
			}
			for range 2 {
				code, body := ls26HTTP(t, hs.URL, "GET", voiceBase+"/context", nil, ls26TestToken)
				if code != 200 || body["say_supported"] != true || body["busy"] != false || body["session_generation"] != float64(initialGeneration) {
					t.Fatal("finished dialogue cannot establish a fresh standalone output", code, body)
				}
				if s.coordinatorSnapshot() != before || s.sessionGeneration.Load() != initialGeneration || s.currentAudioEpoch() != 1 {
					t.Fatal("read-only context reopened or mutated dialogue/capture")
				}
			}
			for _, event := range []voicecoord.Event{{Kind: voicecoord.EventAudioStarted, AudioEpoch: 2}, {Kind: voicecoord.EventTurnCollecting, AudioEpoch: 1, TurnID: "forbidden-agent-turn"}, {Kind: voicecoord.EventOutputOpened, OutputID: "forbidden-agent-output"}} {
				if s.dispatchCoordinator(event).Accepted {
					t.Fatal("ordinary ASR/Agent event reopened ended dialogue", event)
				}
			}
		}
		id := "sequential-first"
		if index == 1 {
			id = "sequential-second"
		}
		r := voiceRequest(t, srv, s, id)
		r.Arguments, r.TextSHA256 = map[string]any{"text": text}, phase6BytesHash([]byte(text))
		if code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 202 {
			t.Fatal("fresh explicit output rejected", code, body)
		}
		select {
		case got := <-texts:
			if got != text {
				t.Fatal("literal changed", got)
			}
		case <-time.After(time.Second):
			t.Fatal("no simulated synthesis")
		}
		expectAction(t, media.readJSON(t), "pcm_stream")
		if opcode, _ := media.readFrame(t); opcode != 2 {
			t.Fatal("no simulated PCM")
		}
		expectAction(t, media.readJSON(t), "pcm_stream")
		op := waitVoiceOperation(t, store, r.ActionID, func(op ls26control.Operation) bool { return op.Speech != nil && speechTrue(op.Speech.LocalStreamSent) })
		if index == 1 {
			state := s.coordinatorSnapshot()
			if state.SessionState != voicecoord.SessionEnded || state.AudioEpoch != 1 || state.SessionGeneration != initialGeneration || op.SessionGeneration != initialGeneration || op.Speech.PlaybackGeneration <= first.Speech.PlaybackGeneration {
				t.Fatal("standalone output reopened ASR or reused playback generation", state, op)
			}
		}
		s.handleRobotPlayback(robot.AIUIAction{Transport: "media", State: "completed", DeliveryID: op.Speech.DeliveryID, ControlSessionID: s.ID, MediaEpoch: r.MediaEpoch, PlaybackGeneration: op.Speech.PlaybackGeneration})
		op = waitVoiceOperation(t, store, r.ActionID, func(op ls26control.Operation) bool { return op.Status == "completed" })
		if index == 0 {
			first = op
		}
		if code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 200 || voiceOperation(t, body).Status != "completed" {
			t.Fatal("old ID was not a read-only original lookup", code, body)
		}
		select {
		case <-texts:
			t.Fatal("old operation restarted synthesis")
		default:
		}
	}
}

func TestLS26StandaloneInputBoundariesNeverReviveOriginalOperation(t *testing.T) {
	boundaries := map[string]func(*testing.T, *Session){
		"wake": coldVerifiedWake,
		"audio-start": func(t *testing.T, s *Session) {
			s.handleStart(robot.AIUIAction{Params: robot.AIUIParams{DataType: "audio", AUE: "raw"}})
		},
		"retire-same-epoch": func(t *testing.T, s *Session) { s.retireCurrentAgentAudioEpoch() },
		"control-replaced": func(t *testing.T, s *Session) {
			s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventControlConnected, LinkEpoch: 2})
		},
		"media-replaced": func(t *testing.T, s *Session) {
			s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaConnected, LinkEpoch: 2})
		},
		"debug-enable":         func(t *testing.T, s *Session) { s.setDebugTextOnly(true) },
		"debug-enable-disable": func(t *testing.T, s *Session) { s.setDebugTextOnly(true); s.setDebugTextOnly(false) },
	}
	for name, boundary := range boundaries {
		for _, afterEOS := range []bool{false, true} {
			stage := "before-pcm"
			if afterEOS {
				stage = "after-eos"
			}
			t.Run(name+"/"+stage, func(t *testing.T) {
				texts, gate := make(chan string, 2), make(chan struct{})
				fake := &phase6SynthesisContractFake{texts: texts}
				if !afterEOS {
					fake.beforePCM = gate
				}
				address := startPhase6SynthesisServer(t, fake)
				srv, hs, store, s, _, media := voiceFixtureEpoch(t, address, true, 1)
				s.endContinuousConversation("simulated_conversation_end", "")
				r := voiceRequest(t, srv, s, "standalone-boundary")
				if code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 202 {
					t.Fatal(code, body)
				}
				select {
				case <-texts:
				case <-time.After(time.Second):
					t.Fatal("no simulated synthesis")
				}
				if afterEOS {
					expectAction(t, media.readJSON(t), "pcm_stream")
					if opcode, _ := media.readFrame(t); opcode != 2 {
						t.Fatal("no simulated PCM")
					}
					expectAction(t, media.readJSON(t), "pcm_stream")
					waitVoiceOperation(t, store, r.ActionID, func(op ls26control.Operation) bool { return op.Speech != nil && speechTrue(op.Speech.LocalStreamSent) })
				}
				boundary(t, s)
				if !afterEOS {
					close(gate)
				}
				op := waitVoiceOperation(t, store, r.ActionID, func(op ls26control.Operation) bool { return op.Status == "unknown" })
				s.handleRobotPlayback(robot.AIUIAction{Transport: "media", State: "completed", DeliveryID: op.Speech.DeliveryID, ControlSessionID: s.ID, MediaEpoch: r.MediaEpoch, PlaybackGeneration: op.Speech.PlaybackGeneration})
				if code, body := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 200 || voiceOperation(t, body).Status != "unknown" {
					t.Fatal("old standalone replayed", code, body)
				}
				latest, _ := store.Get(context.Background(), r.ActionID)
				if latest.Status != "unknown" || speechTrue(latest.Speech.DeviceCompleted) || speechTrue(latest.ExecutionCompleted) || s.coordinatorSnapshot().ExternalOwnerID != "" {
					t.Fatal("late completion revived revoked standalone output", latest)
				}
				select {
				case <-texts:
					t.Fatal("unknown original retriggered TTS")
				default:
				}
				assertNoDeviceWebSocketFrame(t, media)
			})
		}
	}
}

func TestLS26StandaloneProofRejectsStateDebugAndBusyChanges(t *testing.T) {
	srv, hs, store, s, _, media := voiceFixtureEpoch(t, "unneeded.invalid:1", true, 1)
	activeRequest := voiceRequest(t, srv, s, "active-proof")
	s.endContinuousConversation("simulated_end", "")
	endedRequest := voiceRequest(t, srv, s, "ended-proof")
	if endedRequest.SessionGeneration != activeRequest.SessionGeneration || endedRequest.VoiceContextVersion == activeRequest.VoiceContextVersion {
		t.Fatal("state change was not bound without inventing a generation")
	}
	if code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", activeRequest, ls26TestToken); code != 409 {
		t.Fatal("ACTIVE context reused after ENDED", code)
	}
	s.setDebugTextOnly(true)
	if code, body := ls26HTTP(t, hs.URL, "GET", voiceBase+"/context", nil, ls26TestToken); code != 200 || body["say_supported"] != false || body["say_unavailable_reason"] != "debug_voice_blocked" {
		t.Fatal("debug disable not reflected", code, body)
	}
	s.setDebugTextOnly(false)
	if code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", endedRequest, ls26TestToken); code != 409 {
		t.Fatal("debug toggle revived old proof", code)
	}
	s.agentStateMu.Lock()
	s.captureActive = true
	s.agentStateMu.Unlock()
	if code, body := ls26HTTP(t, hs.URL, "GET", voiceBase+"/context", nil, ls26TestToken); code != 200 || body["say_supported"] != true || body["busy"] != true {
		t.Fatal("ended capture busy incorrectly became unsupported", code, body)
	}
	busyRequest := voiceRequest(t, srv, s, "busy-proof")
	if code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", busyRequest, ls26TestToken); code != 409 {
		t.Fatal("ended active capture acquired output", code)
	}
	s.agentStateMu.Lock()
	s.captureActive = false
	s.agentStateMu.Unlock()
	ready := voiceRequest(t, srv, s, "internal-flag")
	raw, _ := json.Marshal(ready)
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	fields["authorized_standalone"] = true
	if code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", fields, ls26TestToken); code != 400 {
		t.Fatal("public JSON supplied internal standalone authorization", code)
	}
	if len(store.records) != 0 {
		t.Fatal("rejected readiness reserved a speech operation")
	}
	assertNoDeviceWebSocketFrame(t, media)
}

func TestLS26StandaloneRespectsExistingExplicitQuietUntilRealWake(t *testing.T) {
	texts := make(chan string, 2)
	address := startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: texts})
	srv, hs, store, s, _, media := voiceFixtureEpochConfigured(t, address, true, 1, func(cfg *config.Config) {
		cfg.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
		cfg.Phase6Gateway.KWSURL = "ws://unused.invalid"
	})
	s.endContinuousConversation("simulated_prior_end", "")
	s.handleStart(robot.AIUIAction{Params: robot.AIUIParams{DataType: "audio", AUE: "raw"}})
	// Synthetic already-running detector: exercise the real quiet transitions
	// without starting an upstream KWS connection or manufacturing device audio.
	s.phase6Quiet.mu.Lock()
	s.phase6Quiet.running = true
	s.phase6Quiet.detectorAudioEpoch = s.currentAudioEpoch()
	s.phase6Quiet.mu.Unlock()
	s.agentStateMu.Lock()
	s.captureActive = true
	s.agentStateMu.Unlock()
	s.recordPhase6QuietControl("别说了", "synthetic-stop")
	s.enterPhase6QuietGate(s.currentAudioEpoch(), "")
	if !s.quietKWSActive() || s.coordinatorSnapshot().SessionState != voicecoord.SessionActive {
		t.Fatal("real explicit quiet transition not established")
	}
	before := s.coordinatorSnapshot()
	for range 2 {
		if code, body := ls26HTTP(t, hs.URL, "GET", voiceBase+"/context", nil, ls26TestToken); code != 200 || body["say_supported"] != false || body["say_unavailable_reason"] != "quiet_voice_blocked" {
			t.Fatal("quiet was advertised as playable", code, body)
		}
	}
	if !s.quietKWSActive() || s.coordinatorSnapshot() != before {
		t.Fatal("GET cleared quiet or mutated dialogue")
	}
	r := voiceRequest(t, srv, s, "explicit-quiet")
	if code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 503 {
		t.Fatal("quiet accepted new speech", code)
	}
	if len(store.records) != 0 {
		t.Fatal("quiet reserved an operation")
	}
	select {
	case <-texts:
		t.Fatal("quiet started synthesis")
	default:
	}
	assertNoDeviceWebSocketFrame(t, media)
	if !s.wakePhase6QuietGate(0, "touch", false) {
		t.Fatal("existing legitimate wake did not clear quiet")
	}
	c, _, e := srv.ls26VoiceCurrent(context.Background(), ls26VoiceGrant())
	if e != nil || !c.SaySupported || c.Busy || c.VoiceContextVersion == r.VoiceContextVersion || s.coordinatorSnapshot().SessionState != voicecoord.SessionActive {
		t.Fatal("wake failed to restore capability without changing the listening lifecycle", c, e)
	}
	if code, _ := ls26HTTP(t, hs.URL, "POST", voiceBase+"/operations", r, ls26TestToken); code != 409 {
		t.Fatal("old quiet proof reused after wake", code)
	}
}
