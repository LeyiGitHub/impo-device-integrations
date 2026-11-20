package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	devConsoleSharedCanvasToolPath = devConsoleBasePath + "/api/shared-canvas/tool"
	sharedCanvasMaxRequestBytes    = 256 << 10
	sharedCanvasMaxResponseBytes   = 4 << 20
)

var devConsoleSharedCanvasToolNames = []string{
	"shared_canvas_start",
	"shared_canvas_inspect",
	"shared_canvas_edit",
	"shared_canvas_control",
}

func sharedCanvasMCPTools() []MCPTool {
	objectProperties := map[string]any{
		"client_ref": map[string]any{"type": "string"},
		"kind":       map[string]any{"type": "string", "enum": []any{"animal", "character", "celestial", "nature", "prop", "text", "composite"}},
		"subtype":    map[string]any{"type": "string"}, "label": map[string]any{"type": "string"},
		"recipe":     map[string]any{"type": "string", "enum": []any{"template", "primitives"}},
		"attributes": map[string]any{"type": "object"}, "transform": map[string]any{"type": "object"},
		"primitives": map[string]any{"type": "array", "maxItems": 96, "items": map[string]any{"type": "object"}},
	}
	return []MCPTool{
		{Name: "shared_canvas_start", Description: "创建可持续绘制的 Shared Canvas 场景；把目标拆成可编辑对象和图元，后续可按细节修改", InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{
				"brief": map[string]any{"type": "string", "minLength": 1}, "title": map[string]any{"type": "string"},
				"theme": map[string]any{"type": "string"}, "style": map[string]any{"type": "string", "enum": []any{"sketch", "storybook", "ink", "pastel"}},
				"layout":           map[string]any{"type": "string", "enum": []any{"centered", "balanced", "storyboard"}},
				"duration_seconds": map[string]any{"type": "integer", "minimum": 30, "maximum": 90},
				"objects":          map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object", "properties": objectProperties, "required": []any{"client_ref", "kind", "subtype", "label"}}},
				"task_id":          map[string]any{"type": "string"},
			}, "required": []any{"brief", "objects"},
		}},
		{Name: "shared_canvas_inspect", Description: "读取当前场景、revision、完整可编辑几何和绘制状态", InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{"scene_id": map[string]any{"type": "string"}, "task_id": map[string]any{"type": "string"}},
		}},
		{Name: "shared_canvas_edit", Description: "基于最新 revision 新增、替换、变换、改样式或删除局部图元", InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{
				"scene_id": map[string]any{"type": "string"}, "expected_revision": map[string]any{"type": "integer", "minimum": 0},
				"operations": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object", "properties": map[string]any{
					"op":        map[string]any{"type": "string", "enum": []any{"patch", "add", "modify", "transform", "style", "remove", "rename"}},
					"object_id": map[string]any{"type": "string"}, "remove_primitive_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"upsert_primitives": map[string]any{"type": "array", "maxItems": 96, "items": map[string]any{"type": "object"}},
					"attributes":        map[string]any{"type": "object"}, "object": map[string]any{"type": "object"}, "transform": map[string]any{"type": "object"}, "label": map[string]any{"type": "string"},
				}, "required": []any{"op"}}}, "task_id": map[string]any{"type": "string"},
			}, "required": []any{"scene_id", "expected_revision", "operations"},
		}},
		{Name: "shared_canvas_control", Description: "暂停、继续、取消、撤销、重做、锁定或查询 Shared Canvas 场景", InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{
				"scene_id": map[string]any{"type": "string"}, "command": map[string]any{"type": "string", "enum": []any{"pause", "resume", "cancel", "undo", "redo", "lock", "unlock", "status"}},
				"object_id": map[string]any{"type": "string"}, "task_id": map[string]any{"type": "string"},
			}, "required": []any{"scene_id", "command"},
		}},
	}
}

