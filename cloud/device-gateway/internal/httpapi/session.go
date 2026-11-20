package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentbridge"
	"device-gateway/internal/audio"
	"device-gateway/internal/command"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
	"device-gateway/internal/ws"
)

// webSocketHeartbeatPayload is intentionally non-empty for compatibility with
// deployed noPoll clients that misclassify recv(..., 0) as peer EOF.
const webSocketHeartbeatPayload = "dg"

type Session struct {
	storyControlMu      sync.Mutex
	storyControls       map[string]storyControlReceipt
	storyControlCancel  context.CancelFunc
	storyControlActive  string
	externalSpeech      sync.Map // server-generated Run and Delivery IDs -> *ls26SpeechLease
	externalSpeechCount atomic.Uint32
	partnerMonitorOnce  sync.Once
	SupportRequired     bool // Immutable authenticated product mode for this connection.
	// Development-only, bounded metadata trail. Never stores user text or audio.
	debugPresentationMu     sync.Mutex
	debugPresentationEvents []debugPresentationEvent
	debugPresentationRuns   map[string]string
	debugPresentationOrder  []string
	debugInputMu            sync.RWMutex
	debugTextOnly           atomic.Bool
	debugInputGeneration    atomic.Uint64
	debugTurnPending        bool   // guarded by agentStateMu; separate from canonical Run ownership
	debugTurnID             string // reservation owner; late cleanup cannot release a replacement
	Context                 context.Context
	cancel                  context.CancelFunc
	ID                      string
	TraceID                 string
	TenantID                string
	ProductID               string
	DeviceID                string
	RobotDeviceID           string
	AgentID                 string
	sessionKind             string
	devConsoleSessionID     string
	itoyPreviewSessionID    string
	// disableVoiceprint is copied from the signed browser-console token at
	// connection time. It is deliberately not mutable for a live session.
	disableVoiceprint bool
	// consumerVoiceprintEnabled is the durable device policy captured while
	// this session is established. It must not change for a live audio stream:
	// StartAudioStream carries the policy once and Agent uses it for the whole
	// capture epoch.
	consumerVoiceprintEnabled bool
	ConnectedAt               time.Time
	// coordinator is the single logical-state writer for this device Session.
	// Existing protocol fields below are compatibility projections while the
	// migration is in progress; link/output liveness must not be inferred from
	// device playback acknowledgements.
	coordinator       *voicecoord.Coordinator
	sessionGeneration atomic.Uint64
	logicalSessionMu  sync.Mutex
	coordinatorEpoch  uint64
	param             robot.InteractionParam
	publicBaseURL     string
	controlReplaceMu  sync.Mutex
	controlMu         sync.RWMutex
	conn              *ws.Conn
	// Only the credential authenticated by the current Control connection may
	// recover Media after its admission expiry. Never retain the bearer itself.
	mediaControlCredential [32]byte // guarded by controlMu
	controlEpoch           uint64
	controlClosing         bool
	controlChanged         chan struct{}
	// voiceStateChanged coalesces logical projection changes for the optional
	// device state-snapshot stream. It is best-effort and never backpressures the
	// Coordinator or any conversation path.
	voiceStateChanged  chan struct{}
	controlStartupOnce sync.Once
	deviceEventsOnce   sync.Once
	deviceEventsQueue  chan deviceObservationFrame
	mediaMu            sync.RWMutex
	mediaConn          *ws.Conn
	// retiredMedia keeps replaced data-plane sockets reachable until their
	// peer closes or the main control session is intentionally shut down. A
	// media epoch handover must not actively close a device socket.
	retiredMedia                map[*ws.Conn]struct{}
	mediaEpoch                  uint64
	mediaWindowCapacity         uint64
	mediaWindowAvailable        uint64
	mediaWindowUpdateSeq        uint64
	mediaDisconnectDiagnosticID uint64
	mediaWindowConsumedBytes    uint64
	mediaAudioOnce              sync.Once
	mediaAudioQueue             chan mediaAudioFrame
	mediaAudioDropped           atomic.Uint64
	// pcmPacing* is owned by agentStateMu and survives delivery boundaries.
	// One playback generation may contain Quick plus many Main sentences; if
	// every delivery receives a fresh ahead budget, their unplayed PCM stacks
	// up in the device ring until it overflows. The ledger stores only bounded
	// queued-ahead debt: idle wall time drains it to zero and can never mint
	// future send credit.
	pcmPacingAudioEpoch int64
	pcmPacingGeneration uint64
	pcmPacingLedger     pcmStreamPacingLedger
	server              *Server
	protocol            sessionProtocol
	shutdownOnce        sync.Once

	mu                        sync.Mutex
	currentCID                string
	currentRID                string
	currentCodec              string
	pendingMCP                map[string]*mcpPending
	mcpMu                     sync.Mutex
	mcpCatalog                mcpCatalog
	mcpCatalogMu              sync.Mutex
	mcpCatalogRefreshInFlight atomic.Bool
	// Bound firmware configuration acknowledgements to their Control connection.
	deviceInteractionModeSyncedEpoch uint64

	agentLifecycleMu sync.Mutex
	agentMu          sync.RWMutex
	agent            agentbridge.Session
	// agentRuntimeGeneration changes only after a successfully opened Agent
	// Runtime stream. A pending semantic turn is valid only for the stream that
	// accepted its StartVoiceTurn.
	agentRuntimeGeneration atomic.Uint64
	agentReconnect         atomic.Bool
	agentRuntimeClosed     atomic.Bool
	agentStateMu           sync.Mutex
	// ownerEnrollmentMode is a read-mostly fast-path guard for microphone PCM.
	// Normal registered dialogue never takes ownerEnrollmentMu.
	ownerEnrollmentMode     atomic.Bool
	ownerEnrollmentMu       sync.Mutex
	ownerEnrollment         *ownerAudioEnrollmentState
	applicationPlaybackMu   sync.Mutex
	applicationPlayback     map[string]applicationPlaybackReceipt
	repairPromptMu          sync.Mutex
	repairPromptJobSequence uint64
	repairPromptActive      *repairPromptJob
	agentQueue              chan agentDelivery
	// pcmStreamEgressQueue keeps Agent Runtime reception independent from
	// device-side PCM pacing. It has exactly one consumer, so media frames stay
	// ordered while a following sentence can already be received and buffered
	// behind the preceding physical player slot.
	pcmStreamEgressQueue       chan pcmStreamEgressJob
	agentTurnID                string
	agentTurnUtteranceID       string
	groupControlTurnID         string
	agentRevision              uint64
	agentTurnAudioEpoch        int64
	agentTurnRuntimeGeneration uint64
	agentTurnLastFinalAt       time.Time
	// phase6SpeechIdentityFinalEpoch records the canonical Speech Identity
	// owner for one audio epoch. Legacy ASR may still run in shadow mode for
	// comparison, but it must not submit the same epoch to Runtime again.
	phase6SpeechIdentityFinalEpoch int64
	// Canonical Runtime replaces agentTurnID with its own ID. Keep the client
	// turn fence separately so completion can release continuous ASR admission.
	phase6ClientTurnID           string
	phase6TurnCompleted          bool
	phase6RuntimeCancellations   phase6RuntimeCancellationState
	phase6PlaybackGenerations    map[string]uint64
	phase6DeviceFence            uint64
	phase6PCMMu                  sync.Mutex
	phase6QuietFenceID           string
	phase6QuietFence             uint64
	phase6SuppressedClientTurnID string
	// Physical attention grants the next turn the same exemption as a name call.
	touchAttentionIDs           map[string]struct{}
	phase6Quiet                 phase6QuietGate
	phase6WakeReason            string
	phase6TouchPending          bool
	phase6TouchContext          string
	phase6Recall                *phase6SemanticRecall
	phase6RecalledRuns          map[string]bool
	phase6TurnInFlight          bool
	ls26UplinkTurnContext       context.Context
	ls26UplinkRunID             string
	phase6SupersededClientTurns map[string]string
	phase6AdmissionMu           sync.Mutex
	// agentTurnAdmitted becomes true only when Agent confirms Run admission for
	// this client turn. PlaybackInterrupt is deliberately excluded: it is a
	// speaker-output fence and may arrive while semantic EOU is still waiting for
	// newer ASR revisions.
	agentTurnAdmitted          bool
	audioEpoch                 int64
	voiceConversationContextID string
	// voiceConversationTurnCount counts successfully submitted semantic turns
	// inside the current fresh-wake conversation context. Turn zero is the one
	// and only local FORCE_SPEAK exemption; every later final is paired with a
	// remote Fast Decide request.
	voiceConversationTurnCount    uint64
	retiredAudioEpoch             int64
	agentRunID                    string
	agentTerminalRunID            string
	agentCheckpointRunID          string
	agentCheckpointEventID        string
	deferredAgentTerminal         *agentv1.RunTerminal
	agentGeneration               uint64
	agentRunCheckpoints           map[string]string
	agentReconciling              bool
	pendingReconcileASR           *agentv1.AudioStreamEvent
	devConsoleTTSVoiceID          string
	consumerTTSVoiceID            string
	consumerTTSContextTexts       []string
	consumerTTSSpeed              float64
	devConsoleRuntimeSnapshotMu   sync.Mutex
	devConsoleRuntimeSnapshots    map[string]map[string]any
	playbackGeneration            uint64
	playbackGenerationSeen        uint64
	playbackGenerationChanged     chan struct{}
	playbackSuppressFrom          time.Time
	playbackSuppressUntil         time.Time
	playbackGuardText             string
	playbackBargeInWindowID       int64
	playbackBargeInWindowRunID    string
	playbackBargeInWindowRunGen   uint64
	playbackBargeInWindowPlayGen  uint64
	playbackBargeInEvidence       playbackBargeInEvidenceCoordinator
	playbackEarlySilenced         bool
	playbackTrustedBargeInUntil   time.Time
	playbackTrustedBargeInReason  string
	playbackPCMNearBargeInUntil   time.Time
	playbackPCMNearAudioEpoch     int64
	playbackPCMNearUtteranceID    string
	playbackPCMNearRepairPending  bool
	playbackPCMNearRepairTimer    *time.Timer
	playbackPCMNearRepairSequence uint64
	playbackVADBargeInUntil       time.Time
	playbackVADBargeInAudioEpoch  int64
	playbackVADBargeInUtteranceID string
	playbackVADBargeInObservation audioVADObservation
	easyTurnV2WindowID            int64
	easyTurnV2WindowRunID         string
	easyTurnV2WindowRunGen        uint64
	easyTurnV2WindowPlayGen       uint64
	easyTurnV2WindowAudioEpoch    int64
	easyTurnV2InputStartedAt      time.Time
	easyTurnV2FirstFrameSentAt    time.Time
	easyTurnV2FramesSent          uint64
	// easyTurnV2BargeInUntil records that Easy-Turn has already stopped this
	// playback window. It only carries that fact into the normal ASR final
	// submission path; its text and EOU output are never consumed here.
	easyTurnV2BargeInUntil        time.Time
	easyTurnV2BargeInStartedAt    time.Time
	easyTurnV2BargeInAudioEpoch   int64
	easyTurnV2BargeInWindowID     int64
	easyTurnV2BargeInDeferredID   string
	easyTurnV2BargeInDeferredRev  uint64
	easyTurnV2BargeInDeferredAtMS int64
	easyTurnV2DeferredASR         *agentv1.AudioStreamEvent
	easyTurnV2DeferredWindowID    int64
	easyTurnV2DeferredAudioEpoch  int64
	easyTurnV2DeferredAt          time.Time
	easyTurnV2ResetRequestedAt    time.Time
	easyTurnV2ResetWindowID       int64
	playbackLocalInterruptPending bool
	playbackInterruptedRunID      string
	// Session-bounded tombstones prevent late Runtime/TTS events from replaying
	// a failed response on a replacement Media epoch. They do not interrupt
	// capture, Control, or a later Run.
	outputFailedRuns              map[string]string
	outputFailedDeliveries        map[string]string
	playbackPCMCandidateID        string
	playbackPCMCandidateStartedAt time.Time
	playbackPCMCandidateLastAt    time.Time
	playbackPCMCandidateWindows   int
	playbackPCMCandidateTargetGen uint64
	playbackPCMCandidateRunID     string
	playbackPCMCandidateRunGen    uint64
	playbackPCMCandidateTimer     *time.Timer
	deviceEmotionCurrent          string
	deviceEmotionExpiresAt        time.Time
	deviceEmotionPriority         uint8
	deviceFeedbackCurrentID       string
	deviceFeedbackExpiresAt       time.Time
	deviceFeedbackSequence        uint64
	deviceFeedbackLastPlannedAt   time.Time
	deviceFeedbackSeen            map[string]time.Time
	deliveredTTS                  map[string]struct{}
	// Canonical V2 deliveries receive their expression from PresentationIntent.
	// Keep the legacy text classifier from issuing a second device command.
	presentationManagedTTS map[string]time.Time
	// Sentence declarations are owned by pendingTTSAudio. Only issued plans
	// enter this bounded map; all fields below are guarded by agentStateMu.
	sentenceIssued           map[string]*sentencePlaybackDeclaration
	sentenceOrder            uint64
	sentenceOrderGeneration  uint64
	agentPlayback            map[string]*agentPlaybackDelivery
	pendingTTS               map[string]*pendingTTSAudio
	activePCMStream          *activePCMStream
	pendingControlPCMCancels []pendingPCMStreamCancel
	phase6SynthesisCancels   map[string]phase6SynthesisCancellation
	liveTTS                  *turnTTSStream
	audioAwaiting            bool
	audioStarted             bool
	captureActive            bool
	// mediaCaptureSuspended records that continuous capture was deliberately
	// converged while the independently recoverable Media link was down. It is
	// the only condition that permits a Media reattach to reopen capture without
	// manufacturing a new wake/session.
	mediaCaptureSuspended         bool
	audioIdleMu                   sync.Mutex
	audioIdleTimer                *time.Timer
	audioIdleGeneration           uint64
	audioIdleTimeout              time.Duration
	audioLogMu                    sync.Mutex
	audioLogWindow                acceptedAudioLogWindow
	asrEndpointTrace              asrEndpointTrace
	playbackDistanceMu            sync.Mutex
	playbackDistanceWindow        playbackDistanceWindow
	audioVAD                      *streamingAudioVAD
	audioVADMu                    sync.Mutex
	audioVADWindowID              int64
	audioVADAudioEpoch            int64
	audioVADPlaybackWindowID      int64
	audioVADNextDialogueWindowID  int64
	audioVADEnqueuedBytes         int64
	audioVADProcessedEndMS        int64
	audioVADUnavailable           bool
	audioVADBackpressureRanges    []humanSpeechAudioRange
	audioVADLatest                audioVADObservation
	audioVADConfirmed             audioVADObservation
	audioVADEvidence              []audioVADObservation
	audioVADConsumedConnection    uint64
	audioVADConsumedSequence      uint64
	audioVADChanged               chan struct{}
	easyTurnV2                    *streamingEasyTurnV2
	easyTurnV2Mu                  sync.Mutex
	humanSpeechDecisions          map[string]humanSpeechDecision
	humanSpeechRepairPrompted     map[string]time.Time
	humanSpeechGateEnabled        bool
	semanticEOUActivityMu         sync.Mutex
	semanticEOUActivityWindow     playbackDistanceWindow
	semanticEOUActivityAudioEpoch int64
	followupIdleMu                sync.Mutex
	followupIdleTimer             *time.Timer
	followupIdleGeneration        uint64
	followupUtteranceMu           sync.Mutex
	followupUtterance             followupUtteranceBoundary
	followupGateMu                sync.Mutex
	followupLatest                followupWindowConfig
	followupWindow                followupWindow
	followupWindowSequence        uint64
	followupPlaybackCompleted     map[string]followupCompletedPlayback
	followupPlaybackInvalid       map[string]time.Time
	followupLocalDrainPending     map[string]map[string]struct{}
	followupRunCompleted          map[string]time.Time
	followupPlaybackInterruption  followupPlaybackInterruption
	followupConversationEnded     bool
	interactionKnown              bool
	interactionContinuous         bool
	interactionMode               string
	interactionRuntimeConfigured  bool
	playbackBargeInEnabled        bool
	followupIdleSeconds           int
	deviceInteractionModeSynced   string
	autoCompanionModeEnabled      bool
	groupModeActive               bool
	groupModePreOpen              bool
	groupHistoryClientTurnIDs     map[string]struct{}
	groupHistoryRunIDs            map[string]struct{}
	latestGroupCue                map[string]any
	activeGroupRequest            map[string]any
	deviceStatusTextCurrent       string
	xiaozhiHello                  bool
	xiaozhiDecoder                audio.OpusDecoder
	xiaozhiTTSOpen                bool
	xiaozhiTTSRunID               string
	xiaozhiTTSPlaybackGeneration  uint64
	xiaozhiTTSNextPacketAt        time.Time
	xiaozhiTTSDrainUntil          time.Time

	chatAudioPCM                []byte
	chatAudioStartedAt          time.Time
	chatAudioOffset             int
	chatAudioStreamBase         int
	phase6                      phase6FinalTurnCoordinator
	phase6OwnerEnrollmentPhrase string // guarded by agentStateMu
	phase6SpeechMu              sync.Mutex
	phase6Speech                *phase6SpeechIdentityStream
	phase6SemanticEOU           phase6SemanticEOUState
	phase6InputBudget           phase6InputBudgetState
	phase6Response              phase6ResponseState
	phase6WakeQuestion          phase6WakeQuestion
	phase6DialogueEpoch         uint64
	phase6DialogueGeneration    uint64
}

