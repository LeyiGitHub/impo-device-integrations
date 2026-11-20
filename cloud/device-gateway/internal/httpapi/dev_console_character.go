package httpapi

import (
	"context"
	"net/http"
	"strings"
)

const devConsoleCharacterPath = devConsoleBasePath + "/api/character"

// handleDevConsoleCharacter exposes only the already-published character
// projection for the authenticated browser-device session. The Creative draft
// and its private prompt never cross this boundary.
func (s *Server) handleDevConsoleCharacter(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.authorizeDevConsoleAPI(w, r)
	if !ok {
		return
	}
	if s.devConsoleAPISession(r, payload) == nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "device_offline", "message": "请先启动设备，再读取已发布角色",
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), consumerRuntimeConfigTimeout)
	defer cancel()
	character, found, err := s.fetchConsumerRuntimeCharacter(ctx, payload.DeviceID)
	if err != nil {
		s.warn(r.Context(), "device_gateway.dev_console.character_unavailable", "", map[string]any{
			"device_id": payload.DeviceID, "error": err.Error(),
		})
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error": "character_unavailable", "message": "角色配置暂时不可读取，请检查 Consumer Service",
		})
		return
	}
	if !found || strings.TrimSpace(character.DesignID) == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": "character_not_published", "message": "当前设备尚未发布 iToy 角色",
		})
		return
	}
	writeJSON(w, http.StatusOK, character)
}
