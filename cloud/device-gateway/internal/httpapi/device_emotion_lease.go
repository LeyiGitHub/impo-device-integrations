package httpapi

import (
	"errors"
	"strings"
	"time"
)

const (
	deviceEmotionToolName     = "ls.built_in.set_emotion"
	deviceScreenEmojiToolName = "screen_show_emoji"
)

const (
	deviceEmotionDefaultDuration = 5 * time.Second
	deviceEmotionMinDuration     = 1200 * time.Millisecond
	deviceEmotionMaxDuration     = 30 * time.Second
	deviceEmotionPrioritySession = 10
	deviceEmotionPrioritySpeech  = 20
	deviceEmotionPriorityPush    = 30
	deviceEmotionPriorityDialog  = 40
	deviceEmotionPrioritySystem  = 100
)

func (s *Session) setDeviceEmotionForPlayback(emotion, reason string) {
	s.setDeviceEmotionLease(emotion, deviceEmotionDefaultDuration, deviceEmotionPrioritySpeech, reason)
}

func (s *Session) setDeviceEmotionForSession(emotion, reason string) {
	s.setDeviceEmotionLease(emotion, deviceEmotionDefaultDuration, deviceEmotionPrioritySession, reason)
}

// setDeviceEmotionForPush is the policy entry point for a future server push.
// Safety-critical callers must use a separate, explicitly authorized path.
func (s *Session) setDeviceEmotionForPush(emotion string, duration time.Duration, reason string) {
	s.setDeviceEmotionLease(emotion, duration, deviceEmotionPriorityPush, reason)
}

// setDeviceEmotionLease applies a finite device-side lease. Only an explicitly
// authorized system event should use deviceEmotionPrioritySystem.
func (s *Session) setDeviceEmotionLease(emotion string, duration time.Duration, priority uint8, reason string) {
	emotion = strings.TrimSpace(emotion)
	if emotion == "" || s == nil || s.server == nil || !s.hasMCPTool(deviceEmotionToolName) {
		return
	}
	if duration < deviceEmotionMinDuration {
		duration = deviceEmotionMinDuration
	}
	if duration > deviceEmotionMaxDuration {
		duration = deviceEmotionMaxDuration
	}
	now := time.Now()
	expiresAt := now.Add(duration)
	s.agentStateMu.Lock()
	leaseActive := now.Before(s.deviceEmotionExpiresAt)
	if leaseActive && priority < s.deviceEmotionPriority {
		currentEmotion, currentPriority := s.deviceEmotionCurrent, s.deviceEmotionPriority
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.device_emotion.suppressed", s.ID, map[string]any{
			"emotion": emotion, "priority": priority, "reason": reason,
			"current_emotion": currentEmotion, "current_priority": currentPriority,
		})
		return
	}
	if leaseActive && s.deviceEmotionCurrent == emotion && priority == s.deviceEmotionPriority {
		renewWindow := duration / 3
		if s.deviceEmotionExpiresAt.Sub(now) > renewWindow {
			s.agentStateMu.Unlock()
			return
		}
	}
	s.deviceEmotionCurrent = emotion
	s.deviceEmotionExpiresAt = expiresAt
	s.deviceEmotionPriority = priority
	s.agentStateMu.Unlock()

	commandID := newID("device_emotion")
	_, _, err := s.server.dispatchMCP(s, commandID, "tools/call", map[string]any{
		"name":      deviceEmotionToolName,
		"arguments": map[string]any{"emotion": emotion, "duration_ms": duration.Milliseconds()},
	})
	if err != nil {
		s.agentStateMu.Lock()
		if s.deviceEmotionCurrent == emotion && s.deviceEmotionPriority == priority &&
			s.deviceEmotionExpiresAt.Equal(expiresAt) {
			s.deviceEmotionCurrent = ""
			s.deviceEmotionExpiresAt = time.Time{}
			s.deviceEmotionPriority = 0
		}
		s.agentStateMu.Unlock()
		if !errors.Is(err, ErrMCPActionInProgress) {
			s.server.warn(s.Context, "device_gateway.device_emotion.dispatch_failed", s.ID, map[string]any{
				"emotion": emotion, "reason": reason, "error": err.Error(),
			})
		}
		return
	}
	s.server.log(s.Context, "device_gateway.device_emotion.dispatched", s.ID, map[string]any{
		"emotion": emotion, "duration_ms": duration.Milliseconds(), "priority": priority,
		"reason": reason, "command_id": commandID,
	})
}
