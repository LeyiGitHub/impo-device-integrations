package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"time"

	"device-gateway/internal/command"
	"device-gateway/internal/deviceregistry"
	"device-gateway/internal/ls26control"
	"device-gateway/internal/twin"
)

type ls26Context struct {
	ls26control.Scope
	SourceNodeID      string    `json:"source_node_id"`
	Online            bool      `json:"online"`
	SessionID         string    `json:"session_id"`
	ConnectionEpoch   uint64    `json:"connection_epoch"`
	CatalogVersion    string    `json:"catalog_version"`
	LastSeenAt        string    `json:"last_seen_at"`
	ObservedAt        string    `json:"observed_at"`
	CatalogObservedAt string    `json:"catalog_observed_at"`
	Tools             []MCPTool `json:"tools"`
}

type ls26Error struct {
	code   string
	status int
}

func ls26Failure(code string, status int) *ls26Error { return &ls26Error{code, status} }
func ls26WriteError(w http.ResponseWriter, e *ls26Error) {
	w.Header().Set("Cache-Control", "no-store")
	// This proves only that this HTTP call did not send a device command. A
	// prior operation with the same stable ID may already have executed.
	var prior any
	if e.code == "action_conflict" || e.code == "operation_store_unavailable" {
		prior = true
	}
	writeJSON(w, e.status, map[string]any{"error": e.code, "not_dispatched": true,
		"dispatch_scope": "this_http_request", "prior_operation_may_have_executed": prior})
}

func (s *Server) ls26Authorize(w http.ResponseWriter, r *http.Request) (ls26control.Grant, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if s.config.LS26ControlGrantFile == "" {
		ls26WriteError(w, ls26Failure("not_found", 404))
		return ls26control.Grant{}, false
	}
	g, err := ls26control.Authenticate(s.config.LS26ControlGrantFile, r.Header.Get("Authorization"), time.Now())
	if err != nil {
		if err.Error() == "unauthorized" {
			ls26WriteError(w, ls26Failure("unauthorized", 401))
		} else {
			ls26WriteError(w, ls26Failure("grant_configuration_unavailable", 503))
		}
		return g, false
	}
	if s.ls26Operations == nil {
		ls26WriteError(w, ls26Failure("operation_store_unavailable", 503))
		return g, false
	}
	return g, true
}