const defaultAgentAudioIdleTimeout = time.Second

var idSequence atomic.Int64
var sessionGenerationSequence atomic.Uint64
var coordinatorEpochSequence atomic.Uint64

var errControlSuperseded = errors.New("websocket control connection was superseded")

func interactionParamContinuous(mode string) (bool, bool) {
	switch normalizeInteractionMode(mode) {
	case "fullduplex", "continue", "continuous", "multinointerrupt", "halfduplex":
		return true, true
	case "single", "simplex", "oneshot":
		return false, true
	default:
		return false, false
	}
}

func normalizeInteractionMode(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	mode = strings.ReplaceAll(mode, "_", "")
	mode = strings.ReplaceAll(mode, "-", "")
	mode = strings.ReplaceAll(mode, " ", "")
	return mode
}

func aiuiStartContinuous(action robot.AIUIAction) (bool, bool) {
	params := action.Params.Raw
	if len(params) == 0 {
		return false, false
	}
	for _, key := range []string{"fullduplex", "full_duplex", "full-duplex"} {
		if continuous, ok := boolFromAIUIParam(params[key]); ok {
			return continuous, true
		}
	}
	if oneshot, ok := boolFromAIUIParam(params["oneshot"]); ok {
		return !oneshot, true
	}
	if asrProperties, ok := params["asr_properties"].(map[string]any); ok {
		if oneshot, ok := boolFromAIUIParam(asrProperties["oneshot"]); ok {
			return !oneshot, true
		}
	}
	return false, false
}

func boolFromAIUIParam(value any) (bool, bool) {
	if parsed, ok := robot.BoolFromAny(value); ok {
		return parsed, true
	}
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Int64()
		if err != nil {
			return false, false
		}
		return number != 0, true
	case float64:
		return typed != 0, true
	case float32:
		return typed != 0, true
	case int:
		return typed != 0, true
	case int64:
		return typed != 0, true
	case uint64:
		return typed != 0, true
	default:
		return false, false
	}
}

func newSession(ctx context.Context, server *Server, binding config.Binding, conn *ws.Conn, param robot.InteractionParam, publicBaseURL string) *Session {
	return newSessionWithAgentID(ctx, server, binding, conn, param, publicBaseURL, "")
}

func newSessionWithAgentID(
	ctx context.Context,
	server *Server,
	binding config.Binding,
	conn *ws.Conn,
	param robot.InteractionParam,
	publicBaseURL string,
	agentID string,
) *Session {
	return newSessionWithProtocolAndAgentID(ctx, server, binding, conn, param, publicBaseURL, agentID, sessionProtocolAIUI)
}

