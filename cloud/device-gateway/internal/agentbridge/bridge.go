package agentbridge

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/structpb"
)

const workloadMetadataKey = "x-yxcj-workload-id"

// Agent Service treats RequestContext.DeadlineUnixMs on a turn command as the
// lifetime of the whole run, not merely the time allowed to send the command.
// Keep it aligned with Agent Service's default run policy so a slow first model
// response is not cancelled by the gateway's short command timeout.
const defaultRunDeadline = 3 * time.Minute

// Audio is a realtime stream. Waiting longer than the Gateway PCM handoff
// budget would block VAD/ASR fan-out and silently discard the user's speech.
const agentAudioWriteTimeout = 200 * time.Millisecond

type Config struct {
	Address         string
	WorkloadID      string
	ContractVersion string
	CommandTimeout  time.Duration
	// OpenAttempts applies only while creating a new session stream. Commands
	// are not replayed because a stream write may already have reached Agent
	// Service; their idempotency keys remain the server-side safety fence.
	OpenAttempts            int
	CircuitBreakerThreshold int
	CircuitBreakerCooldown  time.Duration
	TLSCAFile               string
	TLSCertificateFile      string
	TLSPrivateKeyFile       string
	TLSServerName           string
}

type Scope struct {
	ProductID                 string
	DeviceID                  string
	SessionID                 string
	TraceID                   string
	AgentID                   string
	DisableVoiceprint         bool
	AllowOwnerAudioEnrollment bool
}

type Turn struct {
	ClientTurnID string
	Text         string
	Attributes   map[string]string
}

type ToolRequest struct {
	ActionID             string
	CallID               string
	ToolName             string
	Arguments            map[string]any
	RunID                string
	TurnID               string
	ExecutionID          string
	Generation           uint64
	ExpectedStateVersion uint64
	Deadline             time.Time
	ExecutionDomain      agentv1.ExecutionDomain
	ApprovalRequired     bool
}

type ToolResult struct {
	Succeeded    bool
	Result       map[string]any
	ErrorCode    agentv1.ErrorCode
	ErrorMessage string
	ReasonCode   string
	Retryable    bool
}

type Callbacks struct {
	HandleTool  func(context.Context, ToolRequest) ToolResult
	HandleEvent func(*agentv1.AgentRuntimeEvent)
	HandleAudio func(*agentv1.AudioStreamEvent)
	HandleTTS   func(*agentv1.TtsAudioEvent)
	OnError     func(error)
}

type Runtime interface {
	Open(context.Context, Scope, Callbacks) (Session, error)
	Close() error
}

type Session interface {
	StartTurn(context.Context, Turn) error
	Close() error
}

// VoiceSession is implemented by the production stream and kept separate from
// Session so existing test/runtime adapters can continue to provide the
// simpler final-text contract.
type VoiceSession interface {
	Session
	StartVoiceTurn(context.Context, string, map[string]string) error
	InputRevision(context.Context, string, int64, uint64, string, bool, *agentv1.TranscriptEvidence) error
	GroupObservation(context.Context, *agentv1.GroupObservation) error
	StartAudio(context.Context, int64) error
	SendAudio(context.Context, []byte) error
	StopAudio(context.Context, string) error
	Cancel(context.Context, string, uint64, string) error
	Playback(context.Context, *agentv1.Playback) error
}

// ResponseDecisionVoiceSession is an optional extension so legacy adapters
// remain source-compatible while voice revisions can carry admission context.
type ResponseDecisionVoiceSession interface {
	InputRevisionWithResponseDecision(context.Context, string, int64, uint64, string, bool, *agentv1.TranscriptEvidence, *agentv1.ResponseDecisionContext) error
}

// RunResumeSession is implemented by streams that can take ownership of an
// admitted Run when only the legacy Session contract is available.
type RunResumeSession interface {
	Session
	ResumeRun(context.Context, string, string, uint64) error
}

// RecoverySession is the production extension used after a Run stream is
// replaced. It is optional so local/test adapters do not need to emulate the
// durable Agent event journal.
type RecoverySession interface {
	VoiceSession
	GetRun(context.Context, string) (*agentv1.RunSnapshot, error)
	Resume(context.Context, string, string, uint64) error
}

// SemanticEOUActivitySession is an optional extension used only while an
// already-submitted voice turn is held by semantic end-of-utterance logic.
// It deliberately carries no transcript revision.
type SemanticEOUActivitySession interface {
	VoiceSession
	SemanticEOUVoiceActivity(context.Context, string, int64, uint64) error
}

var (
	ErrAudioStreamUnavailable = errors.New("agent audio stream is unavailable")
	ErrRuntimeStreamClosed    = errors.New("agent runtime stream is closed")
)

type RecoveryError struct {
	Code       agentv1.ErrorCode
	ReasonCode string
}

func (e *RecoveryError) Error() string {
	if e == nil {
		return "agent runtime recovery failed"
	}
	return fmt.Sprintf("agent runtime recovery failed: %s (%s)", e.ReasonCode, e.Code.String())
}

type Client struct {
	config  Config
	conn    *grpc.ClientConn
	breaker circuitBreaker
	metrics runtimeMetrics
}

func New(config Config) (*Client, error) {
	return NewWithOptions(config)
}

// NewWithOptions exists for contract tests using bufconn. Production callers
// only need New; credentials always come from Config.
func NewWithOptions(config Config, options ...grpc.DialOption) (*Client, error) {
	if err := validateConfig(config); err != nil {
		return nil, err
	}
	config = normalizeResilience(config)
	creds, err := transportCredentials(config)
	if err != nil {
		return nil, err
	}
	options = append(options, grpc.WithTransportCredentials(creds))
	conn, err := grpc.NewClient(config.Address, options...)
	if err != nil {
		return nil, fmt.Errorf("create Agent Runtime gRPC client: %w", err)
	}
	return &Client{
		config: config, conn: conn,
		breaker: newCircuitBreaker(config.CircuitBreakerThreshold, config.CircuitBreakerCooldown),
	}, nil
}

