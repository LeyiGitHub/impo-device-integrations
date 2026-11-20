package phase6

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"slices"

	"device-gateway/internal/robot"
)

const EmojiExpressionVersion = "emoji-expression.v1"
const EmojiParserVersion = "emoji-parser.v1"
const EmojiMappingVersion = "emoji-map.v1"

type EmojiExpression struct {
	ContractVersion  string `contract:"contract_version"`
	MarkerID         string `contract:"marker_id"`
	Emoji            string `contract:"emoji"`
	ParserVersion    string `contract:"parser_version"`
	MappingVersion   string `contract:"mapping_version"`
	SourceEventSeq   uint64 `contract:"source_event_seq"`
	SourceTextSHA256 string `contract:"source_text_sha256"`
	ValidUntilUnixMS int64  `contract:"valid_until_unix_ms"`
}

var legacyEmojiMappings = []struct{ Emoji, Intent, Screen string }{{"👍", "AFFIRM", ""}, {"👋", "GREET", "HAPPY"}, {"🙏", "THANK", "HAPPY"}, {"🤗", "COMFORT", ""}, {"🎉", "CELEBRATE", "HAPPY"}}

func EmojiCapabilityCard(sentence DeviceCapabilityCard) *DeviceCapabilityCard {
	card := DeviceCapabilityCard{CapabilityKey: EmojiExpressionVersion, Version: EmojiExpressionVersion, DisplayName: "Main 可选 emoji 表现", SupportedOperations: []string{"parser:" + EmojiParserVersion, "mapping:" + EmojiMappingVersion, "max_per_run:1"}}
	if slices.Contains(sentence.SupportedOperations, "emoji_direct:"+robot.DirectEmojiMappingVersion) {
		card.SupportedOperations[1] = "mapping:" + robot.DirectEmojiMappingVersion
		return &card
	}
	for _, m := range legacyEmojiMappings {
		if slices.Contains(sentence.SupportedOperations, "intent:"+m.Intent) {
			card.SupportedOperations = append(card.SupportedOperations, "emoji:"+m.Emoji)
		}
	}
	if len(card.SupportedOperations) == 3 {
		return nil
	}
	return &card
}

func (c CapabilitySnapshot) emojiOperations() []string {
	var ops []string
	count := 0
	for _, card := range c.CapabilityCards {
		if card.CapabilityKey == EmojiExpressionVersion {
			count++
			if card.Version != EmojiExpressionVersion {
				return nil
			}
			ops = card.SupportedOperations
		}
	}
	legacy := slices.Contains(ops, "mapping:"+EmojiMappingVersion)
	direct := slices.Contains(ops, "mapping:"+robot.DirectEmojiMappingVersion)
	if count != 1 || !c.SupportsSentenceExpression() || !slices.Contains(ops, "parser:"+EmojiParserVersion) || legacy == direct || !slices.Contains(ops, "max_per_run:1") {
		return nil
	}
	return ops
}

// One immutable admission per Run, never per output/connection/generation.
type EmojiClaim struct {
	TenantID, DeviceID, SessionID, RunID    string
	OutputID, SegmentID, TextSHA256         string
	ConnectionEpoch, Generation, AudioEpoch uint64
	Marker                                  EmojiExpression
}

func (c EmojiClaim) key() string         { return stableHash(c.TenantID, c.DeviceID, c.SessionID, c.RunID) }
func (c EmojiClaim) fingerprint() string { b, _ := json.Marshal(c); return stableHash(string(b)) }
func (c EmojiClaim) validate() error {
	hash, err := hex.DecodeString(c.TextSHA256)
	source, sourceErr := hex.DecodeString(c.Marker.SourceTextSHA256)
	if c.TenantID == "" || c.DeviceID == "" || c.SessionID == "" || c.RunID == "" || c.OutputID == "" || c.SegmentID == "" || c.ConnectionEpoch == 0 || c.Generation == 0 || c.AudioEpoch == 0 || c.Marker.MarkerID == "" || len(c.Marker.MarkerID) > 128 || c.Marker.SourceEventSeq == 0 || c.Marker.ValidUntilUnixMS <= 0 || err != nil || len(hash) != 32 || sourceErr != nil || len(source) != 32 {
		return ErrInvalidScope
	}
	return nil
}

