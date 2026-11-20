package config

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
)

const (
	DefaultConfigPath = "config.json"
	DefaultEnvPath    = ".env"
	DefaultAddr       = "0.0.0.0:18080"
	DefaultTokenTTL   = 30 * time.Minute
	DefaultTimeSkew   = 10 * time.Minute
	// DefaultDeviceRegistryStaleBindingTTL is the short, bounded grace period
	// during which a Gateway may reuse a previously verified device binding if
	// the platform database is temporarily unavailable. It keeps an already
	// authenticated physical device from being shown a false auth failure on an
	// immediate reconnect, without making a database outage a long-lived
	// authorization bypass.
	DefaultDeviceRegistryStaleBindingTTL = 2 * time.Minute
	DefaultTenantID                      = "tenant_dev"
	DefaultLogLevel                      = "info"
	DefaultAgentRuntimeAddress           = "127.0.0.1:19091"
	DefaultAgentManagementURL            = "http://127.0.0.1:18081"
	DefaultAgentWorkloadID               = "device-gateway"
	DefaultAgentID                       = "default"
	DefaultAgentContract                 = "phoneclaw.agent.v1"
	DefaultAgentOpenAttempts             = 3
	DefaultAgentCircuitThreshold         = 3
	DefaultAgentCircuitCooldown          = 5 * time.Second
	// DefaultAgentSemanticEOUContinuationGap bounds real silence between ASR
	// endpoint finals while a detector-confirmed incomplete voice turn remains
	// eligible for continuation. It must accommodate short thinking pauses and
	// quality-rejected fragments without merging unrelated later speech.
	DefaultAgentSemanticEOUContinuationGap = 1200 * time.Millisecond
	DefaultVoiceprintCaptureTool           = "voiceprint_enroll_capture"
	DefaultChatAudioMaxPCMBytes            = 8 << 20
	DefaultEmojiSearchBaseURL              = "https://api.iconify.design"
	DefaultEmojiSearchTimeout              = 4 * time.Second
	DefaultWakeWordResourceTimeout         = 25 * time.Second
	// DefaultIToyViewerURL is the shared-ingress path exposed by the
	// independently deployed iToy viewer. Keeping this relative prevents an
	// HTTPS dev console from embedding an insecure or browser-local URL.
	DefaultIToyViewerURL         = "/itoy-viewer/itoy-embed"
	DefaultWebSocketPingInterval = 30 * time.Second
	DefaultWebSocketPongTimeout  = 90 * time.Second
	// DefaultWebSocketResumeGrace keeps the logical device Session alive while
	// a weak network replaces its control WebSocket. The replacement must still
	// authenticate as the same device and negotiate the same protocol features.
	DefaultWebSocketResumeGrace              = 30 * time.Second
	DefaultPhase6GatewayMode                 = Phase6GatewayModeDisabled
	DefaultPhase6RequestTimeout              = 5 * time.Second
	DefaultPhase6TurnTimeout                 = 90 * time.Second
	DefaultPhase6SemanticEOUTimeout          = 250 * time.Millisecond
	DefaultPhase6SemanticEOUWeakHoldWindow   = time.Second
	DefaultPhase6SemanticEOUStrongHoldWindow = 1800 * time.Millisecond
	DefaultPhase6SemanticEOUHoldMaxDuration  = 3 * time.Second
	EnvironmentDev                           = "dev"
	EnvironmentTest                          = "test"
	EnvironmentProd                          = "prod"
)

type Binding struct {
	// SupportRequired is resolved from the registered product, never device configuration.
	SupportRequired bool     `json:"-"`
	TenantID        string   `json:"tenant_id"`
	ProductID       string   `json:"product_id"`
	DeviceID        string   `json:"device_id"`
	RobotDeviceID   string   `json:"robot_device_id"`
	Secrets         []string `json:"-"`
}

type Config struct {
	PartnerAuthorizationURL   string
	PartnerAuthorizationToken string
	PartnerDeviceBindings     []Binding `json:"-"`
	ManagedOTADeviceIDs       []string
	OTAMaterialFile           string
	OTAPlatformURL            string
	OTAPlatformToken          string

	Addr                 string
	HTTPSAddr            string
	HTTPSCertificateFile string
	HTTPSPrivateKeyFile  string
	PublicBaseURL        string
	Binding              Binding
	DeviceRegistry       DeviceRegistry
	TokenSigningKey      string
	TokenTTL             time.Duration
	CurtimeSkew          time.Duration
	// AllowInsecureRegisteredDeviceAuth is a dev/test-only compatibility mode that
	// trusts a live platform-registry deviceId match without validating the
	// submitted productId or robot_secret. Production rejects this setting.
	AllowInsecureRegisteredDeviceAuth bool
	// AcceptExpiredRobotTokens is a dev-only firmware compatibility escape
	// hatch for devices that cache a signed token but fail to re-auth on expiry.
	AcceptExpiredRobotTokens   bool
	DownlinkOpusEnabled        bool
	PCMStreamPrefetchDeviceIDs []string
	ICODecodeCmd               string
	ICODecodeTimeout           time.Duration
	LogLevel                   string
	Environment                string
	DebugToken                 string
	InternalToken              string
	// LS26 integration is disabled unless an operator-verified grant file is mounted.
	LS26ControlGrantFile string
	LS26ControlMySQLDSN  string
	LS26SpeechEnabled    bool
	LS26UplinkEnabled    bool
	LS26UplinkGrantID    string
	LS26UplinkRobotID    string
	// DevConsoleEnabled exposes the browser-based virtual device workbench.
	// It is registered only when Environment is dev and must never become a
	// production device or administration API.
	DevConsoleEnabled bool
	// DevConsoleSharedCanvasURL lets the browser workbench and one explicitly
	// configured physical device call Shared Canvas directly without a token.
	DevConsoleSharedCanvasURL string
	// SharedCanvasDeviceID is the physical device whose MCP catalog receives the
	// Gateway-hosted shared_canvas_* tools. Empty disables physical injection.
	SharedCanvasDeviceID string
	// XiaozhiOTABootstrapEnabled explicitly enables the non-production OTA
	// bootstrap endpoint. A token is still required before the route is
	// registered.
	XiaozhiOTABootstrapEnabled bool
	// XiaozhiDevBootstrapToken authenticates OTA bootstrap requests.
	XiaozhiDevBootstrapToken string
	// TTSDeliveryMode controls how synthesized PCM is handed to the robot.
	// "single_url_stream" is the default for physical devices: it sends one URL
	// as soon as the first PCM chunk arrives and keeps its HTTP response open
	// while audio is appended. Browser dev-console sessions advertise direct PCM
	// WebSocket playback, so they do not depend on an open-ended WAV response.
	// "buffered_urls" remains available for compatibility fallback.
	TTSDeliveryMode string
	// DefaultTTSVoiceID is used only when a turn and the device's Consumer
	// configuration do not select a voice. It does not override a user choice.
	DefaultTTSVoiceID          string
	ForceContinuousInteraction bool
	AgentRuntime               AgentRuntime
	Phase6Gateway              Phase6Gateway
	VoiceprintCaptureTool      string
	AgentServiceURL            string
	ConsumerServiceURL         string
	// Only Consumer's internal credential; never the Gateway/debug credential.
	ConsumerInternalToken string `json:"-"`
	// AutoBindConsumerDevice ensures a successfully authenticated physical
	// device is visible to the configured default consumer user. It is disabled
	// by default so production rollout remains explicit.
	AutoBindConsumerDevice bool
	// AudioVADURL is the Turn Detector origin used for streaming human-speech
	// admission and playback barge-in evidence. Microphone PCM remains a
	// continuous pass-through to ASR; only transcript delivery to Agent Runtime
	// is fail-closed when stable speech evidence is missing or unavailable.
	AudioVADURL string
	// EasyTurnV2URL is the authoritative playback-interruption decision
	// endpoint. When configured, only its should_interrupt=true events may
	// stop active TTS; AudioVAD continues serving ordinary human-speech
	// admission and never controls playback.
	EasyTurnV2URL        string
	ChatAudioMaxPCMBytes int
	EmojiSearchBaseURL   string
	EmojiSearchTimeout   time.Duration
	// WakeWordResourceBaseURL enables the controlled ListenAI device-resource
	// lookup used by ARCS firmware. Empty keeps the historical no-override
	// response. Only data.wakeup_word is forwarded by the HTTP layer.
	WakeWordResourceBaseURL string
	WakeWordResourceTimeout time.Duration
	// IToyViewerURL is the public, browser-reachable iToy embed URL. It may be
	// a same-origin path (the default) or an HTTPS URL for a separately hosted
	// viewer; it must never be an internal service address.
	IToyViewerURL string
	// IToyViewerUpstreamURL is an optional origin-only URL for Gateway to proxy
	// through the default same-origin iToy path during local demos.
	IToyViewerUpstreamURL string
	WebSocketPingInterval time.Duration
	WebSocketPongTimeout  time.Duration
	WebSocketResumeGrace  time.Duration
}

// DeviceRegistry identifies authenticated devices from the platform database.
// Its DSN uses the exact same format and AGENT_MYSQL_DSN convention as
// agent-service, because both services are deployed against the same MySQL
// instance.
type DeviceRegistry struct {
	AuthMaterialFile string // Opt-in Platform credential-reference registry; deployment-owned secret file.
	MySQLDSN         string
	LookupTimeout    time.Duration
	StaleBindingTTL  time.Duration
}

// AgentRuntime configures Device Gateway as the authenticated gRPC client of
// AgentRuntimeDataPlane. Enabled=false deliberately disables the integration
// for isolated firmware protocol work.
type AgentRuntime struct {
	Enabled                    bool          `json:"enabled"`
	Address                    string        `json:"address"`
	ManagementURL              string        `json:"management_url"`
	WorkloadID                 string        `json:"workload_id"`
	AgentID                    string        `json:"agent_id"`
	ContractVersion            string        `json:"contract_version"`
	DialTimeout                time.Duration `json:"dial_timeout"`
	OpenAttempts               int           `json:"open_attempts"`
	CircuitThreshold           int           `json:"circuit_breaker_threshold"`
	CircuitCooldown            time.Duration `json:"circuit_breaker_cooldown"`
	SemanticEOUContinuationGap time.Duration `json:"semantic_eou_continuation_gap"`
	TLSCAFile                  string        `json:"tls_ca_file"`
	TLSCertificateFile         string        `json:"tls_certificate_file"`
	TLSPrivateKeyFile          string        `json:"tls_private_key_file"`
	TLSServerName              string        `json:"tls_server_name"`
}

