package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"device-gateway/internal/agentbridge"
	"device-gateway/internal/agentclient"
	"device-gateway/internal/audio"
	"device-gateway/internal/command"
	"device-gateway/internal/config"
	"device-gateway/internal/deviceregistry"
	"device-gateway/internal/ls26control"
	"device-gateway/internal/ls26uplink"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/twin"
	"device-gateway/internal/voicecoord"
	"device-gateway/internal/ws"
)

type Server struct {
	ls26Uplink        ls26uplink.Store
	ls26UplinkProcess string
	ls26UplinkDevice  string
	ls26UplinkRobot   string
	ls26UplinkScope   ls26uplink.Scope
	ls26Operations    ls26control.Store
	ls26CatalogEpochs sync.Map // session id -> epoch whose catalog was read from the actual device
	otaCredentials    map[string]otaCredential

	config             config.Config
	logger             *observability.Logger
	twins              *twin.Store
	commands           *command.Ledger
	tts                *ttsStore
	ttsStreams         *ttsStreamStore
	audio              audio.Decoder
	agent              agentbridge.Runtime
	agentControl       *agentclient.Client
	assets             AssetUploader
	photoCapturesMu    sync.Mutex
	photoCaptures      map[string]pendingPhotoCapture
	deviceLogUploadsMu sync.Mutex
	deviceLogUploads   map[string]*deviceLogUploadTicket
	devices            deviceregistry.Registry
	accountVerifier    deviceregistry.AccountBindingVerifier
	partnerDirectory   *deviceregistry.HTTPPartnerDirectory
	phase6             phase6CoordinatorFactory
	phase6Store        phase6.DurableStore
	// Explicit rollout switch; device negotiation and durable ports still gate use.
	sentenceEgressEnabled bool

	phase6SemanticEOU  phase6SemanticEOUClassifier
	phase6InitErr      error
	phase6OutboxCtx    context.Context
	phase6OutboxCancel context.CancelFunc
	phase6OutboxWG     sync.WaitGroup
	// bindingCache is intentionally only an availability fallback. Entries are
	// added after the binding's checksum has been verified and are used only
	// when the authoritative registry is temporarily unavailable, never when a
	// device is explicitly not found.
	bindingCacheMu         sync.RWMutex
	bindingCache           map[string]cachedBinding
	bindingCacheTTL        time.Duration
	emojiClient            *http.Client
	emojiCache             sync.Map
	wakeWordResourceClient *http.Client

	sessionsMu sync.RWMutex
	sessions   map[string]*Session
	// sessionsChanged is closed and replaced whenever the session set changes,
	// allowing Shutdown to wait without polling.
	sessionsChanged chan struct{}
	shuttingDown    bool

	totalSessions             atomic.Int64
	activeSessions            atomic.Int64
	eventsSeen                atomic.Int64
	statusSeen                atomic.Int64
	audioFramesSeen           atomic.Int64
	unsupportedAudioFrames    atomic.Int64
	controlResumes            atomic.Int64
	controlResumeTimeouts     atomic.Int64
	applicationAnnouncementMu sync.Mutex
	applicationAnnouncements  map[string]string
}

type cachedBinding struct {
	binding   config.Binding
	cachedAt  time.Time
	expiresAt time.Time
}

type Dependencies struct {
	LS26ControlStore       ls26control.Store
	LS26UplinkStore        ls26uplink.Store
	AgentRuntime           agentbridge.Runtime
	AgentClient            *agentclient.Client
	AssetUploader          AssetUploader
	DeviceRegistry         deviceregistry.Registry
	AccountBindingVerifier deviceregistry.AccountBindingVerifier
	Phase6Factory          phase6CoordinatorFactory
	Phase6Store            phase6.DurableStore
	Phase6SemanticEOU      phase6SemanticEOUClassifier
}

func NewServer(cfg config.Config, logger *observability.Logger) *Server {
	return NewServerWithDependencies(cfg, logger, Dependencies{})
}