func (c *Client) Open(parent context.Context, scope Scope, callbacks Callbacks) (Session, error) {
	if c == nil || c.conn == nil {
		return nil, errors.New("agent bridge is unavailable")
	}
	if err := validateScope(scope); err != nil {
		return nil, err
	}
	if callbacks.HandleTool == nil {
		return nil, errors.New("agent bridge tool callback is required")
	}
	if !c.breaker.allow(time.Now()) {
		c.metrics.circuitOpenRejections.Add(1)
		return nil, ErrCircuitOpen
	}
	var lastErr error
	for attempt := 1; attempt <= c.config.OpenAttempts; attempt++ {
		c.metrics.openAttempts.Add(1)
		session, err := c.openOnce(parent, scope, callbacks)
		if err == nil {
			c.breaker.success()
			c.metrics.openSuccesses.Add(1)
			return session, nil
		}
		lastErr = err
		c.metrics.openFailures.Add(1)
		c.breaker.failure(time.Now())
		if attempt == c.config.OpenAttempts || !retryableOpenError(err) {
			break
		}
		c.metrics.openRetries.Add(1)
		if err := waitForRetry(parent, retryDelay(attempt)); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("open Agent Runtime stream after %d attempt(s): %w", c.config.OpenAttempts, lastErr)
}

func (c *Client) openOnce(parent context.Context, scope Scope, callbacks Callbacks) (Session, error) {
	ctx, cancel := context.WithCancel(parent)
	ctx = metadata.AppendToOutgoingContext(ctx, workloadMetadataKey, c.config.WorkloadID)
	data := agentv1.NewAgentRuntimeDataPlaneClient(c.conn)
	stream, err := data.Run(ctx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("open Agent Runtime stream: %w", err)
	}
	session := &streamSession{
		config: c.config, scope: scope, callbacks: callbacks, data: data,
		control: agentv1.NewConversationControlClient(c.conn), stream: stream,
		context: ctx, cancel: cancel, metrics: &c.metrics,
	}
	if err := session.openTTS(); err != nil {
		_ = session.Close()
		return nil, err
	}
	session.wait.Add(1)
	go session.receive()
	return session, nil
}

// Metrics returns a consistent point-in-time snapshot for the /metrics
// endpoint. It intentionally has no labels, avoiding unbounded session or
// device cardinality.
func (c *Client) Metrics() MetricsSnapshot {
	if c == nil {
		return MetricsSnapshot{}
	}
	now := time.Now()
	return MetricsSnapshot{
		OpenAttempts: c.metrics.openAttempts.Load(), OpenSuccesses: c.metrics.openSuccesses.Load(),
		OpenFailures: c.metrics.openFailures.Load(), OpenRetries: c.metrics.openRetries.Load(),
		CircuitOpenRejections: c.metrics.circuitOpenRejections.Load(), StreamFailures: c.metrics.streamFailures.Load(),
		CommandFailures: c.metrics.commandFailures.Load(), CircuitOpen: c.breaker.open(now),
	}
}

func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

type streamSession struct {
	config    Config
	scope     Scope
	callbacks Callbacks
	data      agentv1.AgentRuntimeDataPlaneClient
	control   agentv1.ConversationControlClient
	stream    agentv1.AgentRuntimeDataPlane_RunClient
	tts       agentv1.AgentRuntimeDataPlane_StreamTtsAudioClient
	context   context.Context
	cancel    context.CancelFunc
	metrics   *runtimeMetrics

	sequence atomic.Uint64
	sendMu   sync.Mutex
	resumeMu sync.Mutex
	resume   map[string]chan error
	audioMu  sync.Mutex
	audio    *audioStream
	closed   atomic.Bool
	wait     sync.WaitGroup
}

type audioStream struct {
	id         string
	stream     agentv1.AgentRuntimeDataPlane_StreamAudioClient
	context    context.Context
	cancel     context.CancelFunc
	sequence   uint64
	frames     uint64
	superseded atomic.Bool
}

func (s *streamSession) StartTurn(ctx context.Context, turn Turn) error {
	if strings.TrimSpace(turn.ClientTurnID) == "" || strings.TrimSpace(turn.Text) == "" {
		return errors.New("agent turn ID and text are required")
	}
	attributes := make(map[string]string, len(turn.Attributes)+4)
	for key, value := range turn.Attributes {
		attributes[key] = value
	}
	attributes["gateway_product_id"] = s.scope.ProductID
	attributes["gateway_device_id"] = s.scope.DeviceID
	attributes["gateway_session_id"] = s.scope.SessionID
	return s.sendRunCommand(ctx, "start_turn:"+turn.ClientTurnID, &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_StartTurn{StartTurn: &agentv1.StartTurn{
			ClientTurnId: turn.ClientTurnID, AgentId: s.scope.AgentID,
			Channel: "device_gateway", InputIsFinal: true, Attributes: attributes,
			Content: []*agentv1.ContentPart{{Value: &agentv1.ContentPart_Text{Text: turn.Text}}},
		}},
	})
}

func (s *streamSession) StartVoiceTurn(ctx context.Context, clientTurnID string, provided map[string]string) error {
	clientTurnID = strings.TrimSpace(clientTurnID)
	if clientTurnID == "" {
		return errors.New("agent client turn ID is required")
	}
	attributes := make(map[string]string, len(provided)+3)
	for key, value := range provided {
		attributes[key] = value
	}
	attributes["gateway_product_id"] = s.scope.ProductID
	attributes["gateway_device_id"] = s.scope.DeviceID
	attributes["gateway_session_id"] = s.scope.SessionID
	return s.sendRunCommand(ctx, "start_turn:"+clientTurnID, &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_StartTurn{StartTurn: &agentv1.StartTurn{
			ClientTurnId: clientTurnID, AgentId: s.scope.AgentID, Channel: "robot-aiui",
			Modality: agentv1.InputModality_INPUT_VOICE, InputIsFinal: false,
			Attributes: attributes,
		}},
	})
}

