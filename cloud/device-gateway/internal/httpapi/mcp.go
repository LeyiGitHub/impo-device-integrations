package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"device-gateway/internal/command"
	"device-gateway/internal/robot"
)

var (
	ErrMCPDeviceNotOnline  = errors.New("mcp device is not online")
	ErrMCPProductMismatch  = errors.New("mcp product mismatch")
	ErrMCPSessionMismatch  = errors.New("mcp session mismatch")
	ErrMCPCatalogMismatch  = errors.New("mcp catalog version mismatch")
	ErrMCPNotSupported     = errors.New("mcp is not supported by the active device session")
	ErrMCPToolNotFound     = errors.New("mcp tool is not in the active device catalog")
	ErrMCPInvalidRequest   = errors.New("invalid mcp request")
	ErrMCPInvalidToolReply = errors.New("invalid MCP tools/list response")
	ErrMCPActionInProgress = errors.New("mcp action is already in progress")
	ErrMCPActionConflict   = errors.New("mcp action identity or parameters conflict")
	ErrMCPStaleConnection  = errors.New("mcp request belongs to a stale device connection")
)

const maxMCPToolListPages = 16

// Device boot/catalog/configuration runs asynchronously and may take several
// seconds on an embedded peer. RPC connection dial latency must not shorten
// this bounded whole-operation budget; Session cancellation still wins.
const mcpBackgroundTimeout = 10 * time.Second

// MCPTool is a robot-reported tool. Gateway snapshots it without applying a
// local allowlist; Agent receives the snapshot and must echo its version.
type MCPTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
	Meta        map[string]any `json:"_meta,omitempty"`
}

type MCPCapabilityRequest struct {
	ProductID string
	DeviceID  string
	SessionID string
}

type MCPCapabilitySnapshot struct {
	ProductID      string    `json:"product_id"`
	DeviceID       string    `json:"device_id"`
	SessionID      string    `json:"session_id"`
	CatalogVersion string    `json:"catalog_version"`
	Tools          []MCPTool `json:"tools"`
	ObservedAt     time.Time `json:"observed_at"`
}

// MCPToolRequest is the Agent-to-Gateway execution boundary. ActionID is the
// stable Agent action identity and is deliberately reused as the MCP request
// id: retries do not create a second physical device action.
type MCPToolRequest struct {
	// External independent samples must never adopt a pre-existing generic action.
	RequireFresh     bool
	ProductID        string
	DeviceID         string
	SessionID        string
	ConnectionEpoch  uint64
	CatalogVersion   string
	ActionID         string
	ToolName         string
	Arguments        map[string]any
	impoVoiceContext map[string]any
}

type MCPToolResult struct {
	ActionID       string         `json:"action_id"`
	ProductID      string         `json:"product_id"`
	DeviceID       string         `json:"device_id"`
	SessionID      string         `json:"session_id"`
	CatalogVersion string         `json:"catalog_version"`
	Status         string         `json:"status"`
	Result         map[string]any `json:"result,omitempty"`
	ErrorCode      string         `json:"error_code,omitempty"`
	ErrorMessage   string         `json:"error_message,omitempty"`
	CompletedAt    time.Time      `json:"completed_at"`
}

type mcpPending struct {
	commandID string
	done      chan command.Command
}

func (p *mcpPending) complete(value command.Command) {
	if p == nil {
		return
	}
	select {
	case p.done <- value:
	default:
	}
}

type mcpCatalog struct {
	version    string
	tools      map[string]MCPTool
	observedAt time.Time
}

func (s *Server) MCPCapabilities(ctx context.Context, request MCPCapabilityRequest) (MCPCapabilitySnapshot, error) {
	session, err := s.mcpSession(request.ProductID, request.DeviceID, request.SessionID)
	if err != nil {
		return MCPCapabilitySnapshot{}, err
	}
	return s.mcpCapabilitiesAtEpoch(ctx, session, session.currentControlEpoch())
}

func (s *Server) mcpCapabilitiesAtEpoch(ctx context.Context, session *Session, connectionEpoch uint64) (MCPCapabilitySnapshot, error) {
	if err := s.refreshMCPCatalogAtEpoch(ctx, session, connectionEpoch); err != nil {
		return MCPCapabilitySnapshot{}, err
	}
	return s.deviceMCPCapabilitySnapshot(session)
}

