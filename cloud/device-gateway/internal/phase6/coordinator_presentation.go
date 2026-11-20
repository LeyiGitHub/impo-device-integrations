package phase6

import (
	"context"
	"sort"
	"time"
)

const (
	presentationQueueCapacity      = 8
	presentationExecutionTimeout   = 1500 * time.Millisecond
	presentationPersistenceTimeout = time.Second
)

type presentationTask struct {
	exec       ExecutionRef
	capability CapabilitySnapshot
	intent     PresentationIntent
	deadline   time.Time
	receipt    *RuntimeDeliveryReceipt
	commandID  string
	effectID   string
}

// PresentationExecutionIdentityProvider lets an adapter expose its existing
// durable command identity without executing or reserving a device operation.
// It must return the same identity used by ExecutePresentation.
type PresentationExecutionIdentityProvider interface {
	PresentationExecutionIdentity(PresentationIntent, ExecutionRef) (commandID, effectID string)
}

// A durable handoff is NOT a terminal. The receipt acknowledges responsibility
// for later reconciliation; it never waits for device execution on the queue.
type SentencePresentationHandoff interface {
	HandoffSentencePresentation(context.Context, CapabilitySnapshot, PresentationIntent, ExecutionRef) (bool, error)
}

func (t presentationTask) fallbackCommandID() string {
	if e := t.intent.SentenceExpression; e != nil {
		return stableID("sentence_presentation", t.exec.Scope.TenantID, t.exec.Scope.DeviceID, t.exec.Scope.SessionID, t.exec.Scope.RunID,
			t.exec.OutputSegmentID, t.exec.Generation, t.intent.IntentID, e.ContractVersion, e.Intent, e.ActionConstraint, e.ValidUntilUnixMS)
	}
	return stableID("skipped_presentation", t.exec.Scope.SessionID, t.exec.Scope.RunID,
		t.exec.OutputSegmentID, t.exec.Generation, t.intent.IntentID,
		t.intent.ScreenExpression, t.intent.MotionCue, t.intent.DeviceEffect, t.intent.PolicyVersion)
}

// presentationQueue has one ProcessPCM owner and one worker. No worker mutates
// the caller's result or delivers live surfaces. Accepted tasks expire from
// enqueue time, so a backlog cannot borrow the next turn's time to perform an
// old action. The end-of-stream join preserves ProcessPCM's receipt contract;
// its bound assumes ports honor their execution/persistence contexts.
type presentationQueue struct {
	coordinator *Coordinator
	jobs        chan presentationTask
	done        chan ProcessResult
}

func (c *Coordinator) startPresentationQueue(ctx context.Context) *presentationQueue {
	q := &presentationQueue{coordinator: c, jobs: make(chan presentationTask, presentationQueueCapacity), done: make(chan ProcessResult, 1)}
	go func() {
		var result ProcessResult
		for task := range q.jobs {
			durable, err := q.execute(ctx, &result, task)
			if err != nil {
				result.DeliveryErrors = append(result.DeliveryErrors, safeError(err))
			}
			if durable {
				task.receipt.Complete(nil)
			} else {
				task.receipt.Complete(err)
			}
		}
		q.done <- result
	}()
	return q
}

func (q *presentationQueue) submit(ctx context.Context, result *ProcessResult, turn FinalTurn, capability CapabilitySnapshot, output TextOutput, intent PresentationIntent, receipt *RuntimeDeliveryReceipt, bindings ...*SentenceAudioBinding) error {
	receipt.Defer()
	deadline := time.Now().Add(presentationExecutionTimeout)
	if expiry := time.UnixMilli(intent.ValidUntilUnixMS); intent.ValidUntilUnixMS > 0 && expiry.Before(deadline) {
		deadline = expiry
	}
	if expression := intent.SentenceExpression; expression != nil && expression.ValidUntilUnixMS > 0 {
		if expiry := time.UnixMilli(expression.ValidUntilUnixMS); expiry.Before(deadline) {
			deadline = expiry
		}
	}
	exec, err := q.coordinator.preparePresentation(ctx, result, turn, output, &intent, bindings...)
	if err != nil {
		receipt.Complete(err)
		return err
	}
	task := presentationTask{exec: exec, capability: capability, intent: intent, deadline: deadline, receipt: receipt}
	task.commandID, task.effectID = task.fallbackCommandID(), task.fallbackCommandID()
	if identity, ok := q.coordinator.Adapter.(PresentationExecutionIdentityProvider); ok {
		task.commandID, task.effectID = identity.PresentationExecutionIdentity(intent, exec)
	}
	if durable, found, err := q.replay(ctx, result, task); found || err != nil {
		if durable {
			receipt.Complete(nil)
		} else {
			receipt.Complete(err)
		}
		return err
	}
	select {
	case q.jobs <- task:
		return nil
	default:
		// A schedule can already be on its original media writer. Saturation
		// cannot fabricate SKIPPED over that execution. Preserve responsibility.
		if handled, err := q.handoff(ctx, task); handled || err != nil {
			receipt.Complete(err)
			return err
		}
		// Saturation is a durable outcome, not a silent drop or a device call on
		// the Runtime receive loop. Replay must retain this skipped decision.
		durable, err := q.skip(ctx, result, task, TerminalStatusSkipped, "presentation_queue_full")
		if durable {
			receipt.Complete(nil)
		} else {
			receipt.Complete(err)
		}
		return err
	}
}

