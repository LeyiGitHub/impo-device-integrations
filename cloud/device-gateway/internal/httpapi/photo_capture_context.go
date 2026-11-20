package httpapi

import (
	"strings"
	"time"
)

const photoCaptureContextTTL = 2 * time.Minute

type pendingPhotoCapture struct {
	DeviceID     string
	SessionID    string
	RunID        string
	TurnID       string
	ClientTurnID string
	ActionID     string
	CallID       string
	CapturedAt   time.Time
	ExpiresAt    time.Time
}

func isPhotoCaptureAction(action string) bool {
	return strings.EqualFold(strings.TrimSpace(action), "ls.built_in.take_photo")
}

func (s *Server) registerPhotoCapture(context pendingPhotoCapture) {
	if s == nil || strings.TrimSpace(context.DeviceID) == "" {
		return
	}
	now := time.Now().UTC()
	context.CapturedAt = now
	context.ExpiresAt = now.Add(photoCaptureContextTTL)
	s.photoCapturesMu.Lock()
	if s.photoCaptures == nil {
		s.photoCaptures = make(map[string]pendingPhotoCapture)
	}
	s.photoCaptures[context.DeviceID] = context
	s.photoCapturesMu.Unlock()
}

// photoCapture binds an authenticated firmware upload to the active
// server-side camera tool invocation. It remains pending until the downstream
// upload succeeds so a firmware retry keeps the same association.
func (s *Server) photoCapture(deviceID string) (pendingPhotoCapture, bool) {
	if s == nil {
		return pendingPhotoCapture{}, false
	}
	deviceID = strings.TrimSpace(deviceID)
	s.photoCapturesMu.Lock()
	defer s.photoCapturesMu.Unlock()
	context, ok := s.photoCaptures[deviceID]
	if !ok {
		return pendingPhotoCapture{}, false
	}
	if time.Now().UTC().After(context.ExpiresAt) {
		delete(s.photoCaptures, deviceID)
		return pendingPhotoCapture{}, false
	}
	return context, true
}

func (s *Server) completePhotoCapture(deviceID, actionID string) {
	if s == nil {
		return
	}
	deviceID, actionID = strings.TrimSpace(deviceID), strings.TrimSpace(actionID)
	s.photoCapturesMu.Lock()
	if context, ok := s.photoCaptures[deviceID]; ok && context.ActionID == actionID {
		delete(s.photoCaptures, deviceID)
	}
	s.photoCapturesMu.Unlock()
}
