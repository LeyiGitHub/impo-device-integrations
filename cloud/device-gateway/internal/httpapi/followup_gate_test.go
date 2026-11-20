package httpapi

import (
	"context"
	"io"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/observability"
)

func TestFollowupWindowStartsAtCompletedPlaybackAndUsesPercentage(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝", "蓝蓝")
	completedAt := time.Date(2026, 8, 18, 9, 0, 0, 0, time.UTC)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-1"), completedAt)
	if !session.startFollowupWindowAfterRun("run-1") {
		t.Fatal("completed playback did not start staged follow-up window")
	}

	session.followupGateMu.Lock()
	window := session.followupWindow
	session.followupGateMu.Unlock()
	if !window.StartedAt.Equal(completedAt) || !window.OpenUntil.Equal(completedAt.Add(12*time.Second)) ||
		!window.ExpiresAt.Equal(completedAt.Add(60*time.Second)) {
		t.Fatalf("window = %+v", window)
	}
}

func TestFollowupWindowSlidesOnAudioActivity(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	startedAt := time.Now().Add(-10 * time.Second)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-sliding"), startedAt)
	if !session.startFollowupWindowAfterRun("run-sliding") {
		t.Fatal("failed to start test follow-up window")
	}

	activityAt := time.Now()
	if !session.refreshFollowupWindowForAudio(activityAt, "downlink_tts_pcm") {
		t.Fatal("downlink audio did not refresh the follow-up window")
	}
	session.followupGateMu.Lock()
	window := session.followupWindow
	session.followupGateMu.Unlock()
	if window.ID != 1 || window.Generation != 1 {
		t.Fatalf("audio refresh replaced window identity: %+v", window)
	}
	if !window.StartedAt.Equal(activityAt) ||
		!window.OpenUntil.Equal(activityAt.Add(12*time.Second)) ||
		!window.ExpiresAt.Equal(activityAt.Add(60*time.Second)) {
		t.Fatalf("sliding window = %+v", window)
	}
	if session.refreshFollowupWindowForAudio(activityAt.Add(100*time.Millisecond), "downlink_tts_pcm") {
		t.Fatal("20 ms PCM cadence was not coalesced")
	}
}

func TestExpiredIdleWindowIsNotResurrectedByUplinkSpeech(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	startedAt := time.Now().Add(-61 * time.Second)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-expired"), startedAt)
	if !session.startFollowupWindowAfterRun("run-expired") {
		t.Fatal("failed to start expired test window")
	}

	if session.refreshFollowupWindowForAudio(time.Now(), "uplink_asr_partial") {
		t.Fatal("post-expiry uplink speech resurrected an idle follow-up window")
	}
}

func TestDownlinkAudioCarriesInFlightWindowAcrossOldDeadline(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	startedAt := time.Now().Add(-61 * time.Second)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-long-output"), startedAt)
	if !session.startFollowupWindowAfterRun("run-long-output") {
		t.Fatal("failed to start long-output test window")
	}

	activityAt := time.Now()
	if !session.refreshFollowupWindowForAudio(activityAt, "downlink_tts_pcm") {
		t.Fatal("active downlink did not carry the window across its old deadline")
	}
	if got := session.followupWindow.ExpiresAt; !got.Equal(activityAt.Add(60 * time.Second)) {
		t.Fatalf("expires at %s, want %s", got, activityAt.Add(60*time.Second))
	}
}

func TestFollowupRunTerminalWaitsForEveryLocalDeliveryDrain(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	quick := followupLocalDrainTTS("run-join", "quick")
	main := followupLocalDrainTTS("run-join", "main")
	session.expectFollowupLocalDrain(quick)
	session.expectFollowupLocalDrain(main)
	session.markFollowupRunCompleted("run-join", time.Now())

	if !session.followupRunAwaitingLocalDrain("run-join") {
		t.Fatal("Run terminal did not retain its pending local drains")
	}
	quickAt := time.Date(2026, 8, 21, 9, 0, 0, 0, time.UTC)
	session.completeFollowupLocalDrain(quick, quickAt)
	if session.followupWindow.Config.Enabled {
		t.Fatal("Quick drain started the follow-up window while Main was pending")
	}
	mainAt := quickAt.Add(2 * time.Second)
	session.completeFollowupLocalDrain(main, mainAt)
	if !session.followupWindow.Config.Enabled || !session.followupWindow.StartedAt.Equal(mainAt) {
		t.Fatalf("final local drain did not start the window: %+v", session.followupWindow)
	}
}

