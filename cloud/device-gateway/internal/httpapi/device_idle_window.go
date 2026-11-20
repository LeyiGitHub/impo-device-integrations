package httpapi

// The device owns user-visible inactivity, not server work or link deadlines.
// This is protocol capability negotiation, never a firmware-name special case.
// Legacy clients retain their server lease until they implement the local clock.
func (s *Session) deviceOwnsIdleWindow() bool {
	return s != nil && s.param.DeviceIdleWindow && s.param.VoiceStateSnapshot &&
		s.currentInteractionContinuous() && !s.currentGroupModeActive()
}

func (s *Session) idleWindowOwner() string {
	if s.deviceOwnsIdleWindow() {
		return "device"
	}
	return "gateway"
}
