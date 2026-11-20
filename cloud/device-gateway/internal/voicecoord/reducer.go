package voicecoord

import "time"

type EventKind uint8

const (
	EventActivateSession EventKind = iota + 1
	EventBeginSessionEnd
	EventFinishSessionEnd
	EventControlConnected
	EventControlDisconnected
	EventMediaConnecting
	EventMediaConnected
	EventMediaDisconnected
	EventRuntimeConnecting
	EventRuntimeConnected
	EventRuntimeDisconnected
	EventPlaybackEpochReady
	EventAudioStarted
	EventTurnCollecting
	EventTurnAdmitted
	EventTurnRunning
	EventTurnTerminal
	EventResponseCreating
	EventResponseStreaming
	EventResponseTerminal
	EventOutputOpened
	EventOutputSegmentOpened
	EventOutputChunkSent
	EventOutputSegmentClosed
	EventOutputClosed
	EventOutputFailed
	EventInterrupt
	EventDeadlineExpired
	EventExternalOutputAcquire
	EventExternalOutputStart
	EventExternalOutputRelease
	EventExternalInputBoundary
)

func (k EventKind) String() string {
	switch k {
	case EventActivateSession:
		return "ACTIVATE_SESSION"
	case EventBeginSessionEnd:
		return "BEGIN_SESSION_END"
	case EventFinishSessionEnd:
		return "FINISH_SESSION_END"
	case EventControlConnected:
		return "CONTROL_CONNECTED"
	case EventControlDisconnected:
		return "CONTROL_DISCONNECTED"
	case EventMediaConnecting:
		return "MEDIA_CONNECTING"
	case EventMediaConnected:
		return "MEDIA_CONNECTED"
	case EventMediaDisconnected:
		return "MEDIA_DISCONNECTED"
	case EventRuntimeConnecting:
		return "RUNTIME_CONNECTING"
	case EventRuntimeConnected:
		return "RUNTIME_CONNECTED"
	case EventRuntimeDisconnected:
		return "RUNTIME_DISCONNECTED"
	case EventPlaybackEpochReady:
		return "PLAYBACK_EPOCH_READY"
	case EventAudioStarted:
		return "AUDIO_STARTED"
	case EventTurnCollecting:
		return "TURN_COLLECTING"
	case EventTurnAdmitted:
		return "TURN_ADMITTED"
	case EventTurnRunning:
		return "TURN_RUNNING"
	case EventTurnTerminal:
		return "TURN_TERMINAL"
	case EventResponseCreating:
		return "RESPONSE_CREATING"
	case EventResponseStreaming:
		return "RESPONSE_STREAMING"
	case EventResponseTerminal:
		return "RESPONSE_TERMINAL"
	case EventOutputOpened:
		return "OUTPUT_OPENED"
	case EventOutputSegmentOpened:
		return "OUTPUT_SEGMENT_OPENED"
	case EventOutputChunkSent:
		return "OUTPUT_CHUNK_SENT"
	case EventOutputSegmentClosed:
		return "OUTPUT_SEGMENT_CLOSED"
	case EventOutputClosed:
		return "OUTPUT_CLOSED"
	case EventOutputFailed:
		return "OUTPUT_FAILED"
	case EventInterrupt:
		return "INTERRUPT"
	case EventDeadlineExpired:
		return "DEADLINE_EXPIRED"
	case EventExternalOutputAcquire:
		return "EXTERNAL_OUTPUT_ACQUIRE"
	case EventExternalOutputStart:
		return "EXTERNAL_OUTPUT_START"
	case EventExternalOutputRelease:
		return "EXTERNAL_OUTPUT_RELEASE"
	case EventExternalInputBoundary:
		return "EXTERNAL_INPUT_BOUNDARY"
	default:
		return "UNKNOWN"
	}
}