func TestFollowupLocalDrainBeforeRunTerminalStillConverges(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	tts := followupLocalDrainTTS("run-reversed", "only")
	drainedAt := time.Date(2026, 8, 21, 9, 0, 0, 0, time.UTC)
	session.expectFollowupLocalDrain(tts)
	session.completeFollowupLocalDrain(tts, drainedAt)
	if session.followupWindow.Config.Enabled {
		t.Fatal("local drain started a window before Run terminal")
	}
	session.markFollowupRunCompleted("run-reversed", drainedAt.Add(time.Millisecond))
	if session.followupRunAwaitingLocalDrain("run-reversed") ||
		!session.startFollowupWindowAfterRun("run-reversed") {
		t.Fatal("Run terminal did not join the already-completed local drain")
	}
	if !session.followupWindow.StartedAt.Equal(drainedAt) {
		t.Fatalf("window anchor = %s, want local drain %s", session.followupWindow.StartedAt, drainedAt)
	}
}

func TestFollowupGateOpenGuardedAndInFlightAdmission(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)

	open := session.decideFollowupGate("帮我看天气", startedAt.Add(11*time.Second), startedAt.Add(11*time.Second))
	if open.Action != followupGateAdmit || open.Phase != "OPEN" || open.ModelText != "帮我看天气" {
		t.Fatalf("open decision = %+v", open)
	}
	assertFollowupInFlightPhase(t, session, "OPEN")
	session.settleFollowupRunWithoutPlayback("", "test")
	assertFollowupInFlightPhase(t, session, "")

	guarded := session.decideFollowupGate("帮我看天气", startedAt.Add(13*time.Second), startedAt.Add(13*time.Second))
	if guarded.Action != followupGateAdmit || guarded.Reason != "guarded_turn_admission" {
		t.Fatalf("guarded decision = %+v", guarded)
	}
	session.settleFollowupRunWithoutPlayback("", "test")

	matched := session.decideFollowupGate("小蓝，帮我看天气", startedAt.Add(14*time.Second), startedAt.Add(14*time.Second))
	if matched.Action != followupGateAdmit || matched.ModelText != "小蓝，帮我看天气" || !matched.WakeWordMatched {
		t.Fatalf("matched decision = %+v", matched)
	}
	assertFollowupInFlightPhase(t, session, "GUARDED")
	bargeIn := session.decideFollowupGate("再看一下明天", startedAt.Add(15*time.Second), startedAt.Add(15*time.Second))
	if bargeIn.Action != followupGateAdmit || bargeIn.Phase != "IN_FLIGHT" || bargeIn.Reason != "in_flight_turn_decision" {
		t.Fatalf("in-flight decision = %+v", bargeIn)
	}
}

func TestFollowupExistingInFlightSurvivesRejectedSecondaryAdmission(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	first := session.decideFollowupGate("帮我看天气", startedAt.Add(5*time.Second), startedAt.Add(5*time.Second))
	if first.Action != followupGateAdmit || !first.AcquiredInFlight {
		t.Fatalf("first admission = %+v", first)
	}
	secondary := session.decideFollowupGate("播报回声片段", startedAt.Add(6*time.Second), startedAt.Add(6*time.Second))
	if secondary.Action != followupGateAdmit || secondary.AcquiredInFlight {
		t.Fatalf("secondary admission = %+v", secondary)
	}
	session.abortNewFollowupAdmission("active_turn_not_superseded", secondary)
	assertFollowupInFlightPhase(t, session, "OPEN")
}

func TestFollowupPlaybackControlWaitsForEasyTurnConfirmation(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	session := followupTestSession()
	session.Context = context.Background()
	session.ID = "followup-control-awaits-easy-turn"
	session.server = server
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	now := time.Now()
	session.followupGateMu.Lock()
	session.followupWindow = followupWindow{
		ID: 1, Generation: 1, Config: cloneFollowupWindowConfig(session.followupLatest),
		StartedAt: now.Add(-20 * time.Second), OpenUntil: now.Add(-8 * time.Second), ExpiresAt: now.Add(40 * time.Second),
	}
	session.followupGateMu.Unlock()
	session.agentStateMu.Lock()
	session.playbackSuppressFrom = now.Add(-time.Second)
	session.playbackSuppressUntil = now.Add(time.Minute)
	session.playbackGuardText = "你说的终了是指什么"
	session.agentStateMu.Unlock()

	unconfirmed := session.decideFollowupGateWithEasyTurn("停一下", now, now, false)
	if unconfirmed.Action != followupGateSilent || unconfirmed.Reason != "control_command_awaiting_easy_turn" {
		t.Fatalf("unconfirmed playback command = %+v", unconfirmed)
	}
	confirmed := session.decideFollowupGateWithEasyTurn("停一下", now, now, true)
	if confirmed.Action != followupGateEnd || confirmed.Reason != "stop_command_in_guarded" {
		t.Fatalf("confirmed playback command = %+v", confirmed)
	}
}

