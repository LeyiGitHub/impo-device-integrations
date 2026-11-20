package agentclient

import (
	"context"
	"errors"

	agentv1 "device-gateway/api/gen/agent/v1"
)

func (c *Client) GetMessage(ctx context.Context, scope Scope, request *agentv1.GetHistoryMessageRequest, idempotencyKey string) (*agentv1.GetHistoryMessageResponse, error) {
	if c == nil || c.history == nil || request == nil {
		return nil, errors.New("get history message request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "get-message", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.history.GetMessage(callContext, request)
}

func (c *Client) ListMessages(ctx context.Context, scope Scope, request *agentv1.ListHistoryMessagesRequest, idempotencyKey string) (*agentv1.ListHistoryMessagesResponse, error) {
	if c == nil || c.history == nil || request == nil {
		return nil, errors.New("list history messages request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "list-messages", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.history.ListMessages(callContext, request)
}

func (c *Client) EditUserMessage(ctx context.Context, scope Scope, request *agentv1.EditUserMessageRequest, idempotencyKey string) (*agentv1.HistoryMessageMutationResponse, error) {
	if c == nil || c.history == nil || request == nil {
		return nil, errors.New("edit history message request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "edit-user-message", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.history.EditUserMessage(callContext, request)
}

func (c *Client) PrepareRetry(ctx context.Context, scope Scope, request *agentv1.PrepareHistoryRetryRequest, idempotencyKey string) (*agentv1.PrepareHistoryRetryResponse, error) {
	if c == nil || c.history == nil || request == nil {
		return nil, errors.New("prepare history retry request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "prepare-retry", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.history.PrepareRetry(callContext, request)
}

func (c *Client) DeleteMessage(ctx context.Context, scope Scope, request *agentv1.DeleteHistoryMessageRequest, idempotencyKey string) (*agentv1.DeleteHistoryMessageResponse, error) {
	if c == nil || c.history == nil || request == nil {
		return nil, errors.New("delete history message request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "delete-message", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.history.DeleteMessage(callContext, request)
}
