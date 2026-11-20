package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"device-gateway/internal/attention"
	"device-gateway/internal/config"
	"device-gateway/internal/phase6"
)

// This gate controls publication, not capture, interruption or device state.
// History is ephemeral, independent of Runtime's durable conversation memory.
type phase6ResponseTurn struct {
	Speaker string `json:"speaker"`
	Text    string `json:"text"`
	key     string
}
type phase6ResponseState struct {
	mu                     sync.Mutex
	contextID              string
	history                []phase6ResponseTurn
	calls                  map[string]*phase6ResponseFuture
	order                  []string
	wake                   phase6WakeAdmission
	lastFastDecideChoice   string
	lastFastDecideSequence uint64
	nextDecisionSequence   uint64
}
type phase6ResponseVerdict struct {
	Speak            bool
	Provider, Reason string
	Evidence         attention.Evidence
}
type phase6ResponseFuture struct {
	inputText  string
	wakeReason string
	kws        *phase6KWSTurn
	sequence   uint64
	done       chan struct{}
	verdict    phase6ResponseVerdict
}

func (f *phase6ResponseFuture) await(ctx context.Context) (phase6ResponseVerdict, error) {
	if err := ctx.Err(); err != nil {
		return phase6ResponseVerdict{}, err
	}
	if phase6KWSMatched(f.kws) {
		return phase6ResponseVerdict{Speak: true, Provider: "kws", Reason: "KWS_WAKE"}, nil
	}
	var hit <-chan struct{}
	if f.kws != nil {
		hit = f.kws.hit
	}
	select {
	case <-hit:
		return phase6ResponseVerdict{Speak: true, Provider: "kws", Reason: "KWS_WAKE"}, nil
	case <-ctx.Done():
		return phase6ResponseVerdict{}, ctx.Err()
	case <-f.done:
		if phase6KWSMatched(f.kws) {
			return phase6ResponseVerdict{Speak: true, Provider: "kws", Reason: "KWS_WAKE"}, nil
		}
		return f.verdict, nil
	}
}

// The explicit single-device uplink requires an affirmative admission verdict.
// Reuse the configured FastDecide endpoint only for that enabled target when
// ordinary response decisions are disabled; never mutate shared configuration.
func (s *Session) phase6ResponseDecisionConfig() config.Phase6Gateway {
	cfg := s.server.config.Phase6Gateway
	if s.ls26UplinkTarget() && s.server.config.LS26UplinkEnabled && (cfg.ResponseProvider == "" || cfg.ResponseProvider == "disabled") {
		cfg.ResponseProvider = "fastdecide"
	}
	return cfg
}

