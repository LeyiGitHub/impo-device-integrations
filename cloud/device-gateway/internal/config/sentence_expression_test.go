package config

import "testing"

func TestSentenceExpressionRolloutExplicitAndStrict(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_PHASE6_SENTENCE_EXPRESSION_ENABLED", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Phase6Gateway.SentenceExpressionEnabled {
		t.Fatal("rollout enabled by default")
	}
	path := writeConfigFile(t, `{"phase6_gateway":{"sentence_expression_enabled":true}}`)
	t.Setenv("DEVICE_GATEWAY_CONFIG_FILE", path)
	cfg, err = Load()
	if err != nil || !cfg.Phase6Gateway.SentenceExpressionEnabled {
		t.Fatal("file", err)
	}
	t.Setenv("DEVICE_GATEWAY_PHASE6_SENTENCE_EXPRESSION_ENABLED", "false")
	cfg, err = Load()
	if err != nil || cfg.Phase6Gateway.SentenceExpressionEnabled {
		t.Fatal("env", err)
	}
	t.Setenv("DEVICE_GATEWAY_PHASE6_SENTENCE_EXPRESSION_ENABLED", "maybe")
	if _, err = Load(); err == nil {
		t.Fatal("invalid switch accepted")
	}
}
