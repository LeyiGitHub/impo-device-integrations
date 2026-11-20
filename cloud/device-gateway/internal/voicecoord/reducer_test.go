package voicecoord

import (
	"context"
	"testing"
	"time"
)

func activeState(t *testing.T) Snapshot {
	t.Helper()
	r := Reduce(Snapshot{}, Event{Kind: EventActivateSession, SessionGeneration: 7, CoordinatorEpoch: 3})
	if !r.Accepted {
		t.Fatal("activate was rejected")
	}
	return r.State
}

func TestDeadlineRunnerConvergesWithoutEndingSession(t *testing.T) {
	coordinator := New(context.Background(), DeadlineRunner{})
	defer coordinator.Close()
	coordinator.Dispatch(Event{Kind: EventActivateSession, SessionGeneration: 1, CoordinatorEpoch: 1})
	coordinator.Dispatch(Event{Kind: EventAudioStarted, AudioEpoch: 1})
	coordinator.Dispatch(Event{
		Kind: EventTurnCollecting, AudioEpoch: 1, TurnID: "turn-deadline",
		DeadlineID: "deadline-1", DeadlineAt: time.Now().Add(10 * time.Millisecond),
	})

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		snapshot := coordinator.Snapshot()
		if snapshot.TurnState == WorkTerminal {
			if snapshot.SessionState != SessionActive || snapshot.LastReason != "deadline_expired" {
				t.Fatalf("deadline escaped current work: %+v", snapshot)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("deadline did not converge")
}

func TestOutputClosesWithoutPlaybackFeedback(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventAudioStarted, SessionGeneration: 7, AudioEpoch: 1}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 1, TurnID: "turn-1"}).State
	s = Reduce(s, Event{Kind: EventTurnAdmitted, AudioEpoch: 1, TurnID: "turn-1"}).State
	s = Reduce(s, Event{Kind: EventResponseCreating, AudioEpoch: 1, TurnID: "turn-1", ResponseID: "response-1"}).State
	s = Reduce(s, Event{Kind: EventOutputOpened, AudioEpoch: 1, TurnID: "turn-1", ResponseID: "response-1", OutputID: "output-1", OutputGeneration: 1, SegmentSeq: 1}).State
	r := Reduce(s, Event{Kind: EventOutputClosed, AudioEpoch: 1, TurnID: "turn-1", ResponseID: "response-1", OutputID: "output-1", OutputGeneration: 1, SegmentSeq: 1})
	if !r.Accepted || r.State.OutputState != OutputClosed {
		t.Fatalf("local EOS did not close output: %+v", r)
	}
}

func TestMultiSegmentOutputClosesOnlyAfterFinalSegment(t *testing.T) {
	s := activeState(t)
	steps := []Event{
		{Kind: EventAudioStarted, AudioEpoch: 11},
		{Kind: EventTurnCollecting, AudioEpoch: 11, TurnID: "turn"},
		{Kind: EventTurnAdmitted, AudioEpoch: 11, TurnID: "turn"},
		{Kind: EventTurnRunning, AudioEpoch: 11, TurnID: "turn"},
		{Kind: EventResponseCreating, AudioEpoch: 11, TurnID: "turn", ResponseID: "run"},
		{Kind: EventResponseStreaming, AudioEpoch: 11, TurnID: "turn", ResponseID: "run"},
		{Kind: EventOutputOpened, AudioEpoch: 11, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1},
		{Kind: EventOutputChunkSent, AudioEpoch: 11, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1, ChunkSeq: 1},
		{Kind: EventOutputSegmentClosed, AudioEpoch: 11, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1},
		// Runtime completion may arrive before the final synthesized segment drains.
		{Kind: EventResponseTerminal, AudioEpoch: 11, TurnID: "turn", ResponseID: "run"},
	}
	for _, event := range steps {
		reduction := Reduce(s, event)
		if !reduction.Accepted {
			t.Fatalf("%s rejected: %+v", event.Kind, reduction.State)
		}
		s = reduction.State
	}
	if s.OutputState != OutputOpen || s.SegmentState != SegmentClosed ||
		s.ResponseState != ResponseStreaming || !s.ResponsePlanClosed {
		t.Fatalf("non-final segment closed the logical output: %+v", s)
	}

	staleChunk := Reduce(s, Event{
		Kind: EventOutputChunkSent, AudioEpoch: 11, TurnID: "turn", ResponseID: "run",
		OutputID: "output", OutputGeneration: 1, SegmentSeq: 1, ChunkSeq: 2,
	})
	if staleChunk.Accepted {
		t.Fatalf("chunk appended after segment EOS: %+v", staleChunk.State)
	}

	second := Reduce(s, Event{
		Kind: EventOutputSegmentOpened, AudioEpoch: 11, TurnID: "turn", ResponseID: "run",
		OutputID: "output", OutputGeneration: 1, SegmentSeq: 2,
	})
	if !second.Accepted || second.State.OutputID != "output" ||
		second.State.OutputState != OutputOpen || second.State.SegmentState != SegmentOpen ||
		second.State.SegmentSeq != 2 || second.State.ChunkSeq != 0 {
		t.Fatalf("second segment did not continue its logical output: %+v", second)
	}

	lateFirstTerminal := Reduce(second.State, Event{
		Kind: EventOutputClosed, AudioEpoch: 11, TurnID: "turn", ResponseID: "run",
		OutputID: "output", OutputGeneration: 1, SegmentSeq: 1,
	})
	if lateFirstTerminal.Accepted || lateFirstTerminal.State.SegmentSeq != 2 {
		t.Fatalf("late first-segment terminal mutated current segment: %+v", lateFirstTerminal)
	}

	final := Reduce(second.State, Event{
		Kind: EventOutputClosed, AudioEpoch: 11, TurnID: "turn", ResponseID: "run",
		OutputID: "output", OutputGeneration: 1, SegmentSeq: 2,
	})
	if !final.Accepted || final.State.OutputState != OutputClosed ||
		final.State.SegmentState != SegmentClosed || final.State.ResponseState != ResponseDone {
		t.Fatalf("final segment did not close the logical output: %+v", final)
	}
}