func TestFollowupGateMatchesDynamicWakeWordAtEitherBoundary(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	startedAt = startedAt.Add(20 * time.Second)

	prefix := session.decideFollowupGate("蓝蓝，播放音乐", startedAt, startedAt)
	if prefix.Action != followupGateAdmit || prefix.ModelText != "蓝蓝，播放音乐" {
		t.Fatalf("prefix decision = %+v", prefix)
	}
	session.settleFollowupRunWithoutPlayback("", "test")

	suffix := session.decideFollowupGate("播放音乐，小蓝", startedAt.Add(time.Second), startedAt.Add(time.Second))
	if suffix.Action != followupGateAdmit || suffix.ModelText != "播放音乐，小蓝" {
		t.Fatalf("suffix decision = %+v", suffix)
	}
	session.settleFollowupRunWithoutPlayback("", "test")

	middle := session.decideFollowupGate("介绍一下小蓝这个名字", startedAt.Add(2*time.Second), startedAt.Add(2*time.Second))
	if middle.Action != followupGateAdmit || middle.WakeWordMatched {
		t.Fatalf("middle decision = %+v", middle)
	}
}

func TestFollowupGateMatchesNaturalDynamicWakeWordAddress(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "悟空", "大圣")
	startedAt := time.Date(2026, 8, 18, 9, 0, 0, 0, time.UTC)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-natural-wake"), startedAt)
	if !session.startFollowupWindowAfterRun("run-natural-wake") {
		t.Fatal("failed to start natural wake-word test window")
	}

	tests := []struct {
		text          string
		wantModelText string
		wantForm      string
		wantFillers   int
		wantParticles int
	}{
		{text: "哎悟空，你讲个笑话吧", wantModelText: "你讲个笑话吧", wantForm: "vocative_prefix", wantFillers: 1},
		{text: "那个悟空啊，你讲个笑话吧", wantModelText: "你讲个笑话吧", wantForm: "vocative_prefix", wantFillers: 1, wantParticles: 1},
		{text: "诶，那个，大圣呀，帮我看看天气", wantModelText: "帮我看看天气", wantForm: "vocative_prefix", wantFillers: 2, wantParticles: 1},
		{text: "悟空啊你讲个笑话吧", wantModelText: "你讲个笑话吧", wantForm: "direct_prefix", wantParticles: 1},
		{text: "悟空你还在听吗", wantModelText: "你还在听吗", wantForm: "direct_prefix"},
		{text: "你讲个笑话吧，悟空啊", wantModelText: "你讲个笑话吧", wantForm: "direct_suffix", wantParticles: 1},
	}
	guardedAt := startedAt.Add(20 * time.Second)
	for index, test := range tests {
		at := guardedAt.Add(time.Duration(index) * time.Second)
		decision := session.decideFollowupGate(test.text, at, at)
		if decision.Action != followupGateAdmit || !decision.WakeWordMatched ||
			decision.ModelText != test.text || decision.WakeWordMatchForm != test.wantForm ||
			decision.WakeWordLeadingFillers != test.wantFillers ||
			decision.WakeWordTrailingParticles != test.wantParticles {
			t.Errorf("%q decision = %+v", test.text, decision)
		}
		session.settleFollowupRunWithoutPlayback("", "test")
	}

	for index, text := range []string{"我喜欢孙悟空这个角色", "那个电影里的悟空很有趣"} {
		at := guardedAt.Add(time.Duration(len(tests)+index) * time.Second)
		decision := session.decideFollowupGate(text, at, at)
		if decision.Action != followupGateAdmit || decision.WakeWordMatched {
			t.Errorf("middle mention %q decision = %+v", text, decision)
		}
		session.settleFollowupRunWithoutPlayback("", "test")
	}

	wakeOnlyAt := guardedAt.Add(10 * time.Second)
	wakeOnly := session.decideFollowupGate("那个悟空啊", wakeOnlyAt, wakeOnlyAt)
	if wakeOnly.Action != followupGateSilent || wakeOnly.Reason != "empty_after_wake_word" || !wakeOnly.WakeWordMatched {
		t.Fatalf("wake-only decision = %+v", wakeOnly)
	}
	assertFollowupInFlightPhase(t, session, "")
}

func TestFollowupExplicitEndIsStrictAndDoesNotRequireWakeWord(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	at := startedAt.Add(30 * time.Second)

	ended := session.decideFollowupGate("结束对话吧", at, at)
	if ended.Action != followupGateEnd || ended.Reason != "explicit_end_command" {
		t.Fatalf("end decision = %+v", ended)
	}
	ended = session.decideFollowupGate("小蓝，停止聆听", at, at)
	if ended.Action != followupGateEnd {
		t.Fatalf("wake-prefixed end decision = %+v", ended)
	}
	ended = session.decideFollowupGate("关闭连续对话", startedAt.Add(time.Second), startedAt.Add(time.Second))
	if ended.Action != followupGateEnd {
		t.Fatalf("open-phase hard end decision = %+v", ended)
	}

	for _, text := range []string{"不要结束对话", "怎么才能结束对话", "他说要结束对话"} {
		decision := session.decideFollowupGate(text, at, at)
		if decision.Action != followupGateAdmit {
			t.Fatalf("%q decision = %+v", text, decision)
		}
		session.settleFollowupRunWithoutPlayback("", "test")
	}
}