type Phase6GatewayMode string

const (
	Phase6GatewayModeDisabled Phase6GatewayMode = "disabled"
	Phase6GatewayModeShadow   Phase6GatewayMode = "shadow"
	Phase6GatewayModeCutover  Phase6GatewayMode = "cutover"
)

type Phase6Gateway struct {
	ContinuousDialogueDeviceIDs []string           `json:"continuous_dialogue_device_ids"`
	WakeRequiredDeviceIDs       []string           `json:"wake_required_device_ids"`
	EmojiExpressionEnabled      bool               `json:"emoji_expression_enabled"`
	SentenceExpressionEnabled   bool               `json:"sentence_expression_enabled"`
	JevAPIKey                   string             `json:"-"`
	JevModel                    string             `json:"jev_model"`
	JevTimeout                  time.Duration      `json:"jev_timeout"`
	KWSURL                      string             `json:"kws_url"`
	SpeakerIdentityEnabled      bool               `json:"speaker_identity_enabled"`
	ProfileHTTPURL              string             `json:"profile_http_url"`
	ResponseProvider            string             `json:"response_provider"`
	FastDecideEndpoint          string             `json:"fast_decide_endpoint"`
	SAABroker                   string             `json:"saa_broker"`
	SAAAPIKey                   string             `json:"-"`
	Mode                        Phase6GatewayMode  `json:"mode"`
	MySQLDSN                    string             `json:"mysql_dsn"`
	SpeechIdentityAddress       string             `json:"speech_identity_grpc_address"`
	SpeechIdentityHTTPURL       string             `json:"speech_identity_http_url"`
	SpeechIdentitySecurity      Phase6GRPCSecurity `json:"speech_identity_grpc_security"`
	SpeechSynthesisAddress      string             `json:"speech_synthesis_grpc_address"`
	SpeechSynthesisSecurity     Phase6GRPCSecurity `json:"speech_synthesis_grpc_security"`
	GatewayInstanceID           string             `json:"gateway_instance_id"`
	RequestTimeout              time.Duration      `json:"request_timeout"`
	TurnTimeout                 time.Duration      `json:"turn_timeout"`
	SemanticEOUURL              string             `json:"semantic_eou_url"`
	SemanticEOUAPIToken         string             `json:"-"`
	SemanticEOUTimeout          time.Duration      `json:"semantic_eou_timeout"`
	SemanticEOUWeakHold         time.Duration      `json:"semantic_eou_weak_hold"`
	SemanticEOUStrongHold       time.Duration      `json:"semantic_eou_strong_hold"`
	SemanticEOUHoldMax          time.Duration      `json:"semantic_eou_hold_max"`
}

func (p Phase6Gateway) Enabled() bool {
	return p.Mode == Phase6GatewayModeShadow || p.Mode == Phase6GatewayModeCutover
}

func (p Phase6Gateway) Cutover() bool {
	return p.Mode == Phase6GatewayModeCutover
}

type Phase6GRPCSecurityMode string

const (
	Phase6GRPCSecurityInsecure Phase6GRPCSecurityMode = "insecure"
	Phase6GRPCSecurityTLS      Phase6GRPCSecurityMode = "tls"
	Phase6GRPCSecurityMTLS     Phase6GRPCSecurityMode = "mtls"
	Phase6GRPCSecurityMesh     Phase6GRPCSecurityMode = "mesh"
)

type Phase6GRPCSecurity struct {
	Mode            Phase6GRPCSecurityMode `json:"mode"`
	CAFile          string                 `json:"ca_file"`
	CertificateFile string                 `json:"certificate_file"`
	PrivateKeyFile  string                 `json:"private_key_file"`
	ServerName      string                 `json:"server_name"`
}

type fileBinding struct {
	TenantID      string `json:"tenant_id"`
	ProductID     string `json:"product_id"`
	DeviceID      string `json:"device_id"`
	RobotDeviceID string `json:"robot_device_id"`
}

type fileConfig struct {
	Addr                              string             `json:"addr"`
	HTTPSAddr                         string             `json:"https_addr"`
	HTTPSCertificateFile              string             `json:"https_cert_file"`
	HTTPSPrivateKeyFile               string             `json:"https_key_file"`
	PublicBaseURL                     string             `json:"public_base_url"`
	Binding                           fileBinding        `json:"binding"`
	DeviceRegistry                    fileDeviceRegistry `json:"device_registry"`
	TokenSigningKey                   string             `json:"token_signing_key"`
	TokenTTLSeconds                   *int               `json:"token_ttl_seconds"`
	CurtimeSkewSeconds                *int               `json:"curtime_skew_seconds"`
	AllowInsecureRegisteredDeviceAuth *bool              `json:"allow_insecure_registered_device_auth"`
	AcceptExpiredRobotTokens          *bool              `json:"accept_expired_robot_tokens"`
	DownlinkOpusEnabled               *bool              `json:"downlink_opus_enabled"`
	ICODecodeCmd                      string             `json:"ico_decode_cmd"`
	ICODecodeTimeoutSeconds           *int               `json:"ico_decode_timeout_seconds"`
	LogLevel                          string             `json:"log_level"`
	DebugToken                        string             `json:"debug_token"`
	InternalToken                     string             `json:"internal_token"`
	DevConsoleEnabled                 *bool              `json:"dev_console_enabled"`
	TTSDeliveryMode                   string             `json:"tts_delivery_mode"`
	DefaultTTSVoiceID                 string             `json:"default_tts_voice_id"`
	ForceContinuousInteraction        *bool              `json:"force_continuous_interaction"`
	AgentRuntime                      fileAgentRuntime   `json:"agent_runtime"`
	Phase6Gateway                     filePhase6Gateway  `json:"phase6_gateway"`
	VoiceprintCaptureTool             string             `json:"voiceprint_capture_tool"`
	AgentServiceURL                   string             `json:"agent_service_url"`
	ConsumerServiceURL                string             `json:"consumer_service_url"`
	ConsumerInternalToken             string             `json:"consumer_internal_token"`
	AutoBindConsumerDevice            *bool              `json:"auto_bind_consumer_device"`
	AudioVADURL                       string             `json:"audio_vad_url"`
	EasyTurnV2URL                     string             `json:"easy_turn_v2_url"`
	ChatAudioMaxPCMBytes              *int               `json:"chat_audio_max_pcm_bytes"`
	EmojiSearchBaseURL                string             `json:"emoji_search_base_url"`
	EmojiSearchTimeoutSecs            *int               `json:"emoji_search_timeout_seconds"`
	WakeWordResourceBaseURL           string             `json:"wake_word_resource_base_url"`
	WakeWordResourceTimeoutSecs       *int               `json:"wake_word_resource_timeout_seconds"`
	IToyViewerURL                     string             `json:"itoy_viewer_url"`
	IToyViewerUpstreamURL             string             `json:"itoy_viewer_upstream_url"`
	WebSocketPingIntervalSecs         *int               `json:"websocket_ping_interval_seconds"`
	WebSocketPongTimeoutSecs          *int               `json:"websocket_pong_timeout_seconds"`
	WebSocketResumeGraceSecs          *int               `json:"websocket_resume_grace_seconds"`
}

type fileDeviceRegistry struct {
	AuthMaterialFile       string `json:"auth_material_file"`
	MySQLDSN               string `json:"mysql_dsn"`
	LookupTimeoutSeconds   *int   `json:"lookup_timeout_seconds"`
	StaleBindingTTLSeconds *int   `json:"stale_binding_ttl_seconds"`
}

type fileAgentRuntime struct {
	Enabled                           *bool  `json:"enabled"`
	Address                           string `json:"address"`
	ManagementURL                     string `json:"management_url"`
	WorkloadID                        string `json:"workload_id"`
	AgentID                           string `json:"agent_id"`
	ContractVersion                   string `json:"contract_version"`
	DialTimeoutSeconds                *int   `json:"dial_timeout_seconds"`
	OpenAttempts                      *int   `json:"open_attempts"`
	CircuitThreshold                  *int   `json:"circuit_breaker_threshold"`
	CircuitCooldownSeconds            *int   `json:"circuit_breaker_cooldown_seconds"`
	SemanticEOUContinuationGapSeconds *int   `json:"semantic_eou_continuation_gap_seconds"`
	TLSCAFile                         string `json:"tls_ca_file"`
	TLSCertificateFile                string `json:"tls_certificate_file"`
	TLSPrivateKeyFile                 string `json:"tls_private_key_file"`
	TLSServerName                     string `json:"tls_server_name"`
}

type filePhase6Gateway struct {
	EmojiExpressionEnabled    *bool                  `json:"emoji_expression_enabled"`
	SentenceExpressionEnabled *bool                  `json:"sentence_expression_enabled"`
	SpeakerIdentityEnabled    *bool                  `json:"speaker_identity_enabled"`
	Mode                      string                 `json:"mode"`
	MySQLDSN                  string                 `json:"mysql_dsn"`
	SpeechIdentityAddress     string                 `json:"speech_identity_grpc_address"`
	SpeechIdentityHTTPURL     string                 `json:"speech_identity_http_url"`
	SpeechIdentitySecurity    filePhase6GRPCSecurity `json:"speech_identity_grpc_security"`
	SpeechSynthesisAddress    string                 `json:"speech_synthesis_grpc_address"`
	SpeechSynthesisSecurity   filePhase6GRPCSecurity `json:"speech_synthesis_grpc_security"`
	GatewayInstanceID         string                 `json:"gateway_instance_id"`
	RequestTimeoutSeconds     *int                   `json:"request_timeout_seconds"`
	TurnTimeoutSeconds        *int                   `json:"turn_timeout_seconds"`
	SemanticEOUURL            string                 `json:"semantic_eou_url"`
	SemanticEOUTimeoutMS      *int                   `json:"semantic_eou_timeout_ms"`
	SemanticEOUWeakHoldMS     *int                   `json:"semantic_eou_weak_hold_ms"`
	SemanticEOUStrongHoldMS   *int                   `json:"semantic_eou_strong_hold_ms"`
	SemanticEOUHoldMaxMS      *int                   `json:"semantic_eou_hold_max_ms"`
}

