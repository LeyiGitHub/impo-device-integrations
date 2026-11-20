package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
)

func TestPCMStreamPrefetchRequiresExplicitDevices(t *testing.T) {
	t.Setenv("DEVICE_GATEWAY_PCM_STREAM_PREFETCH_DEVICE_IDS", "")
	if len(LoadFromEnv().PCMStreamPrefetchDeviceIDs) != 0 {
		t.Fatal("prefetch enabled by default")
	}
	t.Setenv("DEVICE_GATEWAY_PCM_STREAM_PREFETCH_DEVICE_IDS", " target , other , ")
	got := LoadFromEnv().PCMStreamPrefetchDeviceIDs
	if len(got) != 2 || got[0] != "target" || got[1] != "other" {
		t.Fatalf("prefetch device scope=%v", got)
	}
}

func TestLoadFileOverridesDefaults(t *testing.T) {
	clearConfigEnv(t)
	path := writeConfigFile(t, `{
  "addr": "127.0.0.1:19090",
  "public_base_url": "https://file.example/",
  "binding": {
    "tenant_id": "tenant_file",
    "product_id": "product_file",
    "device_id": "device_file",
    "robot_device_id": "robot_file"
  },
  "token_signing_key": "file-token-signing-key",
  "token_ttl_seconds": 90,
  "curtime_skew_seconds": 30,
  "allow_insecure_registered_device_auth": true,
  "accept_expired_robot_tokens": true,
  "force_continuous_interaction": true,
  "agent_service_url": "http://agent.example/",
  "consumer_service_url": "http://consumer.example/",
	"default_tts_voice_id": "file-voice",
	"auto_bind_consumer_device": true,
  "audio_vad_url": "http://turn-detector.example/",
	"easy_turn_v2_url": "wss://easy-turn.example/v2/realtime/",
  "emoji_search_base_url": "http://iconify.example/",
  "emoji_search_timeout_seconds": 6,
  "wake_word_resource_base_url": "https://api.listenai.example/",
  "wake_word_resource_timeout_seconds": 9,
	  "websocket_ping_interval_seconds": 20,
	  "websocket_pong_timeout_seconds": 65,
	  "websocket_resume_grace_seconds": 25,
  "ico_decode_timeout_seconds": 4,
  "log_level": "warn",
  "internal_token": "file-internal-token"
}`)
	t.Setenv("DEVICE_GATEWAY_CONFIG_FILE", path)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Addr != "127.0.0.1:19090" {
		t.Fatalf("Addr = %q, want file value", cfg.Addr)
	}
	if cfg.PublicBaseURL != "https://file.example" {
		t.Fatalf("PublicBaseURL = %q, want trimmed file value", cfg.PublicBaseURL)
	}
	if cfg.Binding.TenantID != "tenant_file" || cfg.Binding.ProductID != "product_file" || cfg.Binding.DeviceID != "device_file" {
		t.Fatalf("Binding = %+v, want file identity values", cfg.Binding)
	}
	if cfg.Binding.RobotDeviceID != "robot_file" {
		t.Fatalf("RobotDeviceID = %q, want file robot device ID", cfg.Binding.RobotDeviceID)
	}
	if cfg.TokenSigningKey != "file-token-signing-key" {
		t.Fatal("token signing key should come from the file")
	}
	if cfg.TokenTTL != 90*time.Second || cfg.CurtimeSkew != 30*time.Second {
		t.Fatalf("durations = %s/%s, want file values", cfg.TokenTTL, cfg.CurtimeSkew)
	}
	if !cfg.AcceptExpiredRobotTokens {
		t.Fatal("AcceptExpiredRobotTokens = false, want file value")
	}
	if !cfg.AllowInsecureRegisteredDeviceAuth {
		t.Fatal("AllowInsecureRegisteredDeviceAuth = false, want file value")
	}
	if !cfg.ForceContinuousInteraction {
		t.Fatal("ForceContinuousInteraction = false, want file value")
	}
	if cfg.ICODecodeTimeout != 4*time.Second || cfg.LogLevel != "warn" {
		t.Fatalf("decoder timeout/log level = %s/%q", cfg.ICODecodeTimeout, cfg.LogLevel)
	}
	if cfg.InternalToken != "file-internal-token" {
		t.Fatalf("InternalToken = %q, want file value", cfg.InternalToken)
	}
	if cfg.AgentServiceURL != "http://agent.example" || cfg.ConsumerServiceURL != "http://consumer.example" {
		t.Fatalf("service urls = %q/%q, want trimmed file values", cfg.AgentServiceURL, cfg.ConsumerServiceURL)
	}
	if cfg.DefaultTTSVoiceID != "file-voice" {
		t.Fatalf("DefaultTTSVoiceID = %q, want file value", cfg.DefaultTTSVoiceID)
	}
	if !cfg.AutoBindConsumerDevice {
		t.Fatal("AutoBindConsumerDevice = false, want file value")
	}
	if cfg.AudioVADURL != "http://turn-detector.example" {
		t.Fatalf("AudioVADURL = %q, want trimmed file value", cfg.AudioVADURL)
	}
	if cfg.EasyTurnV2URL != "wss://easy-turn.example/v2/realtime" {
		t.Fatalf("EasyTurnV2URL = %q, want trimmed file value", cfg.EasyTurnV2URL)
	}
	if cfg.EmojiSearchBaseURL != "http://iconify.example" || cfg.EmojiSearchTimeout != 6*time.Second {
		t.Fatalf("emoji search config = %q/%s", cfg.EmojiSearchBaseURL, cfg.EmojiSearchTimeout)
	}
	if cfg.WakeWordResourceBaseURL != "https://api.listenai.example" || cfg.WakeWordResourceTimeout != 9*time.Second {
		t.Fatalf("wake word resource config = %q/%s", cfg.WakeWordResourceBaseURL, cfg.WakeWordResourceTimeout)
	}
	if cfg.WebSocketPingInterval != 20*time.Second || cfg.WebSocketPongTimeout != 65*time.Second || cfg.WebSocketResumeGrace != 25*time.Second {
		t.Fatalf("websocket liveness config = %s/%s/%s", cfg.WebSocketPingInterval, cfg.WebSocketPongTimeout, cfg.WebSocketResumeGrace)
	}
	if !cfg.AgentRuntime.Enabled || cfg.AgentRuntime.Address != DefaultAgentRuntimeAddress || cfg.AgentRuntime.ContractVersion != DefaultAgentContract ||
		cfg.AgentRuntime.OpenAttempts != DefaultAgentOpenAttempts || cfg.AgentRuntime.CircuitThreshold != DefaultAgentCircuitThreshold || cfg.AgentRuntime.CircuitCooldown != DefaultAgentCircuitCooldown ||
		cfg.AgentRuntime.SemanticEOUContinuationGap != DefaultAgentSemanticEOUContinuationGap {
		t.Fatalf("Agent defaults = %+v", cfg.AgentRuntime)
	}
}