func (s *streamSession) InputRevision(ctx context.Context, clientTurnID string, audioEpoch int64, revision uint64, text string, isFinal bool, evidence *agentv1.TranscriptEvidence) error {
	return s.InputRevisionWithResponseDecision(ctx, clientTurnID, audioEpoch, revision, text, isFinal, evidence, nil)
}

func (s *streamSession) InputRevisionWithResponseDecision(ctx context.Context, clientTurnID string, audioEpoch int64, revision uint64, text string, isFinal bool, evidence *agentv1.TranscriptEvidence, responseDecision *agentv1.ResponseDecisionContext) error {
	clientTurnID, text = strings.TrimSpace(clientTurnID), strings.TrimSpace(text)
	if clientTurnID == "" || text == "" || audioEpoch <= 0 || revision == 0 {
		return errors.New("agent input revision is incomplete")
	}
	hash := sha256.Sum256([]byte(text))
	if evidence == nil {
		evidence = &agentv1.TranscriptEvidence{Source: "robot-aiui", UtteranceId: clientTurnID, EndOfUtterance: isFinal}
	}
	return s.sendRunCommand(ctx, fmt.Sprintf("input_revision:%s:%d", clientTurnID, revision), &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_InputRevision{InputRevision: &agentv1.InputRevision{
			ClientTurnId: clientTurnID, AudioEpoch: audioEpoch, Revision: revision, Text: text,
			ContentSha256: hex.EncodeToString(hash[:]), IsFinal: isFinal, Evidence: evidence, ResponseDecision: responseDecision,
		}},
	})
}

func (s *streamSession) SemanticEOUVoiceActivity(ctx context.Context, clientTurnID string, audioEpoch int64, revision uint64) error {
	clientTurnID = strings.TrimSpace(clientTurnID)
	if clientTurnID == "" || audioEpoch <= 0 || revision == 0 {
		return errors.New("semantic EOU voice activity is incomplete")
	}
	return s.sendRunCommand(ctx, fmt.Sprintf("semantic_eou_activity:%s:%d", clientTurnID, revision), &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_InputRevision{InputRevision: &agentv1.InputRevision{
			ClientTurnId:  clientTurnID,
			AudioEpoch:    audioEpoch,
			Revision:      revision,
			VoiceActivity: true,
		}},
	})
}

func (s *streamSession) GroupObservation(ctx context.Context, observation *agentv1.GroupObservation) error {
	if observation == nil || strings.TrimSpace(observation.GetObservationId()) == "" ||
		strings.TrimSpace(observation.GetText()) == "" || observation.GetAudioEpoch() <= 0 || observation.GetRevision() == 0 {
		return errors.New("agent group observation is incomplete")
	}
	return s.sendRunCommand(ctx, fmt.Sprintf("group_observation:%s:%d", observation.GetObservationId(), observation.GetRevision()), &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_GroupObservation{GroupObservation: observation},
	})
}

func (s *streamSession) StartAudio(ctx context.Context, audioEpoch int64) error {
	if s.closed.Load() || audioEpoch <= 0 {
		return ErrAudioStreamUnavailable
	}
	s.audioMu.Lock()
	defer s.audioMu.Unlock()
	if s.audio != nil {
		s.audio.superseded.Store(true)
		if err := s.stopAudioLocked(ctx, "GATEWAY_REPLACED_BY_NEW_CAPTURE"); err != nil {
			return fmt.Errorf("replace active Agent audio stream: %w", err)
		}
	}
	audioContext, audioCancel := context.WithCancel(s.context)
	stream, err := s.data.StreamAudio(audioContext)
	if err != nil {
		audioCancel()
		return fmt.Errorf("open Agent audio stream: %w", err)
	}
	audio := &audioStream{id: newRequestID(), stream: stream, context: audioContext, cancel: audioCancel, sequence: 1}
	if err := s.sendAudioCommand(ctx, audio, &agentv1.AudioStreamCommand{
		Context: s.audioContext("audio_start:" + audio.id), StreamSeq: audio.sequence,
		Body: &agentv1.AudioStreamCommand_Start{Start: &agentv1.StartAudioStream{
			StreamId: audio.id, AudioEpoch: audioEpoch, Encoding: "PCM_S16LE", SampleRateHz: 16000, ChannelCount: 1,
			DisableVoiceprint: s.scope.DisableVoiceprint, AllowOwnerAudioEnrollment: s.scope.AllowOwnerAudioEnrollment,
		}},
	}); err != nil {
		audioCancel()
		_ = stream.CloseSend()
		return fmt.Errorf("send Agent audio start: %w", err)
	}
	s.audio = audio
	s.wait.Add(1)
	go s.receiveAudio(audio)
	return nil
}

func (s *streamSession) SendAudio(ctx context.Context, pcm []byte) error {
	if len(pcm) == 0 || len(pcm) > 64<<10 || len(pcm)%2 != 0 {
		return errors.New("invalid PCM16 audio frame")
	}
	s.audioMu.Lock()
	defer s.audioMu.Unlock()
	if s.closed.Load() || s.audio == nil {
		return ErrAudioStreamUnavailable
	}
	s.audio.sequence++
	s.audio.frames++
	audio := s.audio
	if err := s.sendAudioCommand(ctx, audio, &agentv1.AudioStreamCommand{
		Context: s.audioContext(fmt.Sprintf("audio_frame:%s:%d", audio.id, audio.frames)), StreamSeq: audio.sequence,
		Body: &agentv1.AudioStreamCommand_Audio{Audio: &agentv1.AudioFrame{StreamId: audio.id, FrameSeq: audio.frames, Pcm: append([]byte(nil), pcm...)}},
	}); err != nil {
		if s.audio == audio {
			s.audio = nil
		}
		audio.superseded.Store(true)
		audio.cancel()
		return fmt.Errorf("%w: send Agent audio frame: %v", ErrAudioStreamUnavailable, err)
	}
	return nil
}