type devConsoleSharedCanvasToolRequest struct {
	CallID    string         `json:"call_id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type sharedCanvasUpstreamError struct {
	Status int
	Body   string
}

func (e *sharedCanvasUpstreamError) Error() string {
	message := strings.TrimSpace(e.Body)
	if message == "" {
		message = http.StatusText(e.Status)
	}
	return fmt.Sprintf("Shared Canvas rejected the request (HTTP %d): %s", e.Status, message)
}

func (s *Server) devConsoleSharedCanvasAvailable() bool {
	return s != nil && strings.TrimSpace(s.config.DevConsoleSharedCanvasURL) != ""
}

func (s *Server) handleDevConsoleSharedCanvasTool(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.authorizeDevConsoleAPI(w, r)
	if !ok {
		return
	}
	if s.devConsoleAPISession(r, payload) == nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "device_offline", "message": "画板工具只能由当前在线的调试设备调用",
		})
		return
	}
	if !s.devConsoleSharedCanvasAvailable() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "shared_canvas_not_configured", "message": "Shared Canvas 地址未配置",
		})
		return
	}
	request, ok := decodeDevConsoleSharedCanvasToolRequest(w, r)
	if !ok {
		return
	}
	result, err := s.executeDevConsoleSharedCanvasTool(r.Context(), request)
	if err != nil {
		status := http.StatusBadGateway
		var upstream *sharedCanvasUpstreamError
		if errors.As(err, &upstream) && upstream.Status == http.StatusConflict {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]any{"error": "shared_canvas_call_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) sharedCanvasAvailableForDevice(deviceID string) bool {
	return s.devConsoleSharedCanvasAvailable() &&
		strings.TrimSpace(deviceID) != "" &&
		strings.TrimSpace(deviceID) == strings.TrimSpace(s.config.SharedCanvasDeviceID)
}

func decodeDevConsoleSharedCanvasToolRequest(w http.ResponseWriter, r *http.Request) (devConsoleSharedCanvasToolRequest, bool) {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, sharedCanvasMaxRequestBytes))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	var request devConsoleSharedCanvasToolRequest
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json", "message": "画板工具参数不是有效 JSON"})
		return devConsoleSharedCanvasToolRequest{}, false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json", "message": "画板工具请求只能包含一个 JSON 对象"})
		return devConsoleSharedCanvasToolRequest{}, false
	}
	request.CallID = strings.TrimSpace(request.CallID)
	request.Name = strings.TrimSpace(request.Name)
	if request.Arguments == nil {
		request.Arguments = map[string]any{}
	}
	if !sharedCanvasToolNameAllowed(request.Name) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_tool", "message": "调试设备未提供该画板工具"})
		return devConsoleSharedCanvasToolRequest{}, false
	}
	return request, true
}

func sharedCanvasToolNameAllowed(name string) bool {
	for _, allowed := range devConsoleSharedCanvasToolNames {
		if name == allowed {
			return true
		}
	}
	return false
}

func (s *Server) executeDevConsoleSharedCanvasTool(ctx context.Context, request devConsoleSharedCanvasToolRequest) (map[string]any, error) {
	arguments := request.Arguments
	operationID := firstNonEmpty(request.CallID, sharedCanvasString(arguments, "operation_id"), sharedCanvasString(arguments, "task_id"), newID("canvas"))
	switch request.Name {
	case "shared_canvas_start":
		body, err := sharedCanvasStartBody(arguments)
		if err != nil {
			return nil, err
		}
		response, err := s.callSharedCanvas(ctx, http.MethodPost, "/api/scenes", body, operationID)
		if err != nil {
			return nil, err
		}
		return sharedCanvasResult(request.Name, arguments, response, true), nil
	case "shared_canvas_inspect":
		response, err := s.inspectSharedCanvas(ctx, arguments)
		if err != nil {
			return nil, err
		}
		return sharedCanvasResult(request.Name, arguments, response, false), nil
	case "shared_canvas_edit":
		sceneID := sharedCanvasString(arguments, "scene_id", "sceneId")
		if sceneID == "" {
			return nil, errors.New("shared_canvas_edit requires scene_id")
		}
		revision, ok := sharedCanvasNonNegativeNumber(arguments, "expected_revision", "expectedRevision", "revision")
		if !ok {
			return nil, errors.New("shared_canvas_edit requires a non-negative expected_revision")
		}
		operations, ok := arguments["operations"].([]any)
		if !ok || len(operations) == 0 {
			return nil, errors.New("shared_canvas_edit requires at least one transaction operation")
		}
		body := map[string]any{"expectedRevision": revision, "operations": normalizeSharedCanvasOperations(operations)}
		response, err := s.callSharedCanvas(ctx, http.MethodPost, "/api/scenes/"+url.PathEscape(sceneID)+"/transactions", body, operationID)
		if err != nil {
			return nil, err
		}
		return sharedCanvasResult(request.Name, arguments, response, false), nil
	case "shared_canvas_control":
		command := strings.ToLower(sharedCanvasString(arguments, "command", "action"))
		if command == "status" {
			response, err := s.inspectSharedCanvas(ctx, arguments)
			if err != nil {
				return nil, err
			}
			return sharedCanvasResult(request.Name, arguments, response, false), nil
		}
		sceneID := sharedCanvasString(arguments, "scene_id", "sceneId")
		if sceneID == "" || command == "" {
			return nil, errors.New("shared_canvas_control requires scene_id and command")
		}
		body := map[string]any{"action": command}
		if objectID := sharedCanvasString(arguments, "object_id", "objectId"); objectID != "" {
			body["objectId"] = objectID
		}
		response, err := s.callSharedCanvas(ctx, http.MethodPost, "/api/scenes/"+url.PathEscape(sceneID)+"/control", body, operationID)
		if err != nil {
			return nil, err
		}
		return sharedCanvasResult(request.Name, arguments, response, false), nil
	default:
		return nil, errors.New("unsupported Shared Canvas tool")
	}
}

func (s *Server) inspectSharedCanvas(ctx context.Context, arguments map[string]any) (any, error) {
	sceneID := sharedCanvasString(arguments, "scene_id", "sceneId")
	path := "/api/scenes"
	if sceneID != "" {
		path += "/" + url.PathEscape(sceneID)
	}
	return s.callSharedCanvas(ctx, http.MethodGet, path, nil, "")
}

func (s *Server) callSharedCanvas(ctx context.Context, method string, requestPath string, body any, operationID string) (any, error) {
	base, err := url.Parse(strings.TrimRight(strings.TrimSpace(s.config.DevConsoleSharedCanvasURL), "/"))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil {
		return nil, errors.New("Shared Canvas URL is invalid")
	}
	target := *base
	target.Path = strings.TrimRight(base.Path, "/") + requestPath
	target.RawQuery = ""
	target.Fragment = ""
	var reader io.Reader
	if body != nil {
		encoded, marshalErr := json.Marshal(body)
		if marshalErr != nil {
			return nil, marshalErr
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if operationID != "" {
		request.Header.Set("X-Operation-ID", operationID)
	}
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, sharedCanvasMaxResponseBytes))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &sharedCanvasUpstreamError{Status: response.StatusCode, Body: string(data)}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var result any
	if err := decoder.Decode(&result); err != nil {
		return nil, errors.New("Shared Canvas returned invalid JSON")
	}
	return result, nil
}

func sharedCanvasStartBody(arguments map[string]any) (map[string]any, error) {
	brief := sharedCanvasString(arguments, "brief", "objective", "subject", "instruction")
	if brief == "" {
		return nil, errors.New("shared_canvas_start requires brief")
	}
	objects, ok := arguments["objects"].([]any)
	if !ok || len(objects) == 0 {
		return nil, errors.New("shared_canvas_start requires at least one scene object")
	}
	title := sharedCanvasString(arguments, "title")
	if title == "" {
		title = brief
		if runes := []rune(title); len(runes) > 40 {
			title = string(runes[:40])
		}
	}
	duration, ok := sharedCanvasPositiveNumber(arguments, "duration_seconds", "durationSeconds")
	if !ok {
		duration = 45
	}
	return map[string]any{
		"brief":           brief,
		"theme":           firstNonEmpty(sharedCanvasString(arguments, "theme"), "协作绘画"),
		"title":           title,
		"style":           sharedCanvasEnum(sharedCanvasString(arguments, "style"), "storybook", "sketch", "storybook", "ink", "pastel"),
		"layout":          sharedCanvasEnum(sharedCanvasString(arguments, "layout"), "balanced", "centered", "balanced", "storyboard"),
		"durationSeconds": duration,
		"objects":         normalizeSharedCanvasObjects(objects),
	}, nil
}

func normalizeSharedCanvasObjects(objects []any) []any {
	normalized := make([]any, 0, len(objects))
	for _, raw := range objects {
		object, ok := raw.(map[string]any)
		if !ok {
			normalized = append(normalized, raw)
			continue
		}
		attributes, _ := object["attributes"].(map[string]any)
		if attributes == nil {
			attributes = map[string]any{}
		}
		normalizedObject := map[string]any{
			"clientRef":  sharedCanvasString(object, "client_ref", "clientRef"),
			"kind":       sharedCanvasString(object, "kind"),
			"subtype":    sharedCanvasString(object, "subtype"),
			"label":      sharedCanvasString(object, "label"),
			"recipe":     firstNonEmpty(sharedCanvasString(object, "recipe"), "template"),
			"attributes": attributes,
		}
		if primitives, exists := object["primitives"]; exists {
			normalizedObject["primitives"] = normalizeSharedCanvasPrimitives(primitives)
		}
		if transform, exists := object["transform"]; exists {
			normalizedObject["transform"] = transform
		}
		normalized = append(normalized, normalizedObject)
	}
	return normalized
}

func normalizeSharedCanvasOperations(operations []any) []any {
	normalized := make([]any, 0, len(operations))
	for _, raw := range operations {
		operation, ok := raw.(map[string]any)
		if !ok {
			normalized = append(normalized, raw)
			continue
		}
		copy := make(map[string]any, len(operation))
		for key, value := range operation {
			copy[key] = value
		}
		if value, exists := copy["object_id"]; exists {
			copy["objectId"] = value
			delete(copy, "object_id")
		}
		if value, exists := copy["remove_primitive_ids"]; exists {
			copy["removePrimitiveIds"] = value
			delete(copy, "remove_primitive_ids")
		}
		if value, exists := copy["upsert_primitives"]; exists {
			copy["upsertPrimitives"] = normalizeSharedCanvasPrimitives(value)
			delete(copy, "upsert_primitives")
		} else if value, exists := copy["upsertPrimitives"]; exists {
			copy["upsertPrimitives"] = normalizeSharedCanvasPrimitives(value)
		}
		if value, exists := copy["primitives"]; exists {
			copy["primitives"] = normalizeSharedCanvasPrimitives(value)
		}
		normalized = append(normalized, copy)
	}
	return normalized
}

func normalizeSharedCanvasPrimitives(value any) any {
	primitives, ok := value.([]any)
	if !ok {
		return value
	}
	normalized := make([]any, 0, len(primitives))
	for _, raw := range primitives {
		primitive, ok := raw.(map[string]any)
		if !ok {
			normalized = append(normalized, raw)
			continue
		}
		copy := make(map[string]any, len(primitive)+1)
		for key, field := range primitive {
			copy[key] = field
		}
		if width, ok := sharedCanvasFloat(copy["strokeWidth"]); ok {
			switch {
			case width < 0.5:
				copy["strokeWidth"] = 0.5
			case width > 48:
				copy["strokeWidth"] = 48
			}
		}
		primitiveType := strings.ToLower(sharedCanvasString(copy, "type"))
		if points, ok := copy["points"].([]any); ok {
			switch primitiveType {
			case "stroke":
				copy["points"] = normalizeSharedCanvasStrokePoints(points)
			case "polyline", "bezier":
				copy["points"] = normalizeSharedCanvasGeometryPoints(points)
			}
		}
		if primitiveType == "bezier" {
			points, _ := copy["points"].([]any)
			if len(points) >= 2 && (len(points) < 4 || (len(points)-1)%3 != 0) {
				copy["type"] = "polyline"
				copy["closed"] = false
			}
		}
		normalized = append(normalized, copy)
	}
	return normalized
}

func normalizeSharedCanvasStrokePoints(points []any) []any {
	normalized := make([]any, 0, len(points))
	nextTimestamp := float64(0)
	for _, raw := range points {
		point, ok := raw.(map[string]any)
		if !ok {
			normalized = append(normalized, raw)
			continue
		}
		timestamp := boundedSharedCanvasFloat(point["t"], nextTimestamp, 0, 24*60*60*1000)
		if timestamp < nextTimestamp {
			timestamp = nextTimestamp
		}
		normalized = append(normalized, map[string]any{
			"x":        point["x"],
			"y":        point["y"],
			"pressure": boundedSharedCanvasFloat(point["pressure"], 0.5, 0, 1),
			"tiltX":    boundedSharedCanvasFloat(point["tiltX"], 0, -90, 90),
			"tiltY":    boundedSharedCanvasFloat(point["tiltY"], 0, -90, 90),
			"t":        timestamp,
		})
		nextTimestamp = timestamp + 16
	}
	return normalized
}

func normalizeSharedCanvasGeometryPoints(points []any) []any {
	normalized := make([]any, 0, len(points))
	for _, raw := range points {
		point, ok := raw.(map[string]any)
		if !ok {
			normalized = append(normalized, raw)
			continue
		}
		normalized = append(normalized, map[string]any{"x": point["x"], "y": point["y"]})
	}
	return normalized
}

func boundedSharedCanvasFloat(value any, fallback, minimum, maximum float64) float64 {
	parsed, ok := sharedCanvasFloat(value)
	if !ok {
		return fallback
	}
	return min(max(parsed, minimum), maximum)
}

func sharedCanvasEnum(value, fallback string, allowed ...string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	return fallback
}

func sharedCanvasFloat(value any) (float64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	default:
		return 0, false
	}
}

func sharedCanvasResult(tool string, arguments map[string]any, response any, accepted bool) map[string]any {
	scene := sharedCanvasScene(response)
	result := map[string]any{"tool": tool}
	if accepted {
		result["accepted"] = true
	}
	if taskID := sharedCanvasString(arguments, "task_id"); taskID != "" {
		result["task_id"] = taskID
	}
	if scene != nil {
		if sceneID := sharedCanvasString(scene, "id", "scene_id", "sceneId"); sceneID != "" {
			result["scene_id"] = sceneID
		}
		if revision, ok := sharedCanvasNonNegativeNumber(scene, "revision"); ok {
			result["revision"] = revision
		}
		if status := sharedCanvasString(scene, "status"); status != "" {
			result["status"] = status
		}
		if title := sharedCanvasString(scene, "title"); title != "" {
			result["title"] = title
		}
		if tool == "shared_canvas_inspect" || tool == "shared_canvas_start" {
			if objects := compactSharedCanvasObjects(scene["objects"]); len(objects) > 0 {
				result["objects"] = objects
			}
		}
		if changes, ok := scene["recentChanges"].([]any); ok && len(changes) > 0 {
			limit := min(len(changes), 6)
			result["recent_changes"] = append([]any(nil), changes[:limit]...)
		}
		if progress := compactSharedCanvasProgress(scene); len(progress) > 0 {
			result["progress"] = progress
		}
	}
	if upstream, ok := response.(map[string]any); ok {
		if affected, exists := upstream["affectedObjectIds"]; exists {
			result["affected_object_ids"] = affected
		}
		if errorCode := sharedCanvasString(upstream, "errorCode", "error_code"); errorCode != "" {
			result["error_code"] = errorCode
		}
	}
	return result
}

func compactSharedCanvasObjects(value any) []any {
	objects, ok := value.([]any)
	if !ok {
		return nil
	}
	result := make([]any, 0, len(objects))
	for _, raw := range objects {
		object, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		compact := make(map[string]any, 12)
		for _, key := range []string{
			"id", "clientRef", "owner", "kind", "subtype", "label", "lifecycle",
			"preserveGeometry", "attributes", "transform", "primitives", "updatedRevision",
		} {
			if field, exists := object[key]; exists {
				compact[key] = field
			}
		}
		result = append(result, compact)
	}
	return result
}

func compactSharedCanvasProgress(scene map[string]any) map[string]any {
	actions, ok := scene["actions"].([]any)
	if !ok || len(actions) == 0 {
		return nil
	}
	counts := map[string]int{"queued": 0, "drawing": 0, "paused": 0}
	for _, raw := range actions {
		action, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		status := strings.ToLower(sharedCanvasString(action, "status"))
		if _, tracked := counts[status]; tracked {
			counts[status]++
		}
	}
	progress := map[string]any{
		"queued_actions":  counts["queued"],
		"drawing_actions": counts["drawing"],
		"paused_actions":  counts["paused"],
	}
	if active := sharedCanvasString(scene, "activeActionId", "active_action_id"); active != "" {
		progress["active_action_id"] = active
	}
	return progress
}

func sharedCanvasScene(response any) map[string]any {
	switch value := response.(type) {
	case map[string]any:
		if scene, ok := value["scene"].(map[string]any); ok {
			return scene
		}
		return value
	case []any:
		if len(value) > 0 {
			if scene, ok := value[0].(map[string]any); ok {
				return scene
			}
		}
	}
	return nil
}

func sharedCanvasString(values map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, exists := values[key]; exists {
			if text := strings.TrimSpace(fmt.Sprint(value)); text != "" && text != "<nil>" {
				return text
			}
		}
	}
	return ""
}

func sharedCanvasPositiveNumber(values map[string]any, keys ...string) (any, bool) {
	for _, key := range keys {
		value, exists := values[key]
		if !exists {
			continue
		}
		switch number := value.(type) {
		case json.Number:
			parsed, err := number.Int64()
			if err == nil && parsed > 0 {
				return parsed, true
			}
		case float64:
			if number > 0 {
				return number, true
			}
		case int:
			if number > 0 {
				return number, true
			}
		case int64:
			if number > 0 {
				return number, true
			}
		}
	}
	return nil, false
}

func sharedCanvasNonNegativeNumber(values map[string]any, keys ...string) (any, bool) {
	for _, key := range keys {
		value, exists := values[key]
		if !exists {
			continue
		}
		switch number := value.(type) {
		case json.Number:
			parsed, err := number.Int64()
			if err == nil && parsed >= 0 {
				return parsed, true
			}
		case float64:
			if number >= 0 {
				return number, true
			}
		case int:
			if number >= 0 {
				return number, true
			}
		case int64:
			if number >= 0 {
				return number, true
			}
		}
	}
	return nil, false
}
