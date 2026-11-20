package phase6

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// An outcome summarizes durable device observations, not a successful write or
// TTS completion. No events, or STARTED without its terminal, remains unclosed.
// Publication into Runtime's terminal/outbox is a separate migration boundary.
type SentenceExecutionOutcome struct {
	Command    FrozenSentenceCommand
	Events     []SentenceDeviceExecution
	Closed     bool
	Status     TerminalStatus
	ReasonCode string
}

func SummarizeSentenceExecution(f FrozenSentenceCommand, scope SentenceReceiptScope, events []SentenceDeviceExecution) (SentenceExecutionOutcome, error) {
	if err := f.ValidateExecutionPrefix(scope, events); err != nil {
		return SentenceExecutionOutcome{}, err
	}
	out := SentenceExecutionOutcome{Command: f, Events: append([]SentenceDeviceExecution(nil), events...), Status: TerminalStatusUnevaluable, ReasonCode: "sentence_execution_not_observed"}
	if len(events) == 0 {
		return out, nil
	}
	var schedule SentenceDeviceSchedule
	if err := json.Unmarshal([]byte(f.Payload), &schedule); err != nil {
		return out, err
	}
	last := map[string]SentenceDeviceExecution{}
	for _, e := range events {
		last[e.CueID] = e
	}
	out.Status, out.ReasonCode = TerminalStatusAccepted, "sentence_execution_terminal_pending"
	for _, cue := range schedule.Cues {
		e, ok := last[cue.CueID]
		if !ok || e.State == "STARTED" {
			return out, nil
		}
	}
	out.Closed, out.Status, out.ReasonCode = true, TerminalStatusCompleted, ""
	// Deterministic precedence, independent of cross-modality completion order.
	for _, state := range []string{"SKIPPED", "CANCELLED", "FAILED"} {
		for _, cue := range schedule.Cues {
			if e := last[cue.CueID]; e.State == state {
				out.Status, out.ReasonCode = TerminalStatus(state), e.ReasonCode
			}
		}
	}
	return out, nil
}

type SentenceOutcomeReader interface {
	ReadSentenceOutcome(context.Context, SentenceReceiptScope, string) (SentenceExecutionOutcome, error)
}

func (s *MySQLStore) ReadSentenceOutcome(ctx context.Context, scope SentenceReceiptScope, commandID string) (SentenceExecutionOutcome, error) {
	if s == nil || s.db == nil {
		return SentenceExecutionOutcome{}, ErrMissingPort
	}
	// Both reads see a consistent journal snapshot even if the terminal is
	// committed concurrently. A subsequent read may close an open observation.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return SentenceExecutionOutcome{}, err
	}
	defer tx.Rollback()
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM device_gateway_sentence_device_command WHERE tenant_id=? AND command_id=? AND device_id=? AND session_id=?`, scope.TenantID, commandID, scope.DeviceID, scope.SessionID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return SentenceExecutionOutcome{}, ErrSentenceExecutionConflict
	}
	if err != nil {
		return SentenceExecutionOutcome{}, err
	}
	var f FrozenSentenceCommand
	if json.Unmarshal(raw, &f) != nil {
		return SentenceExecutionOutcome{}, ErrSentenceExecutionConflict
	}
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM device_gateway_sentence_device_execution WHERE tenant_id=? AND command_id=? ORDER BY event_seq`, scope.TenantID, commandID)
	if err != nil {
		return SentenceExecutionOutcome{}, err
	}
	var events []SentenceDeviceExecution
	for rows.Next() {
		var data []byte
		var e SentenceDeviceExecution
		if err := rows.Scan(&data); err != nil {
			rows.Close()
			return SentenceExecutionOutcome{}, err
		}
		if len(events) >= 16 || json.Unmarshal(data, &e) != nil {
			rows.Close()
			return SentenceExecutionOutcome{}, ErrSentenceExecutionConflict
		}
		events = append(events, e)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return SentenceExecutionOutcome{}, err
	}
	out, err := SummarizeSentenceExecution(f, scope, events)
	if err != nil {
		return SentenceExecutionOutcome{}, err
	}
	if err := tx.Commit(); err != nil {
		return SentenceExecutionOutcome{}, err
	}
	return out, nil
}
