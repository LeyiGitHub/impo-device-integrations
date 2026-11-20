package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"device-gateway/internal/deviceregistry"
	"device-gateway/internal/robot"
)

const (
	maxFirmwareConfigurationParamBytes    = 16 << 10
	maxFirmwareConfigurationResponseBytes = 256 << 10
	maxWakeWordResourceBytes              = 1536 << 10
	maxGreetingResourceBytes              = 32 << 10
	maxPromptToneResourceBytes            = 1 << 20
	maxFirmwareResourceURLBytes           = 511
)

// handleFirmwarePackageCheck implements the ListenAI /v1/ota/packages wire
// contract without delegating custom firmware rollout decisions to the vendor
// cloud. Device Gateway currently owns no firmware package catalog, so a valid
// request deliberately receives an empty object, which existing ARCS firmware
// interprets as "no update available".
func (s *Server) handleFirmwarePackageCheck(w http.ResponseWriter, r *http.Request) {
	if s.routeManagedOTA(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}

	productID := strings.TrimSpace(r.Header.Get("X-ProductID"))
	robotDeviceID := strings.TrimSpace(r.Header.Get("X-DeviceID"))
	curtimeText := strings.TrimSpace(r.Header.Get("X-CurTime"))
	checksum := strings.TrimSpace(r.Header.Get("X-CheckSum"))
	registeredDeviceIDAuth := s.allowInsecureRegisteredDeviceAuth()
	if robotDeviceID == "" || curtimeText == "" ||
		(!registeredDeviceIDAuth && (productID == "" || checksum == "")) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_ota_headers"})
		return
	}

	curtime, err := strconv.ParseInt(curtimeText, 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_curtime"})
		return
	}
	binding, err := s.resolveBinding(r.Context(), robotDeviceID)
	if err != nil {
		s.writeFirmwareBindingError(w, err)
		return
	}
	// SQL collation can resolve case/accent aliases to a managed canonical ID.
	// Such aliases must never enter the legacy resource/authentication path.
	if s.isManagedOTA(binding.DeviceID) || s.isManagedOTA(binding.RobotDeviceID) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "ota_credential_required", "execution_enabled": false})
		return
	}
	authProductID, _ := s.authProductID(binding)
	if robotDeviceID != binding.RobotDeviceID || (!registeredDeviceIDAuth && productID != authProductID) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_device_binding"})
		return
	}
	if !robot.CurtimeWithinWindow(curtime, time.Now().UTC(), s.config.CurtimeSkew) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_curtime"})
		return
	}
	if !registeredDeviceIDAuth && !bindingChecksumValid(binding, robotDeviceID, curtime, checksum) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_checksum"})
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	s.log(r.Context(), "device_gateway.firmware_ota.checked", "", map[string]any{
		"tenant_id": binding.TenantID, "product_id": binding.ProductID,
		"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
		"credential_mode": func() string {
			if registeredDeviceIDAuth {
				return "registered_device_id"
			}
			return "robot_secret"
		}(),
		"update_available": false,
	})
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleFirmwareDeviceConfiguration preserves the vendor resource-configuration
// response shape while allowing only validated wake_word.bin, prompt_tone.bin,
// and legacy greeting.mp3 overrides. App, emoji, and all unknown provider
// fields are intentionally dropped.
func (s *Server) handleFirmwareDeviceConfiguration(w http.ResponseWriter, r *http.Request) {
	if s.routeManagedOTA(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}

	productID := strings.TrimSpace(r.URL.Query().Get("product_id"))
	robotDeviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
	if productID == "" || robotDeviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_device_query"})
		return
	}

	binding, err := s.resolveBinding(r.Context(), robotDeviceID)
	if err != nil {
		s.writeFirmwareBindingError(w, err)
		return
	}
	if s.isManagedOTA(binding.DeviceID) || s.isManagedOTA(binding.RobotDeviceID) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "ota_credential_required", "execution_enabled": false})
		return
	}
	authProductID, _ := s.authProductID(binding)
	if productID != authProductID || robotDeviceID != binding.RobotDeviceID {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_device_binding"})
		return
	}
	param := strings.TrimSpace(r.URL.Query().Get("param"))
	if len(param) > maxFirmwareConfigurationParamBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "configuration_param_too_large"})
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	runtimeConfig, runtimeFound, runtimeErr := s.fetchConsumerRuntimeConfig(r.Context(), binding.DeviceID)
	if runtimeErr != nil {
		s.log(r.Context(), "device_gateway.firmware_resources.consumer_failed", "", map[string]any{
			"tenant_id": binding.TenantID, "product_id": binding.ProductID,
			"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
			"error": runtimeErr.Error(),
		})
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "consumer_resource_config_unavailable"})
		return
	}
	var resources firmwareDeviceResources
	found := false
	resourceSource := "listenai"
	if runtimeFound && runtimeConfig.WakeWordArtifact != nil {
		platformWakeWord := firmwareWakeWord{
			Text:        strings.TrimSpace(runtimeConfig.WakeWordArtifact.Text),
			Sensitivity: strings.TrimSpace(runtimeConfig.WakeWordArtifact.Sensitivity),
			Source:      "consumer", UpdatedAt: strings.TrimSpace(runtimeConfig.UpdatedAt),
			Resources: []firmwareWakeWordResource{{
				Name: "wake_word.bin", URL: strings.TrimSpace(runtimeConfig.WakeWordArtifact.URL),
				Size: runtimeConfig.WakeWordArtifact.Size,
				MD5:  strings.ToLower(strings.TrimSpace(runtimeConfig.WakeWordArtifact.MD5)),
			}},
		}
		if err := validatePlatformFirmwareWakeWord(platformWakeWord); err != nil {
			s.log(r.Context(), "device_gateway.firmware_resources.consumer_invalid", "", map[string]any{
				"tenant_id": binding.TenantID, "product_id": binding.ProductID,
				"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
				"artifact_id": runtimeConfig.WakeWordArtifact.ArtifactID, "error": err.Error(),
			})
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "invalid_wake_word_artifact"})
			return
		}
		resources.WakeWord = platformWakeWord
		found = true
		resourceSource = "consumer"
	} else {
		if strings.TrimSpace(s.config.WakeWordResourceBaseURL) == "" || s.wakeWordResourceClient == nil {
			s.log(r.Context(), "device_gateway.firmware_resources.checked", "", map[string]any{
				"tenant_id": binding.TenantID, "product_id": binding.ProductID,
				"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
				"managed_resources": 0, "source": "disabled",
			})
			writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{}})
			return
		}
		resources, found, err = s.fetchListenAIDeviceResources(r, authProductID, binding.RobotDeviceID, param)
		if err != nil {
			s.log(r.Context(), "device_gateway.firmware_resources.upstream_failed", "", map[string]any{
				"tenant_id": binding.TenantID, "product_id": binding.ProductID,
				"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
				"error": err.Error(),
			})
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "wake_word_resource_unavailable"})
			return
		}
	}
	if !found {
		s.log(r.Context(), "device_gateway.firmware_resources.checked", "", map[string]any{
			"tenant_id": binding.TenantID, "product_id": binding.ProductID,
			"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
			"managed_resources": 0, "source": resourceSource,
		})
		writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{}})
		return
	}
	if runtimeFound && runtimeConfig.PromptTone != nil {
		platformPromptTone := firmwarePromptTone{
			URL: strings.TrimSpace(runtimeConfig.PromptTone.URL), Size: runtimeConfig.PromptTone.Size,
			MD5: strings.ToLower(strings.TrimSpace(runtimeConfig.PromptTone.MD5)),
		}
		if err := validateFirmwarePromptTone(platformPromptTone); err != nil {
			s.log(r.Context(), "device_gateway.firmware_resources.consumer_invalid", "", map[string]any{
				"tenant_id": binding.TenantID, "product_id": binding.ProductID,
				"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
				"bundle_id": runtimeConfig.PromptTone.BundleID, "error": err.Error(),
			})
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "invalid_prompt_tone_resource"})
			return
		}
		resources.PromptTone = &platformPromptTone
		resources.Greeting = nil
		if resourceSource == "listenai" {
			resourceSource = "listenai+consumer"
		} else {
			resourceSource = "consumer"
		}
	}
	managedResources := 1
	responseData := map[string]any{"wakeup_word": resources.WakeWord}
	if resources.Greeting != nil {
		managedResources++
		responseData["greeting"] = resources.Greeting
	}
	if resources.PromptTone != nil {
		managedResources++
		responseData["prompt_tone"] = resources.PromptTone
	}
	promptToneSize := int64(0)
	promptToneMD5 := ""
	if resources.PromptTone != nil {
		promptToneSize = resources.PromptTone.Size
		promptToneMD5 = resources.PromptTone.MD5
	}
	s.log(r.Context(), "device_gateway.firmware_resources.checked", "", map[string]any{
		"tenant_id": binding.TenantID, "product_id": binding.ProductID,
		"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
		"managed_resources": managedResources, "source": resourceSource, "wake_word_text": resources.WakeWord.Text,
		"wake_word_size": resources.WakeWord.Resources[0].Size, "wake_word_md5": resources.WakeWord.Resources[0].MD5,
		"greeting_available":    resources.Greeting != nil,
		"prompt_tone_available": resources.PromptTone != nil,
		"prompt_tone_size":      promptToneSize, "prompt_tone_md5": promptToneMD5,
	})
	writeJSON(w, http.StatusOK, map[string]any{"data": responseData})
}