func newSessionWithProtocolAndAgentID(
	ctx context.Context,
	server *Server,
	binding config.Binding,
	conn *ws.Conn,
	param robot.InteractionParam,
	publicBaseURL string,
	agentID string,
	protocol sessionProtocol,
) *Session {
	// A logical device Session may outlive the HTTP request that established a
	// particular WebSocket transport. Preserve request values such as trace
	// identity, but let the Session lifecycle own cancellation explicitly.
	sessionContext, cancel := context.WithCancel(context.WithoutCancel(ctx))
	sessionContext = context.WithValue(sessionContext, sessionLogIdentityKey{}, config.Binding{
		TenantID:      binding.TenantID,
		ProductID:     binding.ProductID,
		DeviceID:      binding.DeviceID,
		RobotDeviceID: binding.RobotDeviceID,
	})
	traceID := observability.TraceID(ctx)
	if traceID == "" {
		traceID = newID("trace")
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" && server != nil {
		agentID = firstNonEmpty(strings.TrimSpace(server.config.AgentRuntime.AgentID), config.DefaultAgentID)
	}
	continuous, known := interactionParamContinuous(param.Type)
	mode := ""
	if known {
		mode = "simplex"
		if continuous {
			mode = "full_duplex"
		}
	}
	sessionGeneration := sessionGenerationSequence.Add(1)
	coordinatorEpoch := coordinatorEpochSequence.Add(1)
	session := &Session{
		Context:                   sessionContext,
		cancel:                    cancel,
		ID:                        newID("sess"),
		TraceID:                   traceID,
		TenantID:                  binding.TenantID,
		ProductID:                 binding.ProductID,
		SupportRequired:           binding.SupportRequired,
		DeviceID:                  binding.DeviceID,
		RobotDeviceID:             binding.RobotDeviceID,
		AgentID:                   agentID,
		ConnectedAt:               time.Now().UTC(),
		coordinatorEpoch:          coordinatorEpoch,
		param:                     param,
		publicBaseURL:             publicBaseURL,
		conn:                      conn,
		controlChanged:            make(chan struct{}),
		voiceStateChanged:         make(chan struct{}, 1),
		server:                    server,
		protocol:                  protocol,
		currentCodec:              audio.CodecICO,
		pendingMCP:                map[string]*mcpPending{},
		agentQueue:                make(chan agentDelivery, 32),
		pcmStreamEgressQueue:      make(chan pcmStreamEgressJob, pcmStreamEgressQueueCapacity),
		deliveredTTS:              make(map[string]struct{}),
		presentationManagedTTS:    make(map[string]time.Time),
		agentPlayback:             make(map[string]*agentPlaybackDelivery),
		agentRunCheckpoints:       make(map[string]string),
		pendingTTS:                make(map[string]*pendingTTSAudio),
		phase6SynthesisCancels:    make(map[string]phase6SynthesisCancellation),
		outputFailedRuns:          make(map[string]string),
		outputFailedDeliveries:    make(map[string]string),
		deviceFeedbackSeen:        make(map[string]time.Time),
		followupPlaybackCompleted: make(map[string]followupCompletedPlayback),
		followupPlaybackInvalid:   make(map[string]time.Time),
		followupLocalDrainPending: make(map[string]map[string]struct{}),
		followupRunCompleted:      make(map[string]time.Time),
		audioIdleTimeout:          defaultAgentAudioIdleTimeout,
		interactionKnown:          known,
		interactionContinuous:     continuous,
		interactionMode:           mode,
		playbackBargeInEnabled:    continuous,
		// Voiceprint admission is intentionally disabled in this version. Keep
		// identity fields as telemetry only; they cannot gate the dialogue path.
		consumerVoiceprintEnabled: false,
		humanSpeechGateEnabled:    strings.TrimSpace(server.config.AudioVADURL) != "",
	}
	// The Coordinator survives transport cancellation and owns deadline
	// convergence. Its Effect runner is Session-aware so an expired logical
	// state also releases the matching legacy Run/TTS resources during the
	// migration; the reducer itself remains pure and non-blocking.
	session.sessionGeneration.Store(sessionGeneration)
	session.coordinator = voicecoord.New(
		context.WithoutCancel(sessionContext),
		voicecoord.RunnerFunc(session.runCoordinatorEffect),
	)
	session.coordinator.Dispatch(voicecoord.Event{
		Kind:              voicecoord.EventActivateSession,
		SessionGeneration: sessionGeneration,
		CoordinatorEpoch:  coordinatorEpoch,
	})
	if conn != nil {
		session.controlEpoch = 1
		session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventControlConnected, LinkEpoch: 1})
	}
	if err := session.configureAudioVAD(); err != nil && server != nil {
		server.warn(session.Context, "device_gateway.audio_vad.configuration_failed", session.ID, map[string]any{"error": err.Error()})
	}
	if err := session.configureEasyTurnV2(); err != nil && server != nil {
		server.warn(session.Context, "device_gateway.easy_turn_v2.configuration_failed", session.ID, map[string]any{"error": err.Error()})
	}
	if server != nil && server.phase6 != nil && server.config.Phase6Gateway.Enabled() {
		session.phase6 = server.phase6(session)
	}
	session.startMediaAudioForwarder()
	session.startPCMStreamEgressForwarder()
	return session
}

func (s *Session) dispatchCoordinator(event voicecoord.Event) voicecoord.Reduction {
	if s == nil || s.coordinator == nil {
		return voicecoord.Reduction{}
	}
	if event.Kind != voicecoord.EventActivateSession {
		event.SessionGeneration = s.sessionGeneration.Load()
		event.CoordinatorEpoch = s.coordinatorEpoch
	}
	if event.Kind == voicecoord.EventOutputChunkSent {
		// PCM frames are high frequency and never change the externally visible
		// projection. Avoid a second Actor round-trip solely for transition logs.
		return s.coordinator.Dispatch(event)
	}
	before := s.coordinator.Snapshot()
	result := s.coordinator.Dispatch(event)
	// The reducer identifies the exact displaced owner atomically. A separate
	// before-Snapshot can race another acquire and miss the real owner.
	for _, effect := range result.Effects {
		if effect.Kind == voicecoord.EffectRevokeExternalOutput {
			if value, ok := s.externalSpeech.Load(effect.ResponseID); ok {
				value.(*ls26SpeechLease).cancel()
			}
			go s.revokeExternalSpeech(effect.ResponseID, effect.Reason)
		}
	}
	if !result.Accepted && s.server != nil {
		s.server.trace(s.Context, "device_gateway.voice_coordinator.event_rejected", s.ID, map[string]any{
			"coordinator_event": event.Kind.String(), "reason": event.Reason,
			"attempt_audio_epoch": event.AudioEpoch, "attempt_turn_id": event.TurnID,
			"attempt_response_id": event.ResponseID, "attempt_output_id": event.OutputID,
			"attempt_segment_seq": event.SegmentSeq,
			"current_audio_epoch": result.State.AudioEpoch, "current_turn_id": result.State.TurnID,
			"current_turn_state":     result.State.TurnState.String(),
			"current_response_id":    result.State.ResponseID,
			"current_response_state": result.State.ResponseState.String(),
			"current_output_id":      result.State.OutputID,
			"current_output_state":   result.State.OutputState.String(),
			"current_segment_seq":    result.State.SegmentSeq,
			"current_segment_state":  result.State.SegmentState.String(),
		})
	}
	if result.Accepted && s.server != nil && coordinatorProjectionChanged(before, result.State) {
		s.server.log(s.Context, "device_gateway.voice_coordinator.transition", s.ID, map[string]any{
			"coordinator_event": event.Kind.String(), "reason": event.Reason,
			"session_generation": result.State.SessionGeneration,
			"coordinator_epoch":  result.State.CoordinatorEpoch,
			"state_version":      result.State.StateVersion,
			"audio_epoch":        result.State.AudioEpoch, "turn_id": result.State.TurnID,
			"response_id": result.State.ResponseID, "output_id": result.State.OutputID,
			"output_generation": result.State.OutputGeneration,
			"segment_seq":       result.State.SegmentSeq,
			"playback_epoch":    result.State.PlaybackEpoch,
			"from_session":      before.SessionState.String(), "to_session": result.State.SessionState.String(),
			"from_turn": before.TurnState.String(), "to_turn": result.State.TurnState.String(),
			"from_response": before.ResponseState.String(), "to_response": result.State.ResponseState.String(),
			"from_output": before.OutputState.String(), "to_output": result.State.OutputState.String(),
			"from_segment": before.SegmentState.String(), "to_segment": result.State.SegmentState.String(),
			"control": result.State.Control.State.String(), "control_epoch": result.State.Control.Epoch,
			"media": result.State.Media.State.String(), "media_epoch": result.State.Media.Epoch,
			"runtime": result.State.Runtime.State.String(), "runtime_epoch": result.State.Runtime.Epoch,
		})
	}
	if result.Accepted && coordinatorProjectionChanged(before, result.State) {
		s.signalVoiceStateChanged()
	}
	return result
}

func coordinatorProjectionChanged(before, after voicecoord.Snapshot) bool {
	return before.SessionState != after.SessionState || before.Control != after.Control ||
		before.Media != after.Media || before.Runtime != after.Runtime ||
		before.AudioEpoch != after.AudioEpoch || before.TurnID != after.TurnID ||
		before.TurnState != after.TurnState || before.ResponseID != after.ResponseID ||
		before.ResponseState != after.ResponseState || before.ResponsePlanClosed != after.ResponsePlanClosed ||
		before.OutputID != after.OutputID || before.OutputState != after.OutputState ||
		before.SegmentSeq != after.SegmentSeq || before.SegmentState != after.SegmentState ||
		before.PlaybackEpoch != after.PlaybackEpoch ||
		before.OutputGeneration != after.OutputGeneration
}

func (s *Session) coordinatorSnapshot() voicecoord.Snapshot {
	if s == nil || s.coordinator == nil {
		return voicecoord.Snapshot{}
	}
	return s.coordinator.Snapshot()
}

