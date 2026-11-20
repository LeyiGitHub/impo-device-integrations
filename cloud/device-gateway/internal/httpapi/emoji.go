package httpapi

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"image"
	"image/draw"
	"image/png"
	"io"
	"math"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

// emojiAssets is the StackChan avatar pack supplied with this service. The
// pack is kept in the binary so URLs returned to the robot remain valid after
// a deployment without requiring a separate object store.
//
//go:embed emojiassets/*.png
var emojiAssets embed.FS

type emojiSearchRequest struct {
	Words string `json:"words"`
}

type emojiSearchResponse struct {
	Code int `json:"code"`
	Data struct {
		Results []string `json:"results"`
	} `json:"data"`
}

type emojiImage struct {
	Body  string
	Base  string
	Eyes  string
	Mouth string
}

type emojiLayer struct {
	File    string
	CenterX int
	CenterY int
	Scale   float64
	OffsetX int
	OffsetY int
}

// Emoji names and Chinese names begin with the names exported by the robot's
// src/misc/emoji.c. Additional state names make the supplied avatar usable for
// system states as well as MCP emotion calls.
var emojiAliases = []struct {
	Terms []string
	Name  string
}{
	{[]string{"angry", "生气", "愤怒", "不高兴"}, "angry"},
	{[]string{"sad", "伤心", "难过", "哭"}, "sad"},
	{[]string{"love", "爱心", "喜欢"}, "love"},
	{[]string{"laugh", "笑", "开心", "高兴", "happy"}, "happy"},
	{[]string{"squint", "眯眼"}, "squint"},
	{[]string{"blink", "eye", "眨眼"}, "blink"},
	{[]string{"cute", "可爱", "害羞", "羞"}, "cute"},
	{[]string{"sleepy", "sleep", "困", "疲惫", "累"}, "sleepy"},
	{[]string{"thinking", "思考", "思索", "沉思", "琢磨", "考虑", "想想", "疑惑", "不知道"}, "thinking"},
	{[]string{"listening", "聆听", "听"}, "listening"},
	{[]string{"interrupted", "打断", "中断"}, "interrupted"},
	{[]string{"neutral", "平静", "平和", "淡定", "冷静", "放松"}, "neutral"},
}

var emojiImages = map[string]emojiImage{
	"neutral":     {Body: "custom_body_1.png", Base: "custom_base_neutral.png", Eyes: "custom_eyes_neutral.png", Mouth: "custom_mouth_closed.png"},
	"happy":       {Body: "custom_body_1.png", Base: "custom_base_happy.png", Eyes: "custom_eyes_happy.png", Mouth: "custom_mouth_open.png"},
	"love":        {Body: "custom_body_2.png", Base: "custom_base_shy.png", Eyes: "custom_eyes_happy.png", Mouth: "custom_mouth_small_open.png"},
	"sad":         {Body: "custom_body_3.png", Base: "custom_base_neutral.png", Eyes: "custom_eyes_sad.png", Mouth: "custom_mouth_half_open.png"},
	"squint":      {Body: "custom_body_1.png", Base: "custom_base_happy.png", Eyes: "custom_eyes_happy.png", Mouth: "custom_mouth_closed.png"},
	"angry":       {Body: "custom_body_3.png", Base: "custom_base_rejecting.png", Eyes: "custom_eyes_angry.png", Mouth: "custom_mouth_closed.png"},
	"blink":       {Body: "custom_body_1.png", Base: "custom_base_neutral.png", Eyes: "custom_eyes_closed.png", Mouth: "custom_mouth_closed.png"},
	"cute":        {Body: "custom_body_2.png", Base: "custom_base_shy.png", Eyes: "custom_eyes_happy.png", Mouth: "custom_mouth_small_open.png"},
	"sleepy":      {Body: "custom_body_3.png", Base: "custom_base_sleepy.png", Eyes: "custom_eyes_sleepy.png", Mouth: "custom_mouth_closed.png"},
	"thinking":    {Body: "custom_body_1.png", Base: "custom_base_thinking.png", Eyes: "custom_eyes_doubt.png", Mouth: "custom_mouth_small_open.png"},
	"listening":   {Body: "custom_body_1.png", Base: "custom_base_listening.png", Eyes: "custom_eyes_open.png", Mouth: "custom_mouth_closed.png"},
	"interrupted": {Body: "custom_body_3.png", Base: "custom_base_interrupted.png", Eyes: "custom_eyes_neutral.png", Mouth: "custom_mouth_half_open.png"},
}

