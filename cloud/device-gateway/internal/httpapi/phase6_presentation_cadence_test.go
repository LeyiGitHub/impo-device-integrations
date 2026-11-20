package httpapi

import (
	"context"
	"testing"
	"time"

	"device-gateway/internal/phase6"
)

func cadenceMotionTool(cooldown any) MCPTool {
	return MCPTool{Name: "product.custom_pose", InputSchema: map[string]any{"properties": map[string]any{"pose": map[string]any{"type": "string"}}}, Meta: map[string]any{devicePresentationMetaKey: map[string]any{
		"kind": "motion_cue", "argument": "pose", "cooldown_ms": cooldown, "repeat_window_ms": 8000,
		"values": map[string]any{"MOTION_CUE_ATTEND": "listen"},
	}}}
}

func TestPresentationMetadataRejectsInvalidCooldownInsteadOfShorteningIt(t *testing.T) {
	for _, value := range []any{-1, "not-a-duration", "NaN", 1e99} {
		if bindings := presentationBindingsFromTool(cadenceMotionTool(value)); len(bindings) != 0 {
			t.Fatalf("invalid cooldown accepted: %v", value)
		}
	}
	bindings := presentationBindingsFromTool(cadenceMotionTool(120000))
	if len(bindings) != 1 || bindings[0].Cooldown != 2*time.Minute {
		t.Fatalf("device safety cooldown shortened: %#v", bindings)
	}
}

func TestPresentationRepeatProducesSkippedReceiptWithoutCallingDevice(t *testing.T) {
	session := &Session{ID: "cadence-session", DeviceID: "cadence-toy"}
	tool := cadenceMotionTool(0)
	session.setMCPCatalog(map[string]MCPTool{tool.Name: tool}, time.Now())
	store := phase6.NewMemoryStore()
	scope := phase6.Scope{RequestID: "cadence-request", TraceID: "cadence-trace", DeviceID: session.DeviceID, SessionID: session.ID, RunID: "cadence-run", TurnID: "cadence-turn", IdempotencyKey: "cadence-idem", ConnectionEpoch: 1}
	if err := store.SetConnectionEpoch(context.Background(), scope.SessionID, 1); err != nil {
		t.Fatal(err)
	}
	allowed, _, err := store.ClaimPresentationCadence(context.Background(), phase6.PresentationCadenceClaim{Scope: scope, Family: "motion_cue", Semantic: "MOTION_CUE_ATTEND", RepeatWindow: time.Minute})
	if err != nil || !allowed {
		t.Fatal("initial cadence claim failed")
	}
	// There is no device connection or MCP server. A repeated gesture must stop
	// at the durable scheduling boundary instead of trying physical execution.
	result, err := (phase6SessionProductAdapter{session: session, terminals: store}).ExecutePresentation(context.Background(), phase6.CapabilitySnapshot{SnapshotID: "cadence-capabilities", SupportsMotion: true}, phase6.PresentationIntent{IntentID: "another-turn", MotionCue: "MOTION_CUE_ATTEND"}, phase6.ExecutionRef{Scope: scope, OutputSegmentID: "assistant:next-turn", Generation: 1, StartedUnixMS: time.Now().UnixMilli()})
	if err != nil || result.Terminal.Status != phase6.TerminalStatusSkipped || result.Terminal.ReasonCode != "presentation_repeat_merged" {
		t.Fatalf("repeat receipt=%#v err=%v", result.Terminal, err)
	}
}