func NewServerWithDependencies(cfg config.Config, logger *observability.Logger, dependencies Dependencies) *Server {
	phase6Store := dependencies.Phase6Store
	var phase6InitErr error
	if cfg.Phase6Gateway.Enabled() && phase6Store == nil && dependencies.Phase6Factory == nil {
		timeout := cfg.Phase6Gateway.RequestTimeout
		if timeout <= 0 {
			timeout = config.DefaultPhase6RequestTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		phase6Store, phase6InitErr = phase6.OpenMySQLStore(ctx, cfg.Phase6Gateway.MySQLDSN)
		cancel()
		if phase6InitErr != nil && logger != nil {
			logger.Error("device_gateway.phase6.mysql_unavailable", map[string]any{"error": phase6InitErr.Error()})
		}
	}
	devices := dependencies.DeviceRegistry
	if devices == nil {
		if cfg.DeviceRegistry.MySQLDSN != "" || cfg.DeviceRegistry.AuthMaterialFile != "" {
			registry, err := deviceregistry.OpenWithAuthMaterial(cfg.DeviceRegistry.MySQLDSN, cfg.DeviceRegistry.AuthMaterialFile)
			if err != nil {
				logger.Error("device_gateway.device_registry.unavailable", map[string]any{"error": err.Error()})
			} else {
				devices = registry
			}
		} else {
			// Direct Config construction is used by focused tests. Loaded production
			// configuration supplies DEVICE_GATEWAY_MYSQL_DSN/AGENT_MYSQL_DSN.
			devices = deviceregistry.Static{Binding: cfg.Binding}
		}
	}
	bindingCacheTTL := cfg.DeviceRegistry.StaleBindingTTL
	accountVerifier := dependencies.AccountBindingVerifier
	if accountVerifier == nil && cfg.ConsumerServiceURL != "" && cfg.ConsumerInternalToken != "" {
		verifier, err := deviceregistry.NewHTTPConsumerBindingVerifier(cfg.ConsumerServiceURL, cfg.ConsumerInternalToken)
		if err == nil {
			accountVerifier = verifier
		} else if logger != nil {
			logger.Error("device_gateway.consumer_ownership.unavailable", map[string]any{"reason": "authority_configuration_invalid"})
		}
	}
	var partnerDirectory *deviceregistry.HTTPPartnerDirectory
	if cfg.PartnerAuthorizationURL != "" {
		partnerDirectory = deviceregistry.NewHTTPPartnerDirectory(cfg.PartnerAuthorizationURL, cfg.PartnerAuthorizationToken)
	}
	if bindingCacheTTL <= 0 {
		bindingCacheTTL = config.DefaultDeviceRegistryStaleBindingTTL
	}
	server := &Server{
		ls26Operations:        dependencies.LS26ControlStore,
		ls26Uplink:            dependencies.LS26UplinkStore,
		ls26UplinkProcess:     newID("impo_uplink_process"),
		ls26UplinkRobot:       cfg.LS26UplinkRobotID,
		partnerDirectory:      partnerDirectory,
		sentenceEgressEnabled: cfg.Phase6Gateway.Cutover() && cfg.Phase6Gateway.SentenceExpressionEnabled,
		config:                cfg,
		logger:                logger,
		twins:                 twin.NewStore(),
		commands:              command.NewLedger(),
		tts:                   newTTSStore(),
		ttsStreams:            newTTSStreamStore(),
		audio: audio.NewDecoder(audio.DecoderOptions{
			ICODecodeCommand: cfg.ICODecodeCmd,
			ICODecodeTimeout: cfg.ICODecodeTimeout,
		}),
		agent: dependencies.AgentRuntime, agentControl: dependencies.AgentClient,
		assets:                   dependencies.AssetUploader,
		photoCaptures:            make(map[string]pendingPhotoCapture),
		deviceLogUploads:         make(map[string]*deviceLogUploadTicket),
		devices:                  devices,
		accountVerifier:          accountVerifier,
		phase6:                   dependencies.Phase6Factory,
		phase6Store:              phase6Store,
		phase6SemanticEOU:        dependencies.Phase6SemanticEOU,
		phase6InitErr:            phase6InitErr,
		bindingCache:             make(map[string]cachedBinding),
		bindingCacheTTL:          bindingCacheTTL,
		sessions:                 map[string]*Session{},
		sessionsChanged:          make(chan struct{}),
		applicationAnnouncements: make(map[string]string),
	}
	server.otaCredentials, _ = loadOTACredentials(cfg.OTAMaterialFile)
	if server.phase6 == nil && cfg.Phase6Gateway.Enabled() {
		server.phase6 = func(session *Session) phase6FinalTurnCoordinator {
			return newPhase6SessionCoordinator(session)
		}
	}
	if server.phase6SemanticEOU == nil && strings.TrimSpace(cfg.Phase6Gateway.SemanticEOUURL) != "" {
		server.phase6SemanticEOU = newPhase6SemanticEOUHTTPClient(cfg.Phase6Gateway.SemanticEOUURL, cfg.Phase6Gateway.SemanticEOUAPIToken)
	}
	if cfg.EmojiSearchBaseURL != "" {
		timeout := cfg.EmojiSearchTimeout
		if timeout <= 0 {
			timeout = config.DefaultEmojiSearchTimeout
		}
		server.emojiClient = &http.Client{Timeout: timeout}
	}
	if cfg.WakeWordResourceBaseURL != "" {
		timeout := cfg.WakeWordResourceTimeout
		if timeout <= 0 {
			timeout = config.DefaultWakeWordResourceTimeout
		}
		server.wakeWordResourceClient = &http.Client{Timeout: timeout}
	}
	if server.assets == nil {
		server.assets = assetUploaderFunc(server.UploadDeviceImage)
	}
	if cfg.AgentRuntime.Enabled && cfg.AgentRuntime.Address != "" && server.agent == nil {
		bridge, err := agentbridge.New(agentbridge.Config{
			Address: cfg.AgentRuntime.Address, WorkloadID: cfg.AgentRuntime.WorkloadID,
			ContractVersion: cfg.AgentRuntime.ContractVersion, CommandTimeout: cfg.AgentRuntime.DialTimeout,
			OpenAttempts: cfg.AgentRuntime.OpenAttempts, CircuitBreakerThreshold: cfg.AgentRuntime.CircuitThreshold,
			CircuitBreakerCooldown: cfg.AgentRuntime.CircuitCooldown,
			TLSCAFile:              cfg.AgentRuntime.TLSCAFile, TLSCertificateFile: cfg.AgentRuntime.TLSCertificateFile,
			TLSPrivateKeyFile: cfg.AgentRuntime.TLSPrivateKeyFile, TLSServerName: cfg.AgentRuntime.TLSServerName,
		})
		if err != nil {
			logger.Error("device_gateway.agent_bridge.unavailable", map[string]any{"error": err.Error()})
		} else {
			server.agent = bridge
		}
	}
	if cfg.AgentRuntime.Enabled && cfg.AgentRuntime.Address != "" && server.agentControl == nil {
		client, err := agentclient.New(agentclient.Config{
			Address: cfg.AgentRuntime.Address, ManagementURL: cfg.AgentRuntime.ManagementURL,
			WorkloadID: cfg.AgentRuntime.WorkloadID, Contract: cfg.AgentRuntime.ContractVersion,
			RequestTimeout: cfg.AgentRuntime.DialTimeout, TLSCAFile: cfg.AgentRuntime.TLSCAFile,
			TLSCertFile: cfg.AgentRuntime.TLSCertificateFile, TLSKeyFile: cfg.AgentRuntime.TLSPrivateKeyFile,
			TLSServerName: cfg.AgentRuntime.TLSServerName,
		})
		if err != nil {
			logger.Error("device_gateway.agent_client.unavailable", map[string]any{"error": err.Error()})
		} else {
			server.agentControl = client
		}
	}
	if cfg.LS26ControlGrantFile != "" && server.ls26Operations == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		store, storeErr := ls26control.OpenMySQL(ctx, firstNonEmpty(cfg.LS26ControlMySQLDSN, cfg.DeviceRegistry.MySQLDSN))
		if storeErr == nil {
			server.ls26Operations = store
		}
		cancel()
		if server.ls26Operations == nil && logger != nil {
			logger.Error("device_gateway.ls26_control.unavailable", map[string]any{"reason": "operation_store_or_schema_unavailable"})
		}
	}
	// Keep the store available when rollout is off: old ownership must never
	// become permission to dispatch the same turn to another Runtime.
	if cfg.LS26UplinkGrantID != "" && server.ls26Uplink == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		store, err := ls26uplink.OpenMySQL(ctx, firstNonEmpty(cfg.LS26ControlMySQLDSN, cfg.DeviceRegistry.MySQLDSN))
		if err == nil {
			server.ls26Uplink = store
		}
		cancel()
		if err != nil && logger != nil {
			logger.Error("device_gateway.ls26_uplink.unavailable", map[string]any{"reason": "store_or_schema_unavailable"})
		}
	}
	if cfg.LS26UplinkGrantID != "" {
		if identity, err := ls26control.ConfiguredIdentity(cfg.LS26ControlGrantFile, cfg.LS26UplinkGrantID, cfg.LS26UplinkRobotID, time.Now()); err == nil {
			server.ls26UplinkDevice = identity.DeviceID
			server.ls26UplinkScope = uplinkScope(identity)
		}
	}
	// Validate ownership routing before the first background flush can dispatch.
	if server.StartupError() == nil {
		server.startPhase6RuntimeTerminalOutbox()
	}
	return server
}

// Close releases outbound clients and persistent resources. Call Shutdown
// first to drain hijacked robot WebSocket sessions.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	var errs []error

	if s.ls26Operations != nil {
		errs = append(errs, s.ls26Operations.Close())
	}
	if s.phase6OutboxCancel != nil {
		s.phase6OutboxCancel()
		s.phase6OutboxWG.Wait()
	}
	if s.agent != nil {
		errs = append(errs, s.agent.Close())
	}
	if s.agentControl != nil {
		errs = append(errs, s.agentControl.Close())
	}
	if s.devices != nil {
		errs = append(errs, s.devices.Close())
	}
	if verifier, ok := s.accountVerifier.(interface{ CloseIdleConnections() }); ok {
		verifier.CloseIdleConnections()
	}
	if s.ls26Uplink != nil {
		errs = append(errs, s.ls26Uplink.Close())
	}
	if s.phase6Store != nil {
		errs = append(errs, s.phase6Store.Close())
	}
	errs = append(errs, s.audio.Close())
	return errors.Join(errs...)
}

