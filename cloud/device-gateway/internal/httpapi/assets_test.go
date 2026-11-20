package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/observability"
)

type testAssetUploader struct {
	upload AssetUpload
	url    string
	err    error
}

func (u *testAssetUploader) Upload(_ context.Context, upload AssetUpload) (string, error) {
	u.upload = upload
	return u.url, u.err
}

func TestDeviceAssetUploadMatchesFirmwareContract(t *testing.T) {
	uploader := &testAssetUploader{url: "https://images.example/photo_123.jpg"}
	srv := NewServerWithDependencies(testConfig(), observability.New(io.Discard), Dependencies{AssetUploader: uploader})
	srv.registerPhotoCapture(pendingPhotoCapture{
		DeviceID: "device_dev", SessionID: "session-1", RunID: "run-1", TurnID: "turn-1",
		ClientTurnID: "client-turn-1", ActionID: "action-1", CallID: "call-1",
	})

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "photo_123.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte{0xff, 0xd8, 0xff, 0xd9}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/device/assets", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+issueTokenForTest(t))
	response := httptest.NewRecorder()
	srv.Routes().ServeHTTP(response, req)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	var actual struct {
		StatusCode int `json:"statusCode"`
		Data       struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&actual); err != nil {
		t.Fatal(err)
	}
	if actual.StatusCode != 0 || actual.Data.URL != uploader.url {
		t.Fatalf("response = %+v, want successful URL %q", actual, uploader.url)
	}
	if uploader.upload.Filename != "photo_123.jpg" || uploader.upload.ContentType != "application/octet-stream" ||
		!bytes.Equal(uploader.upload.Contents, []byte{0xff, 0xd8, 0xff, 0xd9}) {
		t.Fatalf("internal upload request = %+v", uploader.upload)
	}
	if uploader.upload.SessionID != "session-1" || uploader.upload.RunID != "run-1" || uploader.upload.TurnID != "turn-1" ||
		uploader.upload.ClientTurnID != "client-turn-1" || uploader.upload.ActionID != "action-1" ||
		uploader.upload.CallID != "call-1" || uploader.upload.CapturedAt.IsZero() {
		t.Fatalf("photo association = %+v", uploader.upload)
	}
}

func TestDeviceAssetUploadRejectsUnauthorizedOrInvalidMultipartRequests(t *testing.T) {
	for _, test := range []struct {
		name   string
		method string
		body   io.Reader
		status int
	}{
		{name: "method", method: http.MethodGet, status: http.StatusMethodNotAllowed},
		{name: "missing token", method: http.MethodPost, status: http.StatusUnauthorized},
		{name: "missing file", method: http.MethodPost, body: bytes.NewReader(nil), status: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			srv := NewServer(testConfig(), observability.New(&logs, "info"))
			req := httptest.NewRequest(test.method, "/v1/device/assets", test.body)
			if test.name == "missing file" {
				req.Header.Set("Authorization", "Bearer "+issueTokenForTest(t))
				req.Header.Set("Content-Type", "multipart/form-data; boundary=missing")
			}
			response := httptest.NewRecorder()
			srv.Routes().ServeHTTP(response, req)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			if test.name == "missing file" {
				for _, expected := range []string{
					`"event":"device_gateway.asset_upload.invalid_file"`,
					`"stage":"form_file"`,
					`"content_length":0`,
					`"media_type":"multipart/form-data"`,
					`"multipart_boundary_present":true`,
					`"multipart_boundary_length":7`,
					`"expected_file_field":"file"`,
					`"error_class":`,
					`"error_category":"empty_or_truncated_body"`,
				} {
					if !strings.Contains(logs.String(), expected) {
						t.Fatalf("diagnostic log missing %s: %s", expected, logs.String())
					}
				}
				if strings.Contains(logs.String(), `"Authorization"`) || strings.Contains(logs.String(), `"boundary":"missing"`) {
					t.Fatalf("diagnostic log leaked request metadata: %s", logs.String())
				}
			}
		})
	}
}

func TestDeviceAssetUploadLogsEmptyFileDiagnostics(t *testing.T) {
	var logs bytes.Buffer
	srv := NewServer(testConfig(), observability.New(&logs, "info"))

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if _, err := writer.CreateFormFile("file", "empty.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/device/assets", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+issueTokenForTest(t))
	response := httptest.NewRecorder()
	srv.Routes().ServeHTTP(response, req)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusBadRequest, response.Body.String())
	}
	for _, expected := range []string{
		`"event":"device_gateway.asset_upload.invalid_file"`,
		`"stage":"read_file"`,
		`"error_category":"empty_file"`,
		`"bytes_read":0`,
		`"declared_file_size":0`,
		`"multipart_boundary_present":true`,
	} {
		if !strings.Contains(logs.String(), expected) {
			t.Fatalf("diagnostic log missing %s: %s", expected, logs.String())
		}
	}
}

