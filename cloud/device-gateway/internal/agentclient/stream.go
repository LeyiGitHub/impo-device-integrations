package agentclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	agentv1 "device-gateway/api/gen/agent/v1"
)

type Stream struct {
	client *Client
	scope  Scope
	stream agentv1.AgentRuntimeDataPlane_RunClient

	mu  sync.Mutex
	seq uint64
}

var requestSequence atomic.Uint64

func (c *Client) OpenSession(ctx context.Context, scope Scope) (*Stream, error) {
	if c == nil || c.data == nil {
		return nil, errors.New("agent data plane is unavailable")
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	stream, err := c.data.Run(ctx)
	if err != nil {
		return nil, fmt.Errorf("open Agent runtime stream: %w", err)
	}
	return &Stream{client: c, scope: scope, stream: stream}, nil
}

func (s *Stream) Recv() (*agentv1.AgentRuntimeEvent, error) {
	if s == nil || s.stream == nil {
		return nil, errors.New("agent stream is unavailable")
	}
	return s.stream.Recv()
}

func (s *Stream) CloseSend() error {
	if s == nil || s.stream == nil {
		return nil
	}
	return s.stream.CloseSend()
}

func (s *Stream) StartTurn(value *agentv1.StartTurn, idempotencyKey string) error {
	if value == nil {
		return errors.New("start_turn is required")
	}
	return s.send(idempotencyKey, func(command *agentv1.AgentRuntimeCommand) {
		command.Body = &agentv1.AgentRuntimeCommand_StartTurn{StartTurn: value}
	})
}

func (s *Stream) InputRevision(value *agentv1.InputRevision, idempotencyKey string) error {
	if value == nil {
		return errors.New("input_revision is required")
	}
	return s.send(idempotencyKey, func(command *agentv1.AgentRuntimeCommand) {
		command.Body = &agentv1.AgentRuntimeCommand_InputRevision{InputRevision: value}
	})
}

func (s *Stream) Cancel(value *agentv1.Cancel, idempotencyKey string) error {
	if value == nil {
		return errors.New("cancel is required")
	}
	return s.send(idempotencyKey, func(command *agentv1.AgentRuntimeCommand) {
		command.Body = &agentv1.AgentRuntimeCommand_Cancel{Cancel: value}
	})
}

func (s *Stream) Pause(value *agentv1.Pause, idempotencyKey string) error {
	if value == nil {
		return errors.New("pause is required")
	}
	return s.send(idempotencyKey, func(command *agentv1.AgentRuntimeCommand) {
		command.Body = &agentv1.AgentRuntimeCommand_Pause{Pause: value}
	})
}

func (s *Stream) Resume(value *agentv1.Resume, idempotencyKey string) error {
	if value == nil {
		return errors.New("resume is required")
	}
	return s.send(idempotencyKey, func(command *agentv1.AgentRuntimeCommand) {
		command.Body = &agentv1.AgentRuntimeCommand_Resume{Resume: value}
	})
}

func (s *Stream) ExternalResult(value *agentv1.ExternalResult, idempotencyKey string) error {
	if value == nil {
		return errors.New("external_result is required")
	}
	return s.send(idempotencyKey, func(command *agentv1.AgentRuntimeCommand) {
		command.Body = &agentv1.AgentRuntimeCommand_ExternalResult{ExternalResult: value}
	})
}

func (s *Stream) Presence(value *agentv1.PresenceObservation, idempotencyKey string) error {
	if value == nil {
		return errors.New("presence is required")
	}
	return s.send(idempotencyKey, func(command *agentv1.AgentRuntimeCommand) {
		command.Body = &agentv1.AgentRuntimeCommand_Presence{Presence: value}
	})
}

func (s *Stream) Playback(value *agentv1.Playback, idempotencyKey string) error {
	if value == nil {
		return errors.New("playback is required")
	}
	return s.send(idempotencyKey, func(command *agentv1.AgentRuntimeCommand) {
		command.Body = &agentv1.AgentRuntimeCommand_Playback{Playback: value}
	})
}

func (s *Stream) send(idempotencyKey string, setBody func(*agentv1.AgentRuntimeCommand)) error {
	if s == nil || s.client == nil || s.stream == nil {
		return errors.New("agent stream is unavailable")
	}
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		return errors.New("agent command idempotency_key is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.seq + 1
	requestID := fmt.Sprintf("gateway-%d", requestSequence.Add(1))
	requestContext, err := s.client.RequestContext(s.scope, requestID, idempotencyKey)
	if err != nil {
		return err
	}
	command := &agentv1.AgentRuntimeCommand{Context: requestContext, GatewaySeq: next}
	setBody(command)
	if err := s.stream.Send(command); err != nil {
		return err
	}
	s.seq = next
	return nil
}
