package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/ls26control"
	"device-gateway/internal/ls26uplink"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/voicecoord"
)

// Test-only transport seam. Durable transition races are tested by ls26uplink.
type uplinkTestStore struct {
	mu                      sync.Mutex
	rows                    map[string]ls26uplink.Record
	reserved                chan ls26uplink.Record
	fault                   error
	reserveAfterCommitError error
	cancelError             error
	lookups                 int
}

func newUplinkTestStore() *uplinkTestStore {
	return &uplinkTestStore{rows: map[string]ls26uplink.Record{}, reserved: make(chan ls26uplink.Record, 8)}
}
func (m *uplinkTestStore) Reserve(_ context.Context, r ls26uplink.Record) (ls26uplink.Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fault != nil {
		return r, false, m.fault
	}
	if old, ok := m.rows[r.Key]; ok {
		return old, false, ls26uplink.ErrConflict
	}
	m.rows[r.Key] = r
	m.reserved <- r
	return r, true, m.reserveAfterCommitError
}
func (m *uplinkTestStore) Get(_ context.Context, k string) (ls26uplink.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fault != nil {
		return ls26uplink.Record{}, m.fault
	}
	r, ok := m.rows[k]
	if !ok {
		return r, ls26uplink.ErrNotFound
	}
	return r, nil
}
func (m *uplinkTestStore) GetByRun(_ context.Context, s, r string) (ls26uplink.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lookups++
	if m.fault != nil {
		return ls26uplink.Record{}, m.fault
	}
	for _, v := range m.rows {
		if v.SessionID == s && v.RunID == r {
			return v, nil
		}
	}
	return ls26uplink.Record{}, ls26uplink.ErrNotFound
}
func (m *uplinkTestStore) Next(_ context.Context, s ls26uplink.Scope, n int) ([]ls26uplink.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fault != nil {
		return nil, m.fault
	}
	out := []ls26uplink.Record{}
	for _, r := range m.rows {
		if r.Scope == s && r.State == ls26uplink.StateAccepted {
			out = append(out, r)
			if len(out) == n {
				break
			}
		}
	}
	return out, nil
}
func (m *uplinkTestStore) SetReply(_ context.Context, k, p string, v ls26uplink.Reply) (ls26uplink.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[k]
	if r.Proof != p {
		return r, ls26uplink.ErrUnauthorized
	}
	if r.State != ls26uplink.StateAccepted && r.State != ls26uplink.StateReplyReady {
		return r, ls26uplink.ErrTerminal
	}
	r.Reply = &v
	r.State = ls26uplink.StateReplyReady
	m.rows[k] = r
	return r, nil
}
func (m *uplinkTestStore) ClaimOutput(_ context.Context, k, p, l string) (ls26uplink.Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[k]
	if r.Proof != p || r.LiveProcessID != l {
		return r, false, ls26uplink.ErrUnauthorized
	}
	if r.State != ls26uplink.StateReplyReady {
		return r, false, ls26uplink.ErrTerminal
	}
	r.State = ls26uplink.StateOutputIntent
	m.rows[k] = r
	return r, true, nil
}
func (m *uplinkTestStore) Cancel(_ context.Context, k, p, why string) (ls26uplink.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancelError != nil {
		return ls26uplink.Record{}, m.cancelError
	}
	r := m.rows[k]
	if r.Proof != p {
		return r, ls26uplink.ErrUnauthorized
	}
	r.State = ls26uplink.StateCancelled
	r.Reason = why
	m.rows[k] = r
	return r, nil
}
func (m *uplinkTestStore) Close() error { return nil }

func TestLS26UplinkProofAndAffirmativeVerdict(t *testing.T) {
	a, e := newUplinkProof()
	if e != nil || len(a) != 64 {
		t.Fatal(a, e)
	}
	b, e := newUplinkProof()
	if e != nil || a == b {
		t.Fatal("proof reused")
	}
	for _, reason := range []string{"FAST_DECIDE_UNAVAILABLE", "FAST_DECIDE_HTTP_ERROR", "JEV_UNCERTAIN_ALLOW", "JEV_LOW_CONFIDENCE_ALLOW", "SAA_AUDIO_RANGE_MISSING", "unknown", ""} {
		if uplinkVerdictAdmitted(phase6ResponseVerdict{Speak: true, Reason: reason}) {
			t.Fatal(reason)
		}
	}
	for _, reason := range []string{"DEVICE_WAKE_COMMAND", "KWS_WAKE", "FAST_DECIDE_OK", "JEV_SPEAK", "SAA_OK"} {
		if !uplinkVerdictAdmitted(phase6ResponseVerdict{Speak: true, Reason: reason}) {
			t.Fatal(reason)
		}
		if uplinkVerdictAdmitted(phase6ResponseVerdict{Speak: false, Reason: reason}) {
			t.Fatal("silent admitted")
		}
	}
}

