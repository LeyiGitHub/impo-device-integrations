package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A device reports observations only: tenant/product/device/workload and the
// connection fence are supplied by the authenticated Gateway, never this body.
type deviceObservationFrame struct {
	Action           string                   `json:"action"`
	ID               string                   `json:"event_id"`
	ControlSessionID string                   `json:"control_session_id"`
	ConnectionEpoch  uint64                   `json:"connection_epoch"`
	Sequence         uint64                   `json:"sequence"`
	EventType        string                   `json:"event_type,omitempty"`
	EventVersion     uint32                   `json:"event_version,omitempty"`
	ResourceKey      string                   `json:"resource_key,omitempty"`
	Attributes       map[string]string        `json:"attributes,omitempty"`
	OccurredUnixMS   int64                    `json:"occurred_unix_ms"`
	ExpiresUnixMS    int64                    `json:"expires_unix_ms"`
	Resources        []deviceObservedResource `json:"resources"`
}

type deviceObservedResource struct {
	Key   string `json:"resource_key"`
	State string `json:"state"`
}

func observationToken(v string) bool {
	return v != "" && len(v) <= 192 && utf8.ValidString(v) && !strings.ContainsAny(v, " \t\r\n\x00")
}

func (f deviceObservationFrame) validate(now time.Time) error {
	return f.validateWithFutureSkew(now, time.Second)
}

func (f deviceObservationFrame) validateWithFutureSkew(now time.Time, futureSkew time.Duration) error {
	if !observationToken(f.ID) || !observationToken(f.ControlSessionID) || f.ConnectionEpoch == 0 || f.Sequence == 0 || f.Sequence >= 1<<63 || f.OccurredUnixMS <= 0 || f.ExpiresUnixMS <= f.OccurredUnixMS || f.ExpiresUnixMS-f.OccurredUnixMS > 30000 || f.ExpiresUnixMS <= now.UnixMilli() || f.OccurredUnixMS > now.Add(futureSkew).UnixMilli() || len(f.Resources) == 0 || len(f.Resources) > 16 || len(f.Attributes) > 16 {
		return status.Error(codes.InvalidArgument, "invalid observation bounds")
	}
	seen := make(map[string]bool, len(f.Resources))
	for _, r := range f.Resources {
		if !observationToken(r.Key) || !observationToken(r.State) || seen[r.Key] {
			return status.Error(codes.InvalidArgument, "invalid observation resource")
		}
		seen[r.Key] = true
	}
	for k, v := range f.Attributes {
		if !observationToken(k) || len(v) > 256 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return status.Error(codes.InvalidArgument, "invalid event attributes")
		}
	}
	if f.Action == "device_event" {
		if !observationToken(f.EventType) || f.EventVersion == 0 || !seen[f.ResourceKey] {
			return status.Error(codes.InvalidArgument, "invalid event identity")
		}
	} else if f.Action != "device_state" || f.EventType != "" || f.EventVersion != 0 || f.ResourceKey != "" || len(f.Attributes) != 0 {
		return status.Error(codes.InvalidArgument, "invalid state observation")
	}
	return nil
}

// Opted-in devices get a token unique across reconnects AND new Sessions. Old
// devices retain the existing numeric token. The same token travels in Main's
// capability snapshot and the independent observation/event plane.
func phase6ObservationConnectionEpoch(s *Session, epoch uint64) string {
	if s != nil && s.param.DeviceApplicationEvents {
		return phase6StableID("connection", s.ID, epoch)
	}
	return fmt.Sprint(epoch)
}