func TestLateFinalMarkerClosesAlreadyDrainedSegment(t *testing.T) {
	s := activeState(t)
	steps := []Event{
		{Kind: EventAudioStarted, AudioEpoch: 12},
		{Kind: EventTurnCollecting, AudioEpoch: 12, TurnID: "turn"},
		{Kind: EventTurnAdmitted, AudioEpoch: 12, TurnID: "turn"},
		{Kind: EventResponseCreating, AudioEpoch: 12, TurnID: "turn", ResponseID: "run"},
		{Kind: EventOutputOpened, AudioEpoch: 12, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1},
		{Kind: EventOutputSegmentClosed, AudioEpoch: 12, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1},
	}
	for _, event := range steps {
		reduction := Reduce(s, event)
		if !reduction.Accepted {
			t.Fatalf("%s rejected: %+v", event.Kind, reduction.State)
		}
		s = reduction.State
	}
	closed := Reduce(s, Event{
		Kind: EventOutputClosed, AudioEpoch: 12, TurnID: "turn", ResponseID: "run",
		OutputID: "output", OutputGeneration: 1, SegmentSeq: 1,
	})
	if !closed.Accepted || closed.State.OutputState != OutputClosed || closed.State.SegmentState != SegmentClosed {
		t.Fatalf("late final marker did not close drained output: %+v", closed)
	}
}

func TestNonFinalSegmentDeadlineFailsClosedPlanWithoutEndingSession(t *testing.T) {
	s := activeState(t)
	deadlineAt := time.Now().Add(time.Minute)
	steps := []Event{
		{Kind: EventAudioStarted, AudioEpoch: 13},
		{Kind: EventTurnCollecting, AudioEpoch: 13, TurnID: "turn"},
		{Kind: EventTurnAdmitted, AudioEpoch: 13, TurnID: "turn"},
		{Kind: EventResponseCreating, AudioEpoch: 13, TurnID: "turn", ResponseID: "run"},
		{Kind: EventResponseStreaming, AudioEpoch: 13, TurnID: "turn", ResponseID: "run"},
		{Kind: EventOutputOpened, AudioEpoch: 13, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1},
		{Kind: EventOutputSegmentClosed, AudioEpoch: 13, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1, DeadlineID: "continuation", DeadlineAt: deadlineAt},
		{Kind: EventResponseTerminal, AudioEpoch: 13, TurnID: "turn", ResponseID: "run"},
	}
	for _, event := range steps {
		reduction := Reduce(s, event)
		if !reduction.Accepted {
			t.Fatalf("%s rejected: %+v", event.Kind, reduction.State)
		}
		s = reduction.State
	}
	expired := Reduce(s, Event{Kind: EventDeadlineExpired, DeadlineID: "continuation"})
	if !expired.Accepted || expired.State.SessionState != SessionActive ||
		expired.State.OutputState != OutputFailedToSend || expired.State.SegmentState != SegmentFailedToSend ||
		expired.State.ResponseState != ResponseFailed {
		t.Fatalf("missing final segment left non-terminal response: %+v", expired)
	}
}

