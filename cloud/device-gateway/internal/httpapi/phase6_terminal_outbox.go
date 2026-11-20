package httpapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"device-gateway/internal/phase6"
)

const (
	phase6RuntimeTerminalPollInterval = time.Second
	phase6RuntimeTerminalRetryDelay   = 2 * time.Second
	phase6RuntimeTerminalStoreTimeout = 3 * time.Second
	phase6RuntimeTerminalBatchSize    = 100
	phase6RuntimeTerminalMinimumLease = 30 * time.Second
)

var phase6RuntimeTerminalOutboxOwner = phase6.NewRuntimeTerminalOwner("runtime-terminal-outbox")

func (s *Server) startPhase6RuntimeTerminalOutbox() {
	if s == nil || !s.config.Phase6Gateway.Enabled() || s.phase6Store == nil {
		return
	}
	s.phase6Store.SetRuntimeTerminalSynchronousLease(s.phase6RuntimeTerminalLeaseDuration())
	s.phase6OutboxCtx, s.phase6OutboxCancel = context.WithCancel(context.Background())
	s.phase6OutboxWG.Add(1)
	go func() {
		defer s.phase6OutboxWG.Done()
		s.runPhase6RuntimeTerminalOutbox(s.phase6OutboxCtx)
	}()
}

func (s *Server) runPhase6RuntimeTerminalOutbox(ctx context.Context) {
	ticker := time.NewTicker(phase6RuntimeTerminalPollInterval)
	defer ticker.Stop()
	for {
		s.flushPhase6RuntimeTerminalOutbox(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) flushPhase6RuntimeTerminalOutbox(ctx context.Context) {
	if s == nil || s.phase6Store == nil || ctx.Err() != nil {
		return
	}
	// Reconcile even while dispatch is disabled: toggling rollout must not
	// abandon previously accepted durable responsibilities after restart.
	if store, ok := s.phase6Store.(phase6.SentenceHandoffStore); ok {
		checkCtx, cancel := context.WithTimeout(ctx, phase6RuntimeTerminalStoreTimeout)
		_, err := store.ReconcileSentenceHandoffs(checkCtx, phase6RuntimeTerminalBatchSize)
		cancel()
		if err != nil {
			s.warn(ctx, "device_gateway.phase6.sentence_reconcile.failed", "", map[string]any{"error": err.Error()})
		}
	}
	claims, err := s.phase6Store.ClaimRuntimeTerminals(
		ctx,
		phase6RuntimeTerminalOutboxOwner,
		s.phase6RuntimeTerminalLeaseDuration(),
		phase6RuntimeTerminalBatchSize,
	)
	if err != nil {
		s.warn(ctx, "device_gateway.phase6.runtime_terminal_outbox.claim_failed", "", map[string]any{
			"error": err.Error(), "policy": phase6.GatewayPolicyVersion,
		})
		return
	}
	for _, claim := range claims {
		if ctx.Err() != nil {
			return
		}
		terminal := claim.Terminal
		attemptCtx, cancel := context.WithTimeout(ctx, s.phase6TerminalRequestTimeout())
		err := s.submitClaimedPhase6RuntimeTerminal(attemptCtx, claim)
		cancel()
		if err != nil {
			eventName := "device_gateway.phase6.runtime_terminal_outbox.retry_failed"
			if errors.Is(err, errPhase6RuntimeTerminalDeadLettered) {
				eventName = "device_gateway.phase6.runtime_terminal_outbox.dead_lettered"
			}
			s.warn(ctx, eventName, terminal.SessionID, map[string]any{
				"terminal_kind": string(terminal.Kind), "status": string(terminal.Status),
				"error": err.Error(), "policy": phase6.GatewayPolicyVersion,
				"run_id": terminal.RunID, "turn_id": terminal.TurnID,
				"action_id": terminal.ActionID, "playback_id": terminal.PlaybackID,
				"delivery_id": terminal.DeliveryID, "effect_id": terminal.EffectID,
				"command_id": terminal.CommandID, "lease_owner": claim.Owner,
			})
		}
	}
}

func (s *Server) submitClaimedPhase6RuntimeTerminal(ctx context.Context, claim phase6.RuntimeTerminalClaim) error {
	terminal := claim.Terminal
	if owned, err := s.ls26UplinkOwnsTerminal(ctx, terminal); err != nil {
		return err
	} else if owned {
		return s.phase6Store.MarkClaimedRuntimeTerminalDeadLetter(ctx, claim, "impo_owned_local_receipt_only")
	}
	var err error
	switch terminal.Kind {
	case phase6.TerminalKindPlayback:
		err = s.submitPhase6PlaybackTerminalRPC(ctx, terminal)
	case phase6.TerminalKindDeviceEffect:
		err = s.submitPhase6DeviceEffectTerminalRPC(ctx, terminal)
	case phase6.TerminalKindDeviceTool:
		err = s.submitPhase6DeviceToolTerminalRPC(ctx, terminal)
	default:
		return fmt.Errorf("unsupported phase6 Runtime terminal kind %q", terminal.Kind)
	}
	markCtx, cancel := context.WithTimeout(context.Background(), phase6RuntimeTerminalStoreTimeout)
	defer cancel()
	if err == nil {
		return s.phase6Store.MarkClaimedRuntimeTerminalSubmitted(markCtx, claim)
	}
	var markErr error
	if phase6RuntimeTerminalPermanentError(err) {
		markErr = s.phase6Store.MarkClaimedRuntimeTerminalDeadLetter(markCtx, claim, err.Error())
	} else {
		nextAttempt := time.Now().UTC().Add(phase6RuntimeTerminalRetryDelay)
		markErr = s.phase6Store.MarkClaimedRuntimeTerminalAttempt(markCtx, claim, err.Error(), nextAttempt)
	}
	if markErr != nil {
		return errors.Join(err, markErr)
	}
	if phase6RuntimeTerminalPermanentError(err) {
		return errors.Join(errPhase6RuntimeTerminalDeadLettered, err)
	}
	return err
}

func (s *Server) phase6TerminalRequestTimeout() time.Duration {
	if s != nil && s.config.Phase6Gateway.RequestTimeout > 0 {
		return s.config.Phase6Gateway.RequestTimeout
	}
	return 10 * time.Second
}

func (s *Server) phase6RuntimeTerminalLeaseDuration() time.Duration {
	leaseDuration := s.phase6TerminalRequestTimeout() + 2*phase6RuntimeTerminalStoreTimeout
	if leaseDuration < phase6RuntimeTerminalMinimumLease {
		return phase6RuntimeTerminalMinimumLease
	}
	return leaseDuration
}
