package httpapi

import (
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
	"testing"
)

func TestPhase6EmojiWireProjectionKeepsOriginalMetadata(t *testing.T) {
	wire := &gatewayv1.GatewayRuntimeEvent{Body: &gatewayv1.GatewayRuntimeEvent_TtsRequest{TtsRequest: &gatewayv1.TtsSynthesisRequest{Text: "恭喜！", OutputId: "main", OutputSegmentId: "main:2", OutputLane: gatewayv1.SpeechOutputLane_SPEECH_OUTPUT_LANE_MAIN, EmojiExpression: &gatewayv1.EmojiExpression{ContractVersion: phase6.EmojiExpressionVersion, Emoji: "🎉", MarkerId: "m", SourceEventSeq: 12, SourceTextSha256: "raw-hash", ValidUntilUnixMs: 1234, ParserVersion: phase6.EmojiParserVersion, MappingVersion: phase6.EmojiMappingVersion}}}}
	e, ok, err := phase6RuntimeEventFromGateway(wire, phase6.RuntimeTurn{RunID: "run", TurnID: "turn"})
	if err != nil || !ok || e.Emoji == nil || e.Emoji.Emoji != "🎉" || e.Emoji.SourceEventSeq != 12 || e.Emoji.ValidUntilUnixMS != 1234 || e.Output.OutputSegmentID != "main:2" || e.Output.Text != "恭喜！" {
		t.Fatal(e, err)
	}
}