func (s *Session) beginPhase6ResponseDecision(ctx context.Context, turn phase6.RuntimeTurn, input *phase6FinalASRInput) *phase6ResponseFuture {
	cfg := s.phase6ResponseDecisionConfig()
	if cfg.ResponseProvider == "" || cfg.ResponseProvider == "disabled" {
		return nil
	}
	s.agentStateMu.Lock()
	contextID := firstNonEmpty(s.voiceConversationContextID, s.ID)
	s.followupGateMu.Lock()
	identity := s.followupLatest
	s.followupGateMu.Unlock()
	recallRoot := ""
	if r := s.phase6Recall; r != nil && r.clientTurnID == turn.ClientTurnID {
		recallRoot = r.rootClientTurnID
	}
	target := firstNonEmpty(identity.ResponseDecisionTargetSpeaker, "智能体")
	// Fast Decide requires an array for target_aliases. Preserve an empty,
	// non-nil slice so encoding/json emits [] instead of null when a new or
	// partially migrated profile has no aliases yet.
	aliases := append([]string{}, identity.ResponseDecisionTargetAliases...)
	names := phase6WakeKeywords(identity)
	s.agentStateMu.Unlock()
	var ticket *phase6KWSTurn
	if phase6TextDecisionProvider(cfg.ResponseProvider) && input != nil {
		ticket = s.bindPhase6KWSTurn(firstNonEmpty(recallRoot, turn.ClientTurnID), input.KWSAudioEnd)
	}
	connectionEpoch := s.currentControlEpoch()
	state := &s.phase6Response
	state.mu.Lock()
	defer state.mu.Unlock()
	if turn.ConnectionEpoch == connectionEpoch {
		if keyword := state.wake.knownWakeWord(connectionEpoch); keyword != "" && !slices.Contains(aliases, keyword) {
			aliases = append(aliases, keyword)
			names = append(names, keyword)
		}
	}
	if state.contextID != contextID || state.calls == nil {
		state.contextID = contextID
		state.history = nil
		state.calls = make(map[string]*phase6ResponseFuture)
		state.order = nil
		state.lastFastDecideChoice = ""
		state.lastFastDecideSequence = 0
		state.nextDecisionSequence = 0
	}
	key := firstNonEmpty(turn.ClientTurnID, turn.TurnID, turn.FinalTurnID)
	normalizedText := strings.TrimRight(strings.TrimSpace(turn.Text), "。．.")
	if old := state.calls[key]; old != nil && old.inputText == normalizedText {
		return old
	}
	inheritedWakeReason := ""
	if old := state.calls[key]; old != nil {
		inheritedWakeReason = old.wakeReason
	}
	historyKey := key
	if recallRoot != "" && recallRoot != key {
		historyKey = recallRoot
		if original := state.calls[recallRoot]; original != nil {
			// Physical/keyword wake grants the whole logical turn permission to speak.
			// A model verdict (including fail-open) belongs only to its text revision.
			inheritedWakeReason = original.wakeReason
			if !phase6TextDecisionProvider(cfg.ResponseProvider) || original.inputText == normalizedText {
				state.calls[key] = original
				state.order = append(state.order, key)
				if len(state.order) > 128 {
					delete(state.calls, state.order[0])
					state.order = state.order[1:]
				}
				for i := range state.history {
					if state.history[i].key == historyKey {
						state.history[i].Text = turn.Text
					}
				}
				s.server.trace(ctx, "FAST_DECIDE_TRACE reused", s.ID, map[string]any{"keyword": "FAST_DECIDE_TRACE", "phase": "reused", "client_turn_id": key, "root_client_turn_id": recallRoot, "reason": "unchanged_text_or_non_fastdecide"})
				return original
			}
		}
	}
	s.agentStateMu.Lock()
	touch := s.phase6TouchPending && s.phase6TouchContext == contextID
	wakeReason := s.phase6WakeReason
	s.phase6WakeReason = ""
	s.phase6TouchPending = false
	s.phase6TouchContext = ""
	s.agentStateMu.Unlock()
	first := len(state.order) == 0
	state.nextDecisionSequence++
	sequence := state.nextDecisionSequence
	previousFastDecideChoice := state.lastFastDecideChoice
	f := &phase6ResponseFuture{done: make(chan struct{}), inputText: normalizedText, kws: ticket, sequence: sequence}
	state.calls[key] = f
	if recallRoot != "" && recallRoot != key {
		state.calls[recallRoot] = f
	}
	state.order = append(state.order, key)
	if len(state.order) > 128 {
		delete(state.calls, state.order[0])
		state.order = state.order[1:]
	}
	replaced := false
	for i := range state.history {
		if state.history[i].key == historyKey {
			state.history[i].Text = turn.Text
			state.history[i].Speaker = s.phase6DecisionSpeaker(input)
			replaced = true
			break
		}
	}
	if !replaced {
		state.history = append(state.history, phase6ResponseTurn{Speaker: s.phase6DecisionSpeaker(input), Text: turn.Text, key: historyKey})
	}
	if len(state.history) > 16 {
		state.history = state.history[len(state.history)-16:]
	}
	history := append([]phase6ResponseTurn(nil), state.history...)
	if phase6TextDecisionProvider(cfg.ResponseProvider) && !cfg.SpeakerIdentityEnabled {
		for i := range history {
			if !strings.HasPrefix(history[i].key, "assistant:") {
				history[i].Speaker = "主人"
			}
		}
	}
	// Snapshot now, before Runtime submission, never wait for late predictions.
	evidence := attention.Evidence{Reason: "SAA_AUDIO_RANGE_MISSING"}
	if cfg.ResponseProvider == "saa" && input != nil && input.Attention != nil {
		evidence = input.Attention.Snapshot(input.AttentionKey, input.AudioStartMS, input.AudioEndMS)
	}
	bypass := ""
	if input != nil && input.ExplicitWakeAdmitted && s.phase6WakeRequired() && turn.ConnectionEpoch == connectionEpoch {
		bypass = "DEVICE_WAKE_COMMAND"
	} else if phase6KWSMatched(ticket) {
		bypass = "KWS_WAKE"
	} else if wake := state.wake.admit(time.Now(), connectionEpoch, turn, input, names); wake != "" {
		bypass = wake
	} else if inheritedWakeReason != "" {
		bypass = inheritedWakeReason
	} else if touch {
		bypass = firstNonEmpty(wakeReason, "TOUCH_ATTENTION")
	} else if phase6LocalWakeKeyword(turn.Text, names) != "" {
		bypass = "WAKE_ALIAS_MATCH"
	} else if first {
		bypass = "FIRST_WAKE_TURN"
	}
	switch bypass {
	case "KWS_WAKE", "ASR_KEYWORD_WAKE", "WAKE_ALIAS_MATCH", "TOUCH_ATTENTION", "FIRST_WAKE_TURN", "DEVICE_WAKE_COMMAND", "DEVICE_WAKE_VOCATIVE":
		f.wakeReason = bypass
	}
	go func() {
		verdict := phase6ResponseVerdict{Speak: true, Provider: cfg.ResponseProvider, Reason: bypass, Evidence: evidence}
		if bypass == "" {
			if cfg.ResponseProvider == "saa" {
				verdict.Reason = evidence.Reason
				verdict.Speak = !(evidence.Reason == "SAA_OK" && evidence.Class == 1)
			} else if cfg.ResponseProvider == "jev" {
				body, _ := json.Marshal(phase6JevRequest(cfg.JevModel, target, aliases, history))
				started := time.Now()
				s.server.trace(ctx, "JEV_DECIDE_TRACE request", s.ID, map[string]any{"client_turn_id": key, "request_json": string(body), "provider": "jev"})
				verdict.Speak, verdict.Reason = phase6CallJev(ctx, "https://openrouter.ai/api/alpha/decisions", cfg.JevAPIKey, body, cfg.JevTimeout, func(status int, response []byte) {
					s.server.trace(ctx, "JEV_DECIDE_TRACE response", s.ID, map[string]any{"client_turn_id": key, "http_status": status, "response_json": string(response), "elapsed_ms": time.Since(started).Milliseconds(), "provider": "jev"})
				})
			} else {
				request := map[string]any{"target_speaker": target, "target_aliases": aliases, "turns": history}
				if cfg.ResponseProvider == "fastdecide" && previousFastDecideChoice != "" {
					request["choice"] = previousFastDecideChoice
				}
				body, _ := json.Marshal(request)
				s.server.trace(ctx, "FAST_DECIDE_TRACE request", s.ID, map[string]any{"keyword": "FAST_DECIDE_TRACE", "phase": "request", "device_id": s.DeviceID, "client_turn_id": key, "request_json": string(body), "root_client_turn_id": recallRoot, "recalled": recallRoot != "" && recallRoot != key})
				verdict.Speak, verdict.Reason = phase6CallFastDecide(ctx, cfg.FastDecideEndpoint, body, func(status int, responseBody []byte, reason string) {
					s.server.trace(ctx, "FAST_DECIDE_TRACE response", s.ID, map[string]any{
						"keyword": "FAST_DECIDE_TRACE", "phase": "response", "device_id": s.DeviceID,
						"client_turn_id": key, "http_status": status, "response_json": string(responseBody), "reason": reason,
					})
				})
				if verdict.Reason == "FAST_DECIDE_OK" {
					state.mu.Lock()
					// A response from the previous conversation context must not
					// seed the next context's filler carry state.
					if state.contextID == contextID && f.sequence >= state.lastFastDecideSequence {
						if verdict.Speak {
							state.lastFastDecideChoice = "SPEAK"
						} else {
							state.lastFastDecideChoice = "SILENT"
						}
						state.lastFastDecideSequence = f.sequence
					}
					state.mu.Unlock()
				}
			}
		}
		keyword := "FAST_DECIDE_TRACE"
		if cfg.ResponseProvider == "jev" {
			keyword = "JEV_DECIDE_TRACE"
		}
		if cfg.ResponseProvider == "saa" {
			keyword = "SAA_TRACE"
		}
		s.server.trace(ctx, keyword+" decision", s.ID, map[string]any{"keyword": keyword, "phase": "decision", "device_id": s.DeviceID, "client_turn_id": key, "context_id": contextID, "text": turn.Text, "should_speak": verdict.Speak, "reason": verdict.Reason, "root_client_turn_id": historyKey, "wake_grant_inherited": inheritedWakeReason != "", "evidence": evidence, "history_turns": len(history), "audio_alignment": "sent_audio_watermark_estimate"})
		f.verdict = verdict
		close(f.done)
	}()
	return f
}