func (s *Session) handleDeviceObservationFrame(data []byte) bool {
	var header struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(data, &header) != nil || (header.Action != "device_event" && header.Action != "device_state") {
		return false
	}
	var frame deviceObservationFrame
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&frame)
	if err == nil {
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			err = status.Error(codes.InvalidArgument, "trailing observation data")
		}
	}
	if len(data) > 8192 || err != nil {
		s.writeDeviceObservationAck(frame, nil, "INVALID_ARGUMENT", false)
		return true
	}
	if !s.param.DeviceApplicationEvents || s.server == nil || !s.server.config.Phase6Gateway.Cutover() {
		s.writeDeviceObservationAck(frame, nil, "EVENT_PLANE_UNAVAILABLE", false)
		return true
	}
	if err := frame.validate(time.Now()); err != nil {
		s.writeDeviceObservationAck(frame, nil, "INVALID_ARGUMENT", false)
		return true
	}
	if frame.ControlSessionID != s.ID || frame.ConnectionEpoch != s.currentControlEpoch() {
		s.writeDeviceObservationAck(frame, nil, "STALE_CONNECTION", false)
		return true
	}
	s.deviceEventsOnce.Do(func() {
		// At most 16 small reports (128 KiB), independently bounded from PCM/MCP.
		// Overflow gets a retryable NACK; nothing is silently reported accepted.
		s.deviceEventsQueue = make(chan deviceObservationFrame, 16)
		go s.runDeviceObservationWorker(s.Context)
	})
	select {
	case <-s.Context.Done():
		s.writeDeviceObservationAck(frame, nil, "SESSION_CLOSED", false)
	case s.deviceEventsQueue <- frame:
		// Attention belongs to the authenticated ingress, not the asynchronous
		// application's pause task or its persistence/receipt latency.
		s.recordPhase6WakeAdmission(frame, time.Now())
	default:
		s.writeDeviceObservationAck(frame, nil, "QUEUE_FULL", true)
	}
	return true
}

func (s *Session) runDeviceObservationWorker(ctx context.Context) {
	cfg := s.server.config.AgentRuntime
	conn, err := phase6RuntimeClientConn(cfg.Address, cfg)
	if err != nil {
		s.server.warn(ctx, "device_gateway.device_event.client_unavailable", s.ID, map[string]any{"code": "CLIENT_UNAVAILABLE"})
	}
	if conn != nil {
		defer conn.Close()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-s.deviceEventsQueue:
			if conn == nil || !cfg.Enabled || cfg.Address == "" {
				s.writeDeviceObservationAck(frame, nil, "RUNTIME_UNAVAILABLE", true)
				continue
			}
			callCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			response, err := s.forwardDeviceObservation(callCtx, gatewayv1.NewGatewayRuntimeServiceClient(conn), frame)
			cancel()
			if err != nil {
				code := status.Code(err)
				retry := code == codes.Unavailable || code == codes.DeadlineExceeded || code == codes.ResourceExhausted
				reason := code.String()
				if code == codes.FailedPrecondition && status.Convert(err).Message() == "application events disabled" {
					reason = "APPLICATION_EVENTS_DISABLED"
				}
				s.writeDeviceObservationAck(frame, nil, reason, retry)
				s.server.warn(ctx, "device_gateway.device_event.runtime_rejected", s.ID, map[string]any{"event_id": frame.ID, "event_type": frame.EventType, "code": code.String(), "reason_code": reason, "retryable": retry, "error": err.Error()})
				continue
			}
			s.writeDeviceObservationAck(frame, response, "", false)
			s.server.log(ctx, "device_gateway.device_event.runtime_committed", s.ID, map[string]any{"event_id": frame.ID, "event_type": frame.EventType, "task_ids": response.GetTaskIds(), "duplicate": response.GetDuplicate()})
		}
	}
}

func (s *Session) observationScope(frame deviceObservationFrame) phase6.Scope {
	return phase6.Scope{RequestID: frame.ID, TraceID: s.TraceID, TenantID: s.TenantID, SubjectID: s.RobotDeviceID, DeviceID: s.DeviceID, SessionID: s.ID, IdempotencyKey: frame.ID}
}