// Shutdown stops accepting newly registered robot sessions, closes all active
// hijacked WebSocket connections, and waits for their handler cleanup.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.sessionsMu.Lock()
	s.shuttingDown = true
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		sessions = append(sessions, session)
	}
	s.sessionsMu.Unlock()

	for _, session := range sessions {
		session.shutdown()
	}

	for {
		s.sessionsMu.RLock()
		if len(s.sessions) == 0 {
			s.sessionsMu.RUnlock()
			return nil
		}
		changed := s.sessionsChanged
		s.sessionsMu.RUnlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/readyz", s.handleReadyz)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/v1/auth/tokens", s.handleToken)
	mux.HandleFunc("/v1/ota/packages", s.handleFirmwarePackageCheck)
	mux.HandleFunc("/external/device/configurations", s.handleFirmwareDeviceConfiguration)
	mux.HandleFunc("/v1/ota/reports", s.handleManagedOTA)
	mux.HandleFunc("/v1/ota/artifacts", s.handleManagedOTA)
	mux.HandleFunc("/v1/ota/executions/authorize", s.handleManagedOTA)
	mux.HandleFunc("/v1/interaction", s.handleInteraction)
	mux.HandleFunc("/v1/media", s.handleMedia)
	mux.HandleFunc("/v1/websocket", s.handleWebSocket)
	mux.HandleFunc("GET "+itoyPreviewWSPath, s.handleIToyPreviewWebSocket)
	mux.HandleFunc("PUT "+itoyPreviewVoicePath, s.handleIToyPreviewVoiceUpdate)
	mux.HandleFunc("/xiaozhi/v1/ws", s.handleXiaozhiWebSocket)
	if s.config.XiaozhiOTABootstrapEnabled &&
		s.config.Environment != config.EnvironmentProd &&
		strings.TrimSpace(s.config.XiaozhiDevBootstrapToken) != "" {
		mux.HandleFunc("/xiaozhi/ota/", s.handleXiaozhiDevOTA)
	}
	mux.HandleFunc("/v1/device/assets", s.handleDeviceAssetUpload)
	mux.HandleFunc("/v1/aiui/tts/", s.handleTTS)
	mux.HandleFunc("POST /internal/consumer/v1/devices/{deviceId}/voiceprint-captures", s.requireInternalAuth(s.handleVoiceprintCapture))
	mux.HandleFunc("POST /internal/platform/v1/itoy/conversation-sessions", s.requireInternalAuth(s.handleIToyPreviewSessionCreate))
	mux.HandleFunc("POST /internal/platform/v1/itoy/conversation-sessions/{tokenAction}", s.requireInternalAuth(s.handleIToyPreviewSessionRevoke))
	mux.HandleFunc("POST /internal/gateway/v1/application-announcements", s.requireInternalAuth(s.handleApplicationAnnouncement))
	mux.HandleFunc("/v1/aiui/tts-stream/", s.handleTTSStream)
	mux.HandleFunc("/v1/emoji/search", s.handleEmojiSearch)
	mux.HandleFunc("/v1/emoji/assets/", s.handleEmojiAsset)
	mux.HandleFunc("GET /internal/consumer/v1/devices/{deviceId}/runtime-status", s.requireInternalAuth(s.handleConsumerDeviceRuntimeStatus))
	mux.HandleFunc("POST /internal/consumer/v1/devices/{deviceId}/runtime-config/refresh", s.requireInternalAuth(s.handleConsumerRuntimeConfigRefresh))
	mux.HandleFunc("POST /internal/consumer/v1/devices/{deviceId}/config/refresh", s.requireInternalAuth(s.handleConsumerDeviceConfigRefresh))
	mux.HandleFunc("POST /internal/consumer/v1/devices/{deviceId}/resource-config/refresh", s.requireInternalAuth(s.handleConsumerResourceConfigRefresh))
	mux.HandleFunc("POST /internal/consumer/v1/devices/{deviceId}/log-uploads", s.requireInternalAuth(s.handleConsumerDeviceLogUpload))
	mux.HandleFunc("POST /v1/device/log-uploads", s.handleDeviceLogUpload)
	mux.HandleFunc("/debug/twin/", s.handleDebugTwin)
	mux.HandleFunc("GET /internal/integrations/v1/ls26/context", s.handleLS26Context)
	mux.HandleFunc("POST /internal/integrations/v1/ls26/operations", s.handleLS26OperationCreate)
	mux.HandleFunc("GET /internal/integrations/v1/ls26/operations/{actionId}", s.handleLS26OperationGet)
	mux.HandleFunc("GET /internal/integrations/v1/ls26/voice/context", s.handleLS26VoiceContext)
	mux.HandleFunc("POST /internal/integrations/v1/ls26/voice/operations", s.handleLS26VoiceCreate)
	mux.HandleFunc("GET /internal/integrations/v1/ls26/voice/operations/{actionId}", s.handleLS26VoiceGet)
	mux.HandleFunc("GET /internal/integrations/v1/ls26/uplink/events", s.handleLS26UplinkEvents)
	mux.HandleFunc("GET /internal/integrations/v1/ls26/uplink/turns/{key}", s.handleLS26UplinkGet)
	mux.HandleFunc("POST /internal/integrations/v1/ls26/uplink/turns/{key}/authorize", s.handleLS26UplinkAdmission)
	mux.HandleFunc("POST /internal/integrations/v1/ls26/uplink/turns/{key}/reply", s.handleLS26UplinkReply)
	mux.HandleFunc("POST /internal/integrations/v1/ls26/uplink/turns/{key}/cancel", s.handleLS26UplinkCancel)
	mux.HandleFunc("/debug/commands/", s.handleDebugCommand)
	mux.HandleFunc("/debug/agent/turn", s.handleDebugAgentTurn)
	mux.HandleFunc("/debug/agent/interrupt", s.handleDebugAgentInterrupt)
	mux.HandleFunc("/debug/agent/input-mode", s.handleDebugInputMode)
	mux.HandleFunc("/debug/agent/exit", s.handleDebugAgentExit)
	mux.HandleFunc("/debug/agent/presentation", s.handleDebugPresentation)
	mux.HandleFunc("/debug/agent/presentation-chat", s.handleDebugPresentationChat)
	mux.HandleFunc("/debug/mcp/call", s.handleDebugMCPCall)
	mux.HandleFunc("/debug/mcp/smoke", s.handleDebugMCPSmoke)
	s.registerDevConsole(mux)
	return s.accessLog(mux)
}

func (s *Server) DispatchMCPCommand(commandID, method string, params map[string]any) (command.Command, error) {
	session := s.latestActiveSession()
	if session == nil {
		return command.Command{}, errors.New("device is not online")
	}
	created, _, err := s.dispatchMCP(session, commandID, method, params)
	return created, err
}

func (s *Server) SendTTSResult(sessionID, cid string, data []byte, contentType string) (string, error) {
	return s.sendTTSResult(sessionID, cid, "", data, contentType)
}

func (s *Server) SendTTSResultForDelivery(sessionID, cid, deliveryID string, data []byte, contentType string) (string, error) {
	return s.sendTTSResult(sessionID, cid, strings.TrimSpace(deliveryID), data, contentType)
}

func (s *Server) sendTTSResult(sessionID, cid, deliveryID string, data []byte, contentType string) (string, error) {
	session := s.sessionByID(sessionID)
	if session == nil {
		return "", errors.New("session not found")
	}
	id := newID("tts")
	s.tts.Put(id, contentType, data, time.Now().UTC())
	url := session.publicBaseURL + "/v1/aiui/tts/" + id
	var rid string
	session.mu.Lock()
	if cid == "" {
		cid = session.currentCID
	}
	rid = session.currentRID
	session.mu.Unlock()
	if !session.playbackFeedbackEnabled() {
		deliveryID = ""
	}
	if err := session.writeJSON(robot.TTSResultFrameWithDelivery(cid, rid, url, deliveryID)); err != nil {
		return "", err
	}
	s.trace(session.Context, "device_gateway.tts.result_sent", session.ID, map[string]any{
		"cid": cid, "rid": rid, "delivery_id": deliveryID,
		"tts_url": url, "content_type": contentType, "audio_bytes": len(data),
	})
	return url, nil
}

