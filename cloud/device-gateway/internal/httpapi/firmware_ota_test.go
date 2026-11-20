package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

func TestFirmwarePackageCheckReturnsNoUpdateForAuthenticatedDevice(t *testing.T) {
	cfg := testConfig()
	server := NewServer(cfg, observability.New(io.Discard))
	curtime := time.Now().Unix()
	request := httptest.NewRequest(http.MethodGet, "/v1/ota/packages", nil)
	request.Header.Set("X-ProductID", "product_dev")
	request.Header.Set("X-DeviceID", "robot_dev")
	request.Header.Set("X-CurTime", strconv.FormatInt(curtime, 10))
	request.Header.Set("X-CheckSum", robot.ExpectedChecksum("robot-secret", "robot_dev", curtime))
	response := httptest.NewRecorder()

	server.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 0 {
		t.Fatalf("body = %#v, want empty no-update object", body)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
	}
}

func TestFirmwarePackageCheckRejectsInvalidChecksum(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	curtime := time.Now().Unix()
	request := httptest.NewRequest(http.MethodGet, "/v1/ota/packages", nil)
	request.Header.Set("X-ProductID", "product_dev")
	request.Header.Set("X-DeviceID", "robot_dev")
	request.Header.Set("X-CurTime", strconv.FormatInt(curtime, 10))
	request.Header.Set("X-CheckSum", "invalid")
	response := httptest.NewRecorder()

	server.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestFirmwarePackageCheckAcceptsRegisteredDeviceIDWithoutProductOrSecretInDevCompatibilityMode(t *testing.T) {
	cfg := testConfig()
	cfg.AllowInsecureRegisteredDeviceAuth = true
	server := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodGet, "/v1/ota/packages", nil)
	request.Header.Set("X-DeviceID", "robot_dev")
	request.Header.Set("X-CurTime", strconv.FormatInt(time.Now().Unix(), 10))
	response := httptest.NewRecorder()

	server.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestFirmwareDeviceConfigurationReturnsNoManagedResources(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	request := httptest.NewRequest(
		http.MethodGet,
		"/external/device/configurations?product_id=product_dev&device_id=robot_dev&param=ignored",
		nil,
	)
	response := httptest.NewRecorder()

	server.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data == nil || len(body.Data) != 0 {
		t.Fatalf("data = %#v, want an empty object", body.Data)
	}
}

func TestFirmwareDeviceConfigurationRejectsMismatchedProduct(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	request := httptest.NewRequest(
		http.MethodGet,
		"/external/device/configurations?product_id=wrong&device_id=robot_dev",
		nil,
	)
	response := httptest.NewRecorder()

	server.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestFirmwareDeviceConfigurationForwardsOnlyValidatedManagedResources(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/external/device/configurations" || r.URL.Query().Get("product_id") != "product_dev" ||
			r.URL.Query().Get("device_id") != "robot_dev" || r.URL.Query().Get("param") != "firmware-param" {
			t.Fatalf("upstream request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
  "data": {
    "wakeup_word": {
      "text": "你好悟空",
      "sensitivity": "medium",
      "source": "device",
      "updated_at": "2026-08-13T10:00:00.000Z",
      "resources": [{
        "name": "wake_word.bin",
        "url": "https://oss.example/wake_word.bin?Expires=1&Signature=sensitive",
        "size": 1048576,
        "md5": "0123456789abcdef0123456789abcdef"
      }]
    },
	"greeting": {
	  "url": "https://cdn.listenai.com/greeting.mp3?Expires=1&Signature=sensitive",
	  "size": 6048,
	  "md5": "fedcba9876543210fedcba9876543210"
	},
    "prompt_tone": {
      "url": "https://listenai-resources.oss-cn-beijing.aliyuncs.com/prompt_tone.bin?Expires=1&Signature=sensitive",
      "size": 338944,
      "md5": "11111111111111111111111111111111"
    },
    "emoji": {"url": "https://oss.example/emoji.bin"},
    "application": {"url": "https://oss.example/application.bin"}
  }
}`))
	}))
	defer upstream.Close()

	cfg := testConfig()
	cfg.WakeWordResourceBaseURL = upstream.URL
	cfg.WakeWordResourceTimeout = time.Second
	server := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodGet, "/external/device/configurations?product_id=product_dev&device_id=robot_dev&param=firmware-param", nil)
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data) != 3 || len(body.Data["wakeup_word"]) == 0 || len(body.Data["greeting"]) == 0 ||
		len(body.Data["prompt_tone"]) == 0 {
		t.Fatalf("data = %#v, want wakeup_word, greeting, and prompt_tone", body.Data)
	}
	if len(body.Data["emoji"]) != 0 || len(body.Data["application"]) != 0 {
		t.Fatalf("unmanaged resource leaked into response: %#v", body.Data)
	}
	if !bytes.Contains(body.Data["wakeup_word"], []byte(`"updated_at":"2026-08-13T10:00:00.000Z"`)) ||
		!bytes.Contains(body.Data["wakeup_word"], []byte(`"source":"device"`)) {
		t.Fatalf("safe wake word metadata missing: %s", body.Data["wakeup_word"])
	}
}

func TestFirmwareDeviceConfigurationPrefersPlatformPromptTone(t *testing.T) {
	listenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"wakeup_word":{"text":"你好悟空","source":"device","updated_at":"2026-08-13T10:00:00Z","resources":[{"name":"wake_word.bin","url":"https://cdn.listenai.com/wake.bin","size":1048576,"md5":"0123456789abcdef0123456789abcdef"}]},"prompt_tone":{"url":"https://cdn.listenai.com/vendor-tone.bin","size":338944,"md5":"11111111111111111111111111111111"}}}`))
	}))
	defer listenAI.Close()
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/gateway/v1/devices/device_dev/config" {
			t.Fatalf("consumer path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"device_id":"device_dev","revision":42,"prompt_tone":{"url":"https://lifelike-assets.oss-cn-beijing.aliyuncs.com/prompt-tone/platform.bin?Expires=1&Signature=sensitive","size":401408,"md5":"22222222222222222222222222222222","bundle_id":"prompt-tone-42","prompt_catalog_version":"ls26-zh-cn-v1"}}`))
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.WakeWordResourceBaseURL = listenAI.URL
	cfg.WakeWordResourceTimeout = time.Second
	cfg.ConsumerServiceURL = consumer.URL
	server := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodGet, "/external/device/configurations?product_id=product_dev&device_id=robot_dev&param=firmware-param", nil)
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	prompt := body.Data["prompt_tone"]
	if !bytes.Contains(prompt, []byte("platform.bin")) || !bytes.Contains(prompt, []byte("22222222222222222222222222222222")) || bytes.Contains(prompt, []byte("vendor-tone.bin")) {
		t.Fatalf("platform prompt tone was not preferred: %s", prompt)
	}
	if len(body.Data["greeting"]) != 0 {
		t.Fatalf("legacy greeting must be removed when platform prompt tone exists: %s", body.Data["greeting"])
	}
}

