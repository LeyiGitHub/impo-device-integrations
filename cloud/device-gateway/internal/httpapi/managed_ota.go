package httpapi

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var otaIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,96}$`)
var otaNoncePattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

type otaCredential struct {
	DeviceID string `json:"device_id"`
	KeyID    string `json:"key_id"`
	Key      string `json:"key"`
}

func loadOTACredentials(file string) (map[string]otaCredential, error) {
	out := map[string]otaCredential{}
	if file == "" {
		return out, nil
	}
	info, err := os.Stat(file)
	if err != nil {
		return nil, errors.New("OTA material unavailable")
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0007 != 0 || info.Size() > 1<<20 {
		return nil, errors.New("unsafe OTA material")
	}
	body, err := os.ReadFile(file)
	if err != nil {
		return nil, errors.New("OTA material unreadable")
	}
	var list []otaCredential
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&list) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid OTA material")
	}
	for _, c := range list {
		if !otaIDPattern.MatchString(c.DeviceID) || !otaIDPattern.MatchString(c.KeyID) || len(c.Key) != 64 {
			return nil, errors.New("invalid OTA credential")
		}
		if _, err := hex.DecodeString(c.Key); err != nil {
			return nil, errors.New("invalid OTA key encoding")
		}
		if _, exists := out[c.DeviceID]; exists {
			return nil, errors.New("duplicate OTA credential")
		}
		out[c.DeviceID] = c
	}
	return out, nil
}
func (s *Server) isManagedOTA(device string) bool {
	for _, id := range s.config.ManagedOTADeviceIDs {
		if id != "" && strings.EqualFold(strings.TrimSpace(id), strings.TrimSpace(device)) {
			return true
		}
	}
	return false
}
func (s *Server) routeManagedOTA(w http.ResponseWriter, r *http.Request) bool {
	for _, device := range []string{r.Header.Get("X-OTA-Device-ID"), r.Header.Get("X-DeviceID"), r.URL.Query().Get("device_id")} {
		if s.isManagedOTA(device) {
			s.handleManagedOTA(w, r)
			return true
		}
	}
	return false
}
func otaCanonical(r *http.Request, device, keyID, timestamp, nonce string, body []byte) string {
	queryHash := sha256.Sum256([]byte(r.URL.RawQuery))
	bodyHash := sha256.Sum256(body)
	return strings.Join([]string{r.Method, r.URL.Path, hex.EncodeToString(queryHash[:]), device, keyID, timestamp, nonce, hex.EncodeToString(bodyHash[:])}, "\n")
}

// Returns only verified fields. No legacy SID or registered-ID authentication is accepted.
func verifyOTARequest(r *http.Request, c otaCredential, body []byte, now time.Time) (map[string]any, error) {
	device, keyID, stamp, nonce := r.Header.Get("X-OTA-Device-ID"), r.Header.Get("X-OTA-Key-ID"), r.Header.Get("X-OTA-Timestamp"), r.Header.Get("X-OTA-Nonce")
	for _, header := range []string{"X-OTA-Device-ID", "X-OTA-Key-ID", "X-OTA-Timestamp", "X-OTA-Nonce", "X-OTA-Signature"} {
		if len(r.Header.Values(header)) != 1 {
			return nil, errors.New("duplicate_or_missing_ota_header")
		}
	}
	if device != c.DeviceID || keyID != c.KeyID || !otaIDPattern.MatchString(device) || !otaIDPattern.MatchString(keyID) || !otaNoncePattern.MatchString(nonce) {
		return nil, errors.New("invalid_ota_identity")
	}
	n, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != stamp || n < 0 || n < now.Unix()-120 || n > now.Unix()+120 {
		return nil, errors.New("invalid_ota_time")
	}
	if r.URL.RawPath != "" || strings.ContainsAny(r.URL.Path, "%\\") {
		return nil, errors.New("invalid_ota_path")
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, errors.New("invalid_ota_query")
	}
	for _, values := range query {
		if len(values) != 1 {
			return nil, errors.New("duplicate_ota_query")
		}
	}
	for _, other := range []string{query.Get("device_id"), r.Header.Get("X-DeviceID")} {
		if other != "" && other != device {
			return nil, errors.New("ota_device_conflict")
		}
	}
	key, err := hex.DecodeString(c.Key)
	if err != nil || len(key) != 32 {
		return nil, errors.New("invalid_ota_key")
	}
	signature, err := hex.DecodeString(r.Header.Get("X-OTA-Signature"))
	if err != nil || len(signature) != 32 {
		return nil, errors.New("invalid_ota_signature")
	}
	canonical := otaCanonical(r, device, keyID, stamp, nonce, body)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(canonical))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, errors.New("invalid_ota_signature")
	}
	requestHash := sha256.Sum256([]byte(canonical))
	return map[string]any{"device_id": device, "key_id": keyID, "timestamp": n, "nonce": nonce, "request_sha256": hex.EncodeToString(requestHash[:])}, nil
}
func (s *Server) handleManagedOTA(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	operation := "query"
	switch r.URL.Path {
	case "/external/device/configurations", "/v1/ota/packages":
		if r.Method != http.MethodGet {
			writeJSON(w, 405, map[string]any{"error": "method_not_allowed"})
			return
		}
	case "/v1/ota/artifacts":
		operation = "download"
	case "/v1/ota/reports":
		operation = "report"
	case "/v1/ota/executions/authorize":
		operation = "authorize"
	default:
		writeJSON(w, 404, map[string]any{"error": "ota_path_not_found"})
		return
	}
	if (operation == "download" && r.Method != http.MethodGet) || (operation != "query" && operation != "download" && r.Method != http.MethodPost) {
		writeJSON(w, 405, map[string]any{"error": "method_not_allowed"})
		return
	}
	device := r.Header.Get("X-OTA-Device-ID")
	credential, exists := s.otaCredentials[device]
	if !exists || !s.isManagedOTA(device) {
		writeJSON(w, 401, map[string]any{"error": "ota_credential_required", "execution_enabled": false})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 32*1024+1))
	if err != nil || len(body) > 32*1024 {
		writeJSON(w, 413, map[string]any{"error": "ota_body_too_large"})
		return
	}
	auth, err := verifyOTARequest(r, credential, body, time.Now().UTC())
	if err != nil {
		writeJSON(w, 401, map[string]any{"error": err.Error()})
		return
	}
	payload := map[string]any{}
	if len(body) > 0 {
		if err := decodeOTAJSONObject(body, &payload); err != nil {
			writeJSON(w, 400, map[string]any{"error": "invalid_ota_json"})
			return
		}
	}
	if (operation == "query" || operation == "download") && len(body) > 0 {
		writeJSON(w, 400, map[string]any{"error": "query_body_forbidden"})
		return
	}
	if s.config.OTAPlatformURL == "" || s.config.OTAPlatformToken == "" {
		writeJSON(w, 503, map[string]any{"error": "ota_control_unavailable"})
		return
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// Fresh authority lookup on every request, not the voice binding cache.
	profileRequest, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, s.config.OTAPlatformURL+"/internal/ota/v1/devices/"+device+"/profile", nil)
	profileRequest.Header.Set("X-OTA-Service-Token", s.config.OTAPlatformToken)
	profileResponse, err := client.Do(profileRequest)
	if err != nil {
		writeJSON(w, 503, map[string]any{"error": "ota_control_unavailable"})
		return
	}
	profileBytes, _ := io.ReadAll(io.LimitReader(profileResponse.Body, 32769))
	profileResponse.Body.Close()
	var profile map[string]any
	if profileResponse.StatusCode != 200 || len(profileBytes) > 32768 || json.Unmarshal(profileBytes, &profile) != nil || profile["managed"] != true || profile["enabled"] != true || profile["key_id"] != credential.KeyID {
		writeJSON(w, 403, map[string]any{"error": "ota_profile_not_authorized"})
		return
	}
	if operation == "download" {
		artifact := r.URL.Query().Get("artifact_id")
		if !otaIDPattern.MatchString(artifact) {
			writeJSON(w, 400, map[string]any{"error": "invalid_artifact_id"})
			return
		}
		payload["artifact_id"] = artifact
	}
	auth["ownership_epoch"] = profile["ownership_epoch"]
	encoded, _ := json.Marshal(map[string]any{"auth": auth, "payload": payload})
	request, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, fmt.Sprintf("%s/internal/ota/v1/devices/%s/requests/%s", s.config.OTAPlatformURL, device, operation), bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-OTA-Service-Token", s.config.OTAPlatformToken)
	response, err := client.Do(request)
	if err != nil {
		writeJSON(w, 503, map[string]any{"error": "ota_control_unavailable"})
		return
	}
	defer response.Body.Close()
	limit := int64(32768)
	if operation == "download" {
		limit = 1500000
	}
	result, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(result)) > limit || !json.Valid(result) {
		writeJSON(w, 502, map[string]any{"error": "invalid_ota_control_response"})
		return
	}
	if operation == "download" && response.StatusCode == 200 {
		var artifact struct {
			Bytes  string `json:"bytes_base64"`
			SHA256 string `json:"sha256"`
		}
		if json.Unmarshal(result, &artifact) != nil {
			writeJSON(w, 502, map[string]any{"error": "invalid_artifact"})
			return
		}
		data, err := base64.StdEncoding.DecodeString(artifact.Bytes)
		digest := sha256.Sum256(data)
		if err != nil || len(data) == 0 || len(data) > 1<<20 || hex.EncodeToString(digest[:]) != artifact.SHA256 {
			writeJSON(w, 502, map[string]any{"error": "artifact_digest_mismatch"})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(200)
		w.Write(data)
		return
	}
	if r.URL.Path == "/v1/ota/packages" && response.StatusCode == 200 {
		writeJSON(w, 200, map[string]any{})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(result)))
	w.WriteHeader(response.StatusCode)
	w.Write(result)
}

// Reject duplicate keys at every nesting level before projecting verified raw JSON.
func decodeOTAJSONObject(body []byte, out *map[string]any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value func(int) error
	value = func(depth int) error {
		if depth > 16 {
			return errors.New("JSON depth exceeded")
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		if delimiter, ok := token.(json.Delim); ok {
			switch delimiter {
			case '{':
				keys := map[string]bool{}
				for decoder.More() {
					key, err := decoder.Token()
					if err != nil {
						return err
					}
					name, ok := key.(string)
					if !ok || keys[name] {
						return errors.New("duplicate JSON key")
					}
					keys[name] = true
					if err := value(depth + 1); err != nil {
						return err
					}
				}
				end, err := decoder.Token()
				if err != nil || end != json.Delim('}') {
					return errors.New("invalid JSON object")
				}
			case '[':
				for decoder.More() {
					if err := value(depth + 1); err != nil {
						return err
					}
				}
				end, err := decoder.Token()
				if err != nil || end != json.Delim(']') {
					return errors.New("invalid JSON array")
				}
			default:
				return errors.New("invalid JSON delimiter")
			}
		}
		return nil
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing JSON")
	}
	if len(body) == 0 || body[0] != '{' {
		return errors.New("object required")
	}
	return json.Unmarshal(body, out)
}