func TestFollowupRestCommandRequiresWholeUtterance(t *testing.T) {
	for _, words := range [][]string{nil, {"你好小聆"}, {"云宝"}, {"小云宝"}} {
		for _, text := range []string{"云宝，休息吧。", "云宝 休息吧！", "休息吧"} {
			if !explicitFollowupEnd(text, words) {
				t.Errorf("rest command rejected: %q, wake words=%v", text, words)
			}
		}
		for _, text := range []string{
			"休息", "云宝", "云宝休息", "不要休息吧", "云宝，不要休息吧",
			"云宝休息吧是什么意思", "他说云宝休息吧", "请说云宝休息吧",
			"云宝休息吧，等一下继续讲", "我去休息吧", "我们休息吧",
		} {
			if explicitFollowupEnd(text, words) {
				t.Errorf("ordinary speech treated as end: %q, wake words=%v", text, words)
			}
		}
	}
	if !explicitFollowupEnd("小云宝，休息吧。", []string{"小云宝"}) {
		t.Fatal("configured name was not stripped")
	}
}

func TestFollowupStopCommandEscalatesOpenWindowWithoutResettingDeadline(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	session.followupGateMu.Lock()
	original := session.followupWindow
	session.followupGateMu.Unlock()

	decision := session.decideFollowupGate("别说了", startedAt.Add(5*time.Second), startedAt.Add(5*time.Second))
	if decision.Action != followupGateEscalate || decision.Reason != "stop_command_escalated" || decision.Phase != "OPEN" {
		t.Fatalf("first stop decision = %+v", decision)
	}
	session.followupGateMu.Lock()
	escalated := session.followupWindow
	session.followupGateMu.Unlock()
	if !escalated.ForcedGuarded || escalated.InFlight {
		t.Fatalf("escalated window = %+v", escalated)
	}
	if escalated.ID != original.ID || escalated.Generation != original.Generation ||
		!escalated.StartedAt.Equal(original.StartedAt) || !escalated.ExpiresAt.Equal(original.ExpiresAt) {
		t.Fatalf("stop command reset the window: before=%+v after=%+v", original, escalated)
	}
	if !session.followupGateAllowsEarlyBargeIn(startedAt.Add(6 * time.Second)) {
		t.Fatal("normal turn admission unexpectedly blocked early physical barge-in")
	}

	ordinary := session.decideFollowupGate("继续讲", startedAt.Add(6*time.Second), startedAt.Add(6*time.Second))
	if ordinary.Action != followupGateAdmit || ordinary.Phase != "GUARDED" {
		t.Fatalf("ordinary speech after escalation = %+v", ordinary)
	}
	session.settleFollowupRunWithoutPlayback("", "test")
	wake := session.decideFollowupGate("小蓝，继续讲", startedAt.Add(7*time.Second), startedAt.Add(7*time.Second))
	if wake.Action != followupGateAdmit || wake.ModelText != "小蓝，继续讲" {
		t.Fatalf("wake speech after escalation = %+v", wake)
	}
}

func TestFollowupRepeatedStopCommandEndsGuardedWindow(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	first := session.decideFollowupGate("闭嘴", startedAt.Add(time.Second), startedAt.Add(time.Second))
	if first.Action != followupGateEscalate {
		t.Fatalf("first stop decision = %+v", first)
	}
	second := session.decideFollowupGate("我不想听了", startedAt.Add(2*time.Second), startedAt.Add(2*time.Second))
	if second.Action != followupGateEnd || second.Reason != "repeated_stop_command" || second.Phase != "GUARDED" {
		t.Fatalf("second stop decision = %+v", second)
	}
}

func TestFollowupStopDuringOpenOriginInFlightEscalatesAfterOpenDeadline(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	admitted := session.decideFollowupGate("帮我讲个故事", startedAt.Add(time.Second), startedAt.Add(time.Second))
	if admitted.Action != followupGateAdmit || admitted.Phase != "OPEN" {
		t.Fatalf("open admission = %+v", admitted)
	}
	assertFollowupInFlightPhase(t, session, "OPEN")

	// The response is still being generated or played after the clock has
	// crossed OpenUntil. It still belongs to the OPEN admission.
	stop := session.decideFollowupGate("别说了", startedAt.Add(14*time.Second), startedAt.Add(14*time.Second))
	if stop.Action != followupGateEscalate || stop.Reason != "stop_command_escalated" || stop.Phase != "OPEN" {
		t.Fatalf("late stop decision = %+v", stop)
	}
	assertFollowupInFlightPhase(t, session, "")
	session.followupGateMu.Lock()
	forcedGuarded := session.followupWindow.ForcedGuarded
	session.followupGateMu.Unlock()
	if !forcedGuarded {
		t.Fatal("late OPEN stop did not force the active window into GUARDED")
	}
}

