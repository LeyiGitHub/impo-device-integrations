package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/ls26control"
	"device-gateway/internal/ls26uplink"
	"device-gateway/internal/phase6"
	"device-gateway/internal/voicecoord"
)

func uplinkScope(g ls26control.Grant) ls26uplink.Scope {
	return ls26uplink.Scope{UserID: g.UserID, TenantID: g.TenantID, ProductID: g.ProductID, DeviceID: g.DeviceID, RobotDeviceID: g.RobotDeviceID, SourceNodeID: g.SourceNodeID}
}

func (s *Session) ls26UplinkTarget() bool {
	if s == nil || s.server == nil {
		return false
	}
	target := s.server.ls26UplinkRobot
	if target == "" {
		target = s.server.config.LS26UplinkRobotID
	}
	return target != "" && s.RobotDeviceID == target
}

func (s *Server) uplinkGrant() (ls26control.Grant, error) {
	g, err := ls26control.Select(s.config.LS26ControlGrantFile, s.config.LS26UplinkGrantID, time.Now())
	if err != nil || !g.AllowChatUplink || g.RobotDeviceID != s.config.LS26UplinkRobotID {
		return ls26control.Grant{}, ls26uplink.ErrUnauthorized
	}
	return g, nil
}

func (s *Server) uplinkAuthorize(w http.ResponseWriter, r *http.Request) (ls26control.Grant, bool) {
	w.Header().Set("Cache-Control", "no-store")
	g, err := ls26control.Authenticate(s.config.LS26ControlGrantFile, r.Header.Get("Authorization"), time.Now())
	if err != nil || !g.AllowChatUplink || g.GrantID != s.config.LS26UplinkGrantID || g.RobotDeviceID != s.config.LS26UplinkRobotID {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "uplink_unauthorized"})
		return g, false
	}
	if s.ls26Uplink == nil {
		writeJSON(w, 503, map[string]any{"error": "uplink_store_unavailable"})
		return g, false
	}
	return g, true
}