func (s *Server) ExecuteMCPTool(ctx context.Context, request MCPToolRequest) (MCPToolResult, error) {
	if strings.TrimSpace(request.ProductID) == "" || strings.TrimSpace(request.ActionID) == "" || strings.TrimSpace(request.ToolName) == "" || strings.TrimSpace(request.DeviceID) == "" {
		return MCPToolResult{}, ErrMCPInvalidRequest
	}
	if isImpoDelegationTool(request.ToolName) && request.impoVoiceContext == nil {
		return MCPToolResult{}, ErrMCPInvalidRequest
	}
	session, err := s.mcpSession(request.ProductID, request.DeviceID, request.SessionID)
	if err != nil {
		return MCPToolResult{}, err
	}
	connectionEpoch := session.currentControlEpoch()
	if request.ConnectionEpoch != 0 {
		if request.ConnectionEpoch != connectionEpoch {
			return MCPToolResult{}, ErrMCPStaleConnection
		}
		connectionEpoch = request.ConnectionEpoch
	}
	if err := s.refreshMCPCatalogAtEpoch(ctx, session, connectionEpoch); err != nil {
		return MCPToolResult{}, err
	}
	capability, err := s.deviceMCPCapabilitySnapshot(session)
	if err != nil {
		return MCPToolResult{}, err
	}
	if request.SessionID != "" && request.SessionID != capability.SessionID {
		return MCPToolResult{}, ErrMCPSessionMismatch
	}
	if request.CatalogVersion == "" || request.CatalogVersion != capability.CatalogVersion {
		return MCPToolResult{}, ErrMCPCatalogMismatch
	}
	if !capability.hasTool(request.ToolName) {
		return MCPToolResult{}, fmt.Errorf("%w: %s", ErrMCPToolNotFound, request.ToolName)
	}
	if s.sharedCanvasAvailableForDevice(request.DeviceID) && sharedCanvasToolNameAllowed(request.ToolName) {
		return s.executeSharedCanvasMCPTool(ctx, capability, request)
	}

	params := map[string]any{
		"name":      request.ToolName,
		"arguments": cloneMCPMap(request.Arguments),
	}
	if isImpoDelegationTool(request.ToolName) {
		params["_meta"] = map[string]any{"lifelike.impo_voice": cloneMCPMap(request.impoVoiceContext)}
	}
	completed, err := s.dispatchMCPAndAwaitAtEpoch(ctx, session, connectionEpoch, request.ActionID, "tools/call", params, request.RequireFresh)
	result := MCPToolResult{
		ActionID: request.ActionID, ProductID: capability.ProductID, DeviceID: request.DeviceID, SessionID: capability.SessionID,
		CatalogVersion: capability.CatalogVersion, Status: completed.Status,
		Result: cloneMCPMap(completed.Result), ErrorCode: completed.ErrorCode,
		ErrorMessage: completed.ErrorMessage, CompletedAt: completed.UpdatedAt,
	}
	if err != nil {
		return result, err
	}
	if completed.Status != command.StatusAckSuccess {
		return result, commandFailure(completed)
	}
	return result, nil
}

func (s *Server) mcpSession(productID, deviceID, expectedSessionID string) (*Session, error) {
	if strings.TrimSpace(productID) == "" {
		return nil, ErrMCPProductMismatch
	}
	if strings.TrimSpace(deviceID) == "" {
		return nil, ErrMCPDeviceNotOnline
	}
	if expectedSessionID != "" {
		session := s.sessionByID(expectedSessionID)
		if session == nil || session.DeviceID != deviceID {
			return nil, ErrMCPSessionMismatch
		}
		if session.ProductID != productID {
			return nil, ErrMCPProductMismatch
		}
		if !session.mcpEnabled() {
			return nil, ErrMCPNotSupported
		}
		return session, nil
	}
	session := s.latestSessionForProductDevice(productID, deviceID)
	if session == nil {
		if s.latestSessionForDevice(deviceID) != nil {
			return nil, ErrMCPProductMismatch
		}
		return nil, ErrMCPDeviceNotOnline
	}
	if !session.mcpEnabled() {
		return nil, ErrMCPNotSupported
	}
	return session, nil
}

