package httpapi

import (
	"context"
	"io"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

func TestMissingPlaybackCallbacksCannotBlockNextOutput(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	oldTTS := playbackFeedbackTestTTS("delivery-no-callback-old")
	newTTS := playbackFeedbackTestTTS("delivery-no-callback-new")
	session := &Session{
		Context: context.Background(), ID: "session-no-playback-callback", server: server,
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: "stream-no-callback-old", deliveryID: oldTTS.GetDeliveryId(),
			},
			tts: oldTTS, done: make(chan struct{}),
		},
	}

	if !session.reserveActivePCMStream(&pendingPCMStreamWrite{
		tts: newTTS, streamID: "stream-no-callback-new", start: true,
	}) {
		t.Fatal("next output was blocked by a missing physical playback callback")
	}
	if session.activePCMStream == nil || session.activePCMStream.deliveryID != newTTS.GetDeliveryId() {
		t.Fatalf("next logical output did not replace stale projection: %+v", session.activePCMStream)
	}
}

func TestFailedPlaybackTelemetryDoesNotFenceSessionOrNextOutput(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	oldTTS := playbackFeedbackTestTTS("delivery-failed-telemetry")
	newTTS := playbackFeedbackTestTTS("delivery-after-failed-telemetry")
	session := &Session{
		Context: context.Background(), ID: "session-failed-playback-telemetry", server: server,
		param: robot.InteractionParam{PlaybackFeedback: true},
		agentPlayback: map[string]*agentPlaybackDelivery{
			oldTTS.GetDeliveryId(): {tts: oldTTS, state: agentv1.PlaybackState_PLAYBACK_ACCEPTED},
		},
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: "stream-failed-telemetry", deliveryID: oldTTS.GetDeliveryId(),
			},
			tts: oldTTS, done: make(chan struct{}),
		},
		followupLatest: followupWindowConfig{
			Enabled: true, TotalDuration: 10 * time.Second, OpenPercent: 75,
		},
		followupPlaybackCompleted: make(map[string]followupCompletedPlayback),
		followupPlaybackInvalid:   make(map[string]time.Time),
	}

	session.handleRobotPlayback(robot.AIUIAction{
		Action: "playback", DeliveryID: oldTTS.GetDeliveryId(), State: "failed",
	})
	if !session.agentPlayback[oldTTS.GetDeliveryId()].terminal {
		t.Fatal("failed device telemetry was not recorded in the observability ledger")
	}
	if session.activePCMStream == nil || session.activePCMStream.deliveryID != oldTTS.GetDeliveryId() {
		t.Fatalf("failed telemetry mutated the active Output: %+v", session.activePCMStream)
	}
	if _, invalid := session.followupPlaybackInvalid[oldTTS.GetExecution().GetRunId()]; invalid {
		t.Fatal("failed playback telemetry invalidated the continuous-conversation window")
	}
	if !session.reserveActivePCMStream(&pendingPCMStreamWrite{
		tts: newTTS, streamID: "stream-after-failed-telemetry", start: true,
	}) {
		t.Fatal("failed playback telemetry blocked the next logical output")
	}
}