func (s *Server) ls26Current(ctx context.Context, g ls26control.Grant, allowSilentProbe bool) (ls26Context, *Session, *ls26Error) {
	out := ls26Context{Scope: g.Scope, SourceNodeID: g.SourceNodeID, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Tools: []MCPTool{}}
	// Never use the stale-binding cache for account-authorized integration control.
	if s.devices == nil {
		return out, nil, ls26Failure("device_registry_unavailable", 503)
	}
	b, err := s.devices.Resolve(ctx, g.RobotDeviceID)
	if err != nil {
		return out, nil, ls26Failure("device_registry_unavailable", 503)
	}
	if b.TenantID != g.TenantID || b.ProductID != g.ProductID || b.DeviceID != g.DeviceID || b.RobotDeviceID != g.RobotDeviceID {
		return out, nil, ls26Failure("grant_target_mismatch", 403)
	}
	if s.accountVerifier == nil {
		return out, nil, ls26Failure("ownership_verification_unavailable", 503)
	}
	if err := s.accountVerifier.VerifyAccountBinding(ctx, b, g.UserID); err != nil {
		if errors.Is(err, deviceregistry.ErrAccountBindingMismatch) {
			return out, nil, ls26Failure("grant_target_mismatch", 403)
		}
		return out, nil, ls26Failure("ownership_verification_unavailable", 503)
	}
	record, seen := s.twins.Get(g.TenantID, g.DeviceID)
	if seen && !record.LastSeenAt.IsZero() {
		out.LastSeenAt = record.LastSeenAt.UTC().Format(time.RFC3339Nano)
	}
	if !seen || record.ConnectionStatus != twin.StatusOnline || record.LastSeenAt.After(time.Now()) {
		return out, nil, nil
	}
	silent := record.LastSeenAt.IsZero() || time.Since(record.LastSeenAt) > 90*time.Second
	// A quiet AIUI socket may receive transport Pongs without application data.
	// Only context may probe its exact authenticated session with tools/list;
	// operation POSTs still require a recent device observation before admission.
	if silent && !allowSilentProbe {
		return out, nil, nil
	}
	session := s.sessionByID(record.SessionID)
	if session == nil || session.sessionKind != "robot-aiui" || session.protocol != sessionProtocolAIUI || session.DeviceID != g.DeviceID || session.RobotDeviceID != g.RobotDeviceID || session.TenantID != g.TenantID || session.ProductID != g.ProductID || session.controlConnection() == nil || (session.Context != nil && session.Context.Err() != nil) {
		return out, nil, nil
	}
	epoch, conn := session.currentControlEpoch(), session.controlConnection()
	capabilities, err := s.ls26Capabilities(ctx, session, epoch, silent)
	if err != nil {
		return out, nil, ls26Failure("capability_unavailable", 503)
	}
	if !session.isCurrentControl(conn, epoch) {
		return out, nil, ls26Failure("epoch_changed", 409)
	}
	current, stillSeen := s.twins.Get(g.TenantID, g.DeviceID)
	if !stillSeen || current.ConnectionStatus != twin.StatusOnline || current.SessionID != session.ID {
		return out, nil, ls26Failure("session_changed", 409)
	}
	if capabilities.DeviceID != g.DeviceID || capabilities.ProductID != g.ProductID || capabilities.SessionID != session.ID {
		return out, nil, ls26Failure("grant_target_mismatch", 403)
	}
	out.Online, out.SessionID, out.ConnectionEpoch, out.CatalogVersion = true, session.ID, epoch, capabilities.CatalogVersion
	out.CatalogObservedAt = capabilities.ObservedAt.UTC().Format(time.RFC3339Nano)
	if silent {
		// This is the correlated device ACK's receipt time, never the HTTP query time.
		out.LastSeenAt = out.CatalogObservedAt
	}
	for _, tool := range capabilities.Tools {
		if tool.Name == "ls.get_device_info" || (tool.Name == "ls.set_volume" && g.AllowVolumeSet) {
			out.Tools = append(out.Tools, MCPTool{Name: tool.Name, InputSchema: cloneMCPMap(tool.InputSchema)})
		}
	}
	return out, session, nil
}

// Core catalogs originate from MCP tools/list. Re-read on the first integration
// request in each control epoch and at least every 30 seconds; do not relabel
// an old connection's catalog as a fresh physical-device observation.
func (s *Server) ls26Capabilities(ctx context.Context, session *Session, epoch uint64, forceRead bool) (MCPCapabilitySnapshot, error) {
	if _, err := s.mcpCapabilitiesAtEpoch(ctx, session, epoch); err != nil {
		return MCPCapabilitySnapshot{}, err
	}
	session.mcpCatalogMu.Lock()
	defer session.mcpCatalogMu.Unlock()
	current := session.capabilitySnapshot()
	verified, _ := s.ls26CatalogEpochs.Load(session.ID)
	if !forceRead && verified == epoch && !current.ObservedAt.IsZero() && time.Since(current.ObservedAt) >= 0 && time.Since(current.ObservedAt) < 30*time.Second {
		return current, nil
	}
	tools, cursor := map[string]MCPTool{}, ""
	for page := 0; page < maxMCPToolListPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		requestedAt := time.Now().UTC()
		result, err := s.dispatchMCPAndAwaitAtEpoch(ctx, session, epoch, newID("ls26_catalog"), "tools/list", params, true)
		if err != nil {
			return MCPCapabilitySnapshot{}, err
		}
		if result.SessionID != session.ID || result.ConnectionEpoch != epoch || result.DeviceID != session.DeviceID || result.ProductID != session.ProductID || result.Method != "tools/list" || result.AcknowledgedAt.Before(requestedAt) || result.AcknowledgedAt.After(time.Now()) {
			return MCPCapabilitySnapshot{}, ErrMCPInvalidToolReply
		}
		items, next, err := decodeMCPToolPage(result.Result)
		if err != nil {
			return MCPCapabilitySnapshot{}, err
		}
		for _, tool := range items {
			tools[tool.Name] = tool
		}
		if next == "" {
			if session.currentControlEpoch() != epoch {
				return MCPCapabilitySnapshot{}, ErrMCPStaleConnection
			}
			session.setMCPCatalog(tools, result.AcknowledgedAt)
			s.ls26CatalogEpochs.Store(session.ID, epoch)
			return session.capabilitySnapshot(), nil
		}
		if next == cursor {
			return MCPCapabilitySnapshot{}, ErrMCPInvalidToolReply
		}
		cursor = next
	}
	return MCPCapabilitySnapshot{}, ErrMCPInvalidToolReply
}