func TestLS26UplinkFlagOffAndMissingStoreFailClosed(t *testing.T) {
	cfg := testConfig()
	cfg.LS26UplinkRobotID = cfg.Binding.RobotDeviceID
	cfg.LS26UplinkGrantID = "grant"
	s := &Session{Context: context.Background(), RobotDeviceID: cfg.Binding.RobotDeviceID, server: &Server{config: cfg}}
	p := ls26OwnerRuntime{base: phase6CanonicalRuntimePort{session: s}}
	calls := 0
	err := p.RunFinalTurn(t.Context(), phase6.RuntimeTurn{Text: "hello"}, func(phase6.RuntimeEvent) error { calls++; return nil })
	if !errors.Is(err, ls26uplink.ErrInvalid) || calls != 0 {
		t.Fatal(err, calls)
	}
}

func TestLS26UplinkUnrelatedDeviceDoesNotTouchStore(t *testing.T) {
	cfg := testConfig()
	cfg.LS26UplinkRobotID = "target"
	cfg.LS26UplinkGrantID = "grant"
	m := newUplinkTestStore()
	m.fault = errors.New("offline")
	s := &Session{Context: context.Background(), RobotDeviceID: "other", server: &Server{config: cfg, ls26Uplink: m}}
	p := ls26OwnerRuntime{base: phase6CanonicalRuntimePort{session: s}}
	calls := 0
	err := p.RunFinalTurn(t.Context(), phase6.RuntimeTurn{Text: "hello"}, func(e phase6.RuntimeEvent) error {
		calls++
		if e.Type != phase6.RuntimeEventAgentTerminal {
			t.Fatal(e.Type)
		}
		return nil
	})
	if err != nil || calls != 1 || m.lookups != 0 {
		t.Fatal(err, calls, m.lookups)
	}
}

func TestLS26UplinkExistingOwnerNeverFallsBackWhenDisabled(t *testing.T) {
	cfg := testConfig()
	cfg.LS26UplinkRobotID = "target"
	cfg.LS26UplinkGrantID = "grant"
	m := newUplinkTestStore()
	row := ls26uplink.Record{Key: "key", RunID: "run", TurnID: "turn", SessionID: "session", TextSHA256: phase6TextHash("hello"), Revision: 1, LiveProcessID: "old", Proof: "proof", State: ls26uplink.StateAccepted}
	m.rows[row.Key] = row
	s := &Session{Context: context.Background(), RobotDeviceID: "target", server: &Server{config: cfg, ls26Uplink: m, ls26UplinkProcess: "new"}}
	p := ls26OwnerRuntime{base: phase6CanonicalRuntimePort{session: s}}
	calls := 0
	err := p.RunFinalTurn(t.Context(), phase6.RuntimeTurn{SessionID: "session", RunID: "run", TurnID: "turn", Text: "hello", InputRevision: 1}, func(phase6.RuntimeEvent) error { calls++; return nil })
	if !errors.Is(err, ls26uplink.ErrProcessMismatch) || calls != 0 {
		t.Fatal(err, calls)
	}
	r, _ := m.Get(t.Context(), row.Key)
	if r.State != ls26uplink.StateCancelled {
		t.Fatal(r.State)
	}
}

func TestLS26UplinkHTTPFlagOffAndGrantCapability(t *testing.T) {
	m := newUplinkTestStore()
	g := ls26TestGrant()
	path := filepath.Join(t.TempDir(), "grants.json")
	ls26WriteGrant(t, path, g)
	srv := &Server{config: config.Config{LS26ControlGrantFile: path, LS26UplinkGrantID: g.GrantID, LS26UplinkRobotID: g.RobotDeviceID}, ls26Uplink: m}
	call := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer "+ls26TestToken)
		w := httptest.NewRecorder()
		srv.handleLS26UplinkEvents(w, r)
		return w
	}
	if w := call(); w.Code != 403 {
		t.Fatal(w.Code)
	}
	g.AllowChatUplink = true
	ls26WriteGrant(t, path, g)
	if w := call(); w.Code != 200 || w.Body.String() != "{\"events\":[]}\n" {
		t.Fatal(w.Code, w.Body.String())
	}
}