func writeControlJSON(conn *ws.Conn, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if conn == nil {
		return errors.New("websocket connection is not available")
	}
	return conn.WriteText(payload)
}

func (s *Session) signalControlChangedLocked() {
	if s.controlChanged != nil {
		close(s.controlChanged)
	}
	s.controlChanged = make(chan struct{})
}

func (s *Session) controlConnection() *ws.Conn {
	if s == nil {
		return nil
	}
	s.controlMu.RLock()
	defer s.controlMu.RUnlock()
	return s.conn
}

// waitForControlConnection preserves an already-produced response while a
// weak network is replacing the authenticated control WebSocket. The waiter is
// released by either a successful takeover or final Session shutdown.
func (s *Session) waitForControlConnection() (*ws.Conn, error) {
	if s == nil {
		return nil, errors.New("websocket connection is not available")
	}
	var sessionDone <-chan struct{}
	if s.Context != nil {
		sessionDone = s.Context.Done()
	}
	for {
		s.controlMu.RLock()
		conn := s.conn
		closing := s.controlClosing
		epoch := s.controlEpoch
		changed := s.controlChanged
		s.controlMu.RUnlock()
		if conn != nil {
			return conn, nil
		}
		if closing || epoch == 0 || changed == nil {
			return nil, errors.New("websocket connection is not available")
		}
		select {
		case <-changed:
		case <-sessionDone:
			return nil, s.Context.Err()
		}
	}
}

func (s *Session) currentControlEpoch() uint64 {
	if s == nil {
		return 0
	}
	s.controlMu.RLock()
	defer s.controlMu.RUnlock()
	return s.controlEpoch
}

func (s *Session) isCurrentControl(conn *ws.Conn, epoch uint64) bool {
	if s == nil || conn == nil || epoch == 0 {
		return false
	}
	s.controlMu.RLock()
	defer s.controlMu.RUnlock()
	return !s.controlClosing && s.conn == conn && s.controlEpoch == epoch
}

func (s *Session) replaceControlConnection(conn *ws.Conn, credential ...string) (uint64, bool) {
	if s == nil || conn == nil {
		return 0, false
	}
	s.controlReplaceMu.Lock()
	defer s.controlReplaceMu.Unlock()

	s.controlMu.Lock()
	if s.controlClosing {
		s.controlMu.Unlock()
		return 0, false
	}
	if s.conn == conn {
		epoch := s.controlEpoch
		s.controlMu.Unlock()
		return epoch, epoch != 0
	}
	currentEpoch := s.controlEpoch
	if currentEpoch == ^uint64(0) {
		s.controlMu.Unlock()
		if s.server != nil {
			s.server.warn(s.Context, "device_gateway.session.connection_epoch_exhausted", s.ID, nil)
		}
		return 0, false
	}
	nextEpoch := currentEpoch + 1
	s.controlMu.Unlock()

	// Fence old Phase6 work before the replacement transport can submit new
	// turns. This ordering makes an in-flight terminal from the retired socket
	// stale even if it completes during the reconnect handshake.
	if err := s.advancePhase6ConnectionEpoch(nextEpoch); err != nil {
		if s.server != nil {
			s.server.warn(s.Context, "device_gateway.phase6.connection_epoch_advance_failed", s.ID, map[string]any{
				"current_connection_epoch": currentEpoch,
				"next_connection_epoch":    nextEpoch,
				"error":                    err.Error(),
			})
		}
		return 0, false
	}
	pcmReplacement := s.prepareBrowserPCMControlReplacement(nextEpoch)

	s.controlMu.Lock()
	if s.controlClosing || s.controlEpoch != currentEpoch {
		s.controlMu.Unlock()
		return 0, false
	}
	previous := s.conn
	s.controlEpoch = nextEpoch
	// A reconnect can be an application restart with a changed tool catalog,
	// even when the negotiated wire capabilities remain identical.
	s.mcpMu.Lock()
	s.mcpCatalog = mcpCatalog{}
	s.mcpMu.Unlock()
	s.debugTextOnly.Store(false)
	s.debugInputGeneration.Add(1)
	s.conn = conn
	// Replace the credential atomically with Control, so the retired bearer
	// cannot authorize Media on the replacement connection.
	s.mediaControlCredential = [32]byte{}
	if len(credential) == 1 && credential[0] != "" {
		s.mediaControlCredential = sha256.Sum256([]byte(credential[0]))
	}
	s.signalControlChangedLocked()
	s.controlMu.Unlock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventControlConnected, LinkEpoch: nextEpoch})
	s.cancelSentenceWhere(func(d *sentencePlaybackDeclaration) bool { return d.device.ControlEpoch < nextEpoch })
	s.finalizeBrowserPCMControlReplacement(pcmReplacement)
	if previous != nil && previous != conn {
		// Do not perform a normal close handshake: a half-open transport may hold
		// the write lock. Closing the socket immediately wakes its stale read loop.
		_ = previous.Close()
	}
	return nextEpoch, true
}

func (s *Session) detachControlConnection(conn *ws.Conn, epoch uint64) bool {
	if s == nil || conn == nil || epoch == 0 {
		return false
	}
	s.controlMu.Lock()
	if s.conn != conn || s.controlEpoch != epoch {
		s.controlMu.Unlock()
		return false
	}
	s.conn = nil
	s.signalControlChangedLocked()
	s.controlMu.Unlock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventControlDisconnected, LinkEpoch: epoch, Reason: "transport_closed"})
	s.cancelSentenceWhere(func(d *sentencePlaybackDeclaration) bool { return d.control == conn })
	return true
}

func (s *Session) controlResumeGrace() time.Duration {
	if s == nil || s.protocol != sessionProtocolAIUI {
		return 0
	}
	if s.server != nil && s.server.config.WebSocketResumeGrace > 0 {
		return s.server.config.WebSocketResumeGrace
	}
	return config.DefaultWebSocketResumeGrace
}

// awaitControlResume atomically gives a matching replacement connection the
// Session lease, or closes the lease after the bounded grace period. It returns
// true only when another handler has taken ownership.
func (s *Session) awaitControlResume(epoch uint64, grace time.Duration) bool {
	if s == nil || epoch == 0 || grace <= 0 {
		s.beginControlClose(epoch)
		return false
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	var sessionDone <-chan struct{}
	if s.Context != nil {
		sessionDone = s.Context.Done()
	}
	for {
		s.controlMu.RLock()
		currentEpoch := s.controlEpoch
		closing := s.controlClosing
		changed := s.controlChanged
		s.controlMu.RUnlock()
		if currentEpoch != epoch {
			return true
		}
		if closing {
			return false
		}
		select {
		case <-changed:
			continue
		case <-sessionDone:
			s.beginControlClose(epoch)
			return false
		case <-timer.C:
			s.controlMu.Lock()
			if s.controlEpoch != epoch {
				s.controlMu.Unlock()
				return true
			}
			if s.controlEpoch == epoch && s.conn == nil {
				s.controlClosing = true
				s.signalControlChangedLocked()
			}
			s.controlMu.Unlock()
			return false
		}
	}
}

func (s *Session) beginControlClose(epoch uint64) {
	if s == nil {
		return
	}
	s.controlMu.Lock()
	if epoch == 0 || s.controlEpoch == epoch {
		s.controlClosing = true
		s.signalControlChangedLocked()
	}
	s.controlMu.Unlock()
}

func (s *Session) shutdown() {
	s.shutdownWithMediaReason("control_session_shutdown")
}

func (s *Session) shutdownWithMediaReason(mediaReason string) {
	if s == nil {
		return
	}
	mediaReason = firstNonEmpty(strings.TrimSpace(mediaReason), "control_session_shutdown")
	s.shutdownOnce.Do(func() {
		s.cancelSentenceWhere(func(*sentencePlaybackDeclaration) bool { return true })
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventBeginSessionEnd, Reason: mediaReason})
		s.controlMu.RLock()
		conn := s.conn
		controlEpoch := s.controlEpoch
		s.controlMu.RUnlock()
		// This is only a best-effort final projection. Device safety never relies
		// on it: the firmware UI lease converges even when this write is lost.
		if err := s.writeVoiceStateSnapshot(conn, controlEpoch); err != nil && s.server != nil {
			s.server.warn(s.Context, "device_gateway.voice_state.shutdown_write_failed", s.ID, map[string]any{
				"control_epoch": controlEpoch, "error": err.Error(),
			})
		}
		s.controlMu.Lock()
		s.controlClosing = true
		s.signalControlChangedLocked()
		s.controlMu.Unlock()
		s.ownerEnrollmentMu.Lock()
		if active := s.ownerEnrollment; active != nil && active.cancel != nil {
			active.cancel()
		}
		s.ownerEnrollmentMu.Unlock()
		s.cancel()
		s.agentStateMu.Lock()
		s.resetAgentPlaybackLocked()
		s.agentStateMu.Unlock()
		s.closeAudioVAD()
		s.closeEasyTurnV2()
		s.resetPhase6QuietGate()
		s.closePhase6SpeechIdentity("control_session_shutdown")
		s.closePhase6SemanticEOU("control_session_shutdown")
		s.closePhase6InputBudget()
		s.closeMedia(mediaReason)
		s.mu.Lock()
		decoder := s.xiaozhiDecoder
		s.xiaozhiDecoder = nil
		s.mu.Unlock()
		if decoder != nil {
			decoder.Close()
		}
		if conn != nil {
			_ = conn.Shutdown()
		}
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventFinishSessionEnd, Reason: mediaReason})
		if s.coordinator != nil {
			s.coordinator.Close()
		}
	})
}