func TestFirmwareDeviceConfigurationPrefersPlatformWakeWordAndSkipsListenAI(t *testing.T) {
	var listenAICalls atomic.Int32
	listenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		listenAICalls.Add(1)
		http.Error(w, "must not be called", http.StatusInternalServerError)
	}))
	defer listenAI.Close()
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/gateway/v1/devices/device_dev/config" {
			t.Fatalf("consumer path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"device_id":"device_dev","revision":42,"updated_at":"2026-08-20T10:00:00Z","wake_word_artifact":{"artifact_id":"wake_artifact_1","text":"你好悟空","sensitivity":"medium","url":"https://lifelike-assets.oss-cn-beijing.aliyuncs.com/wake-word/platform.bin?Expires=1&Signature=sensitive","size":1048576,"md5":"33333333333333333333333333333333","compatibility_version":"listenai-ls26-v1"}}`))
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.WakeWordResourceBaseURL = listenAI.URL
	cfg.WakeWordResourceTimeout = time.Second
	cfg.ConsumerServiceURL = consumer.URL
	server := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodGet, "/external/device/configurations?product_id=product_dev&device_id=robot_dev&param=firmware-param", nil)
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	if listenAICalls.Load() != 0 {
		t.Fatalf("ListenAI calls = %d, want 0", listenAICalls.Load())
	}
	var body struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	wakeWord := body.Data["wakeup_word"]
	if !bytes.Contains(wakeWord, []byte("platform.bin")) ||
		!bytes.Contains(wakeWord, []byte("33333333333333333333333333333333")) ||
		!bytes.Contains(wakeWord, []byte(`"source":"consumer"`)) {
		t.Fatalf("platform wake word was not returned: %s", wakeWord)
	}
}