func uplinkRuntimeFixture(t *testing.T) (*Server, *Session, *uplinkTestStore, ls26OwnerRuntime, phase6.RuntimeTurn) {
	t.Helper()
	srv, _, _, s, _, _ := voiceFixtureEpochConfigured(t, "", false, 1, func(cfg *config.Config) {
		cfg.LS26UplinkEnabled = true
		cfg.LS26UplinkGrantID = "grant-test"
		cfg.LS26UplinkRobotID = firstNonEmpty(cfg.Binding.RobotDeviceID, cfg.Binding.DeviceID)
		cfg.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
		cfg.Phase6Gateway.ResponseProvider = "fastdecide"
	})
	g := ls26TestGrant()
	g.AllowChatUplink = true
	ls26WriteGrant(t, srv.config.LS26ControlGrantFile, g)
	m := newUplinkTestStore()
	srv.ls26Uplink = m
	srv.ls26UplinkDevice = g.DeviceID
	srv.ls26UplinkScope = uplinkScope(g)
	s.agentStateMu.Lock()
	s.phase6ClientTurnID = "turn"
	s.phase6TurnInFlight = true
	s.agentTurnID = "turn"
	s.agentStateMu.Unlock()
	input := &phase6FinalASRInput{ClientTurnID: "turn", UtteranceID: "utterance", Revision: 1, AudioEpoch: 1, SemanticEOUAdmitted: true, SpeechIdentityFinal: &speechidentityv1.RecognizeEvent{ShouldSubmit: true}}
	turn := phase6.RuntimeTurn{SessionID: s.ID, RunID: "run", TurnID: "turn", ClientTurnID: "turn", UtteranceID: "utterance", AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: s.currentControlEpoch(), Text: "查询状态", Modality: phase6.RuntimeInputModalityVoice}
	return srv, s, m, ls26OwnerRuntime{base: phase6CanonicalRuntimePort{session: s, responseInput: input}}, turn
}

func TestLS26UplinkRuntimeReplyUsesOriginalTurnWithoutDeviceEffects(t *testing.T) {
	_, _, m, p, turn := uplinkRuntimeFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	events := make(chan phase6.RuntimeEvent, 2)
	go func() {
		done <- p.RunFinalTurn(ctx, turn, func(e phase6.RuntimeEvent) error { events <- e; return nil })
	}()
	var row ls26uplink.Record
	select {
	case row = <-m.reserved:
	case e := <-done:
		t.Fatal(e)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	reply := ls26uplink.Reply{ParentID: "parent", MessageID: "message", Text: "已查询", TextSHA256: phase6TextHash("已查询")}
	if _, e := m.SetReply(ctx, row.Key, row.Proof, reply); e != nil {
		t.Fatal(e)
	}
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	e := <-events
	if e.Type != phase6.RuntimeEventOutput || e.RunID != turn.RunID || e.TurnID != turn.TurnID || e.Output.Text != reply.Text || !e.Output.Final || !e.Output.SuppressDeviceEffect || e.Presentation != nil || e.DeliveryBinding != nil {
		t.Fatalf("wrong output: %#v", e)
	}
	if len(events) != 0 {
		t.Fatal("invented remote terminal")
	}
	stored, _ := m.Get(ctx, row.Key)
	if stored.State != ls26uplink.StateOutputIntent {
		t.Fatal(stored.State)
	}
}

func TestLS26UplinkRuntimeCancellationAndCaptureFenceRejectReply(t *testing.T) {
	for _, kind := range []string{"context", "capture"} {
		t.Run(kind, func(t *testing.T) {
			_, s, m, p, turn := uplinkRuntimeFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			done := make(chan error, 1)
			outputs := 0
			go func() { done <- p.RunFinalTurn(ctx, turn, func(phase6.RuntimeEvent) error { outputs++; return nil }) }()
			var row ls26uplink.Record
			select {
			case row = <-m.reserved:
			case e := <-done:
				t.Fatal(e)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if kind == "context" {
				cancel()
			} else {
				s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "new_capture"})
			}
			if e := <-done; e == nil {
				t.Fatal("expected cancellation")
			}
			r, _ := m.Get(context.Background(), row.Key)
			if r.State != ls26uplink.StateCancelled || outputs != 0 {
				t.Fatal(r.State, outputs)
			}
		})
	}
}