var emojiImageCache sync.Map // map[string][]byte

const (
	emojiCanvasWidth  = 320
	emojiCanvasHeight = 240
	emojiOutputWidth  = 160
	emojiOutputHeight = 120
)

// handleEmojiSearch follows the firmware contract in robot/src/cloud/mcp/tools/servo.c.
// The firmware selects one URL from data.results and displays the downloaded PNG.
func (s *Server) handleEmojiSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if _, ok := s.authorizeRobotRequest(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
		return
	}

	var request emojiSearchRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || strings.TrimSpace(request.Words) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_words"})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	name := emojiNameForWords(request.Words)
	response := emojiSearchResponse{Code: http.StatusOK}
	baseURL := publicBaseURL(s.config.PublicBaseURL, r)
	if s.emojiClient != nil {
		ctx, cancel := context.WithTimeout(r.Context(), s.emojiClient.Timeout)
		defer cancel()
		remoteName, err := s.searchAndCacheNotoEmoji(ctx, request.Words)
		if err == nil {
			response.Data.Results = []string{baseURL + "/v1/emoji/assets/noto-v1/" + remoteName + ".png"}
			writeJSON(w, http.StatusOK, response)
			return
		}
		s.logger.WarnContext(r.Context(), "device_gateway.emoji.remote_search_fallback", map[string]any{
			"words": request.Words,
			"error": err.Error(),
		})
	}
	response.Data.Results = []string{baseURL + "/v1/emoji/assets/" + name + ".png"}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleEmojiAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	assetPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/v1/emoji/assets/")
	if strings.HasPrefix(assetPath, "noto-v1/") {
		name := strings.TrimSuffix(strings.TrimPrefix(assetPath, "noto-v1/"), ".png")
		if !validIconifyName(name) || !strings.HasSuffix(assetPath, ".png") {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
			return
		}
		contents, err := s.notoEmojiPNG(r.Context(), name)
		if err != nil {
			s.logger.WarnContext(r.Context(), "device_gateway.emoji.remote_asset_fallback", map[string]any{"emoji": name, "error": err.Error()})
			contents, err = emojiPNG("neutral")
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "emoji_render_failed"})
			return
		}
		writeEmojiPNG(w, contents)
		return
	}

	name := strings.TrimSuffix(assetPath, ".png")
	if _, ok := emojiImages[name]; !ok || name == "." || strings.Contains(name, "/") {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return
	}

	contents, err := emojiPNG(name)
	if err != nil {
		s.logger.Error("device_gateway.emoji.render_failed", map[string]any{"emoji": name, "error": err.Error()})
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "emoji_render_failed"})
		return
	}
	writeEmojiPNG(w, contents)
}

func writeEmojiPNG(w http.ResponseWriter, contents []byte) {
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(contents)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(contents)
}

func emojiNameForWords(words string) string {
	name, ok := emojiAliasForWords(words)
	if !ok {
		return "neutral"
	}
	return name
}

func emojiAliasForWords(words string) (string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(words))
	for _, alias := range emojiAliases {
		for _, term := range alias.Terms {
			if strings.Contains(normalized, term) {
				return alias.Name, true
			}
		}
	}
	return "", false
}