func TestResponseTerminalPreservesOutputFailure(t *testing.T) {
	s := activeState(t)
	steps := []Event{
		{Kind: EventAudioStarted, AudioEpoch: 14},
		{Kind: EventTurnCollecting, AudioEpoch: 14, TurnID: "turn"},
		{Kind: EventTurnAdmitted, AudioEpoch: 14, TurnID: "turn"},
		{Kind: EventResponseCreating, AudioEpoch: 14, TurnID: "turn", ResponseID: "run"},
		{Kind: EventOutputOpened, AudioEpoch: 14, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1},
		{Kind: EventOutputFailed, AudioEpoch: 14, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1},
	}
	for _, event := range steps {
		reduction := Reduce(s, event)
		if !reduction.Accepted {
			t.Fatalf("%s rejected: %+v", event.Kind, reduction.State)
		}
		s = reduction.State
	}
	terminal := Reduce(s, Event{Kind: EventResponseTerminal, AudioEpoch: 14, TurnID: "turn", ResponseID: "run"})
	if !terminal.Accepted || terminal.State.ResponseState != ResponseFailed {
		t.Fatalf("failed output was reported as a completed response: %+v", terminal)
	}
}

func TestMediaDisconnectClearsFailedOutputDeadline(t *testing.T) {
	s := activeState(t)
	steps := []Event{
		{Kind: EventMediaConnected, LinkEpoch: 4},
		{Kind: EventAudioStarted, AudioEpoch: 16},
		{Kind: EventTurnCollecting, AudioEpoch: 16, TurnID: "turn"},
		{Kind: EventTurnAdmitted, AudioEpoch: 16, TurnID: "turn"},
		{Kind: EventResponseCreating, AudioEpoch: 16, TurnID: "turn", ResponseID: "run"},
		{Kind: EventResponseStreaming, AudioEpoch: 16, TurnID: "turn", ResponseID: "run"},
		{Kind: EventOutputOpened, AudioEpoch: 16, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1, DeadlineID: "stale-output-deadline", DeadlineAt: time.Now().Add(time.Second)},
	}
	for _, event := range steps {
		reduction := Reduce(s, event)
		if !reduction.Accepted {
			t.Fatalf("%s rejected: %+v", event.Kind, reduction.State)
		}
		s = reduction.State
	}

	disconnected := Reduce(s, Event{Kind: EventMediaDisconnected, LinkEpoch: 4, Reason: "peer_closed"})
	if !disconnected.Accepted || disconnected.State.OutputState != OutputFailedToSend ||
		disconnected.State.SegmentState != SegmentFailedToSend || disconnected.State.OutputDeadline.ID != "" {
		t.Fatalf("Media failure retained an active output deadline: %+v", disconnected.State)
	}
	late := Reduce(disconnected.State, Event{Kind: EventDeadlineExpired, DeadlineID: "stale-output-deadline"})
	if late.Accepted {
		t.Fatalf("stale output deadline mutated converged state: %+v", late.State)
	}
}

func TestQuickAndMainRemainSeparateOutputsInOneResponse(t *testing.T) {
	s := activeState(t)
	steps := []Event{
		{Kind: EventAudioStarted, AudioEpoch: 15},
		{Kind: EventTurnCollecting, AudioEpoch: 15, TurnID: "turn"},
		{Kind: EventTurnAdmitted, AudioEpoch: 15, TurnID: "turn"},
		{Kind: EventResponseCreating, AudioEpoch: 15, TurnID: "turn", ResponseID: "run"},
		{Kind: EventResponseStreaming, AudioEpoch: 15, TurnID: "turn", ResponseID: "run"},
		{Kind: EventOutputOpened, AudioEpoch: 15, TurnID: "turn", ResponseID: "run", OutputID: "quick-output", OutputGeneration: 1, SegmentSeq: 1},
		{Kind: EventOutputClosed, AudioEpoch: 15, TurnID: "turn", ResponseID: "run", OutputID: "quick-output", OutputGeneration: 1, SegmentSeq: 1},
		{Kind: EventOutputOpened, AudioEpoch: 15, TurnID: "turn", ResponseID: "run", OutputID: "main-output", OutputGeneration: 1, SegmentSeq: 1},
	}
	for _, event := range steps {
		reduction := Reduce(s, event)
		if !reduction.Accepted {
			t.Fatalf("%s rejected: %+v", event.Kind, reduction.State)
		}
		s = reduction.State
	}
	if s.OutputID != "main-output" || s.OutputState != OutputOpen ||
		s.SegmentSeq != 1 || s.SegmentState != SegmentOpen || s.ResponseState != ResponseStreaming {
		t.Fatalf("Main was not admitted after Quick output: %+v", s)
	}
}