func TestFollowupStopDuringGuardedOriginInFlightEndsWindow(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	admitted := session.decideFollowupGate("小蓝，继续讲", startedAt.Add(20*time.Second), startedAt.Add(20*time.Second))
	if admitted.Action != followupGateAdmit || admitted.Phase != "GUARDED" {
		t.Fatalf("guarded admission = %+v", admitted)
	}
	assertFollowupInFlightPhase(t, session, "GUARDED")

	stop := session.decideFollowupGate("别说了", startedAt.Add(21*time.Second), startedAt.Add(21*time.Second))
	if stop.Action != followupGateEnd || stop.Reason != "stop_command_in_guarded" || stop.Phase != "GUARDED" {
		t.Fatalf("guarded in-flight stop decision = %+v", stop)
	}
}

func TestFollowupPlaybackInterruptionResetsWindowAndSurvivesCancelledRunRace(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	oldRunID := "run-interrupted-by-easy-turn"
	admitted := session.decideFollowupGate("查一下天气", startedAt.Add(time.Second), startedAt.Add(time.Second))
	if admitted.Action != followupGateAdmit || admitted.Phase != "OPEN" {
		t.Fatalf("original admission = %+v", admitted)
	}
	session.followupGateMu.Lock()
	previous := session.followupWindow
	session.followupGateMu.Unlock()

	interruptedAt := startedAt.Add(14 * time.Second)
	if !session.resetFollowupWindowAfterPlaybackInterruption(interruptedAt, 17, 3, oldRunID) {
		t.Fatal("Easy-Turn interruption did not reset follow-up window")
	}
	session.followupGateMu.Lock()
	reset := session.followupWindow
	interruption := session.followupPlaybackInterruption
	session.followupGateMu.Unlock()
	if reset.ID == previous.ID || !reset.StartedAt.Equal(interruptedAt) ||
		!reset.OpenUntil.Equal(interruptedAt.Add(12*time.Second)) ||
		!reset.ExpiresAt.Equal(interruptedAt.Add(60*time.Second)) {
		t.Fatalf("reset window = %+v, previous = %+v", reset, previous)
	}
	if interruption.OriginPhase != "OPEN" || interruption.RunID != oldRunID {
		t.Fatalf("interruption = %+v", interruption)
	}

	// Reproduce the production ordering: the cancelled old Run settles before
	// its matching ASR final. It must not erase the replacement window.
	if session.startFollowupWindowAfterRun(oldRunID) {
		t.Fatal("interrupted old Run replaced the interruption-anchored window")
	}
	session.settleFollowupRunWithoutPlayback(oldRunID, "agent_terminal_cancelled")
	decision := session.decideFollowupGateWithEasyTurn(
		"查一下今天的天气", interruptedAt.Add(-300*time.Millisecond), interruptedAt.Add(400*time.Millisecond), true,
	)
	if decision.Action != followupGateAdmit || decision.Phase != "OPEN" ||
		decision.Reason != "playback_interrupted_open_phase" {
		t.Fatalf("matching ASR decision = %+v", decision)
	}
	assertFollowupInFlightPhase(t, session, "OPEN")

	// The device's cancellation callback is the final playback timestamp and
	// may arrive after ASR admission. Re-anchoring must preserve that admission.
	confirmedAt := interruptedAt.Add(800 * time.Millisecond)
	session.noteFollowupPlaybackTerminal(
		followupTestTTS(oldRunID), agentv1.PlaybackState_PLAYBACK_CANCELLED, confirmedAt,
	)
	session.followupGateMu.Lock()
	confirmed := session.followupWindow
	confirmedInterruption := session.followupPlaybackInterruption
	session.followupGateMu.Unlock()
	if !confirmed.StartedAt.Equal(confirmedAt) || !confirmed.OpenUntil.Equal(confirmedAt.Add(12*time.Second)) ||
		!confirmed.ExpiresAt.Equal(confirmedAt.Add(60*time.Second)) || !confirmed.InFlight {
		t.Fatalf("confirmed window = %+v", confirmed)
	}
	if !confirmedInterruption.PlaybackConfirmed || !confirmedInterruption.RunSettled {
		t.Fatalf("confirmed interruption = %+v", confirmedInterruption)
	}
}

