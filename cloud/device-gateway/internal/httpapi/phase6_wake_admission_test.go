package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/phase6"
)

func TestPhase6WakeAdmissionAfterSplitVocative(t *testing.T) {
	for _, deviceIdentity := range []bool{false, true} {
		t.Run(map[bool]string{false: "profile-wake-words", true: "device-keyword-without-profile"}[deviceIdentity], func(t *testing.T) {
			testPhase6WakeAdmissionAfterSplitVocative(t, deviceIdentity)
		})
	}
}

func TestPhase6WakeClockSkewHasBoundedServerLease(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ahead    time.Duration
		accepted bool
	}{
		{"device clock fast by 1300ms", 1300 * time.Millisecond, true},
		{"device clock fast by 5s", 5 * time.Second, true},
		{"incident device clock fast by 5839ms", 5839 * time.Millisecond, true},
		{"device clock fast by 30s", 30 * time.Second, true},
		{"excessive clock skew", 30001 * time.Millisecond, false},
		{"device clock slow by 29s", -29 * time.Second, true},
		{"expired wake", -30 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := responseTestSession(t, "off", "")
			s.Context = t.Context()
			s.controlEpoch = 2
			now := time.Now()
			frame := observationTestFrame()
			frame.ControlSessionID = s.ID
			frame.OccurredUnixMS = now.Add(tc.ahead).UnixMilli()
			frame.ExpiresUnixMS = frame.OccurredUnixMS + 30000
			reason := s.recordPhase6WakeAdmission(frame, now)
			if tc.ahead > 30*time.Second && reason != "clock_skew_exceeded" {
				t.Fatalf("missing clock rejection reason: %q", reason)
			}
			if tc.ahead == -30*time.Second && reason != "wake_expired" {
				t.Fatalf("missing expiry rejection reason: %q", reason)
			}
			if got := !s.phase6Response.wake.expiresAt.IsZero(); got != tc.accepted {
				t.Fatalf("wake accepted=%v want=%v", got, tc.accepted)
			}
			if !tc.accepted {
				return
			}
			if s.phase6Response.wake.expiresAt.After(now.Add(30 * time.Second)) {
				t.Fatal("device skew extended server lease")
			}
			s.phase6Response.wake.expiresAt = time.Time{}
			s.recordPhase6WakeAdmission(frame, now.Add(time.Second))
			if !s.phase6Response.wake.expiresAt.IsZero() {
				t.Fatal("consumed wake replay renewed lease")
			}
			if tc.ahead > time.Second && frame.validate(now) == nil {
				t.Fatal("generic observation unexpectedly gained wake clock tolerance")
			}
		})
	}
}