func (s *Server) SendTTSStreamResult(sessionID, cid, streamID string) (string, error) {
	session := s.sessionByID(sessionID)
	if session == nil {
		return "", errors.New("session not found")
	}
	if _, ok := s.ttsStreams.Get(streamID); !ok {
		return "", errors.New("TTS stream not found")
	}
	url := session.publicBaseURL + "/v1/aiui/tts-stream/" + streamID
	var rid string
	session.mu.Lock()
	if cid == "" {
		cid = session.currentCID
	}
	rid = session.currentRID
	session.mu.Unlock()
	if err := session.writeJSON(robot.TTSResultFrame(cid, rid, url)); err != nil {
		return "", err
	}
	s.trace(session.Context, "device_gateway.tts.stream_result_sent", session.ID, map[string]any{
		"cid": cid, "rid": rid, "tts_url": url,
	})
	return url, nil
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	ready := s.config.TokenSigningKey != ""
	components := map[string]bool{"device_registry": false, "token_signing_key": ready}
	componentErrors := map[string]string{}
	if !ready {
		componentErrors["token_signing_key"] = "not_configured"
	}
	if s.devices != nil {
		registryContext, cancel := context.WithTimeout(r.Context(), s.config.DeviceRegistry.LookupTimeout)
		registryErr := s.devices.Ready(registryContext)
		components["device_registry"] = registryErr == nil
		if registryErr != nil {
			componentErrors["device_registry"] = registryErr.Error()
		}
		cancel()
	} else {
		componentErrors["device_registry"] = "not_configured"
	}
	ready = ready && components["device_registry"]
	if s.config.AgentRuntime.Enabled {
		dependencyContext, cancel := context.WithTimeout(r.Context(), 750*time.Millisecond)
		var agentErr error
		if s.agent == nil || s.agentControl == nil {
			agentErr = errors.New("agent clients are not configured")
		} else {
			agentErr = s.agentControl.Ready(dependencyContext)
		}
		agentReady := agentErr == nil
		cancel()
		components["agent_service"] = agentReady
		if agentErr != nil {
			componentErrors["agent_service"] = agentErr.Error()
		}
		ready = ready && agentReady
	}
	if s.config.Phase6Gateway.Cutover() {
		dependencyContext, cancel := context.WithTimeout(r.Context(), 750*time.Millisecond)
		phase6Err := s.ValidatePhase6CutoverReadiness(dependencyContext)
		phase6Ready := phase6Err == nil
		cancel()
		components["phase6_gateway_chain"] = phase6Ready
		if phase6Err != nil {
			componentErrors["phase6_gateway_chain"] = phase6Err.Error()
		}
		ready = ready && phase6Ready
	}
	if !ready {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "not_ready", "components": components, "component_errors": componentErrors,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "components": components})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = fmt.Fprintf(w, "device_gateway_sessions_total %d\n", s.totalSessions.Load())
	_, _ = fmt.Fprintf(w, "device_gateway_sessions_active %d\n", s.activeSessions.Load())
	_, _ = fmt.Fprintf(w, "device_gateway_events_total %d\n", s.eventsSeen.Load())
	_, _ = fmt.Fprintf(w, "device_gateway_status_total %d\n", s.statusSeen.Load())
	_, _ = fmt.Fprintf(w, "device_gateway_audio_binary_frames_total %d\n", s.audioFramesSeen.Load())
	_, _ = fmt.Fprintf(w, "device_gateway_control_resumes_total %d\n", s.controlResumes.Load())
	_, _ = fmt.Fprintf(w, "device_gateway_control_resume_timeouts_total %d\n", s.controlResumeTimeouts.Load())
	_, _ = fmt.Fprintf(w, "device_gateway_audio_unsupported_frames_total %d\n", s.unsupportedAudioFrames.Load())
	if provider, ok := s.agent.(agentbridge.MetricsProvider); ok {
		metrics := provider.Metrics()
		_, _ = fmt.Fprintf(w, "device_gateway_agent_runtime_open_attempts_total %d\n", metrics.OpenAttempts)
		_, _ = fmt.Fprintf(w, "device_gateway_agent_runtime_open_successes_total %d\n", metrics.OpenSuccesses)
		_, _ = fmt.Fprintf(w, "device_gateway_agent_runtime_open_failures_total %d\n", metrics.OpenFailures)
		_, _ = fmt.Fprintf(w, "device_gateway_agent_runtime_open_retries_total %d\n", metrics.OpenRetries)
		_, _ = fmt.Fprintf(w, "device_gateway_agent_runtime_circuit_open_rejections_total %d\n", metrics.CircuitOpenRejections)
		_, _ = fmt.Fprintf(w, "device_gateway_agent_runtime_stream_failures_total %d\n", metrics.StreamFailures)
		_, _ = fmt.Fprintf(w, "device_gateway_agent_runtime_command_failures_total %d\n", metrics.CommandFailures)
		circuitOpen := 0
		if metrics.CircuitOpen {
			circuitOpen = 1
		}
		_, _ = fmt.Fprintf(w, "device_gateway_agent_runtime_circuit_open %d\n", circuitOpen)
	}
}

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	req, err := robot.DecodeTokenRequest(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	curtime, err := req.Curtime.Int64()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_curtime"})
		return
	}
	now := time.Now().UTC()
	binding, err := s.resolveBinding(r.Context(), req.DeviceID)
	bindingSource := "registry"
	if err != nil {
		if errors.Is(err, deviceregistry.ErrNotFound) {
			s.warn(r.Context(), "device_gateway.token.rejected", "", map[string]any{
				"reason": "device_not_registered", "received_product_id": req.ProductID, "received_robot_device_id": req.DeviceID,
			})
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_device_binding"})
			return
		}

		cached, age, ok := s.cachedBinding(req.DeviceID, now)
		if !ok || s.config.DeviceRegistry.AuthMaterialFile != "" {
			s.warn(r.Context(), "device_gateway.token.registry_unavailable", "", map[string]any{
				"received_product_id":      req.ProductID,
				"received_robot_device_id": req.DeviceID,
				"error":                    err.Error(),
			})
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "device_registry_unavailable"})
			return
		}

		binding = cached
		bindingSource = "verified_cache"
		s.warn(r.Context(), "device_gateway.token.binding_cache_fallback", "", map[string]any{
			"received_product_id":      req.ProductID,
			"received_robot_device_id": req.DeviceID,
			"cache_age_ms":             age.Milliseconds(),
			"cache_ttl_ms":             s.bindingCacheTTL.Milliseconds(),
			"registry_error":           err.Error(),
		})
	}
	authProductID, authProductSource := s.authProductID(binding)
	if _, err := s.partnerAuthorization(r.Context(), binding); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "device_service_unauthorized"})
		return
	}
	registeredDeviceIDAuth := s.allowInsecureRegisteredDeviceAuth() && bindingSource == "registry"
	if deviceregistry.IsPartnerDevice(binding.DeviceID) {
		registeredDeviceIDAuth = false
	}
	if req.DeviceID != binding.RobotDeviceID || (!registeredDeviceIDAuth && req.ProductID != authProductID) {
		s.warn(r.Context(), "device_gateway.token.rejected", "", s.tokenRejectionFields(req, curtime, now, "invalid_device_binding", binding, authProductID, authProductSource))
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_device_binding"})
		return
	}
	if !robot.CurtimeWithinWindow(curtime, now, s.config.CurtimeSkew) {
		s.warn(r.Context(), "device_gateway.token.rejected", "", s.tokenRejectionFields(req, curtime, now, "invalid_curtime", binding, authProductID, authProductSource))
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_curtime"})
		return
	}
	checksumValid := bindingChecksumValid(binding, req.DeviceID, curtime, req.Checksum)
	if !checksumValid && !registeredDeviceIDAuth {
		s.warn(r.Context(), "device_gateway.token.rejected", "", s.tokenRejectionFields(req, curtime, now, "invalid_checksum", binding, authProductID, authProductSource))
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_checksum"})
		return
	}
	if bindingSource == "registry" && checksumValid {
		s.cacheBinding(binding, now)
	}
	if binding.SupportRequired && !s.config.Phase6Gateway.Cutover() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "support_runtime_unavailable"})
		return
	}
	expiresAt := now.Add(s.config.TokenTTL)
	token, err := robot.IssueToken(s.config.TokenSigningKey, robot.TokenPayload{
		TenantID:        binding.TenantID,
		ProductID:       binding.ProductID,
		SupportRequired: binding.SupportRequired,
		DeviceID:        binding.DeviceID,
		RobotDeviceID:   binding.RobotDeviceID,
		SessionKind:     "robot-aiui",
		IssuedAt:        now.Unix(),
		ExpiresAt:       expiresAt.Unix(),
		TokenID:         newID("tok"),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "token_issue_failed"})
		return
	}
	s.log(r.Context(), "device_gateway.token.issued", "", map[string]any{
		"expires_at":      expiresAt.Format(time.RFC3339Nano),
		"tenant_id":       binding.TenantID,
		"product_id":      binding.ProductID,
		"device_id":       binding.DeviceID,
		"robot_device_id": binding.RobotDeviceID,
		"credential_mode": func() string {
			if registeredDeviceIDAuth {
				return "registered_device_id"
			}
			return "robot_secret"
		}(),
	})
	// Binding is best-effort: a temporary Consumer Service failure must not
	// turn valid device credentials into an authentication outage. The next
	// token request retries the idempotent ensure operation.
	s.autoBindConsumerDevice(r.Context(), binding)
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      token,
		"expiresAt":  expiresAt.Format(time.RFC3339Nano),
		"expires_in": int64(time.Until(expiresAt).Seconds()),
	})
}

