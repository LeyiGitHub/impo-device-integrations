// Package ls26uplink owns the durable, single-device accepted-final outbox.
// Records are never deleted or replayed to recover an uncertain output.
package ls26uplink

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"device-gateway/internal/ls26control"
)

const (
	StateAccepted     = "accepted"
	StateReplyReady   = "reply_ready"
	StateOutputIntent = "output_intent"
	StateCancelled    = "cancelled"
	StateExpired      = "expired"
)

var (
	ErrNotFound        = errors.New("uplink_not_found")
	ErrConflict        = errors.New("uplink_body_conflict")
	ErrUnauthorized    = errors.New("uplink_proof_mismatch")
	ErrExpired         = errors.New("uplink_expired")
	ErrProcessMismatch = errors.New("uplink_process_mismatch")
	ErrInvalid         = errors.New("uplink_invalid")
	ErrTerminal        = errors.New("uplink_terminal")
)

type Scope struct {
	UserID        string `json:"user_id"`
	TenantID      string `json:"tenant_id"`
	ProductID     string `json:"product_id"`
	DeviceID      string `json:"device_id"`
	RobotDeviceID string `json:"robot_device_id"`
	SourceNodeID  string `json:"source_node_id"`
}

type Epochs struct {
	ConnectionEpoch   uint64 `json:"connection_epoch"`
	AudioEpoch        uint64 `json:"audio_epoch"`
	MediaEpoch        uint64 `json:"media_epoch"`
	SessionGeneration uint64 `json:"session_generation"`
	CoordinatorEpoch  uint64 `json:"coordinator_epoch"`
}

type Reply struct {
	ParentID   string `json:"parent_id"`
	MessageID  string `json:"message_id"`
	Text       string `json:"text"`
	TextSHA256 string `json:"text_sha256"`
}