type Event struct {
	OwnerID            string
	Kind               EventKind
	ExternalInputFence uint64
	// Internal admission proof, never decoded from a public request. Only the
	// scoped external-speech POST may authorize an output after dialogue end.
	AuthorizedStandalone      bool
	ExpectedSessionGeneration uint64
	ExpectedCoordinatorEpoch  uint64
	ExpectedControlEpoch      uint64

	SessionGeneration uint64
	CoordinatorEpoch  uint64
	LinkEpoch         uint64
	AudioEpoch        int64
	TurnID            string
	SupersedingTurnID string
	ResponseID        string
	OutputID          string
	OutputGeneration  uint64
	SegmentSeq        uint64
	ChunkSeq          uint64
	DeadlineID        string
	DeadlineAt        time.Time
	// ResponseDeadlineID/At carry a sliding Response-idle watchdog alongside
	// Output progress. DeadlineID/At remain the primary Turn/Output deadline for
	// the event. Keeping the two scopes explicit lets one atomic PCM-progress
	// event renew both timers without confusing an Output timeout with a whole
	// Response timeout.
	ResponseDeadlineID string
	ResponseDeadlineAt time.Time
	Reason             string
	// Authoritative permits an Agent-originated PlaybackInterrupt correlated to
	// the current superseding Turn to rebase a speculative Gateway-local fence.
	// It is never set for callbacks or local timer events.
	Authoritative bool
}

type EffectKind uint8

const (
	EffectCancelOutputBeforeGeneration EffectKind = iota + 1
	EffectCancelRuntimeRun
	EffectScheduleDeadline
	EffectRevokeExternalOutput
)

type Effect struct {
	Kind             EffectKind
	OutputGeneration uint64
	TurnID           string
	ResponseID       string
	OutputID         string
	DeadlineID       string
	DeadlineAt       time.Time
	Reason           string
}

type Reduction struct {
	State    Snapshot
	Effects  []Effect
	Accepted bool
}