func (s *Server) authProductID(binding config.Binding) (string, string) {
	if deviceregistry.IsPartnerDevice(binding.DeviceID) {
		return binding.ProductID, "platform_partner_device"
	}
	if productID := strings.TrimSpace(s.config.Binding.ProductID); productID != "" {
		return productID, "config"
	}
	return binding.ProductID, "platform_device"
}

func (s *Server) tokenRejectionFields(req robot.TokenRequest, curtime int64, now time.Time, reason string, binding config.Binding, authProductID string, authProductSource string) map[string]any {
	requestTime := time.Unix(curtime, 0).UTC()
	delta := now.Sub(requestTime)
	if delta < 0 {
		delta = -delta
	}
	return map[string]any{
		"reason":                      reason,
		"received_product_id":         req.ProductID,
		"expected_product_id":         authProductID,
		"expected_product_source":     authProductSource,
		"platform_product_id":         binding.ProductID,
		"received_robot_device_id":    req.DeviceID,
		"expected_robot_device_id":    binding.RobotDeviceID,
		"tenant_id":                   binding.TenantID,
		"device_id":                   binding.DeviceID,
		"request_curtime_unix":        curtime,
		"request_curtime_delta_sec":   int64(delta / time.Second),
		"allowed_curtime_skew_sec":    int64(s.config.CurtimeSkew / time.Second),
		"auth_signature_valid_for_id": bindingChecksumValid(binding, req.DeviceID, curtime, req.Checksum),
	}
}

func (s *Server) handleInteraction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	var ok bool
	r, ok = s.withIToyPreviewCookie(w, r)
	if !ok {
		return
	}
	param := defaultInteractionParam()
	if rawParam := r.URL.Query().Get("param"); rawParam != "" {
		var err error
		param, err = robot.DecodeInteractionParam(rawParam)
		if err != nil {
			s.warn(r.Context(), "device_gateway.interaction.invalid_param", "", map[string]any{
				"raw_query":   r.URL.RawQuery,
				"param":       rawParam,
				"remote_addr": r.RemoteAddr,
				"error":       err.Error(),
			})
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_param"})
			return
		}
	}
	s.handleRobotWebSocket(w, r, param)
}

func (s *Server) resolveBinding(ctx context.Context, robotDeviceID string) (config.Binding, error) {
	if s.partnerDirectory != nil {
		for _, identity := range s.config.PartnerDeviceBindings {
			if identity.RobotDeviceID == robotDeviceID {
				return s.partnerDirectory.ResolvePhysical(ctx, identity)
			}
		}
	}
	if deviceregistry.IsPartnerDevice(robotDeviceID) && s.partnerDirectory != nil {
		return s.partnerDirectory.Resolve(ctx, robotDeviceID)
	}
	if s.devices == nil {
		return config.Binding{}, errors.New("device registry is not configured")
	}
	timeout := s.config.DeviceRegistry.LookupTimeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	lookupCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	binding, err := s.devices.Resolve(lookupCtx, robotDeviceID)
	if err != nil {
		return config.Binding{}, err
	}
	if strings.TrimSpace(binding.TenantID) == "" || strings.TrimSpace(binding.ProductID) == "" ||
		strings.TrimSpace(binding.DeviceID) == "" || strings.TrimSpace(binding.RobotDeviceID) == "" {
		return config.Binding{}, errors.New("device registry returned incomplete binding")
	}
	// The platform database is authoritative for both identity and firmware
	// checksum secrets. A device without database secrets cannot authenticate.
	return binding, nil
}

func (s *Server) cacheBinding(binding config.Binding, now time.Time) {
	robotDeviceID := strings.TrimSpace(binding.RobotDeviceID)
	if robotDeviceID == "" || s.bindingCacheTTL <= 0 {
		return
	}
	s.bindingCacheMu.Lock()
	s.bindingCache[robotDeviceID] = cachedBinding{
		binding:   binding,
		cachedAt:  now,
		expiresAt: now.Add(s.bindingCacheTTL),
	}
	s.bindingCacheMu.Unlock()
}

func (s *Server) cachedBinding(robotDeviceID string, now time.Time) (config.Binding, time.Duration, bool) {
	robotDeviceID = strings.TrimSpace(robotDeviceID)
	if robotDeviceID == "" {
		return config.Binding{}, 0, false
	}
	s.bindingCacheMu.RLock()
	entry, ok := s.bindingCache[robotDeviceID]
	s.bindingCacheMu.RUnlock()
	if !ok || !now.Before(entry.expiresAt) {
		if ok {
			s.bindingCacheMu.Lock()
			if current, exists := s.bindingCache[robotDeviceID]; exists && !now.Before(current.expiresAt) {
				delete(s.bindingCache, robotDeviceID)
			}
			s.bindingCacheMu.Unlock()
		}
		return config.Binding{}, 0, false
	}
	return entry.binding, now.Sub(entry.cachedAt), true
}

func bindingChecksumValid(binding config.Binding, deviceID string, curtime int64, checksum string) bool {
	if len(binding.Secrets) == 0 {
		return false
	}
	valid := false
	for _, secret := range binding.Secrets {
		if robot.ValidateChecksum(secret, deviceID, curtime, checksum) {
			valid = true
		}
	}
	return valid
}

func (s *Server) allowInsecureRegisteredDeviceAuth() bool {
	return s != nil &&
		(s.config.Environment == config.EnvironmentDev || s.config.Environment == config.EnvironmentTest) &&
		s.config.AllowInsecureRegisteredDeviceAuth
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	var ok bool
	r, ok = s.withIToyPreviewCookie(w, r)
	if !ok {
		return
	}
	s.handleRobotWebSocket(w, r, defaultInteractionParam())
}

func (s *Server) handleXiaozhiWebSocket(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	s.handleRobotWebSocketWithProtocol(w, r, xiaozhiInteractionParam(), sessionProtocolXiaozhi)
}

func defaultInteractionParam() robot.InteractionParam {
	return robot.InteractionParam{
		Scene: "main",
		Type:  "fullduplex",
		MCP:   "true",
	}
}

func (s *Server) handleRobotWebSocket(w http.ResponseWriter, r *http.Request, param robot.InteractionParam) {
	s.handleRobotWebSocketWithPublicBaseURL(w, r, param, publicBaseURL(s.config.PublicBaseURL, r))
}

func (s *Server) handleRobotWebSocketWithPublicBaseURL(w http.ResponseWriter, r *http.Request, param robot.InteractionParam, sessionPublicBaseURL string) {
	s.handleRobotWebSocketWithProtocolAndPublicBaseURL(w, r, param, sessionPublicBaseURL, sessionProtocolAIUI)
}

func (s *Server) handleRobotWebSocketWithProtocol(w http.ResponseWriter, r *http.Request, param robot.InteractionParam, protocol sessionProtocol) {
	s.handleRobotWebSocketWithProtocolAndPublicBaseURL(w, r, param, publicBaseURL(s.config.PublicBaseURL, r), protocol)
}

