package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/observability"
)

func TestEmojiSearchUsesIconifyNotoAndServesFirmwarePNG(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			if got := r.URL.Query().Get("query"); got != "smiling face" {
				t.Errorf("search query = %q, want smiling face", got)
			}
			if got := r.URL.Query().Get("prefix"); got != "noto-v1" {
				t.Errorf("search prefix = %q, want noto-v1", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"icons":["noto-v1:slightly-smiling-face"]}`)
		case "/noto-v1/slightly-smiling-face.svg":
			if r.URL.Query().Get("width") != "128" || r.URL.Query().Get("height") != "128" {
				t.Errorf("SVG dimensions query = %q", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg" width="128" height="128" viewBox="0 0 100 100"><circle cx="50" cy="50" r="46" fill="#ffd54f"/><circle cx="35" cy="40" r="5"/><circle cx="65" cy="40" r="5"/><path d="M30 62 Q50 82 70 62" fill="none" stroke="#000" stroke-width="5"/></svg>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	cfg := testConfig()
	cfg.EmojiSearchBaseURL = upstream.URL
	cfg.EmojiSearchTimeout = time.Second
	handler := NewServer(cfg, observability.New(io.Discard)).Routes()

	request := httptest.NewRequest(http.MethodPost, "http://gateway.example/v1/emoji/search", strings.NewReader(`{"words":"开心"}`))
	request.Header.Set("Authorization", "Bearer "+issueTokenForTest(t))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("search status = %d, want 200", response.Code)
	}
	var body emojiSearchResponse
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if got, want := body.Data.Results[0], "http://gateway.example/v1/emoji/assets/noto-v1/slightly-smiling-face.png"; got != want {
		t.Fatalf("result URL = %q, want %q", got, want)
	}

	imageURL, err := url.Parse(body.Data.Results[0])
	if err != nil {
		t.Fatal(err)
	}
	imageResponse := httptest.NewRecorder()
	handler.ServeHTTP(imageResponse, httptest.NewRequest(http.MethodGet, imageURL.String(), nil))
	if imageResponse.Code != http.StatusOK {
		t.Fatalf("image status = %d, want 200", imageResponse.Code)
	}
	contents := imageResponse.Body.Bytes()
	if got, want := imageResponse.Header().Get("Content-Length"), fmt.Sprint(len(contents)); got != want {
		t.Fatalf("content length = %q, want %q", got, want)
	}
	decoded, err := png.Decode(bytes.NewReader(contents))
	if err != nil {
		t.Fatal(err)
	}
	if got := decoded.Bounds().Size(); got.X != emojiOutputWidth || got.Y != emojiOutputHeight {
		t.Fatalf("image dimensions = %v", got)
	}
	if got := color.RGBAModel.Convert(decoded.At(80, 60)).(color.RGBA); got == (color.RGBA{A: 255}) {
		t.Fatalf("center pixel stayed black: %v", got)
	}
}

func TestEmojiSearchFallsBackToBundledAvatar(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer upstream.Close()

	cfg := testConfig()
	cfg.EmojiSearchBaseURL = upstream.URL
	cfg.EmojiSearchTimeout = time.Second
	handler := NewServer(cfg, observability.New(io.Discard)).Routes()
	request := httptest.NewRequest(http.MethodPost, "http://gateway.example/v1/emoji/search", strings.NewReader(`{"words":"开心"}`))
	request.Header.Set("Authorization", "Bearer "+issueTokenForTest(t))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body emojiSearchResponse
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if got, want := body.Data.Results[0], "http://gateway.example/v1/emoji/assets/happy.png"; got != want {
		t.Fatalf("fallback URL = %q, want %q", got, want)
	}
}

func TestEmojiSearchQueryMapsRobotEmotionTerms(t *testing.T) {
	for input, want := range map[string]string{
		"开心":    "smiling face",
		"生气":    "angry face",
		"难过":    "sad face",
		"思索":    "thinking face",
		"平和":    "smiling face",
		"新奇状态":  "新奇状态",
		"hello": "hello",
	} {
		if got := emojiSearchQuery(input); got != want {
			t.Errorf("emojiSearchQuery(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRenderNotoEmojiSVGFillsDisplayArea(t *testing.T) {
	contents, err := renderNotoEmojiSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="128" height="128" viewBox="0 0 128 128"><path fill="#fcc21b" d="M63.79 8.64C1.48 8.64 0 78.5 0 92.33s28.56 25.03 63.79 25.03c35.24 0 63.79-11.21 63.79-25.03c0-13.83-1.47-83.69-63.79-83.69"/><path fill="#2f2f2f" d="M42.21 66.47c-4.49.04-8.17-4.27-8.22-9.62c-.05-5.37 3.55-9.75 8.04-9.79c4.48-.04 8.17 4.27 8.22 9.64c.05 5.36-3.55 9.73-8.04 9.77m44.11 0c4.48-.01 8.11-4.36 8.1-9.71c-.01-5.37-3.66-9.7-8.14-9.69c-4.49.01-8.13 4.36-8.12 9.73c.02 5.35 3.67 9.68 8.16 9.67"/></svg>`))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(contents))
	if err != nil {
		t.Fatal(err)
	}
	colored := 0
	for y := 0; y < decoded.Bounds().Dy(); y++ {
		for x := 0; x < decoded.Bounds().Dx(); x++ {
			pixel := color.RGBAModel.Convert(decoded.At(x, y)).(color.RGBA)
			if pixel.R != 0 || pixel.G != 0 || pixel.B != 0 {
				colored++
			}
		}
	}
	if colored < 3000 {
		t.Fatalf("colored pixels = %d, want at least 3000", colored)
	}
}