// Reduce is pure: it performs no I/O, takes no locks and blocks on nothing.
// Correlation fences reject every stale callback before it can mutate state.
func Reduce(current Snapshot, event Event) Reduction {
	next := current
	if event.Kind != EventActivateSession {
		endedExternalEvent := current.SessionState == SessionEnded && (event.Kind == EventExternalOutputAcquire || event.Kind == EventExternalOutputStart || event.Kind == EventExternalOutputRelease || event.Kind == EventExternalInputBoundary)
		if (current.SessionState == SessionInactive || current.SessionState == SessionEnded) && !linkLifecycleEvent(event.Kind) && !endedExternalEvent {
			return Reduction{State: current}
		}
		if event.SessionGeneration != 0 && event.SessionGeneration != current.SessionGeneration {
			return Reduction{State: current}
		}
		if event.CoordinatorEpoch != 0 && event.CoordinatorEpoch != current.CoordinatorEpoch {
			return Reduction{State: current}
		}
	}

	accepted := true
	var effects []Effect
	if current.ExternalOwnerID != "" && event.Kind == EventOutputOpened {
		return Reduction{State: current}
	}
	switch event.Kind {
	case EventExternalInputBoundary:
		if current.ExternalInputFence == ^uint64(0) {
			return Reduction{State: current}
		}
		next.ExternalInputFence++
	case EventExternalOutputAcquire:
		standalone := current.SessionState == SessionEnded && event.AuthorizedStandalone
		if (current.SessionState != SessionActive && !standalone) || current.Control.State != LinkUp || current.Media.State != LinkUp ||
			(standalone && (event.ExpectedSessionGeneration == 0 || event.ExpectedCoordinatorEpoch == 0 || event.ExpectedControlEpoch == 0)) ||
			current.ExternalOwnerID != "" || (current.TurnState != WorkNone && current.TurnState != WorkTerminal) || !current.terminalResponse() || !current.terminalOutput() ||
			(event.ExpectedSessionGeneration != 0 && event.ExpectedSessionGeneration != current.SessionGeneration) || (event.ExpectedCoordinatorEpoch != 0 && event.ExpectedCoordinatorEpoch != current.CoordinatorEpoch) || (event.ExpectedControlEpoch != 0 && event.ExpectedControlEpoch != current.Control.Epoch) ||
			event.AudioEpoch < 0 || event.ExternalInputFence != current.ExternalInputFence || event.LinkEpoch == 0 || event.LinkEpoch != current.Media.Epoch ||
			event.OwnerID == "" || event.ResponseID == "" || event.OutputID == "" || event.OutputGeneration <= current.OutputGeneration {
			accepted = false
			break
		}
		next.ExternalOwnerID, next.ExternalRunID, next.ExternalOutputID = event.OwnerID, event.ResponseID, event.OutputID
		next.ExternalGeneration, next.ExternalMediaEpoch = event.OutputGeneration, event.LinkEpoch
		next.ExternalAudioEpoch = event.AudioEpoch
		next.ExternalStandalone = standalone
		next.OutputGeneration = event.OutputGeneration
	case EventExternalOutputStart:
		accepted = (current.SessionState == SessionActive || (current.SessionState == SessionEnded && current.ExternalStandalone)) && current.ExternalOwnerID != "" && event.OwnerID == current.ExternalOwnerID && event.ResponseID == current.ExternalRunID && event.OutputID == current.ExternalOutputID &&
			event.OutputGeneration == current.ExternalGeneration && event.AudioEpoch == current.ExternalAudioEpoch && event.ExternalInputFence == current.ExternalInputFence && current.Media.State == LinkUp && current.Control.State == LinkUp && current.Media.Epoch == current.ExternalMediaEpoch
	case EventExternalOutputRelease:
		if current.ExternalOwnerID == "" || event.OwnerID != current.ExternalOwnerID {
			accepted = false
			break
		}
		next.ExternalOwnerID, next.ExternalRunID, next.ExternalOutputID = "", "", ""
		next.ExternalGeneration, next.ExternalMediaEpoch = 0, 0
		next.ExternalAudioEpoch = 0
		next.ExternalStandalone = false
	case EventActivateSession:
		initialActivation := current.SessionState == SessionInactive &&
			(current.CoordinatorEpoch == 0 ||
				(event.SessionGeneration == current.SessionGeneration &&
					event.CoordinatorEpoch == current.CoordinatorEpoch))
		reactivation := current.SessionState == SessionEnded &&
			event.SessionGeneration > current.SessionGeneration &&
			event.CoordinatorEpoch == current.CoordinatorEpoch
		if (!initialActivation && !reactivation) || event.SessionGeneration == 0 || event.CoordinatorEpoch == 0 {
			accepted = false
			break
		}
		// A logical Session may end while its Control/Media/Runtime links remain
		// healthy. The next explicit device wake creates a higher generation on
		// the same Coordinator actor and reuses only those transport facts; every
		// piece of Turn/Response/Output state is reset and therefore fenced.
		control, media, runtime := current.Control, current.Media, current.Runtime
		outputGeneration := current.OutputGeneration
		if outputGeneration == 0 {
			outputGeneration = 1
		}
		if reactivation {
			outputGeneration = current.OutputGeneration + 1
			if outputGeneration == 0 {
				outputGeneration = 1
			}
		}
		next = Snapshot{
			SessionState: SessionActive, SessionGeneration: event.SessionGeneration,
			CoordinatorEpoch: event.CoordinatorEpoch, OutputGeneration: outputGeneration,
			Control: control, Media: media, Runtime: runtime, PlaybackEpoch: current.PlaybackEpoch,
			// Ready belongs to the retained Runtime transport, not the wake-scoped
			// dialogue. Dropping it invalidates prewarm until a needless reconnect.
		}
	case EventBeginSessionEnd:
		if current.SessionState != SessionActive {
			accepted = false
			break
		}
		next.SessionState = SessionEnding
		next.LastReason = event.Reason
		next = cancelActiveWork(next)
	case EventFinishSessionEnd:
		if current.SessionState != SessionEnding {
			accepted = false
			break
		}
		next = cancelActiveWork(next)
		next.SessionState = SessionEnded
	case EventControlConnected:
		accepted = connectLink(&next.Control, event.LinkEpoch)
	case EventControlDisconnected:
		accepted = disconnectLink(&next.Control, event.LinkEpoch)
	case EventMediaConnecting:
		accepted = connectingLink(&next.Media, event.LinkEpoch)
	case EventMediaConnected:
		accepted = connectLink(&next.Media, event.LinkEpoch)
	case EventMediaDisconnected:
		accepted = disconnectLink(&next.Media, event.LinkEpoch)
		if accepted && next.OutputState == OutputOpen {
			next.OutputState = OutputFailedToSend
			next.SegmentState = terminalSegmentSendFailure(next.SegmentState)
			// Media loss is already a terminal result for the current logical
			// output. Its old timer must not fire after the Run and replacement
			// Media link have converged, otherwise a stale timeout advances the
			// playback generation and sends an unrelated urgent stop.
			next.OutputDeadline = DeadlineSnapshot{}
			next.LastReason = event.Reason
		}
	case EventRuntimeConnecting:
		accepted = connectingLink(&next.Runtime, event.LinkEpoch)
	case EventRuntimeConnected:
		accepted = connectLink(&next.Runtime, event.LinkEpoch)
	case EventRuntimeDisconnected:
		accepted = disconnectLink(&next.Runtime, event.LinkEpoch)
		if accepted {
			if next.TurnState == WorkRunning {
				next.TurnState = WorkTerminal
				next.TurnDeadline = DeadlineSnapshot{}
			}
			next.ResponseState = terminalFailure(next.ResponseState)
			next.OutputState = terminalSendFailure(next.OutputState)
			next.SegmentState = terminalSegmentSendFailure(next.SegmentState)
			next.ResponseDeadline, next.OutputDeadline = DeadlineSnapshot{}, DeadlineSnapshot{}
			next.LastReason = event.Reason
		}
	case EventPlaybackEpochReady:
		if event.LinkEpoch == 0 || event.LinkEpoch != current.Runtime.Epoch ||
			event.OutputGeneration == 0 || event.LinkEpoch <= current.PlaybackEpoch {
			accepted = false
			break
		}
		// A new TTS subscription is a new transport epoch. Any buffered output
		// owned by the previous subscription is terminal locally; numeric playback
		// generations may legitimately restart after an Agent process restart.
		next.PlaybackEpoch = event.LinkEpoch
		next.OutputGeneration = event.OutputGeneration
		if next.OutputState == OutputOpen {
			next.OutputState = OutputFailedToSend
			next.SegmentState = terminalSegmentSendFailure(next.SegmentState)
		}
		next.OutputDeadline = DeadlineSnapshot{}
		if next.ResponsePlanClosed && next.ResponseState != ResponseNone && next.ResponseState != ResponseDone {
			next.ResponseState = ResponseFailed
			next.ResponseDeadline = DeadlineSnapshot{}
		}
	case EventAudioStarted:
		if current.SessionState != SessionActive || event.AudioEpoch <= current.AudioEpoch {
			accepted = false
			break
		}
		next.AudioEpoch = event.AudioEpoch
		next.TurnID, next.ResponseID, next.OutputID = "", "", ""
		next.TurnState, next.ResponseState, next.OutputState = WorkNone, ResponseNone, OutputNone
		next.SegmentSeq, next.SegmentState, next.ChunkSeq = 0, SegmentNone, 0
		next.TurnDeadline, next.ResponseDeadline, next.OutputDeadline = DeadlineSnapshot{}, DeadlineSnapshot{}, DeadlineSnapshot{}
		next.ResponsePlanClosed = false
	case EventTurnCollecting:
		if current.SessionState != SessionActive || event.AudioEpoch != current.AudioEpoch || event.TurnID == "" ||
			(current.TurnState != WorkNone && current.TurnState != WorkTerminal) {
			accepted = false
			break
		}
		next.TurnID, next.TurnState = event.TurnID, WorkCollecting
		next.ResponseID, next.OutputID = "", ""
		next.ResponseState, next.OutputState = ResponseNone, OutputNone
		next.SegmentSeq, next.SegmentState, next.ChunkSeq = 0, SegmentNone, 0
		next.TurnDeadline = deadlineSnapshot(event)
		next.ResponseDeadline, next.OutputDeadline = DeadlineSnapshot{}, DeadlineSnapshot{}
		next.ResponsePlanClosed = false
		effects = deadlineEffect(event, next)
	case EventTurnAdmitted:
		if !sameTurn(current, event) || current.TurnState != WorkCollecting {
			accepted = false
			break
		}
		next.TurnState = WorkAdmitted
	case EventTurnRunning:
		if !sameTurn(current, event) || (current.TurnState != WorkAdmitted && current.TurnState != WorkCollecting) {
			accepted = false
			break
		}
		next.TurnState = WorkRunning
	case EventTurnTerminal:
		if !sameTurn(current, event) || current.TurnState == WorkTerminal {
			accepted = false
			break
		}
		next.TurnState = WorkTerminal
		next.TurnDeadline = DeadlineSnapshot{}
		next.LastReason = event.Reason
	case EventResponseCreating:
		if !sameTurn(current, event) || current.TurnState < WorkAdmitted || event.ResponseID == "" ||
			!current.terminalResponse() {
			accepted = false
			break
		}
		next.ResponseID, next.ResponseState = event.ResponseID, ResponseCreating
		// Once a correlated Response exists, its own idle watchdog (and then the
		// Output watchdog) owns liveness. The Turn deadline only protects the
		// pre-response phase and must not become a hidden total-duration limit.
		next.TurnDeadline = DeadlineSnapshot{}
		next.ResponseDeadline = deadlineSnapshot(event)
		next.ResponsePlanClosed = false
		effects = responseDeadlineEffect(event, next)
	case EventResponseStreaming:
		if !sameResponse(current, event) || current.ResponseState != ResponseCreating {
			accepted = false
			break
		}
		next.ResponseState = ResponseStreaming
	case EventResponseTerminal:
		if !sameResponse(current, event) || current.terminalResponse() {
			accepted = false
			break
		}
		next.ResponsePlanClosed = true
		if current.terminalOutput() {
			next.ResponseState = responseTerminalForOutput(current.OutputState)
			next.ResponseDeadline = DeadlineSnapshot{}
		} else {
			// The response plan has ended and only an already-open local Output is
			// draining. Its progress-based Output deadline is the sole watchdog;
			// an older Response timer must never cut that drain short.
			next.ResponseDeadline = DeadlineSnapshot{}
		}
		next.LastReason = event.Reason
	case EventOutputOpened:
		if !sameResponse(current, event) || event.OutputID == "" || event.SegmentSeq == 0 || event.OutputGeneration != current.OutputGeneration ||
			!current.terminalOutput() {
			accepted = false
			break
		}
		next.OutputID, next.OutputState = event.OutputID, OutputOpen
		next.SegmentSeq, next.SegmentState, next.ChunkSeq = event.SegmentSeq, SegmentOpen, 0
		next.OutputDeadline = deadlineSnapshot(event)
		effects = deadlineEffect(event, next)
		if responseDeadline := responseDeadlineSnapshot(event); !current.ResponsePlanClosed && responseDeadline.ID != "" {
			next.ResponseDeadline = responseDeadline
			effects = append(effects, responseDeadlineEffect(event, next)...)
		}
	case EventOutputSegmentOpened:
		if !sameOutput(current, event) || current.OutputState != OutputOpen ||
			current.SegmentState != SegmentClosed || event.SegmentSeq <= current.SegmentSeq {
			accepted = false
			break
		}
		next.SegmentSeq, next.SegmentState, next.ChunkSeq = event.SegmentSeq, SegmentOpen, 0
		next.OutputDeadline = deadlineSnapshot(event)
		effects = deadlineEffect(event, next)
		if responseDeadline := responseDeadlineSnapshot(event); !current.ResponsePlanClosed && responseDeadline.ID != "" {
			next.ResponseDeadline = responseDeadline
			effects = append(effects, responseDeadlineEffect(event, next)...)
		}
	case EventOutputChunkSent:
		if !sameSegment(current, event) || current.OutputState != OutputOpen ||
			current.SegmentState != SegmentOpen || event.ChunkSeq <= current.ChunkSeq {
			accepted = false
			break
		}
		next.ChunkSeq = event.ChunkSeq
		if event.DeadlineID != "" && !event.DeadlineAt.IsZero() {
			next.OutputDeadline = deadlineSnapshot(event)
			effects = deadlineEffect(event, next)
		}
		if responseDeadline := responseDeadlineSnapshot(event); !current.ResponsePlanClosed && responseDeadline.ID != "" {
			next.ResponseDeadline = responseDeadline
			effects = append(effects, responseDeadlineEffect(event, next)...)
		}
	case EventOutputSegmentClosed:
		if !sameSegment(current, event) || current.OutputState != OutputOpen || current.SegmentState != SegmentOpen {
			accepted = false
			break
		}
		next.SegmentState = SegmentClosed
		if event.DeadlineID != "" && !event.DeadlineAt.IsZero() {
			next.OutputDeadline = deadlineSnapshot(event)
			effects = deadlineEffect(event, next)
		}
		if responseDeadline := responseDeadlineSnapshot(event); !current.ResponsePlanClosed && responseDeadline.ID != "" {
			next.ResponseDeadline = responseDeadline
			effects = append(effects, responseDeadlineEffect(event, next)...)
		}
	case EventOutputClosed:
		if !sameSegment(current, event) || current.OutputState != OutputOpen ||
			(current.SegmentState != SegmentOpen && current.SegmentState != SegmentClosed) {
			accepted = false
			break
		}
		// Local EOS is authoritative. No PlaybackStarted/Completed ACK follows.
		next.OutputState = OutputClosed
		next.SegmentState = SegmentClosed
		next.OutputDeadline = DeadlineSnapshot{}
		if current.ResponsePlanClosed {
			next.ResponseState = ResponseDone
			next.ResponseDeadline = DeadlineSnapshot{}
		} else if responseDeadline := responseDeadlineSnapshot(event); responseDeadline.ID != "" {
			// The Output is complete but the runtime may still publish another
			// logical Output (for example Quick -> Main) or its terminal. Arm a
			// fresh idle gap rather than retaining the Response's original start
			// deadline.
			next.ResponseDeadline = responseDeadline
			effects = responseDeadlineEffect(event, next)
		}
	case EventOutputFailed:
		if !sameSegment(current, event) || current.OutputState != OutputOpen || current.SegmentState != SegmentOpen {
			accepted = false
			break
		}
		next.OutputState = OutputFailedToSend
		next.SegmentState = SegmentFailedToSend
		next.LastReason = event.Reason
		next.OutputDeadline = DeadlineSnapshot{}
		if current.ResponsePlanClosed {
			next.ResponseState = ResponseFailed
			next.ResponseDeadline = DeadlineSnapshot{}
		} else if responseDeadline := responseDeadlineSnapshot(event); responseDeadline.ID != "" {
			next.ResponseDeadline = responseDeadline
			effects = responseDeadlineEffect(event, next)
		}
	case EventInterrupt:
		if current.SessionState != SessionActive {
			accepted = false
			break
		}
		requestedGeneration := event.OutputGeneration
		if requestedGeneration == 0 {
			requestedGeneration = next.OutputGeneration + 1
		}
		if requestedGeneration <= next.OutputGeneration {
			correlatedAuthoritativeRebase := event.Authoritative && event.LinkEpoch != 0 &&
				event.LinkEpoch == current.Runtime.Epoch && event.SupersedingTurnID != "" &&
				event.SupersedingTurnID == current.TurnID
			if !correlatedAuthoritativeRebase {
				accepted = false
				break
			}
		}
		next.OutputGeneration = requestedGeneration
		preserveCurrentTurn := event.SupersedingTurnID != "" &&
			event.SupersedingTurnID == current.TurnID
		if !preserveCurrentTurn {
			if next.OutputState == OutputOpen {
				next.OutputState = OutputCancelled
				if next.SegmentState == SegmentOpen || next.SegmentState == SegmentClosed {
					next.SegmentState = SegmentCancelled
				}
			}
			if next.ResponseState == ResponseCreating || next.ResponseState == ResponseStreaming {
				next.ResponseState = ResponseCancelled
			}
			// Interrupt is the logical terminal of the superseded Turn. Runtime/TTS
			// cancellation remains asynchronous cleanup, but the next admitted user
			// input must never wait for a RunCancelled callback before it can enter
			// COLLECTING. A runtime interrupt can arrive after the superseding Turn is
			// already collecting; SupersedingTurnID keeps that new Turn intact.
			if next.TurnState != WorkNone && next.TurnState != WorkTerminal {
				next.TurnState = WorkTerminal
			}
			next.TurnDeadline, next.ResponseDeadline, next.OutputDeadline = DeadlineSnapshot{}, DeadlineSnapshot{}, DeadlineSnapshot{}
		}
		next.LastReason = event.Reason
		effects = append(effects, Effect{Kind: EffectCancelOutputBeforeGeneration, OutputGeneration: next.OutputGeneration, Reason: event.Reason})
		if !preserveCurrentTurn && current.TurnState == WorkRunning {
			effects = append(effects, Effect{Kind: EffectCancelRuntimeRun, TurnID: current.TurnID, ResponseID: current.ResponseID, Reason: event.Reason})
		}
	case EventDeadlineExpired:
		if event.DeadlineID == "" {
			accepted = false
			break
		}
		switch event.DeadlineID {
		case current.OutputDeadline.ID:
			next.OutputState = terminalSendFailure(next.OutputState)
			next.SegmentState = terminalSegmentSendFailure(next.SegmentState)
			next.OutputDeadline = DeadlineSnapshot{}
			if current.ResponsePlanClosed {
				next.ResponseState = terminalFailure(next.ResponseState)
				next.ResponseDeadline = DeadlineSnapshot{}
			}
		case current.ResponseDeadline.ID:
			next.OutputState = terminalSendFailure(next.OutputState)
			next.SegmentState = terminalSegmentSendFailure(next.SegmentState)
			next.ResponseState = terminalFailure(next.ResponseState)
			next.ResponseDeadline, next.OutputDeadline = DeadlineSnapshot{}, DeadlineSnapshot{}
		case current.TurnDeadline.ID:
			next.OutputState = terminalSendFailure(next.OutputState)
			next.SegmentState = terminalSegmentSendFailure(next.SegmentState)
			next.ResponseState = terminalFailure(next.ResponseState)
			if next.TurnState != WorkNone {
				next.TurnState = WorkTerminal
			}
			next.TurnDeadline, next.ResponseDeadline, next.OutputDeadline = DeadlineSnapshot{}, DeadlineSnapshot{}, DeadlineSnapshot{}
		default:
			accepted = false
		}
		next.LastReason = "deadline_expired"
	default:
		accepted = false
	}

	if !accepted {
		return Reduction{State: current}
	}
	if current.ExternalOwnerID != "" && event.Kind != EventExternalOutputAcquire && event.Kind != EventExternalOutputStart && event.Kind != EventExternalOutputRelease &&
		(event.Kind == EventExternalInputBoundary || event.Kind == EventTurnCollecting || event.Kind == EventAudioStarted || event.Kind == EventInterrupt || event.Kind == EventPlaybackEpochReady ||
			next.SessionState != current.SessionState || next.SessionGeneration != current.SessionGeneration || next.CoordinatorEpoch != current.CoordinatorEpoch || next.Control != current.Control || next.Media != current.Media) {
		effects = append(effects, Effect{Kind: EffectRevokeExternalOutput, ResponseID: current.ExternalRunID, OutputGeneration: current.ExternalGeneration, Reason: "speech_owner_revoked"})
		next.ExternalOwnerID, next.ExternalRunID, next.ExternalOutputID = "", "", ""
		next.ExternalGeneration, next.ExternalMediaEpoch = 0, 0
		next.ExternalAudioEpoch = 0
		next.ExternalStandalone = false
	}
	next.StateVersion = current.StateVersion + 1
	return Reduction{State: next, Effects: effects, Accepted: true}
}

