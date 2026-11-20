package httpapi

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

const internalTokenHeader = "X-Internal-Token"

func (s *Server) requireInternalAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		expected := strings.TrimSpace(s.config.InternalToken)
		provided := strings.TrimSpace(r.Header.Get(internalTokenHeader))
		if expected == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_internal_token"})
			return
		}
		next(w, r)
	}
}
