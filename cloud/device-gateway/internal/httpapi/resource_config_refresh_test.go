package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
)

func TestConsumerResourceConfigRefreshDeliversWakeWordEvent(t *testing.T) {
	_, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	payload := []byte(`{"command_id":"wake-word:21:wake-1","resource":"wake_word","revision":21}`)
	request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/internal/consumer/v1/devices/device_dev/resource-config/refresh", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(internalTokenHeader, "test-internal-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	var result resourceConfigRefreshResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if !result.Online || !result.Delivered || result.CommandID != "wake-word:21:wake-1" || result.Resource != wakeWordResource {
		t.Fatalf("refresh response = %+v", result)
	}

	frame := client.readJSON(t)
	expectAction(t, frame, "result")
	if frame["from"] != "pushup" || frame["pushup"] != true {
		t.Fatalf("refresh frame = %#v", frame)
	}
	data := frame["data"].(map[string]any)
	control := data["device_control"].(map[string]any)
	if control["command"] != "refresh_resources" || control["resource"] != wakeWordResource ||
		control["command_id"] != "wake-word:21:wake-1" || control["revision"] != float64(21) {
		t.Fatalf("device control = %#v", control)
	}
}

func TestConsumerResourceConfigRefreshReportsOfflineDevice(t *testing.T) {
	_, httpServer := newTestHTTPServer(t)
	payload := []byte(`{"command_id":"wake-word:22:wake-2","resource":"wake_word","revision":22}`)
	request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/internal/consumer/v1/devices/device_dev/resource-config/refresh", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(internalTokenHeader, "test-internal-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result resourceConfigRefreshResponse
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&result) != nil {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if result.Online || result.Delivered || result.Reason != "device_offline" {
		t.Fatalf("refresh response = %+v", result)
	}
}

func TestConsumerResourceConfigRefreshDeliversAllManagedResources(t *testing.T) {
	_, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	payload := []byte(`{"command_id":"resources:23:wake-3","resource":"all","revision":23}`)
	request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/internal/consumer/v1/devices/device_dev/resource-config/refresh", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(internalTokenHeader, "test-internal-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result resourceConfigRefreshResponse
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&result) != nil {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if !result.Online || !result.Delivered || result.Resource != allResources {
		t.Fatalf("refresh response = %+v", result)
	}
	frame := client.readJSON(t)
	data := frame["data"].(map[string]any)
	control := data["device_control"].(map[string]any)
	if control["command"] != "refresh_resources" || control["resource"] != allResources || control["revision"] != float64(23) {
		t.Fatalf("device control = %#v", control)
	}
}
