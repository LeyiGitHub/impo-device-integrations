package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"device-gateway/internal/config"
)

func TestUploadDeviceImageWithMetadataPostsToAgentService(t *testing.T) {
	var capturedPath, capturedTrace, capturedContentType string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedTrace = r.Header.Get("X-Trace-ID")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("parse multipart: %v", err)
		}
		capturedContentType = r.FormValue("content_type")
		file, _, err := r.FormFile("image")
		if err != nil {
			t.Fatalf("form file: %v", err)
		}
		defer file.Close()
		data, _ := io.ReadAll(file)
		if string(data) != "png-bytes" {
			t.Fatalf("image data = %q", string(data))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(DeviceImageUploadResult{
			ImageID: "image-1", DeviceID: "device_xlr_001", ObjectKey: "device-images/device_xlr_001/image-1.png",
			URL: "https://oss.test/device-images/device_xlr_001/image-1.png", ContentType: "image/png",
		})
	}))
	defer agent.Close()

	srv := NewServer(config.Config{
		AgentServiceURL: agent.URL,
		Binding: config.Binding{
			TenantID: "tenant", ProductID: "product", DeviceID: "device_xlr_001", RobotDeviceID: "device_xlr_001", Secrets: []string{"secret"},
		},
	}, nil)
	result, err := srv.UploadDeviceImageWithMetadata(t.Context(), DeviceImageUpload{
		TraceID: "trace-1", ImageID: "image-1", Filename: "capture.png", ContentType: "image/png", Data: []byte("png-bytes"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.URL == "" || !strings.HasSuffix(capturedPath, "/internal/gateway/v1/devices/device_xlr_001/images") ||
		capturedTrace != "trace-1" || capturedContentType != "image/png" {
		t.Fatalf("result=%+v path=%q trace=%q content_type=%q", result, capturedPath, capturedTrace, capturedContentType)
	}
}
