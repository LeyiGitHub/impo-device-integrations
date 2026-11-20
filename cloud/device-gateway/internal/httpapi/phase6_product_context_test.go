package httpapi

import (
	"testing"

	"device-gateway/internal/phase6"
)

func TestPhase6GatewayTurnCarriesRegisteredProductForControl(t *testing.T) {
	for _, product := range []string{"example-product", "another-product", ""} {
		t.Run(product, func(t *testing.T) {
			turn := phase6.RuntimeTurn{
				TenantID: "tenant-a", SubjectID: "subject-a", DeviceID: "device-a", SessionID: "session-a",
				Text: "hello", TextSHA256: "hash", AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1,
				DeviceCapabilitySnapshot: phase6.CapabilitySnapshot{ProductID: product},
			}
			command, err := phase6GatewayTurnCommand(turn, "runtime-workload", 12345, false)
			if err != nil {
				t.Fatal(err)
			}
			ctx := command.GetContext()
			if ctx.GetBaggage()["product_id"] != product || ctx.GetTenantId() != turn.TenantID ||
				ctx.GetSubjectId() != turn.SubjectID || ctx.GetDeviceId() != turn.DeviceID ||
				ctx.GetSessionId() != turn.SessionID || ctx.GetDeadlineUnixMs() != 12345 {
				t.Fatalf("registered product or existing request identity lost: %v", ctx)
			}
		})
	}
}