// Pin the original physical session, epochs and capture fence. This snapshot
// never borrows a new capture epoch for an old final or reply.
func (s *Session) uplinkSnapshot(turnID string, audio uint64) (ls26uplink.Epochs, uint64, error) {
	var out ls26uplink.Epochs
	if s.Context == nil || s.Context.Err() != nil || s.controlConnection() == nil || s.quietKWSActive() {
		return out, 0, ls26uplink.ErrTerminal
	}
	out.ConnectionEpoch = s.currentControlEpoch()
	s.mediaMu.RLock()
	media := s.mediaConn
	out.MediaEpoch = s.mediaEpoch
	s.mediaMu.RUnlock()
	if media == nil {
		return out, 0, ls26uplink.ErrTerminal
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	snapshot := s.coordinatorSnapshot()
	if !s.phase6TurnInFlight || s.debugVoiceBlocked() || s.phase6ClientTurnID != turnID || s.phase6SuppressedClientTurnID == turnID || s.phase6SupersededClientTurns[turnID] != "" ||
		s.audioEpoch <= 0 || uint64(s.audioEpoch) != audio || snapshot.ExternalOwnerID != "" {
		return out, 0, ls26uplink.ErrTerminal
	}
	if snapshot.SessionState != voicecoord.SessionActive || snapshot.Control.State != voicecoord.LinkUp || snapshot.Media.State != voicecoord.LinkUp || snapshot.Control.Epoch != out.ConnectionEpoch || snapshot.Media.Epoch != out.MediaEpoch || s.staleAgentAudioEpochLocked(int64(audio)) {
		return out, 0, ls26uplink.ErrTerminal
	}
	out.AudioEpoch = audio
	out.SessionGeneration = snapshot.SessionGeneration
	out.CoordinatorEpoch = snapshot.CoordinatorEpoch
	if out.ConnectionEpoch == 0 || out.MediaEpoch == 0 || out.SessionGeneration == 0 || out.CoordinatorEpoch == 0 {
		return out, 0, ls26uplink.ErrInvalid
	}
	return out, snapshot.ExternalInputFence, nil
}

func (s *Server) uplinkCurrent(ctx context.Context, g ls26control.Grant, row ls26uplink.Record) (*Session, error) {
	if !s.config.LS26UplinkEnabled || row.Scope != uplinkScope(g) || row.LiveProcessID != s.ls26UplinkProcess || row.Owner != "impo" {
		return nil, ls26uplink.ErrUnauthorized
	}
	deadline, err := time.Parse(time.RFC3339Nano, row.DeadlineAt)
	if err != nil || !time.Now().Before(deadline) {
		return nil, ls26uplink.ErrExpired
	}
	c, session, e := s.ls26Current(ctx, g, false)
	if e != nil || session == nil || !c.Online || session.ID != row.SessionID || c.ConnectionEpoch != row.Epochs.ConnectionEpoch {
		return nil, ls26uplink.ErrTerminal
	}
	session.agentStateMu.Lock()
	live := session.ls26UplinkRunID == row.RunID && session.ls26UplinkTurnContext != nil && session.ls26UplinkTurnContext.Err() == nil
	session.agentStateMu.Unlock()
	if !live {
		return nil, ls26uplink.ErrTerminal
	}
	epochs, fence, err := session.uplinkSnapshot(row.ClientTurnID, row.Epochs.AudioEpoch)
	if err != nil || epochs != row.Epochs || fence != row.CaptureFence {
		return nil, ls26uplink.ErrTerminal
	}
	if !session.checkPartnerAuthorization() {
		return nil, ls26uplink.ErrUnauthorized
	}
	return session, nil
}

func uplinkHTTPError(w http.ResponseWriter, err error) {
	code, status := "uplink_unavailable", 503
	switch {
	case errors.Is(err, ls26uplink.ErrNotFound):
		code, status = "uplink_not_found", 404
	case errors.Is(err, ls26uplink.ErrUnauthorized):
		code, status = "uplink_unauthorized", 403
	case errors.Is(err, ls26uplink.ErrConflict):
		code, status = "uplink_conflict", 409
	case errors.Is(err, ls26uplink.ErrInvalid):
		code, status = "uplink_invalid", 400
	case errors.Is(err, ls26uplink.ErrTerminal), errors.Is(err, ls26uplink.ErrExpired), errors.Is(err, ls26uplink.ErrProcessMismatch):
		code, status = "uplink_inactive", 409
	}
	writeJSON(w, status, map[string]any{"error": code})
}

func (s *Server) handleLS26UplinkEvents(w http.ResponseWriter, r *http.Request) {
	g, ok := s.uplinkAuthorize(w, r)
	if !ok {
		return
	}
	if !s.config.LS26UplinkEnabled {
		writeJSON(w, 200, map[string]any{"events": []ls26uplink.Record{}})
		return
	}
	rows, err := s.ls26Uplink.Next(r.Context(), uplinkScope(g), 1)
	if err != nil {
		uplinkHTTPError(w, err)
		return
	}
	valid := []ls26uplink.Record{}
	for _, row := range rows {
		if _, err := s.uplinkCurrent(r.Context(), g, row); err == nil {
			valid = append(valid, row)
		} else {
			// An old Gateway process/session must never be resumed as a new turn.
			_, _ = s.ls26Uplink.Cancel(r.Context(), row.Key, row.Proof, "original_context_unavailable")
		}
	}
	writeJSON(w, 200, map[string]any{"events": valid})
}

func (s *Server) uplinkRead(w http.ResponseWriter, r *http.Request) (ls26control.Grant, ls26uplink.Record, bool) {
	g, ok := s.uplinkAuthorize(w, r)
	if !ok {
		return g, ls26uplink.Record{}, false
	}
	row, err := s.ls26Uplink.Get(r.Context(), r.PathValue("key"))
	if err == nil && row.Scope != uplinkScope(g) {
		err = ls26uplink.ErrUnauthorized
	}
	if err != nil {
		uplinkHTTPError(w, err)
		return g, row, false
	}
	return g, row, true
}

func (s *Server) handleLS26UplinkGet(w http.ResponseWriter, r *http.Request) {
	_, row, ok := s.uplinkRead(w, r)
	if ok {
		writeJSON(w, 200, row)
	}
}

func readUplinkBody(r *http.Request, value any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if err != nil || len(raw) > 4096 {
		return ls26uplink.ErrInvalid
	}
	if ls26control.DecodeStrict(raw, value) != nil {
		return ls26uplink.ErrInvalid
	}
	return nil
}

func (s *Server) handleLS26UplinkAdmission(w http.ResponseWriter, r *http.Request) {
	g, row, ok := s.uplinkRead(w, r)
	if !ok {
		return
	}
	var body struct {
		Proof string `json:"proof"`
	}
	if err := readUplinkBody(r, &body); err != nil {
		uplinkHTTPError(w, err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.Proof), []byte(row.Proof)) != 1 {
		uplinkHTTPError(w, ls26uplink.ErrUnauthorized)
		return
	}
	if row.State != ls26uplink.StateAccepted {
		uplinkHTTPError(w, ls26uplink.ErrTerminal)
		return
	}
	if _, err := s.uplinkCurrent(r.Context(), g, row); err != nil {
		uplinkHTTPError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"authorized": true, "key": row.Key, "proof": row.Proof, "epochs": row.Epochs, "capture_fence": row.CaptureFence})
}

