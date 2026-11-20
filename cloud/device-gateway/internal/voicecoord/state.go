// Package voicecoord owns the logical voice-session state for one device.
//
// It deliberately does not model the device's physical player. A sentence
// Segment is terminal when its PCM stream is written, cancelled, or fails to
// send. The logical Output remains open across non-final sentence segments and
// closes only at the final segment. Playback feedback is telemetry and never a
// transition precondition here.
package voicecoord

import "time"

type SessionState uint8

const (
	SessionInactive SessionState = iota
	SessionActive
	SessionEnding
	SessionEnded
)

func (s SessionState) String() string {
	switch s {
	case SessionInactive:
		return "INACTIVE"
	case SessionActive:
		return "ACTIVE"
	case SessionEnding:
		return "ENDING"
	case SessionEnded:
		return "ENDED"
	default:
		return "UNKNOWN"
	}
}

type WorkState uint8

const (
	WorkNone WorkState = iota
	WorkCollecting
	WorkAdmitted
	WorkRunning
	WorkTerminal
)

func (s WorkState) String() string {
	switch s {
	case WorkNone:
		return "NONE"
	case WorkCollecting:
		return "COLLECTING"
	case WorkAdmitted:
		return "ADMITTED"
	case WorkRunning:
		return "RUNNING"
	case WorkTerminal:
		return "TERMINAL"
	default:
		return "UNKNOWN"
	}
}

type ResponseState uint8

const (
	ResponseNone ResponseState = iota
	ResponseCreating
	ResponseStreaming
	ResponseDone
	ResponseCancelled
	ResponseFailed
)

func (s ResponseState) String() string {
	switch s {
	case ResponseNone:
		return "NONE"
	case ResponseCreating:
		return "CREATING"
	case ResponseStreaming:
		return "STREAMING"
	case ResponseDone:
		return "DONE"
	case ResponseCancelled:
		return "CANCELLED"
	case ResponseFailed:
		return "FAILED"
	default:
		return "UNKNOWN"
	}
}

type OutputState uint8

const (
	OutputNone OutputState = iota
	OutputOpen
	OutputClosed
	OutputCancelled
	OutputFailedToSend
)

func (s OutputState) String() string {
	switch s {
	case OutputNone:
		return "NONE"
	case OutputOpen:
		return "OPEN"
	case OutputClosed:
		return "CLOSED"
	case OutputCancelled:
		return "CANCELLED"
	case OutputFailedToSend:
		return "FAILED_TO_SEND"
	default:
		return "UNKNOWN"
	}
}

type SegmentState uint8

const (
	SegmentNone SegmentState = iota
	SegmentOpen
	SegmentClosed
	SegmentCancelled
	SegmentFailedToSend
)

func (s SegmentState) String() string {
	switch s {
	case SegmentNone:
		return "NONE"
	case SegmentOpen:
		return "OPEN"
	case SegmentClosed:
		return "CLOSED"
	case SegmentCancelled:
		return "CANCELLED"
	case SegmentFailedToSend:
		return "FAILED_TO_SEND"
	default:
		return "UNKNOWN"
	}
}

type LinkState uint8

const (
	LinkDown LinkState = iota
	LinkConnecting
	LinkUp
)

func (s LinkState) String() string {
	switch s {
	case LinkDown:
		return "DOWN"
	case LinkConnecting:
		return "CONNECTING"
	case LinkUp:
		return "UP"
	default:
		return "UNKNOWN"
	}
}

type LinkSnapshot struct {
	State LinkState
	Epoch uint64
}

type DeadlineSnapshot struct {
	ID string
	At time.Time
}

// Snapshot is immutable outside the actor. Every accepted event increments
// StateVersion, which makes projections and logs monotonic and idempotent.
type Snapshot struct {
	// External speech has its own owner; it is never an invented ASR/Agent Turn.
	ExternalOwnerID    string
	ExternalRunID      string
	ExternalOutputID   string
	ExternalGeneration uint64
	ExternalMediaEpoch uint64
	// The external owner freezes the observed capture fence independently from
	// AudioEpoch, which advances only when canonical ASR admits real input.
	ExternalAudioEpoch int64
	// True only for an explicitly authorized new external output while the
	// listening conversation stays ENDED. It is never an ASR activation.
	ExternalStandalone bool
	// Changes only at an observed input/capture boundary; it is not a
	// microphone epoch and never creates an ASR Turn.
	ExternalInputFence uint64
	SessionState       SessionState
	SessionGeneration  uint64
	CoordinatorEpoch   uint64
	StateVersion       uint64

	Control LinkSnapshot
	Media   LinkSnapshot
	Runtime LinkSnapshot

	AudioEpoch       int64
	TurnID           string
	TurnState        WorkState
	ResponseID       string
	ResponseState    ResponseState
	OutputID         string
	OutputState      OutputState
	PlaybackEpoch    uint64
	OutputGeneration uint64
	SegmentSeq       uint64
	SegmentState     SegmentState
	ChunkSeq         uint64

	TurnDeadline       DeadlineSnapshot
	ResponseDeadline   DeadlineSnapshot
	OutputDeadline     DeadlineSnapshot
	ResponsePlanClosed bool
	LastReason         string
}

func (s Snapshot) terminalOutput() bool {
	return s.OutputState == OutputNone || s.OutputState == OutputClosed ||
		s.OutputState == OutputCancelled || s.OutputState == OutputFailedToSend
}

func (s Snapshot) terminalResponse() bool {
	return s.ResponseState == ResponseNone || s.ResponseState == ResponseDone ||
		s.ResponseState == ResponseCancelled || s.ResponseState == ResponseFailed
}