type EmojiClaimStore interface {
	ClaimEmoji(context.Context, EmojiClaim) (bool, error)
}

var emojiActionProhibition = regexp.MustCompile(`(?i)(?:不要|不许|禁止|别|无需|不用)(?:再|做|做出|执行|任何|一点|身体|肢体|的|\s)*(?:动作|动一下|动了|移动|动弹|点头|摇头|歪头)|(?:do not|don't|never)\s+(?:make\s+any\s+(?:moves|gestures)|move|gesture|nod|shake\s+(?:your\s+)?head|tilt\s+(?:your\s+)?head)|\bno\s+(?:gestures|movements|motions)\b`)

func (c *Coordinator) admitEmoji(ctx context.Context, turn FinalTurn, cap CapabilitySnapshot, event *RuntimeEvent) error {
	// Emotion still drives voice style. A screenless direct renderer must not
	// receive emotion poses, including Quick/no-emoji turns and rollout-off.
	if event.Presentation != nil && len(cap.SupportedScreenEffects) == 0 {
		for _, card := range cap.CapabilityCards {
			if card.CapabilityKey == SentenceExpressionVersion && card.Version == SentenceExpressionVersion &&
				slices.Contains(card.SupportedOperations, "emoji_direct:"+robot.DirectEmojiMappingVersion) {
				copy := *event.Presentation
				copy.ScreenExpression = ""
				event.Presentation = &copy
				break
			}
		}
	}
	ops := cap.emojiOperations()
	if len(ops) == 0 && event.Emoji == nil {
		return nil
	}
	// Explicitly suppress all legacy action sources, even malformed metadata.
	intent := PresentationIntent{}
	if event.Presentation != nil {
		intent = *event.Presentation
	}
	until := intent.ValidUntilUnixMS
	if intent.SentenceExpression != nil {
		until = intent.SentenceExpression.ValidUntilUnixMS
	}
	intent.MotionCue = "MOTION_CUE_NONE"
	intent.SentenceExpression = &SentenceExpression{ContractVersion: SentenceExpressionVersion, Intent: "INTENT_NONE", ActionConstraint: "ACTION_CONSTRAINT_UNSPECIFIED", ValidUntilUnixMS: until}
	event.Presentation = &intent
	e := event.Emoji
	reason := "emoji_absent"
	defer func() {
		if c.Logger != nil {
			c.Logger.Log(ctx, slog.LevelInfo, "device_gateway.phase6.emoji", "tenant_id", turn.Scope.TenantID, "device_id", turn.Scope.DeviceID, "session_id", turn.Scope.SessionID, "run_id", turn.Scope.RunID, "trace_id", turn.Scope.TraceID, "output_segment_id", event.Output.OutputSegmentID, "reason_code", reason, "intent", intent.SentenceExpression.Intent, "emoji", intent.SentenceExpression.Emoji, "mapping_version", intent.SentenceExpression.EmojiMapping)
		}
	}()
	if e == nil {
		return nil
	}
	reason = "emoji_invalid_or_unsupported"
	_, knownDirectEmoji := robot.DirectEmojiMeanings[e.Emoji]
	allowed := slices.Contains(ops, "emoji:"+e.Emoji)
	if e.MappingVersion == robot.DirectEmojiMappingVersion {
		allowed = knownDirectEmoji
	}
	if len(ops) == 0 || e.ContractVersion != EmojiExpressionVersion || e.ParserVersion != EmojiParserVersion || (e.MappingVersion != EmojiMappingVersion && e.MappingVersion != robot.DirectEmojiMappingVersion) || !slices.Contains(ops, "mapping:"+e.MappingVersion) || event.Output.OutputLane != "SPEECH_OUTPUT_LANE_MAIN" || !allowed {
		return nil
	}
	if emojiActionProhibition.MatchString(turn.Text) {
		reason = "emoji_action_prohibited"
		return nil
	}
	if e.ValidUntilUnixMS <= c.now().UnixMilli() {
		reason = "emoji_expired"
		return nil
	}
	semantic, screen := "", ""
	direct := e.MappingVersion == robot.DirectEmojiMappingVersion
	if !direct {
		for _, m := range legacyEmojiMappings {
			if m.Emoji == e.Emoji {
				semantic, screen = m.Intent, m.Screen
			}
		}
	}
	if !direct && semantic == "" {
		return nil
	}
	deviceSupports := false
	for _, card := range cap.CapabilityCards {
		if direct && card.CapabilityKey == SentenceExpressionVersion && slices.Contains(card.SupportedOperations, "emoji_direct:"+robot.DirectEmojiMappingVersion) {
			_, deviceSupports = robot.DirectEmojiMeanings[e.Emoji]
		}
		if !direct && card.CapabilityKey == SentenceExpressionVersion && slices.Contains(card.SupportedOperations, "intent:"+semantic) {
			deviceSupports = true
		}
	}
	if !deviceSupports || !cap.SupportsMotion {
		reason = "emoji_device_unsupported"
		return nil
	}
	claim := EmojiClaim{TenantID: turn.Scope.TenantID, DeviceID: turn.Scope.DeviceID, SessionID: turn.Scope.SessionID, RunID: turn.Scope.RunID, OutputID: event.Output.OutputID, SegmentID: event.Output.OutputSegmentID, TextSHA256: stableHash(event.Output.Text), ConnectionEpoch: turn.Scope.ConnectionEpoch, Generation: turn.Revision, AudioEpoch: turn.AudioEpoch, Marker: *e}
	if err := claim.validate(); err != nil {
		reason = "emoji_identity_invalid"
		return err
	}
	store, ok := c.Terminals.(EmojiClaimStore)
	if !ok {
		reason = "emoji_store_unavailable"
		return nil
	}
	admitted, err := store.ClaimEmoji(ctx, claim)
	if err != nil {
		reason = "emoji_claim_failed"
		if errors.Is(err, ErrSentenceBindingConflict) || errors.Is(err, ErrStaleConnectionEpoch) || ctx.Err() != nil {
			return err
		}
		return nil // Failed persistence cannot authorize an action or kill speech.
	}
	if !admitted {
		reason = "emoji_run_budget_exhausted"
		return nil
	}
	if direct {
		intent.SentenceExpression.Emoji = e.Emoji
		intent.SentenceExpression.EmojiMapping = e.MappingVersion
		// A complete recording owns head, body and antennas. Keep emotion/voice
		// judgement, but do not schedule competing antenna expression for this clip.
		intent.ScreenExpression = ""
	} else {
		intent.SentenceExpression.Intent = "INTENT_" + semantic
	}
	intent.SentenceExpression.ValidUntilUnixMS = e.ValidUntilUnixMS
	// Preserve valid emotion, including an explicit confident neutral result.
	if screen != "" && (intent.ScreenExpression == "" || intent.Confidence < 0.6) && slices.Contains(cap.SupportedScreenEffects, screen) {
		intent.ScreenExpression = screen
	}
	event.Output.SuppressDeviceEffect = false
	reason = "emoji_admitted"
	return nil
}

func (l *TerminalLedger) ClaimEmoji(ctx context.Context, c EmojiClaim) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := c.validate(); err != nil {
		return false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.currentEpoch[c.SessionID] != c.ConnectionEpoch {
		return false, ErrStaleConnectionEpoch
	}
	if l.emojiClaims == nil {
		l.emojiClaims = map[string]EmojiClaim{}
	}
	if old, ok := l.emojiClaims[c.key()]; ok {
		if old.Marker.MarkerID != c.Marker.MarkerID {
			return false, nil
		}
		if old != c {
			return false, ErrSentenceBindingConflict
		}
		return true, nil
	}
	l.emojiClaims[c.key()] = c
	return true, nil
}