func (s *streamSession) StopAudio(ctx context.Context, reason string) error {
	s.audioMu.Lock()
	defer s.audioMu.Unlock()
	return s.stopAudioLocked(ctx, reason)
}

func (s *streamSession) stopAudioLocked(ctx context.Context, reason string) error {
	if s.audio == nil {
		return nil
	}
	audio := s.audio
	s.audio = nil
	reasonCode := safeMessage(reason, "GATEWAY_CAPTURE_STOPPED")
	if suppressAudioEventsAfterStop(reasonCode) {
		audio.superseded.Store(true)
	}
	audio.sequence++
	if err := s.sendAudioCommand(ctx, audio, &agentv1.AudioStreamCommand{
		Context: s.audioContext("audio_stop:" + audio.id), StreamSeq: audio.sequence,
		Body: &agentv1.AudioStreamCommand_Stop{Stop: &agentv1.StopAudioStream{StreamId: audio.id, ReasonCode: reasonCode}},
	}); err != nil {
		audio.superseded.Store(true)
		audio.cancel()
		return fmt.Errorf("send Agent audio stop: %w", err)
	}
	return audio.stream.CloseSend()
}

func (s *streamSession) sendAudioCommand(ctx context.Context, audio *audioStream, command *agentv1.AudioStreamCommand) error {
	if audio == nil || audio.stream == nil || command == nil {
		return ErrAudioStreamUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result := make(chan error, 1)
	go func() {
		result <- audio.stream.Send(command)
	}()
	timer := time.NewTimer(agentAudioWriteTimeout)
	defer timer.Stop()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		audio.cancel()
		return ctx.Err()
	case <-audio.context.Done():
		return audio.context.Err()
	case <-timer.C:
		audio.cancel()
		return fmt.Errorf("Agent audio write timed out after %s", agentAudioWriteTimeout)
	}
}

func suppressAudioEventsAfterStop(reasonCode string) bool {
	switch strings.TrimSpace(reasonCode) {
	case "GATEWAY_UTTERANCE_COMMITTED", "DEVICE_CANCELLED":
		return true
	default:
		return false
	}
}

func (s *streamSession) Cancel(ctx context.Context, runID string, generation uint64, reason string) error {
	if strings.TrimSpace(runID) == "" || generation == 0 {
		return errors.New("agent cancel fence is incomplete")
	}
	return s.send(ctx, fmt.Sprintf("cancel:%s:%d", runID, generation), &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_Cancel{Cancel: &agentv1.Cancel{
			RunId: runID, Scope: agentv1.CancelScope_CANCEL_CURRENT_TURN,
			ReasonCode: strings.TrimSpace(reason), ExpectedGeneration: generation,
		}},
	})
}

func (s *streamSession) ResumeRun(ctx context.Context, runID, checkpointID string, generation uint64) error {
	runID, checkpointID = strings.TrimSpace(runID), strings.TrimSpace(checkpointID)
	if runID == "" || generation == 0 {
		return errors.New("agent resume fence is incomplete")
	}
	return s.sendRunCommand(ctx, fmt.Sprintf("resume:%s:%d:%s", runID, generation, checkpointID), &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_Resume{Resume: &agentv1.Resume{
			RunId: runID, CheckpointId: checkpointID, ExpectedGeneration: generation,
		}},
	})
}

func (s *streamSession) Playback(ctx context.Context, value *agentv1.Playback) error {
	if value == nil || value.GetDeliveryId() == "" {
		return errors.New("agent playback feedback is incomplete")
	}
	return s.send(ctx, fmt.Sprintf("playback:%s:%d", value.GetDeliveryId(), value.GetDeliverySeq()), &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_Playback{Playback: value},
	})
}

func (s *streamSession) GetRun(ctx context.Context, runID string) (*agentv1.RunSnapshot, error) {
	runID = strings.TrimSpace(runID)
	if s == nil || s.control == nil || runID == "" {
		return nil, errors.New("agent recovery run ID is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = metadata.AppendToOutgoingContext(ctx, workloadMetadataKey, s.config.WorkloadID)
	requestContext := s.requestContext("get_run:"+runID, deadlineFor(ctx, s.config.CommandTimeout))
	requestContext.RunId = runID
	response, err := s.control.GetRun(ctx, &agentv1.GetRunRequest{Context: requestContext, RunId: runID})
	if err != nil {
		return nil, fmt.Errorf("query Agent run: %w", err)
	}
	if failure := response.GetError(); failure != nil && failure.GetCode() != agentv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		return nil, &RecoveryError{Code: failure.GetCode(), ReasonCode: failure.GetReasonCode()}
	}
	if response.GetRun() == nil {
		return nil, errors.New("query Agent run returned no snapshot")
	}
	return response.GetRun(), nil
}

func (s *streamSession) Resume(ctx context.Context, runID, lastEventID string, generation uint64) error {
	runID = strings.TrimSpace(runID)
	lastEventID = strings.TrimSpace(lastEventID)
	if runID == "" || generation == 0 {
		return errors.New("agent resume fence is incomplete")
	}
	idempotencyKey := fmt.Sprintf("resume:%s:%d:%s", runID, generation, lastEventID)
	result := make(chan error, 1)
	s.resumeMu.Lock()
	if s.resume == nil {
		s.resume = make(map[string]chan error)
	}
	if _, exists := s.resume[idempotencyKey]; exists {
		s.resumeMu.Unlock()
		return errors.New("agent resume is already pending")
	}
	s.resume[idempotencyKey] = result
	s.resumeMu.Unlock()
	defer func() {
		s.resumeMu.Lock()
		delete(s.resume, idempotencyKey)
		s.resumeMu.Unlock()
	}()
	if err := s.sendRunCommand(ctx, idempotencyKey, &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_Resume{Resume: &agentv1.Resume{
			RunId: runID, CheckpointId: lastEventID, ExpectedGeneration: generation,
		}},
	}); err != nil {
		return err
	}
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.context.Done():
		return ErrRuntimeStreamClosed
	}
}

