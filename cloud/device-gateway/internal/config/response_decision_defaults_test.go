package config

import "testing"

func TestResponseDecisionDefaultsAndOverrides(t *testing.T) {
	const endpoint = "http://8.163.55.65:21783/context-turn-taking/v1/fast-decide"
	for _, tc := range []struct{ name, presetProvider, presetEndpoint, envProvider, envEndpoint, wantProvider, wantEndpoint string }{
		{name: "defaults", wantProvider: "fastdecide", wantEndpoint: endpoint},
		{name: "disabled", envProvider: "disabled", wantProvider: "disabled", wantEndpoint: endpoint},
		{name: "custom_endpoint", envEndpoint: "http://fastdecide.test/decide", wantProvider: "fastdecide", wantEndpoint: "http://fastdecide.test/decide"},
		{name: "preset_config", presetProvider: "disabled", presetEndpoint: "http://file.test/decide", wantProvider: "disabled", wantEndpoint: "http://file.test/decide"},
		{name: "env_over_preset", presetProvider: "disabled", presetEndpoint: "http://file.test/decide", envProvider: "FASTDECIDE", envEndpoint: "http://env.test/decide", wantProvider: "fastdecide", wantEndpoint: "http://env.test/decide"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("DEVICE_GATEWAY_RESPONSE_DECISION_PROVIDER", tc.envProvider)
			t.Setenv("DEVICE_GATEWAY_FAST_DECIDE_ENDPOINT", tc.envEndpoint)
			cfg := defaultConfig()
			if tc.presetProvider != "" {
				cfg.Phase6Gateway.ResponseProvider = tc.presetProvider
			}
			if tc.presetEndpoint != "" {
				cfg.Phase6Gateway.FastDecideEndpoint = tc.presetEndpoint
			}
			if err := applyEnv(&cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.Phase6Gateway.ResponseProvider != tc.wantProvider || cfg.Phase6Gateway.FastDecideEndpoint != tc.wantEndpoint {
				t.Fatalf("provider=%q endpoint=%q", cfg.Phase6Gateway.ResponseProvider, cfg.Phase6Gateway.FastDecideEndpoint)
			}
		})
	}
}

func TestExplicitSAAStillRequiresCredentials(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_RESPONSE_DECISION_PROVIDER", "saa")
	t.Setenv("SAA_API_KEY", "")
	cfg := defaultConfig()
	if err := applyEnv(&cfg); err == nil {
		t.Fatal("SAA without credentials must fail")
	}
}

func TestEmptyResponseProviderFallsBackToFastDecide(t *testing.T) {
	clearConfigEnv(t)
	cfg := defaultConfig()
	cfg.Phase6Gateway.ResponseProvider = ""
	if err := applyEnv(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Phase6Gateway.ResponseProvider != "fastdecide" {
		t.Fatalf("provider=%q, want fastdecide", cfg.Phase6Gateway.ResponseProvider)
	}
}

func TestJevRequiresCredentials(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_RESPONSE_DECISION_PROVIDER", "jev")
	t.Setenv("DEVICE_GATEWAY_JEV_API_KEY", "")
	cfg := defaultConfig()
	if err := applyEnv(&cfg); err == nil {
		t.Fatal("missing Jev key accepted")
	}
	t.Setenv("DEVICE_GATEWAY_JEV_API_KEY", "test-key")
	if err := applyEnv(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Phase6Gateway.JevModel != "typesafe/jev-1.13" {
		t.Fatal("unexpected model")
	}
}
