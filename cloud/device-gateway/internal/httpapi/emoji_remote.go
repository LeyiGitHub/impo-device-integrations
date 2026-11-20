package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/fyne-io/oksvg"
	"github.com/srwiley/rasterx"
)

const (
	iconifySearchBodyLimit = 256 << 10
	iconifySVGBodyLimit    = 1 << 20
	iconifyEmojiPrefix     = "noto-v1"
	notoEmojiSize          = 112
)

var iconifyNamePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

type iconifySearchResponse struct {
	Icons []string `json:"icons"`
}

func (s *Server) searchAndCacheNotoEmoji(ctx context.Context, words string) (string, error) {
	name, err := s.searchNotoEmoji(ctx, emojiSearchQuery(words))
	if err != nil {
		return "", err
	}
	if _, err := s.notoEmojiPNG(ctx, name); err != nil {
		return "", fmt.Errorf("render Noto emoji %q: %w", name, err)
	}
	return name, nil
}

func (s *Server) searchNotoEmoji(ctx context.Context, query string) (string, error) {
	endpoint, err := url.Parse(strings.TrimRight(s.config.EmojiSearchBaseURL, "/") + "/search")
	if err != nil {
		return "", fmt.Errorf("build Iconify search URL: %w", err)
	}
	params := endpoint.Query()
	params.Set("query", query)
	params.Set("prefix", iconifyEmojiPrefix)
	params.Set("limit", "12")
	endpoint.RawQuery = params.Encode()

	body, err := s.getEmojiResource(ctx, endpoint.String(), iconifySearchBodyLimit)
	if err != nil {
		return "", fmt.Errorf("search Iconify: %w", err)
	}
	var result iconifySearchResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("decode Iconify search: %w", err)
	}
	for _, icon := range result.Icons {
		name, ok := strings.CutPrefix(icon, iconifyEmojiPrefix+":")
		if ok && validIconifyName(name) {
			return name, nil
		}
	}
	return "", errors.New("Iconify returned no Noto emoji")
}

func (s *Server) notoEmojiPNG(ctx context.Context, name string) ([]byte, error) {
	if !validIconifyName(name) {
		return nil, errors.New("invalid Noto emoji name")
	}
	if cached, ok := s.emojiCache.Load(name); ok {
		return cached.([]byte), nil
	}
	if s.emojiClient == nil {
		return nil, errors.New("remote emoji search is disabled")
	}
	endpoint := strings.TrimRight(s.config.EmojiSearchBaseURL, "/") + "/" + iconifyEmojiPrefix + "/" + url.PathEscape(name) + ".svg?width=128&height=128"
	svg, err := s.getEmojiResource(ctx, endpoint, iconifySVGBodyLimit)
	if err != nil {
		return nil, fmt.Errorf("download Iconify SVG: %w", err)
	}
	contents, err := renderNotoEmojiSVG(svg)
	if err != nil {
		return nil, err
	}
	actual, loaded := s.emojiCache.LoadOrStore(name, contents)
	if loaded {
		return actual.([]byte), nil
	}
	return contents, nil
}

func (s *Server) getEmojiResource(ctx context.Context, endpoint string, limit int64) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json, image/svg+xml")
	response, err := s.emojiClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream status %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("upstream response exceeds %d bytes", limit)
	}
	return body, nil
}

func renderNotoEmojiSVG(contents []byte) ([]byte, error) {
	icon, err := oksvg.ReadIconStream(bytes.NewReader(contents), oksvg.StrictErrorMode)
	if err != nil {
		return nil, fmt.Errorf("decode Iconify SVG: %w", err)
	}
	canvas := image.NewRGBA(image.Rect(0, 0, emojiOutputWidth, emojiOutputHeight))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	x := float64(emojiOutputWidth-notoEmojiSize) / 2
	y := float64(emojiOutputHeight-notoEmojiSize) / 2
	icon.SetTarget(x, y, notoEmojiSize, notoEmojiSize)
	scanner := rasterx.NewScannerGV(emojiOutputWidth, emojiOutputHeight, canvas, canvas.Bounds())
	rasterizer := rasterx.NewDasher(emojiOutputWidth, emojiOutputHeight, scanner)
	icon.Draw(rasterizer, 1)
	if emojiIsBlank(canvas) {
		return nil, errors.New("rendered Noto emoji is blank")
	}

	var output bytes.Buffer
	if err := png.Encode(&output, canvas); err != nil {
		return nil, fmt.Errorf("encode Noto emoji PNG: %w", err)
	}
	return output.Bytes(), nil
}

func validIconifyName(name string) bool {
	return len(name) <= 128 && iconifyNamePattern.MatchString(name)
}

func emojiIsBlank(canvas *image.RGBA) bool {
	for offset := 0; offset < len(canvas.Pix); offset += 4 {
		if canvas.Pix[offset] != 0 || canvas.Pix[offset+1] != 0 || canvas.Pix[offset+2] != 0 {
			return false
		}
	}
	return true
}

func emojiSearchQuery(words string) string {
	name, matched := emojiAliasForWords(words)
	queries := map[string]string{
		"angry":       "angry face",
		"sad":         "sad face",
		"love":        "smiling face with hearts",
		"happy":       "smiling face",
		"squint":      "squinting face",
		"blink":       "winking face",
		"cute":        "smiling face with smiling eyes",
		"sleepy":      "sleepy face",
		"thinking":    "thinking face",
		"listening":   "face with hand over mouth",
		"interrupted": "astonished face",
		"neutral":     "smiling face",
	}
	if query := queries[name]; matched && query != "" {
		return query
	}
	return strings.TrimSpace(words)
}
