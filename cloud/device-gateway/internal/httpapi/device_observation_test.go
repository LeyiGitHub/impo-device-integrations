package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"sync"
	"testing"
	"time"

	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/robot"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type deviceObservationRPCFixture struct {
	gatewayv1.UnimplementedGatewayRuntimeServiceServer
	mu          sync.Mutex
	reports     []*gatewayv1.ReportDeviceStateRequest
	events      []*gatewayv1.SubmitDeviceApplicationEventRequest
	workload    string
	rejectState bool
	rejectEvent bool
	latestState *gatewayv1.DeviceStateObservation
	stateError  error
	eventError  error
}

func (f *deviceObservationRPCFixture) GetDeviceState(context.Context, *gatewayv1.GetDeviceStateRequest) (*gatewayv1.GetDeviceStateResponse, error) {
	if f.stateError != nil {
		return nil, f.stateError
	}
	if f.latestState != nil {
		return &gatewayv1.GetDeviceStateResponse{Observation: f.latestState}, nil
	}
	return &gatewayv1.GetDeviceStateResponse{Observation: &gatewayv1.DeviceStateObservation{SourceRevision: 41}}, nil
}
func (f *deviceObservationRPCFixture) ReportDeviceState(_ context.Context, r *gatewayv1.ReportDeviceStateRequest) (*gatewayv1.ReportDeviceStateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reports = append(f.reports, r)
	return &gatewayv1.ReportDeviceStateResponse{Accepted: !f.rejectState, Revision: r.Observation.SourceRevision}, nil
}
func (f *deviceObservationRPCFixture) SubmitDeviceApplicationEvent(ctx context.Context, r *gatewayv1.SubmitDeviceApplicationEventRequest) (*gatewayv1.SubmitDeviceApplicationEventResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, r)
	md, _ := metadata.FromIncomingContext(ctx)
	f.workload = firstNonEmpty(md.Get(phase6RuntimeWorkloadMetadataKey)...)
	if f.eventError != nil {
		return nil, f.eventError
	}
	return &gatewayv1.SubmitDeviceApplicationEventResponse{Accepted: !f.rejectEvent, TaskIds: []string{"task-1"}}, nil
}

func TestDeviceObservationDisabledCompatibilityDoesNotHideOutages(t *testing.T) {
	for _, tc := range []struct {
		name               string
		stateErr, eventErr error
		want               codes.Code
	}{
		{"old_runtime_disabled", nil, status.Error(codes.Unavailable, "dependency disabled"), codes.FailedPrecondition},
		{"new_runtime_disabled", nil, status.Error(codes.FailedPrecondition, "application events disabled"), codes.FailedPrecondition},
		{"real_outage", nil, status.Error(codes.Unavailable, "connection refused"), codes.Unavailable},
		{"timeout", nil, status.Error(codes.DeadlineExceeded, "timeout"), codes.DeadlineExceeded},
		{"rate_limited", nil, status.Error(codes.ResourceExhausted, "busy"), codes.ResourceExhausted},
		{"state_failure_not_reclassified", status.Error(codes.Unavailable, "dependency disabled"), nil, codes.Unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &deviceObservationRPCFixture{stateError: tc.stateErr, eventError: tc.eventErr}
			address := startPhase6GatewayRuntimeServer(t, fixture)
			cfg := config.Config{AgentRuntime: config.AgentRuntime{Enabled: true, Address: address, WorkloadID: "device-gateway"}}
			s := &Session{Context: t.Context(), ID: "session-1", controlEpoch: 2, server: &Server{config: cfg}}
			conn, err := phase6RuntimeClientConn(address, cfg.AgentRuntime)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_, err = s.forwardDeviceObservation(t.Context(), gatewayv1.NewGatewayRuntimeServiceClient(conn), observationTestFrame())
			if status.Code(err) != tc.want {
				t.Fatalf("error=%v want=%s", err, tc.want)
			}
			// Heartbeats must continue even when application event submission is disabled.
			if tc.stateErr == nil {
				frame := observationTestFrame()
				frame.Action, frame.EventType, frame.ResourceKey, frame.EventVersion, frame.Attributes = "device_state", "", "", 0, nil
				ack, err := s.forwardDeviceObservation(t.Context(), gatewayv1.NewGatewayRuntimeServiceClient(conn), frame)
				if err != nil || !ack.GetAccepted() {
					t.Fatalf("heartbeat blocked: %v %v", ack, err)
				}
			}
		})
	}
}