func TestDeviceAssetUploadMapsInternalServiceFailure(t *testing.T) {
	srv := NewServerWithDependencies(testConfig(), observability.New(io.Discard), Dependencies{
		AssetUploader: &testAssetUploader{err: errors.New("asset service unavailable")},
	})
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("jpeg"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/device/assets", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+issueTokenForTest(t))
	response := httptest.NewRecorder()
	srv.Routes().ServeHTTP(response, req)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadGateway)
	}
}

func TestUploadDeviceImageCallsAgentServiceContract(t *testing.T) {
	var gotDeviceID, gotImageID, gotSessionID, gotContentType, gotFilename string
	var gotRunID, gotTurnID, gotClientTurnID, gotActionID, gotCallID, gotCapturedAt string
	var gotImage []byte
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gateway-Media-Token") != "media-test-token" {
			t.Error("missing internal media authentication")
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		gotDeviceID = r.PathValue("deviceId")
		if gotDeviceID == "" {
			const prefix = "/internal/gateway/v1/devices/"
			gotDeviceID = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), "/images")
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("parse multipart: %v", err)
		}
		gotImageID = r.FormValue("image_id")
		gotSessionID = r.FormValue("session_id")
		gotRunID = r.FormValue("run_id")
		gotTurnID = r.FormValue("turn_id")
		gotClientTurnID = r.FormValue("client_turn_id")
		gotActionID = r.FormValue("action_id")
		gotCallID = r.FormValue("call_id")
		gotCapturedAt = r.FormValue("captured_at")
		gotContentType = r.FormValue("content_type")
		file, header, err := r.FormFile("image")
		if err != nil {
			t.Fatalf("image form field: %v", err)
		}
		defer file.Close()
		gotFilename = header.Filename
		gotImage, err = io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"url":"https://oss.example/device-images/device_dev/2026/07/17/img_1.jpg"}`))
	}))
	defer agent.Close()

	cfg := testConfig()
	cfg.InternalToken = "media-test-token"
	cfg.AgentRuntime.ManagementURL = agent.URL
	cfg.AgentRuntime.DialTimeout = time.Second
	srv := NewServer(cfg, observability.New(io.Discard))
	actualURL, err := srv.UploadDeviceImage(context.Background(), AssetUpload{
		Filename: "photo_123.jpg", ContentType: "image/jpeg", Contents: []byte{0xff, 0xd8, 0xff, 0xd9},
		ImageID: "img_123", SessionID: "session_456", RunID: "run-123", TurnID: "turn-123",
		ClientTurnID: "client-turn-123", ActionID: "action-123", CallID: "call-123",
		CapturedAt: time.Date(2026, 8, 14, 9, 30, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if actualURL != "https://oss.example/device-images/device_dev/2026/07/17/img_1.jpg" {
		t.Fatalf("URL = %q", actualURL)
	}
	if gotDeviceID != "device_dev" || gotImageID != "img_123" || gotSessionID != "session_456" ||
		gotRunID != "run-123" || gotTurnID != "turn-123" || gotClientTurnID != "client-turn-123" ||
		gotActionID != "action-123" || gotCallID != "call-123" || gotCapturedAt != "2026-08-14T09:30:00Z" ||
		gotContentType != "image/jpeg" || gotFilename != "photo_123.jpg" ||
		!bytes.Equal(gotImage, []byte{0xff, 0xd8, 0xff, 0xd9}) {
		t.Fatalf("agent request = device=%q image_id=%q session_id=%q content_type=%q filename=%q image=%x", gotDeviceID, gotImageID, gotSessionID, gotContentType, gotFilename, gotImage)
	}
}

func TestUploadDeviceImageRoutesWAVToAgentAssetContract(t *testing.T) {
	var gotPath, gotContentType, gotFilename string
	var gotAudio []byte
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("parse multipart: %v", err)
		}
		gotContentType = r.FormValue("content_type")
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("file form field: %v", err)
		}
		defer file.Close()
		gotFilename = header.Filename
		gotAudio, err = io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"url":"https://oss.example/device-assets/device_dev/2026/07/21/asset_1.wav"}`))
	}))
	defer agent.Close()

	cfg := testConfig()
	cfg.AgentRuntime.ManagementURL = agent.URL
	cfg.AgentRuntime.DialTimeout = time.Second
	srv := NewServer(cfg, observability.New(io.Discard))
	actualURL, err := srv.UploadDeviceImage(context.Background(), AssetUpload{
		Filename: "voiceprint.wav", ContentType: "audio/wav", Contents: []byte("RIFF....WAVEfmt "),
	})
	if err != nil {
		t.Fatal(err)
	}
	if actualURL != "https://oss.example/device-assets/device_dev/2026/07/21/asset_1.wav" {
		t.Fatalf("URL = %q", actualURL)
	}
	if gotPath != "/internal/gateway/v1/devices/device_dev/assets" ||
		gotContentType != "audio/wav" || gotFilename != "voiceprint.wav" ||
		!bytes.Equal(gotAudio, []byte("RIFF....WAVEfmt ")) {
		t.Fatalf("agent request = path=%q content_type=%q filename=%q audio=%q", gotPath, gotContentType, gotFilename, gotAudio)
	}
}