func TestFollowupPlaybackInterruptionPreservesOriginPhaseForStopCommand(t *testing.T) {
	t.Run("open-origin escalates the replacement window", func(t *testing.T) {
		session, startedAt := followupStartedTestSession(t)
		admitted := session.decideFollowupGate("讲个故事", startedAt.Add(time.Second), startedAt.Add(time.Second))
		if admitted.Action != followupGateAdmit {
			t.Fatalf("original admission = %+v", admitted)
		}
		interruptedAt := startedAt.Add(14 * time.Second)
		if !session.resetFollowupWindowAfterPlaybackInterruption(interruptedAt, 21, 4, "run-open") {
			t.Fatal("failed to reset interrupted playback window")
		}
		stop := session.decideFollowupGateWithEasyTurn("别说了", interruptedAt, interruptedAt, true)
		if stop.Action != followupGateEscalate || stop.Phase != "OPEN" {
			t.Fatalf("open-origin stop = %+v", stop)
		}
		session.followupGateMu.Lock()
		window := session.followupWindow
		session.followupGateMu.Unlock()
		if !window.ForcedGuarded || !window.ExpiresAt.Equal(interruptedAt.Add(60*time.Second)) {
			t.Fatalf("escalated replacement window = %+v", window)
		}
	})

	t.Run("guarded-origin ends despite replacement open phase", func(t *testing.T) {
		session, startedAt := followupStartedTestSession(t)
		interruptedAt := startedAt.Add(20 * time.Second)
		if !session.resetFollowupWindowAfterPlaybackInterruption(interruptedAt, 22, 5, "run-guarded") {
			t.Fatal("failed to reset interrupted playback window")
		}
		stop := session.decideFollowupGateWithEasyTurn("别说了", interruptedAt, interruptedAt, true)
		if stop.Action != followupGateEnd || stop.Phase != "GUARDED" || stop.Reason != "stop_command_in_guarded" {
			t.Fatalf("guarded-origin stop = %+v", stop)
		}
	})
}

func TestFollowupInitialPlaybackInterruptionStartsWindowFromLatestConfig(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	interruptedAt := time.Date(2026, 8, 18, 10, 0, 0, 0, time.UTC)
	if !session.resetFollowupWindowAfterPlaybackInterruption(interruptedAt, 31, 6, "initial-run") {
		t.Fatal("initial interrupted response did not create a follow-up window")
	}
	session.followupGateMu.Lock()
	window := session.followupWindow
	interruption := session.followupPlaybackInterruption
	session.followupGateMu.Unlock()
	if !window.StartedAt.Equal(interruptedAt) || window.Config.Revision != 18 || interruption.OriginPhase != "OPEN" {
		t.Fatalf("initial interrupted window=%+v interruption=%+v", window, interruption)
	}
}

func TestFollowupStopCommandEndsNaturallyGuardedWindow(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	at := startedAt.Add(20 * time.Second)
	decision := session.decideFollowupGate("好了别说了", at, at)
	if decision.Action != followupGateEnd || decision.Reason != "stop_command_in_guarded" || decision.Phase != "GUARDED" {
		t.Fatalf("guarded stop decision = %+v", decision)
	}
}

func TestFollowupStopCommandsUseStrictWholeUtteranceMatching(t *testing.T) {
	strong := []string{
		"别说了", "好了别说了", "好啦别说了", "你别说了", "你先别说了", "先别说了",
		"不要再说了", "别再说了", "闭嘴", "你闭嘴", "先闭嘴", "我不想听你说话了",
		"不想听你说话了", "我不想听了", "不想听了", "小蓝，别说了吧", "别说了，小蓝",
	}
	for _, text := range strong {
		if !explicitFollowupStop(text, []string{"小蓝"}, false) {
			t.Errorf("strong stop command %q did not match", text)
		}
	}
	for _, text := range []string{
		"不要停下来", "他说让我闭嘴", "为什么会说别说了", "播放《闭嘴》", "别说了继续讲",
		"好了", "行了", "我不想听音乐了", "等一下我还有问题",
	} {
		if explicitFollowupStop(text, []string{"小蓝"}, true) {
			t.Errorf("non-command utterance %q unexpectedly matched", text)
		}
	}
}

func TestFollowupAmbiguousStopCommandsRequireActiveOrRecentPlayback(t *testing.T) {
	for _, text := range []string{"停下来", "停一下", "先停一下", "暂停一下", "停一停", "等一下", "等一等", "等等"} {
		if explicitFollowupStop(text, nil, false) {
			t.Errorf("ambiguous command %q matched without playback", text)
		}
		if !explicitFollowupStop(text, nil, true) {
			t.Errorf("ambiguous command %q did not match during playback", text)
		}
	}
}

func TestFollowupAmbiguousStopDecisionUsesRecentPlaybackContext(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	now := startedAt.Add(4 * time.Second)
	session.agentStateMu.Lock()
	session.playbackSuppressUntil = now.Add(-time.Second)
	session.agentStateMu.Unlock()
	decision := session.decideFollowupGate("等一下", now, now)
	if decision.Action != followupGateEscalate {
		t.Fatalf("recent-playback ambiguous stop decision = %+v", decision)
	}

	idleSession, idleStartedAt := followupStartedTestSession(t)
	idleNow := idleStartedAt.Add(4 * time.Second)
	idleSession.agentStateMu.Lock()
	idleSession.playbackSuppressUntil = idleNow.Add(-followupAmbiguousStopPlaybackGrace - time.Millisecond)
	idleSession.agentStateMu.Unlock()
	idleDecision := idleSession.decideFollowupGate("等一下", idleNow, idleNow)
	if idleDecision.Action != followupGateAdmit || idleDecision.Reason != "open_phase" {
		t.Fatalf("idle ambiguous utterance should follow existing open flow: %+v", idleDecision)
	}
}

