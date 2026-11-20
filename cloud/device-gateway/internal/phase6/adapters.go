package phase6

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type FixtureProductAdapter struct {
	name           string
	product        string
	deviceClass    DeviceClass
	supportsScreen bool
	supportsMotion bool
	ledger         TerminalRepository
	clock          func() time.Time
}

func NewSpeakerFixtureAdapter(ledger TerminalRepository) *FixtureProductAdapter {
	return &FixtureProductAdapter{
		name:        "speaker.fixture.v1",
		product:     "speaker",
		deviceClass: DeviceClassSpeaker,
		ledger:      ledger,
		clock:       func() time.Time { return time.Now().UTC() },
	}
}

func NewTabletFixtureAdapter(ledger TerminalRepository) *FixtureProductAdapter {
	return &FixtureProductAdapter{
		name:           "tablet.fixture.v1",
		product:        "tablet",
		deviceClass:    DeviceClassTablet,
		supportsScreen: true,
		ledger:         ledger,
		clock:          func() time.Time { return time.Now().UTC() },
	}
}

func NewReachyFixtureAdapter(ledger TerminalRepository) *FixtureProductAdapter {
	return &FixtureProductAdapter{
		name:           "reachy.fixture.v1",
		product:        "reachy",
		deviceClass:    DeviceClassReachy,
		supportsScreen: true,
		supportsMotion: true,
		ledger:         ledger,
		clock:          func() time.Time { return time.Now().UTC() },
	}
}

func (a *FixtureProductAdapter) Name() string {
	if a == nil {
		return ""
	}
	return a.name
}

func (a *FixtureProductAdapter) ExecutePresentation(ctx context.Context, snapshot CapabilitySnapshot, intent PresentationIntent, exec ExecutionRef) (DeviceEffectResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if a == nil {
		return DeviceEffectResult{}, ErrMissingPort
	}
	if err := snapshot.ValidateForScope(exec.Scope); err != nil {
		return DeviceEffectResult{}, err
	}
	now := a.now()
	terminal := terminalFromExecution(TerminalKindDeviceEffect, TerminalStatusCompleted, "effects_applied", exec, now)
	terminal.Product = firstNonEmpty(snapshot.Product, a.product)
	terminal.Adapter = a.name
	terminal.CommandID = stableID("effect", exec.Scope.SessionID, exec.Scope.RunID, exec.Scope.TurnID, exec.OutputSegmentID, exec.Generation, snapshot.SnapshotID)
	terminal.EffectID = terminal.CommandID
	terminal.CapabilityKey = "presentation_intent"
	terminal.CapabilityVersion = GatewayPolicyVersion
	terminal.GatewayInstanceID = snapshot.GatewayInstanceID
	terminal.ConnectionEpochToken = firstNonEmpty(snapshot.ConnectionEpochToken, fmt.Sprint(snapshot.ConnectionEpoch))
	terminal.Unevaluable = strings.EqualFold(snapshot.RealDeviceEvidenceState, string(TerminalStatusUnevaluable))

	if err := ctx.Err(); err != nil {
		terminal.Status = statusForContext(ctx, TerminalStatusCancelled)
		terminal.ReasonCode = reasonForContext(ctx, "device_effect_cancelled")
		return DeviceEffectResult{Terminal: terminal}, err
	}

	effects := presentationEffects(intent)
	if len(effects) == 0 {
		terminal.Status = TerminalStatusSkipped
		terminal.ReasonCode = "no_device_effect"
		return DeviceEffectResult{Terminal: terminal}, nil
	}

	var result DeviceEffectResult
	for _, effect := range effects {
		supported := a.supports(effect.kind, snapshot)
		if !supported {
			result.UnsupportedEffects = append(result.UnsupportedEffects, effect.kind)
			continue
		}
		command := DeviceCommand{
			CommandID:            stableID("cmd", a.name, snapshot.SnapshotID, effect.kind, effect.value, exec.Generation, exec.Scope.ConnectionEpoch),
			SessionID:            exec.Scope.SessionID,
			IdempotencyKey:       firstNonEmpty(exec.IdempotencyKey, stableID("idem", exec.Scope.IdempotencyKey, effect.kind, effect.value)),
			ProductAdapter:       a.name,
			CapabilitySnapshotID: snapshot.SnapshotID,
			EffectKind:           effect.kind,
			SemanticValue:        effect.value,
			Generation:           exec.Generation,
			ConnectionEpoch:      exec.Scope.ConnectionEpoch,
		}
		command.PayloadSHA256 = commandFingerprint(command)
		if a.ledger != nil {
			reserved, _, err := a.ledger.ReserveCommand(ctx, command)
			if err != nil {
				terminal.Status = TerminalStatusFailed
				terminal.ReasonCode = "command_idempotency_conflict"
				result.Terminal = terminal
				return result, err
			}
			command = reserved
		}
		result.Commands = append(result.Commands, command)
	}

	if len(result.UnsupportedEffects) > 0 {
		terminal.Status = TerminalStatusDowngraded
		terminal.ReasonCode = "unsupported_effect_downgraded"
	}
	if len(result.Commands) == 0 && len(result.UnsupportedEffects) > 0 {
		terminal.CommandID = stableID("downgrade", a.name, snapshot.SnapshotID, strings.Join(result.UnsupportedEffects, ","), exec.Generation)
	}
	result.Terminal = terminal
	return result, nil
}