func TestLoadEnvironmentOverridesFile(t *testing.T) {
	clearConfigEnv(t)
	path := writeConfigFile(t, `{
  "binding": {
    "product_id": "product_file",
    "device_id": "device_file",
    "robot_device_id": "robot_file"
  }
}`)
	t.Setenv("DEVICE_GATEWAY_CONFIG_FILE", path)
	t.Setenv("DEVICE_GATEWAY_PUBLIC_BASE_URL", "https://gateway.env.example/")
	t.Setenv("DEVICE_GATEWAY_PRODUCT_ID", "product_env")
	t.Setenv("DEVICE_GATEWAY_DEVICE_ID", "device_env")
	t.Setenv("DEVICE_GATEWAY_ROBOT_DEVICE_ID", "robot_env")
	t.Setenv("DEVICE_GATEWAY_TOKEN_SIGNING_KEY", "token-signing-key-env")
	t.Setenv("DEVICE_GATEWAY_CONSUMER_SERVICE_URL", "http://consumer.env")
	t.Setenv("DEVICE_GATEWAY_DEFAULT_TTS_VOICE_ID", "env-voice")
	t.Setenv("DEVICE_GATEWAY_AUTO_BIND_CONSUMER_DEVICE", "true")
	t.Setenv("DEVICE_GATEWAY_AUDIO_VAD_URL", "http://turn-detector.env/")
	t.Setenv("DEVICE_GATEWAY_EASY_TURN_V2_URL", "wss://easy-turn.env/v2/realtime/")
	t.Setenv("DEVICE_GATEWAY_FORCE_CONTINUOUS_INTERACTION", "true")
	t.Setenv("DEVICE_GATEWAY_EMOJI_SEARCH_BASE_URL", "http://iconify.env/")
	t.Setenv("DEVICE_GATEWAY_EMOJI_SEARCH_TIMEOUT_SECONDS", "8")
	t.Setenv("DEVICE_GATEWAY_WAKE_WORD_RESOURCE_BASE_URL", "https://api.listenai.env/")
	t.Setenv("DEVICE_GATEWAY_WAKE_WORD_RESOURCE_TIMEOUT_SECONDS", "11")
	t.Setenv("DEVICE_GATEWAY_WEBSOCKET_PING_INTERVAL_SECONDS", "15")
	t.Setenv("DEVICE_GATEWAY_WEBSOCKET_PONG_TIMEOUT_SECONDS", "45")
	t.Setenv("DEVICE_GATEWAY_WEBSOCKET_RESUME_GRACE_SECONDS", "12")
	t.Setenv("DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Binding.ProductID != "product_env" || cfg.Binding.DeviceID != "device_env" || cfg.Binding.RobotDeviceID != "robot_env" {
		t.Fatalf("Binding = %+v, want environment overrides", cfg.Binding)
	}
	if cfg.PublicBaseURL != "https://gateway.env.example" {
		t.Fatalf("PublicBaseURL = %q, want trimmed environment override", cfg.PublicBaseURL)
	}
	if cfg.TokenSigningKey != "token-signing-key-env" {
		t.Fatalf("TokenSigningKey = %q, want environment override", cfg.TokenSigningKey)
	}
	if cfg.ConsumerServiceURL != "http://consumer.env" {
		t.Fatalf("ConsumerServiceURL = %q, want environment override", cfg.ConsumerServiceURL)
	}
	if cfg.DefaultTTSVoiceID != "env-voice" {
		t.Fatalf("DefaultTTSVoiceID = %q, want environment override", cfg.DefaultTTSVoiceID)
	}
	if !cfg.AutoBindConsumerDevice {
		t.Fatal("AutoBindConsumerDevice = false, want environment override")
	}
	if cfg.AudioVADURL != "http://turn-detector.env" {
		t.Fatalf("AudioVADURL = %q, want environment override", cfg.AudioVADURL)
	}
	if cfg.EasyTurnV2URL != "wss://easy-turn.env/v2/realtime" {
		t.Fatalf("EasyTurnV2URL = %q, want environment override", cfg.EasyTurnV2URL)
	}
	if !cfg.ForceContinuousInteraction {
		t.Fatal("ForceContinuousInteraction = false, want environment override")
	}
	if cfg.EmojiSearchBaseURL != "http://iconify.env" || cfg.EmojiSearchTimeout != 8*time.Second {
		t.Fatalf("emoji search config = %q/%s, want environment override", cfg.EmojiSearchBaseURL, cfg.EmojiSearchTimeout)
	}
	if cfg.WakeWordResourceBaseURL != "https://api.listenai.env" || cfg.WakeWordResourceTimeout != 11*time.Second {
		t.Fatalf("wake word resource config = %q/%s, want environment override", cfg.WakeWordResourceBaseURL, cfg.WakeWordResourceTimeout)
	}
	if cfg.WebSocketPingInterval != 15*time.Second || cfg.WebSocketPongTimeout != 45*time.Second || cfg.WebSocketResumeGrace != 12*time.Second {
		t.Fatalf("websocket liveness config = %s/%s/%s, want environment override", cfg.WebSocketPingInterval, cfg.WebSocketPongTimeout, cfg.WebSocketResumeGrace)
	}
	if !cfg.AllowInsecureRegisteredDeviceAuth {
		t.Fatal("AllowInsecureRegisteredDeviceAuth = false, want environment override")
	}
}

