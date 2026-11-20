package httpapi

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
)

func TestDebugMCPCallUsesAuthenticatedH5SessionIdentity(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	client := dialDevConsoleMCPTestClient(t, httpServer.URL)
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := gateway.latestSessionForDevice(devConsoleDeviceID)
	if session == nil || session.ProductID != devConsoleProductID {
		t.Fatalf("H5 session identity = %+v", session)
	}

	type callResponse struct {
		status int
		body   debugMCPSmokeResponse
		err    error
	}
	callDone := make(chan callResponse, 1)
	go func() {
		request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/debug/mcp/call", strings.NewReader(`{"tool_name":"audio_speaker_set_volume","arguments":{"volume":30}}`))
		if err != nil {
			callDone <- callResponse{err: err}
			return
		}
		request.Header.Set("X-Debug-Token", "debug-only-secret")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			callDone <- callResponse{err: err}
			return
		}
		defer response.Body.Close()
		var body debugMCPSmokeResponse
		err = json.NewDecoder(response.Body).Decode(&body)
		callDone <- callResponse{status: response.StatusCode, body: body, err: err}
	}()

	initialize := client.readJSON(t)["data"].(map[string]any)
	if initialize["method"] != "initialize" {
		t.Fatalf("expected MCP initialize, got %+v", initialize)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	if list["method"] != "tools/list" {
		t.Fatalf("expected MCP tools/list, got %+v", list)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"audio_speaker_set_volume","description":"Set speaker volume"}]}}`, list["id"]))
	call := client.readJSON(t)["data"].(map[string]any)
	params := call["params"].(map[string]any)
	if call["method"] != "tools/call" || params["name"] != "audio_speaker_set_volume" || params["arguments"].(map[string]any)["volume"] != float64(30) {
		t.Fatalf("unexpected H5 tools/call: %+v", call)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"volume":30}}`, call["id"]))
	if err := client.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	deviceState := client.readJSON(t)
	if err := client.conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	stateData, _ := deviceState["data"].(map[string]any)
	if deviceState["action"] != "device_state" || stateData["volume"] != float64(30) || stateData["version"] != float64(1) || stateData["updated_at"] == "" {
		t.Fatalf("unexpected device_state broadcast: %+v", deviceState)
	}

	result := <-callDone
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.status != http.StatusOK || result.body.Capabilities.ProductID != devConsoleProductID || result.body.Capabilities.DeviceID != devConsoleDeviceID || result.body.Capabilities.SessionID != session.ID || result.body.Result == nil || result.body.Result.ProductID != devConsoleProductID || result.body.Result.DeviceID != devConsoleDeviceID || result.body.Result.Result["mcp"].(map[string]any)["volume"] != float64(30) {
		t.Fatalf("unexpected H5 debug call response: %+v", result)
	}
	record, found := gateway.twins.Get(session.TenantID, session.DeviceID)
	if !found || record.ReportedStatus["volume"] != float64(30) || record.ReportedStatus["reported_status_version"] != float64(1) || record.ReportedStatus["reported_status_updated_at"] == "" {
		t.Fatalf("unexpected H5 twin after volume ACK: found=%v record=%+v", found, record)
	}
}

func TestDevConsoleMirrorsNormalizedDeviceEventEvidence(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	client := dialDevConsoleMCPTestClient(t, httpServer.URL)
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	client.writeText(t, `{"type":"event","data":{"type":"EVENT_MCP_ACTION_RESULT","msg":"{\"call_id\":\"virtual-action-1\",\"trace_token\":19,\"action_index\":2,\"joint_id\":5,\"target_angle\":120,\"move_time_ms\":300,\"wait_time_ms\":80,\"status\":\"success\",\"error_code\":0,\"completed_at_tick\":700}"}}`)
	if err := client.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	frame := client.readJSON(t)
	if err := client.conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	event, _ := frame["data"].(map[string]any)
	typed, _ := event["typed_payload"].(map[string]any)
	if frame["action"] != "device_event" || event["raw_type"] != "EVENT_MCP_ACTION_RESULT" ||
		typed["call_id"] != "virtual-action-1" || typed["joint_id"] != float64(5) || typed["status"] != "success" {
		t.Fatalf("unexpected mirrored device event: %+v", frame)
	}

	session := gateway.latestSessionForDevice(devConsoleDeviceID)
	if session == nil {
		t.Fatal("dev console session was not registered")
	}
	record, found := gateway.twins.Get(session.TenantID, session.DeviceID)
	if !found || len(record.RecentEvents) != 1 || record.RecentEvents[0].TypedPayload["call_id"] != "virtual-action-1" {
		t.Fatalf("unexpected twin evidence: found=%v record=%+v", found, record)
	}
}