func (s *streamSession) openTTS() error {
	stream, err := s.data.StreamTtsAudio(s.context, &agentv1.TtsAudioSubscription{
		Context: s.requestContext("tts_subscription", deadlineFor(s.context, s.config.CommandTimeout)), GatewaySeq: 1,
	})
	if err != nil {
		return fmt.Errorf("open Agent TTS stream: %w", err)
	}
	ready := make(chan error, 1)
	s.tts = stream
	s.wait.Add(1)
	go s.receiveTTS(stream, ready)
	timer := time.NewTimer(s.config.CommandTimeout)
	defer timer.Stop()
	select {
	case err := <-ready:
		return err
	case <-timer.C:
		return fmt.Errorf("wait for Agent TTS readiness: %w", context.DeadlineExceeded)
	case <-s.context.Done():
		return s.context.Err()
	}
}

func (s *streamSession) receiveTTS(stream agentv1.AgentRuntimeDataPlane_StreamTtsAudioClient, ready chan<- error) {
	defer s.wait.Done()
	announced := false
	for {
		event, err := stream.Recv()
		if err != nil {
			if !announced {
				ready <- fmt.Errorf("receive Agent TTS readiness: %w", err)
			}
			if !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) && !s.closed.Load() {
				s.report(fmt.Errorf("Agent TTS stream: %w", err))
			}
			return
		}
		if event.GetReady() != nil && !announced {
			announced = true
			ready <- nil
		}
		s.logTTSEvent(event)
		if s.callbacks.HandleTTS != nil {
			s.callbacks.HandleTTS(event)
		}
	}
}

func (s *streamSession) receiveAudio(audio *audioStream) {
	defer func() {
		if audio.cancel != nil {
			audio.cancel()
		}
		s.audioMu.Lock()
		if s.audio == audio {
			s.audio = nil
		}
		s.audioMu.Unlock()
		s.wait.Done()
	}()
	for {
		event, err := audio.stream.Recv()
		if err != nil {
			if !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) && !s.closed.Load() {
				s.reportSubstreamFailure("audio", err)
			}
			return
		}
		if s.callbacks.HandleAudio != nil && !audio.superseded.Load() {
			s.callbacks.HandleAudio(event)
		}
		// ErrorStatus terminates Agent Service's StreamAudio RPC. Detach it
		// before waiting for the remote EOF so the Gateway can immediately open
		// a replacement stream when the error is retryable.
		if event.GetError() != nil {
			s.audioMu.Lock()
			if s.audio == audio {
				s.audio = nil
			}
			s.audioMu.Unlock()
			audio.superseded.Store(true)
			return
		}
	}
}

func (s *streamSession) receive() {
	defer s.wait.Done()
	for {
		event, err := s.stream.Recv()
		if err != nil {
			s.failPendingResumes(err)
			if !errors.Is(err, context.Canceled) && !s.closed.Load() {
				if errors.Is(err, io.EOF) {
					s.report(fmt.Errorf("%w: %v", ErrRuntimeStreamClosed, err))
				} else {
					s.report(err)
				}
			}
			return
		}
		s.logRuntimeEvent(event)
		s.completeResume(event)
		if s.callbacks.HandleEvent != nil {
			s.callbacks.HandleEvent(event)
		}
		request := event.GetToolRequest()
		if request == nil {
			continue
		}
		s.wait.Add(1)
		go func(event *agentv1.AgentRuntimeEvent, request *agentv1.ToolRequest) {
			defer s.wait.Done()
			s.handleTool(event, request)
		}(event, request)
	}
}

func (s *streamSession) completeResume(event *agentv1.AgentRuntimeEvent) {
	if s == nil || event == nil || event.GetContext() == nil {
		return
	}
	key := strings.TrimSpace(event.GetContext().GetIdempotencyKey())
	if !strings.HasPrefix(key, "resume:") {
		return
	}
	var result error
	switch {
	case event.GetResumeAcknowledged() != nil:
		ack := event.GetResumeAcknowledged()
		expectedKey := fmt.Sprintf("resume:%s:%d:%s", ack.GetRunId(), ack.GetGeneration(), ack.GetCheckpointId())
		if expectedKey != key || event.GetContext().GetRunId() != ack.GetRunId() {
			result = &RecoveryError{Code: agentv1.ErrorCode_ERROR_CONFLICT, ReasonCode: "RESUME_ACK_FENCE_MISMATCH"}
		}
	case event.GetError() != nil:
		result = &RecoveryError{Code: event.GetError().GetCode(), ReasonCode: event.GetError().GetReasonCode()}
	default:
		return
	}
	s.resumeMu.Lock()
	waiter := s.resume[key]
	s.resumeMu.Unlock()
	if waiter == nil {
		return
	}
	select {
	case waiter <- result:
	default:
	}
}

func (s *streamSession) failPendingResumes(cause error) {
	if s == nil {
		return
	}
	if cause == nil {
		cause = ErrRuntimeStreamClosed
	}
	s.resumeMu.Lock()
	waiters := make([]chan error, 0, len(s.resume))
	for _, waiter := range s.resume {
		waiters = append(waiters, waiter)
	}
	s.resumeMu.Unlock()
	for _, waiter := range waiters {
		select {
		case waiter <- fmt.Errorf("agent resume stream closed: %w", cause):
		default:
		}
	}
}

