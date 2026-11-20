// Package ls26control stores a one-shot reservation before a device tool call.
// An unfinished reservation is deliberately unknown and is never dispatched again.
package ls26control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

var ErrNotFound = errors.New("operation not found")

type Scope struct {
	UserID        string `json:"user_id"`
	TenantID      string `json:"tenant_id"`
	ProductID     string `json:"product_id"`
	DeviceID      string `json:"device_id"`
	RobotDeviceID string `json:"robot_device_id"`
}

type Request struct {
	RequestID           string         `json:"request_id"`
	InvokeID            string         `json:"invoke_id"`
	SourceNodeID        string         `json:"source_node_id"`
	ActionID            string         `json:"action_id"`
	SessionID           string         `json:"session_id"`
	ConnectionEpoch     uint64         `json:"connection_epoch"`
	CatalogVersion      string         `json:"catalog_version"`
	DeadlineAt          string         `json:"deadline_at"`
	ToolName            string         `json:"tool_name"`
	Arguments           map[string]any `json:"arguments"`
	VoiceContextVersion string         `json:"voice_context_version,omitempty"`
	AudioEpoch          uint64         `json:"audio_epoch,omitempty"`
	MediaEpoch          uint64         `json:"media_epoch,omitempty"`
	SessionGeneration   uint64         `json:"session_generation,omitempty"`
	CoordinatorEpoch    uint64         `json:"coordinator_epoch,omitempty"`
	TextSHA256          string         `json:"text_sha256,omitempty"`
}

// Speech never promotes local synthesis/EOS to physical completion.
type Speech struct {
	Owner              string `json:"owner"`
	TextSHA256         string `json:"text_sha256"`
	RunID              string `json:"run_id"`
	OutputID           string `json:"output_id"`
	DeliveryID         string `json:"delivery_id"`
	PlaybackGeneration uint64 `json:"playback_generation"`
	SessionGeneration  uint64 `json:"session_generation"`
	CoordinatorEpoch   uint64 `json:"coordinator_epoch"`
	MediaEpoch         uint64 `json:"media_epoch"`
	AudioEpoch         uint64 `json:"audio_epoch"`
	SynthesisCompleted *bool  `json:"synthesis_completed"`
	LocalStreamSent    *bool  `json:"local_stream_sent"`
	DeviceStarted      *bool  `json:"device_started"`
	DeviceCompleted    *bool  `json:"device_completed"`
	DeviceCancelled    *bool  `json:"device_cancelled"`
	DeviceFailed       *bool  `json:"device_failed"`
}

type Operation struct {
	Request
	Scope
	GrantID                string  `json:"-"`
	Fingerprint            string  `json:"-"`
	RequestedAt            string  `json:"requested_at"`
	UpdatedAt              string  `json:"updated_at"`
	Status                 string  `json:"status"`
	Reason                 string  `json:"reason"`
	DispatchIntentRecorded bool    `json:"dispatch_intent_recorded"`
	NotDispatched          *bool   `json:"not_dispatched"`
	DeviceReceived         *bool   `json:"device_received"`
	ExecutionStarted       *bool   `json:"execution_started"`
	ExecutionCompleted     *bool   `json:"execution_completed"`
	ReportedVolume         *int    `json:"reported_volume"`
	GatewayStatus          string  `json:"gateway_status,omitempty"`
	AcknowledgedAt         string  `json:"acknowledged_at,omitempty"`
	DispatchedAt           string  `json:"dispatched_at,omitempty"`
	CompletionScope        string  `json:"completion_scope,omitempty"`
	Speech                 *Speech `json:"speech,omitempty"`
}

// Keep the observed cold-idle zero explicit in durable voice evidence while
// preserving the existing volume schema and request fingerprint encoding.
func (o Operation) MarshalJSON() ([]byte, error) {
	type plain Operation
	if o.Speech != nil && o.AudioEpoch == 0 {
		return json.Marshal(struct {
			plain
			AudioEpoch uint64 `json:"audio_epoch"`
		}{plain: plain(o), AudioEpoch: 0})
	}
	return json.Marshal(plain(o))
}

func Digest(grantID string, scope Scope, request Request) string {
	raw, _ := json.Marshal([]any{grantID, scope, request})
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

type Store interface {
	// Reserve commits before returning fresh=true. On collision return the
	// original immutable binding, including an unfinished/unknown reservation.
	Reserve(context.Context, Operation) (operation Operation, fresh bool, err error)
	Get(context.Context, string) (Operation, error)
	Finish(context.Context, Operation) error
	Ready(context.Context) error
	Close() error
}
