package httpapi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/ws"
)

type sentenceEgressTestStore struct {
	*phase6.MemoryStore
	mu      sync.Mutex
	command *phase6.FrozenSentenceCommand
	fail    bool
	onClaim func()
}

func (s *sentenceEgressTestStore) ClaimSentenceCommand(ctx context.Context, f phase6.FrozenSentenceCommand) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onClaim != nil {
		s.onClaim()
	}
	if s.fail {
		return false, errors.New("store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.command != nil {
		if *s.command != f {
			return false, phase6.ErrSentenceBindingConflict
		}
		return true, nil
	}
	s.command = &f
	return false, nil
}
func (*sentenceEgressTestStore) RecordSentenceExecution(context.Context, phase6.SentenceReceiptScope, phase6.SentenceDeviceExecution) (bool, error) {
	return false, phase6.ErrMissingPort
}

func sentenceSocket(t *testing.T) (*ws.Conn, *testWSClient) {
	t.Helper()
	connected := make(chan *ws.Conn, 1)
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := ws.Accept(w, r)
		if err != nil {
			return
		}
		connected <- c
	}))
	t.Cleanup(h.Close)
	client := dialRobotWSPath(t, h.URL, "", "/test")
	c := <-connected
	t.Cleanup(func() { client.close(); _ = c.Close() })
	return c, client
}

func sentenceEgressFixture(t *testing.T, configure ...func(*Session, *phase6.PlaybackRequest)) (*Session, *sentenceEgressTestStore, *pendingPCMStreamWrite, map[string]any, *testWSClient, *testWSClient) {
	t.Helper()
	store := &sentenceEgressTestStore{MemoryStore: phase6.NewMemoryStore()}
	server := NewServer(testConfig(), observability.New(io.Discard))
	t.Cleanup(func() { _ = server.Close() })
	server.phase6Store = &sentenceCloseoutTestStore{sentenceEgressTestStore: store}
	server.sentenceEgressEnabled = true
	s := newSession(context.Background(), server, server.config.Binding, nil, robot.InteractionParam{VoiceStateSnapshot: true, MediaWebSocket: true, PCMStreamPlayback: true, Presentation: expressiveAdvertisement(t)}, "http://gateway.test")
	t.Cleanup(s.shutdown)
	control, controlClient := sentenceSocket(t)
	media, mediaClient := sentenceSocket(t)
	s.controlMu.Lock()
	s.conn = control
	s.controlEpoch = 7
	s.controlMu.Unlock()
	s.mediaMu.Lock()
	s.mediaConn = media
	s.mediaEpoch = 9
	s.mediaMu.Unlock()
	r := phase6.PlaybackRequest{Scope: phase6.Scope{RequestID: "request-sentence", TraceID: "trace-sentence", IdempotencyKey: "idem-sentence", TenantID: s.TenantID, DeviceID: s.DeviceID, SessionID: s.ID, RunID: "run-sentence", TurnID: "turn-sentence", ConnectionEpoch: 7},
		DeliveryID: "delivery-sentence", OutputID: "main", OutputSegmentID: "main:first", Generation: 2, AudioEpoch: 3, Text: "收到。",
		StartedUnixMS:      time.Now().UnixMilli(),
		SentenceCapability: phase6.CapabilitySnapshot{SnapshotID: "snap", ContentSHA256: "hash", TenantID: s.TenantID, DeviceID: s.DeviceID, SessionID: s.ID, ConnectionEpoch: 7},
		SentenceExpression: &phase6.SentenceExpression{ContractVersion: phase6.SentenceExpressionVersion, Intent: "INTENT_AFFIRM", ActionConstraint: "ACTION_CONSTRAINT_NOD", ValidUntilUnixMS: time.Now().Add(time.Minute).UnixMilli()}}
	if err := store.SetConnectionEpoch(context.Background(), s.ID, 7); err != nil {
		t.Fatal(err)
	}
	r.SentenceCapability.CapabilityCards = []phase6.DeviceCapabilityCard{phase6.SentenceExpressionCapabilityCard()}
	for _, apply := range configure {
		apply(s, &r)
	}
	tts, err := s.phase6PhysicalPlaybackTTS(r)
	if err != nil {
		t.Fatal(err)
	}
	pending := &pendingTTSAudio{plan: tts}
	s.agentStateMu.Lock()
	s.audioEpoch = 3
	s.pendingTTS[tts.DeliveryId] = pending
	s.activePCMStream = &activePCMStream{tts: tts, pending: pending, done: make(chan struct{}), cancellationStarted: make(chan struct{}), inputEnded: make(chan struct{}), pendingPCMStreamCancel: pendingPCMStreamCancel{streamID: "stream", deliveryID: tts.DeliveryId, playbackGeneration: tts.PlaybackGeneration}}
	s.agentStateMu.Unlock()
	if err := s.declareSentencePlayback(r, tts); err != nil {
		t.Fatal(err)
	}
	w := &pendingPCMStreamWrite{tts: tts, streamID: "stream", pending: pending, ownerRunID: r.Scope.RunID, ownerAudioEpoch: 3, ownerPlaybackGeneration: tts.PlaybackGeneration, start: true, pcm: []byte{1, 2}}
	frame := robot.PCMStreamStartFrame("", "", "stream", tts.DeliveryId, 16000, 1, tts.PlaybackGeneration, true, false, 0)
	return s, store, w, frame, controlClient, mediaClient
}