func (s *Server) handleLS26UplinkReply(w http.ResponseWriter, r *http.Request) {
	g, row, ok := s.uplinkRead(w, r)
	if !ok {
		return
	}
	var body struct {
		Proof string           `json:"proof"`
		Reply ls26uplink.Reply `json:"reply"`
	}
	if err := readUplinkBody(r, &body); err != nil {
		uplinkHTTPError(w, err)
		return
	}
	// Identical persisted replies may be read back after expiry, but a new
	// delivery still requires current authority and the original capture fence.
	if row.Reply == nil {
		if _, err := s.uplinkCurrent(r.Context(), g, row); err != nil {
			uplinkHTTPError(w, err)
			return
		}
	}
	row, err := s.ls26Uplink.SetReply(r.Context(), row.Key, body.Proof, body.Reply)
	if err != nil {
		uplinkHTTPError(w, err)
		return
	}
	writeJSON(w, 200, row)
}

// This only revokes the original local output. It never claims to cancel an
// Impo tool, and deliberately does not acquire fresh capture authority.
func (s *Server) handleLS26UplinkCancel(w http.ResponseWriter, r *http.Request) {
	_, row, ok := s.uplinkRead(w, r)
	if !ok {
		return
	}
	var body struct {
		Proof  string `json:"proof"`
		Reason string `json:"reason"`
	}
	if err := readUplinkBody(r, &body); err != nil {
		uplinkHTTPError(w, err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.Proof), []byte(row.Proof)) != 1 {
		uplinkHTTPError(w, ls26uplink.ErrUnauthorized)
		return
	}
	if body.Reason != "adapter_rejected" && body.Reason != "adapter_cancelled" {
		uplinkHTTPError(w, ls26uplink.ErrInvalid)
		return
	}
	row, err := s.ls26Uplink.Cancel(r.Context(), row.Key, body.Proof, body.Reason)
	if err != nil {
		uplinkHTTPError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"record": row, "remote_cancel_confirmed": false})
}

type ls26OwnerRuntime struct{ base phase6CanonicalRuntimePort }