func connectingLink(link *LinkSnapshot, epoch uint64) bool {
	if epoch == 0 || epoch < link.Epoch {
		return false
	}
	link.Epoch, link.State = epoch, LinkConnecting
	return true
}

func connectLink(link *LinkSnapshot, epoch uint64) bool {
	if epoch == 0 || epoch < link.Epoch {
		return false
	}
	link.Epoch, link.State = epoch, LinkUp
	return true
}

func disconnectLink(link *LinkSnapshot, epoch uint64) bool {
	if epoch == 0 || epoch != link.Epoch {
		return false
	}
	link.State = LinkDown
	return true
}

func sameTurn(state Snapshot, event Event) bool {
	return event.AudioEpoch == state.AudioEpoch && event.TurnID != "" && event.TurnID == state.TurnID
}

func sameResponse(state Snapshot, event Event) bool {
	return sameTurn(state, event) && event.ResponseID != "" && event.ResponseID == state.ResponseID
}

func sameOutput(state Snapshot, event Event) bool {
	return sameResponse(state, event) && event.OutputID != "" && event.OutputID == state.OutputID &&
		event.OutputGeneration == state.OutputGeneration
}

func sameSegment(state Snapshot, event Event) bool {
	return sameOutput(state, event) && event.SegmentSeq != 0 && event.SegmentSeq == state.SegmentSeq
}

