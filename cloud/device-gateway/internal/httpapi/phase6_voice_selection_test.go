package httpapi

import (
	"testing"

	"device-gateway/internal/config"
)

func TestPhase6SynthesisVoiceSelection(t *testing.T) {
	for _, tc := range []struct{ name, key, consumer, override, want string }{
		{"provider default", "default", "", "", ""},
		{"device selected", "default", "device-voice", "", "device-voice"},
		{"empty policy", "", "device-voice", "", "device-voice"},
		{"console override", "default", "device-voice", "console-voice", "console-voice"},
		{"explicit speaker", "specific-voice", "device-voice", "", "specific-voice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Session{consumerTTSVoiceID: tc.consumer, devConsoleTTSVoiceID: tc.override}
			if got := s.phase6SynthesisVoiceID(tc.key); got != tc.want {
				t.Fatalf("speaker = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPhase6SynthesisVoiceLocalDefaultPrecedence(t *testing.T) {
	server := &Server{config: config.Config{DefaultTTSVoiceID: "zh_male_sunwukong_uranus_bigtts"}}
	for _, tc := range []struct{ name, key, consumer, override, want string }{
		{"local fallback", "default", "", "", "zh_male_sunwukong_uranus_bigtts"},
		{"consumer selection", "default", "consumer-voice", "", "consumer-voice"},
		{"console selection", "default", "consumer-voice", "console-voice", "console-voice"},
		{"runtime speaker", "specific-voice", "consumer-voice", "", "specific-voice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Session{server: server, consumerTTSVoiceID: tc.consumer, devConsoleTTSVoiceID: tc.override}
			if got := s.phase6SynthesisVoiceID(tc.key); got != tc.want {
				t.Fatalf("speaker = %q, want %q", got, tc.want)
			}
		})
	}
}