func phase6CallFastDecide(ctx context.Context, endpoint string, body []byte, observers ...func(int, []byte, string)) (speak bool, reason string) {
	var status int
	var responseBody []byte
	defer func() {
		for _, observe := range observers {
			observe(status, responseBody, reason)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return true, "FAST_DECIDE_INVALID_REQUEST"
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return true, "FAST_DECIDE_UNAVAILABLE"
	}
	defer response.Body.Close()
	status = response.StatusCode
	data, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	responseBody = data
	if err != nil || len(data) > 65536 || response.StatusCode != 200 {
		return true, "FAST_DECIDE_HTTP_ERROR"
	}
	var result struct {
		Decision    string `json:"decision"`
		ShouldSpeak *bool  `json:"should_speak"`
	}
	if json.Unmarshal(data, &result) != nil {
		return true, "FAST_DECIDE_INVALID_RESPONSE"
	}
	switch strings.ToUpper(strings.TrimSpace(result.Decision)) {
	case "SILENT":
		if result.ShouldSpeak != nil && *result.ShouldSpeak {
			return true, "FAST_DECIDE_CONFLICT"
		}
		return false, "FAST_DECIDE_OK"
	case "SPEAK":
		return true, "FAST_DECIDE_OK"
	default:
		return true, "FAST_DECIDE_INVALID_RESPONSE"
	}
}

func (s *Session) appendPhase6ResponseAssistant(turn phase6.RuntimeTurn, text string) {
	if cfg := s.phase6ResponseDecisionConfig(); cfg.ResponseProvider == "" || cfg.ResponseProvider == "disabled" {
		return
	}
	s.agentStateMu.Lock()
	if turn.ClientTurnID != "" && s.phase6SuppressedClientTurnID == turn.ClientTurnID {
		s.agentStateMu.Unlock()
		return
	}
	target := firstNonEmpty(s.followupWindow.Config.ResponseDecisionTargetSpeaker, s.followupLatest.ResponseDecisionTargetSpeaker, "智能体")
	s.agentStateMu.Unlock()
	state := &s.phase6Response
	state.mu.Lock()
	defer state.mu.Unlock()
	key := firstNonEmpty(turn.ClientTurnID, turn.TurnID, turn.FinalTurnID)
	if state.calls[key] == nil {
		return
	}
	n := len(state.history)
	if n > 0 && state.history[n-1].key == "assistant:"+key {
		state.history[n-1].Text += text
	} else {
		state.history = append(state.history, phase6ResponseTurn{Speaker: target, Text: text, key: "assistant:" + key})
	}
	if len(state.history) > 16 {
		state.history = state.history[len(state.history)-16:]
	}
}

func (p phase6CanonicalRuntimePort) finishPhase6Silent(ctx context.Context, turn phase6.RuntimeTurn, generation uint64, verdict phase6ResponseVerdict, emit func(phase6.RuntimeEvent) error) error {
	if generation == 0 || turn.RunID == "" {
		return fmt.Errorf("response decision: missing canonical cancellation fence")
	}
	cancelCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := p.CancelRuntimeTurn(cancelCtx, phase6.CancelRequest{Scope: runtimeTurnScope(turn), RuntimeGeneration: generation, ReasonCode: "response_decision_silent"}); err != nil {
		return err
	}
	p.session.enterPhase6QuietGate(int64(turn.AudioEpoch), turn.ClientTurnID)
	defer p.session.settlePhase6SilentKWS(turn.ClientTurnID)
	terminal := phase6.TerminalRecord{Kind: phase6.TerminalKindAgent, Status: phase6.TerminalStatusCancelled, ReasonCode: "response_decision_silent", ActionID: "agent_run", Generation: generation, ConnectionEpoch: turn.ConnectionEpoch, ConnectionEpochToken: turn.ConnectionEpochToken, AudioEpoch: turn.AudioEpoch, CompletedUnixMS: time.Now().UnixMilli()}.WithScope(runtimeTurnScope(turn))
	p.session.server.trace(ctx, "RESPONSE_DECISION_TRACE silent", p.session.ID, map[string]any{"keyword": "RESPONSE_DECISION_TRACE", "device_id": turn.DeviceID, "run_id": turn.RunID, "provider": verdict.Provider, "reason": verdict.Reason, "tts_suppressed": true})
	// No legacy Agent generation mutation or synthetic playback state is needed.
	if err := emit(phase6.RuntimeEvent{Type: phase6.RuntimeEventAgentTerminal, RunID: turn.RunID, TurnID: turn.TurnID, AgentTerminal: &terminal}); err != nil {
		return err
	}
	// Use V2's bounded, capability-aware presentation queue, never an ad-hoc
	// device state update. Unsupported devices receive an explicit skipped effect.
	return emit(phase6.RuntimeEvent{Type: phase6.RuntimeEventPresentation, RunID: turn.RunID, TurnID: turn.TurnID, Presentation: &phase6.PresentationIntent{IntentID: phase6StableID("silent", turn.RunID), DeviceEffect: deviceResponseFeedbackSemantic, PolicyVersion: deviceResponseFeedbackPolicy, Confidence: 1, ValidUntilUnixMS: time.Now().Add(time.Second).UnixMilli()}})
}

func mergePhase6AttentionRange(previous phase6FinalASRInput, input *phase6FinalASRInput) {
	if previous.Attention == nil || input.Attention != previous.Attention || input.AttentionKey != previous.AttentionKey || previous.AudioEndMS <= previous.AudioStartMS || input.AudioEndMS <= input.AudioStartMS {
		input.Attention = nil
		return
	}
	input.AudioStartMS = min(input.AudioStartMS, previous.AudioStartMS)
	input.AudioEndMS = max(input.AudioEndMS, previous.AudioEndMS)
}

func phase6ResponseSpeaker(input *phase6FinalASRInput) string {
	var owner, other int64
	if input != nil && input.SpeechIdentityFinal != nil {
		for _, window := range input.SpeechIdentityFinal.GetSpeakerWindows() {
			duration := max(window.GetEndTimeMs()-window.GetStartTimeMs(), 0)
			switch strings.ToUpper(strings.TrimSpace(window.GetSpeaker())) {
			case "NON_OWNER", "NONOWNER", "非主人":
				other += duration
			case "OWNER", "主人":
				owner += duration
			default:
				owner += duration // Temporary UNKNOWN -> OWNER compatibility.
			}
		}
	}
	if other > owner {
		return "非主人"
	}
	return "主人"
}

func (s *Session) phase6DecisionSpeaker(input *phase6FinalASRInput) string {
	if cfg := s.phase6ResponseDecisionConfig(); phase6TextDecisionProvider(cfg.ResponseProvider) && !cfg.SpeakerIdentityEnabled {
		return "主人"
	}
	return s.phase6ResolvedResponseSpeaker(input)
}