func (s *streamSession) handleTool(event *agentv1.AgentRuntimeEvent, request *agentv1.ToolRequest) {
	value, err := mapToolRequest(event, request)
	if err != nil {
		s.report(err)
		return
	}
	ctx, cancel := context.WithDeadline(s.context, value.Deadline)
	defer cancel()
	result := s.callbacks.HandleTool(ctx, value)
	if !result.Succeeded && result.ErrorCode == agentv1.ErrorCode_ERROR_CODE_UNSPECIFIED {
		result.ErrorCode = agentv1.ErrorCode_ERROR_INTERNAL
	}
	if err := s.sendExternalResult(ctx, value, result); err != nil {
		s.report(err)
	}
}

func (s *streamSession) sendExternalResult(ctx context.Context, request ToolRequest, result ToolResult) error {
	payload, err := structpb.NewStruct(nonNilMap(result.Result))
	if err != nil {
		return fmt.Errorf("encode external tool result: %w", err)
	}
	status := agentv1.ActionStatus_ACTION_SUCCEEDED
	var errorStatus *agentv1.ErrorStatus
	if !result.Succeeded {
		status = agentv1.ActionStatus_ACTION_FAILED
		errorStatus = &agentv1.ErrorStatus{
			Code: result.ErrorCode, Message: safeMessage(result.ErrorMessage, "device tool failed"),
			ReasonCode: safeMessage(result.ReasonCode, "DEVICE_GATEWAY_TOOL_FAILED"), Retryable: result.Retryable,
		}
	}
	return s.send(ctx, "external_result:"+request.ActionID+":"+request.ExecutionID, &agentv1.AgentRuntimeCommand{
		Body: &agentv1.AgentRuntimeCommand_ExternalResult{ExternalResult: &agentv1.ExternalResult{
			RunId: request.RunID, ActionId: request.ActionID, ExecutionId: request.ExecutionID,
			Status: status, Result: payload, ResultSha256: resultHash(result.Result), Error: errorStatus,
			ExpectedStateVersion: request.ExpectedStateVersion, ExpectedExecutionId: request.ExecutionID,
			ExpectedGeneration: request.Generation,
		}},
	})
}

func (s *streamSession) send(ctx context.Context, idempotencyKey string, command *agentv1.AgentRuntimeCommand) error {
	return s.sendWithDeadline(ctx, idempotencyKey, command, deadlineFor(ctx, s.config.CommandTimeout))
}

func (s *streamSession) sendRunCommand(ctx context.Context, idempotencyKey string, command *agentv1.AgentRuntimeCommand) error {
	return s.sendWithDeadline(ctx, idempotencyKey, command, time.Now().Add(defaultRunDeadline).UTC())
}

