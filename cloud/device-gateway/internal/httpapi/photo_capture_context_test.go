package httpapi

import "testing"

func TestPhotoCaptureContextSurvivesRetryUntilCompleted(t *testing.T) {
	server := &Server{photoCaptures: make(map[string]pendingPhotoCapture)}
	server.registerPhotoCapture(pendingPhotoCapture{
		DeviceID: "device-1", SessionID: "session-1", RunID: "run-1", TurnID: "turn-1",
		ClientTurnID: "client-turn-1", ActionID: "action-1", CallID: "call-1",
	})
	first, ok := server.photoCapture("device-1")
	if !ok || first.RunID != "run-1" || first.CapturedAt.IsZero() {
		t.Fatalf("first lookup = %+v, found=%v", first, ok)
	}
	if _, ok := server.photoCapture("device-1"); !ok {
		t.Fatal("pending association was consumed before upload completion")
	}
	server.completePhotoCapture("device-1", "different-action")
	if _, ok := server.photoCapture("device-1"); !ok {
		t.Fatal("mismatched completion cleared pending association")
	}
	server.completePhotoCapture("device-1", "action-1")
	if _, ok := server.photoCapture("device-1"); ok {
		t.Fatal("completed association remains pending")
	}
}