func TestFollowupEscalationInvalidatesInterruptedRunPlayback(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	runID := "run-being-stopped"
	session.followupGateMu.Lock()
	session.followupPlaybackCompleted[runID] = followupCompletedPlayback{
		At: startedAt.Add(2 * time.Second), Config: cloneFollowupWindowConfig(session.followupWindow.Config),
	}
	session.followupGateMu.Unlock()
	session.agentStateMu.Lock()
	session.agentRunID = runID
	session.agentGeneration = 7
	session.agentStateMu.Unlock()

	decision := session.decideFollowupGate("别说了", startedAt.Add(3*time.Second), startedAt.Add(3*time.Second))
	if decision.Action != followupGateEscalate {
		t.Fatalf("stop decision = %+v", decision)
	}
	session.escalateFollowupToGuarded("test", "utterance-1")
	session.agentStateMu.Lock()
	interruptedRunID := session.playbackInterruptedRunID
	session.agentStateMu.Unlock()
	if interruptedRunID != runID {
		t.Fatalf("interrupted run fence = %q, want %q", interruptedRunID, runID)
	}
	if session.startFollowupWindowAfterRun(runID) {
		t.Fatal("interrupted run playback reset the follow-up window")
	}
	session.followupGateMu.Lock()
	window := session.followupWindow
	session.followupGateMu.Unlock()
	if !window.ForcedGuarded || !window.ExpiresAt.Equal(startedAt.Add(60*time.Second)) {
		t.Fatalf("window after interrupted run = %+v", window)
	}
}

func TestFollowupConfigRefreshIsFrozenUntilNextCompletedPlayback(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	applyFollowupTestConfig(session, 19, 120, 50, "新名字")

	session.followupGateMu.Lock()
	current := session.followupWindow
	session.followupGateMu.Unlock()
	if current.Config.Revision != 18 || current.Config.WakeWords[0] != "小蓝" ||
		!current.ExpiresAt.Equal(startedAt.Add(60*time.Second)) {
		t.Fatalf("active window changed after refresh: %+v", current)
	}

	completedAt := startedAt.Add(40 * time.Second)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-2"), completedAt)
	if !session.startFollowupWindowAfterRun("run-2") {
		t.Fatal("new completed playback did not consume latest config")
	}
	session.followupGateMu.Lock()
	next := session.followupWindow
	session.followupGateMu.Unlock()
	if next.Config.Revision != 19 || next.Config.WakeWords[0] != "新名字" ||
		!next.OpenUntil.Equal(completedAt.Add(60*time.Second)) || !next.ExpiresAt.Equal(completedAt.Add(120*time.Second)) {
		t.Fatalf("next window = %+v", next)
	}
}

func TestFollowupPlaybackCompletionFreezesConfigBeforeTerminalDelivery(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "旧名字")
	completedAt := time.Date(2026, 8, 18, 9, 0, 0, 0, time.UTC)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-1"), completedAt)

	// Runtime terminal delivery can trail the physical completion callback.
	// A refresh in that gap belongs to the following window, not this one.
	applyFollowupTestConfig(session, 19, 120, 50, "新名字")
	if !session.startFollowupWindowAfterRun("run-1") {
		t.Fatal("completed playback did not start a window")
	}
	session.followupGateMu.Lock()
	window := session.followupWindow
	session.followupGateMu.Unlock()
	if window.Config.Revision != 18 || window.Config.WakeWords[0] != "旧名字" ||
		!window.OpenUntil.Equal(completedAt.Add(12*time.Second)) || !window.ExpiresAt.Equal(completedAt.Add(60*time.Second)) {
		t.Fatalf("window = %+v", window)
	}
}

func TestFollowupWindowDoesNotStartWithoutCompletedPlayback(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	if session.startFollowupWindowAfterRun("run-without-playback") {
		t.Fatal("run without completed playback started a window")
	}
	decision := session.decideFollowupGate("普通问题", time.Now(), time.Now())
	if decision.Action != followupGateBypass {
		t.Fatalf("decision without active window = %+v", decision)
	}
}

func TestFollowupWindowDoesNotResetWhenAnyRunPlaybackIsCancelled(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	completedAt := time.Date(2026, 8, 18, 9, 0, 0, 0, time.UTC)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-interrupted"), completedAt)
	session.noteFollowupPlaybackTerminal(
		followupTestTTS("run-interrupted"), agentv1.PlaybackState_PLAYBACK_CANCELLED, completedAt.Add(time.Second),
	)
	if session.startFollowupWindowAfterRun("run-interrupted") {
		t.Fatal("cancelled multi-part playback reset the staged window")
	}
}