func (p ls26OwnerRuntime) RunFinalTurn(ctx context.Context, turn phase6.RuntimeTurn, emit func(phase6.RuntimeEvent) error) error {
	s := p.base.session
	if !s.ls26UplinkTarget() {
		return p.base.RunFinalTurn(ctx, turn, emit)
	}
	server := s.server
	if server.ls26Uplink == nil {
		// A configured prior owner with missing storage is uncertain, even when off.
		if !server.config.LS26UplinkEnabled && server.config.LS26UplinkGrantID == "" {
			return p.base.RunFinalTurn(ctx, turn, emit)
		}
		return ls26uplink.ErrInvalid
	}
	previous, err := server.ls26Uplink.GetByRun(ctx, turn.SessionID, turn.RunID)
	if err == nil {
		return p.runOwned(ctx, turn, previous, emit)
	}
	if !errors.Is(err, ls26uplink.ErrNotFound) {
		return err
	}
	// Audio epochs can change RunID without changing the logical client turn.
	// Resolve its original owner before rollout-off can select the other runtime.
	if server.ls26UplinkScope.SourceNodeID == "" {
		return ls26uplink.ErrInvalid
	}
	previous, err = server.ls26Uplink.Get(ctx, ls26uplink.CanonicalKey(server.ls26UplinkScope, turn.SessionID, turn.ClientTurnID))
	if err == nil {
		return p.runOwned(ctx, turn, previous, emit)
	}
	if !errors.Is(err, ls26uplink.ErrNotFound) {
		return err
	}
	if !server.config.LS26UplinkEnabled {
		return p.base.RunFinalTurn(ctx, turn, emit)
	}
	if !server.config.Phase6Gateway.Cutover() || turn.Modality != phase6.RuntimeInputModalityVoice || p.base.responseInput == nil ||
		strings.HasPrefix(p.base.responseInput.EOUReason, "debug") || p.base.responseInput.AudioEpoch <= 0 || p.base.responseInput.SpeechIdentityFinal == nil || !p.base.responseInput.SemanticEOUAdmitted {
		return ls26uplink.ErrInvalid
	}
	g, err := server.uplinkGrant()
	if err != nil {
		return err
	}
	if uplinkScope(g) != server.ls26UplinkScope || g.TenantID != s.TenantID || g.ProductID != s.ProductID || g.DeviceID != s.DeviceID || !s.checkPartnerAuthorization() {
		return ls26uplink.ErrUnauthorized
	}
	epochs, fence, err := s.uplinkSnapshot(turn.ClientTurnID, turn.AudioEpoch)
	if err != nil || epochs.ConnectionEpoch != turn.ConnectionEpoch {
		return ls26uplink.ErrTerminal
	}
	// Give pre-ACK cancellation an actual local run to fence; never invent a
	// remote Impo run or signal that remote tools were cancelled.
	s.agentStateMu.Lock()
	if s.phase6SupersededClientTurns[turn.ClientTurnID] != "" {
		s.agentStateMu.Unlock()
		return context.Canceled
	}
	s.agentRunID = turn.RunID
	s.agentTurnID = turn.ClientTurnID
	s.agentTurnRuntimeGeneration = 1
	s.agentStateMu.Unlock()
	decision := s.beginPhase6ResponseDecision(ctx, turn, p.base.responseInput)
	if decision == nil {
		return ls26uplink.ErrUnauthorized
	}
	verdict, err := decision.await(ctx)
	if err != nil {
		return err
	}
	if !uplinkVerdictAdmitted(s.enforcePhase6QuietVerdict(verdict)) {
		return ls26uplink.ErrUnauthorized
	}
	currentEpochs, currentFence, err := s.uplinkSnapshot(turn.ClientTurnID, turn.AudioEpoch)
	if err != nil || epochs != currentEpochs || fence != currentFence {
		return ls26uplink.ErrTerminal
	}
	now := time.Now().UTC()
	deadline := now.Add(120 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	grantDeadline, err := time.Parse(time.RFC3339Nano, g.ExpiresAt)
	if err != nil {
		return ls26uplink.ErrUnauthorized
	}
	if grantDeadline.Before(deadline) {
		deadline = grantDeadline
	}
	proof, err := newUplinkProof()
	if err != nil {
		return err
	}
	row := ls26uplink.Record{Scope: uplinkScope(g), SessionID: turn.SessionID, ClientTurnID: turn.ClientTurnID, RunID: turn.RunID, TurnID: turn.TurnID,
		UtteranceID: turn.UtteranceID, Revision: turn.InputRevision, Epochs: epochs, CaptureFence: fence, LiveProcessID: server.ls26UplinkProcess,
		Owner: "impo", Proof: proof, Text: turn.Text, TextSHA256: phase6BytesHash([]byte(turn.Text)), AcceptedAt: now.Format(time.RFC3339Nano), DeadlineAt: deadline.Format(time.RFC3339Nano), State: ls26uplink.StateAccepted}
	row.Key = ls26uplink.CanonicalKey(row.Scope, row.SessionID, row.ClientTurnID)
	s.agentStateMu.Lock()
	s.ls26UplinkTurnContext, s.ls26UplinkRunID = ctx, turn.RunID
	s.agentStateMu.Unlock()
	if _, err := server.uplinkCurrent(ctx, g, row); err != nil {
		return err
	}
	candidate := row
	row, _, err = server.ls26Uplink.Reserve(ctx, row)
	if err != nil {
		// The insert may have committed even when its response was lost. Fence
		// local authorization first; best-effort persistence cannot delay this.
		s.agentStateMu.Lock()
		if s.ls26UplinkRunID == turn.RunID {
			s.ls26UplinkTurnContext = nil
		}
		s.agentStateMu.Unlock()
		cancelCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_, _ = server.ls26Uplink.Cancel(cancelCtx, candidate.Key, candidate.Proof, "reserve_outcome_unknown")
		return err
	}
	return p.runOwned(ctx, turn, row, emit)
}

func (p ls26OwnerRuntime) runOwned(ctx context.Context, turn phase6.RuntimeTurn, row ls26uplink.Record, emit func(phase6.RuntimeEvent) error) (result error) {
	server := p.base.session.server
	// Cancellation uses an independent background context so a cancelled
	// request cannot discard the durable tombstone.
	defer func() {
		if result != nil {
			c, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			_, _ = server.ls26Uplink.Cancel(c, row.Key, row.Proof, "local_turn_stopped")
		}
	}()
	if row.RunID != turn.RunID || row.TurnID != turn.TurnID || row.TextSHA256 != phase6BytesHash([]byte(turn.Text)) || row.Revision != turn.InputRevision {
		return ls26uplink.ErrConflict
	}
	if row.LiveProcessID != server.ls26UplinkProcess {
		return ls26uplink.ErrProcessMismatch
	}
	deadline, err := time.Parse(time.RFC3339Nano, row.DeadlineAt)
	if err != nil {
		return err
	}
	ctx, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		g, err := server.uplinkGrant()
		if err != nil {
			return err
		}
		if !server.config.LS26UplinkEnabled {
			return ls26uplink.ErrTerminal
		}
		epochs, fence, err := p.base.session.uplinkSnapshot(row.ClientTurnID, row.Epochs.AudioEpoch)
		if err != nil || epochs != row.Epochs || fence != row.CaptureFence {
			return ls26uplink.ErrTerminal
		}
		row, err = server.ls26Uplink.Get(ctx, row.Key)
		if err != nil {
			return err
		}
		switch row.State {
		case ls26uplink.StateCancelled, ls26uplink.StateExpired:
			return ls26uplink.ErrTerminal
		case ls26uplink.StateOutputIntent:
			return ls26uplink.ErrTerminal // never replay uncertain TTS
		case ls26uplink.StateReplyReady:
			claimed, fresh, err := server.ls26Uplink.ClaimOutput(ctx, row.Key, row.Proof, server.ls26UplinkProcess)
			if err != nil {
				return err
			}
			if !fresh {
				return ls26uplink.ErrTerminal
			}
			if _, err := server.uplinkCurrent(ctx, g, claimed); err != nil {
				return err
			}
			// This is one local reply message, NOT a remote agent-turn terminal.
			return emit(phase6.RuntimeEvent{Type: phase6.RuntimeEventOutput, RunID: turn.RunID, TurnID: turn.TurnID,
				Output: phase6.TextOutput{OutputLane: "SPEECH_OUTPUT_LANE_MAIN", OutputID: phase6StableID("impo_output", row.Key, claimed.Reply.MessageID),
					OutputSegmentID: phase6StableID("impo_segment", row.Key, claimed.Reply.MessageID), Text: claimed.Reply.Text, Final: true, SuppressDeviceEffect: true}})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (p ls26OwnerRuntime) CancelRuntimeTurn(ctx context.Context, request phase6.CancelRequest) error {
	s := p.base.session
	if s == nil || s.server == nil {
		return phase6.ErrMissingPort
	}
	if s.ls26UplinkTarget() && s.server.ls26Uplink != nil {
		row, err := s.server.ls26Uplink.GetByRun(ctx, request.Scope.SessionID, request.Scope.RunID)
		if err == nil {
			_, err = s.server.ls26Uplink.Cancel(ctx, row.Key, row.Proof, "local_output_cancelled")
			return err
		}
		if !errors.Is(err, ls26uplink.ErrNotFound) {
			return err
		}
	}
	if s.ls26UplinkTarget() && s.server.config.LS26UplinkEnabled {
		return nil
	} // pre-outbox decision wait
	return p.base.CancelRuntimeTurn(ctx, request)
}

// Existing publication providers deliberately fail open for ordinary replies.
// Device control through Impo requires affirmative evidence, never that fallback.
func uplinkVerdictAdmitted(v phase6ResponseVerdict) bool {
	if !v.Speak {
		return false
	}
	switch v.Reason {
	case "KWS_WAKE", "ASR_KEYWORD_WAKE", "WAKE_ALIAS_MATCH", "TOUCH_ATTENTION", "FIRST_WAKE_TURN", "DEVICE_WAKE_COMMAND", "DEVICE_WAKE_VOCATIVE", "FAST_DECIDE_OK", "JEV_SPEAK", "SAA_OK":
		return true
	default:
		return false
	}
}
func newUplinkProof() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errors.New("uplink_random_unavailable")
	}
	return hex.EncodeToString(b[:]), nil
}

// Only the configured target consults the uplink ledger; a failed uplink store
// must not stall ordinary receipts for every other device.
func (s *Server) ls26UplinkOwnsTerminal(ctx context.Context, terminal phase6.TerminalRecord) (bool, error) {
	if s.ls26UplinkDevice == "" || terminal.DeviceID != s.ls26UplinkDevice {
		return false, nil
	}
	if s.ls26Uplink == nil {
		return false, ls26uplink.ErrInvalid
	}
	_, err := s.ls26Uplink.GetByRun(ctx, terminal.SessionID, terminal.RunID)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ls26uplink.ErrNotFound) {
		return false, nil
	}
	return false, err
}

// StartupError is checked before opening listeners. Enabling this integration
// with missing configuration must never silently run the ordinary owner.
func (s *Server) StartupError() error {
	if err := config.ValidateLS26Uplink(s.config); err != nil {
		return err
	}
	if s.config.LS26UplinkGrantID != "" && (s.ls26Uplink == nil || s.ls26UplinkDevice == "" || s.ls26UplinkScope.SourceNodeID == "") {
		return errors.New("uplink_ownership_store_not_ready")
	}
	if !s.config.LS26UplinkEnabled {
		return nil
	}
	if _, err := s.uplinkGrant(); err != nil {
		return errors.New("uplink_grant_not_ready")
	}
	if s.phase6Store == nil || s.phase6InitErr != nil || s.devices == nil || s.accountVerifier == nil {
		return errors.New("uplink_admission_dependencies_not_ready")
	}
	return nil
}
