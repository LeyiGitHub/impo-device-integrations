package httpapi

import (
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
	"google.golang.org/protobuf/proto"
	"testing"
)

func TestDeviceToolModelExposure(t *testing.T) {
	cases := []struct {
		name string
		meta map[string]any
		want string
	}{
		{"legacy", nil, "cold"},
		{"hot", map[string]any{"lifelike.tool_policy": map[string]any{"version": "v1", "tier": "hot"}}, "hot"},
		{"cold", map[string]any{"lifelike.tool_policy": map[string]any{"version": "v1", "tier": "cold"}}, "cold"},
		{"unknown version", map[string]any{"lifelike.tool_policy": map[string]any{"version": "v2", "tier": "hot"}}, "cold"},
		{"malformed", map[string]any{"lifelike.tool_policy": "hot"}, "cold"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deviceToolModelExposure(tc.meta); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestDeviceToolExposureSurvivesCanonicalWire(t *testing.T) {
	snapshot := phase6.CapabilitySnapshot{DeviceTools: []phase6.DeviceToolDescriptor{{Name: "custom", ModelExposure: "hot", InputSchema: map[string]any{"type": "object"}}}}
	wire := phase6CapabilitySnapshotPB(snapshot, phase6.Scope{})
	data, err := proto.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	decoded := &gatewayv1.DeviceCapabilitySnapshot{}
	if err := proto.Unmarshal(data, decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Tools) != 1 || decoded.Tools[0].ModelExposure != "hot" {
		t.Fatalf("wire tools=%+v", decoded.Tools)
	}
}

func TestExposureChangeInvalidatesDeviceCatalogVersion(t *testing.T) {
	tools := map[string]MCPTool{"custom": {Name: "custom", Meta: map[string]any{"lifelike.tool_policy": map[string]any{"version": "v1", "tier": "cold"}}}}
	before := catalogVersion("session", tools)
	tools["custom"].Meta["lifelike.tool_policy"].(map[string]any)["tier"] = "hot"
	if before == catalogVersion("session", tools) {
		t.Fatal("tier change reused catalog version")
	}
}