func (a *FixtureProductAdapter) supports(kind string, snapshot CapabilitySnapshot) bool {
	switch kind {
	case "screen_expression":
		return a.supportsScreen && snapshot.SupportsScreen
	case "motion_cue":
		return a.supportsMotion && snapshot.SupportsMotion
	case "device_effect":
		return a.supportsMotion && snapshot.SupportsMotion
	default:
		return false
	}
}

func (a *FixtureProductAdapter) now() time.Time {
	if a == nil || a.clock == nil {
		return time.Now().UTC()
	}
	return a.clock().UTC()
}

type semanticEffect struct {
	kind  string
	value string
}

func presentationEffects(intent PresentationIntent) []semanticEffect {
	var effects []semanticEffect
	if value := strings.TrimSpace(intent.ScreenExpression); value != "" {
		effects = append(effects, semanticEffect{kind: "screen_expression", value: value})
	}
	if value := strings.TrimSpace(intent.MotionCue); value != "" {
		effects = append(effects, semanticEffect{kind: "motion_cue", value: value})
	}
	if value := strings.TrimSpace(intent.DeviceEffect); value != "" {
		effects = append(effects, semanticEffect{kind: "device_effect", value: value})
	}
	return effects
}

func FixtureCapability(scope Scope, class DeviceClass) CapabilitySnapshot {
	snapshot := CapabilitySnapshot{
		SnapshotID:              stableID("caps", scope.DeviceID, scope.SessionID, scope.ConnectionEpoch, class),
		Version:                 CapabilitySnapshotVersion,
		DeviceID:                scope.DeviceID,
		SessionID:               scope.SessionID,
		TenantID:                scope.TenantID,
		SubjectID:               scope.SubjectID,
		ProductID:               string(class),
		GatewayInstanceID:       scope.GatewayInstanceID,
		Product:                 string(class),
		ProductKey:              string(class),
		DeviceCatalogVersion:    CapabilitySnapshotVersion,
		DeviceClass:             class,
		ConnectionEpoch:         scope.ConnectionEpoch,
		ConnectionEpochToken:    fmt.Sprint(scope.ConnectionEpoch),
		SupportsVoice:           true,
		SupportsPlayback:        true,
		CapturedUnixMS:          time.Now().UTC().UnixMilli(),
		Source:                  "fixture",
		RealDeviceEvidenceState: string(TerminalStatusUnevaluable),
	}
	switch class {
	case DeviceClassSpeaker:
	case DeviceClassTablet:
		snapshot.SupportsScreen = true
		snapshot.SupportedScreenEffects = []string{"screen_expression"}
	case DeviceClassReachy:
		snapshot.SupportsScreen = true
		snapshot.SupportsMotion = true
		snapshot.SupportedScreenEffects = []string{"screen_expression"}
		snapshot.SupportedMotionEffects = []string{"motion_cue", "device_effect"}
	default:
		snapshot.Product = "unknown"
		snapshot.DeviceClass = class
	}
	return snapshot
}

func UnsupportedEffectTerminal(scope Scope, snapshot CapabilitySnapshot, intent PresentationIntent, exec ExecutionRef, reason string) TerminalRecord {
	terminal := terminalFromExecution(TerminalKindDeviceEffect, TerminalStatusDowngraded, firstNonEmpty(reason, "unsupported_effect_downgraded"), exec, time.Now().UTC())
	terminal.Product = snapshot.Product
	terminal.Adapter = fmt.Sprintf("%s.unsupported", snapshot.DeviceClass)
	terminal.CommandID = stableID("downgrade", scope.SessionID, intent.IntentID, exec.Generation, snapshot.SnapshotID)
	terminal.EffectID = terminal.CommandID
	terminal.CapabilityKey = "presentation_intent"
	terminal.CapabilityVersion = GatewayPolicyVersion
	terminal.GatewayInstanceID = snapshot.GatewayInstanceID
	terminal.ConnectionEpochToken = firstNonEmpty(snapshot.ConnectionEpochToken, fmt.Sprint(snapshot.ConnectionEpoch))
	terminal.Unevaluable = strings.EqualFold(snapshot.RealDeviceEvidenceState, string(TerminalStatusUnevaluable))
	return terminal
}