func testPhase6WakeAdmissionAfterSplitVocative(t *testing.T, deviceIdentity bool) {
	var requests atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"decision":"SILENT","should_speak":false}`))
	}))
	defer endpoint.Close()
	s := responseTestSession(t, "fastdecide", endpoint.URL)
	s.Context = t.Context()
	s.controlEpoch = 2
	s.param.DeviceApplicationEvents = true
	s.server.config.Phase6Gateway.Mode = "cutover"
	s.followupLatest.WakeWords = []string{"大圣大圣"}
	// Keep Runtime deliberately unserviced: voice admission must not wait for
	// event persistence or the application-bound pause operation.
	s.deviceEventsQueue = make(chan deviceObservationFrame, 16)
	s.deviceEventsOnce.Do(func() {})
	prime := phase6.RuntimeTurn{ClientTurnID: "earlier", Text: "你好"}
	if verdict, err := s.beginPhase6ResponseDecision(t.Context(), prime, nil).await(t.Context()); err != nil || !verdict.Speak {
		t.Fatalf("prime: %+v %v", verdict, err)
	}
	frame := observationTestFrame()
	frame.ControlSessionID = s.ID
	if deviceIdentity {
		s.followupLatest.WakeWords = nil
		s.followupLatest.ResponseDecisionTargetAliases = nil
		s.followupLatest.ResponseDecisionTargetSpeaker = "智能体"
		frame.Attributes["wake_word"] = "小星小星"
	}
	body, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	if !s.handleDeviceObservationFrame(body) || len(s.deviceEventsQueue) != 1 {
		t.Fatal("trusted wake did not enter event plane")
	}
	wakeText := "大圣大圣。"
	if deviceIdentity {
		wakeText = "小星小星。"
	}
	if !s.phase6StandaloneVocative(wakeText) || s.phase6StandaloneVocative(wakeText+"帮我做点事") {
		t.Fatal("standalone wake distinction lost")
	}
	for _, tc := range []struct {
		id, text string
	}{
		{"wake-only", wakeText},
		{"command", "帮我用故事机播放一个故事。"},
	} {
		turn := phase6.RuntimeTurn{ClientTurnID: tc.id, Text: tc.text, ConnectionEpoch: 2, AudioEpoch: 1}
		input := &phase6FinalASRInput{ReceivedAt: time.Now()}
		future := s.beginPhase6ResponseDecision(t.Context(), turn, input)
		verdict, err := future.await(t.Context())
		if err != nil || !verdict.Speak {
			t.Fatalf("%s rejected after valid wake: %+v %v", tc.id, verdict, err)
		}
		if s.beginPhase6ResponseDecision(t.Context(), turn, input) != future {
			t.Fatal("duplicate ASR created another response decision")
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("wake-directed command unnecessarily called Fast Decide %d times", requests.Load())
	}
	// The grant is single-use; it must not admit arbitrary subsequent speech.
	verdict, err := s.beginPhase6ResponseDecision(t.Context(), phase6.RuntimeTurn{ClientTurnID: "ambient", Text: "小周帮我开窗", ConnectionEpoch: 2}, nil).await(t.Context())
	if err != nil || verdict.Speak || requests.Load() != 1 {
		t.Fatalf("ambient gate was disabled: %+v %v requests=%d", verdict, err, requests.Load())
	}
}

func TestPhase6WakeAdmissionBounds(t *testing.T) {
	now := time.UnixMilli(1789610881000)
	input := phase6FinalASRInput{ReceivedAt: now.Add(time.Second)}
	turn := phase6.RuntimeTurn{ClientTurnID: "command", Text: "把音量调小", ConnectionEpoch: 2, AudioEpoch: 3}
	valid := phase6WakeAdmission{eventID: "wake", epoch: 2, sequence: 4, audioEpoch: 3, receivedAt: now, expiresAt: now.Add(30 * time.Second)}
	for _, tc := range []struct {
		name string
		edit func(*phase6WakeAdmission, *phase6.RuntimeTurn, *phase6FinalASRInput)
	}{
		{"expired", func(w *phase6WakeAdmission, _ *phase6.RuntimeTurn, _ *phase6FinalASRInput) { w.expiresAt = now }},
		{"consumed", func(w *phase6WakeAdmission, _ *phase6.RuntimeTurn, _ *phase6FinalASRInput) { w.expiresAt = time.Time{} }},
		{"reconnected", func(w *phase6WakeAdmission, _ *phase6.RuntimeTurn, _ *phase6FinalASRInput) { w.epoch = 1 }},
		{"stale-control-turn", func(_ *phase6WakeAdmission, r *phase6.RuntimeTurn, _ *phase6FinalASRInput) { r.ConnectionEpoch = 1 }},
		{"old-audio", func(_ *phase6WakeAdmission, r *phase6.RuntimeTurn, _ *phase6FinalASRInput) { r.AudioEpoch = 2 }},
		{"queued-before-wake", func(_ *phase6WakeAdmission, _ *phase6.RuntimeTurn, i *phase6FinalASRInput) {
			i.ReceivedAt = now.Add(-time.Second)
		}},
		{"missing-time", func(_ *phase6WakeAdmission, _ *phase6.RuntimeTurn, i *phase6FinalASRInput) {
			i.ReceivedAt = time.Time{}
		}},
		{"empty", func(_ *phase6WakeAdmission, r *phase6.RuntimeTurn, _ *phase6FinalASRInput) { r.Text = " " }},
		{"non-owner", func(_ *phase6WakeAdmission, _ *phase6.RuntimeTurn, i *phase6FinalASRInput) {
			i.SpeechIdentityFinal = &speechidentityv1.RecognizeEvent{SpeakerWindows: []*speechidentityv1.SpeakerWindow{{Speaker: "NON_OWNER", StartTimeMs: 0, EndTimeMs: 100}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wake, request, asr := valid, turn, input
			tc.edit(&wake, &request, &asr)
			before := wake
			if reason := wake.admit(now, 2, request, &asr, nil); reason != "" || wake != before {
				t.Fatalf("invalid speech spent/admitted grant: %s %+v", reason, wake)
			}
		})
	}
	if reason := valid.admit(now, 2, turn, &input, nil); reason != "DEVICE_WAKE_COMMAND" {
		t.Fatalf("valid generic device instruction rejected: %s", reason)
	}
}

func TestPhase6WakeAdmissionReplayAndConcurrentUse(t *testing.T) {
	s := responseTestSession(t, "saa", "")
	s.controlEpoch = 2
	now := time.Now()
	frame := observationTestFrame()
	frame.ControlSessionID = s.ID
	s.recordPhase6WakeAdmission(frame, now)
	var admitted atomic.Int32
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			s.phase6Response.mu.Lock()
			reason := s.phase6Response.wake.admit(now, 2, phase6.RuntimeTurn{Text: "查询进度", ConnectionEpoch: 2}, &phase6FinalASRInput{ReceivedAt: now}, nil)
			s.phase6Response.mu.Unlock()
			if reason != "" {
				admitted.Add(1)
			}
		})
	}
	group.Wait()
	if admitted.Load() != 1 {
		t.Fatalf("grant consumed %d times", admitted.Load())
	}
	for _, replay := range []deviceObservationFrame{frame, func() deviceObservationFrame { f := frame; f.Sequence++; return f }(), func() deviceObservationFrame { f := frame; f.ID = "older"; return f }()} {
		s.recordPhase6WakeAdmission(replay, now)
		if !s.phase6Response.wake.expiresAt.IsZero() {
			t.Fatal("replay re-armed consumed grant")
		}
	}
	frame.ID = "fresh-wake"
	frame.Sequence += 2
	s.recordPhase6WakeAdmission(frame, now)
	if s.phase6Response.wake.expiresAt.IsZero() {
		t.Fatal("new valid wake was lost")
	}
}

func TestPhase6DeviceWakeAliasOutlivesAttention(t *testing.T) {
	for _, lifetime := range []string{"consumed", "expired"} {
		t.Run(lifetime, func(t *testing.T) {
			requests := make(chan []string, 8)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Aliases []string `json:"target_aliases"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				requests <- body.Aliases
				_, _ = w.Write([]byte(`{"decision":"SILENT","should_speak":false}`))
			}))
			defer endpoint.Close()
			s := responseTestSession(t, "fastdecide", endpoint.URL)
			s.controlEpoch = 2
			s.followupLatest = followupWindowConfig{ResponseDecisionTargetSpeaker: "智能体", ResponseDecisionTargetSource: "generic_fallback"}
			decide := func(id, text string, epoch uint64, input *phase6FinalASRInput) phase6ResponseVerdict {
				t.Helper()
				verdict, err := s.beginPhase6ResponseDecision(t.Context(), phase6.RuntimeTurn{ClientTurnID: id, Text: text, ConnectionEpoch: epoch}, input).await(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return verdict
			}
			decide("prime", "你好", 2, nil)
			frame := observationTestFrame()
			frame.ControlSessionID = s.ID
			frame.Attributes["wake_word"] = "小星小星"
			s.recordPhase6WakeAdmission(frame, time.Now())
			if lifetime == "consumed" {
				if verdict := decide("body", "把音量调小", 2, &phase6FinalASRInput{ReceivedAt: time.Now()}); verdict.Reason != "DEVICE_WAKE_COMMAND" {
					t.Fatalf("attention not consumed: %+v", verdict)
				}
			} else {
				s.phase6Response.wake.expiresAt = time.Now().Add(-time.Second)
			}
			if !s.phase6StandaloneVocative("小星小星。") {
				t.Fatal("device address was discarded with attention grant")
			}
			if verdict := decide("addressed", "小星小星，继续做刚才的事", 2, nil); !verdict.Speak || verdict.Reason != "WAKE_ALIAS_MATCH" {
				t.Fatalf("explicit current-connection address rejected: %+v", verdict)
			}
			if verdict := decide("ambient", "小周帮我开窗", 2, nil); verdict.Speak {
				t.Fatalf("expired/consumed attention was extended: %+v", verdict)
			}
			if aliases := <-requests; !slices.Contains(aliases, "小星小星") {
				t.Fatalf("Fast Decide lost the known addressing alias: %+v", aliases)
			}
			if verdict := decide("stale-turn", "小星小星，做点事", 1, nil); verdict.Speak {
				t.Fatalf("old turn inherited current connection alias: %+v", verdict)
			}
			if aliases := <-requests; slices.Contains(aliases, "小星小星") {
				t.Fatal("stale turn was given current device alias")
			}
			s.controlEpoch = 3
			if s.phase6StandaloneVocative("小星小星。") {
				t.Fatal("old connection identity leaked across reconnect")
			}
			if verdict := decide("reconnected", "小星小星，做点事", 3, nil); verdict.Speak {
				t.Fatalf("old alias reused after reconnect: %+v", verdict)
			}
			if aliases := <-requests; slices.Contains(aliases, "小星小星") {
				t.Fatal("reconnected request reused old device alias")
			}
		})
	}
}

