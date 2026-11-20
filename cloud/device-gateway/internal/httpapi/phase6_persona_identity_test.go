package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPhase6ProfileSuppliesConversationalAliases(t *testing.T) {
	for _, device := range []string{"device", "wrong-device"} {
		t.Run(device, func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/internal/profile/v1/devices/device/persona" {
					t.Errorf("path %s", r.URL.Path)
				}
				fmt.Fprintf(w, `{"device_id":%q,"revision":9,"persona":{"primary_name":"孙悟空","aliases":["大圣","猴哥"]}}`, device)
			}))
			defer endpoint.Close()
			s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
			s.DeviceID = "device"
			s.server.config.Phase6Gateway.ProfileHTTPURL = endpoint.URL
			s.refreshPhase6PersonaIdentity(context.Background())
			if s.phase6StandaloneVocative("大圣。") != (device == "device") {
				t.Fatal("profile aliases missing or wrong device accepted")
			}
		})
	}
}

func TestPhase6InitialPersonaWithoutConsumerConfiguration(t *testing.T) {
	for _, status := range []int{0, http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/internal/profile/v1/devices/device/persona" {
					fmt.Fprint(w, `{"device_id":"device","revision":1,"persona":{"primary_name":"小优","aliases":["小油","小悠"]}}`)
					return
				}
				w.WriteHeader(status)
			}))
			defer endpoint.Close()
			s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
			s.DeviceID = "device"
			s.server.config.ConsumerServiceURL = ""
			if status != 0 {
				s.server.config.ConsumerServiceURL = endpoint.URL
			}
			s.server.config.Phase6Gateway.ProfileHTTPURL = endpoint.URL
			s.applyInitialConsumerRuntimeConfig()
			for _, name := range []string{"小优", "小油", "小悠"} {
				if phase6LocalWakeKeyword(name+"，请回答问题。", s.quietKWSKeywords()) != name {
					t.Fatalf("name %q not loaded: %v", name, s.quietKWSKeywords())
				}
			}
		})
	}
}
