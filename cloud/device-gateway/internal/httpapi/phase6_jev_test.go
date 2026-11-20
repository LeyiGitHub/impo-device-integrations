package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestJevDecisionPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, choice string
		p            float64
		want         bool
		reason       string
	}{
		{"speak", "SPEAK", 0, true, "JEV_SPEAK"},
		{"silent", "SILENT", 0.95, false, "JEV_SILENT"},
		{"weak", "SILENT", 0.6, true, "JEV_LOW_CONFIDENCE_ALLOW"},
		{"uncertain", "UNCERTAIN", 0, true, "JEV_UNCERTAIN_ALLOW"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-key" {
					t.Error("missing authentication")
				}
				json.NewEncoder(w).Encode(map[string]any{"answers": map[string]any{"decision": map[string]any{"type": "choice", "choice": tc.choice, "probabilities": map[string]float64{"SPEAK": 1 - tc.p, "SILENT": tc.p, "UNCERTAIN": 0}}}})
			}))
			defer hs.Close()
			speak, reason := phase6CallJev(context.Background(), hs.URL, "test-key", []byte(`{}`), time.Second, nil)
			if speak != tc.want || reason != tc.reason {
				t.Fatalf("%v %s", speak, reason)
			}
		})
	}
}

func TestJevFailuresAllowWithoutWakeGrant(t *testing.T) {
	for _, body := range []string{`{}`, `{"answers":{"decision":{"type":"choice","choice":"SILENT"}}}`, `invalid`} {
		hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
		speak, reason := phase6CallJev(context.Background(), hs.URL, "test-key", []byte(`{}`), time.Second, nil)
		hs.Close()
		if !speak || reason != "JEV_INVALID_RESPONSE" {
			t.Fatalf("%v %s", speak, reason)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	speak, reason := phase6CallJev(ctx, "http://127.0.0.1:1", "test-key", nil, time.Second, nil)
	if !speak || reason != "JEV_UNAVAILABLE" {
		t.Fatalf("%v %s", speak, reason)
	}
}

// Explicit opt-in; never consumes API credits in ordinary test runs.
func TestJevLiveChineseCases(t *testing.T) {
	key := os.Getenv("JEV_LIVE_TEST_KEY")
	if key == "" {
		t.Skip("live API disabled")
	}
	for _, tc := range []struct {
		assistant, user string
		want            bool
	}{
		{"要听故事吗？", "好", true},
		{"从前有一只小猴子。", "换一个", true},
		{"我可以为你做什么？", "小王，你去拿一下快递", false},
		{"今天想聊点什么？", "你休息吧", true},
		{"要继续讲故事吗？", "妈妈，帮我倒杯水", false},
		{"今天想聊点什么？", "老张，你吃饭了吗", false},
		{"你喜欢这个故事吗？", "嗯", true},
		{"今天想聊点什么？", "向左转头", true},
		{"今天想聊点什么？", "把音量调小一点", true},
	} {
		t.Run(tc.user, func(t *testing.T) {
			body, _ := json.Marshal(phase6JevRequest("typesafe/jev-1.13", "孙悟空", []string{"悟空", "大圣"}, []phase6ResponseTurn{{Speaker: "孙悟空", Text: tc.assistant}, {Speaker: "主人", Text: tc.user}}))
			start := time.Now()
			speak, reason := phase6CallJev(context.Background(), "https://openrouter.ai/api/alpha/decisions", key, body, 2*time.Second, func(status int, data []byte) { t.Logf("http=%d response=%s", status, data) })
			t.Logf("speak=%v reason=%s elapsed_ms=%d", speak, reason, time.Since(start).Milliseconds())
			if speak != tc.want || (reason != "JEV_SPEAK" && reason != "JEV_SILENT") {
				t.Fatalf("unexpected decision: %v %s", speak, reason)
			}
		})
	}
}
