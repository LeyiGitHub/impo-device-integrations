package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	speechsynthesisv1 "device-gateway/api/gen/speechsynthesis/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/robot"
)

const (
	devConsoleTTSVoicesPath    = devConsoleBasePath + "/api/tts/voices"
	devConsoleTTSVoicePath     = devConsoleBasePath + "/api/tts/voice"
	devConsoleTTSVoiceMaxBytes = 256
)

type devConsoleTTSVoiceEmotionOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type devConsoleTTSVoice struct {
	ID                string                            `json:"id"`
	Name              string                            `json:"name"`
	Language          string                            `json:"language"`
	Gender            string                            `json:"gender"`
	Description       string                            `json:"description"`
	ResourceID        string                            `json:"resource_id"`
	Categories        []string                          `json:"categories"`
	Emotions          []string                          `json:"emotions"`
	EmotionOptions    []devConsoleTTSVoiceEmotionOption `json:"emotion_options"`
	Available         bool                              `json:"available"`
	UnavailableReason string                            `json:"unavailable_reason"`
	AvatarURL         string                            `json:"avatar_url"`
	TrialURL          string                            `json:"trial_url"`
	PreviewText       string                            `json:"preview_text"`
}

type devConsoleTTSVoiceCatalog struct {
	Voices                 []devConsoleTTSVoice `json:"voices"`
	Provider               string               `json:"provider"`
	ResourceID             string               `json:"resource_id"`
	Source                 string               `json:"source"`
	Total                  uint32               `json:"total"`
	AvailableTotal         uint32               `json:"available_total"`
	CatalogTotal           uint32               `json:"catalog_total"`
	ProviderCatalogTotal   uint32               `json:"provider_catalog_total"`
	LanguageScope          string               `json:"language_scope"`
	UpdatedAt              string               `json:"updated_at"`
	Warning                string               `json:"warning"`
	DefaultVoiceID         string               `json:"default_voice_id"`
	SelectedVoiceID        string               `json:"selected_voice_id"`
	SelectedVoiceAvailable bool                 `json:"selected_voice_available"`
	SelectionMode          string               `json:"selection_mode"`
}

type devConsoleTTSVoiceUpdateRequest struct {
	VoiceID *string `json:"voice_id"`
}

type devConsoleTTSVoiceUpdateResponse struct {
	VoiceID        string `json:"voice_id"`
	SelectionMode  string `json:"selection_mode"`
	EffectiveScope string `json:"effective_scope"`
	Message        string `json:"message"`
}

func (s *Server) handleDevConsoleTTSVoices(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.authorizeDevConsoleAPI(w, r)
	if !ok {
		return
	}
	session := s.devConsoleTTSVoiceSession(r, payload)
	if session == nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "device_offline", "message": "请先启动设备，再读取 TTS 音色",
		})
		return
	}
	refresh, err := devConsoleRefreshValue(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_refresh", "message": "refresh 必须是 true 或 false",
		})
		return
	}
	response, ok := s.listDevConsoleTTSVoices(w, r, session, refresh)
	if !ok {
		return
	}
	if s.devConsoleTTSVoiceSession(r, payload) != session {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "device_offline", "message": "设备会话已关闭，请重新启动"})
		return
	}
	catalog := mapDevConsoleTTSVoiceCatalog(response)
	catalog.SelectedVoiceID = session.devConsoleTTSVoice()
	catalog.SelectedVoiceAvailable = catalog.SelectedVoiceID == "" ||
		devConsoleTTSVoiceSelectable(response.GetVoices(), catalog.SelectedVoiceID)
	catalog.SelectionMode = devConsoleTTSSelectionMode(catalog.SelectedVoiceID)
	writeJSON(w, http.StatusOK, catalog)
}

