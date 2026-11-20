package httpapi

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"device-gateway/internal/config"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

var unitOTACredential = otaCredential{DeviceID: "ota-test-wire", KeyID: "key-1", Key: strings.Repeat("12", 32)}

func signedOTA(method, path string, body []byte) *http.Request {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("X-OTA-Device-ID", unitOTACredential.DeviceID)
	r.Header.Set("X-OTA-Key-ID", unitOTACredential.KeyID)
	r.Header.Set("X-OTA-Timestamp", strconv.FormatInt(time.Now().Unix(), 10))
	r.Header.Set("X-OTA-Nonce", strings.Repeat("a", 32))
	key, _ := hex.DecodeString(unitOTACredential.Key)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(otaCanonical(r, unitOTACredential.DeviceID, unitOTACredential.KeyID, r.Header.Get("X-OTA-Timestamp"), r.Header.Get("X-OTA-Nonce"), body)))
	r.Header.Set("X-OTA-Signature", hex.EncodeToString(mac.Sum(nil)))
	return r
}
func TestOTASignatureBindsRawBodyAndQuery(t *testing.T) {
	body := []byte(`{"event_id":"one"}`)
	r := signedOTA("POST", "/v1/ota/reports?a=1", body)
	if _, e := verifyOTARequest(r, unitOTACredential, body, time.Now()); e != nil {
		t.Fatal(e)
	}
	for _, change := range []string{"body", "query", "key", "timestamp", "duplicate", "identity"} {
		t.Run(change, func(t *testing.T) {
			r := signedOTA("POST", "/v1/ota/reports?a=1", body)
			actual := body
			switch change {
			case "body":
				actual = []byte(`{"event_id":"two"}`)
			case "query":
				r.URL.RawQuery = "a=2"
			case "key":
				r.Header.Set("X-OTA-Key-ID", "key-2")
			case "timestamp":
				r.Header.Set("X-OTA-Timestamp", "1")
			case "duplicate":
				r.Header.Add("X-OTA-Nonce", strings.Repeat("a", 32))
			case "identity":
				r.Header.Set("X-DeviceID", "other")
			}
			if _, e := verifyOTARequest(r, unitOTACredential, actual, time.Now()); e == nil {
				t.Fatal("tampered request accepted")
			}
		})
	}
}
func TestOTADuplicateQueryRejectedEvenWithValidSignature(t *testing.T) {
	r := signedOTA("GET", "/external/device/configurations?device_id=ota-test-wire&device_id=ota-test-wire", nil)
	if _, e := verifyOTARequest(r, unitOTACredential, nil, time.Now()); e == nil {
		t.Fatal("duplicate accepted")
	}
}
func TestManagedOTAHasNoRegisteredIDOrSupplierFallback(t *testing.T) {
	s := NewServerWithDependencies(config.Config{ManagedOTADeviceIDs: []string{"physical"}, AllowInsecureRegisteredDeviceAuth: true}, nil, Dependencies{})
	for _, path := range []string{"/external/device/configurations?device_id=physical&product_id=product", "/v1/ota/packages"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-DeviceID", "physical")
		w := httptest.NewRecorder()
		s.Routes().ServeHTTP(w, r)
		if w.Code != 401 || !strings.Contains(w.Body.String(), "ota_credential_required") {
			t.Fatalf("legacy bypass: %d %s", w.Code, w.Body)
		}
	}
}
func TestManagedOTAWireForwardsVerifiedContextAndNeverTrustsSource(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("X-OTA-Service-Token") != "gateway-unit" {
			t.Error("service identity absent")
		}
		if r.Method == "GET" {
			io.WriteString(w, `{"managed":true,"enabled":true,"key_id":"key-1","ownership_epoch":3}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if !bytes.Contains(body, []byte(`"ownership_epoch":3`)) || !bytes.Contains(body, []byte(`"nonce":"`)) {
			t.Error("verified context missing")
		}
		io.WriteString(w, `{"event_id":"event","accepted":true,"evidence_source":"simulator"}`)
	}))
	defer upstream.Close()
	s := NewServerWithDependencies(config.Config{ManagedOTADeviceIDs: []string{unitOTACredential.DeviceID}, OTAPlatformURL: upstream.URL, OTAPlatformToken: "gateway-unit"}, nil, Dependencies{})
	s.otaCredentials = map[string]otaCredential{unitOTACredential.DeviceID: unitOTACredential}
	body := []byte(`{"event_id":"event","source":"firmware"}`)
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, signedOTA("POST", "/v1/ota/reports", body))
	if w.Code != 200 || calls != 2 {
		t.Fatalf("forward %d calls %d %s", w.Code, calls, w.Body)
	}
}
func TestOTAMalformedOversizedRequestDoesNotCallControl(t *testing.T) {
	s := NewServerWithDependencies(config.Config{ManagedOTADeviceIDs: []string{unitOTACredential.DeviceID}}, nil, Dependencies{})
	s.otaCredentials = map[string]otaCredential{unitOTACredential.DeviceID: unitOTACredential}
	r := signedOTA("POST", "/v1/ota/reports", bytes.Repeat([]byte("x"), 32769))
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatal(w.Code)
	}
}

func TestOTARejectsDuplicateJSONAndTrailingDocuments(t *testing.T) {
	for _, body := range []string{`{"event_id":"a","event_id":"b"}`, `{"nested":{"a":1,"a":2}}`, `{} {}`, `[]`} {
		out := map[string]any{}
		if decodeOTAJSONObject([]byte(body), &out) == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}

func TestOTAPilotDownloadAuthenticatesAndVerifiesBinary(t *testing.T) {
	data := bytes.Repeat([]byte("sealed-tone-resource"), 2500)
	hash := sha256.Sum256(data)
	for _, bad := range []bool{false, true} {
		t.Run(strconv.FormatBool(bad), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-OTA-Service-Token") != "gateway-unit" {
					t.Error("service identity absent")
				}
				if r.Method == "GET" {
					io.WriteString(w, `{"managed":true,"enabled":true,"key_id":"key-1","ownership_epoch":3}`)
					return
				}
				if !strings.HasSuffix(r.URL.Path, "/requests/download") {
					t.Error("download was not authorized")
				}
				var req map[string]any
				json.NewDecoder(r.Body).Decode(&req)
				if req["payload"].(map[string]any)["artifact_id"] != "artifact-unit" {
					t.Error("wrong artifact")
				}
				digest := hex.EncodeToString(hash[:])
				if bad {
					digest = strings.Repeat("0", 64)
				}
				json.NewEncoder(w).Encode(map[string]any{"bytes_base64": base64.StdEncoding.EncodeToString(data), "sha256": digest})
			}))
			defer upstream.Close()
			s := NewServerWithDependencies(config.Config{ManagedOTADeviceIDs: []string{unitOTACredential.DeviceID}, OTAPlatformURL: upstream.URL, OTAPlatformToken: "gateway-unit"}, nil, Dependencies{})
			s.otaCredentials = map[string]otaCredential{unitOTACredential.DeviceID: unitOTACredential}
			w := httptest.NewRecorder()
			s.Routes().ServeHTTP(w, signedOTA("GET", "/v1/ota/artifacts?artifact_id=artifact-unit", nil))
			if bad {
				if w.Code != 502 {
					t.Fatal("invalid digest accepted", w.Code)
				}
				return
			}
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), data) || w.Header().Get("Content-Length") != strconv.Itoa(len(data)) {
				t.Fatal("binary transfer invalid", w.Code)
			}
		})
	}
}