func (s *Session) run(conn *ws.Conn, controlEpoch uint64, resumed bool) error {
	if conn == nil {
		return errors.New("websocket connection is not available")
	}
	// Keep liveness as outbound Ping only. Read inactivity is not a reliable
	// indication that a device conversation is invalid, and must not close or
	// retire the control transport behind a state-machine transition.
	pingInterval, _ := s.webSocketLivenessSettings()
	heartbeatDone := make(chan struct{})
	heartbeatStop := make(chan struct{})
	var voiceStateDone chan struct{}
	var voiceStateStop chan struct{}
	go func() {
		defer close(heartbeatDone)
		s.runWebSocketHeartbeat(conn, pingInterval, heartbeatStop)
	}()
	defer func() {
		close(heartbeatStop)
		<-heartbeatDone
		if voiceStateStop != nil {
			close(voiceStateStop)
			<-voiceStateDone
		}
	}()
	if s.protocol == sessionProtocolAIUI {
		connected := robot.ConnectedFrame()
		connected["control_session_id"] = s.ID
		connected["story_control"] = s.server.config.Phase6Gateway.Cutover()
		connected["connection_epoch"] = phase6SessionConnectionEpoch(s)
		if context := s.sentenceContextAdvertisement(controlEpoch); context != nil {
			connected["presentation_context"] = context
		}
		if s.param.DeviceApplicationEvents {
			connected["device_application_events"] = true
		}
		connected["session_generation"] = s.sessionGeneration.Load()
		connected["coordinator_epoch"] = s.coordinatorEpoch
		currentMediaEpoch := s.currentMediaEpoch()
		connected["current_media_epoch"] = currentMediaEpoch
		connected["next_media_epoch"] = nextMediaEpoch(currentMediaEpoch)
		if resumed {
			connected["resumed"] = true
		}
		if s.devConsoleSessionID != "" {
			connected["session_id"] = s.ID
		}
		if err := writeControlJSON(conn, connected); err != nil {
			s.server.warn(s.Context, "device_gateway.session.connected_write_failed", s.ID, map[string]any{"error": err.Error()})
			return err
		}
		if resumed && s.mcpEnabled() {
			s.prewarmMCPCatalog()
		}
		s.server.log(s.Context, "device_gateway.session.connected_sent", s.ID, nil)
		s.flushBrowserPCMControlReplacement(controlEpoch)
		if resumed {
			s.flushDevConsoleRuntimeSnapshots(conn)
		}
		if s.voiceStateSnapshotEnabled() {
			voiceStateDone = make(chan struct{})
			voiceStateStop = make(chan struct{})
			go func() {
				defer close(voiceStateDone)
				s.runVoiceStatePublisher(conn, controlEpoch, voiceStateStop)
			}()
		}
	}
	s.controlStartupOnce.Do(func() {
		s.applyInitialConsumerRuntimeConfig()
		if s.server != nil && s.server.config.Phase6Gateway.Cutover() {
			// Capability discovery is independent from Runtime ownership. Warm it
			// at connection time so late presentation/device work never delays the
			// first conversational token.
			if s.mcpEnabled() {
				s.prewarmMCPCatalog()
			}
			s.server.log(s.Context, "device_gateway.session.canonical_runtime_owned", s.ID, map[string]any{
				"runtime_service": "GatewayRuntimeService",
				"policy":          phase6.GatewayPolicyVersion,
			})
		} else if s.attachAgentRuntime() {
			s.server.log(s.Context, "device_gateway.session.runtime_attached", s.ID, nil)
		} else {
			s.server.warn(s.Context, "device_gateway.session.runtime_unavailable_retrying", s.ID, nil)
		}
		go s.deliverAgentEvents()
	})
	sentenceExecution, stopSentenceExecution := s.sentenceExecutionInbox(conn, controlEpoch)
	defer stopSentenceExecution()
	for {
		messageType, data, err := conn.Read()
		if err != nil {
			s.server.warn(s.Context, "device_gateway.session.read_closed", s.ID, map[string]any{"error": err.Error()})
			return err
		}
		if !s.isCurrentControl(conn, controlEpoch) {
			return errControlSuperseded
		}
		s.server.twins.UpdateLastSeen(s.TenantID, s.DeviceID, time.Now().UTC())
		switch messageType {
		case ws.MessageText:
			if sentenceExecution(data) {
				continue
			}
			s.handleText(data)
		case ws.MessageBinary:
			if s.mediaWebSocketRequired() {
				s.server.warn(s.Context, "device_gateway.control.binary_rejected", s.ID, map[string]any{
					"audio_bytes": len(data),
				})
				continue
			}
			s.handleBinary(data)
		}
	}
}

func (s *Session) rememberDevConsoleRuntimeSnapshot(kind string, payload map[string]any) {
	if s == nil || (kind != "terminal" && kind != "turn_settled") {
		return
	}
	s.devConsoleRuntimeSnapshotMu.Lock()
	if s.devConsoleRuntimeSnapshots == nil {
		s.devConsoleRuntimeSnapshots = make(map[string]map[string]any, 2)
	}
	s.devConsoleRuntimeSnapshots[kind] = cloneDevConsoleRuntimeData(payload)
	s.devConsoleRuntimeSnapshotMu.Unlock()
}

func (s *Session) flushDevConsoleRuntimeSnapshots(conn *ws.Conn) {
	if s == nil || conn == nil {
		return
	}
	currentRunID := strings.TrimSpace(s.currentAgentRunID())
	s.devConsoleRuntimeSnapshotMu.Lock()
	snapshots := make(map[string]map[string]any, len(s.devConsoleRuntimeSnapshots))
	for kind, payload := range s.devConsoleRuntimeSnapshots {
		snapshots[kind] = cloneDevConsoleRuntimeData(payload)
	}
	s.devConsoleRuntimeSnapshotMu.Unlock()
	action := "debug"
	if s.sessionKind == itoyPreviewSessionKind {
		action = "conversation_event"
	}
	for _, kind := range []string{"terminal", "turn_settled"} {
		payload := snapshots[kind]
		if payload == nil {
			continue
		}
		runID := strings.TrimSpace(robot.StringFromAny(payload["run_id"]))
		if currentRunID != "" && runID != "" && runID != currentRunID {
			continue
		}
		if err := writeControlJSON(conn, map[string]any{"action": action, "data": payload}); err != nil {
			s.server.warn(s.Context, "device_gateway.dev_console.runtime_snapshot_replay_failed", s.ID, map[string]any{
				"kind": kind, "run_id": runID, "error": err.Error(),
			})
			return
		}
		s.server.log(s.Context, "device_gateway.dev_console.runtime_snapshot_replayed", s.ID, map[string]any{
			"kind": kind, "run_id": runID,
		})
	}
}

func (s *Session) webSocketLivenessSettings() (time.Duration, time.Duration) {
	pingInterval := config.DefaultWebSocketPingInterval
	pongTimeout := config.DefaultWebSocketPongTimeout
	if s != nil && s.server != nil {
		if configured := s.server.config.WebSocketPingInterval; configured > 0 {
			pingInterval = configured
		}
		if configured := s.server.config.WebSocketPongTimeout; configured > 0 {
			pongTimeout = configured
		}
	}
	if pongTimeout <= pingInterval {
		pongTimeout = 3 * pingInterval
	}
	return pingInterval, pongTimeout
}

func (s *Session) runWebSocketHeartbeat(conn *ws.Conn, interval time.Duration, stop <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.Context.Done():
			return
		case <-stop:
			return
		case <-ticker.C:
			// Some deployed noPoll clients incorrectly treat a zero-length Ping as
			// EOF. RFC 6455 permits application data in control frames, so keep a
			// small stable payload for compatibility on both Control and Media.
			if err := conn.WritePing([]byte(webSocketHeartbeatPayload)); err != nil {
				s.server.warn(s.Context, "device_gateway.session.heartbeat_failed", s.ID, map[string]any{"error": err.Error()})
				_ = conn.Close()
				return
			}
			if s.protocol == sessionProtocolXiaozhi {
				s.mu.Lock()
				helloComplete := s.xiaozhiHello
				s.mu.Unlock()
				if helloComplete {
					// Xiaozhi firmware refreshes its 120-second channel timer only
					// for data frames; WebSocket control Ping frames keep the TCP
					// connection alive but do not reach its protocol callback.
					if err := writeControlJSON(conn, robot.XiaozhiPingFrame(s.ID)); err != nil {
						s.server.warn(s.Context, "device_gateway.xiaozhi.heartbeat_failed", s.ID, map[string]any{"error": err.Error()})
						_ = conn.Close()
						return
					}
				}
			}
		}
	}
}

