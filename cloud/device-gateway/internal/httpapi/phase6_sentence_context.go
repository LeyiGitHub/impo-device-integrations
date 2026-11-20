package httpapi

import "device-gateway/internal/phase6"

// Discovery only. This does not add sentence-expression.v1 to the Runtime
// capability snapshot or authorize any device schedule. V2's logical owner is
// Session.ID + SessionGeneration, matching its existing voice_state contract.
func (s *Session) sentenceContextAdvertisement(controlEpoch uint64) *phase6.SentenceContextAdvertisement {
	if s == nil {
		return nil
	}
	snapshot := s.coordinatorSnapshot()
	return s.sentenceContextForOwner(controlEpoch, snapshot.SessionGeneration, snapshot.CoordinatorEpoch)
}

func (s *Session) sentenceContextForOwner(controlEpoch, sessionGeneration, coordinatorEpoch uint64) *phase6.SentenceContextAdvertisement {
	if s == nil || !s.voiceStateSnapshotEnabled() {
		return nil
	}
	caps, ok := s.param.Presentation.Snapshot()
	if !ok || !caps.ExpressiveIntents() {
		return nil
	}
	d := phase6.SentenceDeviceContext{DeviceBootID: caps.DeviceBootID, CapabilityRevision: caps.CapabilityRevision,
		LogicalSessionID: s.ID, SessionGeneration: sessionGeneration, CoordinatorEpoch: coordinatorEpoch, ControlEpoch: controlEpoch}
	a, err := d.Advertisement()
	if err != nil {
		return nil
	}
	return &a
}
