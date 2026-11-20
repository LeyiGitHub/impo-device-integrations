package phase6

// Same selection identity as the eventual frozen MOTION cue, without inventing
// a physical playback generation or claiming any audio has been produced.
func SentencePreparationCueID(r PlaybackRequest) string {
	b := SentenceAudioBinding{TenantID: r.Scope.TenantID, DeviceID: r.Scope.DeviceID,
		SessionID: r.Scope.SessionID, RunID: r.Scope.RunID, OutputSegmentID: r.OutputSegmentID}
	return "motion_" + b.key()
}
