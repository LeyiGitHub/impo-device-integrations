package phase6

import (
	"context"
	"errors"
	"strings"
	"time"
)

// PresentationCadenceClaim rate-limits attempts, not claimed physical effects.
// Actual completion remains exclusively in the device terminal ledger.
type PresentationCadenceClaim struct {
	Scope        Scope
	Family       string
	Semantic     string
	Cooldown     time.Duration
	RepeatWindow time.Duration
}

type PresentationCadenceStore interface {
	ClaimPresentationCadence(context.Context, PresentationCadenceClaim) (bool, string, error)
}

type presentationCadenceState struct {
	Semantic    string
	NextAllowed int64
	RepeatUntil int64
}

func validatePresentationCadence(claim PresentationCadenceClaim) error {
	if strings.TrimSpace(claim.Scope.DeviceID) == "" || strings.TrimSpace(claim.Scope.SessionID) == "" || claim.Scope.ConnectionEpoch == 0 || strings.TrimSpace(claim.Family) == "" || strings.TrimSpace(claim.Semantic) == "" || len(claim.Semantic) > 128 || claim.Cooldown < 0 || claim.RepeatWindow < 0 || claim.Cooldown > 24*time.Hour || claim.RepeatWindow > 24*time.Hour {
		return errors.New("invalid presentation cadence scope")
	}
	return nil
}

func presentationCadenceReason(state presentationCadenceState, claim PresentationCadenceClaim, now int64) string {
	if state.NextAllowed > now {
		return "presentation_cooldown"
	}
	if state.Semantic == claim.Semantic && state.RepeatUntil > now {
		return "presentation_repeat_merged"
	}
	return ""
}

// This implementation is only used by the explicit test double. Production
// uses a MySQL row lock and the database clock across connections and replicas.
func (l *TerminalLedger) ClaimPresentationCadence(ctx context.Context, claim PresentationCadenceClaim) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	if err := validatePresentationCadence(claim); err != nil {
		return false, "", err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if epoch := l.currentEpoch[claim.Scope.SessionID]; epoch > claim.Scope.ConnectionEpoch {
		return false, "", ErrStaleConnectionEpoch
	}
	if l.cadence == nil {
		l.cadence = make(map[string]presentationCadenceState)
	}
	key := stableHash(claim.Scope.DeviceID + "\x00" + claim.Family)
	now := time.Now().UnixMilli()
	if reason := presentationCadenceReason(l.cadence[key], claim, now); reason != "" {
		return false, reason, nil
	}
	l.cadence[key] = presentationCadenceState{Semantic: claim.Semantic, NextAllowed: now + claim.Cooldown.Milliseconds(), RepeatUntil: now + claim.RepeatWindow.Milliseconds()}
	return true, "", nil
}
