// Package voiceadmission owns the bounded decision that turns a final ASR
// candidate into a dialogue turn. It is intentionally pure: transport, player
// and voiceprint state are not allowed to become admission prerequisites.
package voiceadmission

import (
	"strings"
	"time"
)

const (
	DefaultHold = 1200 * time.Millisecond
	MaxHold     = 3 * time.Second
)

type Action uint8

const (
	Reject Action = iota
	Hold
	Admit
	Interrupt
)

type Candidate struct {
	Text                  string
	Revision              uint64
	ProviderShouldSubmit  bool
	QualitySemanticSignal bool
	AdmissionOverride     bool
	InterruptEvidence     bool
	RequestedHold         time.Duration
}

type Decision struct {
	Action  Action
	Reason  string
	HoldFor time.Duration
}

// Decide contains only business evidence. Playback callbacks, link state,
// distance classification and voiceprint results are deliberately absent.
func Decide(candidate Candidate) Decision {
	if strings.TrimSpace(candidate.Text) == "" || candidate.Revision == 0 {
		return Decision{Action: Reject, Reason: "empty_or_unversioned_final"}
	}
	if candidate.InterruptEvidence {
		return Decision{Action: Interrupt, Reason: "accepted_interrupt"}
	}
	if candidate.ProviderShouldSubmit || candidate.AdmissionOverride {
		return Decision{Action: Admit, Reason: "accepted_final"}
	}
	if candidate.QualitySemanticSignal {
		holdFor := candidate.RequestedHold
		if holdFor <= 0 {
			holdFor = DefaultHold
		}
		if holdFor > MaxHold {
			holdFor = MaxHold
		}
		return Decision{Action: Hold, Reason: "semantic_continuation", HoldFor: holdFor}
	}
	return Decision{Action: Reject, Reason: "provider_rejected"}
}