func TestTwoDialogueTurnsCompleteWithoutPlaybackAcknowledgements(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 1}).State
	completeTurn := func(state Snapshot, turnID, runID, outputID string, chunk uint64) Snapshot {
		t.Helper()
		steps := []Event{
			{Kind: EventTurnCollecting, AudioEpoch: 1, TurnID: turnID},
			{Kind: EventTurnAdmitted, AudioEpoch: 1, TurnID: turnID},
			{Kind: EventTurnRunning, AudioEpoch: 1, TurnID: turnID},
			{Kind: EventResponseCreating, AudioEpoch: 1, TurnID: turnID, ResponseID: runID},
			{Kind: EventResponseStreaming, AudioEpoch: 1, TurnID: turnID, ResponseID: runID},
			{Kind: EventOutputOpened, AudioEpoch: 1, TurnID: turnID, ResponseID: runID, OutputID: outputID, OutputGeneration: 1, SegmentSeq: 1},
			{Kind: EventOutputChunkSent, AudioEpoch: 1, TurnID: turnID, ResponseID: runID, OutputID: outputID, OutputGeneration: 1, SegmentSeq: 1, ChunkSeq: chunk},
			{Kind: EventOutputClosed, AudioEpoch: 1, TurnID: turnID, ResponseID: runID, OutputID: outputID, OutputGeneration: 1, SegmentSeq: 1},
			{Kind: EventResponseTerminal, AudioEpoch: 1, TurnID: turnID, ResponseID: runID},
			{Kind: EventTurnTerminal, AudioEpoch: 1, TurnID: turnID},
		}
		for _, event := range steps {
			reduction := Reduce(state, event)
			if !reduction.Accepted {
				t.Fatalf("%s rejected during %s: %+v", event.Kind, turnID, state)
			}
			state = reduction.State
		}
		return state
	}

	s = completeTurn(s, "turn-1", "run-1", "delivery-1", 1)
	s = completeTurn(s, "turn-2", "run-2", "delivery-2", 1)
	if s.SessionState != SessionActive || s.TurnID != "turn-2" || s.TurnState != WorkTerminal ||
		s.ResponseState != ResponseDone || s.OutputState != OutputClosed {
		t.Fatalf("two-round dialogue did not converge without player ACK: %+v", s)
	}
}

func TestInterruptAdvancesGenerationAndLateOutputCannotMutateNewState(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 2}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 2, TurnID: "old"}).State
	s = Reduce(s, Event{Kind: EventTurnAdmitted, AudioEpoch: 2, TurnID: "old"}).State
	s = Reduce(s, Event{Kind: EventResponseCreating, AudioEpoch: 2, TurnID: "old", ResponseID: "old-r"}).State
	s = Reduce(s, Event{Kind: EventOutputOpened, AudioEpoch: 2, TurnID: "old", ResponseID: "old-r", OutputID: "old-o", OutputGeneration: 1, SegmentSeq: 1}).State

	interrupted := Reduce(s, Event{Kind: EventInterrupt, Reason: "barge_in"})
	if !interrupted.Accepted || interrupted.State.OutputGeneration != 2 ||
		interrupted.State.OutputState != OutputCancelled || interrupted.State.TurnState != WorkTerminal {
		t.Fatalf("interrupt did not fence old output: %+v", interrupted)
	}
	late := Reduce(interrupted.State, Event{Kind: EventOutputClosed, AudioEpoch: 2, TurnID: "old", ResponseID: "old-r", OutputID: "old-o", OutputGeneration: 1, SegmentSeq: 1})
	if late.Accepted || late.State.OutputState != OutputCancelled {
		t.Fatalf("late old-generation terminal mutated state: %+v", late)
	}
}