func (s *Server) handleDevConsoleTTSVoiceUpdate(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.authorizeDevConsoleAPI(w, r)
	if !ok {
		return
	}
	session := s.devConsoleTTSVoiceSession(r, payload)
	if session == nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "device_offline", "message": "请先启动设备，再切换 TTS 音色",
		})
		return
	}
	request, ok := decodeDevConsoleTTSVoiceUpdate(w, r)
	if !ok {
		return
	}
	if request.VoiceID == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_tts_voice", "message": "voice_id 字段不能为空",
		})
		return
	}
	voiceID := strings.TrimSpace(*request.VoiceID)
	if len(voiceID) > devConsoleTTSVoiceMaxBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_tts_voice", "message": "TTS 音色 ID 无效",
		})
		return
	}
	if voiceID != "" {
		response, listed := s.listDevConsoleTTSVoices(w, r, session, false)
		if !listed {
			return
		}
		if !devConsoleTTSVoiceSelectable(response.GetVoices(), voiceID) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "invalid_tts_voice", "message": "所选 TTS 音色不存在或当前不可用",
			})
			return
		}
	}
	if s.devConsoleTTSVoiceSession(r, payload) != session {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "device_offline", "message": "设备会话已关闭，请重新启动"})
		return
	}
	session.setDevConsoleTTSVoice(voiceID)
	s.log(r.Context(), "device_gateway.dev_console.tts_voice_updated", session.ID, map[string]any{
		"voice_id": voiceID, "selection_mode": devConsoleTTSSelectionMode(voiceID),
	})
	message := "已恢复跟随设备配置，下一轮对话生效"
	if voiceID != "" {
		message = "TTS 音色已切换，下一轮对话生效"
	}
	writeJSON(w, http.StatusOK, devConsoleTTSVoiceUpdateResponse{
		VoiceID: voiceID, SelectionMode: devConsoleTTSSelectionMode(voiceID),
		EffectiveScope: "gateway_session", Message: message,
	})
}

func (s *Server) listDevConsoleTTSVoices(
	w http.ResponseWriter,
	r *http.Request,
	session *Session,
	refresh bool,
) (*speechsynthesisv1.ListVoicesResponse, bool) {
	address := strings.TrimSpace(s.config.Phase6Gateway.SpeechSynthesisAddress)
	if address == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "speech_synthesis_unavailable", "message": "Speech Synthesis 未启用或尚未就绪",
		})
		return nil, false
	}
	timeout := s.config.Phase6Gateway.RequestTimeout
	if timeout <= 0 {
		timeout = config.DefaultPhase6RequestTimeout
	}
	callContext, cancel := context.WithTimeout(r.Context(), timeout)
	stopSessionCancel := func() bool { return true }
	if session.Context != nil {
		stopSessionCancel = context.AfterFunc(session.Context, cancel)
	}
	defer cancel()
	defer stopSessionCancel()
	conn, err := phase6DependencyClientConn(address, s.config.Phase6Gateway.SpeechSynthesisSecurity)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error": "tts_voices_unavailable", "message": "TTS 音色目录暂不可用，请确认 Speech Synthesis 已启动",
		})
		return nil, false
	}
	defer conn.Close()
	callContext = phase6RuntimeOutgoingContext(callContext, firstNonEmpty(
		s.config.AgentRuntime.WorkloadID,
		s.config.Phase6Gateway.GatewayInstanceID,
		"device-gateway",
	))
	response, err := speechsynthesisv1.NewSpeechSynthesisServiceClient(conn).ListVoices(
		callContext,
		&speechsynthesisv1.ListVoicesRequest{Refresh: refresh},
	)
	if err != nil {
		if session.Context != nil {
			select {
			case <-session.Context.Done():
				writeJSON(w, http.StatusConflict, map[string]any{
					"error": "device_offline", "message": "设备会话已关闭，请重新启动",
				})
				return nil, false
			default:
			}
		}
		s.warn(r.Context(), "device_gateway.dev_console.tts_voices_unavailable", session.ID, map[string]any{"error": err.Error()})
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error": "tts_voices_unavailable", "message": "TTS 音色目录暂不可用，请确认 Speech Synthesis 已启动",
		})
		return nil, false
	}
	return response, true
}

func decodeDevConsoleTTSVoiceUpdate(w http.ResponseWriter, r *http.Request) (devConsoleTTSVoiceUpdateRequest, bool) {
	if r.Body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json", "message": "TTS 音色参数无效"})
		return devConsoleTTSVoiceUpdateRequest{}, false
	}
	defer r.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	var request devConsoleTTSVoiceUpdateRequest
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json", "message": "TTS 音色参数无效"})
		return devConsoleTTSVoiceUpdateRequest{}, false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json", "message": "TTS 音色参数无效"})
		return devConsoleTTSVoiceUpdateRequest{}, false
	}
	return request, true
}