func TestDevConsoleMirrorsAgentGroupCueDecision(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	client := dialDevConsoleMCPTestClient(t, httpServer.URL)
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := gateway.latestSessionForDevice(devConsoleDeviceID)
	if session == nil {
		t.Fatal("dev console Gateway Session was not registered")
	}
	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		EventId:       "group-cue-event-1",
		EmittedUnixMs: 1784880337400,
		Body: &agentv1.AgentRuntimeEvent_GroupCueDecision{GroupCueDecision: &agentv1.GroupCueDecision{
			ClientTurnId: "turn-group-cue", UtteranceId: "utterance-group-cue", GroupState: "OPEN", Speaker: "OWNER",
			Action: "REQUEST_TO_SPEAK", ReasonCode: "participant_open_question", WakeWords: []string{"小土豆", "小聆小聆"},
			Text: "那我们先去公园吧", RequestId: "request:utterance-group-cue", RequestReason: "participant_open_question",
			RequestExpiresUnixMs: 4102444800000, RequestStatus: "PENDING",
		}},
	})

	frame := client.readJSON(t)
	data, _ := frame["data"].(map[string]any)
	if frame["action"] != "debug" || data["kind"] != "group_cue" || data["event_id"] != "group-cue-event-1" || data["action"] != "REQUEST_TO_SPEAK" ||
		data["reason_code"] != "participant_open_question" || data["start_normal_run"] != false ||
		data["request_id"] != "request:utterance-group-cue" || data["request_reason"] != "participant_open_question" ||
		data["request_expires_unix_ms"] != float64(4102444800000) || data["request_status"] != "PENDING" ||
		data["text"] != "那我们先去公园吧" {
		t.Fatalf("unexpected group Cue debug event: %+v", frame)
	}
	words, _ := data["wake_words"].([]any)
	if len(words) != 2 || words[0] != "小土豆" || words[1] != "小聆小聆" {
		t.Fatalf("unexpected group Cue wake words: %+v", data["wake_words"])
	}
	snapshot, _ := session.groupModeSnapshot()["last_cue"].(map[string]any)
	if snapshot["event_id"] != "group-cue-event-1" || snapshot["action"] != "REQUEST_TO_SPEAK" || snapshot["request_status"] != "PENDING" {
		t.Fatalf("unexpected persisted group Cue snapshot: %+v", snapshot)
	}
	activeRequest, _ := session.groupModeSnapshot()["active_request"].(map[string]any)
	if activeRequest["request_id"] != "request:utterance-group-cue" || activeRequest["request_status"] != "PENDING" {
		t.Fatalf("unexpected active group request snapshot: %+v", activeRequest)
	}
	session.writeDevConsoleRuntimeEvent("group_cue", map[string]any{"event_id": "group-cue-discussion", "action": "IGNORE", "reason_code": "no_wake_word"})
	activeRequest, _ = session.groupModeSnapshot()["active_request"].(map[string]any)
	if activeRequest["request_id"] != "request:utterance-group-cue" {
		t.Fatalf("ordinary group Cue cleared active request: %+v", activeRequest)
	}
}

func dialDevConsoleMCPTestClient(t *testing.T, serverURL string) *testWSClient {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, serverURL+devConsoleBasePath+"/api/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", serverURL)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated || len(response.Cookies()) != 1 {
		t.Fatalf("session status/cookies = %d/%d", response.StatusCode, len(response.Cookies()))
	}
	var created struct {
		ConsoleSessionID string `json:"console_session_id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}

	parsed, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString([]byte("debug-mcp-h5-key"))
	_, _ = fmt.Fprintf(connection, "GET %s/ws?%s=%s HTTP/1.1\r\n", devConsoleBasePath, devConsoleSessionQuery, url.QueryEscape(created.ConsoleSessionID))
	_, _ = fmt.Fprintf(connection, "Host: %s\r\n", parsed.Host)
	_, _ = fmt.Fprintf(connection, "Origin: %s\r\n", serverURL)
	_, _ = fmt.Fprintf(connection, "Upgrade: websocket\r\n")
	_, _ = fmt.Fprintf(connection, "Connection: Upgrade\r\n")
	_, _ = fmt.Fprintf(connection, "Sec-WebSocket-Key: %s\r\n", key)
	_, _ = fmt.Fprintf(connection, "Sec-WebSocket-Version: 13\r\n")
	_, _ = fmt.Fprintf(connection, "Cookie: %s=%s\r\n\r\n", response.Cookies()[0].Name, response.Cookies()[0].Value)
	reader := bufio.NewReader(connection)
	upgrade, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = connection.Close()
		t.Fatal(err)
	}
	if upgrade.StatusCode != http.StatusSwitchingProtocols {
		_ = connection.Close()
		t.Fatalf("websocket status = %d, want 101", upgrade.StatusCode)
	}
	return &testWSClient{conn: connection, reader: reader}
}
