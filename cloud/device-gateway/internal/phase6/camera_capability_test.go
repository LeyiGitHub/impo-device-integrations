package phase6

import "testing"

func TestNegotiatedCameraToolsDeclareVisualOperations(t *testing.T) {
	for _, name := range []string{"camera.capture", "ls.built_in.take_photo", "camera_take_photo", "take_photo", "camera", "camera_capture", "ls_built_in_take_photo"} {
		t.Run(name, func(t *testing.T) {
			dto := (CapabilitySnapshot{DeviceTools: []DeviceToolDescriptor{{Name: name}}}).DTO(Scope{})
			for _, card := range dto.Capabilities {
				if card.CapabilityKey == "camera" && len(card.SupportedOperations) == 1 && card.SupportedOperations[0] == name {
					return
				}
			}
			t.Fatalf("negotiated photo tool %q is not available to Runtime visual selection: %+v", name, dto.Capabilities)
		})
	}
}

func TestUnrelatedToolsDoNotDeclareCamera(t *testing.T) {
	for _, name := range []string{"", "vendor.camera.capture", "vendor.preview_take_photo", "self.reachy.look"} {
		dto := (CapabilitySnapshot{DeviceTools: []DeviceToolDescriptor{{Name: name}}}).DTO(Scope{})
		for _, card := range dto.Capabilities {
			if card.CapabilityKey == "camera" {
				t.Fatalf("unrelated tool %q advertised camera support", name)
			}
		}
	}
}
