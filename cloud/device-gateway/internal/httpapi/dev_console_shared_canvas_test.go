package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"device-gateway/internal/command"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
)

func TestPhysicalReachyCatalogIncludesAndExecutesGatewaySharedCanvasTools(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/scenes" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "" {
			t.Fatalf("upstream request = %s %s headers=%+v", r.Method, r.URL.Path, r.Header)
		}
		writeJSON(w, http.StatusOK, map[string]any{"scene": map[string]any{"id": "scene-physical", "revision": 1, "status": "drawing"}})
	}))
	defer upstream.Close()

	gateway, httpServer := newTestHTTPServer(t)
	gateway.config.DevConsoleSharedCanvasURL = upstream.URL
	gateway.config.SharedCanvasDeviceID = "device_dev"
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	capabilityDone := make(chan MCPCapabilitySnapshot, 1)
	go func() {
		capability, err := gateway.MCPCapabilities(context.Background(), MCPCapabilityRequest{ProductID: "product_dev", DeviceID: "device_dev"})
		if err != nil {
			t.Errorf("capabilities: %v", err)
			return
		}
		capabilityDone <- capability
	}()
	initialize := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"native.tool"}]}}`, list["id"]))
	capability := <-capabilityDone
	if len(capability.Tools) != 5 || !capability.hasTool("native.tool") {
		t.Fatalf("catalog tools = %+v", capability.Tools)
	}
	for _, name := range devConsoleSharedCanvasToolNames {
		if !capability.hasTool(name) {
			t.Fatalf("catalog missing %q: %+v", name, capability.Tools)
		}
	}

	result, err := gateway.ExecuteMCPTool(context.Background(), MCPToolRequest{
		ProductID: "product_dev", DeviceID: "device_dev", SessionID: capability.SessionID, CatalogVersion: capability.CatalogVersion,
		ActionID: "physical-canvas-1", ToolName: "shared_canvas_start", Arguments: map[string]any{
			"brief": "画一个三角形", "objects": []any{map[string]any{"client_ref": "triangle", "kind": "prop", "subtype": "triangle", "label": "三角形"}},
		},
	})
	if err != nil || result.Status != command.StatusAckSuccess {
		t.Fatalf("execute result=%+v err=%v", result, err)
	}
	canvas, _ := result.Result["mcp"].(map[string]any)
	if canvas["scene_id"] != "scene-physical" {
		t.Fatalf("canvas result = %+v", result.Result)
	}
}

func TestDevConsoleSharedCanvasStartMapsDeviceToolToSceneAPI(t *testing.T) {
	var received map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/scenes" || r.Method != http.MethodPost {
			t.Fatalf("upstream request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Operation-ID") != "call-1" {
			t.Fatalf("upstream headers = %+v", r.Header)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatal(err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"scene": map[string]any{
			"id": "scene-1", "revision": 1, "status": "drawing",
			"objects": []any{map[string]any{"id": "object-1", "label": "兔子"}},
		}})
	}))
	defer upstream.Close()

	cfg := config.LoadFromEnv()
	cfg.DevConsoleSharedCanvasURL = upstream.URL
	server := NewServer(cfg, observability.New(io.Discard))
	result, err := server.executeDevConsoleSharedCanvasTool(context.Background(), devConsoleSharedCanvasToolRequest{
		CallID: "call-1", Name: "shared_canvas_start", Arguments: map[string]any{
			"task_id": "task-1", "brief": "画一只坐在月亮上的兔子", "duration_seconds": json.Number("45"),
			"objects": []any{map[string]any{
				"client_ref": "rabbit", "kind": "animal", "subtype": "rabbit", "label": "兔子",
				"recipe": "primitives", "attributes": map[string]any{"pose": "sitting_on_moon"},
				"primitives": []any{map[string]any{"id": "rabbit.body", "type": "ellipse"}},
				"transform":  map[string]any{"x": 10},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result["accepted"] != true || result["scene_id"] != "scene-1" || result["task_id"] != "task-1" {
		t.Fatalf("tool result = %+v", result)
	}
	if received["durationSeconds"] != float64(45) {
		t.Fatalf("mapped start body = %+v", received)
	}
	objects, _ := received["objects"].([]any)
	object, _ := objects[0].(map[string]any)
	if object["clientRef"] != "rabbit" || object["recipe"] != "primitives" || object["primitives"] == nil || object["transform"] == nil {
		t.Fatalf("mapped object = %+v", object)
	}
}

func TestDevConsoleSharedCanvasEditAcceptsInitialRevisionAndMapsPrimitivePatch(t *testing.T) {
	var received map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/scenes/scene-1/transactions" || r.Method != http.MethodPost {
			t.Fatalf("upstream request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatal(err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"scene": map[string]any{
			"id": "scene-1", "revision": 1, "status": "drawing",
		}})
	}))
	defer upstream.Close()

	cfg := config.LoadFromEnv()
	cfg.DevConsoleSharedCanvasURL = upstream.URL
	server := NewServer(cfg, observability.New(io.Discard))
	result, err := server.executeDevConsoleSharedCanvasTool(context.Background(), devConsoleSharedCanvasToolRequest{
		CallID: "call-edit-1", Name: "shared_canvas_edit", Arguments: map[string]any{
			"scene_id": "scene-1", "expected_revision": json.Number("0"),
			"operations": []any{map[string]any{
				"op": "patch", "object_id": "object-1",
				"remove_primitive_ids": []any{"dog.ear"},
				"upsert_primitives":    []any{map[string]any{"id": "dog.cat_ear", "type": "polyline"}},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result["revision"] != int64(1) {
		t.Fatalf("tool result = %+v", result)
	}
	if received["expectedRevision"] != float64(0) {
		t.Fatalf("expectedRevision = %#v", received["expectedRevision"])
	}
	operations, _ := received["operations"].([]any)
	operation, _ := operations[0].(map[string]any)
	if operation["objectId"] != "object-1" || operation["object_id"] != nil || operation["removePrimitiveIds"] == nil || operation["upsertPrimitives"] == nil {
		t.Fatalf("mapped patch = %+v", operation)
	}
}

func TestSharedCanvasInspectResultKeepsEditableGeometryWithoutActionHistory(t *testing.T) {
	response := map[string]any{
		"scene": map[string]any{
			"id": "scene-1", "revision": json.Number("7"), "status": "drawing", "title": "小狗",
			"recentChanges": []any{"patch:dog", "创建场景：小狗"},
			"objects": []any{map[string]any{
				"id": "dog-1", "clientRef": "dog", "kind": "animal", "subtype": "dog",
				"label": "小狗", "lifecycle": "drawing", "attributes": map[string]any{"pose": "sitting"},
				"primitives": []any{map[string]any{"id": "dog.head", "type": "ellipse", "cx": 10}},
			}},
			"actions": []any{
				map[string]any{"id": "old-1", "status": "completed", "result": strings.Repeat("x", 128*1024)},
				map[string]any{"id": "active-1", "status": "drawing"},
				map[string]any{"id": "queued-1", "status": "queued"},
			},
			"activeActionId": "active-1",
		},
	}
	result := sharedCanvasResult("shared_canvas_inspect", map[string]any{}, response, false)
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > 8*1024 || strings.Contains(string(encoded), strings.Repeat("x", 1024)) {
		t.Fatalf("inspect result retained action history: bytes=%d", len(encoded))
	}
	if result["upstream"] != nil || result["scene"] != nil {
		t.Fatalf("inspect result retained duplicated full payload: %+v", result)
	}
	objects, _ := result["objects"].([]any)
	object, _ := objects[0].(map[string]any)
	if object["id"] != "dog-1" || object["primitives"] == nil {
		t.Fatalf("editable geometry missing: %+v", result)
	}
	progress, _ := result["progress"].(map[string]any)
	if progress["drawing_actions"] != 1 || progress["queued_actions"] != 1 || progress["active_action_id"] != "active-1" {
		t.Fatalf("progress summary = %+v", progress)
	}
}

func TestDevConsoleSharedCanvasStartNormalizesSafeModelParameterMistakes(t *testing.T) {
	var received map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatal(err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"scene": map[string]any{
			"id": "scene-normalized", "revision": 1, "status": "drawing",
		}})
	}))
	defer upstream.Close()

	cfg := config.LoadFromEnv()
	cfg.DevConsoleSharedCanvasURL = upstream.URL
	server := NewServer(cfg, observability.New(io.Discard))
	_, err := server.executeDevConsoleSharedCanvasTool(context.Background(), devConsoleSharedCanvasToolRequest{
		CallID: "call-normalized", Name: "shared_canvas_start", Arguments: map[string]any{
			"brief": "画一只小狗", "style": "soft-cartoon", "layout": "freeform",
			"objects": []any{map[string]any{
				"client_ref": "dog", "kind": "animal", "subtype": "dog", "label": "小狗", "recipe": "primitives",
				"primitives": []any{
					map[string]any{
						"id": "dog.head", "type": "bezier", "strokeWidth": json.Number("0.2"),
						"points": []any{map[string]any{"x": 1, "y": 2, "pressure": 0.8}, map[string]any{"x": 3, "y": 4}, map[string]any{"x": 5, "y": 6}},
					},
					map[string]any{"id": "dog.tail", "type": "line", "strokeWidth": json.Number("99")},
					map[string]any{
						"id": "dog.fluff", "type": "stroke",
						"points": []any{map[string]any{"x": 10, "y": 20}, map[string]any{"x": 30, "y": 40, "pressure": 2}},
					},
				},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if received["style"] != "storybook" || received["layout"] != "balanced" {
		t.Fatalf("normalized style/layout = %+v", received)
	}
	objects, _ := received["objects"].([]any)
	object, _ := objects[0].(map[string]any)
	primitives, _ := object["primitives"].([]any)
	head, _ := primitives[0].(map[string]any)
	tail, _ := primitives[1].(map[string]any)
	fluff, _ := primitives[2].(map[string]any)
	if head["type"] != "polyline" || head["closed"] != false || head["strokeWidth"] != float64(0.5) {
		t.Fatalf("normalized bezier = %+v", head)
	}
	headPoints, _ := head["points"].([]any)
	headPoint, _ := headPoints[0].(map[string]any)
	if len(headPoint) != 2 || headPoint["pressure"] != nil {
		t.Fatalf("normalized polyline points = %+v", headPoints)
	}
	if tail["strokeWidth"] != float64(48) {
		t.Fatalf("normalized stroke width = %+v", tail)
	}
	fluffPoints, _ := fluff["points"].([]any)
	firstFluffPoint, _ := fluffPoints[0].(map[string]any)
	secondFluffPoint, _ := fluffPoints[1].(map[string]any)
	if firstFluffPoint["pressure"] != float64(0.5) || firstFluffPoint["tiltX"] != float64(0) || firstFluffPoint["t"] != float64(0) {
		t.Fatalf("normalized first stroke point = %+v", firstFluffPoint)
	}
	if secondFluffPoint["pressure"] != float64(1) || secondFluffPoint["t"] != float64(16) {
		t.Fatalf("normalized second stroke point = %+v", secondFluffPoint)
	}
}

func TestDevConsoleBootstrapAdvertisesConfiguredSharedCanvas(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	gateway.config.DevConsoleSharedCanvasURL = "http://canvas.example.test"

	response, err := http.Get(httpServer.URL + devConsoleBasePath + "/api/bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var payload map[string]any
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	sharedCanvas, _ := payload["shared_canvas"].(map[string]any)
	if sharedCanvas["available"] != true || sharedCanvas["tool_endpoint"] != devConsoleSharedCanvasToolPath {
		t.Fatalf("shared_canvas bootstrap = %+v", sharedCanvas)
	}
	capabilities, _ := payload["capabilities"].([]any)
	for _, expected := range devConsoleSharedCanvasToolNames {
		found := false
		for _, capability := range capabilities {
			if capability == expected {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("capabilities missing %q: %+v", expected, capabilities)
		}
	}
}