func (s *Server) handleRobotWebSocketWithProtocolAndPublicBaseURL(w http.ResponseWriter, r *http.Request, param robot.InteractionParam, sessionPublicBaseURL string, protocol sessionProtocol) {
	token := robot.BearerToken(r.Header.Get("Authorization"))
	payload, err := robot.VerifyToken(s.config.TokenSigningKey, token, time.Now().UTC())
	if errors.Is(err, robot.ErrTokenExpired) && s.config.AcceptExpiredRobotTokens {
		acceptedPayload, acceptedErr := robot.VerifyTokenAllowExpired(s.config.TokenSigningKey, token, time.Now().UTC())
		if acceptedErr == nil {
			payload = acceptedPayload
			err = nil
			s.warn(r.Context(), "device_gateway.websocket.expired_token_accepted", "", map[string]any{
				"http_path":          r.URL.Path,
				"raw_query":          r.URL.RawQuery,
				"remote_addr":        r.RemoteAddr,
				"token_expires_unix": acceptedPayload.ExpiresAt,
			})
		} else {
			err = acceptedErr
		}
	}
	if err != nil {
		s.warn(r.Context(), "device_gateway.websocket.auth_failed", "", map[string]any{
			"error":                err.Error(),
			"http_path":            r.URL.Path,
			"raw_query":            r.URL.RawQuery,
			"remote_addr":          r.RemoteAddr,
			"authorization_header": r.Header.Get("Authorization") != "",
		})
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
		return
	}
	// Recheck on connection as a signed token can outlive a Gateway rollout.
	if _, err := s.partnerAuthorization(r.Context(), config.Binding{TenantID: payload.TenantID, ProductID: payload.ProductID, DeviceID: payload.DeviceID, RobotDeviceID: payload.RobotDeviceID}); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "device_service_unauthorized"})
		return
	}
	// Mandatory product support must never fall through to the legacy agent.
	if payload.SupportRequired && !s.config.Phase6Gateway.Cutover() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "support_runtime_unavailable"})
		return
	}
	if protocol == sessionProtocolXiaozhi {
		deviceID := strings.TrimSpace(r.Header.Get("Device-Id"))
		clientID := strings.TrimSpace(r.Header.Get("Client-Id"))
		protocolVersion := strings.TrimSpace(r.Header.Get("Protocol-Version"))
		if payload.SessionKind != "robot-aiui" || deviceID == "" || !strings.EqualFold(deviceID, strings.TrimSpace(payload.RobotDeviceID)) {
			s.warn(r.Context(), "device_gateway.xiaozhi.device_binding_rejected", "", map[string]any{
				"http_path": r.URL.Path, "device_id_header_present": deviceID != "",
			})
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_device_binding"})
			return
		}
		if protocolVersion != "1" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_protocol_version"})
			return
		}
		if clientID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_client_id"})
			return
		}
	}
	devConsoleSessionID := ""
	agentID := firstNonEmpty(strings.TrimSpace(s.config.AgentRuntime.AgentID), config.DefaultAgentID)
	if payload.SessionKind == "browser-dev-console" {
		devConsoleSessionID = devConsoleSessionIDFromWebSocket(r, payload.TokenID)
		if devConsoleSessionID == "" || devConsoleSessionID != payload.TokenID {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_dev_console_session_id"})
			return
		}
		if strings.TrimSpace(payload.AgentID) != "" {
			agentID = payload.AgentID
		}
		if !validDevConsoleIdentity(strings.TrimSpace(agentID)) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_dev_console_session"})
			return
		}
	} else if payload.SessionKind == itoyPreviewSessionKind {
		previewSessionID := strings.TrimSpace(r.URL.Query().Get(itoyPreviewSessionQuery))
		if r.URL.Path != itoyPreviewWSPath && (previewSessionID == "" || previewSessionID != payload.TokenID) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_itoy_preview_session_id"})
			return
		}
		if strings.TrimSpace(payload.AgentID) != "" {
			agentID = payload.AgentID
		}
		if !validIToyPreviewIdentity(agentID) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_itoy_preview_session"})
			return
		}
	}
	conn, err := ws.Accept(w, r)
	if err != nil {
		s.warn(r.Context(), "device_gateway.websocket.accept_failed", "", map[string]any{
			"error":                     err.Error(),
			"http_path":                 r.URL.Path,
			"raw_query":                 r.URL.RawQuery,
			"remote_addr":               r.RemoteAddr,
			"upgrade_header":            r.Header.Get("Upgrade"),
			"connection_header":         r.Header.Get("Connection"),
			"sec_websocket_key_present": r.Header.Get("Sec-WebSocket-Key") != "",
			"user_agent":                r.Header.Get("User-Agent"),
		})
		return
	}
	binding := config.Binding{SupportRequired: payload.SupportRequired, TenantID: payload.TenantID, ProductID: payload.ProductID, DeviceID: payload.DeviceID, RobotDeviceID: payload.RobotDeviceID}
	if session, controlEpoch := s.resumeControlSession(
		binding, conn, param, agentID, payload.SessionKind, devConsoleSessionID,
		strings.TrimSpace(payload.VoiceID), payload.DisableVoiceprint, protocol, token,
	); session != nil {
		s.serveControlSession(session, conn, controlEpoch, true, binding, param)
		return
	}
	session := newSessionWithProtocolAndAgentID(r.Context(), s, binding, conn, param, sessionPublicBaseURL, agentID, protocol)
	session.sessionKind = payload.SessionKind
	session.bindMediaControlCredential(token, conn, session.currentControlEpoch())
	session.devConsoleSessionID = devConsoleSessionID
	if payload.SessionKind == itoyPreviewSessionKind {
		session.itoyPreviewSessionID = payload.TokenID
	}
	session.devConsoleTTSVoiceID = strings.TrimSpace(payload.VoiceID)
	session.disableVoiceprint = payload.DisableVoiceprint
	if !s.registerSession(session) {
		if session.devConsoleSessionID != "" {
			_ = session.writeJSON(map[string]any{
				"action":  "error",
				"code":    "dev_console_device_in_use",
				"message": "虚拟设备 " + session.DeviceID + " 已在线，请换一个 Device ID 后重试",
			})
		}
		session.shutdown()
		return
	}
	s.serveControlSession(session, conn, session.currentControlEpoch(), false, binding, param)
}

func (s *Server) resumeControlSession(
	binding config.Binding,
	conn *ws.Conn,
	param robot.InteractionParam,
	agentID, sessionKind, devConsoleSessionID, voiceID string,
	disableVoiceprint bool,
	protocol sessionProtocol,
	credential ...string,
) (*Session, uint64) {
	if s == nil || conn == nil || protocol != sessionProtocolAIUI {
		return nil, 0
	}
	s.sessionsMu.Lock()
	if s.shuttingDown {
		s.sessionsMu.Unlock()
		return nil, 0
	}
	var candidate *Session
	for _, session := range s.sessions {
		if session == nil || session.protocol != protocol || session.sessionKind != sessionKind ||
			session.TenantID != binding.TenantID || session.ProductID != binding.ProductID || session.SupportRequired != binding.SupportRequired ||
			session.DeviceID != binding.DeviceID || session.RobotDeviceID != binding.RobotDeviceID {
			continue
		}
		if sessionKind != "robot-aiui" && sessionKind != "browser-dev-console" {
			continue
		}
		// A logical Session can survive a transport reconnect only while its
		// negotiated wire contract is unchanged. Reusing it after firmware starts
		// advertising different Media/PCM/control capabilities would keep the old
		// immutable param and make Gateway send frames the replacement transport
		// did not negotiate. Registration below atomically supersedes that stale
		// physical Session instead.
		if (sessionKind == "robot-aiui" || sessionKind == "browser-dev-console") &&
			(session.AgentID != strings.TrimSpace(agentID) || session.param != param || !param.Presentation.CanResume() ||
				session.disableVoiceprint != disableVoiceprint ||
				strings.TrimSpace(session.devConsoleSessionID) != strings.TrimSpace(devConsoleSessionID) ||
				strings.TrimSpace(session.devConsoleTTSVoiceID) != strings.TrimSpace(voiceID)) {
			continue
		}
		if candidate == nil || session.ConnectedAt.After(candidate.ConnectedAt) {
			candidate = session
		}
	}
	if candidate == nil {
		s.sessionsMu.Unlock()
		return nil, 0
	}
	// Session-map ownership ends before the candidate takes its own Control
	// locks or emits transition logs. Holding sessionsMu here would invert the
	// logger/sessionByID lock order and could deadlock a reconnect handshake.
	s.sessionsMu.Unlock()
	epoch, ok := candidate.replaceControlConnection(conn, credential...)
	if !ok {
		return nil, 0
	}
	s.controlResumes.Add(1)
	return candidate, epoch
}

