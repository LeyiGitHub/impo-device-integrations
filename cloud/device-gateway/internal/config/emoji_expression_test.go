package config

import "testing"

func TestEmojiExpressionRolloutExplicitAndStrict(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_PHASE6_EMOJI_EXPRESSION_ENABLED", "")
	cfg, err := Load()
	if err != nil || cfg.Phase6Gateway.EmojiExpressionEnabled {
		t.Fatal(cfg.Phase6Gateway.EmojiExpressionEnabled, err)
	}
	t.Setenv("DEVICE_GATEWAY_CONFIG_FILE", writeConfigFile(t, `{"phase6_gateway":{"emoji_expression_enabled":true}}`))
	cfg, err = Load()
	if err != nil || !cfg.Phase6Gateway.EmojiExpressionEnabled {
		t.Fatal(err)
	}
	t.Setenv("DEVICE_GATEWAY_PHASE6_EMOJI_EXPRESSION_ENABLED", "false")
	cfg, err = Load()
	if err != nil || cfg.Phase6Gateway.EmojiExpressionEnabled {
		t.Fatal(err)
	}
	t.Setenv("DEVICE_GATEWAY_PHASE6_EMOJI_EXPRESSION_ENABLED", "maybe")
	if _, err = Load(); err == nil {
		t.Fatal("invalid rollout accepted")
	}
}