func (s *Server) handleLS26Context(w http.ResponseWriter, r *http.Request) {
	g, ok := s.ls26Authorize(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	out, _, e := s.ls26Current(ctx, g, true)
	if e != nil {
		ls26WriteError(w, e)
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleLS26OperationGet(w http.ResponseWriter, r *http.Request) {
	g, ok := s.ls26Authorize(w, r)
	if !ok {
		return
	}
	id := r.PathValue("actionId")
	if !ls26control.ValidID(id) {
		ls26WriteError(w, ls26Failure("invalid_request", 400))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	op, err := s.ls26Operations.Get(ctx, id)
	if errors.Is(err, ls26control.ErrNotFound) || (err == nil && (!ls26Owned(op, g) || op.Speech != nil)) {
		ls26WriteError(w, ls26Failure("operation_not_found", 404))
		return
	}
	if err != nil {
		ls26WriteError(w, ls26Failure("operation_store_unavailable", 503))
		return
	}
	writeJSON(w, 200, map[string]any{"operation": op})
}

func ls26Owned(op ls26control.Operation, g ls26control.Grant) bool {
	return op.GrantID == g.GrantID && op.Scope == g.Scope && op.SourceNodeID == g.SourceNodeID
}

func ls26Validate(req ls26control.Request, g ls26control.Grant) (time.Time, *ls26Error) {
	if req.VoiceContextVersion != "" || req.AudioEpoch != 0 || req.MediaEpoch != 0 || req.SessionGeneration != 0 || req.CoordinatorEpoch != 0 || req.TextSHA256 != "" {
		return time.Time{}, ls26Failure("invalid_request", 400)
	}
	for _, id := range []string{req.RequestID, req.InvokeID, req.SourceNodeID, req.ActionID, req.SessionID} {
		if !ls26control.ValidID(id) {
			return time.Time{}, ls26Failure("invalid_request", 400)
		}
	}
	if req.SourceNodeID != g.SourceNodeID {
		return time.Time{}, ls26Failure("grant_target_mismatch", 403)
	}
	if req.ConnectionEpoch == 0 || req.CatalogVersion == "" || len(req.CatalogVersion) > 256 || req.Arguments == nil {
		return time.Time{}, ls26Failure("invalid_request", 400)
	}
	deadline, err := time.Parse(time.RFC3339Nano, req.DeadlineAt)
	if err != nil {
		return time.Time{}, ls26Failure("invalid_request", 400)
	}
	switch req.ToolName {
	case "ls.set_volume":
		if !g.AllowVolumeSet {
			return time.Time{}, ls26Failure("write_forbidden", 403)
		}
		value, stringValue := req.Arguments["value"].(string)
		volume, err := strconv.Atoi(value)
		if len(req.Arguments) != 3 || req.Arguments["intent"] != "set" || req.Arguments["unit"] != "百分比" || !stringValue || err != nil || volume < 10 || volume > 100 || strconv.Itoa(volume) != value {
			return time.Time{}, ls26Failure("invalid_arguments", 400)
		}
	case "ls.get_device_info":
		if len(req.Arguments) != 1 || !reflect.DeepEqual(req.Arguments["fields"], []any{"volume"}) {
			return time.Time{}, ls26Failure("invalid_arguments", 400)
		}
	default:
		return time.Time{}, ls26Failure("unsupported_tool", 400)
	}
	return deadline, nil
}

func ls26CheckExpected(req ls26control.Request, current ls26Context) *ls26Error {
	if !current.Online {
		return ls26Failure("device_offline", 503)
	}
	if req.SessionID != current.SessionID {
		return ls26Failure("session_changed", 409)
	}
	if req.ConnectionEpoch != current.ConnectionEpoch {
		return ls26Failure("epoch_changed", 409)
	}
	if req.CatalogVersion != current.CatalogVersion {
		return ls26Failure("catalog_changed", 409)
	}
	for _, tool := range current.Tools {
		if tool.Name == req.ToolName {
			return nil
		}
	}
	return ls26Failure("unsupported_tool", 400)
}

func (s *Server) handleLS26OperationCreate(w http.ResponseWriter, r *http.Request) {
	g, ok := s.ls26Authorize(w, r)
	if !ok {
		return
	}
	var req ls26control.Request
	raw, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if readErr != nil || ls26control.DecodeStrict(raw, &req) != nil {
		ls26WriteError(w, ls26Failure("invalid_request", 400))
		return
	}
	deadline, e := ls26Validate(req, g)
	if e != nil {
		ls26WriteError(w, e)
		return
	}
	fingerprint := ls26control.Digest(g.GrantID, g.Scope, req)
	// A duplicate may be queried/replayed even after its deadline or disconnect.
	lookupCtx, lookupCancel := context.WithTimeout(r.Context(), 5*time.Second)
	previous, err := s.ls26Operations.Get(lookupCtx, req.ActionID)
	lookupCancel()
	if err == nil {
		if !ls26Owned(previous, g) || previous.Fingerprint != fingerprint {
			ls26WriteError(w, ls26Failure("action_conflict", 409))
			return
		}
		writeJSON(w, 200, map[string]any{"operation": previous})
		return
	}
	if !errors.Is(err, ls26control.ErrNotFound) {
		ls26WriteError(w, ls26Failure("operation_store_unavailable", 503))
		return
	}
	if !time.Now().Before(deadline) {
		ls26WriteError(w, ls26Failure("deadline_expired", 408))
		return
	}
	if time.Until(deadline) > 30*time.Second {
		ls26WriteError(w, ls26Failure("deadline_too_far", 400))
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	current, session, e := s.ls26Current(ctx, g, false)
	if e == nil {
		e = ls26CheckExpected(req, current)
	}
	if e != nil {
		ls26WriteError(w, e)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	op := ls26control.Operation{Request: req, Scope: g.Scope, GrantID: g.GrantID, Fingerprint: fingerprint,
		RequestedAt: now, UpdatedAt: now, Status: "unknown", Reason: "dispatch_reserved", DispatchIntentRecorded: true}
	stored, fresh, err := s.ls26Operations.Reserve(ctx, op)
	if err != nil {
		ls26WriteError(w, ls26Failure("operation_store_unavailable", 503))
		return
	}
	if !fresh {
		if !ls26Owned(stored, g) || stored.Fingerprint != fingerprint {
			ls26WriteError(w, ls26Failure("action_conflict", 409))
			return
		}
		writeJSON(w, 200, map[string]any{"operation": stored})
		return
	}
	// Recheck revocation and ownership after durable reservation, before any effect.
	latestGrant, grantErr := ls26control.Authenticate(s.config.LS26ControlGrantFile, r.Header.Get("Authorization"), time.Now())
	current, session, e = s.ls26Current(ctx, g, false)
	if e == nil {
		e = ls26CheckExpected(req, current)
	}
	if grantErr != nil || latestGrant.GrantID != g.GrantID || latestGrant.Scope != g.Scope || latestGrant.SourceNodeID != g.SourceNodeID || (req.ToolName == "ls.set_volume" && !latestGrant.AllowVolumeSet) {
		e = ls26Failure("grant_revoked_or_changed", 403)
	}
	if ctx.Err() != nil {
		e = ls26Failure("deadline_expired", 408)
	}
	if e != nil {
		no := true
		op.Status, op.Reason, op.NotDispatched = "failed", e.code, &no
	} else {
		result, callErr := s.ExecuteMCPTool(ctx, MCPToolRequest{RequireFresh: true, ProductID: g.ProductID, DeviceID: g.DeviceID, SessionID: req.SessionID, ConnectionEpoch: req.ConnectionEpoch, CatalogVersion: req.CatalogVersion, ActionID: req.ActionID, ToolName: req.ToolName, Arguments: req.Arguments})
		_ = session // the MCP core rechecks the exact authenticated Session and epoch.
		op.Reason = "device_result_unconfirmed"
		cmd, commandFound := s.commands.Get(g.TenantID, req.ActionID)
		actualMatches := !errors.Is(callErr, ErrMCPActionConflict) && commandFound && cmd.MatchesMCP(g.TenantID, g.ProductID, g.DeviceID, req.SessionID, req.ConnectionEpoch, "tools/call", map[string]any{"name": req.ToolName, "arguments": req.Arguments})
		if actualMatches && !cmd.DispatchedAt.IsZero() {
			no := false
			op.NotDispatched = &no
			op.DispatchedAt = cmd.DispatchedAt.UTC().Format(time.RFC3339Nano)
		}
		if actualMatches && result.ActionID == req.ActionID && result.ProductID == g.ProductID && result.DeviceID == g.DeviceID && result.SessionID == req.SessionID && result.CatalogVersion == req.CatalogVersion {
			op.GatewayStatus = result.Status
			if callErr == nil && result.Status == command.StatusAckSuccess {
				if volume, valid := ls26VolumeReceipt(req.ToolName, result.Result); valid {
					yes, no := true, false
					op.DeviceReceived, op.NotDispatched, op.ReportedVolume = &yes, &no, &volume
					op.Status, op.Reason, op.AcknowledgedAt = "device_received", "device_tool_ack", result.CompletedAt.UTC().Format(time.RFC3339Nano)
					if req.ToolName == "ls.get_device_info" {
						op.Status, op.Reason, op.ExecutionCompleted, op.CompletionScope = "completed", "device_volume_reply", &yes, "device_volume_read"
					}
				} else {
					op.Reason = "invalid_device_receipt"
				}
			}
		}
		if errors.Is(callErr, ErrMCPActionConflict) {
			no := true
			op.Status, op.Reason, op.NotDispatched = "failed", "core_action_conflict", &no
		}
	}
	op.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	// Caller cancellation does not discard known device evidence. Failed storage
	// leaves the durable reservation unknown; never invite a second dispatch.
	finishCtx, finishCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer finishCancel()
	if s.ls26Operations.Finish(finishCtx, op) != nil {
		op.Status, op.Reason, op.DeviceReceived, op.ExecutionCompleted, op.ReportedVolume = "unknown", "operation_result_persistence_failed", nil, nil, nil
	}
	writeJSON(w, 200, map[string]any{"operation": op})
}

var ls26SetVolumeText = regexp.MustCompile(`^已设置音量为([0-9]{1,3})%$`)

func ls26VolumeReceipt(tool string, result map[string]any) (int, bool) {
	payload, ok := result["mcp"].(map[string]any)
	if !ok || payload["tool"] != tool || (payload["isError"] != nil && payload["isError"] != false) {
		return 0, false
	}
	content, ok := payload["content"].([]any)
	if !ok || len(content) != 1 {
		return 0, false
	}
	item, ok := content[0].(map[string]any)
	if !ok || item["type"] != "text" {
		return 0, false
	}
	text, ok := item["text"].(string)
	if !ok {
		return 0, false
	}
	if tool == "ls.set_volume" {
		match := ls26SetVolumeText.FindStringSubmatch(text)
		if len(match) != 2 {
			return 0, false
		}
		volume, err := strconv.Atoi(match[1])
		return volume, err == nil && volume >= 0 && volume <= 100
	}
	var value struct {
		Volume *int `json:"volume"`
	}
	if ls26control.DecodeStrict([]byte(text), &value) != nil || value.Volume == nil {
		return 0, false
	}
	return *value.Volume, *value.Volume >= 0 && *value.Volume <= 100
}