// Exercise the actual Control + Media writer, not only the frozen command
// builder: direct emoji deliberately has NONE intent and no screen expression.
func TestSentenceEgressDirectEmojiWithoutLegacyIntentWritesSchedule(t *testing.T) {
	for _, emoji := range []string{"🎉", "🙏", "😮‍💨", "😄"} {
		t.Run(emoji, func(t *testing.T) {
			s, store, w, frame, control, media := sentenceEgressFixture(t, func(s *Session, r *phase6.PlaybackRequest) {
				caps, ok := s.param.Presentation.Snapshot()
				if !ok {
					t.Fatal("invalid fixture capabilities")
				}
				caps.CapabilityRevision = robot.EmojiPerformanceCapabilityRevision
				caps.SemanticTokens = map[string][]string{"MOTION": {emoji}, "EXPRESSION": {"HAPPY"}}
				raw, err := json.Marshal(caps)
				if err != nil {
					t.Fatal(err)
				}
				s.param.Presentation = robot.PresentationAdvertisement(raw)
				r.SentenceExpression.Intent = "INTENT_NONE"
				r.SentenceExpression.ActionConstraint = "ACTION_CONSTRAINT_UNSPECIFIED"
				r.SentenceExpression.Emoji = emoji
				r.SentenceExpression.EmojiMapping = robot.DirectEmojiMappingVersion
				card := phase6.SentenceExpressionCapabilityCard()
				card.SupportedOperations = []string{"emoji_direct:" + robot.DirectEmojiMappingVersion, "emoji:" + emoji}
				r.SentenceCapability.CapabilityCards = []phase6.DeviceCapabilityCard{card}
			})
			if _, err := s.writeSentencePCMStart(w, frame); err != nil {
				t.Fatal(err)
			}
			if store.command == nil {
				t.Fatal("direct emoji silently degraded to audio-only despite admitted emoji")
			}
			schedule := control.readJSON(t)
			raw, _ := json.Marshal(schedule)
			var decoded phase6.SentenceDeviceSchedule
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatal(err)
			}
			if schedule["event"] != "schedule" || len(decoded.Cues) != 1 || decoded.Cues[0].Modality != "MOTION" || decoded.Cues[0].SemanticToken != emoji || decoded.Cues[0].ActionConstraint != "" {
				t.Fatal(schedule)
			}
			if start := media.readJSON(t); start["event"] != "start" || start["presentation_segment"] == nil {
				t.Fatal(start)
			}
			s.advanceLocalPlaybackGeneration("USER_BARGE_IN")
			if cancel := control.readJSON(t); cancel["event"] != "cancel" || cancel["plan_id"] != schedule["plan_id"] {
				t.Fatal(cancel)
			}
			if err := s.writeSentenceMedia(w.pending.sentence, []byte{1, 2}, true); !errors.Is(err, phase6.ErrSentenceDeviceContext) {
				t.Fatal("cancelled emoji audio escaped generation fence", err)
			}
		})
	}
}