func TestDeviceObservationDoesNotAcknowledgeUncommittedEvent(t *testing.T) {
	fixture := &deviceObservationRPCFixture{rejectEvent: true}
	address := startPhase6GatewayRuntimeServer(t, fixture)
	cfg := config.Config{AgentRuntime: config.AgentRuntime{Enabled: true, Address: address, WorkloadID: "device-gateway"}}
	cfg.Phase6Gateway.GatewayInstanceID = "gateway-1"
	s := &Session{Context: t.Context(), ID: "session-1", TenantID: "tenant", ProductID: "product", DeviceID: "device", controlEpoch: 2,
		param: robot.InteractionParam{DeviceApplicationEvents: true}, server: &Server{config: cfg}}
	conn, err := phase6RuntimeClientConn(address, cfg.AgentRuntime)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	response, err := s.forwardDeviceObservation(t.Context(), gatewayv1.NewGatewayRuntimeServiceClient(conn), observationTestFrame())
	if status.Code(err) != codes.FailedPrecondition || response.GetAccepted() {
		t.Fatalf("uncommitted event acknowledged: %v %v", response, err)
	}
}

func TestDeviceObservationRetryKeepsNewerState(t *testing.T) {
	f := observationTestFrame()
	cfg := config.Config{AgentRuntime: config.AgentRuntime{Enabled: true, WorkloadID: "device-gateway"}}
	cfg.Phase6Gateway.GatewayInstanceID = "gateway-1"
	s := &Session{Context: t.Context(), ID: "session-1", TenantID: "tenant", ProductID: "product", DeviceID: "device", controlEpoch: 2,
		param: robot.InteractionParam{DeviceApplicationEvents: true}, server: &Server{config: cfg}}
	fixture := &deviceObservationRPCFixture{latestState: &gatewayv1.DeviceStateObservation{
		SourceRevision: 42, ObservedUnixMs: f.OccurredUnixMS + 1, ConnectionEpoch: phase6ObservationConnectionEpoch(s, 2),
	}}
	address := startPhase6GatewayRuntimeServer(t, fixture)
	conn, err := phase6RuntimeClientConn(address, cfg.AgentRuntime)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	response, err := s.forwardDeviceObservation(t.Context(), gatewayv1.NewGatewayRuntimeServiceClient(conn), f)
	if err != nil || !response.GetAccepted() {
		t.Fatalf("event retry: %v %v", response, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.reports) != 0 || len(fixture.events) != 1 {
		t.Fatal("older retry overwrote newer observation or skipped ingress")
	}
}
func observationTestFrame() deviceObservationFrame {
	now := time.Now().UnixMilli()
	return deviceObservationFrame{Action: "device_event", ID: "wake-1", ControlSessionID: "session-1", ConnectionEpoch: 2, Sequence: 1,
		EventType: "device.wake", EventVersion: 1, ResourceKey: "interaction", OccurredUnixMS: now, ExpiresUnixMS: now + 30000,
		Attributes: map[string]string{"source": "keyword"}, Resources: []deviceObservedResource{{Key: "interaction", State: "listening"}}}
}

func TestDeviceObservationCanonicalRPC(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed", true: "state-rejected"}[reject], func(t *testing.T) {
			fixture := &deviceObservationRPCFixture{rejectState: reject}
			address := startPhase6GatewayRuntimeServer(t, fixture)
			cfg := config.Config{AgentRuntime: config.AgentRuntime{Enabled: true, Address: address, WorkloadID: "device-gateway"}}
			cfg.Phase6Gateway.GatewayInstanceID = "gateway-1"
			s := &Session{Context: t.Context(), ID: "session-1", TenantID: "trusted-tenant", ProductID: "reachy-mini", DeviceID: "trusted-device", controlEpoch: 2,
				param: robot.InteractionParam{DeviceApplicationEvents: true}, server: &Server{config: cfg}}
			conn, err := phase6RuntimeClientConn(address, cfg.AgentRuntime)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			response, err := s.forwardDeviceObservation(ctx, gatewayv1.NewGatewayRuntimeServiceClient(conn), observationTestFrame())
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if reject {
				if status.Code(err) != codes.FailedPrecondition || len(fixture.events) != 0 {
					t.Fatalf("rejected state dispatched event: %v", err)
				}
				return
			}
			if err != nil || !response.GetAccepted() || len(fixture.events) != 1 {
				t.Fatalf("event receipt: %v %v", response, err)
			}
			e := fixture.events[0]
			if e.Context.TenantId != s.TenantID || e.Context.DeviceId != s.DeviceID || e.ProductId != s.ProductID || fixture.workload != "device-gateway" {
				t.Fatalf("untrusted event scope: %v", e)
			}
			if len(fixture.reports) != 1 || fixture.reports[0].Observation.SourceRevision != 42 || e.ConnectionEpoch != phase6ObservationConnectionEpoch(s, 2) {
				t.Fatal("durable revision/connection not propagated")
			}
		})
	}
}

