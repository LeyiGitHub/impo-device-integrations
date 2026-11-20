package httpapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
)

func TestSentencePreparationNegotiatedHintBeforeOriginalSchedule(t *testing.T) {
	var request phase6.PlaybackRequest
	s, _, w, start, control, media := sentenceEgressFixture(t, func(s *Session, r *phase6.PlaybackRequest) {
		caps, _ := s.param.Presentation.Snapshot()
		caps.CapabilityRevision = robot.LocalEmojiCapabilityRevision
		caps.PreparationProtocol = "emoji-preparation.v1"
		caps.SemanticTokens = map[string][]string{}
		raw, _ := json.Marshal(caps)
		if err := json.Unmarshal(raw, &s.param.Presentation); err != nil {
			t.Fatal(err)
		}
		r.SentenceExpression.Intent = "INTENT_NONE"
		r.SentenceExpression.ActionConstraint = "ACTION_CONSTRAINT_UNSPECIFIED"
		r.SentenceExpression.Emoji = "😂"
		r.SentenceExpression.EmojiMapping = robot.DirectEmojiMappingVersion
		card := phase6.SentenceExpressionCapabilityCard()
		card.SupportedOperations = []string{"emoji_direct:" + robot.DirectEmojiMappingVersion}
		r.SentenceCapability.CapabilityCards = []phase6.DeviceCapabilityCard{card}
		request = *r
	})
	before := len(s.phase6PlaybackGenerations)
	control.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	phase6SessionPlaybackPort{session: s}.PrepareSentence(context.Background(), request)
	h := control.readJSON(t)
	if h["event"] != "prepare" || h["emoji"] != "😂" || h["delivery_id"] != request.DeliveryID || h["control_epoch"] != "7" {
		t.Fatal(h)
	}
	if len(s.phase6PlaybackGenerations) != before || len(s.sentenceIssued) != 0 {
		t.Fatal("hint mutated playback or issued a command")
	}
	if _, err := s.writeSentencePCMStart(w, start); err != nil {
		t.Fatal(err)
	}
	schedule := control.readJSON(t)
	cues := schedule["cues"].([]any)
	if schedule["event"] != "schedule" || cues[0].(map[string]any)["cue_id"] != h["cue_id"] {
		t.Fatal("selection changed", schedule, h)
	}
	if media.readJSON(t)["event"] != "start" {
		t.Fatal("missing audio")
	}
}

func TestSentencePreparationSkipsLegacyAndWrongOwner(t *testing.T) {
	for _, mode := range []string{"legacy", "wrong_owner", "cancelled", "epoch"} {
		t.Run(mode, func(t *testing.T) {
			var request phase6.PlaybackRequest
			s, _, w, start, control, _ := sentenceEgressFixture(t, func(s *Session, r *phase6.PlaybackRequest) { request = *r })
			caps, _ := s.param.Presentation.Snapshot()
			caps.CapabilityRevision, caps.PreparationProtocol = robot.LocalEmojiCapabilityRevision, "emoji-preparation.v1"
			caps.SemanticTokens = map[string][]string{}
			if mode == "legacy" {
				caps.PreparationProtocol = ""
			}
			raw, _ := json.Marshal(caps)
			json.Unmarshal(raw, &s.param.Presentation)
			e := *request.SentenceExpression
			e.Emoji, e.EmojiMapping = "😂", robot.DirectEmojiMappingVersion
			request.SentenceExpression = &e
			if mode == "wrong_owner" {
				request.Scope.DeviceID = "other"
			}
			if mode == "epoch" {
				request.Scope.ConnectionEpoch++
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			phase6SessionPlaybackPort{session: s}.PrepareSentence(ctx, request)
			// Existing schedule remains first; no hint to legacy/stale scopes.
			s.param.Presentation = expressiveAdvertisement(t)
			if _, err := s.writeSentencePCMStart(w, start); err != nil {
				t.Fatal(err)
			}
			if control.readJSON(t)["event"] != "schedule" {
				t.Fatal("unexpected hint")
			}
		})
	}
}