func TestInterruptLetsSupersedingTurnStartWithoutCancelAcknowledgement(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 7}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 7, TurnID: "old"}).State
	s = Reduce(s, Event{Kind: EventTurnAdmitted, AudioEpoch: 7, TurnID: "old"}).State
	s = Reduce(s, Event{Kind: EventTurnRunning, AudioEpoch: 7, TurnID: "old"}).State
	s = Reduce(s, Event{Kind: EventResponseCreating, AudioEpoch: 7, TurnID: "old", ResponseID: "old-run"}).State

	interrupted := Reduce(s, Event{Kind: EventInterrupt, Reason: "barge_in"})
	if !interrupted.Accepted || interrupted.State.TurnState != WorkTerminal ||
		interrupted.State.ResponseState != ResponseCancelled {
		t.Fatalf("interrupt did not terminal superseded work: %+v", interrupted)
	}
	next := Reduce(interrupted.State, Event{
		Kind: EventTurnCollecting, AudioEpoch: 7, TurnID: "new",
	})
	if !next.Accepted || next.State.TurnID != "new" || next.State.TurnState != WorkCollecting ||
		next.State.ResponseState != ResponseNone || next.State.OutputState != OutputNone {
		t.Fatalf("new turn waited for cancellation acknowledgement: %+v", next)
	}
}

func TestRuntimeInterruptPreservesAlreadyCollectingSupersedingTurn(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 8}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 8, TurnID: "old"}).State
	s = Reduce(s, Event{Kind: EventTurnAdmitted, AudioEpoch: 8, TurnID: "old"}).State
	s = Reduce(s, Event{Kind: EventTurnRunning, AudioEpoch: 8, TurnID: "old"}).State
	s = Reduce(s, Event{Kind: EventTurnTerminal, AudioEpoch: 8, TurnID: "old"}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 8, TurnID: "new"}).State

	interrupted := Reduce(s, Event{
		Kind: EventInterrupt, OutputGeneration: 2,
		SupersedingTurnID: "new", Reason: "AUTHENTICATED_NEW_VOICE_TURN",
	})
	if !interrupted.Accepted || interrupted.State.OutputGeneration != 2 ||
		interrupted.State.TurnID != "new" || interrupted.State.TurnState != WorkCollecting {
		t.Fatalf("runtime playback interrupt terminated the superseding turn: %+v", interrupted)
	}
	admitted := Reduce(interrupted.State, Event{
		Kind: EventTurnAdmitted, AudioEpoch: 8, TurnID: "new",
	})
	if !admitted.Accepted || admitted.State.TurnState != WorkAdmitted {
		t.Fatalf("superseding turn could not be admitted after playback interrupt: %+v", admitted)
	}
}

func TestAuthoritativeInterruptRebasesSpeculativeLocalGeneration(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventRuntimeConnecting, LinkEpoch: 4}).State
	s = Reduce(s, Event{Kind: EventRuntimeConnected, LinkEpoch: 4}).State
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 9}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 9, TurnID: "new"}).State
	s = Reduce(s, Event{
		Kind: EventInterrupt, OutputGeneration: 7,
		SupersedingTurnID: "new", Reason: "local_barge_in",
	}).State

	callback := Reduce(s, Event{
		Kind: EventInterrupt, OutputGeneration: 2,
		SupersedingTurnID: "new", LinkEpoch: 4,
	})
	if callback.Accepted || callback.State.OutputGeneration != 7 {
		t.Fatalf("ordinary callback rebased the output fence: %+v", callback)
	}
	authoritative := Reduce(s, Event{
		Kind: EventInterrupt, OutputGeneration: 2,
		SupersedingTurnID: "new", LinkEpoch: 4, Authoritative: true,
		Reason: "AUTHENTICATED_NEW_VOICE_TURN",
	})
	if !authoritative.Accepted || authoritative.State.OutputGeneration != 2 ||
		authoritative.State.TurnID != "new" || authoritative.State.TurnState != WorkCollecting {
		t.Fatalf("authoritative Agent fence did not rebase speculative generation: %+v", authoritative)
	}
}