func (s *Server) devConsoleTTSVoiceSession(r *http.Request, payload robot.TokenPayload) *Session {
	return s.devConsoleAPISession(r, payload)
}

func devConsoleRefreshValue(r *http.Request) (bool, error) {
	value := strings.TrimSpace(r.URL.Query().Get("refresh"))
	if value == "" {
		return false, nil
	}
	return strconv.ParseBool(value)
}

func mapDevConsoleTTSVoiceCatalog(response *speechsynthesisv1.ListVoicesResponse) devConsoleTTSVoiceCatalog {
	if response == nil {
		return devConsoleTTSVoiceCatalog{Voices: []devConsoleTTSVoice{}}
	}
	availableTotal := uint32(0)
	languageScope := ""
	for _, voice := range response.GetVoices() {
		if voice == nil {
			continue
		}
		if voice.GetAvailable() || strings.TrimSpace(voice.GetUnavailableReason()) == "" {
			availableTotal++
		}
		language := strings.TrimSpace(voice.GetLanguage())
		if languageScope == "" {
			languageScope = language
		} else if language != "" && languageScope != language {
			languageScope = "multi"
		}
	}
	total := response.GetTotal()
	if total == 0 {
		total = uint32(len(response.GetVoices()))
	}
	catalogTotal := total
	if response.GetProviderCatalogTotal() > catalogTotal {
		catalogTotal = response.GetProviderCatalogTotal()
	}
	result := devConsoleTTSVoiceCatalog{
		Voices:   make([]devConsoleTTSVoice, 0, len(response.GetVoices())),
		Provider: response.GetProvider(), ResourceID: response.GetResourceId(), Source: response.GetSource(),
		Total: total, AvailableTotal: availableTotal, CatalogTotal: catalogTotal,
		ProviderCatalogTotal: response.GetProviderCatalogTotal(), LanguageScope: languageScope,
		UpdatedAt: response.GetUpdatedAt(), Warning: response.GetWarning(), DefaultVoiceID: response.GetDefaultVoiceId(),
	}
	for _, voice := range response.GetVoices() {
		if voice == nil {
			continue
		}
		mapped := devConsoleTTSVoice{
			ID: voice.GetId(), Name: voice.GetName(), Language: voice.GetLanguage(), Gender: voice.GetGender(),
			Description: voice.GetDescription(), ResourceID: voice.GetResourceId(),
			Categories: append([]string(nil), voice.GetCategories()...), Emotions: append([]string(nil), voice.GetEmotions()...),
			Available:         voice.GetAvailable() || strings.TrimSpace(voice.GetUnavailableReason()) == "",
			UnavailableReason: voice.GetUnavailableReason(), AvatarURL: voice.GetAvatarUrl(), TrialURL: voice.GetTrialUrl(),
			PreviewText: voice.GetPreviewText(), EmotionOptions: make([]devConsoleTTSVoiceEmotionOption, 0, len(voice.GetEmotionOptions())),
		}
		for _, option := range voice.GetEmotionOptions() {
			if option != nil {
				mapped.EmotionOptions = append(mapped.EmotionOptions, devConsoleTTSVoiceEmotionOption{
					Label: option.GetLabel(), Value: option.GetValue(),
				})
			}
		}
		result.Voices = append(result.Voices, mapped)
	}
	return result
}

func devConsoleTTSVoiceSelectable(voices []*speechsynthesisv1.Voice, voiceID string) bool {
	for _, voice := range voices {
		if voice != nil && voice.GetId() == voiceID &&
			(voice.GetAvailable() || strings.TrimSpace(voice.GetUnavailableReason()) == "") {
			return true
		}
	}
	return false
}

func devConsoleTTSSelectionMode(voiceID string) string {
	if strings.TrimSpace(voiceID) == "" {
		return "device_config"
	}
	return "session_override"
}

func (s *Session) devConsoleTTSVoice() string {
	if s == nil {
		return ""
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return s.devConsoleTTSVoiceID
}

func (s *Session) setDevConsoleTTSVoice(voiceID string) {
	if s == nil {
		return
	}
	s.agentStateMu.Lock()
	s.devConsoleTTSVoiceID = strings.TrimSpace(voiceID)
	s.agentStateMu.Unlock()
}
