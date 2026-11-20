package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/observability"
)

func TestDeviceLogUploadWritesChunkedSLSEventsAndConsumesTicket(t *testing.T) {
	var logs bytes.Buffer
	server := NewServer(testConfig(), observability.New(&logs, "info"))
	httpServer := httptest.NewServer(server.Routes())
	t.Cleanup(httpServer.Close)

	token := "one-time-device-log-ticket"
	server.deviceLogUploads[token] = &deviceLogUploadTicket{
		UploadID: "upload-1", CommandID: "command-1", TenantID: "tenant-1", ProductID: "product-1",
		DeviceID: "device-1", RobotDeviceID: "robot-1", SessionID: "session-1",
		ExpiresAt: time.Now().Add(time.Minute), State: deviceLogUploadTicketReady,
	}
	body := "MCP upload_url ticket=" + token + "\n" + strings.Repeat("日志行\n", deviceLogUploadChunkBytes/4)
	request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/v1/device/log-uploads?ticket="+token, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "text/plain; charset=utf-8")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("upload status = %d, want 204", response.StatusCode)
	}
	if got := strings.Count(logs.String(), `"event":"`+deviceLogUploadSLSEvent+`"`); got < 2 {
		t.Fatalf("chunk event count = %d, logs=%s", got, logs.String())
	}
	for _, want := range []string{`"event":"` + deviceLogUploadSummaryEvent + `"`, `"upload_id":"upload-1"`, `"device_id":"device-1"`, `"device_log_text":"`} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("SLS logs missing %q", want)
		}
	}
	if strings.Contains(logs.String(), token) {
		t.Fatalf("upload ticket leaked into logs")
	}
	if !strings.Contains(logs.String(), "[redacted-upload-ticket]") {
		t.Fatal("uploaded ticket was not redacted from the SLS payload")
	}

	retry, err := http.NewRequest(http.MethodPost, httpServer.URL+"/v1/device/log-uploads?ticket="+token, strings.NewReader("retry"))
	if err != nil {
		t.Fatal(err)
	}
	retry.Header.Set("Content-Type", "text/plain")
	retryResponse, err := http.DefaultClient.Do(retry)
	if err != nil {
		t.Fatal(err)
	}
	retryResponse.Body.Close()
	if retryResponse.StatusCode != http.StatusConflict {
		t.Fatalf("reused ticket status = %d, want 409", retryResponse.StatusCode)
	}
}

func TestConsumerDeviceLogUploadCreatesURLAndCallsFirmwareTool(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	client := dialDevConsoleMCPTestClient(t, httpServer.URL)
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	type triggerResult struct {
		status int
		body   consumerDeviceLogUploadResponse
		err    error
	}
	done := make(chan triggerResult, 1)
	go func() {
		request, err := http.NewRequest(http.MethodPost,
			httpServer.URL+"/internal/consumer/v1/devices/"+devConsoleDeviceID+"/log-uploads",
			strings.NewReader(`{"command_id":"device-log-command-1"}`))
		if err != nil {
			done <- triggerResult{err: err}
			return
		}
		request.Header.Set(internalTokenHeader, "test-internal-token")
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			done <- triggerResult{err: err}
			return
		}
		defer response.Body.Close()
		var body consumerDeviceLogUploadResponse
		err = json.NewDecoder(response.Body).Decode(&body)
		done <- triggerResult{status: response.StatusCode, body: body, err: err}
	}()

	initialize := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"%s","description":"Upload logs"}]}}`, list["id"], deviceLogUploadToolName))
	call := client.readJSON(t)["data"].(map[string]any)
	params := call["params"].(map[string]any)
	arguments := params["arguments"].(map[string]any)
	uploadURL, _ := arguments["upload_url"].(string)
	if call["method"] != "tools/call" || params["name"] != deviceLogUploadToolName || !strings.HasPrefix(uploadURL, httpServer.URL+"/v1/device/log-uploads?ticket=") {
		t.Fatalf("unexpected log upload call: %+v", call)
	}

	uploadRequest, err := http.NewRequest(http.MethodPost, uploadURL, strings.NewReader("boot ok\nnetwork connected\n"))
	if err != nil {
		t.Fatal(err)
	}
	uploadRequest.Header.Set("Content-Type", "text/plain; charset=utf-8")
	uploadResponse, err := http.DefaultClient.Do(uploadRequest)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, uploadResponse.Body)
	uploadResponse.Body.Close()
	if uploadResponse.StatusCode != http.StatusNoContent {
		t.Fatalf("device upload status = %d, want 204", uploadResponse.StatusCode)
	}

	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":[{"type":"text","text":"日志上传成功。"}],"isError":false}}`, call["id"]))
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.status != http.StatusOK || result.body.CommandID != "device-log-command-1" || result.body.DeviceID != devConsoleDeviceID || result.body.UploadID == "" || result.body.SLSEvent != deviceLogUploadSLSEvent {
		t.Fatalf("unexpected trigger response: status=%d body=%+v", result.status, result.body)
	}
	if gateway.deviceLogUploads == nil {
		t.Fatal("device log ticket store was not initialized")
	}
}

func TestDeviceLogUploadRejectsInvalidPayloads(t *testing.T) {
	server, httpServer := newTestHTTPServer(t)
	server.deviceLogUploads["valid"] = &deviceLogUploadTicket{
		ExpiresAt: time.Now().Add(time.Minute), State: deviceLogUploadTicketReady,
	}

	tests := []struct {
		name        string
		url         string
		contentType string
		body        string
		want        int
	}{
		{name: "missing ticket", url: httpServer.URL + "/v1/device/log-uploads", contentType: "text/plain", body: "log", want: http.StatusNotFound},
		{name: "wrong content type", url: httpServer.URL + "/v1/device/log-uploads?ticket=valid", contentType: "application/json", body: "log", want: http.StatusUnsupportedMediaType},
		{name: "empty log", url: httpServer.URL + "/v1/device/log-uploads?ticket=valid", contentType: "text/plain", body: "", want: http.StatusBadRequest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodPost, test.url, strings.NewReader(test.body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", test.contentType)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != test.want {
				t.Fatalf("status = %d, want %d", response.StatusCode, test.want)
			}
		})
	}
}