// deviceMCPCapabilitySnapshot returns the active robot session's exact
// tools/list result. Tool policy belongs to Agent Service; Gateway only keeps
// the snapshot and execution fence bound to the authenticated device session.
func (s *Server) deviceMCPCapabilitySnapshot(session *Session) (MCPCapabilitySnapshot, error) {
	device := session.capabilitySnapshot()
	device.ProductID = session.ProductID
	if s.sharedCanvasAvailableForDevice(session.DeviceID) {
		tools := make(map[string]MCPTool, len(device.Tools)+len(devConsoleSharedCanvasToolNames))
		for _, tool := range device.Tools {
			tools[tool.Name] = tool
		}
		for _, tool := range sharedCanvasMCPTools() {
			tools[tool.Name] = tool
		}
		device.Tools = device.Tools[:0]
		for _, tool := range tools {
			device.Tools = append(device.Tools, cloneMCPTool(tool))
		}
		sort.Slice(device.Tools, func(i, j int) bool { return device.Tools[i].Name < device.Tools[j].Name })
		device.CatalogVersion = catalogVersion(session.ID, tools)
	}
	return device, nil
}

func (s *Server) executeSharedCanvasMCPTool(ctx context.Context, capability MCPCapabilitySnapshot, request MCPToolRequest) (MCPToolResult, error) {
	result := MCPToolResult{
		ActionID: request.ActionID, ProductID: capability.ProductID, DeviceID: request.DeviceID,
		SessionID: capability.SessionID, CatalogVersion: capability.CatalogVersion,
		CompletedAt: time.Now().UTC(),
	}
	canvasResult, err := s.executeDevConsoleSharedCanvasTool(ctx, devConsoleSharedCanvasToolRequest{
		CallID: request.ActionID, Name: request.ToolName, Arguments: cloneMCPMap(request.Arguments),
	})
	if err != nil {
		result.Status = command.StatusAckFailed
		result.ErrorCode = "SHARED_CANVAS_CALL_FAILED"
		result.ErrorMessage = err.Error()
		return result, err
	}
	result.Status = command.StatusAckSuccess
	result.Result = map[string]any{"mcp": canvasResult}
	return result, nil
}

func (s *Server) refreshMCPCatalog(ctx context.Context, session *Session) error {
	if session == nil {
		return ErrMCPNotSupported
	}
	return s.refreshMCPCatalogAtEpoch(ctx, session, session.currentControlEpoch())
}

func (s *Server) refreshMCPCatalogAtEpoch(ctx context.Context, session *Session, connectionEpoch uint64) error {
	if session == nil || !session.mcpEnabled() {
		return ErrMCPNotSupported
	}
	if connectionEpoch == 0 || session.currentControlEpoch() != connectionEpoch {
		return ErrMCPStaleConnection
	}
	session.mcpCatalogMu.Lock()
	defer session.mcpCatalogMu.Unlock()
	if session.currentControlEpoch() != connectionEpoch {
		return ErrMCPStaleConnection
	}
	if session.hasMCPCatalog() {
		return nil
	}

	if _, err := s.dispatchMCPAndAwaitAtEpoch(ctx, session, connectionEpoch, newID("mcp_initialize"), "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"clientInfo":      map[string]any{"name": "device-gateway", "version": "v1"},
		"capabilities":    map[string]any{},
	}); err != nil {
		return fmt.Errorf("mcp initialize: %w", err)
	}

	tools := make(map[string]MCPTool)
	cursor := ""
	for page := 0; page < maxMCPToolListPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		result, err := s.dispatchMCPAndAwaitAtEpoch(ctx, session, connectionEpoch, newID("mcp_tools_list"), "tools/list", params)
		if err != nil {
			return fmt.Errorf("mcp tools/list page %d: %w", page, err)
		}
		pageTools, next, err := decodeMCPToolPage(result.Result)
		if err != nil {
			return err
		}
		for _, tool := range pageTools {
			tools[tool.Name] = tool
		}
		if next == "" {
			session.controlMu.RLock()
			defer session.controlMu.RUnlock()
			if err := ctx.Err(); err != nil {
				return err
			}
			if session.controlClosing || session.controlEpoch != connectionEpoch {
				return ErrMCPStaleConnection
			}
			session.setMCPCatalog(tools, time.Now().UTC())
			return nil
		}
		if next == cursor {
			return fmt.Errorf("%w: repeated cursor", ErrMCPInvalidToolReply)
		}
		cursor = next
	}
	return fmt.Errorf("%w: too many pages", ErrMCPInvalidToolReply)
}

