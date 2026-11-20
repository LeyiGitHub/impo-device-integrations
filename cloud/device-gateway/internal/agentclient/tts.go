package agentclient

import (
	"context"
	"errors"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
)

const listTTSVoicesTimeout = 25 * time.Second
const synthesizePromptTimeout = 8 * time.Second

// ListTTSVoices returns the Agent-owned Speech Synthesis catalog for one
// trusted device session. Provider endpoints and credentials never cross this
// boundary.
func (c *Client) ListTTSVoices(
	ctx context.Context,
	scope Scope,
	refresh bool,
	idempotencyKey string,
) (*agentv1.ListTtsVoicesResponse, error) {
	if c == nil || c.data == nil {
		return nil, errors.New("agent data plane is unavailable")
	}
	// A forced provider catalog refresh regularly takes longer than the
	// runtime's low-latency unary timeout. Match Agent's own development
	// console budget while still inheriting an earlier caller cancellation.
	callContext, requestContext, cancel, err := c.unaryRequestWithin(
		ctx, scope, "list-tts-voices", idempotencyKey, listTTSVoicesTimeout,
	)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return c.data.ListTtsVoices(callContext, &agentv1.ListTtsVoicesRequest{
		Context: requestContext,
		Refresh: refresh,
	})
}

// SynthesizePrompt asks Agent to render a short recovery phrase with the
// session-selected voice, without creating a conversational model turn.
func (c *Client) SynthesizePrompt(
	ctx context.Context,
	scope Scope,
	text string,
	voiceID string,
	idempotencyKey string,
) (*agentv1.SynthesizePromptResponse, error) {
	if c == nil || c.data == nil {
		return nil, errors.New("agent data plane is unavailable")
	}
	callContext, requestContext, cancel, err := c.unaryRequestWithin(
		ctx, scope, "synthesize-prompt", idempotencyKey, synthesizePromptTimeout,
	)
	if err != nil {
		return nil, err
	}
	defer cancel()
	return c.data.SynthesizePrompt(callContext, &agentv1.SynthesizePromptRequest{
		Context: requestContext, Text: text, VoiceId: voiceID, Emotion: "gentle",
	})
}