func TestPhase6DeviceWakeAliasConnectionAndSource(t *testing.T) {
	s := responseTestSession(t, "saa", "")
	s.controlEpoch = 2
	frame := observationTestFrame()
	frame.ControlSessionID = s.ID
	frame.Attributes["wake_word"] = "小星小星"
	s.recordPhase6WakeAdmission(frame, time.Now())
	frame.ID = "button-wake"
	frame.Sequence++
	frame.Attributes = map[string]string{"source": "button", "wake_word": "不可信的称呼"}
	s.recordPhase6WakeAdmission(frame, time.Now())
	if word := s.phase6DeviceWakeWord(); word != "小星小星" {
		t.Fatalf("non-keyword wake erased or replaced connection address: %q", word)
	}
	frame.ID = "keyword-change"
	frame.Sequence++
	frame.Attributes = map[string]string{"source": "keyword", "wake_word": "小月小月"}
	s.recordPhase6WakeAdmission(frame, time.Now())
	if word := s.phase6DeviceWakeWord(); word != "小月小月" {
		t.Fatalf("fresh valid keyword did not replace the known address: %q", word)
	}
	s.controlEpoch = 3
	frame.ID = "reconnected-button"
	frame.Sequence = 1
	frame.ConnectionEpoch = 3
	frame.Attributes = map[string]string{"source": "button"}
	s.recordPhase6WakeAdmission(frame, time.Now())
	if word := s.phase6DeviceWakeWord(); word != "" {
		t.Fatalf("button wake resurrected previous connection identity: %q", word)
	}
}