func (s *Server) dispatchMCPAndAwait(ctx context.Context, session *Session, commandID, method string, params map[string]any) (command.Command, error) {
	if session == nil {
		return command.Command{}, ErrMCPInvalidRequest
	}
	return s.dispatchMCPAndAwaitAtEpoch(ctx, session, session.currentControlEpoch(), commandID, method, params)
}

func (s *Server) dispatchMCPAndAwaitAtEpoch(ctx context.Context, session *Session, connectionEpoch uint64, commandID, method string, params map[string]any, freshOnly ...bool) (command.Command, error) {
	if ctx == nil {
		return command.Command{}, ErrMCPInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return command.Command{}, err
	}
	created, pending, err := s.dispatchMCPAtEpoch(ctx, session, connectionEpoch, commandID, method, params, freshOnly...)
	if err != nil {
		return created, err
	}
	if created.Terminal() {
		if created.Status == command.StatusAckSuccess {
			return created, nil
		}
		return created, commandFailure(created)
	}
	if pending == nil {
		return created, ErrMCPActionInProgress
	}
	select {
	case completed := <-pending.done:
		if completed.Status != command.StatusAckSuccess {
			return completed, commandFailure(completed)
		}
		return completed, nil
	case <-ctx.Done():
		if session.cancelPendingMCP(commandID, pending) {
			var completed command.Command
			if errors.Is(ctx.Err(), context.Canceled) {
				completed, _ = s.commands.Cancelled(session.TenantID, commandID, time.Now().UTC())
			} else {
				completed, _ = s.commands.TimedOut(session.TenantID, commandID, "MCP response deadline exceeded", time.Now().UTC())
			}
			if method == "tools/call" && session.param.MCPCancellation {
				// A new context is needed after the caller ends. Fence the notice
				// to the original connection so it cannot cancel a replacement session.
				notifyCtx, cancel := context.WithTimeout(context.Background(), time.Second)
				frame := robot.MCPRequestFrame("", "notifications/cancelled", map[string]any{"requestId": commandID, "reason": completed.ErrorCode})
				delete(frame["data"].(map[string]any), "id")
				err := session.writeJSONAtControlEpoch(notifyCtx, frame, connectionEpoch)
				cancel()
				fields := map[string]any{"command_id": commandID, "reason": completed.ErrorCode, "delivered": err == nil}
				if err != nil {
					fields["error"] = err.Error()
				}
				s.log(session.Context, "device_gateway.mcp.cancel_sent", session.ID, fields)
			}
			return completed, ctx.Err()
		}
		select {
		case completed := <-pending.done:
			if completed.Status != command.StatusAckSuccess {
				return completed, commandFailure(completed)
			}
			return completed, nil
		default:
			return command.Command{}, ctx.Err()
		}
	}
}

func (s *Server) dispatchMCP(session *Session, commandID, method string, params map[string]any) (command.Command, *mcpPending, error) {
	if session == nil {
		return command.Command{}, nil, ErrMCPInvalidRequest
	}
	ctx := session.Context
	if ctx == nil {
		ctx = context.Background()
	}
	return s.dispatchMCPAtEpoch(ctx, session, session.currentControlEpoch(), commandID, method, params)
}