func terminalFailure(state ResponseState) ResponseState {
	if state == ResponseCreating || state == ResponseStreaming {
		return ResponseFailed
	}
	return state
}

func responseTerminalForOutput(state OutputState) ResponseState {
	switch state {
	case OutputCancelled:
		return ResponseCancelled
	case OutputFailedToSend:
		return ResponseFailed
	default:
		return ResponseDone
	}
}

func terminalSendFailure(state OutputState) OutputState {
	if state == OutputOpen {
		return OutputFailedToSend
	}
	return state
}

func terminalSegmentSendFailure(state SegmentState) SegmentState {
	if state == SegmentOpen || state == SegmentClosed {
		return SegmentFailedToSend
	}
	return state
}

func cancelActiveWork(state Snapshot) Snapshot {
	if state.OutputState == OutputOpen {
		state.OutputState = OutputCancelled
		if state.SegmentState == SegmentOpen || state.SegmentState == SegmentClosed {
			state.SegmentState = SegmentCancelled
		}
	}
	if state.ResponseState == ResponseCreating || state.ResponseState == ResponseStreaming {
		state.ResponseState = ResponseCancelled
	}
	if state.TurnState != WorkNone && state.TurnState != WorkTerminal {
		state.TurnState = WorkTerminal
	}
	state.TurnDeadline, state.ResponseDeadline, state.OutputDeadline = DeadlineSnapshot{}, DeadlineSnapshot{}, DeadlineSnapshot{}
	return state
}