func (s *Session) handleText(data []byte) {
	if s.protocol == sessionProtocolXiaozhi {
		s.handleXiaozhiText(data)
		return
	}
	if s.handlePhase6WakeAttention(data) {
		return
	}
	if s.handleDeviceObservationFrame(data) {
		return
	}
	hostMessage, ok, err := robot.DecodeHostMessage(data)
	if err != nil {
		_ = s.writeJSON(robot.ErrorFrame("400", "invalid external host message"))
		return
	}
	if ok {
		s.handleHostMessage(hostMessage)
		return
	}

	action, err := robot.DecodeAIUIAction(data)
	if err != nil {
		_ = s.writeJSON(robot.ErrorFrame("400", "invalid aiui action"))
		return
	}
	action.Transport = "control"
	switch action.Action {
	case "story_control":
		s.handleStoryControl(action)
	case "touch_attention":
		accepted, reason := s.acceptTouchAttentionReason(action)
		if accepted && reason != "duplicate_already_accepted" {
			s.wakePhase6QuietGate(0, "touch", false)
		}
		s.server.log(s.Context, "device_gateway.touch_attention", s.ID, map[string]any{"event_id": action.ID, "accepted": accepted, "reason": reason})
		_ = s.writeJSON(map[string]any{"action": "touch_attention_ack", "id": action.ID, "accepted": accepted, "reason": reason})
	case "start":
		s.handleStart(action)
	case "end":
		if s.debugVoiceBlocked() {
			return
		}
		s.agentStateMu.Lock()
		s.captureActive = false
		s.agentStateMu.Unlock()
		awaitingAudio := s.stopAgentAudio("GATEWAY_CAPTURE_STOPPED")
		if !awaitingAudio && !s.hasActiveAgentTurn() {
			s.finishOrRearmAgentAudio("device_end_without_turn")
		}
	case "cancel":
		conversationEnded := strings.EqualFold(strings.TrimSpace(action.ReasonCode), "CONVERSATION_ENDED")
		if s.debugVoiceBlocked() && !conversationEnded {
			return
		}
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "device_capture_cancel"})
		if conversationEnded {
			s.cancelPhase6Active("CONVERSATION_ENDED")
			s.endContinuousConversation("device_action", "")
			return
		}
		_ = s.stopAgentAudio("DEVICE_CANCELLED")
		continuous := s.currentInteractionContinuous()
		activeTurn, shouldCancelTurn := s.deviceCancelAgentTurnDisposition(continuous)
		if activeTurn && !shouldCancelTurn {
			ignoredReason := "active_turn_without_agent_output"
			if continuous {
				ignoredReason = "continuous_capture_cancel_during_active_turn"
			}
			s.server.log(s.Context, "device_gateway.agent_runtime.device_cancel_ignored", s.ID, map[string]any{
				"reason": ignoredReason,
			})
			return
		}
		if shouldCancelTurn {
			s.cancelPhase6Active("DEVICE_CANCELLED")
			s.cancelAgentTurn("DEVICE_CANCELLED")
		}
		// A bare device cancel ends the current physical capture, not the logical
		// Session. Preserve Control/Media and the follow-up Session, but do not
		// manufacture a new listening epoch: doing so turns a device-side terminal
		// into an endless "我在听" loop. Only a later explicit start/PCM capture may
		// reopen Capture; only CONVERSATION_ENDED may end the Session.
		if continuous {
			s.disarmFollowupIdle()
			s.agentStateMu.Lock()
			audioEpoch := s.audioEpoch
			if s.agentTurnID == "" {
				s.captureActive = false
				s.audioAwaiting = false
				s.audioStarted = false
			}
			s.agentStateMu.Unlock()
			s.server.log(s.Context, "device_gateway.agent_runtime.device_cancel_session_preserved", s.ID, map[string]any{
				"reason": "capture_terminal", "audio_epoch": audioEpoch,
				"session_preserved": true, "capture_rearmed": false,
			})
			return
		}
		cid, rid := s.currentInteractionIDs()
		_ = s.writeJSON(robot.FinishFrame(cid, rid))
	case "playback":
		// Optional speaker telemetry uses Control so media congestion cannot hide
		// it. It is observability/timing evidence only, never a business ACK.
		if action.DeliveryID != "" {
			s.handleRobotPlayback(action)
		} else {
			s.handleDevicePlaybackState(action)
		}
	case "mcp":
		s.handleMCP(action)
	default:
		_ = s.writeJSON(robot.ErrorFrame("400", "unsupported aiui action"))
	}
}

func (s *Session) handleStart(action robot.AIUIAction) {
	if !s.checkPartnerAuthorization() {
		return
	}
	// Serialize a fresh wake against canonical idle expiry and ASR admission.
	if s.server.config.Phase6Gateway.Cutover() {
		s.phase6AdmissionMu.Lock()
		defer s.phase6AdmissionMu.Unlock()
	}
	if s.debugVoiceBlocked() && action.Params.DataType == "audio" {
		return
	}
	if action.Params.DataType == "audio" && !s.ensureLogicalVoiceSessionActive("device_audio_start") {
		return
	}

	s.flushAcceptedAudioLog("capture_restarted")
	s.disarmAgentAudioIdle()
	s.disarmFollowupIdle()
	s.mu.Lock()
	freshAudioCapture := false
	if action.Params.DataType == "audio" {
		s.agentStateMu.Lock()
		freshAudioCapture = !s.captureActive && !s.audioAwaiting && !s.audioStarted
		s.agentStateMu.Unlock()
	}
	if action.CID != "" {
		s.currentCID = action.CID
	} else if s.currentCID == "" {
		s.currentCID = newID("cid")
	}
	if action.RID != "" {
		s.currentRID = action.RID
	} else if s.currentRID == "" {
		s.currentRID = newID("rid")
	}
	codec := audio.NormalizeCodec(action.Params.AUE)
	if codec == audio.CodecPCM16 && strings.EqualFold(action.Params.AUE, "") {
		codec = audio.CodecICO
	}
	s.currentCodec = codec
	deviceContinuous, deviceContinuousKnown, forceContinuous := s.applyStartInteractionModeLocked(action)
	continuous := s.interactionKnown && s.interactionContinuous
	preservedAgentTurn := action.Params.DataType == "audio" && continuous &&
		s.rotateContinuousAgentCapture()
	if !preservedAgentTurn {
		s.resetAgentTurnState()
	}
	if action.Params.DataType == "audio" {
		s.resetChatAudioCaptureLocked()
	}
	cid := s.currentCID
	rid := s.currentRID
	s.mu.Unlock()
	if freshAudioCapture && !preservedAgentTurn {
		s.resetPhase6QuietGate()
	}
	expiredFollowupCleared := action.Params.DataType == "audio" && freshAudioCapture && !preservedAgentTurn &&
		s.clearExpiredFollowupWindowForFreshCapture(time.Now())
	s.server.trace(s.Context, "device_gateway.aiui.start", s.ID, map[string]any{
		"idle_window_owner":                   s.idleWindowOwner(),
		"followup_idle_ms":                    s.followupIdleTimeout().Milliseconds(),
		"audio_codec":                         codec,
		"data_type":                           action.Params.DataType,
		"interaction_continuous":              continuous,
		"interaction_force_continuous":        forceContinuous,
		"interaction_device_continuous":       deviceContinuous,
		"interaction_device_continuous_known": deviceContinuousKnown,
		"agent_turn_preserved":                preservedAgentTurn,
		"fresh_audio_capture":                 freshAudioCapture,
		"expired_followup_cleared":            expiredFollowupCleared,
	})
	if action.Params.DataType == "audio" && !s.server.audio.Supports(codec) {
		s.server.warn(s.Context, "device_gateway.audio.start_unsupported", s.ID, map[string]any{
			"audio_codec": codec,
			"data_type":   action.Params.DataType,
		})
		_ = s.writeJSON(robot.ErrorFrame("415", audioUnsupportedMessage(codec)))
		return
	}
	_ = s.writeJSON(robot.StartedFrame(cid, rid, action.Tag))
	if action.Params.DataType == "audio" {
		// Capture intent is independent from Agent availability. If Agent starts
		// after the browser, the next PCM frame can lazily attach and open the
		// audio stream instead of leaving this continuous session stuck forever.
		s.clearFollowupConversationEndedFence()
		s.agentStateMu.Lock()
		s.captureActive = true
		s.audioAwaiting = true
		if !preservedAgentTurn || s.voiceConversationContextID == "" {
			s.voiceConversationContextID = fmt.Sprintf("voice:%s:%d", s.ID, time.Now().UnixNano())
			s.voiceConversationTurnCount = 0
		}
		s.agentStateMu.Unlock()
		// Start owns the no-first-frame case too: silence or a failed microphone
		// must not leave the server's listening projection alive indefinitely.
		s.armFollowupIdle(s.currentAudioEpoch(), "device_audio_start")
	}
}

func (s *Session) applyStartInteractionModeLocked(action robot.AIUIAction) (bool, bool, bool) {
	deviceContinuous, deviceKnown := aiuiStartContinuous(action)
	forceContinuous := s.server != nil && s.server.config.ForceContinuousInteraction
	if deviceKnown && !forceContinuous && !s.interactionRuntimeConfigured {
		s.interactionKnown = true
		s.interactionContinuous = deviceContinuous
		if deviceContinuous {
			s.interactionMode = "full_duplex"
			s.playbackBargeInEnabled = true
		} else {
			s.interactionMode = "simplex"
			s.playbackBargeInEnabled = false
		}
	}
	if forceContinuous && !s.interactionRuntimeConfigured {
		s.interactionKnown = true
		s.interactionContinuous = true
		s.interactionMode = "full_duplex"
		s.playbackBargeInEnabled = true
	}
	// Existing AIUI firmware delegates full-duplex inactivity through this
	// seconds-valued field. An authoritative runtime setting (including zero)
	// must always take precedence. Reject malformed/unbounded device values.
	if !s.interactionRuntimeConfigured && s.interactionContinuous {
		if seconds, err := strconv.Atoi(robot.StringFromAny(action.Params.Raw["fullduplex_timeout"])); err == nil && seconds > 0 && seconds <= 86400 {
			s.followupIdleSeconds = seconds
		}
	}
	return deviceContinuous, deviceKnown, forceContinuous
}

func (s *Session) handleBinary(data []byte) {
	if s.debugVoiceBlocked() {
		return
	}
	if s.protocol == sessionProtocolXiaozhi {
		s.handleXiaozhiBinary(data)
		return
	}
	codec, pcm, ok := s.decodeBinaryAudio(data)
	if !ok {
		return
	}
	s.handlePCM(codec, len(data), pcm)
}

func (s *Session) decodeBinaryAudio(data []byte) (string, []byte, bool) {
	s.server.audioFramesSeen.Add(1)
	s.mu.Lock()
	codec := s.currentCodec
	s.mu.Unlock()
	pcm, err := s.server.audio.Decode(codec, data)
	if err != nil {
		if errors.Is(err, audio.ErrICODecoderUnavailable) || errors.Is(err, audio.ErrUnsupportedCodec) {
			s.server.unsupportedAudioFrames.Add(1)
			s.server.warn(s.Context, "device_gateway.audio.unsupported", s.ID, map[string]any{"audio_codec": codec, "audio_bytes": len(data)})
			_ = s.writeJSON(robot.ErrorFrame("415", audioUnsupportedMessage(codec)))
			return "", nil, false
		}
		_ = s.writeJSON(robot.ErrorFrame("400", "invalid audio frame"))
		return "", nil, false
	}
	return codec, pcm, true
}

func (s *Session) handlePCM(codec string, wireBytes int, pcm []byte) {
	s.debugInputMu.RLock()
	defer s.debugInputMu.RUnlock()
	if s.debugVoiceBlocked() {
		return
	}
	if s.routeOwnerAudioEnrollmentPCM(pcm) {
		return
	}
	s.phase6PCMMu.Lock()
	defer s.phase6PCMMu.Unlock()
	pcm = s.routePhase6QuietPCM(pcm)
	if len(pcm) == 0 {
		return
	}
	for len(pcm) > 0 {
		n := min(len(pcm), 2560)
		s.observePCM(codec, wireBytes, pcm[:n])
		s.forwardPCMToAgent(codec, pcm[:n])
		pcm = pcm[n:]
	}
}