func (s *Session) forwardDeviceObservation(ctx context.Context, client gatewayv1.GatewayRuntimeServiceClient, frame deviceObservationFrame) (*gatewayv1.SubmitDeviceApplicationEventResponse, error) {
	if frame.ControlSessionID != s.ID || frame.ConnectionEpoch != s.currentControlEpoch() {
		return nil, status.Error(codes.FailedPrecondition, "stale observation connection")
	}
	if err := frame.validate(time.Now()); err != nil {
		return nil, err
	}
	workload := s.server.config.AgentRuntime.WorkloadID
	ctx = phase6RuntimeOutgoingContext(ctx, workload)
	requestContext := phase6RequestContextPB(s.observationScope(frame), workload, deadlineUnixMS(ctx))
	// Read the durable revision, not wall-clock counters or an in-memory reset.
	// Conflicting reporters fail CAS in Runtime; they never overwrite a newer report.
	state, err := client.GetDeviceState(ctx, &gatewayv1.GetDeviceStateRequest{Context: requestContext, ProductId: s.ProductID})
	if err != nil && status.Code(err) != codes.NotFound {
		return nil, fmt.Errorf("get device observation: %w", err)
	}
	revision := state.GetObservation().GetSourceRevision() + 1
	if revision == 0 || revision >= 1<<63 {
		return nil, status.Error(codes.OutOfRange, "observation revision exhausted")
	}
	resources := make([]*gatewayv1.DeviceResourceState, 0, len(frame.Resources))
	for _, r := range frame.Resources {
		resources = append(resources, &gatewayv1.DeviceResourceState{ResourceKey: r.Key, State: r.State})
	}
	observation := state.GetObservation()
	// A retry of an older event must not project its old resource snapshot over
	// a newer observation. Keep that newer same-connection observation instead.
	if observation.GetObservedUnixMs() <= frame.OccurredUnixMS || observation.GetConnectionEpoch() != phase6ObservationConnectionEpoch(s, frame.ConnectionEpoch) {
		report, reportErr := client.ReportDeviceState(ctx, &gatewayv1.ReportDeviceStateRequest{Context: requestContext, Observation: &gatewayv1.DeviceStateObservation{
			EventId: phase6StableID("observation", s.ID, frame.ID, revision), ProductId: s.ProductID, GatewayInstanceId: s.server.config.Phase6Gateway.GatewayInstanceID,
			ConnectionEpoch: phase6ObservationConnectionEpoch(s, frame.ConnectionEpoch), SourceRevision: revision, ObservedUnixMs: frame.OccurredUnixMS, ValidUntilUnixMs: frame.ExpiresUnixMS,
			Connection: gatewayv1.DeviceConnectionState_DEVICE_CONNECTION_STATE_ONLINE, Resources: resources,
		}})
		if reportErr != nil {
			return nil, fmt.Errorf("report device observation: %w", reportErr)
		}
		if !report.GetAccepted() {
			return nil, status.Error(codes.FailedPrecondition, "Runtime rejected observation persistence")
		}
	}
	if frame.ConnectionEpoch != s.currentControlEpoch() {
		return nil, status.Error(codes.FailedPrecondition, "observation connection replaced")
	}
	if frame.Action == "device_state" {
		return &gatewayv1.SubmitDeviceApplicationEventResponse{Accepted: true}, nil
	}
	response, err := client.SubmitDeviceApplicationEvent(ctx, &gatewayv1.SubmitDeviceApplicationEventRequest{
		Context: requestContext, ProductId: s.ProductID, EventId: frame.ID, GatewayInstanceId: s.server.config.Phase6Gateway.GatewayInstanceID,
		ConnectionEpoch: phase6ObservationConnectionEpoch(s, frame.ConnectionEpoch), Sequence: frame.Sequence, EventType: frame.EventType, EventVersion: frame.EventVersion,
		ResourceKey: frame.ResourceKey, Attributes: frame.Attributes, ObservedUnixMs: frame.OccurredUnixMS, ExpiresUnixMs: frame.ExpiresUnixMS,
	})
	if err != nil {
		// Older Runtime versions use Unavailable for the disabled feature.
		// Recognize only this exact response from event submission; an outage
		// or a failure in state reporting must remain retryable.
		if status.Code(err) == codes.Unavailable && status.Convert(err).Message() == "dependency disabled" {
			return nil, status.Error(codes.FailedPrecondition, "application events disabled")
		}
		return nil, err
	}
	if !response.GetAccepted() {
		return nil, status.Error(codes.FailedPrecondition, "Runtime did not commit event")
	}
	return response, nil
}

func (s *Session) writeDeviceObservationAck(frame deviceObservationFrame, response *gatewayv1.SubmitDeviceApplicationEventResponse, reason string, retry bool) {
	ack := map[string]any{"action": frame.Action + "_ack", "event_id": frame.ID, "control_session_id": frame.ControlSessionID, "connection_epoch": frame.ConnectionEpoch,
		"accepted": response.GetAccepted(), "duplicate": response.GetDuplicate(), "task_ids": response.GetTaskIds(), "retryable": retry}
	if reason != "" {
		ack["reason_code"] = reason
	}
	if err := s.writeJSON(ack); err != nil && s.server != nil {
		s.server.warn(s.Context, "device_gateway.device_event.ack_write_failed", s.ID, map[string]any{"event_id": frame.ID})
	}
}