func TestLS26UplinkRuntimeRejectsSyntheticFinalBeforeReserve(t *testing.T) {
	for _, kind := range []string{"no_identity", "no_eou", "debug", "event"} {
		t.Run(kind, func(t *testing.T) {
			_, _, m, p, turn := uplinkRuntimeFixture(t)
			switch kind {
			case "no_identity":
				p.base.responseInput.SpeechIdentityFinal = nil
			case "no_eou":
				p.base.responseInput.SemanticEOUAdmitted = false
			case "debug":
				p.base.responseInput.EOUReason = "debug_text_final"
			case "event":
				turn.Modality = phase6.RuntimeInputModalityEvent
			}
			err := p.RunFinalTurn(t.Context(), turn, func(phase6.RuntimeEvent) error { t.Fatal("unexpected output"); return nil })
			if err == nil || len(m.reserved) != 0 {
				t.Fatal(err, len(m.reserved))
			}
		})
	}
}

func TestLS26UplinkExpiredGrantRoutingIdentityIsNotAuthority(t *testing.T) {
	g := ls26TestGrant()
	g.VerifiedAt = time.Now().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	g.ExpiresAt = time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	path := filepath.Join(t.TempDir(), "grants.json")
	ls26WriteGrant(t, path, g)
	if _, err := ls26control.Select(path, g.GrantID, time.Now()); err == nil {
		t.Fatal("expired authorization")
	}
	device, err := ls26control.ConfiguredDeviceID(path, g.GrantID, g.RobotDeviceID, time.Now())
	if err != nil || device != g.DeviceID {
		t.Fatal(device, err)
	}
}

func TestLS26UplinkStartupRejectsPartialOrUnreadyEnablement(t *testing.T) {
	for _, cfg := range []config.Config{
		{LS26UplinkEnabled: true},
		{LS26UplinkEnabled: true, LS26UplinkGrantID: "g", LS26UplinkRobotID: "r", LS26ControlGrantFile: "file"},
		{LS26UplinkEnabled: true, LS26UplinkGrantID: "g", LS26UplinkRobotID: "r", LS26ControlGrantFile: "file", Phase6Gateway: config.Phase6Gateway{Mode: config.Phase6GatewayModeCutover}},
	} {
		if (&Server{config: cfg}).StartupError() == nil {
			t.Fatal("unready enablement admitted")
		}
	}
	if err := (&Server{}).StartupError(); err != nil {
		t.Fatal("default changed", err)
	}
}