func (s *Session) observePCM(codec string, wireBytes int, pcm []byte) {
	if s.debugVoiceBlocked() {
		return
	}
	if s.quietKWSActive() {
		s.enqueueAudioVAD(pcm, false)
		s.recordAcceptedAudio(codec, wireBytes, pcm, false)
		return
	}

	playbackGuard := s.suppressingPlaybackAudio()
	usesEasyTurnV2 := s.easyTurnV2PlaybackInterruptEnabled()
	if usesEasyTurnV2 {
		s.enqueueEasyTurnV2PCM(pcm)
	}
	// Audio VAD remains the ordinary human-speech admission sidecar. In
	// Easy-Turn mode it deliberately does not open a playback-specific window,
	// so no VAD callback can stop TTS.
	if s.humanSpeechGateEnabled || (playbackGuard && !usesEasyTurnV2) {
		s.enqueueAudioVAD(pcm, playbackGuard && !usesEasyTurnV2)
	}
	s.recordAcceptedAudio(codec, wireBytes, pcm, playbackGuard)
	s.appendChatAudioPCM(pcm)
}

// forwardPCMToAgent preserves the historical continuous-ASR contract. The
// optional VAD sidecar never blocks ordinary microphone PCM, sentence-end
// audio, or a follow-up utterance. Its result gates only transcript delivery
// to Agent; ASR keeps receiving the original continuous stream.
func (s *Session) forwardPCMToAgent(codec string, pcm []byte) {
	if s.debugVoiceBlocked() {
		return
	}
	if len(pcm) == 0 {
		return
	}
	if s.server != nil && s.server.config.Phase6Gateway.Enabled() {
		_ = s.forwardPCMToPhase6SpeechIdentity(codec, pcm)
		if s.server.config.Phase6Gateway.Cutover() {
			return
		}
	}
	if runtime := s.ensureVoiceAgentSession(); runtime != nil {
		s.agentStateMu.Lock()
		awaiting, started, audioEpoch := s.audioAwaiting, s.audioStarted, s.audioEpoch
		s.agentStateMu.Unlock()
		if !awaiting {
			return
		}
		// Raw microphone packets can contain continuous silence, so they must not
		// refresh the sliding window here. Stable VAD/ASR speech refreshes it in
		// the observation path; absent a configured window this stream still owns
		// the legacy timer lifecycle.
		if _, absoluteDeadline := s.followupGateDeadline(); !absoluteDeadline {
			s.disarmFollowupIdle()
		}
		if !started {
			if err := s.startAgentAudioStream(runtime, audioEpoch, codec, len(pcm)); err != nil {
				s.agentSendFailed("audio_start", err)
				return
			}
		}
		if err := runtime.SendAudio(s.Context, pcm); err != nil {
			if errors.Is(err, agentbridge.ErrAudioStreamUnavailable) {
				s.agentStateMu.Lock()
				active := s.audioAwaiting && s.audioStarted
				s.agentStateMu.Unlock()
				if !active {
					s.server.log(s.Context, "device_gateway.audio.trailing_frame_dropped", s.ID, map[string]any{"audio_epoch": audioEpoch})
					return
				}
				if s.retryContinuousAgentAudioStream(runtime, codec, len(pcm), pcm) {
					return
				}
			}
			s.agentSendFailed("audio_frame", err)
			return
		}
		s.armAgentAudioIdle(audioEpoch)
	}
}

// startAgentAudioStream starts a fresh Agent/Speech Identity audio stream for
// the current capture epoch. Keeping the state transition here makes a normal
// first frame and a recovered stream follow exactly the same path.
func (s *Session) startAgentAudioStream(runtime agentbridge.VoiceSession, audioEpoch int64, inputCodec string, pcmBytes int) error {
	if runtime == nil {
		return agentbridge.ErrAudioStreamUnavailable
	}
	s.agentStateMu.Lock()
	if !s.audioAwaiting || s.audioEpoch != audioEpoch {
		s.agentStateMu.Unlock()
		return agentbridge.ErrAudioStreamUnavailable
	}
	s.audioStarted = true
	s.agentStateMu.Unlock()

	s.noteChatAudioStreamStart(pcmBytes)
	if err := runtime.StartAudio(s.Context, audioEpoch); err != nil {
		s.agentStateMu.Lock()
		if s.audioEpoch == audioEpoch {
			s.audioStarted = false
		}
		s.agentStateMu.Unlock()
		return err
	}
	s.server.trace(s.Context, "device_gateway.agent_audio.stream_started", s.ID, map[string]any{
		"audio_epoch":       audioEpoch,
		"audio_input_codec": inputCodec,
		"audio_codec":       audio.CodecPCM16,
	})
	return nil
}