type filePhase6GRPCSecurity struct {
	Mode            string `json:"mode"`
	CAFile          string `json:"ca_file"`
	CertificateFile string `json:"certificate_file"`
	PrivateKeyFile  string `json:"private_key_file"`
	ServerName      string `json:"server_name"`
}

// Load applies configuration in increasing precedence: built-in defaults,
// config file, then environment variables.
func Load() (Config, error) {
	envPath := firstEnv("DEVICE_GATEWAY_ENV_FILE")
	envRequired := envPath != ""
	if envPath == "" {
		envPath = DefaultEnvPath
	}
	restoreEnv, err := loadDotEnv(envPath, envRequired)
	if err != nil {
		return Config{}, err
	}
	defer restoreEnv()

	path := firstEnv("DEVICE_GATEWAY_CONFIG_FILE")
	required := path != ""
	if path == "" {
		path = DefaultConfigPath
	}

	cfg, err := loadFile(path, required)
	if err != nil {
		return Config{}, err
	}
	if err := applyEnv(&cfg); err != nil {
		return Config{}, err
	}
	finalize(&cfg)
	if !isValidEnvironment(cfg.Environment) {
		return Config{}, fmt.Errorf("invalid DEVICE_GATEWAY_ENV %q: expected dev, test, or prod", cfg.Environment)
	}
	if err := ValidateLS26Uplink(cfg); err != nil {
		return Config{}, err
	}
	if err := validateHTTPSListener(cfg); err != nil {
		return Config{}, err
	}
	if err := validateAgentRuntime(cfg.AgentRuntime, cfg.Environment); err != nil {
		return Config{}, err
	}
	if err := validatePhase6Gateway(cfg.Phase6Gateway); err != nil {
		return Config{}, err
	}
	if err := validatePhase6GatewayCutover(cfg.Phase6Gateway, cfg.AgentRuntime, cfg.Environment); err != nil {
		return Config{}, err
	}
	if err := validateAudioVADURL(cfg.AudioVADURL); err != nil {
		return Config{}, err
	}
	if err := validateEasyTurnV2URL(cfg.EasyTurnV2URL); err != nil {
		return Config{}, err
	}
	if cfg.Environment == EnvironmentProd && strings.TrimSpace(cfg.InternalToken) == "" {
		return Config{}, errors.New("production requires DEVICE_GATEWAY_INTERNAL_TOKEN")
	}
	if cfg.DeviceRegistry.AuthMaterialFile != "" && (cfg.DeviceRegistry.MySQLDSN == "" || cfg.AllowInsecureRegisteredDeviceAuth) {
		return Config{}, errors.New("credential reference registry requires MySQL and strict device authentication")
	}
	if cfg.Environment == EnvironmentProd && cfg.AllowInsecureRegisteredDeviceAuth {
		return Config{}, errors.New("production forbids DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH")
	}
	return cfg, nil
}

func LoadFromEnv() Config {
	cfg := defaultConfig()
	_ = applyEnv(&cfg)
	finalize(&cfg)
	return cfg
}

type envChange struct {
	key     string
	value   string
	existed bool
}

func loadDotEnv(path string, required bool) (func(), error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && !required {
		return func() {}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read environment file %q: %w", path, err)
	}
	defer file.Close()

	values := make(map[string]string)
	scanner := bufio.NewScanner(file)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		key, value, ok, err := parseDotEnvLine(scanner.Text())
		if err != nil {
			return nil, fmt.Errorf("parse environment file %q line %d: %w", path, lineNumber, err)
		}
		if ok {
			values[key] = value
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read environment file %q: %w", path, err)
	}

	changes := make([]envChange, 0, len(values))
	restore := func() {
		for index := len(changes) - 1; index >= 0; index-- {
			change := changes[index]
			if change.existed {
				_ = os.Setenv(change.key, change.value)
			} else {
				_ = os.Unsetenv(change.key)
			}
		}
	}
	for key, value := range values {
		current, exists := os.LookupEnv(key)
		if exists && strings.TrimSpace(current) != "" {
			continue
		}
		changes = append(changes, envChange{key: key, value: current, existed: exists})
		if err := os.Setenv(key, value); err != nil {
			restore()
			return nil, fmt.Errorf("apply environment file %q key %q: %w", path, key, err)
		}
	}
	return restore, nil
}

func parseDotEnvLine(line string) (string, string, bool, error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false, nil
	}
	if strings.HasPrefix(line, "export ") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
	}
	key, value, found := strings.Cut(line, "=")
	if !found {
		return "", "", false, errors.New("expected KEY=VALUE")
	}
	key = strings.TrimSpace(key)
	if !validEnvKey(key) {
		return "", "", false, fmt.Errorf("invalid key %q", key)
	}
	value = strings.TrimSpace(value)
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		value = value[1 : len(value)-1]
	} else if strings.HasPrefix(value, "\"") {
		if len(value) < 2 || !strings.HasSuffix(value, "\"") {
			return "", "", false, errors.New("unterminated quoted value")
		}
		unquoted, err := strconv.Unquote(value)
		if err != nil {
			return "", "", false, fmt.Errorf("invalid quoted value: %w", err)
		}
		value = unquoted
	}
	return key, value, true, nil
}

func validEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for index, char := range key {
		if char == '_' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || index > 0 && char >= '0' && char <= '9' {
			continue
		}
		return false
	}
	return true
}

func defaultConfig() Config {
	return Config{
		Addr: DefaultAddr,
		Binding: Binding{
			TenantID: DefaultTenantID,
		},
		DeviceRegistry: DeviceRegistry{
			LookupTimeout:   3 * time.Second,
			StaleBindingTTL: DefaultDeviceRegistryStaleBindingTTL,
		},
		TokenTTL:                DefaultTokenTTL,
		CurtimeSkew:             DefaultTimeSkew,
		DownlinkOpusEnabled:     true,
		ICODecodeTimeout:        2 * time.Second,
		LogLevel:                DefaultLogLevel,
		Environment:             EnvironmentDev,
		TTSDeliveryMode:         "single_url_stream",
		VoiceprintCaptureTool:   DefaultVoiceprintCaptureTool,
		ChatAudioMaxPCMBytes:    DefaultChatAudioMaxPCMBytes,
		EmojiSearchBaseURL:      DefaultEmojiSearchBaseURL,
		EmojiSearchTimeout:      DefaultEmojiSearchTimeout,
		WakeWordResourceTimeout: DefaultWakeWordResourceTimeout,
		IToyViewerURL:           DefaultIToyViewerURL,
		WebSocketPingInterval:   DefaultWebSocketPingInterval,
		WebSocketPongTimeout:    DefaultWebSocketPongTimeout,
		WebSocketResumeGrace:    DefaultWebSocketResumeGrace,
		Phase6Gateway: Phase6Gateway{
			Mode:                    DefaultPhase6GatewayMode,
			ResponseProvider:        "fastdecide",
			FastDecideEndpoint:      "http://8.163.55.65:21783/context-turn-taking/v1/fast-decide",
			SpeechIdentitySecurity:  Phase6GRPCSecurity{Mode: Phase6GRPCSecurityInsecure},
			SpeechSynthesisSecurity: Phase6GRPCSecurity{Mode: Phase6GRPCSecurityInsecure},
			RequestTimeout:          DefaultPhase6RequestTimeout,
			TurnTimeout:             DefaultPhase6TurnTimeout,
			SemanticEOUTimeout:      DefaultPhase6SemanticEOUTimeout,
			SemanticEOUWeakHold:     DefaultPhase6SemanticEOUWeakHoldWindow,
			SemanticEOUStrongHold:   DefaultPhase6SemanticEOUStrongHoldWindow,
			SemanticEOUHoldMax:      DefaultPhase6SemanticEOUHoldMaxDuration,
		},
		AgentRuntime: AgentRuntime{
			Enabled: true, Address: DefaultAgentRuntimeAddress, ManagementURL: DefaultAgentManagementURL, WorkloadID: DefaultAgentWorkloadID,
			AgentID: DefaultAgentID, ContractVersion: DefaultAgentContract, DialTimeout: 5 * time.Second,
			OpenAttempts: DefaultAgentOpenAttempts, CircuitThreshold: DefaultAgentCircuitThreshold, CircuitCooldown: DefaultAgentCircuitCooldown,
			SemanticEOUContinuationGap: DefaultAgentSemanticEOUContinuationGap,
		},
	}
}

func loadFile(path string, required bool) (Config, error) {
	cfg := defaultConfig()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !required {
		return cfg, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read config file %q: %w", path, err)
	}

	var values fileConfig
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&values); err != nil {
		return Config{}, fmt.Errorf("decode config file %q: %w", path, err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("decode config file %q: expected one JSON object", path)
	}
	if err := applyFile(&cfg, values); err != nil {
		return Config{}, fmt.Errorf("validate config file %q: %w", path, err)
	}
	return cfg, nil
}

