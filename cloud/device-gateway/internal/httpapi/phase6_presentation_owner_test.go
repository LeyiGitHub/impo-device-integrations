package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	commonv1 "device-gateway/api/gen/canonical/common/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
	"google.golang.org/protobuf/types/known/structpb"
)

// Optional exported tools/list page lets the same assertions exercise the
// current Reachy Python catalog without making unit tests require that repo.
func sentenceOwnerCatalog(t *testing.T) map[string]MCPTool {
	t.Helper()
	raw := []byte(`{"tools":[
		{"name":"self.reachy.nod","inputSchema":{"type":"object"},"_meta":{"lifelike.presentation":{"owner":"sentence-expression.v1"},"lifelike.tool_policy":{"version":"v1","tier":"cold"}}},
		{"name":"self.reachy.shake_head","inputSchema":{"type":"object"},"_meta":{"lifelike.presentation":{"owner":"sentence-expression.v1"}}},
		{"name":"self.reachy.play_emotion","inputSchema":{"type":"object","properties":{"name":{"type":"string"}}},"_meta":{"lifelike.presentation":{"owner":"sentence-expression.v1"},"lifelike.tool_policy":{"version":"v1","tier":"hot"}}},
		{"name":"self.reachy.stop","inputSchema":{"type":"object"}},
		{"name":"ls.set_volume","inputSchema":{"type":"object"},"_meta":{"lifelike.tool_policy":{"version":"v1","tier":"hot"}}},
		{"name":"camera.capture","inputSchema":{"type":"object"}},
		{"name":"ls.built_in.present_feedback","inputSchema":{"type":"object"}}
	]}`)
	if path := os.Getenv("REACHY_MCP_CATALOG_FIXTURE"); path != "" {
		var err error
		raw, err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	var page map[string]any
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	tools, next, err := decodeMCPToolPage(page)
	if err != nil || next != "" {
		t.Fatal("expected complete fixture catalog", next, err)
	}
	result := make(map[string]MCPTool, len(tools))
	for _, tool := range tools {
		result[tool.Name] = tool
	}
	return result
}

func TestSentencePresentationOwnedToolsHaveOneModelEntry(t *testing.T) {
	owned := []string{"self.reachy.nod", "self.reachy.shake_head", "self.reachy.play_emotion"}
	for _, enabled := range []bool{false, true} {
		name := "legacy"
		if enabled {
			name = "sentence_negotiated"
		}
		t.Run(name, func(t *testing.T) {
			s, _, _, _, _, _ := sentenceEgressFixture(t)
			s.param.Presentation = fullSentenceAdvertisement(t)
			s.server.sentenceEgressEnabled = enabled
			tools := sentenceOwnerCatalog(t)
			for _, name := range owned {
				tool, ok := tools[name]
				if !ok || tool.Meta[devicePresentationMetaKey] == nil {
					t.Fatal("missing device ownership declaration", name)
				}
				if bindings := presentationBindingsFromTool(tool); len(bindings) != 0 {
					t.Fatal("ownership must not synthesize legacy emotion-to-action bindings", bindings)
				}
			}
			for _, name := range []string{"self.reachy.stop", "ls.set_volume", "camera.capture", "ls.built_in.present_feedback"} {
				tool, ok := tools[name]
				if !ok || tool.Meta[devicePresentationMetaKey] != nil {
					t.Fatal("unrelated/system tool wrongly owned", name)
				}
			}
			s.setMCPCatalog(tools, time.Now())
			catalog, err := s.server.deviceMCPCapabilitySnapshot(s)
			if err != nil {
				t.Fatal(err)
			}
			scope := phase6.Scope{TenantID: s.TenantID, DeviceID: s.DeviceID, SessionID: s.ID, ConnectionEpoch: 7}
			snapshot, err := (phase6SessionCapabilities{s}).Resolve(context.Background(), scope)
			if err != nil {
				t.Fatal(err)
			}
			wire := phase6CapabilitySnapshotPB(snapshot, scope)
			visible := map[string]bool{}
			for _, tool := range wire.Tools {
				visible[tool.Name] = true
			}
			for name := range tools {
				want := !enabled || !slices.Contains(owned, name)
				if visible[name] != want {
					t.Fatalf("canonical model tool %s visible=%v want=%v", name, visible[name], want)
				}
			}
			if snapshot.DeviceCatalogVersion != catalog.CatalogVersion || len(s.capabilitySnapshot().Tools) != len(tools) {
				t.Fatal("raw MCP/debug catalog was changed by model filtering")
			}
			if enabled {
				card, _ := s.sentenceCapabilityCard(7)
				if card == nil || !slices.Contains(card.SupportedOperations, "constraint:NOD") || !slices.Contains(card.SupportedOperations, "intent:AFFIRM") {
					t.Fatal("sentence path lost the nod capability", card)
				}
			}
			turn := phase6.RuntimeTurn{DeviceCapabilitySnapshot: snapshot, RunID: "run", TurnID: "turn",
				ConnectionEpoch: 7, ConnectionEpochToken: snapshot.ConnectionEpochToken}
			request := &gatewayv1.DeviceToolRequest{
				ActionId: "action", CallId: "call", ToolVersion: catalog.CatalogVersion, Arguments: &structpb.Struct{},
				CapabilitySnapshotId: snapshot.SnapshotID, CapabilitySnapshotSha256: snapshot.ContentSHA256,
				DeviceCatalogVersion: catalog.CatalogVersion,
				Execution:            &commonv1.ExecutionRef{RunId: "run", TurnId: "turn", ExecutionId: "execution", Generation: 1},
				RequestFence:         &commonv1.RevisionFence{ExpectedRevision: 1, ObservedRevision: 1, Generation: 1, FenceToken: "fence"},
			}
			for name := range tools {
				request.ToolName = name
				err := validatePhase6DeviceToolRequest(s, turn, request)
				if enabled && slices.Contains(owned, name) {
					if !errors.Is(err, phase6.ErrCapabilityMismatch) {
						t.Fatal("hidden tool bypassed pinned snapshot", name, err)
					}
				} else if err != nil {
					t.Fatal("ordinary/legacy tool blocked", name, err)
				}
			}
			// The metadata is part of the catalog fingerprint; old catalogs must
			// not retain permissions under the same version after rediscovery.
			withoutOwnership := make(map[string]MCPTool, len(tools))
			for name, tool := range tools {
				tool = cloneMCPTool(tool)
				delete(tool.Meta, devicePresentationMetaKey)
				withoutOwnership[name] = tool
			}
			if catalogVersion(s.ID, withoutOwnership) == catalog.CatalogVersion {
				t.Fatal("ownership change did not invalidate catalog version")
			}
		})
	}
}