func TestPlaybackReadyStartsFreshEpochAfterAgentRestart(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventRuntimeConnecting, LinkEpoch: 1}).State
	first := Reduce(s, Event{Kind: EventPlaybackEpochReady, LinkEpoch: 1, OutputGeneration: 8})
	if !first.Accepted || first.State.PlaybackEpoch != 1 || first.State.OutputGeneration != 8 {
		t.Fatalf("first playback epoch was not established: %+v", first)
	}
	s = Reduce(first.State, Event{Kind: EventRuntimeConnected, LinkEpoch: 1}).State
	s = Reduce(s, Event{Kind: EventRuntimeDisconnected, LinkEpoch: 1, Reason: "agent_restart"}).State
	s = Reduce(s, Event{Kind: EventRuntimeConnecting, LinkEpoch: 2}).State
	restarted := Reduce(s, Event{Kind: EventPlaybackEpochReady, LinkEpoch: 2, OutputGeneration: 1})
	if !restarted.Accepted || restarted.State.PlaybackEpoch != 2 || restarted.State.OutputGeneration != 1 ||
		restarted.State.SessionState != SessionActive {
		t.Fatalf("Agent restart could not establish a lower fresh generation: %+v", restarted)
	}
	lateReady := Reduce(restarted.State, Event{Kind: EventPlaybackEpochReady, LinkEpoch: 1, OutputGeneration: 9})
	if lateReady.Accepted || lateReady.State.OutputGeneration != 1 {
		t.Fatalf("late playback epoch replaced the current fence: %+v", lateReady)
	}
}

func TestRuntimeDisconnectFailsStreamingResponseAfterTurnTerminal(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventRuntimeConnecting, LinkEpoch: 3}).State
	s = Reduce(s, Event{Kind: EventRuntimeConnected, LinkEpoch: 3}).State
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 10}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 10, TurnID: "turn"}).State
	s = Reduce(s, Event{Kind: EventTurnAdmitted, AudioEpoch: 10, TurnID: "turn"}).State
	s = Reduce(s, Event{Kind: EventResponseCreating, AudioEpoch: 10, TurnID: "turn", ResponseID: "run"}).State
	s = Reduce(s, Event{Kind: EventResponseStreaming, AudioEpoch: 10, TurnID: "turn", ResponseID: "run"}).State
	s = Reduce(s, Event{Kind: EventOutputOpened, AudioEpoch: 10, TurnID: "turn", ResponseID: "run", OutputID: "output", OutputGeneration: 1, SegmentSeq: 1}).State
	s = Reduce(s, Event{Kind: EventTurnTerminal, AudioEpoch: 10, TurnID: "turn"}).State

	disconnected := Reduce(s, Event{Kind: EventRuntimeDisconnected, LinkEpoch: 3, Reason: "stream_lost"})
	if !disconnected.Accepted || disconnected.State.SessionState != SessionActive ||
		disconnected.State.ResponseState != ResponseFailed || disconnected.State.OutputState != OutputFailedToSend {
		t.Fatalf("runtime loss left post-terminal response non-terminal: %+v", disconnected)
	}
}

func TestStaleLinkDisconnectCannotDropReplacement(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventControlConnected, LinkEpoch: 10}).State
	s = Reduce(s, Event{Kind: EventControlConnected, LinkEpoch: 11}).State
	r := Reduce(s, Event{Kind: EventControlDisconnected, LinkEpoch: 10})
	if r.Accepted || r.State.Control.State != LinkUp || r.State.Control.Epoch != 11 {
		t.Fatalf("stale close dropped replacement link: %+v", r)
	}
}

func TestDeadlineFailsWorkButKeepsSessionActive(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 3}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 3, TurnID: "t"}).State
	s = Reduce(s, Event{Kind: EventTurnAdmitted, AudioEpoch: 3, TurnID: "t"}).State
	s = Reduce(s, Event{Kind: EventResponseCreating, AudioEpoch: 3, TurnID: "t", ResponseID: "r"}).State
	s = Reduce(s, Event{Kind: EventOutputOpened, AudioEpoch: 3, TurnID: "t", ResponseID: "r", OutputID: "o", OutputGeneration: 1, SegmentSeq: 1, DeadlineID: "d", DeadlineAt: time.Now().Add(time.Second)}).State
	r := Reduce(s, Event{Kind: EventDeadlineExpired, DeadlineID: "d"})
	if !r.Accepted || r.State.SessionState != SessionActive || r.State.OutputState != OutputFailedToSend || r.State.TurnState != WorkAdmitted {
		t.Fatalf("deadline escalated beyond current work: %+v", r)
	}
}