func applyFile(cfg *Config, values fileConfig) error {
	// Each file value replaces the lower-precedence default only when supplied.
	cfg.Addr = overrideString(cfg.Addr, values.Addr)
	cfg.HTTPSAddr = overrideString(cfg.HTTPSAddr, strings.TrimSpace(values.HTTPSAddr))
	cfg.HTTPSCertificateFile = overrideString(cfg.HTTPSCertificateFile, strings.TrimSpace(values.HTTPSCertificateFile))
	cfg.HTTPSPrivateKeyFile = overrideString(cfg.HTTPSPrivateKeyFile, strings.TrimSpace(values.HTTPSPrivateKeyFile))
	cfg.PublicBaseURL = overrideString(cfg.PublicBaseURL, strings.TrimRight(values.PublicBaseURL, "/"))
	cfg.Binding.TenantID = overrideString(cfg.Binding.TenantID, values.Binding.TenantID)
	cfg.Binding.ProductID = overrideString(cfg.Binding.ProductID, values.Binding.ProductID)
	cfg.Binding.DeviceID = overrideString(cfg.Binding.DeviceID, values.Binding.DeviceID)
	cfg.Binding.RobotDeviceID = overrideString(cfg.Binding.RobotDeviceID, values.Binding.RobotDeviceID)
	cfg.DeviceRegistry.MySQLDSN = overrideString(cfg.DeviceRegistry.MySQLDSN, values.DeviceRegistry.MySQLDSN)
	cfg.DeviceRegistry.AuthMaterialFile = overrideString(cfg.DeviceRegistry.AuthMaterialFile, values.DeviceRegistry.AuthMaterialFile)
	if values.DeviceRegistry.LookupTimeoutSeconds != nil && *values.DeviceRegistry.LookupTimeoutSeconds > 0 {
		cfg.DeviceRegistry.LookupTimeout = time.Duration(*values.DeviceRegistry.LookupTimeoutSeconds) * time.Second
	}
	if values.DeviceRegistry.StaleBindingTTLSeconds != nil && *values.DeviceRegistry.StaleBindingTTLSeconds > 0 {
		cfg.DeviceRegistry.StaleBindingTTL = time.Duration(*values.DeviceRegistry.StaleBindingTTLSeconds) * time.Second
	}
	cfg.TokenSigningKey = overrideString(cfg.TokenSigningKey, values.TokenSigningKey)
	if values.AcceptExpiredRobotTokens != nil {
		cfg.AcceptExpiredRobotTokens = *values.AcceptExpiredRobotTokens
	}
	if values.AllowInsecureRegisteredDeviceAuth != nil {
		cfg.AllowInsecureRegisteredDeviceAuth = *values.AllowInsecureRegisteredDeviceAuth
	}
	if values.DownlinkOpusEnabled != nil {
		cfg.DownlinkOpusEnabled = *values.DownlinkOpusEnabled
	}
	cfg.ICODecodeCmd = overrideString(cfg.ICODecodeCmd, values.ICODecodeCmd)
	cfg.LogLevel = overrideString(cfg.LogLevel, strings.ToLower(values.LogLevel))
	cfg.DebugToken = overrideString(cfg.DebugToken, values.DebugToken)
	cfg.ManagedOTADeviceIDs = strings.FieldsFunc(firstEnv("DEVICE_GATEWAY_OTA_MANAGED_DEVICE_IDS"), func(r rune) bool { return r == ',' || r == ' ' })
	cfg.OTAMaterialFile = firstEnv("DEVICE_GATEWAY_OTA_MATERIAL_FILE")
	cfg.OTAPlatformURL = strings.TrimRight(firstEnv("DEVICE_GATEWAY_OTA_PLATFORM_URL"), "/")
	cfg.PartnerAuthorizationURL = strings.TrimRight(firstEnv("DEVICE_GATEWAY_DATABERRYPI_PLATFORM_URL"), "/")
	cfg.PartnerAuthorizationToken = firstEnv("DEVICE_GATEWAY_DATABERRYPI_INTERNAL_TOKEN")
	cfg.OTAPlatformToken = firstEnv("DEVICE_GATEWAY_OTA_PLATFORM_TOKEN")
	cfg.InternalToken = overrideString(cfg.InternalToken, values.InternalToken)
	if values.DevConsoleEnabled != nil {
		cfg.DevConsoleEnabled = *values.DevConsoleEnabled
	}
	cfg.TTSDeliveryMode = overrideString(cfg.TTSDeliveryMode, strings.ToLower(values.TTSDeliveryMode))
	cfg.DefaultTTSVoiceID = overrideString(cfg.DefaultTTSVoiceID, strings.TrimSpace(values.DefaultTTSVoiceID))
	if values.ForceContinuousInteraction != nil {
		cfg.ForceContinuousInteraction = *values.ForceContinuousInteraction
	}
	cfg.VoiceprintCaptureTool = overrideString(cfg.VoiceprintCaptureTool, values.VoiceprintCaptureTool)
	cfg.AgentServiceURL = overrideString(cfg.AgentServiceURL, strings.TrimRight(values.AgentServiceURL, "/"))
	cfg.ConsumerServiceURL = overrideString(cfg.ConsumerServiceURL, strings.TrimRight(values.ConsumerServiceURL, "/"))
	cfg.ConsumerInternalToken = overrideString(cfg.ConsumerInternalToken, values.ConsumerInternalToken)
	if values.AutoBindConsumerDevice != nil {
		cfg.AutoBindConsumerDevice = *values.AutoBindConsumerDevice
	}
	cfg.AudioVADURL = overrideString(cfg.AudioVADURL, strings.TrimRight(values.AudioVADURL, "/"))
	cfg.EasyTurnV2URL = overrideString(cfg.EasyTurnV2URL, strings.TrimRight(values.EasyTurnV2URL, "/"))
	cfg.EmojiSearchBaseURL = overrideString(cfg.EmojiSearchBaseURL, strings.TrimRight(values.EmojiSearchBaseURL, "/"))
	cfg.WakeWordResourceBaseURL = overrideString(cfg.WakeWordResourceBaseURL, strings.TrimRight(values.WakeWordResourceBaseURL, "/"))
	cfg.IToyViewerURL = overrideString(cfg.IToyViewerURL, strings.TrimSpace(values.IToyViewerURL))
	cfg.IToyViewerUpstreamURL = overrideString(cfg.IToyViewerUpstreamURL, strings.TrimSpace(values.IToyViewerUpstreamURL))
	if values.ChatAudioMaxPCMBytes != nil && *values.ChatAudioMaxPCMBytes > 0 {
		cfg.ChatAudioMaxPCMBytes = *values.ChatAudioMaxPCMBytes
	}
	applyFileAgentRuntime(&cfg.AgentRuntime, values.AgentRuntime)
	applyFilePhase6Gateway(&cfg.Phase6Gateway, values.Phase6Gateway)

	var err error
	if cfg.TokenTTL, err = fileDuration("token_ttl_seconds", values.TokenTTLSeconds, cfg.TokenTTL); err != nil {
		return err
	}
	if cfg.CurtimeSkew, err = fileDuration("curtime_skew_seconds", values.CurtimeSkewSeconds, cfg.CurtimeSkew); err != nil {
		return err
	}
	if cfg.ICODecodeTimeout, err = fileDuration("ico_decode_timeout_seconds", values.ICODecodeTimeoutSeconds, cfg.ICODecodeTimeout); err != nil {
		return err
	}
	if cfg.EmojiSearchTimeout, err = fileDuration("emoji_search_timeout_seconds", values.EmojiSearchTimeoutSecs, cfg.EmojiSearchTimeout); err != nil {
		return err
	}
	if cfg.WakeWordResourceTimeout, err = fileDuration("wake_word_resource_timeout_seconds", values.WakeWordResourceTimeoutSecs, cfg.WakeWordResourceTimeout); err != nil {
		return err
	}
	if cfg.WebSocketPingInterval, err = fileDuration("websocket_ping_interval_seconds", values.WebSocketPingIntervalSecs, cfg.WebSocketPingInterval); err != nil {
		return err
	}
	if cfg.WebSocketPongTimeout, err = fileDuration("websocket_pong_timeout_seconds", values.WebSocketPongTimeoutSecs, cfg.WebSocketPongTimeout); err != nil {
		return err
	}
	if cfg.WebSocketResumeGrace, err = fileDuration("websocket_resume_grace_seconds", values.WebSocketResumeGraceSecs, cfg.WebSocketResumeGrace); err != nil {
		return err
	}
	if cfg.Phase6Gateway.RequestTimeout, err = fileDuration("phase6_gateway.request_timeout_seconds", values.Phase6Gateway.RequestTimeoutSeconds, cfg.Phase6Gateway.RequestTimeout); err != nil {
		return err
	}
	if cfg.Phase6Gateway.TurnTimeout, err = fileDuration("phase6_gateway.turn_timeout_seconds", values.Phase6Gateway.TurnTimeoutSeconds, cfg.Phase6Gateway.TurnTimeout); err != nil {
		return err
	}
	return nil
}