type Record struct {
	Key           string `json:"key"`
	Scope         Scope  `json:"scope"`
	SessionID     string `json:"session_id"`
	ClientTurnID  string `json:"client_turn_id"`
	RunID         string `json:"run_id"`
	TurnID        string `json:"turn_id"`
	UtteranceID   string `json:"utterance_id"`
	Revision      uint64 `json:"revision"`
	Epochs        Epochs `json:"epochs"`
	CaptureFence  uint64 `json:"capture_fence"`
	LiveProcessID string `json:"live_process_id"`
	Owner         string `json:"owner"`
	Proof         string `json:"proof"`
	Text          string `json:"text"`
	TextSHA256    string `json:"text_sha256"`
	AcceptedAt    string `json:"accepted_at"`
	DeadlineAt    string `json:"deadline_at"`
	State         string `json:"state"`
	Reply         *Reply `json:"reply,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

type Store interface {
	Reserve(context.Context, Record) (Record, bool, error)
	Get(context.Context, string) (Record, error)
	GetByRun(context.Context, string, string) (Record, error)
	Next(context.Context, Scope, int) ([]Record, error)
	SetReply(context.Context, string, string, Reply) (Record, error)
	ClaimOutput(context.Context, string, string, string) (Record, bool, error)
	Cancel(context.Context, string, string, string) (Record, error)
	Close() error
}

func validScope(s Scope) bool {
	for _, v := range []string{s.UserID, s.TenantID, s.ProductID, s.DeviceID, s.RobotDeviceID, s.SourceNodeID} {
		if !ls26control.ValidID(v) {
			return false
		}
	}
	return true
}

func digest(v any) string {
	raw, _ := json.Marshal(v)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func textHash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// CanonicalKey excludes revision/body/proof. A changed body cannot create a new
// reservation for the same scope/session/client turn by choosing another key.
func CanonicalKey(s Scope, sessionID, clientTurnID string) string {
	return "ls26-uplink-" + digest([]any{s, sessionID, clientTurnID})
}

func immutableFingerprint(r Record) string {
	r.State, r.Reply, r.Reason = "", nil, ""
	return digest(r)
}

func validateRecord(r Record, now time.Time) error {
	if !validScope(r.Scope) || r.Key != CanonicalKey(r.Scope, r.SessionID, r.ClientTurnID) ||
		r.Owner != "impo" || r.State != StateAccepted || r.Reply != nil || r.Reason != "" || r.Revision == 0 {
		return ErrInvalid
	}
	for _, v := range []string{r.SessionID, r.ClientTurnID, r.RunID, r.TurnID, r.UtteranceID, r.LiveProcessID, r.Proof} {
		if !ls26control.ValidID(v) {
			return ErrInvalid
		}
	}
	if len(r.Proof) < 32 || r.Epochs.ConnectionEpoch == 0 || r.Epochs.AudioEpoch == 0 || r.Epochs.MediaEpoch == 0 || r.Epochs.SessionGeneration == 0 || r.Epochs.CoordinatorEpoch == 0 {
		return ErrInvalid
	}
	if !utf8.ValidString(r.Text) || strings.TrimSpace(r.Text) == "" || len(r.Text) > 16*1024 || r.TextSHA256 != textHash(r.Text) {
		return ErrInvalid
	}
	a, e1 := time.Parse(time.RFC3339Nano, r.AcceptedAt)
	d, e2 := time.Parse(time.RFC3339Nano, r.DeadlineAt)
	if e1 != nil || e2 != nil || !d.After(a) || d.Sub(a) > 120*time.Second || a.After(now.Add(2*time.Second)) {
		return ErrInvalid
	}
	return nil
}

func checkProof(r Record, proof string) error {
	if subtle.ConstantTimeCompare([]byte(r.Proof), []byte(proof)) != 1 {
		return ErrUnauthorized
	}
	return nil
}

func expired(r Record, now time.Time) bool {
	d, e := time.Parse(time.RFC3339Nano, r.DeadlineAt)
	return e != nil || !now.Before(d)
}

func setReply(r Record, proof string, reply Reply, now time.Time) (Record, error) {
	if err := checkProof(r, proof); err != nil {
		return r, err
	}
	if !ls26control.ValidID(reply.ParentID) || !ls26control.ValidID(reply.MessageID) || !utf8.ValidString(reply.Text) || strings.TrimSpace(reply.Text) == "" || len(reply.Text) > 320 || utf8.RuneCountInString(reply.Text) > 80 || reply.TextSHA256 != textHash(reply.Text) {
		return r, ErrInvalid
	}
	if r.State == StateCancelled || r.State == StateExpired {
		return r, ErrTerminal
	}
	if r.Reply != nil {
		if *r.Reply != reply {
			return r, ErrConflict
		}
		return r, nil
	}
	if r.State != StateAccepted {
		return r, ErrTerminal
	}
	if expired(r, now) {
		return r, ErrExpired
	}
	r.Reply = &reply
	r.State = StateReplyReady
	return r, nil
}

func claimOutput(r Record, proof, process string, now time.Time) (Record, bool, error) {
	if err := checkProof(r, proof); err != nil {
		return r, false, err
	}
	if process == "" || r.LiveProcessID != process {
		return r, false, ErrProcessMismatch
	}
	if r.State == StateOutputIntent {
		return r, false, nil
	}
	if r.State != StateReplyReady || r.Reply == nil {
		return r, false, ErrTerminal
	}
	if expired(r, now) {
		return r, false, ErrExpired
	}
	r.State = StateOutputIntent
	return r, true, nil
}

func cancel(r Record, proof, reason string) (Record, error) {
	if err := checkProof(r, proof); err != nil {
		return r, err
	}
	if !ls26control.ValidID(reason) {
		return r, ErrInvalid
	}
	if r.State == StateCancelled || r.State == StateExpired {
		return r, nil
	}
	r.State, r.Reason = StateCancelled, reason
	return r, nil
}