func TestFirmwareDeviceConfigurationRejectsMalformedGreetingResource(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"wakeup_word":{"text":"你好悟空","resources":[{"name":"wake_word.bin","url":"https://oss.example/wake.bin","size":1048576,"md5":"0123456789abcdef0123456789abcdef"}]},"greeting":{"url":"https://cdn.listenai.com/greeting.wav","size":6048,"md5":"fedcba9876543210fedcba9876543210"}}}`))
	}))
	defer upstream.Close()
	cfg := testConfig()
	cfg.WakeWordResourceBaseURL = upstream.URL
	cfg.WakeWordResourceTimeout = time.Second
	server := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodGet, "/external/device/configurations?product_id=product_dev&device_id=robot_dev", nil)
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
}

func TestFirmwareDeviceConfigurationRejectsMalformedPromptToneResource(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"wakeup_word":{"text":"你好悟空","resources":[{"name":"wake_word.bin","url":"https://oss.example/wake.bin","size":1048576,"md5":"0123456789abcdef0123456789abcdef"}]},"prompt_tone":{"url":"https://cdn.listenai.com.evil.example/prompt_tone.bin?Signature=sensitive","size":338944,"md5":"11111111111111111111111111111111"}}}`))
	}))
	defer upstream.Close()
	cfg := testConfig()
	cfg.WakeWordResourceBaseURL = upstream.URL
	cfg.WakeWordResourceTimeout = time.Second
	var logs bytes.Buffer
	server := NewServer(cfg, observability.New(&logs, "info"))
	request := httptest.NewRequest(http.MethodGet, "/external/device/configurations?product_id=product_dev&device_id=robot_dev", nil)
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	if strings.Contains(logs.String(), "Signature=sensitive") {
		t.Fatalf("signed URL leaked into logs: %s", logs.String())
	}
}

func TestFirmwareDeviceConfigurationDoesNotSupplementGreetingWhenPromptToneExists(t *testing.T) {
	var requests []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Query().Get("param"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("param") != "" {
			_, _ = w.Write([]byte(`{"data":{"wakeup_word":{"text":"你好悟空","resources":[{"name":"wake_word.bin","url":"https://oss.example/wake.bin?variant=firmware","size":1048576,"md5":"0123456789abcdef0123456789abcdef"}]},"prompt_tone":{"url":"https://listenai-resources.oss-cn-beijing.aliyuncs.com/prompt_tone.bin","size":338944,"md5":"11111111111111111111111111111111"}}}`))
			return
		}
		t.Fatal("parameterless greeting fallback must not be requested when prompt_tone exists")
	}))
	defer upstream.Close()

	cfg := testConfig()
	cfg.WakeWordResourceBaseURL = upstream.URL
	cfg.WakeWordResourceTimeout = time.Second
	server := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodGet, "/external/device/configurations?product_id=product_dev&device_id=robot_dev&param=firmware-param", nil)
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	if len(requests) != 1 || requests[0] != "firmware-param" {
		t.Fatalf("upstream params = %#v, want [firmware-param]", requests)
	}
	var body struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data["greeting"]) != 0 || len(body.Data["prompt_tone"]) == 0 {
		t.Fatalf("response should contain prompt_tone without greeting: %s", response.Body.String())
	}
	if !bytes.Contains(body.Data["wakeup_word"], []byte("variant=firmware")) {
		t.Fatalf("param-selected wake word was replaced: %s", body.Data["wakeup_word"])
	}
}

func TestFirmwareDeviceConfigurationSupplementsGreetingWithoutPromptTone(t *testing.T) {
	var requests []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Query().Get("param"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("param") != "" {
			_, _ = w.Write([]byte(`{"data":{"wakeup_word":{"text":"你好悟空","resources":[{"name":"wake_word.bin","url":"https://oss.example/wake.bin?variant=firmware","size":1048576,"md5":"0123456789abcdef0123456789abcdef"}]}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"wakeup_word":{"text":"你好悟空","resources":[{"name":"wake_word.bin","url":"https://oss.example/wake.bin?variant=default","size":1048576,"md5":"0123456789abcdef0123456789abcdef"}]},"greeting":{"url":"https://cdn.listenai.com/greeting.mp3","size":6048,"md5":"fedcba9876543210fedcba9876543210"}}}`))
	}))
	defer upstream.Close()

	cfg := testConfig()
	cfg.WakeWordResourceBaseURL = upstream.URL
	cfg.WakeWordResourceTimeout = time.Second
	server := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodGet, "/external/device/configurations?product_id=product_dev&device_id=robot_dev&param=firmware-param", nil)
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	if len(requests) != 2 || requests[0] != "firmware-param" || requests[1] != "" {
		t.Fatalf("upstream params = %#v, want [firmware-param, empty]", requests)
	}
	var body struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data["greeting"]) == 0 || len(body.Data["prompt_tone"]) != 0 {
		t.Fatalf("response should contain the legacy greeting fallback only: %s", response.Body.String())
	}
	if !bytes.Contains(body.Data["wakeup_word"], []byte("variant=firmware")) {
		t.Fatalf("param-selected wake word was replaced: %s", body.Data["wakeup_word"])
	}
}

