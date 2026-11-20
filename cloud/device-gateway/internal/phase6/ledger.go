package phase6

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const runtimeTerminalSynchronousLeaseDuration = 30 * time.Second

var (
	runtimeTerminalOwnerSequence  atomic.Uint64
	runtimeTerminalProcessStarted = time.Now().UTC().UnixNano()

	ErrRuntimeTerminalLeaseLost = errors.New("phase6 Runtime terminal lease lost")
)

type TerminalRepository interface {
	SetConnectionEpoch(context.Context, string, uint64) error
	Record(context.Context, TerminalRecord) (TerminalRecord, bool, error)
	CancelTerminal(context.Context, TerminalRecord, string, time.Time) (TerminalRecord, bool, error)
	ReserveCommand(context.Context, DeviceCommand) (DeviceCommand, bool, error)
	FindTerminal(context.Context, TerminalLookup) (TerminalRecord, bool, error)
	Terminals(context.Context, TerminalKind) ([]TerminalRecord, error)
}

// RuntimeTerminalOutbox keeps physical terminal delivery separate from the
// physical terminal fact itself. A Runtime outage must never erase or rewrite
// the playback/device result that was already observed by the Gateway.
type RuntimeTerminalOutbox interface {
	// PendingRuntimeTerminals is a read-only diagnostic view. Delivery workers
	// must use ClaimRuntimeTerminals so multiple replicas cannot submit a row.
	PendingRuntimeTerminals(context.Context, int) ([]TerminalRecord, error)
	SetRuntimeTerminalSynchronousLease(time.Duration)
	ClaimRuntimeTerminals(context.Context, string, time.Duration, int) ([]RuntimeTerminalClaim, error)
	MarkRuntimeTerminalSubmitted(context.Context, TerminalRecord) error
	MarkRuntimeTerminalAttempt(context.Context, TerminalRecord, string, time.Time) error
	MarkRuntimeTerminalDeadLetter(context.Context, TerminalRecord, string) error
	MarkClaimedRuntimeTerminalSubmitted(context.Context, RuntimeTerminalClaim) error
	MarkClaimedRuntimeTerminalAttempt(context.Context, RuntimeTerminalClaim, string, time.Time) error
	MarkClaimedRuntimeTerminalDeadLetter(context.Context, RuntimeTerminalClaim, string) error
}

type RuntimeTerminalClaim struct {
	Terminal       TerminalRecord
	Owner          string
	Token          string
	LeaseExpiresAt time.Time
}

type SurfaceRepository interface {
	Append(context.Context, SurfaceEvent) (SurfaceEvent, error)
	Resume(context.Context, string, uint64) ([]SurfaceEvent, error)
	CurrentRuntimeRevision(context.Context, string) (uint64, error)
	SetRuntimeRevision(context.Context, string, uint64) error
	CurrentRuntimeEventCursor(context.Context, string, string) (RuntimeEventCursor, error)
	SetRuntimeEventCursor(context.Context, RuntimeEventCursor) error
}

type RuntimeEventCursor struct {
	SessionID        string
	ClientTurnID     string
	RuntimeRunID     string
	DeliverySequence uint64
}

type DurableStore interface {
	TerminalRepository
	SentenceBindingStore
	SurfaceRepository
	RuntimeTerminalOutbox
	Ready(context.Context) error
	Close() error
}

type TerminalLookup struct {
	Kind       TerminalKind
	SessionID  string
	DeliveryID string
	CommandID  string
	Generation uint64
}

// MemoryStore is an explicit test double. Production construction must use
// MySQLStore so fencing and terminal evidence survive reconnects and replicas.
type MemoryStore struct {
	*TerminalLedger
	*SurfaceStore
	outboxMu                   sync.Mutex
	outbox                     map[string]memoryOutboxState
	outboxSequence             uint64
	runtimeTerminalSyncOwner   string
	runtimeTerminalSyncLease   time.Duration
	runtimeTerminalCurrentTime func() time.Time
}