func (s *Server) serveControlSession(
	session *Session,
	conn *ws.Conn,
	controlEpoch uint64,
	resumed bool,
	binding config.Binding,
	param robot.InteractionParam,
) {
	if s == nil || session == nil || conn == nil || controlEpoch == 0 {
		return
	}
	s.twins.MarkOnline(binding, session.ID, session.TraceID, time.Now().UTC())
	session.monitorPartnerAuthorization()
	event := "device_gateway.session.online"
	if resumed {
		event = "device_gateway.session.resumed"
	}
	s.trace(session.Context, event, session.ID, map[string]any{
		"interaction_scene":         param.Scene,
		"interaction_type":          param.Type,
		"wire_protocol":             session.protocol,
		"control_epoch":             controlEpoch,
		"playback_feedback":         param.PlaybackFeedback,
		"playback_feedback_control": param.PlaybackFeedbackControl,
		"pcm_stream_playback":       param.PCMStreamPlayback,
		"pcm_stream_control":        param.PCMStreamControl,
	})
	runErr := session.run(conn, controlEpoch, resumed)
	if !session.detachControlConnection(conn, controlEpoch) {
		return
	}
	grace := session.controlResumeGrace()
	if session.Context.Err() != nil {
		grace = 0
	}
	// A WebSocket Close frame only terminates this transport. Firmware may send
	// one while reconnecting after a weak-network failure, so it must not by
	// itself tear down the device's logical conversation session. Explicit
	// CONVERSATION_ENDED is handled by the AIUI action path and remains the
	// business-level terminal signal.
	if grace > 0 {
		now := time.Now().UTC()
		s.twins.MarkPendingOffline(session.TenantID, session.DeviceID, session.ID, now)
		s.warn(session.Context, "device_gateway.session.resume_pending", session.ID, map[string]any{
			"control_epoch": controlEpoch, "resume_grace_ms": grace.Milliseconds(), "error": errorText(runErr),
		})
		if session.awaitControlResume(controlEpoch, grace) {
			return
		}
		s.controlResumeTimeouts.Add(1)
	} else {
		session.beginControlClose(controlEpoch)
	}
	// Keep the session registered until its downstream runtime has closed.
	// Server.Shutdown waits for unregister, so map removal is the lifecycle
	// completion signal rather than merely the transport-close signal.
	session.closeAgentRuntime()
	s.unregisterSession(session)
}

func (s *Server) handleTTS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/aiui/tts/")
	object, ok := s.tts.Get(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return
	}
	w.Header().Set("Content-Type", object.ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(object.Data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(object.Data)
}

func (s *Server) handleTTSStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/aiui/tts-stream/")
	stream, ok := s.ttsStreams.Get(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return
	}
	trace := stream.Trace()
	streamStartedAt := time.Now()
	streamFields := trace.fields(id)
	s.latency(r.Context(), "playback", "tts_stream_http_opened", trace.SessionID, streamFields)
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "streaming_not_supported"})
		return
	}
	w.Header().Set("Content-Type", stream.contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(stream.header)
	flusher.Flush()
	s.latency(r.Context(), "playback", "tts_stream_header_sent", trace.SessionID, trace.fields(id))

	chunks := 0
	bytesSent := 0
	for index := 0; ; {
		chunk, next, done := stream.Next(r.Context(), index)
		if done {
			fields := trace.fields(id)
			fields["chunk_count"] = chunks
			fields["pcm_bytes"] = bytesSent
			fields["duration_ms"] = durationMS(time.Since(streamStartedAt))
			s.latency(r.Context(), "playback", "tts_stream_http_closed", trace.SessionID, fields)
			return
		}
		index = next
		if _, err := w.Write(chunk); err != nil {
			fields := trace.fields(id)
			fields["chunk_count"] = chunks
			fields["pcm_bytes"] = bytesSent
			fields["duration_ms"] = durationMS(time.Since(streamStartedAt))
			fields["reason_code"] = "write_failed"
			s.latency(r.Context(), "playback", "tts_stream_http_closed", trace.SessionID, fields)
			return
		}
		flusher.Flush()
		chunks++
		bytesSent += len(chunk)
		if chunks == 1 {
			fields := trace.fields(id)
			fields["pcm_bytes"] = len(chunk)
			fields["duration_ms"] = durationMS(time.Since(streamStartedAt))
			s.latency(r.Context(), "playback", "tts_stream_first_pcm_sent", trace.SessionID, fields)
		}
	}
}

func (s *Server) handleDebugTwin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !s.authorizeDebugRequest(w, r) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/debug/twin/"), "/")
	if len(parts) != 2 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_debug_path"})
		return
	}
	record, ok := s.twins.Get(parts[0], parts[1])
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (s *Server) handleDebugCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !s.authorizeDebugRequest(w, r) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/debug/commands/"), "/")
	if len(parts) != 2 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_debug_path"})
		return
	}
	record, ok := s.commands.Get(parts[0], parts[1])
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (s *Server) registerSession(session *Session) bool {
	var superseded []*Session
	s.sessionsMu.Lock()
	if s.shuttingDown {
		s.sessionsMu.Unlock()
		return false
	}
	// A physical device can finish rebooting and authenticate a fresh control
	// connection before the kernel reports that its former socket is gone. If
	// capabilities changed across that reboot, resumeControlSession correctly
	// cannot reuse the old Session, but creating a second Session is unsafe:
	// Agent TTS subscriptions are keyed by device ID and the old Session can
	// still own media/playback state. Register the replacement first, then
	// retire every stale physical AIUI Session for this exact device identity.
	// This makes the new connection authoritative without ever sending a stale
	// terminal frame to it.
	// Registration is also the final atomic guard after the optimistic resume
	// lookup. For every other connection kind, or for an identity mismatch, the
	// established one-device/one-Session invariant still rejects the newcomer.
	for _, active := range s.sessions {
		if active == nil || active.TenantID != session.TenantID ||
			active.DeviceID != session.DeviceID {
			continue
		}
		if isPhysicalAIUISession(session) && samePhysicalAIUIDevice(active, session) {
			superseded = append(superseded, active)
			continue
		}
		s.sessionsMu.Unlock()
		return false
	}
	s.sessions[session.ID] = session
	s.signalSessionsChangedLocked()
	s.totalSessions.Add(1)
	s.activeSessions.Add(1)
	s.sessionsMu.Unlock()

	for _, active := range superseded {
		s.log(session.Context, "device_gateway.session.superseded_by_new_device_connection", session.ID, map[string]any{
			"superseded_session_id":        active.ID,
			"interaction_param_changed":    active.param != session.param,
			"superseded_control_epoch":     active.currentControlEpoch(),
			"replacement_control_epoch":    session.currentControlEpoch(),
			"superseded_session_connected": active.ConnectedAt.UTC().Format(time.RFC3339Nano),
		})
		active.shutdownWithMediaReason("control_session_superseded_by_new_device_connection")
	}
	return true
}

func isPhysicalAIUISession(session *Session) bool {
	return session != nil && session.protocol == sessionProtocolAIUI &&
		session.sessionKind == "robot-aiui" && session.devConsoleSessionID == ""
}

func samePhysicalAIUIDevice(active, replacement *Session) bool {
	return isPhysicalAIUISession(active) && isPhysicalAIUISession(replacement) &&
		active.ID != replacement.ID && active.TenantID == replacement.TenantID &&
		active.ProductID == replacement.ProductID && active.DeviceID == replacement.DeviceID &&
		active.RobotDeviceID == replacement.RobotDeviceID
}