func TestSentenceEgressScreenlessLocalEmojiAndPlainSpeech(t *testing.T) {
	for _, emoji := range []string{"", "😌"} {
		t.Run("emoji="+emoji, func(t *testing.T) {
			s, store, w, frame, control, media := sentenceEgressFixture(t, func(s *Session, r *phase6.PlaybackRequest) {
				caps, _ := s.param.Presentation.Snapshot()
				caps.CapabilityRevision = robot.LocalEmojiCapabilityRevision
				caps.SemanticTokens = map[string][]string{}
				raw, _ := json.Marshal(caps)
				if err := json.Unmarshal(raw, &s.param.Presentation); err != nil {
					t.Fatal(err)
				}
				r.SentenceExpression.Intent = "INTENT_NONE"
				r.SentenceExpression.ActionConstraint = "ACTION_CONSTRAINT_UNSPECIFIED"
				r.SentenceExpression.Emoji = emoji
				if emoji != "" {
					r.SentenceExpression.EmojiMapping = robot.DirectEmojiMappingVersion
				}
				card := phase6.SentenceExpressionCapabilityCard()
				card.SupportedOperations = []string{"emoji_direct:" + robot.DirectEmojiMappingVersion}
				r.SentenceCapability.CapabilityCards = []phase6.DeviceCapabilityCard{card}
			})
			if _, err := s.writeSentencePCMStart(w, frame); err != nil {
				t.Fatal(err)
			}
			if emoji == "" {
				if store.command != nil {
					t.Fatal("plain speech created a motion/expression command")
				}
			} else {
				if store.command == nil {
					t.Fatal("lost emoji command")
				}
				var schedule phase6.SentenceDeviceSchedule
				raw, _ := json.Marshal(control.readJSON(t))
				if err := json.Unmarshal(raw, &schedule); err != nil {
					t.Fatal(err)
				}
				if len(schedule.Cues) != 1 || schedule.Cues[0].Modality != "MOTION" || schedule.Cues[0].SemanticToken != emoji {
					t.Fatal(schedule)
				}
			}
			if start := media.readJSON(t); start["event"] != "start" || start["presentation_segment"] == nil {
				t.Fatal(start)
			}
			if err := s.writeSentenceMedia(w.pending.sentence, []byte{1, 2}, true); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSentenceEgressScheduleStartAudioEndAndCancel(t *testing.T) {
	s, store, w, frame, control, media := sentenceEgressFixture(t)
	if _, err := s.writeSentencePCMStart(w, frame); err != nil {
		t.Fatal(err)
	}
	schedule := control.readJSON(t)
	if schedule["action"] != "presentation" || schedule["event"] != "schedule" {
		t.Fatal(schedule)
	}
	if store.command == nil {
		t.Fatal("sent before durable claim")
	}
	start := media.readJSON(t)
	segmentBytes, _ := json.Marshal(start["presentation_segment"])
	var segment phase6.SentenceDeviceSegment
	if json.Unmarshal(segmentBytes, &segment) != nil || segment.MediaEpoch != 9 || segment.ControlEpoch != 7 || segment.Owner.PlaybackGeneration != w.tts.PlaybackGeneration || segment.Owner.SentenceSeq != 1 {
		t.Fatal(string(segmentBytes))
	}
	if err := s.writeMediaAudioFrame([]byte{1, 2, 3, 4}, 4, false, w.tts.PlaybackGeneration, 1, 0, w.pending.sentence); err != nil {
		t.Fatal(err)
	}
	op, pcm := media.readFrame(t)
	if op != 2 || binary.BigEndian.Uint64(pcm[8:16]) != 9 {
		t.Fatal("wrong PCM epoch", op, pcm)
	}
	if err := s.writeSentenceMedia(w.pending.sentence, []byte(`{"action":"pcm_stream","event":"end"}`), false); err != nil {
		t.Fatal(err)
	}
	if end := media.readJSON(t); end["event"] != "end" {
		t.Fatal(end)
	}
	// Exercise the real interruption entry point: fence before PLAN cancel.
	s.advanceLocalPlaybackGeneration("USER_BARGE_IN")
	cancel := control.readJSON(t)
	if cancel["event"] != "cancel" || cancel["scope"] != "PLAN" || cancel["plan_id"] != schedule["plan_id"] {
		t.Fatal(cancel)
	}
	if err := s.writeSentenceMedia(w.pending.sentence, []byte{1, 2}, true); !errors.Is(err, phase6.ErrSentenceDeviceContext) {
		t.Fatal("late PCM passed", err)
	}
}

func TestSentenceEgressFencesAfterStorageBeforeWire(t *testing.T) {
	for _, mode := range []string{"interrupt", "media", "control", "logical", "expired", "store_failure"} {
		t.Run(mode, func(t *testing.T) {
			s, store, w, frame, control, media := sentenceEgressFixture(t)
			store.onClaim = func() {
				switch mode {
				case "interrupt":
					s.agentStateMu.Lock()
					s.playbackGeneration++
					s.agentStateMu.Unlock()
				case "media":
					s.mediaMu.Lock()
					s.mediaEpoch++
					s.mediaMu.Unlock()
				case "control":
					s.controlMu.Lock()
					s.controlEpoch++
					s.controlMu.Unlock()
				case "logical":
					s.sessionGeneration.Add(1)
				}
			}
			if mode == "expired" {
				w.pending.sentence.binding.Expression.ValidUntilUnixMS = 1
			}
			if mode == "store_failure" {
				store.fail = true
			}
			_, err := s.writeSentencePCMStart(w, frame)
			if mode == "expired" || mode == "store_failure" {
				if err != nil {
					t.Fatal("effect failure blocked voice", err)
				}
				if start := media.readJSON(t); start["event"] != "start" {
					t.Fatal(start)
				}
			} else if err == nil {
				t.Fatal("stale context wrote start")
			}
			assertNoDeviceWebSocketFrame(t, control)
			if mode != "expired" && mode != "store_failure" {
				assertNoDeviceWebSocketFrame(t, media)
			}
		})
	}
}

func TestSentenceEgressDoesNotRetargetLateBinaryOrCancel(t *testing.T) {
	s, _, w, frame, control, media := sentenceEgressFixture(t)
	if _, err := s.writeSentencePCMStart(w, frame); err != nil {
		t.Fatal(err)
	}
	control.readJSON(t)
	media.readJSON(t)
	s.mediaMu.Lock()
	s.mediaEpoch++
	s.mediaMu.Unlock()
	if err := s.writeMediaAudioFrame([]byte{1, 2}, 2, true, w.tts.PlaybackGeneration, 2, 0, w.pending.sentence); !errors.Is(err, phase6.ErrSentenceDeviceContext) {
		t.Fatal(err)
	}
	s.controlMu.Lock()
	s.controlEpoch++
	s.controlMu.Unlock()
	s.cancelSentenceSchedules(w.tts.PlaybackGeneration + 1)
	assertNoDeviceWebSocketFrame(t, control)
	assertNoDeviceWebSocketFrame(t, media)
}

func TestSentenceEgressAudioOnlyStillCarriesSegmentIdentity(t *testing.T) {
	for _, none := range []bool{false, true} {
		s, store, w, frame, control, media := sentenceEgressFixture(t)
		if none {
			w.pending.sentence.binding.Expression.Intent = "INTENT_NONE"
			w.pending.sentence.binding.Expression.ActionConstraint = "ACTION_CONSTRAINT_UNSPECIFIED"
		} else {
			w.pending.sentence.binding.Expression = phase6.SentenceExpression{}
		}
		if _, err := s.writeSentencePCMStart(w, frame); err != nil {
			t.Fatal(err)
		}
		start := media.readJSON(t)
		if start["presentation_segment"] == nil || store.command != nil {
			t.Fatal("no-plan segment lost identity or produced command", start)
		}
		assertNoDeviceWebSocketFrame(t, control)
	}
}

func TestSentenceEgressGateStaysClosedByDefault(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	if server.sentenceEgressEnabled {
		t.Fatal("unfinished migration exposed in production")
	}
}