func TestLS26UplinkAdapterCancelIsScopedLocalAndWorksAfterFlagOff(t *testing.T) {
	g := ls26TestGrant()
	g.AllowChatUplink = true
	path := filepath.Join(t.TempDir(), "grant.json")
	ls26WriteGrant(t, path, g)
	m := newUplinkTestStore()
	row := ls26uplink.Record{Key: "key", Scope: uplinkScope(g), Proof: "original-proof", State: ls26uplink.StateAccepted}
	m.rows[row.Key] = row
	s := &Server{config: config.Config{LS26ControlGrantFile: path, LS26UplinkGrantID: g.GrantID, LS26UplinkRobotID: g.RobotDeviceID}, ls26Uplink: m}
	call := func(proof, reason string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"proof": proof, "reason": reason})
		r := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+ls26TestToken)
		r.SetPathValue("key", row.Key)
		w := httptest.NewRecorder()
		s.handleLS26UplinkCancel(w, r)
		return w
	}
	if w := call("wrong", "adapter_rejected"); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := call(row.Proof, "arbitrary"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := call(row.Proof, "adapter_rejected"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	} else {
		var body map[string]any
		json.Unmarshal(w.Body.Bytes(), &body)
		if body["remote_cancel_confirmed"] != false {
			t.Fatal(body)
		}
	}
	stored, _ := m.Get(t.Context(), row.Key)
	if stored.State != ls26uplink.StateCancelled {
		t.Fatal(stored.State)
	}
	row.Scope.SourceNodeID = "other"
	m.rows[row.Key] = row
	if w := call(row.Proof, "adapter_cancelled"); w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestLS26UplinkFrozenRobotSurvivesConfigTargetRemoval(t *testing.T) {
	s := &Session{RobotDeviceID: "original", server: &Server{ls26UplinkRobot: "original", config: config.Config{LS26UplinkRobotID: "replacement"}}}
	if !s.ls26UplinkTarget() {
		t.Fatal("old owner was unselected")
	}
}

func TestLS26UplinkTerminalNeverSentToCanonicalSyncOrOutbox(t *testing.T) {
	for _, background := range []bool{false, true} {
		t.Run(map[bool]string{false: "sync", true: "outbox"}[background], func(t *testing.T) {
			runtime := &phase6RuntimeContractFake{playbackTerminals: make(chan *gatewayv1.PlaybackTerminal, 2)}
			cfg := testConfig()
			cfg.AgentRuntime.Enabled = true
			cfg.AgentRuntime.Address = startPhase6GatewayRuntimeServer(t, runtime)
			cfg.Phase6Gateway = config.Phase6Gateway{Mode: config.Phase6GatewayModeCutover, RequestTimeout: time.Second}
			ledger := phase6.NewMemoryStore()
			if background {
				ledger.SetRuntimeTerminalSynchronousLease(time.Nanosecond)
			}
			m := newUplinkTestStore()
			m.rows["key"] = ls26uplink.Record{SessionID: "session", RunID: "run", Owner: "impo"}
			srv := &Server{config: cfg, phase6Store: ledger, ls26Uplink: m, ls26UplinkDevice: "device"}
			terminal := phase6.TerminalRecord{Kind: phase6.TerminalKindPlayback, Status: phase6.TerminalStatusCompleted, ReasonCode: "device_playback_completed", DeliveryID: "delivery", PlaybackID: "playback", Generation: 1}.WithScope(phase6.Scope{RequestID: "request", TraceID: "trace", DeviceID: "device", SessionID: "session", RunID: "run", TurnID: "turn", IdempotencyKey: "idem", ConnectionEpoch: 1})
			if _, _, err := ledger.Record(t.Context(), terminal); err != nil {
				t.Fatal(err)
			}
			if background {
				// The memory outbox uses UTC wall time. A 1ns lease can still
				// be live when consecutive clock reads share the same tick.
				// Wait for clock progress before the first claim; no dispatch retry.
				recordedAt, clockDeadline := time.Now().UTC(), time.Now().Add(time.Second)
				for !time.Now().UTC().After(recordedAt) {
					if time.Now().After(clockDeadline) {
						t.Fatal("fixture wall clock did not advance")
					}
					time.Sleep(time.Microsecond)
				}
				claims, err := ledger.ClaimRuntimeTerminals(t.Context(), "test", time.Second, 10)
				if err != nil || len(claims) != 1 {
					t.Fatal(len(claims), err)
				}
				if err := srv.submitClaimedPhase6RuntimeTerminal(t.Context(), claims[0]); err != nil {
					t.Fatal(err)
				}
			} else if err := srv.submitPhase6RuntimeTerminal(t.Context(), terminal); err != nil {
				t.Fatal(err)
			}
			if len(runtime.playbackTerminals) != 0 {
				t.Fatal("Impo run leaked into canonical RPC")
			}
			if pending, err := ledger.PendingRuntimeTerminals(t.Context(), 10); err != nil || len(pending) != 0 {
				t.Fatal(len(pending), err)
			}
		})
	}
}

func TestLS26UplinkSameClientTurnNewRunNeverFallsBackWhenDisabled(t *testing.T) {
	cfg := testConfig()
	cfg.LS26UplinkRobotID = "target"
	cfg.LS26UplinkGrantID = "grant"
	scope := uplinkScope(ls26TestGrant())
	m := newUplinkTestStore()
	row := ls26uplink.Record{Scope: scope, ClientTurnID: "client", RunID: "old-run", TurnID: "turn", SessionID: "session", TextSHA256: phase6BytesHash([]byte("hello")), Revision: 1, LiveProcessID: "process", Proof: "proof", State: ls26uplink.StateAccepted}
	row.Key = ls26uplink.CanonicalKey(scope, row.SessionID, row.ClientTurnID)
	m.rows[row.Key] = row
	s := &Session{Context: context.Background(), RobotDeviceID: "target", server: &Server{config: cfg, ls26Uplink: m, ls26UplinkProcess: "process", ls26UplinkScope: scope}}
	p := ls26OwnerRuntime{base: phase6CanonicalRuntimePort{session: s}}
	calls := 0
	err := p.RunFinalTurn(t.Context(), phase6.RuntimeTurn{SessionID: "session", ClientTurnID: "client", RunID: "new-run", TurnID: "turn", AudioEpoch: 2, Text: "hello", InputRevision: 1}, func(phase6.RuntimeEvent) error { calls++; return nil })
	if !errors.Is(err, ls26uplink.ErrConflict) || calls != 0 {
		t.Fatal(err, calls)
	}
	got, _ := m.Get(t.Context(), row.Key)
	if got.State != ls26uplink.StateCancelled {
		t.Fatal(got.State)
	}
}

func TestLS26UplinkInvalidStartupDoesNotStartTerminalOutbox(t *testing.T) {
	runtime := &phase6RuntimeContractFake{playbackTerminals: make(chan *gatewayv1.PlaybackTerminal, 2)}
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = startPhase6GatewayRuntimeServer(t, runtime)
	cfg.Phase6Gateway = config.Phase6Gateway{Mode: config.Phase6GatewayModeCutover, RequestTimeout: time.Second}
	cfg.LS26UplinkGrantID = "grant"
	cfg.LS26UplinkRobotID = "target"
	cfg.LS26ControlGrantFile = filepath.Join(t.TempDir(), "missing-grant.json")
	ledger := phase6.NewMemoryStore()
	ledger.SetRuntimeTerminalSynchronousLease(time.Nanosecond)
	terminal := phase6.TerminalRecord{Kind: phase6.TerminalKindPlayback, Status: phase6.TerminalStatusCompleted, ReasonCode: "device_playback_completed", DeliveryID: "delivery", PlaybackID: "playback", Generation: 1}.WithScope(phase6.Scope{RequestID: "request", TraceID: "trace", DeviceID: "device", SessionID: "session", RunID: "run", TurnID: "turn", IdempotencyKey: "idem", ConnectionEpoch: 1})
	if _, _, err := ledger.Record(t.Context(), terminal); err != nil {
		t.Fatal(err)
	}
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: ledger, LS26UplinkStore: newUplinkTestStore()})
	defer srv.Close()
	if srv.StartupError() == nil || srv.phase6OutboxCancel != nil || srv.phase6OutboxCtx != nil {
		t.Fatal("invalid startup launched terminal outbox")
	}
	if len(runtime.playbackTerminals) != 0 {
		t.Fatal("Impo terminal leaked during construction")
	}
	pending, err := ledger.PendingRuntimeTerminals(t.Context(), 10)
	if err != nil || len(pending) != 1 {
		t.Fatal(len(pending), err)
	}
}