func (s *Server) unregisterSession(session *Session) {
	if snapshot := session.coordinatorSnapshot(); snapshot.SessionState == voicecoord.SessionActive {
		session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventBeginSessionEnd, Reason: "session_lease_expired"})
		session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventFinishSessionEnd, Reason: "session_lease_expired"})
	}
	if session.coordinator != nil {
		session.coordinator.Close()
	}
	session.cancel()
	session.closeAudioVAD()
	session.closeEasyTurnV2()
	session.disarmAgentAudioIdle()
	session.disarmFollowupIdle()
	// The main control session is over. This is one of the few lifecycle
	// boundaries that is allowed to close every data-plane transport it owns.
	session.closeMedia("control_session_closed")
	session.flushAcceptedAudioLog("session_closed")
	now := time.Now().UTC()
	s.activeSessions.Add(-1)
	s.trace(session.Context, "device_gateway.session.offline", session.ID, map[string]any{
		"connected_for_ms": now.Sub(session.ConnectedAt).Milliseconds(),
	})
	if conn := session.controlConnection(); conn != nil {
		_ = conn.Close()
	}
	s.sessionsMu.Lock()
	delete(s.sessions, session.ID)
	s.ls26CatalogEpochs.Delete(session.ID)
	var replacement *Session
	for _, candidate := range s.sessions {
		if candidate.TenantID == session.TenantID && candidate.ProductID == session.ProductID && candidate.DeviceID == session.DeviceID &&
			(replacement == nil || candidate.ConnectedAt.After(replacement.ConnectedAt)) {
			replacement = candidate
		}
	}
	s.signalSessionsChangedLocked()
	s.sessionsMu.Unlock()
	if replacement != nil {
		s.twins.MarkOnline(config.Binding{
			TenantID: replacement.TenantID, ProductID: replacement.ProductID,
			DeviceID: replacement.DeviceID, RobotDeviceID: replacement.RobotDeviceID,
		}, replacement.ID, replacement.TraceID, now)
	} else {
		if current, ok := s.twins.Get(session.TenantID, session.DeviceID); !ok || current.ConnectionStatus != twin.StatusPendingOffline {
			s.twins.MarkPendingOffline(session.TenantID, session.DeviceID, session.ID, now)
		}
		s.twins.MarkOffline(session.TenantID, session.DeviceID, session.ID, now)
	}
}

func (s *Server) signalSessionsChangedLocked() {
	close(s.sessionsChanged)
	s.sessionsChanged = make(chan struct{})
}

func (s *Server) latestSession(tenantID, deviceID string) *Session {
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	var latest *Session
	for _, session := range s.sessions {
		if session.TenantID == tenantID && session.DeviceID == deviceID && (latest == nil || session.ConnectedAt.After(latest.ConnectedAt)) {
			latest = session
		}
	}
	return latest
}

func (s *Server) sessionByID(sessionID string) *Session {
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	return s.sessions[sessionID]
}

func (s *Server) latestSessionForProductDevice(productID, deviceID string) *Session {
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	var latest *Session
	for _, session := range s.sessions {
		if session.ProductID == productID && session.DeviceID == deviceID && (latest == nil || session.ConnectedAt.After(latest.ConnectedAt)) {
			latest = session
		}
	}
	return latest
}

func (s *Server) latestSessionForDevice(deviceID string) *Session {
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	var latest *Session
	for _, session := range s.sessions {
		if session.DeviceID == deviceID && (latest == nil || session.ConnectedAt.After(latest.ConnectedAt)) {
			latest = session
		}
	}
	return latest
}

func (s *Server) latestActiveSession() *Session {
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	var latest *Session
	for _, session := range s.sessions {
		if latest == nil || session.ConnectedAt.After(latest.ConnectedAt) {
			latest = session
		}
	}
	return latest
}

func (s *Server) log(ctx context.Context, event, sessionID string, fields map[string]any) {
	s.logger.DebugContext(ctx, event, s.logFields(ctx, sessionID, fields))
}

func (s *Server) trace(ctx context.Context, event, sessionID string, fields map[string]any) {
	s.logger.InfoContext(ctx, event, s.logFields(ctx, sessionID, fields))
}

func (s *Server) warn(ctx context.Context, event, sessionID string, fields map[string]any) {
	s.logger.WarnContext(ctx, event, s.logFields(ctx, sessionID, fields))
}

func (s *Server) logFields(ctx context.Context, sessionID string, fields map[string]any) map[string]any {
	out := make(map[string]any, len(fields)+5)
	for key, value := range fields {
		out[key] = value
	}
	binding := s.config.Binding
	if ctx != nil {
		if identity, ok := ctx.Value(sessionLogIdentityKey{}).(config.Binding); ok {
			binding.TenantID = identity.TenantID
			binding.ProductID = identity.ProductID
			binding.DeviceID = identity.DeviceID
			binding.RobotDeviceID = identity.RobotDeviceID
		}
	}
	if sessionID != "" {
		if session := s.sessionByID(sessionID); session != nil {
			binding.TenantID = session.TenantID
			binding.ProductID = session.ProductID
			binding.DeviceID = session.DeviceID
			binding.RobotDeviceID = session.RobotDeviceID
		}
	}
	if _, ok := out["tenant_id"]; !ok {
		out["tenant_id"] = binding.TenantID
	}
	if _, ok := out["product_id"]; !ok {
		out["product_id"] = binding.ProductID
	}
	if _, ok := out["device_id"]; !ok {
		out["device_id"] = binding.DeviceID
	}
	if _, ok := out["robot_device_id"]; !ok {
		out["robot_device_id"] = binding.RobotDeviceID
	}
	if sessionID != "" {
		out["session_id"] = sessionID
	}
	return out
}

type sessionLogIdentityKey struct{}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if requestID == "" {
			requestID = newID("req")
		}
		traceID := strings.TrimSpace(r.Header.Get("X-Trace-ID"))
		if traceID == "" {
			traceID = requestID
		}
		ctx := observability.WithRequestContext(r.Context(), requestID, traceID)
		w.Header().Set("X-Request-ID", requestID)
		w.Header().Set("X-Trace-ID", traceID)

		startedAt := time.Now()
		recorder := &responseRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r.WithContext(ctx))
		if recorder.status == 0 {
			recorder.status = http.StatusOK
		}
		fields := map[string]any{
			"http_method":    r.Method,
			"http_path":      r.URL.Path,
			"http_status":    recorder.status,
			"duration_ms":    time.Since(startedAt).Milliseconds(),
			"response_bytes": recorder.bytes,
		}
		switch {
		case recorder.status >= http.StatusInternalServerError:
			s.logger.ErrorContext(ctx, "http.request.complete", fields)
		case recorder.status >= http.StatusBadRequest:
			s.logger.WarnContext(ctx, "http.request.complete", fields)
		default:
			s.logger.InfoContext(ctx, "http.request.complete", fields)
		}
	})
}

type responseRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *responseRecorder) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseRecorder) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(data)
	w.bytes += int64(n)
	return n, err
}

// Flush preserves streaming semantics through the access-log middleware.
// Without it, the recorder masks http.Flusher and a handler cannot send a
// chunked response to the robot while Agent TTS is still producing PCM.
func (w *responseRecorder) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *responseRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer does not support hijacking")
	}
	conn, readWriter, err := hijacker.Hijack()
	if err == nil {
		w.status = http.StatusSwitchingProtocols
	}
	return conn, readWriter, err
}

func (w *responseRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func publicBaseURL(configured string, r *http.Request) string {
	if configured != "" {
		return strings.TrimRight(configured, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		if localAddr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
			_, port, splitErr := net.SplitHostPort(localAddr.String())
			if splitErr == nil && port != "" &&
				!((scheme == "http" && port == "80") || (scheme == "https" && port == "443")) {
				host = net.JoinHostPort(strings.Trim(host, "[]"), port)
			}
		}
	}
	return scheme + "://" + host
}
