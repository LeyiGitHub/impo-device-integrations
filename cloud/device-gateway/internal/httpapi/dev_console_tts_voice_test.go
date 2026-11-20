package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	speechsynthesisv1 "device-gateway/api/gen/speechsynthesis/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type devConsoleTTSVoiceRequestObservation struct {
	Refresh  bool
	Workload []string
}

type devConsoleTTSVoiceSynthesis struct {
	speechsynthesisv1.UnimplementedSpeechSynthesisServiceServer
	requests chan devConsoleTTSVoiceRequestObservation
}

func (s devConsoleTTSVoiceSynthesis) ListVoices(ctx context.Context, request *speechsynthesisv1.ListVoicesRequest) (*speechsynthesisv1.ListVoicesResponse, error) {
	s.requests <- devConsoleTTSVoiceRequestObservation{
		Refresh: request.GetRefresh(), Workload: metadata.ValueFromIncomingContext(ctx, phase6RuntimeWorkloadMetadataKey),
	}
	return &speechsynthesisv1.ListVoicesResponse{
		Voices: []*speechsynthesisv1.Voice{
			{Id: "voice-a", Name: "音色 A", Language: "zh-CN", Gender: "female", Available: true},
			// A blank unavailable reason preserves compatibility with older Agent
			// catalogs that did not publish the explicit available field.
			{Id: "voice-b", Name: "音色 B", Language: "zh-CN"},
			{Id: "voice-c", Name: "音色 C", Language: "zh-CN", UnavailableReason: "resource unavailable"},
		},
		Provider: "test", Source: "speech-synthesis", Total: 3,
		ProviderCatalogTotal: 3, DefaultVoiceId: "voice-a",
	}, nil
}