func TestResponseIdleDeadlineSlidesWithOutputProgress(t *testing.T) {
	s := activeState(t)
	deadlineAt := time.Now().Add(time.Minute)
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 4}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 4, TurnID: "t", DeadlineID: "turn", DeadlineAt: deadlineAt}).State
	s = Reduce(s, Event{Kind: EventTurnAdmitted, AudioEpoch: 4, TurnID: "t"}).State
	s = Reduce(s, Event{Kind: EventResponseCreating, AudioEpoch: 4, TurnID: "t", ResponseID: "r", DeadlineID: "response-start", DeadlineAt: deadlineAt}).State
	opened := Reduce(s, Event{
		Kind: EventOutputOpened, AudioEpoch: 4, TurnID: "t", ResponseID: "r",
		OutputID: "quick", OutputGeneration: 1, SegmentSeq: 1,
		DeadlineID: "output-open", DeadlineAt: deadlineAt,
		ResponseDeadlineID: "response-open", ResponseDeadlineAt: deadlineAt,
	})
	if !opened.Accepted || opened.State.TurnDeadline.ID != "" ||
		opened.State.ResponseDeadline.ID != "response-open" || opened.State.OutputDeadline.ID != "output-open" {
		t.Fatalf("Output start did not transfer liveness to sliding deadlines: %+v", opened)
	}
	if staleTurn := Reduce(opened.State, Event{Kind: EventDeadlineExpired, DeadlineID: "turn"}); staleTurn.Accepted {
		t.Fatalf("pre-response Turn deadline survived active output: %+v", staleTurn.State)
	}
	if staleResponse := Reduce(opened.State, Event{Kind: EventDeadlineExpired, DeadlineID: "response-start"}); staleResponse.Accepted {
		t.Fatalf("original Response deadline survived output progress: %+v", staleResponse.State)
	}

	progress := Reduce(opened.State, Event{
		Kind: EventOutputChunkSent, AudioEpoch: 4, TurnID: "t", ResponseID: "r",
		OutputID: "quick", OutputGeneration: 1, SegmentSeq: 1, ChunkSeq: 1,
		DeadlineID: "output-progress", DeadlineAt: deadlineAt,
		ResponseDeadlineID: "response-progress", ResponseDeadlineAt: deadlineAt,
	})
	if !progress.Accepted || progress.State.ResponseDeadline.ID != "response-progress" ||
		progress.State.OutputDeadline.ID != "output-progress" {
		t.Fatalf("PCM progress did not slide both idle deadlines: %+v", progress)
	}
	if stale := Reduce(progress.State, Event{Kind: EventDeadlineExpired, DeadlineID: "response-open"}); stale.Accepted {
		t.Fatalf("superseded Response timer failed an active stream: %+v", stale.State)
	}

	closed := Reduce(progress.State, Event{
		Kind: EventOutputClosed, AudioEpoch: 4, TurnID: "t", ResponseID: "r",
		OutputID: "quick", OutputGeneration: 1, SegmentSeq: 1,
		ResponseDeadlineID: "response-gap", ResponseDeadlineAt: deadlineAt,
	})
	if !closed.Accepted || closed.State.ResponseState != ResponseCreating ||
		closed.State.ResponseDeadline.ID != "response-gap" || closed.State.OutputDeadline.ID != "" {
		t.Fatalf("Quick EOS did not arm a fresh Response idle gap: %+v", closed)
	}
	var responseEffect Effect
	for _, effect := range closed.Effects {
		if effect.DeadlineID == "response-gap" {
			responseEffect = effect
		}
	}
	if responseEffect.ResponseID != "r" || responseEffect.OutputID != "" {
		t.Fatalf("Response idle timer leaked into Output scope: %+v", responseEffect)
	}
	expired := Reduce(closed.State, Event{Kind: EventDeadlineExpired, DeadlineID: "response-gap"})
	if !expired.Accepted || expired.State.ResponseState != ResponseFailed || expired.State.SessionState != SessionActive {
		t.Fatalf("genuinely idle Response did not converge: %+v", expired)
	}
}