func TestFollowupNormalPhaseAllowsEarlyPhysicalBargeIn(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	if !session.followupGateAllowsEarlyBargeIn(startedAt.Add(5 * time.Second)) {
		t.Fatal("open phase unexpectedly blocked early barge-in")
	}
	if !session.followupGateAllowsEarlyBargeIn(startedAt.Add(20 * time.Second)) {
		t.Fatal("normal turn admission blocked early barge-in")
	}
	decision := session.decideFollowupGate("小蓝，继续", startedAt.Add(20*time.Second), startedAt.Add(20*time.Second))
	if decision.Action != followupGateAdmit || !session.followupGateAllowsEarlyBargeIn(startedAt.Add(20*time.Second)) {
		t.Fatalf("direct-address decision did not retain barge-in: %+v", decision)
	}
}

func TestFollowupConversationEndFencesLatePlaybackUntilNewCapture(t *testing.T) {
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	completedAt := time.Date(2026, 8, 18, 9, 0, 0, 0, time.UTC)
	session.markFollowupConversationEnded()
	session.noteFollowupPlaybackCompleted(followupTestTTS("late-run"), completedAt)
	if session.startFollowupWindowAfterRun("late-run") {
		t.Fatal("late playback reopened an explicitly ended conversation")
	}

	session.clearFollowupConversationEndedFence()
	session.noteFollowupPlaybackCompleted(followupTestTTS("new-run"), completedAt.Add(time.Minute))
	if !session.startFollowupWindowAfterRun("new-run") {
		t.Fatal("new external capture did not clear conversation-end fence")
	}
}

func TestFreshCaptureResetPreservesUnexpiredFollowupPhases(t *testing.T) {
	session, startedAt := followupStartedTestSession(t)
	if session.clearExpiredFollowupWindowForFreshCapture(startedAt.Add(5 * time.Second)) {
		t.Fatal("fresh capture cleared OPEN follow-up window")
	}
	if session.clearExpiredFollowupWindowForFreshCapture(startedAt.Add(20 * time.Second)) {
		t.Fatal("fresh capture cleared GUARDED follow-up window")
	}

	session.followupGateMu.Lock()
	window := session.followupWindow
	session.followupGateMu.Unlock()
	if !window.Config.Enabled || window.ID == 0 || !window.ExpiresAt.Equal(startedAt.Add(60*time.Second)) {
		t.Fatalf("unexpired follow-up window changed: %+v", window)
	}
}

func followupStartedTestSession(t *testing.T) (*Session, time.Time) {
	t.Helper()
	session := followupTestSession()
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝", "蓝蓝")
	startedAt := time.Date(2026, 8, 18, 9, 0, 0, 0, time.UTC)
	session.noteFollowupPlaybackCompleted(followupTestTTS("run-1"), startedAt)
	if !session.startFollowupWindowAfterRun("run-1") {
		t.Fatal("failed to start test follow-up window")
	}
	return session, startedAt
}

func followupTestSession() *Session {
	return &Session{
		interactionKnown:          true,
		interactionContinuous:     true,
		interactionMode:           "full_duplex",
		followupPlaybackCompleted: make(map[string]followupCompletedPlayback),
		followupPlaybackInvalid:   make(map[string]time.Time),
	}
}

func applyFollowupTestConfig(session *Session, revision int64, totalSeconds, openPercent int, wakeWords ...string) {
	wake := consumerRuntimeResolvedWakeWord{
		Enabled: true, Primary: wakeWords[0], Source: "persona_wake_words", ConfigRevision: revision,
	}
	if len(wakeWords) > 1 {
		wake.Aliases = append([]string(nil), wakeWords[1:]...)
	}
	session.applyLatestFollowupRuntimeConfig(revision, normalizedConsumerInteractionConfig{
		Mode: "full_duplex", FollowupIdleSeconds: totalSeconds,
		FollowupPolicyMode: followupPolicyStagedWakeWord, FollowupOpenPercent: openPercent,
	}, wake)
}

func followupTestTTS(runID string) *agentv1.TtsText {
	return &agentv1.TtsText{Execution: &agentv1.ExecutionRef{RunId: runID}}
}

func followupLocalDrainTTS(runID, deliveryID string) *agentv1.TtsText {
	return &agentv1.TtsText{
		DeliveryId: deliveryID,
		Execution:  &agentv1.ExecutionRef{RunId: runID},
	}
}

func assertFollowupInFlightPhase(t *testing.T, session *Session, want string) {
	t.Helper()
	session.followupGateMu.Lock()
	got := session.followupWindow.InFlightPhase
	session.followupGateMu.Unlock()
	if got != want {
		t.Fatalf("in-flight phase = %q, want %q", got, want)
	}
}