func TestDevConsoleTTSVoiceCatalogAndSessionOverride(t *testing.T) {
	gateway, httpServer, requests := newDevConsoleTTSVoiceTestServer(t)
	firstCookie := issueDevConsoleTestCookie(t, httpServer.URL)
	firstToken := devConsoleTestTokenPayload(t, gateway, firstCookie)
	// Issue both credentials before either synthetic WebSocket Session becomes
	// active. Production now prevents a second active device-001 tab, while this
	// focused test still verifies that selectors cannot leak a Session override
	// if legacy/hand-built sessions coexist.
	sharedCookie := issueDevConsoleTestCookie(t, httpServer.URL)
	sharedToken := devConsoleTestTokenPayload(t, gateway, sharedCookie)
	session := &Session{
		Context: context.Background(), ID: "dev-console-live", TraceID: "trace-dev-console",
		TenantID: gateway.devConsoleBinding().TenantID, ProductID: devConsoleProductID,
		DeviceID: devConsoleDeviceID, RobotDeviceID: devConsoleDeviceID,
		devConsoleSessionID: firstToken.TokenID, ConnectedAt: time.Now().UTC(), server: gateway,
	}
	gateway.sessionsMu.Lock()
	gateway.sessions[session.ID] = session
	gateway.sessionsMu.Unlock()
	// The first tab keeps its JS-visible selector and must continue to address
	// only its own WebSocket Session while the newer cookie still supplies
	// trusted identity.
	otherTab := &Session{
		Context: context.Background(), ID: "dev-console-other-tab", TraceID: "trace-other-tab",
		TenantID: session.TenantID, ProductID: session.ProductID, DeviceID: session.DeviceID,
		RobotDeviceID: session.RobotDeviceID, devConsoleSessionID: sharedToken.TokenID,
		ConnectedAt: session.ConnectedAt.Add(time.Minute), server: gateway,
	}
	gateway.sessionsMu.Lock()
	gateway.sessions[otherTab.ID] = otherTab
	gateway.sessionsMu.Unlock()

	request, err := http.NewRequest(http.MethodGet, httpServer.URL+devConsoleTTSVoicesPath+"?refresh=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	request.Header.Set(devConsoleSessionHeader, firstToken.TokenID)
	request.AddCookie(firstCookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var catalog devConsoleTTSVoiceCatalog
	if err := json.NewDecoder(response.Body).Decode(&catalog); err != nil {
		response.Body.Close()
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK || len(catalog.Voices) != 3 || catalog.DefaultVoiceID != "voice-a" ||
		catalog.SelectedVoiceID != "" || !catalog.SelectedVoiceAvailable || catalog.SelectionMode != "device_config" || !catalog.Voices[1].Available {
		t.Fatalf("catalog status=%d payload=%+v", response.StatusCode, catalog)
	}
	observed := <-requests
	if !observed.Refresh || len(observed.Workload) != 1 || observed.Workload[0] != "device-gateway" {
		t.Fatalf("Speech Synthesis TTS catalog request=%+v", observed)
	}

	updated := putDevConsoleTTSVoice(t, httpServer.URL, firstCookie, firstToken.TokenID, `{"voice_id":"voice-b"}`)
	if updated.status != http.StatusOK || updated.payload.VoiceID != "voice-b" ||
		updated.payload.SelectionMode != "session_override" || updated.payload.EffectiveScope != "gateway_session" {
		t.Fatalf("update result=%+v", updated)
	}
	<-requests
	if got := session.agentTurnAttributes(context.Background())["tts_voice_id"]; got != "voice-b" {
		t.Fatalf("turn TTS voice=%q, want voice-b", got)
	}
	for _, body := range []string{`{"voice_id":"voice-c"}`, `{"voice_id":"not-published"}`} {
		result := putDevConsoleTTSVoice(t, httpServer.URL, firstCookie, firstToken.TokenID, body)
		if result.status != http.StatusBadRequest || result.errorCode != "invalid_tts_voice" {
			t.Fatalf("invalid update body=%s result=%+v", body, result)
		}
		<-requests
	}
	if got := session.devConsoleTTSVoice(); got != "voice-b" {
		t.Fatalf("invalid selection changed session voice to %q", got)
	}
	for _, body := range []string{
		`{}`, `{"voice_id":null}`, `{"unknown":"voice-a"}`, `{"voice_id":"voice-a"} {}`,
		`{"voice_id":"` + strings.Repeat("x", devConsoleTTSVoiceMaxBytes+1) + `"}`,
	} {
		result := putDevConsoleTTSVoice(t, httpServer.URL, firstCookie, firstToken.TokenID, body)
		if result.status != http.StatusBadRequest {
			t.Fatalf("malformed update body=%s result=%+v", body, result)
		}
	}

	session.setDevConsoleTTSVoice("retired-voice")
	staleRequest, err := http.NewRequest(http.MethodGet, httpServer.URL+devConsoleTTSVoicesPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	staleRequest.Header.Set("Origin", httpServer.URL)
	staleRequest.Header.Set(devConsoleSessionHeader, firstToken.TokenID)
	staleRequest.AddCookie(firstCookie)
	staleResponse, err := http.DefaultClient.Do(staleRequest)
	if err != nil {
		t.Fatal(err)
	}
	var staleCatalog devConsoleTTSVoiceCatalog
	if err := json.NewDecoder(staleResponse.Body).Decode(&staleCatalog); err != nil {
		staleResponse.Body.Close()
		t.Fatal(err)
	}
	staleResponse.Body.Close()
	<-requests
	if staleResponse.StatusCode != http.StatusOK || staleCatalog.SelectedVoiceID != "retired-voice" || staleCatalog.SelectedVoiceAvailable {
		t.Fatalf("stale selected voice catalog status=%d payload=%+v", staleResponse.StatusCode, staleCatalog)
	}

	cleared := putDevConsoleTTSVoice(t, httpServer.URL, firstCookie, firstToken.TokenID, `{"voice_id":""}`)
	if cleared.status != http.StatusOK || cleared.payload.VoiceID != "" || cleared.payload.SelectionMode != "device_config" {
		t.Fatalf("clear result=%+v", cleared)
	}
	if got := session.agentTurnAttributes(context.Background())["tts_voice_id"]; got != "" {
		t.Fatalf("cleared turn TTS voice=%q, want platform/default fallback", got)
	}
}

func TestDevConsoleTTSVoiceRequiresSessionAndOnlineDevice(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	response, err := http.Get(httpServer.URL + devConsoleTTSVoicesPath)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unauthenticated status/cache=%d/%q", response.StatusCode, response.Header.Get("Cache-Control"))
	}

	cookie := issueDevConsoleTestCookie(t, httpServer.URL)
	tokenPayload := devConsoleTestTokenPayload(t, gateway, cookie)
	// A physical device that happens to reuse the development device ID must
	// never receive or mutate this browser console's Session override.
	binding := gateway.devConsoleBinding()
	gateway.sessionsMu.Lock()
	gateway.sessions["wrong-product"] = &Session{
		Context: context.Background(), ID: "wrong-product", TenantID: binding.TenantID,
		ProductID: "physical-product", DeviceID: binding.DeviceID, RobotDeviceID: binding.RobotDeviceID,
		devConsoleSessionID: tokenPayload.TokenID, ConnectedAt: time.Now().UTC(), server: gateway,
	}
	gateway.sessionsMu.Unlock()
	request, err := http.NewRequest(http.MethodGet, httpServer.URL+devConsoleTTSVoicesPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	request.Header.Set(devConsoleSessionHeader, tokenPayload.TokenID)
	request.AddCookie(cookie)
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusConflict || !strings.Contains(string(body), `"error":"device_offline"`) {
		t.Fatalf("offline status=%d body=%s", response.StatusCode, body)
	}
}

func TestDevConsoleTTSVoiceReportsSpeechSynthesisUnavailable(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	cookie := issueDevConsoleTestCookie(t, httpServer.URL)
	tokenPayload := devConsoleTestTokenPayload(t, gateway, cookie)
	binding := gateway.devConsoleBinding()
	session := &Session{
		Context: context.Background(), ID: "dev-console-live", TenantID: binding.TenantID,
		ProductID: binding.ProductID, DeviceID: binding.DeviceID, RobotDeviceID: binding.RobotDeviceID,
		devConsoleSessionID: tokenPayload.TokenID, ConnectedAt: time.Now().UTC(), server: gateway,
	}
	gateway.sessionsMu.Lock()
	gateway.sessions[session.ID] = session
	gateway.sessionsMu.Unlock()

	request, err := http.NewRequest(http.MethodGet, httpServer.URL+devConsoleTTSVoicesPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	request.Header.Set(devConsoleSessionHeader, tokenPayload.TokenID)
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusServiceUnavailable ||
		!strings.Contains(string(body), `"error":"speech_synthesis_unavailable"`) {
		t.Fatalf("Speech Synthesis unavailable status=%d body=%s", response.StatusCode, body)
	}
}

type devConsoleTTSVoiceUpdateTestResult struct {
	status    int
	payload   devConsoleTTSVoiceUpdateResponse
	errorCode string
}

func putDevConsoleTTSVoice(
	t *testing.T,
	baseURL string,
	cookie *http.Cookie,
	consoleSessionID string,
	body string,
) devConsoleTTSVoiceUpdateTestResult {
	t.Helper()
	request, err := http.NewRequest(http.MethodPut, baseURL+devConsoleTTSVoicePath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", baseURL)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(devConsoleSessionHeader, consoleSessionID)
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	result := devConsoleTTSVoiceUpdateTestResult{status: response.StatusCode}
	if response.StatusCode == http.StatusOK {
		if err := json.NewDecoder(response.Body).Decode(&result.payload); err != nil {
			t.Fatal(err)
		}
		return result
	}
	var failure struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&failure); err != nil {
		t.Fatal(err)
	}
	result.errorCode = failure.Error
	return result
}

func devConsoleTestTokenPayload(t *testing.T, gateway *Server, cookie *http.Cookie) robot.TokenPayload {
	t.Helper()
	payload, err := robot.VerifyToken(gateway.config.TokenSigningKey, cookie.Value, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func newDevConsoleTTSVoiceTestServer(t *testing.T) (*Server, *httptest.Server, <-chan devConsoleTTSVoiceRequestObservation) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan devConsoleTTSVoiceRequestObservation, 8)
	grpcServer := grpc.NewServer()
	speechsynthesisv1.RegisterSpeechSynthesisServiceServer(grpcServer, devConsoleTTSVoiceSynthesis{requests: requests})
	go func() { _ = grpcServer.Serve(listener) }()
	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.AgentRuntime.WorkloadID = "device-gateway"
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeCutover, SpeechSynthesisAddress: listener.Addr().String(),
		SpeechSynthesisSecurity: config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityInsecure},
		RequestTimeout:          time.Second,
	}
	gateway := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{})
	httpServer := httptest.NewServer(gateway.Routes())
	t.Cleanup(func() {
		httpServer.Close()
		_ = gateway.Close()
		grpcServer.Stop()
		_ = listener.Close()
	})
	return gateway, httpServer, requests
}