type memoryOutboxState struct {
	terminal       TerminalRecord
	submitted      bool
	deadLettered   bool
	nextAttemptAt  time.Time
	leaseOwner     string
	leaseToken     string
	leaseExpiresAt time.Time
	sequence       uint64
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		TerminalLedger:             NewTerminalLedger(),
		SurfaceStore:               NewSurfaceStore(),
		outbox:                     make(map[string]memoryOutboxState),
		runtimeTerminalSyncOwner:   NewRuntimeTerminalOwner("sync"),
		runtimeTerminalSyncLease:   runtimeTerminalSynchronousLeaseDuration,
		runtimeTerminalCurrentTime: func() time.Time { return time.Now().UTC() },
	}
}

func (*MemoryStore) Ready(context.Context) error { return nil }
func (*MemoryStore) Close() error                { return nil }

func (s *MemoryStore) SetRuntimeTerminalSynchronousLease(leaseDuration time.Duration) {
	if s == nil || leaseDuration <= 0 {
		return
	}
	s.outboxMu.Lock()
	s.runtimeTerminalSyncLease = leaseDuration
	s.outboxMu.Unlock()
}

func (s *MemoryStore) Record(ctx context.Context, terminal TerminalRecord) (TerminalRecord, bool, error) {
	recorded, duplicate, err := s.TerminalLedger.Record(ctx, terminal)
	if err == nil && shouldSubmitRuntimeTerminal(recorded) {
		s.enqueueRuntimeTerminal(recorded)
	}
	return recorded, duplicate, err
}

func (s *MemoryStore) CancelTerminal(ctx context.Context, terminal TerminalRecord, reasonCode string, now time.Time) (TerminalRecord, bool, error) {
	terminal.Status = TerminalStatusCancelled
	terminal.ReasonCode = firstNonEmpty(reasonCode, "delivery_cancelled")
	if terminal.StartedUnixMS == 0 {
		terminal.StartedUnixMS = now.UnixMilli()
	}
	terminal.CompletedUnixMS = now.UnixMilli()
	terminal.DurationMS = now.Sub(time.UnixMilli(terminal.StartedUnixMS)).Milliseconds()
	return s.Record(ctx, terminal)
}