func (s *streamSession) sendWithDeadline(ctx context.Context, idempotencyKey string, command *agentv1.AgentRuntimeCommand, deadline time.Time) error {
	if s.closed.Load() {
		return ErrRuntimeStreamClosed
	}
	if command == nil || command.GetBody() == nil {
		return errors.New("agent runtime command body is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	command.Context = s.requestContext(idempotencyKey, deadline)
	bindCommandRunContext(command)
	startedAt := time.Now()
	s.sendMu.Lock()
	command.GatewaySeq = s.sequence.Add(1)
	err := s.stream.Send(command)
	s.sendMu.Unlock()
	s.logCommand(command, time.Since(startedAt), err)
	if err != nil {
		if s.metrics != nil {
			s.metrics.commandFailures.Add(1)
		}
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("send Agent Runtime command: %w: %v", ErrRuntimeStreamClosed, err)
		}
		return fmt.Errorf("send Agent Runtime command: %w", err)
	}
	return nil
}

func bindCommandRunContext(command *agentv1.AgentRuntimeCommand) {
	if command == nil || command.GetContext() == nil {
		return
	}
	switch {
	case command.GetResume() != nil:
		command.Context.RunId = command.GetResume().GetRunId()
	case command.GetCancel() != nil:
		command.Context.RunId = command.GetCancel().GetRunId()
	case command.GetPlayback() != nil:
		command.Context.RunId = command.GetPlayback().GetExecution().GetRunId()
	case command.GetExternalResult() != nil:
		command.Context.RunId = command.GetExternalResult().GetRunId()
	}
}

// logCommand logs only command boundaries that change a user-visible turn.
// Audio frames and intermediate ASR revisions are deliberately excluded: they
// are high volume and would distort the same path this log is meant to inspect.
func (s *streamSession) logCommand(command *agentv1.AgentRuntimeCommand, elapsed time.Duration, sendErr error) {
	if command == nil {
		return
	}
	event := ""
	fields := []any{
		"trace_id", s.scope.TraceID,
		"device_id", s.scope.DeviceID,
		"session_id", s.scope.SessionID,
		"product_id", s.scope.ProductID,
		"gateway_seq", command.GetGatewaySeq(),
		"send_ms", float64(elapsed.Microseconds()) / 1000,
	}
	switch {
	case command.GetStartTurn() != nil:
		turn := command.GetStartTurn()
		event = "device_gateway.agent.start_turn.sent"
		fields = append(fields, "client_turn_id", turn.GetClientTurnId(), "modality", turn.GetModality().String(), "input_is_final", turn.GetInputIsFinal())
	case command.GetInputRevision() != nil:
		revision := command.GetInputRevision()
		if !revision.GetIsFinal() {
			return
		}
		event = "device_gateway.agent.asr_final.sent"
		fields = append(fields, "client_turn_id", revision.GetClientTurnId(), "audio_epoch", revision.GetAudioEpoch(), "revision", revision.GetRevision(), "transcript_chars", len([]rune(revision.GetText())))
	case command.GetPlayback() != nil:
		playback := command.GetPlayback()
		event = "device_gateway.agent.playback.sent"
		fields = append(fields, "delivery_id", playback.GetDeliveryId(), "delivery_seq", playback.GetDeliverySeq(), "playback_state", playback.GetState().String(), "audio_epoch", playback.GetAudioEpoch(), "reason_code", playback.GetReasonCode())
	case command.GetCancel() != nil:
		cancel := command.GetCancel()
		event = "device_gateway.agent.cancel.sent"
		fields = append(fields, "run_id", cancel.GetRunId(), "generation", cancel.GetExpectedGeneration(), "reason_code", cancel.GetReasonCode())
	case command.GetResume() != nil:
		resume := command.GetResume()
		event = "device_gateway.agent.resume.sent"
		fields = append(fields, "run_id", resume.GetRunId(), "generation", resume.GetExpectedGeneration(), "checkpoint_id", resume.GetCheckpointId())
	case command.GetExternalResult() != nil:
		result := command.GetExternalResult()
		event = "device_gateway.agent.tool_result.sent"
		fields = append(fields, "run_id", result.GetRunId(), "action_id", result.GetActionId(), "execution_id", result.GetExecutionId(), "status", result.GetStatus().String(), "error_code", result.GetError().GetCode().String())
	default:
		return
	}
	fields = append(fields, "event", event)
	if sendErr != nil {
		fields = append(fields, "error", sendErr)
		slog.Warn("device gateway agent command failed", fields...)
		return
	}
	slog.Info("device gateway agent command", fields...)
}

func (s *streamSession) logRuntimeEvent(event *agentv1.AgentRuntimeEvent) {
	if event == nil {
		return
	}
	context := event.GetContext()
	traceID, deviceID, sessionID := s.scope.TraceID, s.scope.DeviceID, s.scope.SessionID
	if context != nil {
		if context.GetTraceId() != "" {
			traceID = context.GetTraceId()
		}
		if context.GetDeviceId() != "" {
			deviceID = context.GetDeviceId()
		}
		if context.GetSessionId() != "" {
			sessionID = context.GetSessionId()
		}
	}
	fields := []any{"trace_id", traceID, "device_id", deviceID, "session_id", sessionID, "agent_seq", event.GetAgentSeq(), "run_event_seq", event.GetRunEventSeq()}
	switch {
	case event.GetTurnAccepted() != nil:
		value := event.GetTurnAccepted()
		fields = append(fields, "event", "device_gateway.agent.turn_accepted", "run_id", value.GetExecution().GetRunId(), "turn_id", value.GetExecution().GetTurnId(), "generation", value.GetExecution().GetGeneration())
	case event.GetQuickDecision() != nil:
		value := event.GetQuickDecision()
		fields = append(fields, "event", "device_gateway.agent.quick_decision", "run_id", value.GetExecution().GetRunId(), "turn_id", value.GetExecution().GetTurnId(), "decision", value.GetDecision().String())
	case event.GetTtsText() != nil:
		value := event.GetTtsText()
		fields = append(fields, "event", "device_gateway.agent.tts_text", "delivery_id", value.GetDeliveryId(), "run_id", value.GetExecution().GetRunId(), "turn_id", value.GetExecution().GetTurnId(), "lane", value.GetLane().String(), "text_rune_count", len([]rune(value.GetText())))
	case event.GetTerminal() != nil:
		value := event.GetTerminal()
		fields = append(fields, "event", "device_gateway.agent.run_terminal", "run_id", value.GetRunId(), "turn_id", value.GetTurnId(), "status", value.GetStatus().String(), "reason_code", value.GetError().GetReasonCode())
	case event.GetPlaybackCue() != nil:
		value := event.GetPlaybackCue()
		fields = append(fields, "event", "device_gateway.agent.playback_cue", "kind", value.GetKind().String(), "reason_code", value.GetReasonCode(), "playback_generation", value.GetPlaybackGeneration())
	case event.GetGroupCueDecision() != nil:
		value := event.GetGroupCueDecision()
		fields = append(fields, "event", "device_gateway.agent.group_cue", "client_turn_id", value.GetClientTurnId(),
			"group_state", value.GetGroupState(), "speaker", value.GetSpeaker(), "action", value.GetAction(),
			"reason_code", value.GetReasonCode(), "matched_wake_word", value.GetMatchedWakeWord(),
			"start_normal_run", value.GetStartNormalRun())
	case event.GetError() != nil:
		value := event.GetError()
		fields = append(fields, "event", "device_gateway.agent.error", "error_code", value.GetCode().String(), "reason_code", value.GetReasonCode())
	default:
		return
	}
	slog.Info("device gateway agent event", fields...)
}

func (s *streamSession) logTTSEvent(event *agentv1.TtsAudioEvent) {
	if event == nil || event.GetContext() == nil {
		return
	}
	context := event.GetContext()
	fields := []any{"trace_id", context.GetTraceId(), "device_id", context.GetDeviceId(), "session_id", context.GetSessionId(), "event_seq", event.GetEventSeq()}
	switch {
	case event.GetStarted() != nil:
		value := event.GetStarted()
		fields = append(fields, "event", "device_gateway.tts_audio.started", "delivery_id", value.GetDeliveryId(), "run_id", value.GetExecution().GetRunId(), "turn_id", value.GetExecution().GetTurnId(), "audio_epoch", value.GetAudioEpoch())
	case event.GetTerminal() != nil:
		value := event.GetTerminal()
		fields = append(fields, "event", "device_gateway.tts_audio.terminal", "delivery_id", value.GetDeliveryId(), "state", value.GetState().String(), "chunk_count", value.GetTotalChunks(), "reason_code", value.GetReasonCode())
	default:
		return
	}
	slog.Info("device gateway TTS audio event", fields...)
}

func (s *streamSession) audioContext(idempotencyKey string) *agentv1.RequestContext {
	return s.requestContext(idempotencyKey, time.Now().Add(maxDuration(s.config.CommandTimeout, time.Minute)).UTC())
}

func (s *streamSession) requestContext(idempotencyKey string, deadline time.Time) *agentv1.RequestContext {
	return &agentv1.RequestContext{
		RequestId: newRequestID(), TraceId: s.scope.TraceID, DeviceId: s.scope.DeviceID, SessionId: s.scope.SessionID,
		IdempotencyKey: idempotencyKey, DeadlineUnixMs: deadline.UnixMilli(), ContractVersion: s.config.ContractVersion,
		Caller: &agentv1.CallerIdentity{PrincipalId: s.config.WorkloadID, PrincipalType: "WORKLOAD", WorkloadId: s.config.WorkloadID},
	}
}

func (s *streamSession) Close() error {
	if s == nil || !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.cancel()
	s.audioMu.Lock()
	audio := s.audio
	s.audio = nil
	s.audioMu.Unlock()
	var errs []error
	if audio != nil {
		if audio.cancel != nil {
			audio.cancel()
		}
		errs = append(errs, audio.stream.CloseSend())
	}
	if s.tts != nil {
		errs = append(errs, s.tts.CloseSend())
	}
	errs = append(errs, s.stream.CloseSend())
	waitDone := make(chan struct{})
	go func() {
		s.wait.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(maxDuration(s.config.CommandTimeout, time.Second)):
		errs = append(errs, errors.New("close Agent Runtime session timed out"))
	}
	return errors.Join(errs...)
}

func (s *streamSession) report(err error) {
	if err != nil && s.metrics != nil {
		s.metrics.streamFailures.Add(1)
	}
	if err != nil && s.callbacks.OnError != nil {
		s.callbacks.OnError(err)
	}
}

func (s *streamSession) reportSubstreamFailure(kind string, err error) {
	if err == nil {
		return
	}
	if s.metrics != nil {
		s.metrics.streamFailures.Add(1)
	}
	slog.Warn("device gateway Agent substream failed",
		"substream", kind,
		"trace_id", s.scope.TraceID,
		"device_id", s.scope.DeviceID,
		"session_id", s.scope.SessionID,
		"error", err,
	)
}

func mapToolRequest(event *agentv1.AgentRuntimeEvent, request *agentv1.ToolRequest) (ToolRequest, error) {
	execution := request.GetExecution()
	deadline := time.UnixMilli(request.GetDeadlineUnixMs()).UTC()
	if event == nil || request == nil || execution == nil || request.GetActionId() == "" || request.GetToolName() == "" ||
		execution.GetRunId() == "" || execution.GetExecutionId() == "" || execution.GetGeneration() == 0 ||
		request.GetExpectedStateVersion() == 0 || request.GetDeadlineUnixMs() <= time.Now().UnixMilli() {
		return ToolRequest{}, errors.New("Agent ToolRequest is missing execution fences")
	}
	arguments := map[string]any{}
	if request.GetArguments() != nil {
		arguments = request.GetArguments().AsMap()
	}
	return ToolRequest{
		ActionID: request.GetActionId(), CallID: request.GetCallId(), ToolName: request.GetToolName(), Arguments: arguments,
		RunID: execution.GetRunId(), TurnID: execution.GetTurnId(), ExecutionID: execution.GetExecutionId(),
		Generation: execution.GetGeneration(), ExpectedStateVersion: request.GetExpectedStateVersion(), Deadline: deadline,
		ExecutionDomain: request.GetExecutionDomain(), ApprovalRequired: request.GetApprovalRequired(),
	}, nil
}

func validateConfig(config Config) error {
	if strings.TrimSpace(config.Address) == "" || strings.TrimSpace(config.WorkloadID) == "" ||
		strings.TrimSpace(config.ContractVersion) == "" || config.CommandTimeout <= 0 {
		return errors.New("agent bridge address, workload ID, contract and command timeout are required")
	}
	return nil
}

func validateScope(scope Scope) error {
	if strings.TrimSpace(scope.ProductID) == "" || strings.TrimSpace(scope.DeviceID) == "" ||
		strings.TrimSpace(scope.SessionID) == "" || strings.TrimSpace(scope.AgentID) == "" {
		return errors.New("agent bridge product, device, session and agent IDs are required")
	}
	return nil
}

func transportCredentials(config Config) (credentials.TransportCredentials, error) {
	if strings.TrimSpace(config.TLSCAFile) == "" {
		return insecure.NewCredentials(), nil
	}
	pair, err := tls.LoadX509KeyPair(config.TLSCertificateFile, config.TLSPrivateKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load Agent Runtime client certificate: %w", err)
	}
	caPEM, err := os.ReadFile(config.TLSCAFile)
	if err != nil {
		return nil, fmt.Errorf("read Agent Runtime CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("Agent Runtime CA contains no certificates")
	}
	return credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}, ServerName: config.TLSServerName,
	}), nil
}

func deadlineFor(ctx context.Context, fallback time.Duration) time.Time {
	if deadline, ok := ctx.Deadline(); ok && deadline.After(time.Now()) {
		return deadline.UTC()
	}
	return time.Now().Add(fallback).UTC()
}

func maxDuration(first, second time.Duration) time.Duration {
	if first > second {
		return first
	}
	return second
}

func nonNilMap(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	return value
}

func resultHash(value map[string]any) string {
	payload, _ := json.Marshal(nonNilMap(value))
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func safeMessage(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	if len(value) > 256 {
		return value[:256]
	}
	return value
}

var requestSequence atomic.Uint64

func newRequestID() string {
	return fmt.Sprintf("gateway_%d_%d", time.Now().UnixNano(), requestSequence.Add(1))
}