type firmwareWakeWordResource struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Size int64  `json:"size"`
	MD5  string `json:"md5"`
}

type firmwareWakeWord struct {
	Text        string                     `json:"text"`
	Sensitivity string                     `json:"sensitivity,omitempty"`
	Source      string                     `json:"source,omitempty"`
	UpdatedAt   string                     `json:"updated_at,omitempty"`
	Resources   []firmwareWakeWordResource `json:"resources"`
}

type firmwareGreeting struct {
	URL  string `json:"url"`
	Size int64  `json:"size"`
	MD5  string `json:"md5"`
}

type firmwarePromptTone struct {
	URL  string `json:"url"`
	Size int64  `json:"size"`
	MD5  string `json:"md5"`
}

type firmwareDeviceResources struct {
	WakeWord   firmwareWakeWord
	Greeting   *firmwareGreeting
	PromptTone *firmwarePromptTone
}

func (s *Server) fetchListenAIDeviceResources(r *http.Request, productID, robotDeviceID, param string) (firmwareDeviceResources, bool, error) {
	endpoint, err := url.Parse(strings.TrimRight(s.config.WakeWordResourceBaseURL, "/") + "/external/device/configurations")
	if err != nil {
		return firmwareDeviceResources{}, false, fmt.Errorf("parse device resource base URL: %w", err)
	}
	query := endpoint.Query()
	query.Set("product_id", productID)
	query.Set("device_id", robotDeviceID)
	if param != "" {
		query.Set("param", param)
	}
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return firmwareDeviceResources{}, false, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := s.wakeWordResourceClient.Do(request)
	if err != nil {
		// Do not propagate url.Error because it contains the complete query,
		// including the device-provided firmware param.
		return firmwareDeviceResources{}, false, errors.New("request ListenAI device configuration failed")
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxFirmwareConfigurationResponseBytes+1))
	if err != nil {
		return firmwareDeviceResources{}, false, fmt.Errorf("read ListenAI device configuration: %w", err)
	}
	if len(payload) > maxFirmwareConfigurationResponseBytes {
		return firmwareDeviceResources{}, false, errors.New("ListenAI device configuration response is too large")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return firmwareDeviceResources{}, false, fmt.Errorf("ListenAI device configuration returned status %d", response.StatusCode)
	}
	var provider struct {
		Data struct {
			WakeWord   json.RawMessage `json:"wakeup_word"`
			Greeting   json.RawMessage `json:"greeting"`
			PromptTone json.RawMessage `json:"prompt_tone"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &provider); err != nil {
		return firmwareDeviceResources{}, false, fmt.Errorf("decode ListenAI device configuration: %w", err)
	}
	if len(provider.Data.WakeWord) == 0 || string(provider.Data.WakeWord) == "null" {
		return firmwareDeviceResources{}, false, nil
	}
	var wakeWord firmwareWakeWord
	if err := json.Unmarshal(provider.Data.WakeWord, &wakeWord); err != nil {
		return firmwareDeviceResources{}, false, fmt.Errorf("decode ListenAI wake word resource: %w", err)
	}
	wakeWord.Text = strings.TrimSpace(wakeWord.Text)
	if err := validateFirmwareWakeWord(wakeWord); err != nil {
		return firmwareDeviceResources{}, false, err
	}
	resources := firmwareDeviceResources{WakeWord: wakeWord}
	if len(provider.Data.Greeting) != 0 && string(provider.Data.Greeting) != "null" {
		var greeting firmwareGreeting
		if err := json.Unmarshal(provider.Data.Greeting, &greeting); err != nil {
			return firmwareDeviceResources{}, false, fmt.Errorf("decode ListenAI greeting resource: %w", err)
		}
		if err := validateFirmwareGreeting(greeting); err != nil {
			return firmwareDeviceResources{}, false, err
		}
		resources.Greeting = &greeting
	}
	if len(provider.Data.PromptTone) != 0 && string(provider.Data.PromptTone) != "null" {
		var promptTone firmwarePromptTone
		if err := json.Unmarshal(provider.Data.PromptTone, &promptTone); err != nil {
			return firmwareDeviceResources{}, false, fmt.Errorf("decode ListenAI prompt tone resource: %w", err)
		}
		if err := validateFirmwarePromptTone(promptTone); err != nil {
			return firmwareDeviceResources{}, false, err
		}
		resources.PromptTone = &promptTone
	}
	if resources.Greeting == nil && resources.PromptTone == nil && param != "" {
		// ListenAI currently omits greeting when firmware param is present, while
		// the same device configuration without param contains the response MP3.
		// Preserve this legacy fallback only when the official prompt_tone bundle
		// is absent. A prompt-tone bundle contains all configured responses and
		// must not be collapsed into a single greeting override.
		fallback, fallbackFound, fallbackErr := s.fetchListenAIDeviceResources(r, productID, robotDeviceID, "")
		if fallbackErr != nil {
			return firmwareDeviceResources{}, false, fmt.Errorf("fetch ListenAI greeting fallback: %w", fallbackErr)
		}
		if fallbackFound && fallback.Greeting != nil {
			if !sameFirmwareWakeWord(resources.WakeWord, fallback.WakeWord) {
				return firmwareDeviceResources{}, false, errors.New("ListenAI wake word changed while fetching greeting fallback")
			}
			resources.Greeting = fallback.Greeting
		}
	}
	return resources, true, nil
}

func sameFirmwareWakeWord(left, right firmwareWakeWord) bool {
	if left.Text != right.Text || len(left.Resources) != 1 || len(right.Resources) != 1 {
		return false
	}
	return left.Resources[0].Name == right.Resources[0].Name &&
		left.Resources[0].Size == right.Resources[0].Size &&
		strings.EqualFold(left.Resources[0].MD5, right.Resources[0].MD5)
}

func validateFirmwareWakeWord(wakeWord firmwareWakeWord) error {
	if wakeWord.Text == "" || utf8.RuneCountInString(wakeWord.Text) > 12 {
		return errors.New("ListenAI wake word text is invalid")
	}
	if len(wakeWord.Resources) != 1 {
		return errors.New("ListenAI wake word must contain exactly one resource")
	}
	resource := wakeWord.Resources[0]
	if resource.Name != "wake_word.bin" {
		return errors.New("ListenAI wake word resource name is invalid")
	}
	if resource.Size <= 0 || resource.Size > maxWakeWordResourceBytes {
		return errors.New("ListenAI wake word resource size exceeds the firmware partition")
	}
	if len(resource.MD5) != 32 || !isHex(resource.MD5) {
		return errors.New("ListenAI wake word resource MD5 is invalid")
	}
	if len(resource.URL) == 0 || len(resource.URL) > maxFirmwareResourceURLBytes {
		return errors.New("ListenAI wake word resource URL length is invalid")
	}
	parsed, err := url.Parse(resource.URL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return errors.New("ListenAI wake word resource URL is invalid")
	}
	return nil
}

func validatePlatformFirmwareWakeWord(wakeWord firmwareWakeWord) error {
	if err := validateFirmwareWakeWord(wakeWord); err != nil {
		return err
	}
	parsed, ok := parseTrustedFirmwareResourceURL(wakeWord.Resources[0].URL)
	if !ok || !strings.EqualFold(path.Ext(parsed.Path), ".bin") {
		return errors.New("platform wake word resource URL is invalid")
	}
	return nil
}

func validateFirmwareGreeting(greeting firmwareGreeting) error {
	if greeting.Size <= 0 || greeting.Size > maxGreetingResourceBytes {
		return errors.New("ListenAI greeting resource size exceeds the firmware partition")
	}
	if len(greeting.MD5) != 32 || !isHex(greeting.MD5) {
		return errors.New("ListenAI greeting resource MD5 is invalid")
	}
	if len(greeting.URL) == 0 || len(greeting.URL) > maxFirmwareResourceURLBytes {
		return errors.New("ListenAI greeting resource URL length is invalid")
	}
	parsed, ok := parseTrustedFirmwareResourceURL(greeting.URL)
	if !ok || !strings.EqualFold(path.Ext(parsed.Path), ".mp3") {
		return errors.New("ListenAI greeting resource URL is invalid")
	}
	return nil
}

func validateFirmwarePromptTone(promptTone firmwarePromptTone) error {
	if promptTone.Size <= 0 || promptTone.Size > maxPromptToneResourceBytes {
		return errors.New("ListenAI prompt tone resource size exceeds the firmware partition")
	}
	if len(promptTone.MD5) != 32 || !isHex(promptTone.MD5) {
		return errors.New("ListenAI prompt tone resource MD5 is invalid")
	}
	if len(promptTone.URL) == 0 || len(promptTone.URL) > maxFirmwareResourceURLBytes {
		return errors.New("ListenAI prompt tone resource URL length is invalid")
	}
	if _, ok := parseTrustedFirmwareResourceURL(promptTone.URL); !ok {
		return errors.New("ListenAI prompt tone resource URL is invalid")
	}
	return nil
}

func parseTrustedFirmwareResourceURL(rawURL string) (*url.URL, bool) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.User != nil || parsed.Host == "" ||
		(!strings.EqualFold(parsed.Scheme, "https") && !strings.EqualFold(parsed.Scheme, "http")) ||
		!firmwareResourceHostAllowed(parsed.Hostname()) {
		return nil, false
	}
	return parsed, true
}

func firmwareResourceHostAllowed(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, suffix := range []string{"listenai.com", "aliyuncs.com"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func isHex(value string) bool {
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') && (character < 'A' || character > 'F') {
			return false
		}
	}
	return true
}

func (s *Server) writeFirmwareBindingError(w http.ResponseWriter, err error) {
	if errors.Is(err, deviceregistry.ErrNotFound) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_device_binding"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "device_registry_unavailable"})
}
