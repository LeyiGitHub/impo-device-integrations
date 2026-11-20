package config

import (
	"slices"
	"testing"
)

func TestWakeRequiredDeviceScopeDefaultsAndEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_WAKE_REQUIRED_DEVICE_IDS", "")
	cfg, err := Load()
	if err != nil || len(cfg.Phase6Gateway.WakeRequiredDeviceIDs) != 0 {
		t.Fatalf("default must be off: %v", err)
	}
	t.Setenv("DEVICE_GATEWAY_WAKE_REQUIRED_DEVICE_IDS", " f17c0a1a033ed4ad , , second-device ")
	cfg, err = Load()
	if err != nil || !slices.Equal(cfg.Phase6Gateway.WakeRequiredDeviceIDs, []string{"f17c0a1a033ed4ad", "second-device"}) {
		t.Fatalf("scope did not load: %v", err)
	}
}

func TestContinuousDialogueDeviceScope(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_CONTINUOUS_DIALOGUE_DEVICE_IDS", "")
	cfg, err := Load()
	if err != nil || len(cfg.Phase6Gateway.ContinuousDialogueDeviceIDs) != 0 {
		t.Fatal("continuous dialogue must default off", err)
	}
	t.Setenv("DEVICE_GATEWAY_CONTINUOUS_DIALOGUE_DEVICE_IDS", " f17c0a1a033ed4ad , , second-device ")
	cfg, err = Load()
	if err != nil || !slices.Equal(cfg.Phase6Gateway.ContinuousDialogueDeviceIDs, []string{"f17c0a1a033ed4ad", "second-device"}) {
		t.Fatal("scope not loaded", err)
	}
}