func TestDeviceObservationRejectsUnsafeFrames(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*deviceObservationFrame)
	}{
		{"expired", func(f *deviceObservationFrame) { f.ExpiresUnixMS = time.Now().UnixMilli() - 1 }},
		{"unknown-resource", func(f *deviceObservationFrame) { f.ResourceKey = "other" }},
		{"duplicate-resource", func(f *deviceObservationFrame) { f.Resources = append(f.Resources, f.Resources[0]) }},
		{"zero-sequence", func(f *deviceObservationFrame) { f.Sequence = 0 }},
		{"invalid-attribute", func(f *deviceObservationFrame) { f.Attributes = map[string]string{"source": "\x00"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := observationTestFrame()
			tc.edit(&f)
			if f.validate(time.Now()) == nil {
				t.Fatal("unsafe frame accepted")
			}
		})
	}
	f := observationTestFrame()
	f.ConnectionEpoch = 1
	s := &Session{Context: t.Context(), ID: "session-1", controlEpoch: 2}
	if _, err := s.forwardDeviceObservation(t.Context(), nil, f); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("stale connection accepted: %v", err)
	}
	// Unknown identity and action fields cannot be supplied by firmware.
	body, err := json.Marshal(observationTestFrame())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	fields["tenant_id"] = "spoofed"
	body, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if !s.handleDeviceObservationFrame(body) || s.deviceEventsQueue != nil {
		t.Fatal("spoofed observation entered worker")
	}
}

func TestDeviceObservationConnectionTokenSurvivesOnlySameSession(t *testing.T) {
	a := &Session{ID: "a", param: robot.InteractionParam{DeviceApplicationEvents: true}}
	b := &Session{ID: "b", param: robot.InteractionParam{DeviceApplicationEvents: true}}
	if phase6ObservationConnectionEpoch(a, 1) == phase6ObservationConnectionEpoch(b, 1) || phase6ObservationConnectionEpoch(a, 1) == phase6ObservationConnectionEpoch(a, 2) {
		t.Fatal("connection token reused")
	}
}

func TestDeviceObservationWorkerReturnsCorrectRetryAck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		reason string
		retry  bool
	}{
		{"legacy_disabled", status.Error(codes.Unavailable, "dependency disabled"), "APPLICATION_EVENTS_DISABLED", false},
		{"disabled", status.Error(codes.FailedPrecondition, "application events disabled"), "APPLICATION_EVENTS_DISABLED", false},
		{"temporary_outage", status.Error(codes.Unavailable, "upstream temporarily unavailable"), "Unavailable", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &deviceObservationRPCFixture{eventError: tc.err}
			cfg := testConfig()
			cfg.AgentRuntime = config.AgentRuntime{Enabled: true, Address: startPhase6GatewayRuntimeServer(t, fixture), WorkloadID: "device-gateway"}
			cfg.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
			srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
			defer srv.Close()
			param := base64.StdEncoding.EncodeToString([]byte(`{"scene":"main","device_application_events":true}`))
			client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t), "/v1/interaction?param="+url.QueryEscape(param))
			defer client.close()
			client.readJSON(t)
			s := srv.latestSession("tenant_dev", "device_dev")
			frame := observationTestFrame()
			frame.ControlSessionID, frame.ConnectionEpoch = s.ID, s.currentControlEpoch()
			body, err := json.Marshal(frame)
			if err != nil {
				t.Fatal(err)
			}
			client.writeText(t, string(body))
			if err := client.conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			ack := client.readJSON(t)
			if ack["action"] != "device_event_ack" || ack["event_id"] != frame.ID || ack["accepted"] != false || ack["retryable"] != tc.retry || ack["reason_code"] != tc.reason {
				t.Fatalf("wrong ack: %+v", ack)
			}
			frame.Action, frame.EventType, frame.EventVersion, frame.ResourceKey, frame.Attributes = "device_state", "", 0, "", nil
			frame.ID, frame.Sequence = "heartbeat", 2
			body, err = json.Marshal(frame)
			if err != nil {
				t.Fatal(err)
			}
			client.writeText(t, string(body))
			ack = client.readJSON(t)
			if ack["action"] != "device_state_ack" || ack["accepted"] != true {
				t.Fatalf("event failure blocked heartbeat: %+v", ack)
			}
		})
	}
}
