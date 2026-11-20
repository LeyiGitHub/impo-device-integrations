package command

import (
	"bytes"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

var ErrCapacity = errors.New("command ledger capacity reached")
var ErrIdentityConflict = errors.New("command identity or parameters conflict")

const (
	defaultRetention  = 30 * time.Minute
	defaultMaxRecords = 4096
)

const (
	StatusCreated        = "created"
	StatusDispatched     = "dispatched"
	StatusAckSuccess     = "ack_success"
	StatusAckFailed      = "ack_failed"
	StatusDispatchFailed = "dispatch_failed"
	StatusTimedOut       = "timed_out"
	StatusCancelled      = "cancelled"
)

type Command struct {
	TenantID        string         `json:"tenant_id"`
	ProductID       string         `json:"product_id"`
	DeviceID        string         `json:"device_id"`
	CommandID       string         `json:"command_id"`
	MCPID           string         `json:"mcp_id,omitempty"`
	Method          string         `json:"method"`
	Params          map[string]any `json:"params,omitempty"`
	Status          string         `json:"status"`
	SessionID       string         `json:"session_id,omitempty"`
	ConnectionEpoch uint64         `json:"connection_epoch,omitempty"`
	ErrorCode       string         `json:"error_code,omitempty"`
	ErrorMessage    string         `json:"error_message,omitempty"`
	Result          map[string]any `json:"result,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DispatchedAt    time.Time      `json:"dispatched_at,omitempty"`
	AcknowledgedAt  time.Time      `json:"acknowledged_at,omitempty"`
}

type Ledger struct {
	mu         sync.RWMutex
	commands   map[string]*Command
	retention  time.Duration
	maxRecords int
}

func NewLedger() *Ledger {
	return newLedgerWithLimits(defaultRetention, defaultMaxRecords)
}

func newLedgerWithLimits(retention time.Duration, maxRecords int) *Ledger {
	return &Ledger{commands: map[string]*Command{}, retention: retention, maxRecords: maxRecords}
}

func (l *Ledger) CreateMCP(tenantID, productID, deviceID, commandID, method string, params map[string]any, now time.Time) (Command, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	k := key(tenantID, commandID)
	if existing := l.commands[k]; existing != nil {
		return clone(*existing), nil
	}
	for l.maxRecords > 0 && len(l.commands) >= l.maxRecords {
		if !l.evictOldestTerminalLocked() {
			return Command{}, ErrCapacity
		}
	}
	command := &Command{
		TenantID:  tenantID,
		ProductID: productID,
		DeviceID:  deviceID,
		CommandID: commandID,
		Method:    method,
		Params:    cloneMap(params),
		Status:    StatusCreated,
		CreatedAt: now,
		UpdatedAt: now,
	}
	l.commands[k] = command
	return clone(*command), nil
}

// MatchesMCP binds an acknowledgement to the original authenticated session,
// control epoch, target and arguments; a cached command is not a new query.
func (c Command) MatchesMCP(tenant, product, device, session string, epoch uint64, method string, params map[string]any) bool {
	left, e1 := json.Marshal(c.Params)
	right, e2 := json.Marshal(params)
	return e1 == nil && e2 == nil && c.TenantID == tenant && c.ProductID == product && c.DeviceID == device && c.SessionID == session && c.ConnectionEpoch == epoch && c.Method == method && bytes.Equal(left, right)
}

// ReserveMCP atomically claims the only sender of a command. Existing records
// are returned only for the identical immutable binding and are never resent.
func (l *Ledger) ReserveMCP(tenant, product, device, session string, epoch uint64, id, method string, params map[string]any, now time.Time) (Command, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	k := key(tenant, id)
	if previous := l.commands[k]; previous != nil {
		if !previous.MatchesMCP(tenant, product, device, session, epoch, method, params) {
			return clone(*previous), false, ErrIdentityConflict
		}
		return clone(*previous), false, nil
	}
	for l.maxRecords > 0 && len(l.commands) >= l.maxRecords {
		if !l.evictOldestTerminalLocked() {
			return Command{}, false, ErrCapacity
		}
	}
	created := &Command{TenantID: tenant, ProductID: product, DeviceID: device, CommandID: id, SessionID: session, ConnectionEpoch: epoch, Method: method, Params: cloneMap(params), Status: StatusCreated, CreatedAt: now, UpdatedAt: now}
	l.commands[k] = created
	return clone(*created), true, nil
}

func (l *Ledger) pruneLocked(now time.Time) {
	if l.retention > 0 {
		for key, command := range l.commands {
			if command.Terminal() && now.Sub(command.UpdatedAt) >= l.retention {
				delete(l.commands, key)
			}
		}
	}
	for l.maxRecords > 0 && len(l.commands) > l.maxRecords {
		if !l.evictOldestTerminalLocked() {
			return
		}
	}
}

func (l *Ledger) evictOldestTerminalLocked() bool {
	oldestKey := ""
	var oldest time.Time
	for key, command := range l.commands {
		if !command.Terminal() {
			continue
		}
		if oldestKey == "" || command.UpdatedAt.Before(oldest) {
			oldestKey = key
			oldest = command.UpdatedAt
		}
	}
	if oldestKey == "" {
		return false
	}
	delete(l.commands, oldestKey)
	return true
}

func (l *Ledger) Dispatched(tenantID, commandID, sessionID, mcpID string, now time.Time) (Command, bool) {
	return l.update(tenantID, commandID, func(command *Command) {
		command.SessionID = sessionID
		command.MCPID = mcpID
		command.Status = StatusDispatched
		command.DispatchedAt = now
		command.UpdatedAt = now
	})
}

func (l *Ledger) DispatchFailed(tenantID, commandID, code, message string, now time.Time) (Command, bool) {
	return l.update(tenantID, commandID, func(command *Command) {
		command.Status = StatusDispatchFailed
		command.ErrorCode = code
		command.ErrorMessage = message
		command.UpdatedAt = now
	})
}

func (l *Ledger) AckSuccess(tenantID, commandID string, result map[string]any, now time.Time) (Command, bool) {
	return l.update(tenantID, commandID, func(command *Command) {
		command.Status = StatusAckSuccess
		command.Result = cloneMap(result)
		command.AcknowledgedAt = now
		command.UpdatedAt = now
	})
}

func (l *Ledger) AckFailed(tenantID, commandID, code, message string, result map[string]any, now time.Time) (Command, bool) {
	return l.update(tenantID, commandID, func(command *Command) {
		command.Status = StatusAckFailed
		command.ErrorCode = code
		command.ErrorMessage = message
		command.Result = cloneMap(result)
		command.AcknowledgedAt = now
		command.UpdatedAt = now
	})
}

func (l *Ledger) TimedOut(tenantID, commandID, message string, now time.Time) (Command, bool) {
	return l.update(tenantID, commandID, func(command *Command) {
		command.Status = StatusTimedOut
		command.ErrorCode = "MCP_TIMEOUT"
		command.ErrorMessage = message
		command.UpdatedAt = now
	})
}

func (c Command) Terminal() bool {
	switch c.Status {
	case StatusAckSuccess, StatusAckFailed, StatusDispatchFailed, StatusTimedOut, StatusCancelled:
		return true
	default:
		return false
	}
}

func (l *Ledger) Get(tenantID, commandID string) (Command, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	command := l.commands[key(tenantID, commandID)]
	if command == nil {
		return Command{}, false
	}
	return clone(*command), true
}

func (l *Ledger) update(tenantID, commandID string, fn func(*Command)) (Command, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	command := l.commands[key(tenantID, commandID)]
	if command == nil {
		return Command{}, false
	}
	if !command.Terminal() {
		fn(command)
	}
	return clone(*command), true
}

func key(tenantID, commandID string) string {
	return tenantID + "/" + commandID
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	raw, _ := json.Marshal(in)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func clone[T any](in T) T {
	raw, _ := json.Marshal(in)
	var out T
	_ = json.Unmarshal(raw, &out)
	return out
}

// Cancelled is a caller decision, not a device acknowledgement or network timeout.
func (l *Ledger) Cancelled(tenantID, commandID string, now time.Time) (Command, bool) {
	return l.update(tenantID, commandID, func(command *Command) {
		command.Status = StatusCancelled
		command.ErrorCode = "MCP_CANCELLED"
		command.ErrorMessage = "MCP caller cancelled the request"
		command.UpdatedAt = now
	})
}