func (s *Server) dispatchMCPAtEpoch(ctx context.Context, session *Session, connectionEpoch uint64, commandID, method string, params map[string]any, freshOnly ...bool) (command.Command, *mcpPending, error) {
	commandID = strings.TrimSpace(commandID)
	method = strings.TrimSpace(method)
	if ctx == nil || session == nil || commandID == "" || method == "" {
		return command.Command{}, nil, ErrMCPInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return command.Command{}, nil, err
	}
	created, fresh, err := s.commands.ReserveMCP(session.TenantID, session.ProductID, session.DeviceID, session.ID, connectionEpoch, commandID, method, params, time.Now().UTC())
	if err != nil {
		if errors.Is(err, command.ErrIdentityConflict) {
			return command.Command{}, nil, ErrMCPActionConflict
		}
		return command.Command{}, nil, fmt.Errorf("%w: %v", ErrMCPActionInProgress, err)
	}
	if !fresh {
		if len(freshOnly) > 0 && freshOnly[0] {
			return command.Command{}, nil, ErrMCPActionConflict
		}
		if created.Terminal() {
			return created, nil, nil
		}
		return created, nil, ErrMCPActionInProgress
	}
	pending := session.addPendingMCP(commandID, commandID)
	frame := robot.MCPRequestFrame(commandID, method, params)
	if session.protocol == sessionProtocolXiaozhi {
		frame, err = session.xiaozhiMCPRequestFrame(commandID, method, params)
		if err != nil {
			session.cancelPendingMCP(commandID, pending)
			return created, nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		session.cancelPendingMCP(commandID, pending)
		updated, _ := s.commands.TimedOut(session.TenantID, commandID, "MCP request context ended before dispatch", time.Now().UTC())
		return updated, nil, err
	}
	if err := session.writeJSONAtControlEpoch(ctx, frame, connectionEpoch); err != nil {
		session.cancelPendingMCP(commandID, pending)
		if ctxErr := ctx.Err(); ctxErr != nil {
			updated, _ := s.commands.TimedOut(session.TenantID, commandID, "MCP request context ended before dispatch", time.Now().UTC())
			return updated, nil, ctxErr
		}
		updated, _ := s.commands.DispatchFailed(session.TenantID, commandID, "write_failed", "Failed to write MCP request to robot.", time.Now().UTC())
		return updated, nil, err
	}
	s.log(session.Context, "device_gateway.mcp.request_sent", session.ID, map[string]any{
		"command_id": commandID, "method": method,
		"tool_name": strings.TrimSpace(robot.StringFromAny(params["name"])),
	})
	updated, _ := s.commands.Dispatched(session.TenantID, commandID, session.ID, commandID, time.Now().UTC())
	return updated, pending, nil
}

func (s *Session) mcpEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.EqualFold(strings.TrimSpace(s.param.MCP), "true")
}

func (s *Session) hasMCPCatalog() bool {
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()
	return s.mcpCatalog.version != ""
}

func (s *Session) setMCPCatalog(tools map[string]MCPTool, observedAt time.Time) {
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()
	copy := make(map[string]MCPTool, len(tools))
	for name, tool := range tools {
		copy[name] = cloneMCPTool(tool)
	}
	s.mcpCatalog = mcpCatalog{tools: copy, observedAt: observedAt}
	s.mcpCatalog.version = catalogVersion(s.ID, copy)
}

