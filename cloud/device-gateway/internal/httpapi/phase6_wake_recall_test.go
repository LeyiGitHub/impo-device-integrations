package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/phase6"
)

func TestPhase6LocalWakeRecallKeepsGrantAndReplacesHistory(t *testing.T) {
	var calls atomic.Int32
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fmt.Fprint(w, `{"decision":"SILENT"}`) }))
	defer hs.Close()
	s := responseTestSession(t, "fastdecide", hs.URL)
	s.followupLatest.ResponseDecisionTargetAliases = []string{"悟空", "大圣"}
	ctx := context.Background()
	s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "warm", Text: "你好"}, nil).await(ctx)
	texts := []string{"啊，悟空。", "啊，悟空那你和吕洞宾，你们俩谁厉害，你们俩打过没有？", "那你们俩究竟谁更厉害？"}
	for i, text := range texts {
		id := fmt.Sprintf("revision-%d", i)
		s.phase6Recall = &phase6SemanticRecall{clientTurnID: id, rootClientTurnID: "revision-0"}
		f := s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: id, Text: text}, nil)
		v, err := f.await(ctx)
		if err != nil || !v.Speak || v.Reason != "WAKE_ALIAS_MATCH" || f.wakeReason != "WAKE_ALIAS_MATCH" {
			t.Fatalf("revision %d lost explicit wake: %+v grant=%q err=%v", i, v, f.wakeReason, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("explicit wake called FastDecide %d times", calls.Load())
	}
	h := s.phase6Response.history
	if len(h) != 2 || h[1].key != "revision-0" || h[1].Text != texts[2] {
		t.Fatalf("history duplicated or not replaced: %+v", h)
	}
	s.phase6Recall = nil
	v, err := s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "next", Text: "小周，你把车开出来。"}, nil).await(ctx)
	if err != nil || v.Speak || calls.Load() != 1 {
		t.Fatalf("previous wake leaked to next turn: %+v %v calls=%d", v, err, calls.Load())
	}
}

func TestPhase6LocalWakeMatchesInNormalAndQuiet(t *testing.T) {
	for _, text := range []string{"啊，悟空那你和吕洞宾谁厉害？", "我想问一下，猴哥今天去哪了？", "问你个问题，大圣，你见过他吗？", "please Reachy Mini help"} {
		t.Run(text, func(t *testing.T) {
			s := responseTestSession(t, "fastdecide", "http://127.0.0.1:1")
			s.followupLatest.WakeWords = []string{"Reachy Mini"}
			s.followupLatest.ResponseDecisionTargetAliases = []string{"悟空", "大圣", "猴哥"}
			ctx := context.Background()
			s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "warm", Text: "你好"}, nil).await(ctx)
			v, err := s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "normal", Text: text}, nil).await(ctx)
			if err != nil || !v.Speak || v.Reason != "WAKE_ALIAS_MATCH" {
				t.Fatalf("normal keyword missed: %+v %v", v, err)
			}
			s.phase6Quiet.active = true
			if !s.admitQuietTranscript("utterance_committed", text) || s.quietKWSActive() {
				t.Fatal("quiet keyword disagrees with normal matching")
			}
		})
	}
}

func TestPhase6LocalWakeFirstTurnAndSessionIsolation(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "http://127.0.0.1:1")
	ctx := context.Background()
	v, _ := s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "root", Text: "大圣。"}, nil).await(ctx)
	if v.Reason != "WAKE_ALIAS_MATCH" {
		t.Fatal("first-turn fallback hid explicit keyword")
	}
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "recall", rootClientTurnID: "root"}
	v, _ = s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "recall", Text: "你和他谁更厉害"}, nil).await(ctx)
	if v.Reason != "WAKE_ALIAS_MATCH" {
		t.Fatal("first turn grant not inherited")
	}
	s.voiceConversationContextID = "after-sleep"
	// Even a stale recall pointer cannot retrieve grants from a prior conversation.
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "fresh", rootClientTurnID: "root"}
	f := s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "fresh", Text: "新的会话"}, nil)
	v, _ = f.await(ctx)
	if v.Reason != "FIRST_WAKE_TURN" || f.wakeReason != "FIRST_WAKE_TURN" {
		t.Fatalf("old conversation grant leaked: %+v", v)
	}
}

func TestPhase6FirstWakeGrantSurvivesSplitSentenceOnly(t *testing.T) {
	var calls atomic.Int32
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"decision":"SILENT"}`)
	}))
	defer hs.Close()
	s := responseTestSession(t, "fastdecide", hs.URL)
	ctx := context.Background()
	s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "root", Text: "现在棋盘上你还剩几个棋子"}, nil).await(ctx)
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "continued", rootClientTurnID: "root"}
	v, err := s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "continued", Text: "现在棋盘上你还剩几个棋子分别是什么"}, nil).await(ctx)
	if err != nil || !v.Speak || v.Reason != "FIRST_WAKE_TURN" || calls.Load() != 0 {
		t.Fatalf("split first sentence lost wake: %+v %v calls=%d", v, err, calls.Load())
	}
	s.phase6Recall = nil
	v, err = s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "unrelated", Text: "小周请关门"}, nil).await(ctx)
	if err != nil || v.Speak || calls.Load() != 1 {
		t.Fatalf("wake leaked to unrelated turn: %+v %v", v, err)
	}
}

func TestPhase6PhysicalDeviceWakeSurvivesSplitSentence(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "http://127.0.0.1:1")
	s.controlEpoch = 2
	ctx := context.Background()
	s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "prime", Text: "你好", ConnectionEpoch: 2}, nil).await(ctx)
	frame := observationTestFrame()
	frame.ControlSessionID = s.ID
	s.recordPhase6WakeAdmission(frame, time.Now())
	f := s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "root", Text: "现在棋盘上你还有几个棋子", ConnectionEpoch: 2}, &phase6FinalASRInput{ReceivedAt: time.Now()})
	v, err := f.await(ctx)
	if err != nil || v.Reason != "DEVICE_WAKE_COMMAND" || f.wakeReason != "DEVICE_WAKE_COMMAND" {
		t.Fatalf("missing device wake: %+v %v", v, err)
	}
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "continued", rootClientTurnID: "root"}
	v, err = s.beginPhase6ResponseDecision(ctx, phase6.RuntimeTurn{ClientTurnID: "continued", Text: "现在棋盘上你还有几个棋子分别是什么", ConnectionEpoch: 2}, nil).await(ctx)
	if err != nil || !v.Speak || v.Reason != "DEVICE_WAKE_COMMAND" {
		t.Fatalf("physical wake lost on recall: %+v %v", v, err)
	}
}