func TestLS26UplinkCommittedReserveErrorCannotAuthorizeOrphan(t *testing.T) {
	for _, cancelFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "tombstone", true: "database_unavailable"}[cancelFails], func(t *testing.T) {
			srv, s, m, p, turn := uplinkRuntimeFixture(t)
			m.reserveAfterCommitError = errors.New("commit response lost")
			if cancelFails {
				m.cancelError = errors.New("database unavailable")
			}
			err := p.RunFinalTurn(t.Context(), turn, func(phase6.RuntimeEvent) error { t.Fatal("unexpected output"); return nil })
			if !errors.Is(err, m.reserveAfterCommitError) {
				t.Fatal(err)
			}
			row := <-m.reserved
			g := ls26TestGrant()
			g.AllowChatUplink = true
			// Even before outer completion, a failed reservation must not authorize.
			if _, err = srv.uplinkCurrent(t.Context(), g, row); err == nil {
				t.Fatal("orphan accepted row authorized")
			}
			s.agentStateMu.Lock()
			s.phase6TurnInFlight = false
			s.agentStateMu.Unlock()
			if _, err = srv.uplinkCurrent(t.Context(), g, row); err == nil {
				t.Fatal("finished turn authorized")
			}
			got, _ := m.Get(t.Context(), row.Key)
			if !cancelFails && got.State != ls26uplink.StateCancelled {
				t.Fatal(got.State)
			}
		})
	}
}