func (q *presentationQueue) execute(ctx context.Context, result *ProcessResult, task presentationTask) (bool, error) {
	// Off the TTS callback: normal handoff storage never delays subsequent PCM
	// chunks, and the old 1.5s device-tool execution timer does not apply here.
	if handled, err := q.handoff(ctx, task); handled || err != nil {
		return err == nil, err
	}
	if durable, found, err := q.replay(ctx, result, task); found || err != nil {
		return durable, err
	}
	effectCtx, cancel := context.WithDeadline(ctx, task.deadline)
	defer cancel()
	if effectCtx.Err() != nil {
		return q.skip(ctx, result, task, statusForContext(effectCtx, TerminalStatusTimedOut), reasonForContext(effectCtx, "presentation_expired"))
	}
	return q.coordinator.executePresentation(effectCtx, result, task.capability, task.intent, task.exec)
}

func (q *presentationQueue) handoff(ctx context.Context, task presentationTask) (bool, error) {
	if task.intent.SentenceExpression == nil || task.exec.SentenceBinding == nil {
		return false, nil
	}
	port, ok := q.coordinator.Adapter.(SentencePresentationHandoff)
	if !ok {
		return false, nil
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), presentationPersistenceTimeout)
	defer cancel()
	return port.HandoffSentencePresentation(persistCtx, task.capability, task.intent, task.exec)
}

func (q *presentationQueue) replay(ctx context.Context, result *ProcessResult, task presentationTask) (bool, bool, error) {
	// A prior queue-full/expired/cancelled disposition is just as immutable as a
	// physical terminal. Do not turn its replay into a new device command.
	lookupCtx, cancelLookup := context.WithTimeout(context.WithoutCancel(ctx), presentationPersistenceTimeout)
	previous, found, err := q.coordinator.Terminals.FindTerminal(lookupCtx, TerminalLookup{
		Kind: TerminalKindDeviceEffect, SessionID: task.exec.Scope.SessionID,
		CommandID: task.commandID, Generation: task.exec.Generation,
	})
	cancelLookup()
	if err != nil {
		return false, false, err
	}
	if found {
		// The existing terminal remains authoritative across a later connection
		// epoch or TTL. Repair a missing surface without rewriting its terminal.
		durable, err := q.coordinator.replayPresentationResult(ctx, result, previous, task.exec)
		return durable, true, err
	}
	return false, false, nil
}

func (q *presentationQueue) skip(ctx context.Context, result *ProcessResult, task presentationTask, status TerminalStatus, reason string) (bool, error) {
	terminal := terminalFromExecution(TerminalKindDeviceEffect, status, reason, task.exec, q.coordinator.now())
	terminal.CommandID = task.commandID
	terminal.EffectID = task.effectID
	return q.coordinator.recordPresentationResult(ctx, result, DeviceEffectResult{Terminal: terminal}, task.exec, nil)
}

func (q *presentationQueue) finish(result *ProcessResult) {
	close(q.jobs)
	effects := <-q.done
	result.DeviceEffectTerminals = append(result.DeviceEffectTerminals, effects.DeviceEffectTerminals...)
	result.UnsupportedDowngrades = append(result.UnsupportedDowngrades, effects.UnsupportedDowngrades...)
	result.DeliveryErrors = append(result.DeliveryErrors, effects.DeliveryErrors...)
	result.SurfaceEvents = append(result.SurfaceEvents, effects.SurfaceEvents...)
	sort.SliceStable(result.SurfaceEvents, func(i, j int) bool { return result.SurfaceEvents[i].Revision < result.SurfaceEvents[j].Revision })
	if effects.SurfaceRevision > result.SurfaceRevision {
		result.SurfaceRevision = effects.SurfaceRevision
	}
}