func (s *MemoryStore) PendingRuntimeTerminals(_ context.Context, limit int) ([]TerminalRecord, error) {
	if s == nil {
		return nil, ErrMissingPort
	}
	if limit <= 0 {
		limit = 100
	}
	now := s.runtimeTerminalNow()
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	out := make([]TerminalRecord, 0, limit)
	for _, state := range s.outbox {
		if state.submitted || state.deadLettered || state.nextAttemptAt.After(now) {
			continue
		}
		out = append(out, state.terminal)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s *MemoryStore) ClaimRuntimeTerminals(_ context.Context, owner string, leaseDuration time.Duration, limit int) ([]RuntimeTerminalClaim, error) {
	if s == nil {
		return nil, ErrMissingPort
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || len(owner) > 191 || leaseDuration <= 0 {
		return nil, ErrInvalidScope
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	now := s.runtimeTerminalNow()
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()

	keys := make([]string, 0, len(s.outbox))
	for key, state := range s.outbox {
		if state.submitted || state.deadLettered || state.nextAttemptAt.After(now) || state.leaseExpiresAt.After(now) {
			continue
		}
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		return s.outbox[keys[i]].sequence < s.outbox[keys[j]].sequence
	})
	if len(keys) > limit {
		keys = keys[:limit]
	}

	claims := make([]RuntimeTerminalClaim, 0, len(keys))
	for _, key := range keys {
		state := s.outbox[key]
		state.leaseOwner = owner
		state.leaseToken = newRuntimeTerminalLeaseToken(owner)
		state.leaseExpiresAt = now.Add(leaseDuration)
		s.outbox[key] = state
		claims = append(claims, RuntimeTerminalClaim{
			Terminal: state.terminal, Owner: state.leaseOwner, Token: state.leaseToken,
			LeaseExpiresAt: state.leaseExpiresAt,
		})
	}
	return claims, nil
}

func (s *MemoryStore) MarkRuntimeTerminalSubmitted(_ context.Context, terminal TerminalRecord) error {
	if s == nil {
		return ErrMissingPort
	}
	return s.markRuntimeTerminalSubmitted(terminal, s.runtimeTerminalSyncOwner, "")
}

func (s *MemoryStore) MarkRuntimeTerminalAttempt(_ context.Context, terminal TerminalRecord, _ string, nextAttempt time.Time) error {
	if s == nil {
		return ErrMissingPort
	}
	return s.markRuntimeTerminalAttempt(terminal, s.runtimeTerminalSyncOwner, "", nextAttempt)
}

func (s *MemoryStore) MarkRuntimeTerminalDeadLetter(_ context.Context, terminal TerminalRecord, _ string) error {
	if s == nil {
		return ErrMissingPort
	}
	return s.markRuntimeTerminalDeadLetter(terminal, s.runtimeTerminalSyncOwner, "")
}

func (s *MemoryStore) MarkClaimedRuntimeTerminalSubmitted(_ context.Context, claim RuntimeTerminalClaim) error {
	if s == nil {
		return ErrMissingPort
	}
	if err := validateRuntimeTerminalClaim(claim); err != nil {
		return err
	}
	return s.markRuntimeTerminalSubmitted(claim.Terminal, claim.Owner, claim.Token)
}

func (s *MemoryStore) MarkClaimedRuntimeTerminalAttempt(_ context.Context, claim RuntimeTerminalClaim, _ string, nextAttempt time.Time) error {
	if s == nil {
		return ErrMissingPort
	}
	if err := validateRuntimeTerminalClaim(claim); err != nil {
		return err
	}
	return s.markRuntimeTerminalAttempt(claim.Terminal, claim.Owner, claim.Token, nextAttempt)
}

func (s *MemoryStore) MarkClaimedRuntimeTerminalDeadLetter(_ context.Context, claim RuntimeTerminalClaim, _ string) error {
	if s == nil {
		return ErrMissingPort
	}
	if err := validateRuntimeTerminalClaim(claim); err != nil {
		return err
	}
	return s.markRuntimeTerminalDeadLetter(claim.Terminal, claim.Owner, claim.Token)
}

func (s *MemoryStore) markRuntimeTerminalSubmitted(terminal TerminalRecord, owner, token string) error {
	key := terminalKey(terminal)
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	state, ok := s.outbox[key]
	if !ok {
		return ErrInvalidScope
	}
	if state.submitted {
		return nil
	}
	if !s.runtimeTerminalLeaseMatches(state, owner, token) {
		return ErrRuntimeTerminalLeaseLost
	}
	state.submitted = true
	state.leaseOwner = ""
	state.leaseToken = ""
	state.leaseExpiresAt = time.Time{}
	s.outbox[key] = state
	return nil
}

func (s *MemoryStore) markRuntimeTerminalAttempt(terminal TerminalRecord, owner, token string, nextAttempt time.Time) error {
	key := terminalKey(terminal)
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	state, ok := s.outbox[key]
	if !ok {
		return ErrInvalidScope
	}
	if !s.runtimeTerminalLeaseMatches(state, owner, token) {
		return ErrRuntimeTerminalLeaseLost
	}
	if nextAttempt.IsZero() {
		nextAttempt = s.runtimeTerminalNow().Add(time.Second)
	}
	state.nextAttemptAt = nextAttempt.UTC()
	state.leaseOwner = ""
	state.leaseToken = ""
	state.leaseExpiresAt = time.Time{}
	s.outbox[key] = state
	return nil
}

func (s *MemoryStore) markRuntimeTerminalDeadLetter(terminal TerminalRecord, owner, token string) error {
	key := terminalKey(terminal)
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	state, ok := s.outbox[key]
	if !ok {
		return ErrInvalidScope
	}
	if state.deadLettered {
		return nil
	}
	if !s.runtimeTerminalLeaseMatches(state, owner, token) {
		return ErrRuntimeTerminalLeaseLost
	}
	state.deadLettered = true
	state.leaseOwner = ""
	state.leaseToken = ""
	state.leaseExpiresAt = time.Time{}
	s.outbox[key] = state
	return nil
}

func (s *MemoryStore) runtimeTerminalLeaseMatches(state memoryOutboxState, owner, token string) bool {
	if state.submitted || state.deadLettered || !state.leaseExpiresAt.After(s.runtimeTerminalNow()) || state.leaseOwner != owner {
		return false
	}
	return token == "" || state.leaseToken == token
}

func (s *MemoryStore) enqueueRuntimeTerminal(terminal TerminalRecord) {
	key := terminalKey(terminal)
	now := s.runtimeTerminalNow()
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	if s.outbox == nil {
		s.outbox = make(map[string]memoryOutboxState)
	}
	state := s.outbox[key]
	state.terminal = terminal
	if state.sequence == 0 {
		s.outboxSequence++
		state.sequence = s.outboxSequence
	}
	if !state.submitted && !state.deadLettered && !state.leaseExpiresAt.After(now) {
		state.leaseOwner = s.runtimeTerminalSyncOwner
		state.leaseToken = newRuntimeTerminalLeaseToken(state.leaseOwner)
		state.leaseExpiresAt = now.Add(s.runtimeTerminalSyncLease)
	}
	s.outbox[key] = state
}

func (s *MemoryStore) runtimeTerminalNow() time.Time {
	if s != nil && s.runtimeTerminalCurrentTime != nil {
		return s.runtimeTerminalCurrentTime().UTC()
	}
	return time.Now().UTC()
}

// NewRuntimeTerminalOwner returns a process-unique owner identity that remains
// stable when the caller stores it for the lifetime of a delivery worker.
func NewRuntimeTerminalOwner(role string) string {
	role = strings.TrimSpace(role)
	if role == "" {
		role = "worker"
	}
	if len(role) > 32 {
		role = role[:32]
	}
	hostname, _ := os.Hostname()
	sequence := runtimeTerminalOwnerSequence.Add(1)
	return role + "-" + stableHash(hostname, os.Getpid(), runtimeTerminalProcessStarted, sequence)[:32]
}

func newRuntimeTerminalLeaseToken(owner string) string {
	return stableHash(owner, time.Now().UTC().UnixNano(), runtimeTerminalOwnerSequence.Add(1))
}

func validateRuntimeTerminalClaim(claim RuntimeTerminalClaim) error {
	if strings.TrimSpace(claim.Owner) == "" || len(claim.Owner) > 191 || strings.TrimSpace(claim.Token) == "" ||
		validateTerminalRecord(claim.Terminal) != nil || !shouldSubmitRuntimeTerminal(claim.Terminal) {
		return ErrInvalidScope
	}
	return nil
}

type TerminalLedger struct {
	emojiClaims      map[string]EmojiClaim
	sentenceBindings map[string]SentenceAudioBinding
	cadence          map[string]presentationCadenceState
	mu               sync.Mutex
	currentEpoch     map[string]uint64
	terminals        map[string]terminalState
	commandRecords   map[string]commandState
}

type terminalState struct {
	fingerprint string
	terminal    TerminalRecord
}

type commandState struct {
	fingerprint string
	command     DeviceCommand
}

func NewTerminalLedger() *TerminalLedger {
	return &TerminalLedger{
		currentEpoch:   make(map[string]uint64),
		terminals:      make(map[string]terminalState),
		commandRecords: make(map[string]commandState),
	}
}

func (l *TerminalLedger) SetConnectionEpoch(_ context.Context, sessionID string, epoch uint64) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || epoch == 0 {
		return ErrInvalidScope
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.currentEpoch == nil {
		l.currentEpoch = make(map[string]uint64)
	}
	if l.currentEpoch[sessionID] < epoch {
		l.currentEpoch[sessionID] = epoch
	}
	return nil
}

func (l *TerminalLedger) Record(_ context.Context, terminal TerminalRecord) (TerminalRecord, bool, error) {
	if l == nil {
		return TerminalRecord{}, false, ErrMissingPort
	}
	if terminal.Kind == "" || terminal.Status == "" || terminal.Generation == 0 ||
		strings.TrimSpace(terminal.SessionID) == "" || strings.TrimSpace(terminal.RunID) == "" ||
		strings.TrimSpace(terminal.TurnID) == "" || terminal.ConnectionEpoch == 0 {
		return TerminalRecord{}, false, ErrInvalidScope
	}
	terminal.PolicyVersion = firstNonEmpty(terminal.PolicyVersion, GatewayPolicyVersion)
	key := terminalKey(terminal)
	fingerprint := terminalFingerprint(terminal)

	l.mu.Lock()
	defer l.mu.Unlock()
	l.ensureLocked()
	if current := l.currentEpoch[terminal.SessionID]; current > 0 && terminal.ConnectionEpoch < current {
		return TerminalRecord{}, false, fmt.Errorf("%w: terminal epoch %d, current epoch %d",
			ErrStaleConnectionEpoch, terminal.ConnectionEpoch, current)
	}
	if existing, ok := l.terminals[key]; ok {
		duplicate := existing.fingerprint == fingerprint
		if duplicate {
			terminal := existing.terminal
			terminal.Duplicate = true
			return terminal, true, nil
		}
		if IsFinalStatus(existing.terminal.Status) {
			return existing.terminal, false, fmt.Errorf("%w: %s", ErrTerminalAlreadyFinal, key)
		}
	}
	l.terminals[key] = terminalState{fingerprint: fingerprint, terminal: terminal}
	return terminal, false, nil
}

func (l *TerminalLedger) CancelTerminal(ctx context.Context, terminal TerminalRecord, reasonCode string, now time.Time) (TerminalRecord, bool, error) {
	terminal.Status = TerminalStatusCancelled
	terminal.ReasonCode = firstNonEmpty(reasonCode, "delivery_cancelled")
	if terminal.StartedUnixMS == 0 {
		terminal.StartedUnixMS = now.UnixMilli()
	}
	terminal.CompletedUnixMS = now.UnixMilli()
	terminal.DurationMS = now.Sub(time.UnixMilli(terminal.StartedUnixMS)).Milliseconds()
	return l.Record(ctx, terminal)
}

func (l *TerminalLedger) ReserveCommand(_ context.Context, command DeviceCommand) (DeviceCommand, bool, error) {
	if l == nil {
		return DeviceCommand{}, false, ErrMissingPort
	}
	command.CommandID = strings.TrimSpace(command.CommandID)
	command.SessionID = strings.TrimSpace(command.SessionID)
	command.IdempotencyKey = strings.TrimSpace(command.IdempotencyKey)
	command.ProductAdapter = strings.TrimSpace(command.ProductAdapter)
	command.CapabilitySnapshotID = strings.TrimSpace(command.CapabilitySnapshotID)
	command.EffectKind = strings.TrimSpace(command.EffectKind)
	command.SemanticValue = strings.TrimSpace(command.SemanticValue)
	if command.CommandID == "" || command.SessionID == "" || command.IdempotencyKey == "" || command.ProductAdapter == "" ||
		command.CapabilitySnapshotID == "" || command.EffectKind == "" || command.SemanticValue == "" ||
		command.Generation == 0 || command.ConnectionEpoch == 0 {
		return DeviceCommand{}, false, ErrInvalidCommand
	}
	if command.PayloadSHA256 == "" {
		command.PayloadSHA256 = commandFingerprint(command)
	}
	fingerprint := commandFingerprint(command)

	l.mu.Lock()
	defer l.mu.Unlock()
	l.ensureLocked()
	if existing, ok := l.commandRecords[command.CommandID]; ok {
		if existing.fingerprint == fingerprint {
			return existing.command, true, nil
		}
		return existing.command, false, fmt.Errorf("%w: command %s", ErrIdempotencyConflict, command.CommandID)
	}
	l.commandRecords[command.CommandID] = commandState{fingerprint: fingerprint, command: command}
	return command, false, nil
}

func (l *TerminalLedger) FindTerminal(_ context.Context, lookup TerminalLookup) (TerminalRecord, bool, error) {
	if l == nil {
		return TerminalRecord{}, false, ErrMissingPort
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, state := range l.terminals {
		terminal := state.terminal
		if terminalMatchesLookup(terminal, lookup) {
			return terminal, true, nil
		}
	}
	return TerminalRecord{}, false, nil
}

func (l *TerminalLedger) Terminals(_ context.Context, kind TerminalKind) ([]TerminalRecord, error) {
	if l == nil {
		return nil, ErrMissingPort
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]TerminalRecord, 0, len(l.terminals))
	for _, state := range l.terminals {
		if kind == "" || state.terminal.Kind == kind {
			out = append(out, state.terminal)
		}
	}
	return out, nil
}

func (l *TerminalLedger) Ready(context.Context) error { return nil }
func (l *TerminalLedger) Close() error                { return nil }

func (l *TerminalLedger) ensureLocked() {
	if l.currentEpoch == nil {
		l.currentEpoch = make(map[string]uint64)
	}
	if l.terminals == nil {
		l.terminals = make(map[string]terminalState)
	}
	if l.commandRecords == nil {
		l.commandRecords = make(map[string]commandState)
	}
}

func terminalKey(terminal TerminalRecord) string {
	return strings.Join([]string{
		string(terminal.Kind),
		terminal.SessionID,
		terminalIdentity(terminal),
		fmt.Sprint(terminal.Generation),
	}, "\x00")
}

func terminalIdentity(terminal TerminalRecord) string {
	switch terminal.Kind {
	case TerminalKindAgent:
		return firstNonEmpty(terminal.RunID, terminal.TurnID, terminal.ActionID, terminal.OutputSegmentID, terminal.OutputID)
	case TerminalKindTTS, TerminalKindPlayback:
		return firstNonEmpty(terminal.DeliveryID, terminal.SynthesisID, terminal.PlaybackID, terminal.OutputSegmentID, terminal.OutputID)
	case TerminalKindDeviceEffect:
		return firstNonEmpty(terminal.CommandID, terminal.EffectID, terminal.ActionID, terminal.OutputSegmentID)
	case TerminalKindDeviceTool:
		return firstNonEmpty(terminal.ActionID, terminal.CommandID)
	default:
		return firstNonEmpty(terminal.ActionID, terminal.OutputSegmentID, terminal.OutputID, terminal.TurnID)
	}
}

func terminalMatchesLookup(terminal TerminalRecord, lookup TerminalLookup) bool {
	if lookup.Kind != "" && terminal.Kind != lookup.Kind {
		return false
	}
	if strings.TrimSpace(lookup.SessionID) != "" && terminal.SessionID != strings.TrimSpace(lookup.SessionID) {
		return false
	}
	if lookup.Generation > 0 && terminal.Generation != lookup.Generation {
		return false
	}
	if strings.TrimSpace(lookup.DeliveryID) != "" && terminal.DeliveryID != strings.TrimSpace(lookup.DeliveryID) {
		return false
	}
	if strings.TrimSpace(lookup.CommandID) != "" && terminal.CommandID != strings.TrimSpace(lookup.CommandID) {
		return false
	}
	return true
}

func terminalFingerprint(terminal TerminalRecord) string {
	return stableHash(
		terminalKey(terminal),
		terminal.Status,
		terminal.ReasonCode,
		terminal.ConnectionEpoch,
		terminal.AudioEpoch,
		terminal.Revision,
		terminal.TotalChunks,
		terminal.TotalBytes,
		terminal.Unevaluable,
		terminal.Product,
		terminal.Adapter,
		terminal.CallID,
		terminal.ExecutionID,
		terminal.ToolName,
		terminal.ToolVersion,
		terminal.CapabilitySnapshotID,
		terminal.CapabilitySnapshotSHA256,
		terminal.DeviceCatalogVersion,
		terminal.RequestExpectedRevision,
		terminal.RequestObservedRevision,
		terminal.RequestFenceToken,
		terminal.RequestFenceReasonCode,
		terminal.ResultSHA256,
		string(terminal.ResultJSON),
		terminal.ErrorMessage,
	)
}

func shouldSubmitRuntimeTerminal(terminal TerminalRecord) bool {
	return IsFinalStatus(terminal.Status) &&
		(terminal.Kind == TerminalKindPlayback || terminal.Kind == TerminalKindDeviceEffect || terminal.Kind == TerminalKindDeviceTool)
}

func commandFingerprint(command DeviceCommand) string {
	return stableHash(
		command.CommandID,
		command.SessionID,
		command.IdempotencyKey,
		command.ProductAdapter,
		command.CapabilitySnapshotID,
		command.EffectKind,
		command.SemanticValue,
		command.PayloadSHA256,
		command.Generation,
		command.ConnectionEpoch,
		command.Unsupported,
	)
}

type SurfaceStore struct {
	mu            sync.Mutex
	nextRev       map[string]uint64
	runtimeRev    map[string]uint64
	runtimeCursor map[string]RuntimeEventCursor
	bySessID      map[string][]SurfaceEvent
}

func NewSurfaceStore() *SurfaceStore {
	return &SurfaceStore{
		nextRev:       make(map[string]uint64),
		runtimeRev:    make(map[string]uint64),
		runtimeCursor: make(map[string]RuntimeEventCursor),
		bySessID:      make(map[string][]SurfaceEvent),
	}
}

func (s *SurfaceStore) Append(_ context.Context, event SurfaceEvent) (SurfaceEvent, error) {
	if s == nil {
		return event, ErrMissingPort
	}
	if strings.TrimSpace(event.SessionID) == "" {
		return event, ErrInvalidScope
	}
	event.Version = firstNonEmpty(event.Version, SurfaceEventVersion)
	event.CreatedUnixMS = firstNonEmptyUnixMS(event.CreatedUnixMS)
	event = cloneSurfaceEvent(event)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nextRev == nil {
		s.nextRev = make(map[string]uint64)
	}
	if s.bySessID == nil {
		s.bySessID = make(map[string][]SurfaceEvent)
	}
	s.nextRev[event.SessionID]++
	event.Revision = s.nextRev[event.SessionID]
	s.bySessID[event.SessionID] = append(s.bySessID[event.SessionID], cloneSurfaceEvent(event))
	return event, nil
}

func (s *SurfaceStore) Resume(_ context.Context, sessionID string, afterRevision uint64) ([]SurfaceEvent, error) {
	if s == nil {
		return nil, ErrMissingPort
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	events := s.bySessID[strings.TrimSpace(sessionID)]
	out := make([]SurfaceEvent, 0, len(events))
	for _, event := range events {
		if event.Revision > afterRevision {
			out = append(out, cloneSurfaceEvent(event))
		}
	}
	return out, nil
}

func (s *SurfaceStore) CurrentRuntimeRevision(_ context.Context, sessionID string) (uint64, error) {
	if s == nil {
		return 0, ErrMissingPort
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runtimeRev[strings.TrimSpace(sessionID)], nil
}

func (s *SurfaceStore) SetRuntimeRevision(_ context.Context, sessionID string, revision uint64) error {
	if s == nil {
		return ErrMissingPort
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ErrInvalidScope
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runtimeRev == nil {
		s.runtimeRev = make(map[string]uint64)
	}
	if revision > s.runtimeRev[sessionID] {
		s.runtimeRev[sessionID] = revision
	}
	return nil
}

func (s *SurfaceStore) CurrentRuntimeEventCursor(_ context.Context, sessionID, clientTurnID string) (RuntimeEventCursor, error) {
	if s == nil {
		return RuntimeEventCursor{}, ErrMissingPort
	}
	key, err := runtimeEventCursorKey(sessionID, clientTurnID)
	if err != nil {
		return RuntimeEventCursor{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runtimeCursor[key], nil
}

func (s *SurfaceStore) SetRuntimeEventCursor(_ context.Context, cursor RuntimeEventCursor) error {
	if s == nil {
		return ErrMissingPort
	}
	key, err := runtimeEventCursorKey(cursor.SessionID, cursor.ClientTurnID)
	if err != nil || cursor.DeliverySequence == 0 {
		return ErrInvalidScope
	}
	cursor.SessionID = strings.TrimSpace(cursor.SessionID)
	cursor.ClientTurnID = strings.TrimSpace(cursor.ClientTurnID)
	cursor.RuntimeRunID = strings.TrimSpace(cursor.RuntimeRunID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runtimeCursor == nil {
		s.runtimeCursor = make(map[string]RuntimeEventCursor)
	}
	if cursor.DeliverySequence > s.runtimeCursor[key].DeliverySequence {
		s.runtimeCursor[key] = cursor
	}
	return nil
}

func runtimeEventCursorKey(sessionID, clientTurnID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	clientTurnID = strings.TrimSpace(clientTurnID)
	if sessionID == "" || clientTurnID == "" {
		return "", ErrInvalidScope
	}
	return sessionID + "\x00" + clientTurnID, nil
}

func (s *SurfaceStore) Ready(context.Context) error { return nil }
func (s *SurfaceStore) Close() error                { return nil }

func firstNonEmptyUnixMS(value int64) int64 {
	if value > 0 {
		return value
	}
	return time.Now().UTC().UnixMilli()
}
