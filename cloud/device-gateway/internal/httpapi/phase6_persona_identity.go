package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// V2 Profile owns conversational names. Consumer's wake word projection may
// contain only the hardware wake name; do not use it as the full persona.
func (s *Session) refreshPhase6PersonaIdentity(ctx context.Context) {
	if s == nil || s.server == nil || !s.server.config.Phase6Gateway.Enabled() {
		return
	}
	base := strings.TrimRight(s.server.config.Phase6Gateway.ProfileHTTPURL, "/")
	if base == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/internal/profile/v1/devices/"+url.PathEscape(s.DeviceID)+"/persona", nil)
	if err != nil {
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var payload struct {
		DeviceID string `json:"device_id"`
		Revision uint64 `json:"revision"`
		Persona  struct {
			OwnerVoiceEnrollmentPhrase string   `json:"owner_voice_enrollment_phrase"`
			PrimaryName                string   `json:"primary_name"`
			Aliases                    []string `json:"aliases"`
		} `json:"persona"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload) != nil || payload.DeviceID != s.DeviceID {
		return
	}
	s.agentStateMu.Lock()
	s.phase6OwnerEnrollmentPhrase = payload.Persona.OwnerVoiceEnrollmentPhrase
	s.agentStateMu.Unlock()
	names := normalizeFollowupWakeWords(append([]string{payload.Persona.PrimaryName}, payload.Persona.Aliases...))
	if len(names) == 0 {
		return
	}
	s.followupGateMu.Lock()
	s.followupLatest.ResponseDecisionTargetSpeaker = names[0]
	s.followupLatest.ResponseDecisionTargetAliases = append([]string(nil), names[1:]...)
	s.followupLatest.ResponseDecisionTargetSource = "v2_profile"
	s.followupGateMu.Unlock()
	s.server.trace(s.Context, "device_gateway.phase6.persona_identity", s.ID, map[string]any{"persona_revision": payload.Revision, "primary_name": names[0], "aliases": names[1:]})
}