func applyEnv(cfg *Config) error {
	cfg.PartnerAuthorizationURL = strings.TrimRight(firstEnv("DEVICE_GATEWAY_DATABERRYPI_PLATFORM_URL"), "/")
	cfg.PartnerAuthorizationToken = firstEnv("DEVICE_GATEWAY_DATABERRYPI_INTERNAL_TOKEN")
	partnerBindings, err := loadPartnerDeviceBindings(firstEnv("DEVICE_GATEWAY_DATABERRYPI_DEVICE_IDENTITIES_FILE"))
	if err != nil {
		return err
	}
	cfg.PartnerDeviceBindings = partnerBindings
	if len(partnerBindings) > 0 && (cfg.PartnerAuthorizationURL == "" || cfg.PartnerAuthorizationToken == "") {
		return errors.New("partner device identities require the Platform authorization directory")
	}
	// Environment values are the final override layer.
	cfg.Addr = overrideString(cfg.Addr, firstEnv("DEVICE_GATEWAY_ADDR", "PORT_ADDR"))
	cfg.HTTPSAddr = overrideString(cfg.HTTPSAddr, firstEnv("DEVICE_GATEWAY_HTTPS_ADDR"))
	cfg.HTTPSCertificateFile = overrideString(cfg.HTTPSCertificateFile, firstEnv("DEVICE_GATEWAY_HTTPS_CERT_FILE"))
	cfg.HTTPSPrivateKeyFile = overrideString(cfg.HTTPSPrivateKeyFile, firstEnv("DEVICE_GATEWAY_HTTPS_KEY_FILE"))
	cfg.PublicBaseURL = overrideString(cfg.PublicBaseURL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_PUBLIC_BASE_URL", "PUBLIC_BASE_URL"), "/"))
	cfg.Binding.TenantID = overrideString(cfg.Binding.TenantID, firstEnv("DEVICE_GATEWAY_TENANT_ID", "TENANT_ID"))
	cfg.Binding.ProductID = overrideString(cfg.Binding.ProductID, firstEnv("DEVICE_GATEWAY_PRODUCT_ID", "PRODUCT_ID"))
	cfg.Binding.DeviceID = overrideString(cfg.Binding.DeviceID, firstEnv("DEVICE_GATEWAY_DEVICE_ID", "CANONICAL_DEVICE_ID", "DEVICE_ID"))
	cfg.Binding.RobotDeviceID = overrideString(cfg.Binding.RobotDeviceID, firstEnv("DEVICE_GATEWAY_ROBOT_DEVICE_ID", "ROBOT_DEVICE_ID"))
	cfg.DeviceRegistry.MySQLDSN = overrideString(
		cfg.DeviceRegistry.MySQLDSN,
		firstNonEmpty(
			firstEnv("DEVICE_GATEWAY_MYSQL_DSN", "AGENT_MYSQL_DSN"),
			deriveMySQLDSNFromJDBCEnv(firstEnv("DB_URL"), firstEnv("DB_USERNAME"), os.Getenv("DB_PASSWORD")),
		),
	)
	cfg.DeviceRegistry.AuthMaterialFile = overrideString(cfg.DeviceRegistry.AuthMaterialFile, firstEnv("DEVICE_GATEWAY_AUTH_MATERIAL_FILE"))
	cfg.DeviceRegistry.LookupTimeout = durationEnv("DEVICE_GATEWAY_DEVICE_LOOKUP_TIMEOUT_SECONDS", cfg.DeviceRegistry.LookupTimeout)
	cfg.DeviceRegistry.StaleBindingTTL = durationEnv("DEVICE_GATEWAY_DEVICE_STALE_BINDING_TTL_SECONDS", cfg.DeviceRegistry.StaleBindingTTL)
	cfg.TokenSigningKey = overrideString(cfg.TokenSigningKey, firstEnv("DEVICE_GATEWAY_TOKEN_SIGNING_KEY"))
	cfg.TokenTTL = durationEnv("DEVICE_GATEWAY_TOKEN_TTL_SECONDS", cfg.TokenTTL)
	cfg.CurtimeSkew = durationEnv("DEVICE_GATEWAY_CURTIME_SKEW_SECONDS", cfg.CurtimeSkew)
	cfg.DownlinkOpusEnabled = boolEnv("DEVICE_GATEWAY_DOWNLINK_OPUS_ENABLED", cfg.DownlinkOpusEnabled)
	if value := firstEnv("DEVICE_GATEWAY_PCM_STREAM_PREFETCH_DEVICE_IDS"); value != "" {
		for _, id := range strings.Split(value, ",") {
			if id = strings.TrimSpace(id); id != "" {
				cfg.PCMStreamPrefetchDeviceIDs = append(cfg.PCMStreamPrefetchDeviceIDs, id)
			}
		}
	}
	cfg.AllowInsecureRegisteredDeviceAuth = boolEnv(
		"DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH",
		cfg.AllowInsecureRegisteredDeviceAuth,
	)
	cfg.AcceptExpiredRobotTokens = boolEnv("DEVICE_GATEWAY_ACCEPT_EXPIRED_ROBOT_TOKENS", cfg.AcceptExpiredRobotTokens)
	cfg.ICODecodeCmd = overrideString(cfg.ICODecodeCmd, firstEnv("DEVICE_GATEWAY_ICO_DECODE_CMD"))
	cfg.ICODecodeTimeout = durationEnv("DEVICE_GATEWAY_ICO_DECODE_TIMEOUT_SECONDS", cfg.ICODecodeTimeout)
	cfg.LogLevel = overrideString(cfg.LogLevel, strings.ToLower(firstEnv("DEVICE_GATEWAY_LOG_LEVEL")))
	cfg.Environment = overrideString(cfg.Environment, strings.ToLower(firstEnv("DEVICE_GATEWAY_ENV")))
	cfg.DebugToken = overrideString(cfg.DebugToken, firstEnv("DEVICE_GATEWAY_DEBUG_TOKEN"))
	cfg.InternalToken = overrideString(cfg.InternalToken, firstEnv("DEVICE_GATEWAY_INTERNAL_TOKEN"))
	cfg.LS26ControlGrantFile = overrideString(cfg.LS26ControlGrantFile, firstEnv("DEVICE_GATEWAY_LS26_CONTROL_GRANT_FILE"))
	cfg.LS26ControlMySQLDSN = overrideString(cfg.LS26ControlMySQLDSN, firstEnv("DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN"))
	if value := firstEnv("DEVICE_GATEWAY_LS26_SPEECH_ENABLED"); value != "" {
		cfg.LS26SpeechEnabled = value == "true"
	}
	cfg.LS26UplinkEnabled = firstEnv("DEVICE_GATEWAY_LS26_UPLINK_ENABLED") == "true"
	cfg.LS26UplinkGrantID = firstEnv("DEVICE_GATEWAY_LS26_UPLINK_GRANT_ID")
	cfg.LS26UplinkRobotID = firstEnv("DEVICE_GATEWAY_LS26_UPLINK_ROBOT_ID")
	cfg.DevConsoleEnabled = boolEnv("DEVICE_GATEWAY_DEV_CONSOLE_ENABLED", cfg.DevConsoleEnabled)
	cfg.DevConsoleSharedCanvasURL = overrideString(
		cfg.DevConsoleSharedCanvasURL,
		strings.TrimRight(firstEnv("DEVICE_GATEWAY_DEV_CONSOLE_SHARED_CANVAS_URL"), "/"),
	)
	cfg.SharedCanvasDeviceID = overrideString(
		cfg.SharedCanvasDeviceID,
		firstEnv("DEVICE_GATEWAY_SHARED_CANVAS_DEVICE_ID"),
	)
	cfg.XiaozhiDevBootstrapToken = overrideString(
		cfg.XiaozhiDevBootstrapToken,
		firstEnv("DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN"),
	)
	cfg.XiaozhiOTABootstrapEnabled = boolEnv(
		"DEVICE_GATEWAY_XIAOZHI_OTA_BOOTSTRAP_ENABLED",
		cfg.XiaozhiOTABootstrapEnabled,
	)
	cfg.TTSDeliveryMode = overrideString(cfg.TTSDeliveryMode, strings.ToLower(firstEnv("DEVICE_GATEWAY_TTS_DELIVERY_MODE")))
	cfg.DefaultTTSVoiceID = overrideString(cfg.DefaultTTSVoiceID, strings.TrimSpace(firstEnv("DEVICE_GATEWAY_DEFAULT_TTS_VOICE_ID")))
	cfg.ForceContinuousInteraction = boolEnv("DEVICE_GATEWAY_FORCE_CONTINUOUS_INTERACTION", cfg.ForceContinuousInteraction)
	cfg.AgentRuntime.Enabled = boolEnv("DEVICE_GATEWAY_AGENT_ENABLED", cfg.AgentRuntime.Enabled)
	cfg.AgentRuntime.Address = overrideString(cfg.AgentRuntime.Address, firstEnv("DEVICE_GATEWAY_AGENT_GRPC_ADDRESS", "DEVICE_GATEWAY_AGENT_RUNTIME_ADDRESS"))
	cfg.AgentRuntime.ManagementURL = overrideString(cfg.AgentRuntime.ManagementURL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_AGENT_MANAGEMENT_URL"), "/"))
	cfg.VoiceprintCaptureTool = overrideString(cfg.VoiceprintCaptureTool, firstEnv("DEVICE_GATEWAY_VOICEPRINT_CAPTURE_TOOL"))
	cfg.AgentServiceURL = overrideString(cfg.AgentServiceURL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_AGENT_SERVICE_URL", "AGENT_SERVICE_URL"), "/"))
	cfg.ConsumerServiceURL = overrideString(cfg.ConsumerServiceURL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_CONSUMER_SERVICE_URL", "CONSUMER_SERVICE_URL"), "/"))
	cfg.ConsumerInternalToken = overrideString(cfg.ConsumerInternalToken, firstEnv("DEVICE_GATEWAY_CONSUMER_INTERNAL_TOKEN"))
	cfg.AutoBindConsumerDevice = boolEnv("DEVICE_GATEWAY_AUTO_BIND_CONSUMER_DEVICE", cfg.AutoBindConsumerDevice)
	cfg.AudioVADURL = overrideString(cfg.AudioVADURL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_AUDIO_VAD_URL"), "/"))
	cfg.EasyTurnV2URL = overrideString(cfg.EasyTurnV2URL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_EASY_TURN_V2_URL"), "/"))
	cfg.EmojiSearchBaseURL = overrideString(cfg.EmojiSearchBaseURL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_EMOJI_SEARCH_BASE_URL"), "/"))
	cfg.EmojiSearchTimeout = durationEnv("DEVICE_GATEWAY_EMOJI_SEARCH_TIMEOUT_SECONDS", cfg.EmojiSearchTimeout)
	cfg.WakeWordResourceBaseURL = overrideString(cfg.WakeWordResourceBaseURL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_WAKE_WORD_RESOURCE_BASE_URL"), "/"))
	cfg.WakeWordResourceTimeout = durationEnv("DEVICE_GATEWAY_WAKE_WORD_RESOURCE_TIMEOUT_SECONDS", cfg.WakeWordResourceTimeout)
	cfg.IToyViewerURL = overrideString(cfg.IToyViewerURL, firstEnv("DEVICE_GATEWAY_ITOY_VIEWER_URL"))
	cfg.IToyViewerUpstreamURL = overrideString(cfg.IToyViewerUpstreamURL, firstEnv("DEVICE_GATEWAY_ITOY_VIEWER_UPSTREAM_URL"))
	cfg.WebSocketPingInterval = durationEnv("DEVICE_GATEWAY_WEBSOCKET_PING_INTERVAL_SECONDS", cfg.WebSocketPingInterval)
	cfg.WebSocketPongTimeout = durationEnv("DEVICE_GATEWAY_WEBSOCKET_PONG_TIMEOUT_SECONDS", cfg.WebSocketPongTimeout)
	cfg.WebSocketResumeGrace = durationEnv("DEVICE_GATEWAY_WEBSOCKET_RESUME_GRACE_SECONDS", cfg.WebSocketResumeGrace)
	cfg.ChatAudioMaxPCMBytes = intEnv("DEVICE_GATEWAY_CHAT_AUDIO_MAX_PCM_BYTES", cfg.ChatAudioMaxPCMBytes)
	cfg.AgentRuntime.WorkloadID = overrideString(cfg.AgentRuntime.WorkloadID, firstEnv("DEVICE_GATEWAY_AGENT_WORKLOAD_ID"))
	cfg.AgentRuntime.AgentID = overrideString(cfg.AgentRuntime.AgentID, firstEnv("DEVICE_GATEWAY_AGENT_ID"))
	cfg.AgentRuntime.ContractVersion = overrideString(cfg.AgentRuntime.ContractVersion, firstEnv("DEVICE_GATEWAY_AGENT_CONTRACT_VERSION"))
	cfg.AgentRuntime.DialTimeout = durationEnv("DEVICE_GATEWAY_AGENT_REQUEST_TIMEOUT_SECONDS", durationEnv("DEVICE_GATEWAY_AGENT_DIAL_TIMEOUT_SECONDS", cfg.AgentRuntime.DialTimeout))
	cfg.AgentRuntime.OpenAttempts = intEnv("DEVICE_GATEWAY_AGENT_OPEN_ATTEMPTS", cfg.AgentRuntime.OpenAttempts)
	cfg.AgentRuntime.CircuitThreshold = intEnv("DEVICE_GATEWAY_AGENT_CIRCUIT_BREAKER_THRESHOLD", cfg.AgentRuntime.CircuitThreshold)
	cfg.AgentRuntime.CircuitCooldown = durationEnv("DEVICE_GATEWAY_AGENT_CIRCUIT_BREAKER_COOLDOWN_SECONDS", cfg.AgentRuntime.CircuitCooldown)
	cfg.AgentRuntime.SemanticEOUContinuationGap = durationEnv("DEVICE_GATEWAY_AGENT_SEMANTIC_EOU_CONTINUATION_GAP_SECONDS", cfg.AgentRuntime.SemanticEOUContinuationGap)
	cfg.AgentRuntime.TLSCAFile = overrideString(cfg.AgentRuntime.TLSCAFile, firstEnv("DEVICE_GATEWAY_AGENT_TLS_CA_FILE"))
	cfg.AgentRuntime.TLSCertificateFile = overrideString(cfg.AgentRuntime.TLSCertificateFile, firstEnv("DEVICE_GATEWAY_AGENT_TLS_CERT_FILE"))
	cfg.AgentRuntime.TLSPrivateKeyFile = overrideString(cfg.AgentRuntime.TLSPrivateKeyFile, firstEnv("DEVICE_GATEWAY_AGENT_TLS_KEY_FILE"))
	cfg.AgentRuntime.TLSServerName = overrideString(cfg.AgentRuntime.TLSServerName, firstEnv("DEVICE_GATEWAY_AGENT_TLS_SERVER_NAME"))
	cfg.Phase6Gateway.Mode = normalizePhase6GatewayMode(overrideString(string(cfg.Phase6Gateway.Mode), firstEnv("DEVICE_GATEWAY_PHASE6_MODE")))
	cfg.Phase6Gateway.ResponseProvider = strings.ToLower(strings.TrimSpace(overrideString(cfg.Phase6Gateway.ResponseProvider, firstEnv("DEVICE_GATEWAY_RESPONSE_DECISION_PROVIDER"))))
	if cfg.Phase6Gateway.ResponseProvider == "" {
		cfg.Phase6Gateway.ResponseProvider = "fastdecide"
	}
	cfg.Phase6Gateway.ProfileHTTPURL = overrideString(cfg.Phase6Gateway.ProfileHTTPURL, strings.TrimSpace(firstEnv("DEVICE_GATEWAY_PHASE6_PROFILE_HTTP_URL")))
	cfg.Phase6Gateway.KWSURL = strings.TrimSpace(firstEnv("DEVICE_GATEWAY_QUIET_KWS_URL"))
	if value := strings.TrimSpace(firstEnv("DEVICE_GATEWAY_WAKE_REQUIRED_DEVICE_IDS")); value != "" {
		for _, id := range strings.Split(value, ",") {
			if id = strings.TrimSpace(id); id != "" {
				cfg.Phase6Gateway.WakeRequiredDeviceIDs = append(cfg.Phase6Gateway.WakeRequiredDeviceIDs, id)
			}
		}
	}
	for _, id := range strings.Split(firstEnv("DEVICE_GATEWAY_CONTINUOUS_DIALOGUE_DEVICE_IDS"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			cfg.Phase6Gateway.ContinuousDialogueDeviceIDs = append(cfg.Phase6Gateway.ContinuousDialogueDeviceIDs, id)
		}
	}
	cfg.Phase6Gateway.FastDecideEndpoint = strings.TrimSpace(overrideString(cfg.Phase6Gateway.FastDecideEndpoint, firstEnv("DEVICE_GATEWAY_FAST_DECIDE_ENDPOINT")))
	cfg.Phase6Gateway.SAABroker = overrideString("https://broker.attentionlabs.ai", firstEnv("DEVICE_GATEWAY_SAA_BROKER"))
	cfg.Phase6Gateway.SAAAPIKey = strings.TrimSpace(firstEnv("SAA_API_KEY"))
	cfg.Phase6Gateway.JevAPIKey = strings.TrimSpace(firstEnv("DEVICE_GATEWAY_JEV_API_KEY"))
	cfg.Phase6Gateway.JevModel = overrideString("typesafe/jev-1.13", firstEnv("DEVICE_GATEWAY_JEV_MODEL"))
	cfg.Phase6Gateway.JevTimeout = 2 * time.Second
	switch cfg.Phase6Gateway.ResponseProvider {
	case "", "disabled":
	case "saa":
		if cfg.Phase6Gateway.SAAAPIKey == "" || cfg.Phase6Gateway.SAABroker != "https://broker.attentionlabs.ai" {
			return fmt.Errorf("SAA requires an API key and the official HTTPS broker")
		}
	case "jev":
		if cfg.Phase6Gateway.JevAPIKey == "" {
			return fmt.Errorf("Jev requires DEVICE_GATEWAY_JEV_API_KEY")
		}
	case "fastdecide":
		if err := validateAudioVADURL(cfg.Phase6Gateway.FastDecideEndpoint); err != nil || cfg.Phase6Gateway.FastDecideEndpoint == "" {
			return fmt.Errorf("FastDecide requires DEVICE_GATEWAY_FAST_DECIDE_ENDPOINT")
		}
	default:
		return fmt.Errorf("DEVICE_GATEWAY_RESPONSE_DECISION_PROVIDER must be disabled, saa, fastdecide or jev")
	}
	if value := firstEnv("DEVICE_GATEWAY_PHASE6_ENABLE_SPEAKER_IDENTITY"); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("invalid speaker identity switch: %w", err)
		}
		cfg.Phase6Gateway.SpeakerIdentityEnabled = enabled
	}
	if value := firstEnv("DEVICE_GATEWAY_PHASE6_SENTENCE_EXPRESSION_ENABLED"); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("invalid sentence expression switch: %w", err)
		}
		cfg.Phase6Gateway.SentenceExpressionEnabled = enabled
	}
	if value := firstEnv("DEVICE_GATEWAY_PHASE6_EMOJI_EXPRESSION_ENABLED"); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("invalid emoji expression switch: %w", err)
		}
		cfg.Phase6Gateway.EmojiExpressionEnabled = enabled
	}
	cfg.Phase6Gateway.MySQLDSN = overrideString(cfg.Phase6Gateway.MySQLDSN, firstEnv("DEVICE_GATEWAY_PHASE6_MYSQL_DSN"))
	cfg.Phase6Gateway.SpeechIdentityAddress = overrideString(cfg.Phase6Gateway.SpeechIdentityAddress, firstEnv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_ADDRESS", "DEVICE_GATEWAY_SPEECH_IDENTITY_GRPC_ADDRESS"))
	cfg.Phase6Gateway.SpeechIdentityHTTPURL = overrideString(cfg.Phase6Gateway.SpeechIdentityHTTPURL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_HTTP_URL"), "/"))
	cfg.Phase6Gateway.SpeechIdentitySecurity = overridePhase6GRPCSecurityEnv(
		cfg.Phase6Gateway.SpeechIdentitySecurity,
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_SECURITY_MODE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_CA_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_CERT_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_KEY_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_TLS_SERVER_NAME",
	)
	cfg.Phase6Gateway.SpeechSynthesisAddress = overrideString(cfg.Phase6Gateway.SpeechSynthesisAddress, firstEnv("DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS", "DEVICE_GATEWAY_SPEECH_SYNTHESIS_GRPC_ADDRESS"))
	cfg.Phase6Gateway.SpeechSynthesisSecurity = overridePhase6GRPCSecurityEnv(
		cfg.Phase6Gateway.SpeechSynthesisSecurity,
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_SECURITY_MODE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_TLS_CA_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_TLS_CERT_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_TLS_KEY_FILE",
		"DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_TLS_SERVER_NAME",
	)
	cfg.Phase6Gateway.GatewayInstanceID = overrideString(cfg.Phase6Gateway.GatewayInstanceID, firstEnv("DEVICE_GATEWAY_PHASE6_GATEWAY_INSTANCE_ID"))
	cfg.Phase6Gateway.RequestTimeout = durationEnv("DEVICE_GATEWAY_PHASE6_REQUEST_TIMEOUT_SECONDS", cfg.Phase6Gateway.RequestTimeout)
	cfg.Phase6Gateway.TurnTimeout = durationEnv("DEVICE_GATEWAY_PHASE6_TURN_TIMEOUT_SECONDS", cfg.Phase6Gateway.TurnTimeout)
	cfg.Phase6Gateway.SemanticEOUURL = overrideString(cfg.Phase6Gateway.SemanticEOUURL, strings.TrimRight(firstEnv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_URL"), "/"))
	cfg.Phase6Gateway.SemanticEOUAPIToken = overrideString(cfg.Phase6Gateway.SemanticEOUAPIToken, firstEnv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_API_TOKEN"))
	cfg.Phase6Gateway.SemanticEOUTimeout = durationMillisEnv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_TIMEOUT_MS", cfg.Phase6Gateway.SemanticEOUTimeout)
	cfg.Phase6Gateway.SemanticEOUWeakHold = durationMillisEnv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_WEAK_HOLD_MS", cfg.Phase6Gateway.SemanticEOUWeakHold)
	cfg.Phase6Gateway.SemanticEOUStrongHold = durationMillisEnv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_STRONG_HOLD_MS", cfg.Phase6Gateway.SemanticEOUStrongHold)
	cfg.Phase6Gateway.SemanticEOUHoldMax = durationMillisEnv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_HOLD_MAX_MS", cfg.Phase6Gateway.SemanticEOUHoldMax)
	return nil
}

func overridePhase6GRPCSecurityEnv(target Phase6GRPCSecurity, modeKey, caKey, certKey, keyKey, serverNameKey string) Phase6GRPCSecurity {
	target.Mode = normalizePhase6GRPCSecurityMode(overrideString(string(target.Mode), firstEnv(modeKey)))
	target.CAFile = overrideString(target.CAFile, firstEnv(caKey))
	target.CertificateFile = overrideString(target.CertificateFile, firstEnv(certKey))
	target.PrivateKeyFile = overrideString(target.PrivateKeyFile, firstEnv(keyKey))
	target.ServerName = overrideString(target.ServerName, firstEnv(serverNameKey))
	return target
}

func deriveMySQLDSNFromJDBCEnv(jdbcURL string, username string, password string) string {
	jdbcURL = strings.TrimSpace(jdbcURL)
	username = strings.TrimSpace(username)
	if jdbcURL == "" || username == "" || password == "" || !strings.HasPrefix(jdbcURL, "jdbc:mysql://") {
		return ""
	}
	parsed, err := url.Parse(strings.TrimPrefix(jdbcURL, "jdbc:"))
	if err != nil {
		return ""
	}
	database := strings.TrimPrefix(parsed.Path, "/")
	if parsed.Host == "" || database == "" {
		return ""
	}
	driverConfig := mysqldriver.NewConfig()
	driverConfig.User = username
	driverConfig.Passwd = password
	driverConfig.Net = "tcp"
	driverConfig.Addr = parsed.Host
	driverConfig.DBName = database
	driverConfig.ParseTime = true
	driverConfig.Loc = time.UTC
	driverConfig.Timeout = 5 * time.Second
	driverConfig.ReadTimeout = 10 * time.Second
	driverConfig.WriteTimeout = 10 * time.Second
	driverConfig.Params = map[string]string{"charset": "utf8mb4"}
	return driverConfig.FormatDSN()
}

func applyFileAgentRuntime(target *AgentRuntime, source fileAgentRuntime) {
	if source.Enabled != nil {
		target.Enabled = *source.Enabled
	}
	target.Address = overrideString(target.Address, source.Address)
	target.ManagementURL = overrideString(target.ManagementURL, strings.TrimRight(source.ManagementURL, "/"))
	target.WorkloadID = overrideString(target.WorkloadID, source.WorkloadID)
	target.AgentID = overrideString(target.AgentID, source.AgentID)
	target.ContractVersion = overrideString(target.ContractVersion, source.ContractVersion)
	target.TLSCAFile = overrideString(target.TLSCAFile, source.TLSCAFile)
	target.TLSCertificateFile = overrideString(target.TLSCertificateFile, source.TLSCertificateFile)
	target.TLSPrivateKeyFile = overrideString(target.TLSPrivateKeyFile, source.TLSPrivateKeyFile)
	target.TLSServerName = overrideString(target.TLSServerName, source.TLSServerName)
	if source.DialTimeoutSeconds != nil && *source.DialTimeoutSeconds > 0 {
		target.DialTimeout = time.Duration(*source.DialTimeoutSeconds) * time.Second
	}
	if source.OpenAttempts != nil && *source.OpenAttempts > 0 {
		target.OpenAttempts = *source.OpenAttempts
	}
	if source.CircuitThreshold != nil && *source.CircuitThreshold > 0 {
		target.CircuitThreshold = *source.CircuitThreshold
	}
	if source.CircuitCooldownSeconds != nil && *source.CircuitCooldownSeconds > 0 {
		target.CircuitCooldown = time.Duration(*source.CircuitCooldownSeconds) * time.Second
	}
	if source.SemanticEOUContinuationGapSeconds != nil && *source.SemanticEOUContinuationGapSeconds > 0 {
		target.SemanticEOUContinuationGap = time.Duration(*source.SemanticEOUContinuationGapSeconds) * time.Second
	}
}

func applyFilePhase6Gateway(target *Phase6Gateway, source filePhase6Gateway) {
	if source.EmojiExpressionEnabled != nil {
		target.EmojiExpressionEnabled = *source.EmojiExpressionEnabled
	}
	if source.SentenceExpressionEnabled != nil {
		target.SentenceExpressionEnabled = *source.SentenceExpressionEnabled
	}
	target.Mode = normalizePhase6GatewayMode(overrideString(string(target.Mode), source.Mode))
	target.MySQLDSN = overrideString(target.MySQLDSN, strings.TrimSpace(source.MySQLDSN))
	target.SpeechIdentityAddress = overrideString(target.SpeechIdentityAddress, strings.TrimSpace(source.SpeechIdentityAddress))
	if source.SpeakerIdentityEnabled != nil {
		target.SpeakerIdentityEnabled = *source.SpeakerIdentityEnabled
	}
	target.SpeechIdentityHTTPURL = overrideString(target.SpeechIdentityHTTPURL, strings.TrimRight(strings.TrimSpace(source.SpeechIdentityHTTPURL), "/"))
	target.SpeechIdentitySecurity = applyFilePhase6GRPCSecurity(target.SpeechIdentitySecurity, source.SpeechIdentitySecurity)
	target.SpeechSynthesisAddress = overrideString(target.SpeechSynthesisAddress, strings.TrimSpace(source.SpeechSynthesisAddress))
	target.SpeechSynthesisSecurity = applyFilePhase6GRPCSecurity(target.SpeechSynthesisSecurity, source.SpeechSynthesisSecurity)
	target.GatewayInstanceID = overrideString(target.GatewayInstanceID, strings.TrimSpace(source.GatewayInstanceID))
	target.SemanticEOUURL = overrideString(target.SemanticEOUURL, strings.TrimRight(strings.TrimSpace(source.SemanticEOUURL), "/"))
	if source.SemanticEOUTimeoutMS != nil && *source.SemanticEOUTimeoutMS > 0 {
		target.SemanticEOUTimeout = time.Duration(*source.SemanticEOUTimeoutMS) * time.Millisecond
	}
	if source.SemanticEOUWeakHoldMS != nil && *source.SemanticEOUWeakHoldMS > 0 {
		target.SemanticEOUWeakHold = time.Duration(*source.SemanticEOUWeakHoldMS) * time.Millisecond
	}
	if source.SemanticEOUStrongHoldMS != nil && *source.SemanticEOUStrongHoldMS > 0 {
		target.SemanticEOUStrongHold = time.Duration(*source.SemanticEOUStrongHoldMS) * time.Millisecond
	}
	if source.SemanticEOUHoldMaxMS != nil && *source.SemanticEOUHoldMaxMS > 0 {
		target.SemanticEOUHoldMax = time.Duration(*source.SemanticEOUHoldMaxMS) * time.Millisecond
	}
}

func applyFilePhase6GRPCSecurity(target Phase6GRPCSecurity, source filePhase6GRPCSecurity) Phase6GRPCSecurity {
	target.Mode = normalizePhase6GRPCSecurityMode(overrideString(string(target.Mode), source.Mode))
	target.CAFile = overrideString(target.CAFile, strings.TrimSpace(source.CAFile))
	target.CertificateFile = overrideString(target.CertificateFile, strings.TrimSpace(source.CertificateFile))
	target.PrivateKeyFile = overrideString(target.PrivateKeyFile, strings.TrimSpace(source.PrivateKeyFile))
	target.ServerName = overrideString(target.ServerName, strings.TrimSpace(source.ServerName))
	return target
}

func normalizePhase6GatewayMode(mode string) Phase6GatewayMode {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = string(DefaultPhase6GatewayMode)
	}
	return Phase6GatewayMode(mode)
}

func normalizePhase6GRPCSecurityMode(mode string) Phase6GRPCSecurityMode {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = string(Phase6GRPCSecurityInsecure)
	}
	return Phase6GRPCSecurityMode(mode)
}

func normalizePhase6GRPCSecurity(security Phase6GRPCSecurity) Phase6GRPCSecurity {
	security.Mode = normalizePhase6GRPCSecurityMode(string(security.Mode))
	security.CAFile = strings.TrimSpace(security.CAFile)
	security.CertificateFile = strings.TrimSpace(security.CertificateFile)
	security.PrivateKeyFile = strings.TrimSpace(security.PrivateKeyFile)
	security.ServerName = strings.TrimSpace(security.ServerName)
	return security
}

func finalize(cfg *Config) {
	if cfg.TTSDeliveryMode == "" {
		cfg.TTSDeliveryMode = "single_url_stream"
	}
	if cfg.Phase6Gateway.Mode == "" {
		cfg.Phase6Gateway.Mode = DefaultPhase6GatewayMode
	}
	if cfg.Phase6Gateway.RequestTimeout <= 0 {
		cfg.Phase6Gateway.RequestTimeout = DefaultPhase6RequestTimeout
	}
	if cfg.Phase6Gateway.TurnTimeout <= 0 {
		cfg.Phase6Gateway.TurnTimeout = DefaultPhase6TurnTimeout
	}
	if strings.TrimSpace(cfg.Phase6Gateway.SemanticEOUURL) == "" {
		cfg.Phase6Gateway.SemanticEOUURL = strings.TrimRight(strings.TrimSpace(cfg.AudioVADURL), "/")
	}
	if cfg.Phase6Gateway.SemanticEOUTimeout <= 0 {
		cfg.Phase6Gateway.SemanticEOUTimeout = DefaultPhase6SemanticEOUTimeout
	}
	if cfg.Phase6Gateway.SemanticEOUWeakHold <= 0 {
		cfg.Phase6Gateway.SemanticEOUWeakHold = DefaultPhase6SemanticEOUWeakHoldWindow
	}
	if cfg.Phase6Gateway.SemanticEOUStrongHold <= 0 {
		cfg.Phase6Gateway.SemanticEOUStrongHold = DefaultPhase6SemanticEOUStrongHoldWindow
	}
	if cfg.Phase6Gateway.SemanticEOUHoldMax <= 0 {
		cfg.Phase6Gateway.SemanticEOUHoldMax = DefaultPhase6SemanticEOUHoldMaxDuration
	}
	if strings.TrimSpace(cfg.Phase6Gateway.MySQLDSN) == "" {
		cfg.Phase6Gateway.MySQLDSN = strings.TrimSpace(cfg.DeviceRegistry.MySQLDSN)
	}
	cfg.Phase6Gateway.SpeechIdentitySecurity = normalizePhase6GRPCSecurity(cfg.Phase6Gateway.SpeechIdentitySecurity)
	cfg.Phase6Gateway.SpeechIdentityHTTPURL = strings.TrimRight(strings.TrimSpace(cfg.Phase6Gateway.SpeechIdentityHTTPURL), "/")
	cfg.Phase6Gateway.SpeechSynthesisSecurity = normalizePhase6GRPCSecurity(cfg.Phase6Gateway.SpeechSynthesisSecurity)
	if strings.TrimSpace(cfg.Phase6Gateway.GatewayInstanceID) == "" {
		cfg.Phase6Gateway.GatewayInstanceID = "device-gateway"
	}
	if cfg.Binding.RobotDeviceID == "" {
		cfg.Binding.RobotDeviceID = cfg.Binding.DeviceID
	}
	if cfg.WebSocketPingInterval <= 0 {
		cfg.WebSocketPingInterval = DefaultWebSocketPingInterval
	}
	if cfg.WebSocketPongTimeout <= 0 {
		cfg.WebSocketPongTimeout = DefaultWebSocketPongTimeout
	}
	if cfg.WebSocketResumeGrace <= 0 {
		cfg.WebSocketResumeGrace = DefaultWebSocketResumeGrace
	}
}

func validateAgentRuntime(agent AgentRuntime, environment string) error {
	if !agent.Enabled {
		return nil
	}
	if strings.TrimSpace(agent.Address) == "" {
		if environment == EnvironmentProd {
			return errors.New("production requires agent_runtime.address")
		}
		return nil
	}
	if strings.TrimSpace(agent.ManagementURL) == "" || strings.TrimSpace(agent.WorkloadID) == "" || strings.TrimSpace(agent.AgentID) == "" ||
		strings.TrimSpace(agent.ContractVersion) == "" || agent.DialTimeout <= 0 || agent.OpenAttempts <= 0 || agent.CircuitThreshold <= 0 || agent.CircuitCooldown <= 0 || agent.SemanticEOUContinuationGap <= 0 {
		return errors.New("agent_runtime address, management_url, workload_id, agent_id, contract_version, positive dial_timeout, open_attempts, circuit_breaker_threshold, circuit_breaker_cooldown and semantic_eou_continuation_gap are required")
	}
	tlsValues := []string{agent.TLSCAFile, agent.TLSCertificateFile, agent.TLSPrivateKeyFile}
	present := 0
	for _, value := range tlsValues {
		if strings.TrimSpace(value) != "" {
			present++
		}
	}
	if present != 0 && present != len(tlsValues) {
		return errors.New("agent_runtime mTLS requires CA, certificate and private key together")
	}
	if environment == EnvironmentProd && present != len(tlsValues) {
		return errors.New("production Agent integration requires mTLS")
	}
	return nil
}

func validatePhase6Gateway(phase6 Phase6Gateway) error {
	switch phase6.Mode {
	case Phase6GatewayModeDisabled, Phase6GatewayModeShadow, Phase6GatewayModeCutover:
	default:
		return fmt.Errorf("invalid phase6_gateway.mode %q: expected disabled, shadow, or cutover", phase6.Mode)
	}
	if phase6.Enabled() && phase6.RequestTimeout <= 0 {
		return errors.New("phase6_gateway.request_timeout must be positive when enabled")
	}
	if phase6.Enabled() && strings.TrimSpace(phase6.MySQLDSN) == "" {
		return errors.New("phase6_gateway.mysql_dsn is required when enabled")
	}
	if phase6.Enabled() && (phase6.SemanticEOUTimeout <= 0 || phase6.SemanticEOUWeakHold <= 0 ||
		phase6.SemanticEOUStrongHold <= 0 || phase6.SemanticEOUHoldMax <= 0) {
		return errors.New("phase6_gateway semantic EOU timeout and hold windows must be positive when enabled")
	}
	if phase6.Enabled() && phase6.SemanticEOUHoldMax < phase6.SemanticEOUWeakHold {
		return errors.New("phase6_gateway semantic EOU hold max must not be shorter than the weak hold window")
	}
	if err := validateHTTPOrigin("phase6_gateway.semantic_eou_url", phase6.SemanticEOUURL); err != nil {
		return err
	}
	if err := validatePhase6GRPCSecurity("speech_identity", phase6.SpeechIdentitySecurity); err != nil {
		return err
	}
	if err := validatePhase6GRPCSecurity("speech_synthesis", phase6.SpeechSynthesisSecurity); err != nil {
		return err
	}
	return nil
}

func validatePhase6GatewayCutover(phase6 Phase6Gateway, agent AgentRuntime, environment string) error {
	secureRequired := phase6.Cutover() || (phase6.Enabled() && environment == EnvironmentProd)
	if secureRequired {
		if !phase6GRPCSecurityTerminatesSecurely(phase6.SpeechIdentitySecurity) {
			return errors.New("phase6_gateway speech_identity grpc security must be tls, mtls, or mesh in cutover/production")
		}
		if !phase6GRPCSecurityTerminatesSecurely(phase6.SpeechSynthesisSecurity) {
			return errors.New("phase6_gateway speech_synthesis grpc security must be tls, mtls, or mesh in cutover/production")
		}
	}
	if !phase6.Cutover() {
		return nil
	}
	if !agent.Enabled || strings.TrimSpace(agent.Address) == "" {
		return errors.New("phase6_gateway cutover requires enabled agent_runtime.address for canonical GatewayRuntimeService")
	}
	if strings.TrimSpace(phase6.SpeechIdentityAddress) == "" {
		return errors.New("phase6_gateway cutover requires speech_identity_grpc_address")
	}
	if strings.TrimSpace(phase6.SpeechSynthesisAddress) == "" {
		return errors.New("phase6_gateway cutover requires speech_synthesis_grpc_address")
	}
	if strings.TrimSpace(phase6.SemanticEOUURL) == "" {
		return errors.New("phase6_gateway cutover requires semantic_eou_url")
	}
	return nil
}

func validateHTTPOrigin(name, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return fmt.Errorf("%s must be an HTTP(S) origin", name)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return nil
	default:
		return fmt.Errorf("%s must use http or https", name)
	}
}

func validatePhase6GRPCSecurity(name string, security Phase6GRPCSecurity) error {
	switch security.Mode {
	case Phase6GRPCSecurityInsecure, Phase6GRPCSecurityTLS, Phase6GRPCSecurityMTLS, Phase6GRPCSecurityMesh:
	default:
		return fmt.Errorf("phase6_gateway %s grpc security mode %q must be insecure, tls, mtls, or mesh", name, security.Mode)
	}
	if security.Mode == Phase6GRPCSecurityMesh {
		if security.CAFile != "" || security.CertificateFile != "" || security.PrivateKeyFile != "" || security.ServerName != "" {
			return fmt.Errorf("phase6_gateway %s grpc mesh mode must not also set app TLS files", name)
		}
		return nil
	}
	if security.Mode == Phase6GRPCSecurityTLS || security.Mode == Phase6GRPCSecurityMTLS {
		if security.CAFile == "" || security.ServerName == "" {
			return fmt.Errorf("phase6_gateway %s grpc %s requires ca_file and server_name", name, security.Mode)
		}
	}
	certPresent := security.CertificateFile != ""
	keyPresent := security.PrivateKeyFile != ""
	if certPresent != keyPresent {
		return fmt.Errorf("phase6_gateway %s grpc client certificate and private key must be configured together", name)
	}
	if security.Mode == Phase6GRPCSecurityMTLS && (!certPresent || !keyPresent) {
		return fmt.Errorf("phase6_gateway %s grpc mtls requires client certificate and private key", name)
	}
	return nil
}

func phase6GRPCSecurityTerminatesSecurely(security Phase6GRPCSecurity) bool {
	switch security.Mode {
	case Phase6GRPCSecurityTLS, Phase6GRPCSecurityMTLS, Phase6GRPCSecurityMesh:
		return true
	default:
		return false
	}
}

func validateAudioVADURL(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return errors.New("audio_vad_url must be an HTTP(S) or WebSocket origin")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "ws", "wss":
		return nil
	default:
		return errors.New("audio_vad_url must use http, https, ws or wss")
	}
}

func validateEasyTurnV2URL(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return errors.New("easy_turn_v2_url must be a WebSocket endpoint")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "ws", "wss":
		return nil
	default:
		return errors.New("easy_turn_v2_url must use ws or wss")
	}
}

func validateHTTPSListener(cfg Config) error {
	addr := strings.TrimSpace(cfg.HTTPSAddr)
	certificateFile := strings.TrimSpace(cfg.HTTPSCertificateFile)
	privateKeyFile := strings.TrimSpace(cfg.HTTPSPrivateKeyFile)
	configured := 0
	for _, value := range []string{addr, certificateFile, privateKeyFile} {
		if value != "" {
			configured++
		}
	}
	if configured == 0 {
		return nil
	}
	if addr == "" || certificateFile == "" || privateKeyFile == "" {
		return errors.New("HTTPS requires https_addr, https_cert_file and https_key_file together")
	}
	if addr == strings.TrimSpace(cfg.Addr) {
		return errors.New("https_addr must differ from addr so HTTP and HTTPS listeners do not conflict")
	}
	if _, err := tls.LoadX509KeyPair(certificateFile, privateKeyFile); err != nil {
		return fmt.Errorf("load HTTPS certificate/key: %w", err)
	}
	return nil
}

func isValidEnvironment(environment string) bool {
	switch environment {
	case EnvironmentDev, EnvironmentTest, EnvironmentProd:
		return true
	default:
		return false
	}
}

func fileDuration(name string, seconds *int, fallback time.Duration) (time.Duration, error) {
	if seconds == nil {
		return fallback, nil
	}
	if *seconds <= 0 {
		return 0, fmt.Errorf("%s must be greater than zero", name)
	}
	return time.Duration(*seconds) * time.Second, nil
}

func firstEnv(keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func overrideString(fallback string, value string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func durationEnv(key string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	seconds, err := strconv.Atoi(value)
	if err != nil || seconds <= 0 {
		return fallback
	}
	return time.Duration(seconds) * time.Second
}

func durationMillisEnv(key string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	milliseconds, err := strconv.Atoi(value)
	if err != nil || milliseconds <= 0 {
		return fallback
	}
	return time.Duration(milliseconds) * time.Millisecond
}

func boolEnv(key string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func intEnv(key string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

// ValidateLS26Uplink validates only the explicit integration configuration.
// Runtime readiness and current grant capability are checked by the server.
func ValidateLS26Uplink(cfg Config) error {
	configured := cfg.LS26UplinkGrantID != "" || cfg.LS26UplinkRobotID != ""
	if !cfg.LS26UplinkEnabled && !configured {
		return nil
	}
	if strings.TrimSpace(cfg.LS26UplinkGrantID) == "" || strings.TrimSpace(cfg.LS26UplinkRobotID) == "" || strings.TrimSpace(cfg.LS26ControlGrantFile) == "" {
		return errors.New("LS26 uplink requires exact grant, robot and grant file")
	}
	// Retained ownership must still pass through Phase6 after rollout is off.
	// Disabling Phase6 would bypass the ledger and admit the legacy runtime.
	if !cfg.Phase6Gateway.Cutover() {
		return errors.New("configured LS26 uplink requires Phase6 cutover, including rollback")
	}
	return nil
}