func TestClosedResponsePlanCannotRearmResponseDeadline(t *testing.T) {
	s := activeState(t)
	steps := []Event{
		{Kind: EventAudioStarted, AudioEpoch: 17},
		{Kind: EventTurnCollecting, AudioEpoch: 17, TurnID: "t"},
		{Kind: EventTurnAdmitted, AudioEpoch: 17, TurnID: "t"},
		{Kind: EventResponseCreating, AudioEpoch: 17, TurnID: "t", ResponseID: "r"},
		{Kind: EventResponseStreaming, AudioEpoch: 17, TurnID: "t", ResponseID: "r"},
		{Kind: EventOutputOpened, AudioEpoch: 17, TurnID: "t", ResponseID: "r", OutputID: "o", OutputGeneration: 1, SegmentSeq: 1},
		{Kind: EventResponseTerminal, AudioEpoch: 17, TurnID: "t", ResponseID: "r"},
	}
	for _, event := range steps {
		reduction := Reduce(s, event)
		if !reduction.Accepted {
			t.Fatalf("%s rejected: %+v", event.Kind, reduction.State)
		}
		s = reduction.State
	}
	progress := Reduce(s, Event{
		Kind: EventOutputChunkSent, AudioEpoch: 17, TurnID: "t", ResponseID: "r",
		OutputID: "o", OutputGeneration: 1, SegmentSeq: 1, ChunkSeq: 1,
		ResponseDeadlineID: "must-not-rearm", ResponseDeadlineAt: time.Now().Add(time.Minute),
	})
	if !progress.Accepted || progress.State.ResponseDeadline.ID != "" {
		t.Fatalf("closed Response plan regained an absolute deadline: %+v", progress)
	}
	for _, effect := range progress.Effects {
		if effect.DeadlineID == "must-not-rearm" {
			t.Fatalf("closed Response plan scheduled a new timer: %+v", effect)
		}
	}
}

func TestResponseDoneWaitsForPlanCloseAndLocalOutputTerminal(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 5}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 5, TurnID: "t"}).State
	s = Reduce(s, Event{Kind: EventTurnAdmitted, AudioEpoch: 5, TurnID: "t"}).State
	s = Reduce(s, Event{Kind: EventResponseCreating, AudioEpoch: 5, TurnID: "t", ResponseID: "r"}).State
	s = Reduce(s, Event{Kind: EventResponseStreaming, AudioEpoch: 5, TurnID: "t", ResponseID: "r"}).State
	s = Reduce(s, Event{Kind: EventOutputOpened, AudioEpoch: 5, TurnID: "t", ResponseID: "r", OutputID: "main", OutputGeneration: 1, SegmentSeq: 1}).State

	planClosed := Reduce(s, Event{Kind: EventResponseTerminal, AudioEpoch: 5, TurnID: "t", ResponseID: "r", Reason: "agent_done"})
	if !planClosed.Accepted || !planClosed.State.ResponsePlanClosed || planClosed.State.ResponseState != ResponseStreaming {
		t.Fatalf("response completed before local EOS: %+v", planClosed)
	}
	outputClosed := Reduce(planClosed.State, Event{Kind: EventOutputClosed, AudioEpoch: 5, TurnID: "t", ResponseID: "r", OutputID: "main", OutputGeneration: 1, SegmentSeq: 1})
	if !outputClosed.Accepted || outputClosed.State.ResponseState != ResponseDone || outputClosed.State.OutputState != OutputClosed {
		t.Fatalf("response did not converge after plan close and EOS: %+v", outputClosed)
	}
}

func TestOutputProgressReplacesIdleDeadlineAndStaleTimerIsHarmless(t *testing.T) {
	s := activeState(t)
	s = Reduce(s, Event{Kind: EventAudioStarted, AudioEpoch: 6}).State
	s = Reduce(s, Event{Kind: EventTurnCollecting, AudioEpoch: 6, TurnID: "t"}).State
	s = Reduce(s, Event{Kind: EventTurnAdmitted, AudioEpoch: 6, TurnID: "t"}).State
	s = Reduce(s, Event{Kind: EventResponseCreating, AudioEpoch: 6, TurnID: "t", ResponseID: "r"}).State
	s = Reduce(s, Event{Kind: EventOutputOpened, AudioEpoch: 6, TurnID: "t", ResponseID: "r", OutputID: "o", OutputGeneration: 1, SegmentSeq: 1, DeadlineID: "idle-1", DeadlineAt: time.Now().Add(time.Minute)}).State
	progress := Reduce(s, Event{Kind: EventOutputChunkSent, AudioEpoch: 6, TurnID: "t", ResponseID: "r", OutputID: "o", OutputGeneration: 1, SegmentSeq: 1, ChunkSeq: 1, DeadlineID: "idle-2", DeadlineAt: time.Now().Add(time.Minute)})
	if !progress.Accepted || progress.State.OutputDeadline.ID != "idle-2" {
		t.Fatalf("output progress did not renew deadline: %+v", progress)
	}
	stale := Reduce(progress.State, Event{Kind: EventDeadlineExpired, DeadlineID: "idle-1"})
	if stale.Accepted || stale.State.OutputState != OutputOpen {
		t.Fatalf("stale output timer failed current output: %+v", stale)
	}
}