func (s *Session) capabilitySnapshot() MCPCapabilitySnapshot {
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()
	tools := make([]MCPTool, 0, len(s.mcpCatalog.tools))
	for _, tool := range s.mcpCatalog.tools {
		tools = append(tools, cloneMCPTool(tool))
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return MCPCapabilitySnapshot{
		ProductID: s.ProductID, DeviceID: s.DeviceID, SessionID: s.ID, CatalogVersion: s.mcpCatalog.version,
		Tools: tools, ObservedAt: s.mcpCatalog.observedAt,
	}
}

func (snapshot MCPCapabilitySnapshot) hasTool(name string) bool {
	for _, tool := range snapshot.Tools {
		if tool.Name == strings.TrimSpace(name) {
			return true
		}
	}
	return false
}

func (s *Session) hasMCPTool(name string) bool {
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()
	_, ok := s.mcpCatalog.tools[strings.TrimSpace(name)]
	return ok
}

func decodeMCPToolPage(result map[string]any) ([]MCPTool, string, error) {
	payload := unwrapMCPResult(result)
	toolsValue, ok := payload["tools"]
	if !ok {
		return nil, "", ErrMCPInvalidToolReply
	}
	rawTools, ok := toolsValue.([]any)
	if !ok {
		return nil, "", ErrMCPInvalidToolReply
	}
	tools := make([]MCPTool, 0, len(rawTools))
	for _, raw := range rawTools {
		item, ok := raw.(map[string]any)
		if !ok {
			return nil, "", ErrMCPInvalidToolReply
		}
		name, _ := item["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, "", ErrMCPInvalidToolReply
		}
		description, _ := item["description"].(string)
		schema, _ := item["inputSchema"].(map[string]any)
		if schema == nil {
			schema, _ = item["input_schema"].(map[string]any)
		}
		meta, _ := item["_meta"].(map[string]any)
		tools = append(tools, MCPTool{
			Name: name, Description: strings.TrimSpace(description),
			InputSchema: normalizeMCPToolSchema(schema), Meta: cloneMCPMap(meta),
		})
	}
	next, _ := payload["nextCursor"].(string)
	if next == "" {
		next, _ = payload["next_cursor"].(string)
	}
	return tools, strings.TrimSpace(next), nil
}

// Older LS26 firmware sends the root additionalProperties boolean as a JSON
// string. Preserve the declared restriction while making that legacy contract
// valid JSON Schema for Runtime validation. Do not coerce other schema values
// or strings in property definitions, enums, defaults, or examples.
func normalizeMCPToolSchema(schema map[string]any) map[string]any {
	schema = cloneMCPMap(schema)
	switch schema["additionalProperties"] {
	case "false":
		schema["additionalProperties"] = false
	case "true":
		schema["additionalProperties"] = true
	}
	return schema
}

func unwrapMCPResult(result map[string]any) map[string]any {
	if result == nil {
		return nil
	}
	if nested, ok := result["mcp"].(map[string]any); ok {
		return unwrapMCPResult(nested)
	}
	if _, found := result["tools"]; found {
		return result
	}
	content, ok := result["content"]
	if !ok {
		return result
	}
	switch value := content.(type) {
	case string:
		return decodeMCPContent(value, result)
	case []any:
		for _, entry := range value {
			item, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := item["text"].(string); ok {
				decoded := decodeMCPContent(text, nil)
				if _, found := decoded["tools"]; found {
					return decoded
				}
			}
		}
	}
	return result
}

// MCP CallToolResult reports application failure inside result.isError, even
// when the JSON-RPC exchange succeeded. Keep the original result as evidence.
func mcpToolFailureMessage(result map[string]any) (string, bool) {
	failed, _ := result["isError"].(bool)
	if !failed {
		return "", false
	}
	content, _ := result["content"].([]any)
	for _, entry := range content {
		item, _ := entry.(map[string]any)
		if item["type"] != "text" {
			continue
		}
		text, _ := item["text"].(string)
		if text = strings.TrimSpace(text); text != "" {
			return text, true
		}
	}
	return "device tool reported isError", true
}

func decodeMCPContent(content string, fallback map[string]any) map[string]any {
	var decoded map[string]any
	if err := json.Unmarshal([]byte(content), &decoded); err == nil && decoded != nil {
		return decoded
	}
	return fallback
}

func catalogVersion(sessionID string, tools map[string]MCPTool) string {
	ordered := make([]MCPTool, 0, len(tools))
	for _, tool := range tools {
		ordered = append(ordered, cloneMCPTool(tool))
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })
	payload, _ := json.Marshal(struct {
		SessionID string    `json:"session_id"`
		Tools     []MCPTool `json:"tools"`
	}{SessionID: sessionID, Tools: ordered})
	sum := sha256.Sum256(payload)
	return "mcp-" + hex.EncodeToString(sum[:12])
}

func cloneMCPTool(tool MCPTool) MCPTool {
	return MCPTool{
		Name: tool.Name, Description: tool.Description,
		InputSchema: cloneMCPMap(tool.InputSchema), Meta: cloneMCPMap(tool.Meta),
	}
}

func cloneMCPMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	payload, _ := json.Marshal(value)
	var copied map[string]any
	_ = json.Unmarshal(payload, &copied)
	return copied
}

func commandFailure(value command.Command) error {
	if value.ErrorCode == "" {
		return errors.New(value.Status)
	}
	if value.ErrorMessage == "" {
		return errors.New(value.ErrorCode)
	}
	return fmt.Errorf("%s: %s", value.ErrorCode, value.ErrorMessage)
}

// Exposure is a placement hint, never authorization. Unversioned or unknown
// metadata stays discoverable without being automatically sent to the model.
func deviceToolModelExposure(meta map[string]any) string {
	policy, ok := meta["lifelike.tool_policy"].(map[string]any)
	if !ok || policy["version"] != "v1" {
		return "cold"
	}
	if tier, ok := policy["tier"].(string); ok && tier == "hot" {
		return "hot"
	}
	return "cold"
}