func TestLoadDotEnvSuppliesLocalConfiguration(t *testing.T) {
	clearConfigEnv(t)
	envPath := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envPath, []byte(`
# Local Gateway settings
export AGENT_MYSQL_DSN='dotenv_user:dotenv_pass@tcp(mysql:3306)/platform?parseTime=true&loc=UTC'
DEVICE_GATEWAY_LOG_LEVEL=debug
DEVICE_GATEWAY_AGENT_ENABLED=false
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEVICE_GATEWAY_ENV_FILE", envPath)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DeviceRegistry.MySQLDSN != "dotenv_user:dotenv_pass@tcp(mysql:3306)/platform?parseTime=true&loc=UTC" {
		t.Fatalf("MySQLDSN = %q, want dotenv value", cfg.DeviceRegistry.MySQLDSN)
	}
	if cfg.LogLevel != "debug" || cfg.AgentRuntime.Enabled {
		t.Fatalf("dotenv settings not applied: log=%q agent_enabled=%t", cfg.LogLevel, cfg.AgentRuntime.Enabled)
	}
	if value := os.Getenv("AGENT_MYSQL_DSN"); value != "" {
		t.Fatalf("dotenv value leaked into process environment after Load: %q", value)
	}
}

func TestLoadProcessEnvironmentOverridesDotEnv(t *testing.T) {
	clearConfigEnv(t)
	envPath := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envPath, []byte("DEVICE_GATEWAY_LOG_LEVEL=warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEVICE_GATEWAY_ENV_FILE", envPath)
	t.Setenv("DEVICE_GATEWAY_LOG_LEVEL", "error")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogLevel != "error" {
		t.Fatalf("LogLevel = %q, want process environment value", cfg.LogLevel)
	}
}

func TestLoadRequiresExplicitDotEnvFile(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_ENV_FILE", filepath.Join(t.TempDir(), "missing.env"))

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want missing dotenv error")
	}
}

func TestLoadRejectsMalformedDotEnvFile(t *testing.T) {
	clearConfigEnv(t)
	envPath := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envPath, []byte("MALFORMED_LINE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEVICE_GATEWAY_ENV_FILE", envPath)

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want malformed dotenv error")
	}
}

func TestLoadDeviceRegistryUsesAgentServiceDSNCompatibilityAlias(t *testing.T) {
	clearConfigEnv(t)
	path := writeConfigFile(t, `{
  "device_registry": {
    "mysql_dsn": "file_user:file_pass@tcp(mysql:3306)/platform?parseTime=true&loc=UTC",
    "lookup_timeout_seconds": 7,
    "stale_binding_ttl_seconds": 120
  }
}`)
	t.Setenv("DEVICE_GATEWAY_CONFIG_FILE", path)
	t.Setenv("AGENT_MYSQL_DSN", "agent_user:agent_pass@tcp(mysql:3306)/platform?parseTime=true&loc=UTC")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DeviceRegistry.MySQLDSN != "agent_user:agent_pass@tcp(mysql:3306)/platform?parseTime=true&loc=UTC" || cfg.DeviceRegistry.LookupTimeout != 7*time.Second || cfg.DeviceRegistry.StaleBindingTTL != 2*time.Minute {
		t.Fatalf("device registry = %+v", cfg.DeviceRegistry)
	}
}

func TestLoadDeviceRegistryDerivesDSNFromPlatformDatabaseEnv(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DB_URL", "jdbc:mysql://mysql.internal:3306/platform_dev?useUnicode=true&characterEncoding=utf8&useSSL=false")
	t.Setenv("DB_USERNAME", "platform_user")
	t.Setenv("DB_PASSWORD", "platform:pass@word")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	driverConfig, err := mysqldriver.ParseDSN(cfg.DeviceRegistry.MySQLDSN)
	if err != nil {
		t.Fatalf("parse derived DSN: %v", err)
	}
	if driverConfig.User != "platform_user" || driverConfig.Passwd != "platform:pass@word" || driverConfig.Addr != "mysql.internal:3306" || driverConfig.DBName != "platform_dev" {
		t.Fatalf("derived MySQL config = %+v", driverConfig)
	}
}

func TestLoadAgentResilienceEnvironmentOverrides(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_AGENT_OPEN_ATTEMPTS", "4")
	t.Setenv("DEVICE_GATEWAY_AGENT_CIRCUIT_BREAKER_THRESHOLD", "5")
	t.Setenv("DEVICE_GATEWAY_AGENT_CIRCUIT_BREAKER_COOLDOWN_SECONDS", "9")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgentRuntime.OpenAttempts != 4 || cfg.AgentRuntime.CircuitThreshold != 5 || cfg.AgentRuntime.CircuitCooldown != 9*time.Second {
		t.Fatalf("Agent resilience config = %+v", cfg.AgentRuntime)
	}
}

func TestLoadPhase6GatewayEnvironmentOverrides(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_PHASE6_MODE", "shadow")
	t.Setenv("DEVICE_GATEWAY_PHASE6_MYSQL_DSN", "phase6:secret@tcp(mysql:3306)/gateway?parseTime=true")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_ADDRESS", "speech.phase6.test:19092")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_SECURITY_MODE", "mtls")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_CA_FILE", "/certs/speech-identity-ca.pem")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_CERT_FILE", "/certs/gateway-client.pem")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_KEY_FILE", "/certs/gateway-client.key")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_SERVER_NAME", "speech-identity.internal")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS", "synthesis.phase6.test:19093")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_SECURITY_MODE", "mesh")
	t.Setenv("DEVICE_GATEWAY_PHASE6_GATEWAY_INSTANCE_ID", "gateway-phase6-test")
	t.Setenv("DEVICE_GATEWAY_PHASE6_REQUEST_TIMEOUT_SECONDS", "3")
	t.Setenv("DEVICE_GATEWAY_PHASE6_TURN_TIMEOUT_SECONDS", "75")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_URL", "https://turn-detector.test")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_API_TOKEN", "detector-token")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_TIMEOUT_MS", "275")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_WEAK_HOLD_MS", "900")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_STRONG_HOLD_MS", "1700")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_HOLD_MAX_MS", "3200")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Phase6Gateway.Enabled() || cfg.Phase6Gateway.Cutover() ||
		cfg.Phase6Gateway.MySQLDSN != "phase6:secret@tcp(mysql:3306)/gateway?parseTime=true" ||
		cfg.Phase6Gateway.SpeechIdentityAddress != "speech.phase6.test:19092" ||
		cfg.Phase6Gateway.SpeechIdentitySecurity.Mode != Phase6GRPCSecurityMTLS ||
		cfg.Phase6Gateway.SpeechIdentitySecurity.CAFile != "/certs/speech-identity-ca.pem" ||
		cfg.Phase6Gateway.SpeechIdentitySecurity.CertificateFile != "/certs/gateway-client.pem" ||
		cfg.Phase6Gateway.SpeechIdentitySecurity.PrivateKeyFile != "/certs/gateway-client.key" ||
		cfg.Phase6Gateway.SpeechIdentitySecurity.ServerName != "speech-identity.internal" ||
		cfg.Phase6Gateway.SpeechSynthesisAddress != "synthesis.phase6.test:19093" ||
		cfg.Phase6Gateway.SpeechSynthesisSecurity.Mode != Phase6GRPCSecurityMesh ||
		cfg.Phase6Gateway.GatewayInstanceID != "gateway-phase6-test" ||
		cfg.Phase6Gateway.RequestTimeout != 3*time.Second ||
		cfg.Phase6Gateway.TurnTimeout != 75*time.Second ||
		cfg.Phase6Gateway.SemanticEOUURL != "https://turn-detector.test" ||
		cfg.Phase6Gateway.SemanticEOUAPIToken != "detector-token" ||
		cfg.Phase6Gateway.SemanticEOUTimeout != 275*time.Millisecond ||
		cfg.Phase6Gateway.SemanticEOUWeakHold != 900*time.Millisecond ||
		cfg.Phase6Gateway.SemanticEOUStrongHold != 1700*time.Millisecond ||
		cfg.Phase6Gateway.SemanticEOUHoldMax != 3200*time.Millisecond {
		t.Fatalf("Phase6Gateway = %+v, want normalized environment overrides", cfg.Phase6Gateway)
	}
}

func TestLoadRejectsEnabledPhase6WithoutDurableMySQL(t *testing.T) {
	clearConfigEnv(t)
	envPath := filepath.Join(t.TempDir(), "empty.env")
	if err := os.WriteFile(envPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEVICE_GATEWAY_ENV_FILE", envPath)
	t.Setenv("DEVICE_GATEWAY_PHASE6_MODE", "shadow")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "phase6_gateway.mysql_dsn") {
		t.Fatalf("Load() error = %v, want missing durable Phase6 MySQL DSN", err)
	}
}

func TestLoadRejectsPhase6CutoverWithoutRealGRPCEndpoints(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_PHASE6_MODE", "cutover")
	t.Setenv("DEVICE_GATEWAY_PHASE6_MYSQL_DSN", "phase6:secret@tcp(mysql:3306)/gateway?parseTime=true")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_SECURITY_MODE", "mesh")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_SECURITY_MODE", "mesh")

	_, err := Load()
	if err == nil {
		t.Fatal("Load() error = nil, want cutover fail closed without Speech gRPC endpoints")
	}
	if !strings.Contains(err.Error(), "speech_identity_grpc_address") {
		t.Fatalf("Load() error = %v, want missing speech identity endpoint", err)
	}
}

func TestLoadRejectsPhase6CutoverWithInsecureSpeechGRPC(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_PHASE6_MODE", "cutover")
	t.Setenv("DEVICE_GATEWAY_PHASE6_MYSQL_DSN", "phase6:secret@tcp(mysql:3306)/gateway?parseTime=true")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_ADDRESS", "speech.test:19088")
	t.Setenv("DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS", "tts.test:19089")

	_, err := Load()
	if err == nil {
		t.Fatal("Load() error = nil, want cutover fail closed for insecure Speech gRPC")
	}
	if !strings.Contains(err.Error(), "speech_identity grpc security") {
		t.Fatalf("Load() error = %v, want speech identity security mode rejection", err)
	}
}

func TestLoadRejectsInvalidPhase6GatewayMode(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_PHASE6_MODE", "enabled")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want invalid Phase6 mode rejection")
	}
}

func TestLoadRejectsInvalidConfigFile(t *testing.T) {
	clearConfigEnv(t)
	path := writeConfigFile(t, `{"unknown_setting": true}`)
	t.Setenv("DEVICE_GATEWAY_CONFIG_FILE", path)

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want unknown-field error")
	}
}

func TestLoadRejectsInvalidAudioVADURL(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_AUDIO_VAD_URL", "file:///tmp/turn-detector")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want invalid Audio VAD URL rejection")
	}
}

func TestLoadRejectsInvalidEasyTurnV2URL(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_EASY_TURN_V2_URL", "https://easy-turn.example/v2/realtime")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want invalid Easy-Turn V2 URL rejection")
	}
}

func TestLoadRequiresExplicitConfigFile(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_CONFIG_FILE", filepath.Join(t.TempDir(), "missing.json"))

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want missing-file error")
	}
}

func TestLoadFromEnvKeepsExistingDefaults(t *testing.T) {
	clearConfigEnv(t)

	cfg := LoadFromEnv()
	if cfg.Addr != DefaultAddr || cfg.Binding.DeviceID != "" {
		t.Fatalf("defaults = addr %q device %q", cfg.Addr, cfg.Binding.DeviceID)
	}
	if cfg.Binding.RobotDeviceID != "" || cfg.TokenSigningKey != "" {
		t.Fatal("derived defaults changed")
	}
	if cfg.Environment != EnvironmentDev {
		t.Fatalf("Environment = %q, want %q", cfg.Environment, EnvironmentDev)
	}
}

func TestLoadDebugTokenFromEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_DEBUG_TOKEN", "test-debug-token")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DebugToken != "test-debug-token" {
		t.Fatalf("DebugToken = %q, want environment value", cfg.DebugToken)
	}
}

func TestLoadInternalTokenFromEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_INTERNAL_TOKEN", "test-internal-token")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.InternalToken != "test-internal-token" {
		t.Fatalf("InternalToken = %q, want environment value", cfg.InternalToken)
	}
}

func TestLoadConsumerAuthorityUsesOnlyExplicitConsumerCredential(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_CONSUMER_INTERNAL_TOKEN", "")
	t.Setenv("DEVICE_GATEWAY_INTERNAL_TOKEN", "gateway-own-test-token")
	t.Setenv("DEVICE_GATEWAY_DEBUG_TOKEN", "debug-test-token")
	cfg, err := Load()
	if err != nil || cfg.ConsumerInternalToken != "" {
		t.Fatal("Consumer authority must not inherit another role's credential")
	}
	t.Setenv("DEVICE_GATEWAY_CONSUMER_INTERNAL_TOKEN", "consumer-authority-test-token")
	cfg, err = Load()
	if err != nil || cfg.ConsumerInternalToken != "consumer-authority-test-token" {
		t.Fatal("explicit Consumer internal credential not loaded")
	}
}

func TestLoadDevConsoleEnablementFromEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_DEV_CONSOLE_ENABLED", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.DevConsoleEnabled {
		t.Fatal("DevConsoleEnabled = false, want environment value")
	}
}

func TestLoadDevConsoleSharedCanvasFromEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_DEV_CONSOLE_SHARED_CANVAS_URL", "http://192.168.31.148:8789/")
	t.Setenv("DEVICE_GATEWAY_SHARED_CANVAS_DEVICE_ID", "reachy-mini-test")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DevConsoleSharedCanvasURL != "http://192.168.31.148:8789" {
		t.Fatalf("Shared Canvas URL = %q", cfg.DevConsoleSharedCanvasURL)
	}
	if cfg.SharedCanvasDeviceID != "reachy-mini-test" {
		t.Fatalf("Shared Canvas device ID = %q", cfg.SharedCanvasDeviceID)
	}
}

func TestLoadXiaozhiOTABootstrapEnablementFromEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_XIAOZHI_OTA_BOOTSTRAP_ENABLED", "true")
	t.Setenv("DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN", "test-bootstrap-token")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.XiaozhiOTABootstrapEnabled {
		t.Fatal("XiaozhiOTABootstrapEnabled = false, want environment value")
	}
	if cfg.XiaozhiDevBootstrapToken != "test-bootstrap-token" {
		t.Fatal("XiaozhiDevBootstrapToken did not load from environment")
	}
}

func TestLoadIToyViewerURLFromEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_ITOY_VIEWER_URL", "https://viewer.example.test/itoy-embed")
	t.Setenv("DEVICE_GATEWAY_ITOY_VIEWER_UPSTREAM_URL", "http://127.0.0.1:3000")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IToyViewerURL != "https://viewer.example.test/itoy-embed" {
		t.Fatalf("IToyViewerURL = %q, want environment value", cfg.IToyViewerURL)
	}
	if cfg.IToyViewerUpstreamURL != "http://127.0.0.1:3000" {
		t.Fatalf("IToyViewerUpstreamURL = %q, want environment value", cfg.IToyViewerUpstreamURL)
	}
}

func TestApplyFileConfiguresHTTPSListener(t *testing.T) {
	cfg := defaultConfig()
	if err := applyFile(&cfg, fileConfig{
		HTTPSAddr:            "0.0.0.0:18443",
		HTTPSCertificateFile: "/tmp/device-gateway-cert.pem",
		HTTPSPrivateKeyFile:  "/tmp/device-gateway-key.pem",
	}); err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPSAddr != "0.0.0.0:18443" || cfg.HTTPSCertificateFile != "/tmp/device-gateway-cert.pem" || cfg.HTTPSPrivateKeyFile != "/tmp/device-gateway-key.pem" {
		t.Fatalf("HTTPS listener = %+v, want configured certificate listener", cfg)
	}
}

func TestLoadRejectsIncompleteHTTPSListener(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_HTTPS_ADDR", "0.0.0.0:18443")
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want incomplete HTTPS listener rejection")
	}
}

func TestLoadRejectsHTTPSListenerOnHTTPAddress(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_HTTPS_ADDR", DefaultAddr)
	t.Setenv("DEVICE_GATEWAY_HTTPS_CERT_FILE", "/tmp/device-gateway-cert.pem")
	t.Setenv("DEVICE_GATEWAY_HTTPS_KEY_FILE", "/tmp/device-gateway-key.pem")
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want conflicting HTTP/HTTPS listener rejection")
	}
}

func TestLoadAcceptsExpectedEnvironmentValues(t *testing.T) {
	for _, environment := range []string{EnvironmentDev, EnvironmentTest, EnvironmentProd} {
		t.Run(environment, func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("DEVICE_GATEWAY_ENV", environment)
			if environment == EnvironmentProd {
				t.Setenv("DEVICE_GATEWAY_AGENT_ENABLED", "false")
				t.Setenv("DEVICE_GATEWAY_INTERNAL_TOKEN", "production-internal-token")
			}
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Environment != environment {
				t.Fatalf("Environment = %q, want %q", cfg.Environment, environment)
			}
		})
	}
}

func TestLoadRejectsProductionWithoutInternalToken(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_ENV", EnvironmentProd)
	t.Setenv("DEVICE_GATEWAY_AGENT_ENABLED", "false")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want production internal token error")
	}
}

func TestLoadRejectsInsecureRegisteredDeviceAuthInProduction(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_ENV", EnvironmentProd)
	t.Setenv("DEVICE_GATEWAY_AGENT_ENABLED", "false")
	t.Setenv("DEVICE_GATEWAY_INTERNAL_TOKEN", "production-internal-token")
	t.Setenv("DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH", "true")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want insecure registered-device auth production error")
	}
}

func TestLoadRejectsProductionAgentWithoutMTLS(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_ENV", EnvironmentProd)
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want production Agent mTLS error")
	}
}

func TestLoadRejectsUnknownEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("DEVICE_GATEWAY_ENV", "staging")
	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want invalid environment error")
	}
}

func TestRepositoryConfigIsValid(t *testing.T) {
	cfg, err := loadFile(filepath.Join("..", "..", DefaultConfigPath), true)
	if err != nil {
		t.Fatalf("load repository config: %v", err)
	}
	finalize(&cfg)
	if cfg.Binding.ProductID != "" || cfg.Binding.DeviceID != "" || cfg.Binding.RobotDeviceID != "" {
		t.Fatalf("repository config must not contain a fixed device binding: %+v", cfg.Binding)
	}
	if cfg.PublicBaseURL != "" {
		t.Fatalf("repository config must not contain a fixed public base URL, got %q", cfg.PublicBaseURL)
	}
}

func writeConfigFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"DEVICE_GATEWAY_PHASE6_SENTENCE_EXPRESSION_ENABLED",
		"DEVICE_GATEWAY_ENV_FILE",
		"DEVICE_GATEWAY_CONFIG_FILE",
		"DEVICE_GATEWAY_ADDR", "PORT_ADDR",
		"DEVICE_GATEWAY_HTTPS_ADDR", "DEVICE_GATEWAY_HTTPS_CERT_FILE", "DEVICE_GATEWAY_HTTPS_KEY_FILE",
		"DEVICE_GATEWAY_PUBLIC_BASE_URL", "PUBLIC_BASE_URL",
		"DEVICE_GATEWAY_TENANT_ID", "TENANT_ID",
		"DEVICE_GATEWAY_PRODUCT_ID", "PRODUCT_ID",
		"DEVICE_GATEWAY_DEVICE_ID", "CANONICAL_DEVICE_ID", "DEVICE_ID",
		"DEVICE_GATEWAY_ROBOT_DEVICE_ID", "ROBOT_DEVICE_ID",
		"DEVICE_GATEWAY_MYSQL_DSN", "AGENT_MYSQL_DSN", "DB_URL", "DB_USERNAME", "DB_PASSWORD", "DEVICE_GATEWAY_DEVICE_LOOKUP_TIMEOUT_SECONDS",
		"DEVICE_GATEWAY_TOKEN_SIGNING_KEY",
		"DEVICE_GATEWAY_TOKEN_TTL_SECONDS",
		"DEVICE_GATEWAY_CURTIME_SKEW_SECONDS",
		"DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH",
		"DEVICE_GATEWAY_ACCEPT_EXPIRED_ROBOT_TOKENS",
		"DEVICE_GATEWAY_FORCE_CONTINUOUS_INTERACTION",
		"DEVICE_GATEWAY_DEFAULT_TTS_VOICE_ID",
		"DEVICE_GATEWAY_ICO_DECODE_CMD",
		"DEVICE_GATEWAY_ICO_DECODE_TIMEOUT_SECONDS",
		"DEVICE_GATEWAY_LOG_LEVEL",
		"DEVICE_GATEWAY_ENV",
		"DEVICE_GATEWAY_DEBUG_TOKEN",
		"DEVICE_GATEWAY_INTERNAL_TOKEN",
		"DEVICE_GATEWAY_DEV_CONSOLE_ENABLED",
		"DEVICE_GATEWAY_DEV_CONSOLE_SHARED_CANVAS_URL",
		"DEVICE_GATEWAY_SHARED_CANVAS_DEVICE_ID",
		"DEVICE_GATEWAY_XIAOZHI_OTA_BOOTSTRAP_ENABLED",
		"DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN",
		"DEVICE_GATEWAY_AGENT_SERVICE_URL", "AGENT_SERVICE_URL",
		"DEVICE_GATEWAY_CONSUMER_SERVICE_URL", "CONSUMER_SERVICE_URL",
		"DEVICE_GATEWAY_AUTO_BIND_CONSUMER_DEVICE",
		"DEVICE_GATEWAY_AUDIO_VAD_URL",
		"DEVICE_GATEWAY_EASY_TURN_V2_URL",
		"DEVICE_GATEWAY_EMOJI_SEARCH_BASE_URL", "DEVICE_GATEWAY_EMOJI_SEARCH_TIMEOUT_SECONDS",
		"DEVICE_GATEWAY_WAKE_WORD_RESOURCE_BASE_URL", "DEVICE_GATEWAY_WAKE_WORD_RESOURCE_TIMEOUT_SECONDS",
		"DEVICE_GATEWAY_ITOY_VIEWER_URL",
		"DEVICE_GATEWAY_ITOY_VIEWER_UPSTREAM_URL",
		"DEVICE_GATEWAY_WEBSOCKET_PING_INTERVAL_SECONDS", "DEVICE_GATEWAY_WEBSOCKET_PONG_TIMEOUT_SECONDS", "DEVICE_GATEWAY_WEBSOCKET_RESUME_GRACE_SECONDS",
		"DEVICE_GATEWAY_AGENT_ENABLED",
		"DEVICE_GATEWAY_AGENT_GRPC_ADDRESS",
		"DEVICE_GATEWAY_AGENT_RUNTIME_ADDRESS",
		"DEVICE_GATEWAY_AGENT_MANAGEMENT_URL",
		"DEVICE_GATEWAY_AGENT_WORKLOAD_ID",
		"DEVICE_GATEWAY_AGENT_CONTRACT_VERSION",
		"DEVICE_GATEWAY_AGENT_ID",
		"DEVICE_GATEWAY_AGENT_REQUEST_TIMEOUT_SECONDS",
		"DEVICE_GATEWAY_AGENT_DIAL_TIMEOUT_SECONDS",
		"DEVICE_GATEWAY_AGENT_OPEN_ATTEMPTS",
		"DEVICE_GATEWAY_AGENT_CIRCUIT_BREAKER_THRESHOLD",
		"DEVICE_GATEWAY_AGENT_CIRCUIT_BREAKER_COOLDOWN_SECONDS",
		"DEVICE_GATEWAY_AGENT_TLS_CA_FILE",
		"DEVICE_GATEWAY_AGENT_TLS_CERT_FILE",
		"DEVICE_GATEWAY_AGENT_TLS_KEY_FILE",
		"DEVICE_GATEWAY_AGENT_TLS_SERVER_NAME",
		"DEVICE_GATEWAY_PHASE6_MODE",
		"DEVICE_GATEWAY_PHASE6_MYSQL_DSN",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_ADDRESS",
		"DEVICE_GATEWAY_SPEECH_IDENTITY_GRPC_ADDRESS",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_SECURITY_MODE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_CA_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_CERT_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_KEY_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_SERVER_NAME",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS",
		"DEVICE_GATEWAY_SPEECH_SYNTHESIS_GRPC_ADDRESS",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_SECURITY_MODE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_TLS_CA_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_TLS_CERT_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_TLS_KEY_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_TLS_SERVER_NAME",
		"DEVICE_GATEWAY_PHASE6_GATEWAY_INSTANCE_ID",
		"DEVICE_GATEWAY_PHASE6_REQUEST_TIMEOUT_SECONDS",
		"DEVICE_GATEWAY_PHASE6_TURN_TIMEOUT_SECONDS",
		"DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_URL",
		"DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_API_TOKEN",
		"DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_TIMEOUT_MS",
		"DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_WEAK_HOLD_MS",
		"DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_STRONG_HOLD_MS",
		"DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_HOLD_MAX_MS",
	} {
		t.Setenv(key, "")
	}
}

func TestDownlinkOpusDefaultAndOverrides(t *testing.T) {
	clearConfigEnv(t)
	cfg := defaultConfig()
	if !cfg.DownlinkOpusEnabled {
		t.Fatal("Opus must be enabled by default")
	}
	disabled := false
	if err := applyFile(&cfg, fileConfig{DownlinkOpusEnabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if cfg.DownlinkOpusEnabled {
		t.Fatal("file rollback ignored")
	}
	t.Setenv("DEVICE_GATEWAY_DOWNLINK_OPUS_ENABLED", "true")
	if err := applyEnv(&cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.DownlinkOpusEnabled {
		t.Fatal("env must override file")
	}
	t.Setenv("DEVICE_GATEWAY_DOWNLINK_OPUS_ENABLED", "false")
	if err := applyEnv(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.DownlinkOpusEnabled {
		t.Fatal("env rollback ignored")
	}
}

func TestLoadReferencedCredentialsRequireStrictAuth(t *testing.T) {
	clearConfigEnv(t)
	path := writeConfigFile(t, `{"device_registry":{"mysql_dsn":"test@tcp(localhost:3306)/isolated","auth_material_file":"/run/secrets/device-auth.json"}}`)
	t.Setenv("DEVICE_GATEWAY_CONFIG_FILE", path)
	t.Setenv("DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH", "false")
	cfg, err := Load()
	if err != nil || cfg.DeviceRegistry.AuthMaterialFile != "/run/secrets/device-auth.json" {
		t.Fatal("reference configuration rejected")
	}
	t.Setenv("DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH", "true")
	if _, err := Load(); err == nil {
		t.Fatal("insecure reference authentication accepted")
	}
}

func TestLS26SpeechRequiresExplicitTrue(t *testing.T) {
	for _, value := range []string{"", "false", "1", "TRUE"} {
		t.Setenv("DEVICE_GATEWAY_LS26_SPEECH_ENABLED", value)
		if LoadFromEnv().LS26SpeechEnabled {
			t.Fatalf("speech enabled by %q", value)
		}
	}
	t.Setenv("DEVICE_GATEWAY_LS26_SPEECH_ENABLED", "true")
	if !LoadFromEnv().LS26SpeechEnabled {
		t.Fatal("explicit speech switch ignored")
	}
}

func TestLS26UplinkRetainedOwnershipRequiresCutoverDuringRollback(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, mode := range []Phase6GatewayMode{"", Phase6GatewayModeDisabled, Phase6GatewayModeShadow, Phase6GatewayModeCutover} {
			cfg := Config{LS26UplinkEnabled: enabled, LS26UplinkGrantID: "grant", LS26UplinkRobotID: "robot", LS26ControlGrantFile: "grant.json", Phase6Gateway: Phase6Gateway{Mode: mode}}
			err := ValidateLS26Uplink(cfg)
			if (err == nil) != (mode == "cutover") {
				t.Fatalf("enabled=%v mode=%q err=%v", enabled, mode, err)
			}
		}
	}
	// Existing deployments with no uplink identity retain their original modes.
	for _, mode := range []Phase6GatewayMode{"", Phase6GatewayModeDisabled, Phase6GatewayModeShadow, Phase6GatewayModeCutover} {
		if err := ValidateLS26Uplink(Config{Phase6Gateway: Phase6Gateway{Mode: mode}}); err != nil {
			t.Fatal(mode, err)
		}
	}
}