func emojiPNG(name string) ([]byte, error) {
	if cached, ok := emojiImageCache.Load(name); ok {
		return cached.([]byte), nil
	}

	definition := emojiImages[name]
	canvas := image.NewRGBA(image.Rect(0, 0, emojiCanvasWidth, emojiCanvasHeight))
	bodyOffsetX, bodyOffsetY := emojiBodyOffset(definition.Body)
	for _, layer := range []emojiLayer{
		{File: "custom_background.png", CenterX: 160, CenterY: 120, Scale: 1},
		{File: definition.Body, CenterX: 153, CenterY: 126, Scale: 1, OffsetX: bodyOffsetX, OffsetY: bodyOffsetY},
		{File: definition.Base, CenterX: 160, CenterY: 136, Scale: 0.91},
		{File: definition.Eyes, CenterX: 160, CenterY: 128, Scale: 0.6},
		{File: definition.Mouth, CenterX: 160, CenterY: 164, Scale: 1},
	} {
		if err := drawEmojiLayer(canvas, layer); err != nil {
			return nil, err
		}
	}

	outputImage := downscaleEmojiCanvas(canvas)
	var output bytes.Buffer
	if err := png.Encode(&output, outputImage); err != nil {
		return nil, err
	}
	contents := output.Bytes()
	actual, loaded := emojiImageCache.LoadOrStore(name, contents)
	if loaded {
		return actual.([]byte), nil
	}
	return contents, nil
}

// downscaleEmojiCanvas reduces the full-screen source artwork to 160x120.
// The firmware's PNG decoder expands images to 32-bit RGBA and keeps several
// intermediate buffers, so halving each dimension cuts its decoded pixel
// memory from 307,200 bytes to 76,800 bytes. A 2x2 box filter keeps the avatar
// edges smoother than nearest-neighbour sampling.
func downscaleEmojiCanvas(source *image.RGBA) *image.RGBA {
	target := image.NewRGBA(image.Rect(0, 0, emojiOutputWidth, emojiOutputHeight))
	for y := 0; y < emojiOutputHeight; y++ {
		for x := 0; x < emojiOutputWidth; x++ {
			var red, green, blue, alpha uint32
			for sourceY := y * 2; sourceY < y*2+2; sourceY++ {
				for sourceX := x * 2; sourceX < x*2+2; sourceX++ {
					offset := source.PixOffset(sourceX, sourceY)
					red += uint32(source.Pix[offset])
					green += uint32(source.Pix[offset+1])
					blue += uint32(source.Pix[offset+2])
					alpha += uint32(source.Pix[offset+3])
				}
			}
			offset := target.PixOffset(x, y)
			target.Pix[offset] = uint8(red / 4)
			target.Pix[offset+1] = uint8(green / 4)
			target.Pix[offset+2] = uint8(blue / 4)
			target.Pix[offset+3] = uint8(alpha / 4)
		}
	}
	return target
}

func emojiBodyOffset(file string) (int, int) {
	switch file {
	case "custom_body_2.png":
		return 1, 3
	case "custom_body_3.png":
		return -2, 2
	default:
		return 0, 0
	}
}

func drawEmojiLayer(canvas *image.RGBA, layer emojiLayer) error {
	file, err := emojiAssets.Open(path.Join("emojiassets", layer.File))
	if err != nil {
		return err
	}
	decoded, err := png.Decode(file)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}

	source := decoded
	width := int(math.Round(float64(decoded.Bounds().Dx()) * layer.Scale))
	height := int(math.Round(float64(decoded.Bounds().Dy()) * layer.Scale))
	if width != decoded.Bounds().Dx() || height != decoded.Bounds().Dy() {
		scaled := image.NewRGBA(image.Rect(0, 0, width, height))
		for y := range height {
			sourceY := decoded.Bounds().Min.Y + y*decoded.Bounds().Dy()/height
			for x := range width {
				sourceX := decoded.Bounds().Min.X + x*decoded.Bounds().Dx()/width
				scaled.Set(x, y, decoded.At(sourceX, sourceY))
			}
		}
		source = scaled
	}

	centerX := layer.CenterX + layer.OffsetX
	centerY := layer.CenterY + layer.OffsetY
	target := image.Rect(centerX-width/2, centerY-height/2, centerX-width/2+width, centerY-height/2+height)
	draw.Draw(canvas, target, source, source.Bounds().Min, draw.Over)
	return nil
}
