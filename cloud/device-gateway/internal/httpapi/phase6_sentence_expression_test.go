package httpapi

import (
	"context"
	"testing"
	"time"

	affectivev1 "device-gateway/api/gen/canonical/affective/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
	"google.golang.org/protobuf/proto"
)

func TestPhase6SentenceExpressionSurvivesWireWithoutLegacyFallback(t *testing.T) {
	expires := time.Now().Add(time.Minute).UnixMilli()
	original := &affectivev1.PresentationIntent{
		Motion:           &affectivev1.MotionPresentation{Cue: affectivev1.MotionCue_MOTION_CUE_CELEBRATE},
		Voice:            &affectivev1.VoicePresentation{Style: affectivev1.VoiceStyle_VOICE_STYLE_BRIGHT},
		ValidUntilUnixMs: expires + 30000,
		SentenceExpression: &affectivev1.SentenceExpression{ContractVersion: phase6.SentenceExpressionVersion,
			Intent: affectivev1.SentenceExpression_INTENT_AFFIRM, ActionConstraint: affectivev1.SentenceExpression_ACTION_CONSTRAINT_NOD,
			ValidUntilUnixMs: expires},
	}
	wire, err := proto.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var decoded affectivev1.PresentationIntent
	if err := proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	event, ok, err := phase6RuntimeEventFromGateway(&gatewayv1.GatewayRuntimeEvent{
		EventId: "event", RuntimeSeq: 1,
		Body: &gatewayv1.GatewayRuntimeEvent_TtsRequest{TtsRequest: &gatewayv1.TtsSynthesisRequest{
			Text: "收到。", OutputSegmentId: "main:first", PresentationIntent: &decoded,
		}},
	}, phase6.RuntimeTurn{RunID: "run", TurnID: "turn"})
	if err != nil || !ok {
		t.Fatalf("mapping: %v %v", ok, err)
	}
	got := event.Presentation.SentenceExpression
	if got == nil || got.Intent != "INTENT_AFFIRM" || got.ActionConstraint != "ACTION_CONSTRAINT_NOD" || got.ValidUntilUnixMS != expires {
		t.Fatalf("lost original expression: %+v", got)
	}
	if event.Output.Text != "收到。" || event.Output.SuppressDeviceEffect || event.Presentation.VoiceStyle != "VOICE_STYLE_BRIGHT" || event.Presentation.ValidUntilUnixMS != expires+30000 {
		t.Fatalf("speech changed or effect silently suppressed: %+v", event)
	}
	if actions, _ := phase6PresentationActions(nil, phase6.CapabilitySnapshot{SupportsScreen: true, SupportsMotion: true}, *event.Presentation); len(actions) != 0 {
		t.Fatalf("new semantics lowered to old actions: %+v", actions)
	}
	result, err := (phase6SessionProductAdapter{}).ExecutePresentation(context.Background(), phase6.CapabilitySnapshot{}, *event.Presentation, phase6.ExecutionRef{
		Scope:           phase6.Scope{SessionID: "session", RunID: "run", DeviceID: "authenticated-device", ConnectionEpoch: 5},
		OutputSegmentID: "main:first", Generation: 7, AudioEpoch: 3, StartedUnixMS: time.Now().UnixMilli(),
	})
	if err != nil || result.Terminal.Status != phase6.TerminalStatusUnevaluable || result.Terminal.ReasonCode != "sentence_expression_scheduler_unavailable" || len(result.Commands) != 0 {
		t.Fatalf("must report non-execution, not successful device action: %+v %v", result, err)
	}
	if result.Terminal.DeviceID != "authenticated-device" || result.Terminal.Generation != 7 || result.Terminal.AudioEpoch != 3 {
		t.Fatalf("lost execution scope: %+v", result.Terminal)
	}
}

func TestPhase6SentenceExpressionValidationAndIdentity(t *testing.T) {
	now := time.Now()
	valid := phase6.SentenceExpression{ContractVersion: phase6.SentenceExpressionVersion, Intent: "INTENT_AFFIRM", ActionConstraint: "ACTION_CONSTRAINT_NOD", ValidUntilUnixMS: now.Add(time.Minute).UnixMilli()}
	for _, tc := range []struct {
		name, reason string
		mutate       func(*phase6.SentenceExpression)
	}{
		{"version", "sentence_expression_version_unsupported", func(e *phase6.SentenceExpression) { e.ContractVersion = "future" }},
		{"intent", "sentence_expression_intent_invalid", func(e *phase6.SentenceExpression) { e.Intent = "123" }},
		{"constraint", "sentence_expression_constraint_invalid", func(e *phase6.SentenceExpression) { e.ActionConstraint = "123" }},
		{"none", "sentence_expression_none_with_constraint", func(e *phase6.SentenceExpression) { e.Intent = "INTENT_NONE" }},
		{"expiry", "sentence_expression_expired", func(e *phase6.SentenceExpression) { e.ValidUntilUnixMS = now.UnixMilli() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expression := valid
			tc.mutate(&expression)
			status, reason := sentenceExpressionUnavailableReason(&expression, now)
			if status == phase6.TerminalStatusCompleted || reason != tc.reason {
				t.Fatalf("%s %s", status, reason)
			}
		})
	}
	intent := phase6.PresentationIntent{IntentID: "same-event", SentenceExpression: &valid}
	first := phase6PresentationIntentID(intent)
	valid.ActionConstraint = "ACTION_CONSTRAINT_TILT_HEAD"
	if first == phase6PresentationIntentID(intent) {
		t.Fatal("different constraints share identity")
	}
	valid.Intent = "INTENT_NONE"
	valid.ActionConstraint = "ACTION_CONSTRAINT_UNSPECIFIED"
	if actions, _ := phase6PresentationActions(nil, phase6.CapabilitySnapshot{}, intent); len(actions) != 0 {
		t.Fatal("NONE entered legacy mapper")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := (phase6SessionProductAdapter{}).ExecutePresentation(ctx, phase6.CapabilitySnapshot{}, intent, phase6.ExecutionRef{})
	if err != nil || result.Terminal.Status != phase6.TerminalStatusCancelled {
		t.Fatalf("cancellation lost: %+v %v", result, err)
	}
}

func TestPhase6SentenceExpressionNotAdvertisedBeforeScheduler(t *testing.T) {
	snapshot := phase6.CapabilitySnapshot{SupportsVoice: true, SupportsScreen: true, SupportsMotion: true, SupportsPlayback: true}
	for _, card := range phase6CapabilitySnapshotPB(snapshot, phase6.Scope{}).GetCapabilities() {
		if card.GetCapabilityKey() == phase6.SentenceExpressionVersion {
			t.Fatal("new profile enabled before scheduler migration")
		}
	}
	if got := phase6PresentationFromGateway(&affectivev1.PresentationIntent{}); got.SentenceExpression != nil {
		t.Fatal("legacy input changed to new profile")
	}
}