func TestFirmwarePromptToneValidation(t *testing.T) {
	valid := firmwarePromptTone{
		URL:  "https://listenai-resources.oss-cn-beijing.aliyuncs.com/prompt_tone.bin",
		Size: 338944,
		MD5:  "11111111111111111111111111111111",
	}
	if err := validateFirmwarePromptTone(valid); err != nil {
		t.Fatalf("valid prompt tone rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*firmwarePromptTone)
	}{
		{name: "oversized", mutate: func(resource *firmwarePromptTone) { resource.Size = maxPromptToneResourceBytes + 1 }},
		{name: "invalid md5", mutate: func(resource *firmwarePromptTone) { resource.MD5 = "bad" }},
		{name: "non http", mutate: func(resource *firmwarePromptTone) { resource.URL = "ftp://cdn.listenai.com/prompt_tone.bin" }},
		{name: "userinfo", mutate: func(resource *firmwarePromptTone) { resource.URL = "https://user@cdn.listenai.com/prompt_tone.bin" }},
		{name: "fake suffix", mutate: func(resource *firmwarePromptTone) {
			resource.URL = "https://cdn.listenai.com.evil.example/prompt_tone.bin"
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resource := valid
			test.mutate(&resource)
			if err := validateFirmwarePromptTone(resource); err == nil {
				t.Fatal("invalid prompt tone accepted")
			}
		})
	}
}

func TestPlatformFirmwareWakeWordValidation(t *testing.T) {
	valid := firmwareWakeWord{
		Text: "你好悟空", Sensitivity: "medium", Source: "consumer",
		Resources: []firmwareWakeWordResource{{
			Name: "wake_word.bin", URL: "https://lifelike-assets.oss-cn-beijing.aliyuncs.com/wake-word/platform.bin",
			Size: 1048576, MD5: "33333333333333333333333333333333",
		}},
	}
	if err := validatePlatformFirmwareWakeWord(valid); err != nil {
		t.Fatalf("valid platform wake word rejected: %v", err)
	}
	tests := []struct {
		name   string
		mutate func(*firmwareWakeWord)
	}{
		{name: "untrusted host", mutate: func(resource *firmwareWakeWord) {
			resource.Resources[0].URL = "https://aliyuncs.com.evil.example/wake_word.bin"
		}},
		{name: "wrong extension", mutate: func(resource *firmwareWakeWord) {
			resource.Resources[0].URL = "https://bucket.aliyuncs.com/wake_word.zip"
		}},
		{name: "oversized", mutate: func(resource *firmwareWakeWord) {
			resource.Resources[0].Size = maxWakeWordResourceBytes + 1
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resource := valid
			resource.Resources = append([]firmwareWakeWordResource(nil), valid.Resources...)
			test.mutate(&resource)
			if err := validatePlatformFirmwareWakeWord(resource); err == nil {
				t.Fatal("invalid platform wake word accepted")
			}
		})
	}
}

func TestFirmwareGreetingRejectsUntrustedHost(t *testing.T) {
	greeting := firmwareGreeting{
		URL:  "https://cdn.listenai.com.evil.example/greeting.mp3",
		Size: 6048,
		MD5:  "fedcba9876543210fedcba9876543210",
	}
	if err := validateFirmwareGreeting(greeting); err == nil {
		t.Fatal("greeting from untrusted host accepted")
	}
}

func TestFirmwareResourceHostAllowlist(t *testing.T) {
	for _, host := range []string{"listenai.com", "cdn.listenai.com", "aliyuncs.com", "bucket.oss-cn-hangzhou.aliyuncs.com"} {
		if !firmwareResourceHostAllowed(host) {
			t.Errorf("trusted host %q rejected", host)
		}
	}
	for _, host := range []string{"", "listenai.com.evil.example", "notlistenai.com", "aliyuncs.com.evil.example", "notaliyuncs.com"} {
		if firmwareResourceHostAllowed(host) {
			t.Errorf("untrusted host %q accepted", host)
		}
	}
}

func TestFirmwareDeviceConfigurationRejectsMalformedWakeWordResource(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"wakeup_word":{"text":"你好悟空","resources":[{"name":"wake_word.bin","url":"https://oss.example/wake.bin?Signature=sensitive","size":1048576,"md5":"bad"}]}}}`))
	}))
	defer upstream.Close()
	cfg := testConfig()
	cfg.WakeWordResourceBaseURL = upstream.URL
	cfg.WakeWordResourceTimeout = time.Second
	var logs bytes.Buffer
	server := NewServer(cfg, observability.New(&logs, "info"))
	request := httptest.NewRequest(http.MethodGet, "/external/device/configurations?product_id=product_dev&device_id=robot_dev", nil)
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	if strings.Contains(logs.String(), "Signature=sensitive") {
		t.Fatalf("signed URL leaked into logs: %s", logs.String())
	}
}