func deadlineSnapshot(event Event) DeadlineSnapshot {
	if event.DeadlineID == "" || event.DeadlineAt.IsZero() {
		return DeadlineSnapshot{}
	}
	return DeadlineSnapshot{ID: event.DeadlineID, At: event.DeadlineAt}
}

func responseDeadlineSnapshot(event Event) DeadlineSnapshot {
	if event.ResponseDeadlineID == "" || event.ResponseDeadlineAt.IsZero() {
		return DeadlineSnapshot{}
	}
	return DeadlineSnapshot{ID: event.ResponseDeadlineID, At: event.ResponseDeadlineAt}
}

func deadlineEffect(event Event, state Snapshot) []Effect {
	if event.DeadlineID == "" || event.DeadlineAt.IsZero() {
		return nil
	}
	return []Effect{{
		Kind: EffectScheduleDeadline, DeadlineID: event.DeadlineID,
		DeadlineAt: event.DeadlineAt, TurnID: state.TurnID,
		ResponseID: state.ResponseID, OutputID: state.OutputID,
		OutputGeneration: state.OutputGeneration,
	}}
}

// responseDeadlineEffect deliberately leaves OutputID empty. The side-effect
// layer uses that correlation shape to cancel a stalled Response producer,
// while an Output deadline remains scoped to the current media delivery.
func responseDeadlineEffect(event Event, state Snapshot) []Effect {
	if event.ResponseDeadlineID == "" || event.ResponseDeadlineAt.IsZero() {
		// EventResponseCreating carries its Response deadline in the primary
		// fields because no Output exists yet.
		if event.Kind != EventResponseCreating || event.DeadlineID == "" || event.DeadlineAt.IsZero() {
			return nil
		}
		return []Effect{{
			Kind: EffectScheduleDeadline, DeadlineID: event.DeadlineID,
			DeadlineAt: event.DeadlineAt, TurnID: state.TurnID,
			ResponseID: state.ResponseID, OutputGeneration: state.OutputGeneration,
		}}
	}
	return []Effect{{
		Kind: EffectScheduleDeadline, DeadlineID: event.ResponseDeadlineID,
		DeadlineAt: event.ResponseDeadlineAt, TurnID: state.TurnID,
		ResponseID: state.ResponseID, OutputGeneration: state.OutputGeneration,
	}}
}

func linkLifecycleEvent(kind EventKind) bool {
	switch kind {
	case EventControlConnected, EventControlDisconnected,
		EventMediaConnecting, EventMediaConnected, EventMediaDisconnected,
		EventRuntimeConnecting, EventRuntimeConnected, EventRuntimeDisconnected,
		EventPlaybackEpochReady:
		return true
	default:
		return false
	}
}