// prepareRetryableContinuousAudioRecovery retires a failed upstream ASR
// stream without ending the browser's continuous capture. A new epoch fences
// late events from the failed stream and lets Speech Identity create a fresh
// realtime connection on the next PCM frame.
func (s *Session) prepareRetryableContinuousAudioRecovery() (int64, bool) {
	if !s.currentInteractionContinuous() {
		return 0, false
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if !s.captureActive || !s.audioAwaiting {
		return 0, false
	}
	if s.audioStarted {
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_retry"})
		s.audioEpoch++
		s.agentRevision = 0
		s.audioStarted = false
	}
	return s.audioEpoch, true
}

// retryContinuousAgentAudioStream retries one failed frame on a newly opened
// stream. It covers a transport EOF that arrives without an ErrorStatus; the
// normal ErrorStatus path merely arms this same recovery for the next frame.
func (s *Session) retryContinuousAgentAudioStream(runtime agentbridge.VoiceSession, inputCodec string, pcmBytes int, pcm []byte) bool {
	audioEpoch, recoverable := s.prepareRetryableContinuousAudioRecovery()
	if !recoverable {
		return false
	}
	if err := s.startAgentAudioStream(runtime, audioEpoch, inputCodec, pcmBytes); err != nil {
		s.server.warn(s.Context, "device_gateway.agent_audio.recovery_start_failed", s.ID, map[string]any{
			"audio_epoch": audioEpoch,
			"error":       err.Error(),
		})
		return false
	}
	if err := runtime.SendAudio(s.Context, pcm); err != nil {
		s.server.warn(s.Context, "device_gateway.agent_audio.recovery_send_failed", s.ID, map[string]any{
			"audio_epoch": audioEpoch,
			"error":       err.Error(),
		})
		return false
	}
	s.armAgentAudioIdle(audioEpoch)
	s.server.log(s.Context, "device_gateway.agent_audio.recovered", s.ID, map[string]any{
		"audio_epoch": audioEpoch,
	})
	return true
}

func audioUnsupportedMessage(codec string) string {
	codec = audio.NormalizeCodec(codec)
	if codec == audio.CodecICO {
		return "audio codec unsupported: ico_decode is not configured"
	}
	return "audio codec unsupported: " + codec
}

func (s *Session) handleHostMessage(message robot.HostMessage) {
	now := time.Now().UTC()
	switch message.Type {
	case "event":
		event := robot.BuildEventRecord(message.Data, now)
		s.server.eventsSeen.Add(1)
		s.server.twins.ApplyEvent(s.TenantID, s.DeviceID, event, now)
		s.server.broadcastDevConsoleDeviceEvent(s, event)
		s.server.log(s.Context, "device_gateway.robot.event", s.ID, map[string]any{"event_type": message.Data.Type})
		if message.Data.Type == "EVENT_IAT_UPDATE_TEXT" && s.voiceAgentSession() == nil {
			s.forwardAgentTranscript(event)
		}
	case "status":
		reported := robot.BuildStatusReported(message.Data)
		s.server.statusSeen.Add(1)
		if record, applied := s.server.twins.ApplyStatus(s.TenantID, s.DeviceID, reported, now); applied {
			s.server.broadcastDevConsoleDeviceState(s, record.ReportedStatus)
		}
		s.server.log(s.Context, "device_gateway.robot.status", s.ID, map[string]any{"status_type": message.Data.Type})
	case "ping":
		_ = s.writeJSON(map[string]any{
			"type": "pong",
			"data": map[string]any{
				"nonce":      pickNonce(message.Data),
				"product_id": s.ProductID,
				"device_id":  s.DeviceID,
			},
		})
	case "pong":
		s.server.log(s.Context, "device_gateway.robot.pong", s.ID, nil)
	case "operation":
		s.handleOperation(message)
	}
}

func (s *Session) handleOperation(message robot.HostMessage) {
	now := time.Now().UTC()
	event := robot.EventRecord{
		ReceivedAt:    now,
		RawType:       message.Data.Type,
		RawPayload:    robot.StripIdentityFields(map[string]any{"detail": message.Data.Detail, "details": message.Data.Details}),
		TypedPayload:  robot.StripIdentityFields(map[string]any{"operation_type": message.Data.Type}),
		MessageFamily: "operation",
	}
	s.server.eventsSeen.Add(1)
	s.server.twins.ApplyEvent(s.TenantID, s.DeviceID, event, now)
	s.server.broadcastDevConsoleDeviceEvent(s, event)
	s.server.log(s.Context, "device_gateway.robot.operation", s.ID, map[string]any{"event_type": message.Data.Type})
	if message.Data.Type == "TAKE_PHOTO" {
		_ = s.writeJSON(map[string]any{
			"type": "operation",
			"data": map[string]any{
				"type": "TAKE_PHOTO_RESP",
				"details": map[string]any{
					"nonce": pickNonce(message.Data),
					"error": "external_host_not_configured",
				},
			},
		})
	}
}

func (s *Session) handleMCP(action robot.AIUIAction) {
	if strings.EqualFold(strings.TrimSpace(action.Method), interactiveTaskMCPMethod) {
		s.handleInteractiveTaskMCPRequest(action.ID, action.Params.Raw)
		return
	}
	mcpID := firstNonEmpty(action.ID, robot.StringFromAny(action.Data["id"]))
	pending, ok := s.takePendingMCP(mcpID)
	if !ok {
		s.server.warn(s.Context, "device_gateway.mcp.unmatched_response", s.ID, map[string]any{"command_id": mcpID})
		return
	}
	now := time.Now().UTC()
	if action.Error != nil {
		result := map[string]any{
			"method": action.Method,
			"tool":   action.Error.Tool,
		}
		updated, _ := s.server.commands.AckFailed(s.TenantID, pending.commandID, mcpErrorCode(action.Error.Code), action.Error.Message, result, now)
		pending.complete(updated)
		s.server.warn(s.Context, "device_gateway.command.ack_failed", s.ID, map[string]any{
			"command_id": pending.commandID, "method": action.Method,
			"tool_name": action.Error.Tool, "error_code": mcpErrorCode(action.Error.Code),
		})
		return
	}
	result := map[string]any{
		"method": firstNonEmpty(action.Method, robot.StringFromAny(action.Data["method"])),
		"mcp":    action.Result,
	}
	if result["method"] == "" {
		result["method"] = "tools/call"
	}
	record, _ := s.server.commands.Get(s.TenantID, pending.commandID)
	if record.Method == "tools/call" {
		if message, failed := mcpToolFailureMessage(action.Result); failed {
			updated, _ := s.server.commands.AckFailed(s.TenantID, pending.commandID, "MCP_TOOL_ERROR", message, result, now)
			pending.complete(updated)
			s.server.warn(s.Context, "device_gateway.command.ack_failed", s.ID, map[string]any{
				"command_id": pending.commandID, "method": record.Method,
				"tool_name": robot.StringFromAny(record.Params["name"]), "error_code": "MCP_TOOL_ERROR",
			})
			return
		}
	}
	if robot.StringFromAny(record.Params["name"]) == deviceResponseFeedbackToolName {
		if reason := ignoredFeedbackReason(action.Result); reason != "" {
			updated, _ := s.server.commands.AckFailed(s.TenantID, pending.commandID, "DEVICE_FEEDBACK_IGNORED", reason, result, now)
			pending.complete(updated)
			s.server.warn(s.Context, "device_gateway.command.ack_failed", s.ID, map[string]any{
				"command_id": pending.commandID, "tool_name": deviceResponseFeedbackToolName,
				"error_code": "DEVICE_FEEDBACK_IGNORED", "reason": reason,
			})
			return
		}
	}
	updated, acknowledged := s.server.commands.AckSuccess(s.TenantID, pending.commandID, result, now)
	if acknowledged {
		s.server.projectMCPDeviceState(s, updated, now)
	}
	pending.complete(updated)
	s.server.log(s.Context, "device_gateway.command.ack_success", s.ID, map[string]any{
		"command_id": pending.commandID, "method": result["method"],
		"tool_name": robot.StringFromAny(action.Result["tool"]),
	})
}

func (s *Session) writeJSON(value any) error {
	_, err := s.writeJSONOnCurrentControl(value)
	return err
}

func (s *Session) writeJSONAtControlEpoch(ctx context.Context, value any, expectedEpoch uint64) error {
	if ctx == nil {
		return ErrMCPInvalidRequest
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if s == nil || expectedEpoch == 0 {
		return ErrMCPStaleConnection
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.controlMu.RLock()
		conn := s.conn
		closing := s.controlClosing
		epoch := s.controlEpoch
		changed := s.controlChanged
		if !closing && epoch == expectedEpoch && conn != nil {
			if err := ctx.Err(); err != nil {
				s.controlMu.RUnlock()
				return err
			}
			writeErr := conn.WriteText(payload)
			s.controlMu.RUnlock()
			if writeErr == nil {
				return nil
			}
			return s.resolveControlWriteFailure(ctx, writeErr, expectedEpoch, changed)
		}
		s.controlMu.RUnlock()
		if closing || epoch != expectedEpoch || changed == nil {
			return ErrMCPStaleConnection
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// writeJSONOnCurrentControl waits through the bounded reconnect gap, then
// writes while holding the control-epoch read lease. The returned epoch owns
// the frame and can be used to fence every later frame in the same stream.
func (s *Session) writeJSONOnCurrentControl(value any) (uint64, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	if s == nil {
		return 0, errors.New("websocket connection is not available")
	}
	var sessionDone <-chan struct{}
	if s.Context != nil {
		sessionDone = s.Context.Done()
	}
	for {
		s.controlMu.RLock()
		conn := s.conn
		closing := s.controlClosing
		epoch := s.controlEpoch
		changed := s.controlChanged
		if conn != nil && !closing && epoch != 0 {
			err := conn.WriteText(payload)
			s.controlMu.RUnlock()
			return epoch, err
		}
		s.controlMu.RUnlock()
		if closing || epoch == 0 || changed == nil {
			return 0, errors.New("websocket connection is not available")
		}
		select {
		case <-changed:
		case <-sessionDone:
			return 0, s.Context.Err()
		}
	}
}

func (s *Session) writeBinaryAtControlEpoch(payload []byte, expectedEpoch uint64) error {
	if s == nil || expectedEpoch == 0 {
		return ErrMCPStaleConnection
	}
	var sessionDone <-chan struct{}
	if s.Context != nil {
		sessionDone = s.Context.Done()
	}
	for {
		s.controlMu.RLock()
		conn := s.conn
		closing := s.controlClosing
		epoch := s.controlEpoch
		changed := s.controlChanged
		if !closing && epoch == expectedEpoch && conn != nil {
			writeErr := conn.WriteBinary(payload)
			s.controlMu.RUnlock()
			if writeErr == nil {
				return nil
			}
			ctx := s.Context
			if ctx == nil {
				ctx = context.Background()
			}
			return s.resolveControlWriteFailure(ctx, writeErr, expectedEpoch, changed)
		}
		s.controlMu.RUnlock()
		if closing || epoch != expectedEpoch || changed == nil {
			return ErrMCPStaleConnection
		}
		select {
		case <-changed:
		case <-sessionDone:
			return s.Context.Err()
		}
	}
}

func (s *Session) resolveControlWriteFailure(
	ctx context.Context,
	writeErr error,
	expectedEpoch uint64,
	changed <-chan struct{},
) error {
	if writeErr == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	for changed != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return writeErr
		case <-changed:
			s.controlMu.RLock()
			closing := s.controlClosing
			epoch := s.controlEpoch
			conn := s.conn
			changed = s.controlChanged
			s.controlMu.RUnlock()
			if closing || epoch != expectedEpoch {
				return ErrMCPStaleConnection
			}
			if conn != nil {
				return writeErr
			}
		}
	}
	return writeErr
}

func (s *Session) writeJSONWithin(value any, timeout time.Duration) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	conn := s.controlConnection()
	if conn == nil {
		return errors.New("websocket connection is not available")
	}
	return conn.WriteTextWithin(payload, timeout)
}

func (s *Session) writeBinary(payload []byte) error {
	conn, err := s.waitForControlConnection()
	if err != nil {
		return err
	}
	return conn.WriteBinary(payload)
}

func (s *Session) mediaWebSocketRequired() bool {
	return s != nil && s.param.MediaWebSocket
}

func (s *Session) addPendingMCP(mcpID, commandID string) *mcpPending {
	pending := &mcpPending{commandID: commandID, done: make(chan command.Command, 1)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pendingMCP[mcpID] = pending
	return pending
}

func (s *Session) takePendingMCP(mcpID string) (*mcpPending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending, ok := s.pendingMCP[mcpID]
	if ok {
		delete(s.pendingMCP, mcpID)
	}
	return pending, ok
}

func (s *Session) cancelPendingMCP(mcpID string, expected *mcpPending) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending, ok := s.pendingMCP[mcpID]
	if !ok || pending != expected {
		return false
	}
	delete(s.pendingMCP, mcpID)
	return true
}

func pickNonce(data robot.HostData) any {
	if data.Detail != nil && data.Detail["nonce"] != nil {
		return data.Detail["nonce"]
	}
	if data.Details != nil && data.Details["nonce"] != nil {
		return data.Details["nonce"]
	}
	return nil
}

func mcpErrorCode(code int64) string {
	switch code {
	case 2:
		return "MCP_INVALID_PARAM"
	case 3:
		return "MCP_NOT_FOUND"
	case 4:
		return "MCP_TIMEOUT"
	case 5:
		return "MCP_BUSY"
	default:
		return "MCP_ERROR"
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func newID(prefix string) string {
	return fmt.Sprintf("%s_%d_%d", prefix, time.Now().UnixNano(), idSequence.Add(1))
}

var _ = command.StatusCreated

func (s *Session) ensureLogicalVoiceSessionActive(reason string) bool {
	if s == nil || s.coordinator == nil {
		return true
	}
	if s.coordinatorSnapshot().SessionState == voicecoord.SessionActive {
		return true
	}

	s.logicalSessionMu.Lock()
	defer s.logicalSessionMu.Unlock()
	snapshot := s.coordinatorSnapshot()
	if snapshot.SessionState == voicecoord.SessionActive {
		return true
	}
	if snapshot.SessionState == voicecoord.SessionInactive {
		return s.dispatchCoordinator(voicecoord.Event{
			Kind:              voicecoord.EventActivateSession,
			SessionGeneration: s.sessionGeneration.Load(),
			CoordinatorEpoch:  s.coordinatorEpoch,
			Reason:            strings.TrimSpace(reason),
		}).Accepted
	}
	if snapshot.SessionState != voicecoord.SessionEnded {
		return false
	}

	previousGeneration := s.sessionGeneration.Load()
	nextGeneration := sessionGenerationSequence.Add(1)
	s.sessionGeneration.Store(nextGeneration)
	reduction := s.dispatchCoordinator(voicecoord.Event{
		Kind:              voicecoord.EventActivateSession,
		SessionGeneration: nextGeneration,
		CoordinatorEpoch:  s.coordinatorEpoch,
		Reason:            strings.TrimSpace(reason),
	})
	if !reduction.Accepted {
		s.sessionGeneration.Store(previousGeneration)
		return false
	}
	s.cancelSentenceWhere(func(d *sentencePlaybackDeclaration) bool { return d.device.SessionGeneration != nextGeneration })
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.voice_session.reactivated", s.ID, map[string]any{"reason": reason, "previous_session_generation": previousGeneration, "session_generation": nextGeneration})
	}
	return true
}
