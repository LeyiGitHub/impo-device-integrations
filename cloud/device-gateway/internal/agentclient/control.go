package agentclient

import (
	"context"
	"errors"

	agentv1 "device-gateway/api/gen/agent/v1"
)

func (c *Client) StartBackgroundTurn(ctx context.Context, scope Scope, request *agentv1.StartBackgroundTurnRequest, idempotencyKey string) (*agentv1.StartTurnAccepted, error) {
	if c == nil || c.control == nil || request == nil {
		return nil, errors.New("start background turn request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "start-background-turn", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.control.StartBackgroundTurn(callContext, request)
}

func (c *Client) CancelRun(ctx context.Context, scope Scope, request *agentv1.CancelRunRequest, idempotencyKey string) (*agentv1.RunMutationResponse, error) {
	if c == nil || c.control == nil || request == nil {
		return nil, errors.New("cancel run request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "cancel-run", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.control.CancelRun(callContext, request)
}

func (c *Client) PauseRun(ctx context.Context, scope Scope, request *agentv1.PauseRunRequest, idempotencyKey string) (*agentv1.RunMutationResponse, error) {
	if c == nil || c.control == nil || request == nil {
		return nil, errors.New("pause run request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "pause-run", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.control.PauseRun(callContext, request)
}

func (c *Client) ResumeRun(ctx context.Context, scope Scope, request *agentv1.ResumeRunRequest, idempotencyKey string) (*agentv1.RunMutationResponse, error) {
	if c == nil || c.control == nil || request == nil {
		return nil, errors.New("resume run request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "resume-run", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.control.ResumeRun(callContext, request)
}

func (c *Client) SubmitExternalResult(ctx context.Context, scope Scope, request *agentv1.SubmitExternalResultRequest, idempotencyKey string) (*agentv1.Ack, error) {
	if c == nil || c.control == nil || request == nil {
		return nil, errors.New("external result request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "submit-external-result", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.control.SubmitExternalResult(callContext, request)
}

func (c *Client) ReportInteractiveTaskEvent(ctx context.Context, scope Scope, request *agentv1.ReportInteractiveTaskEventRequest, idempotencyKey string) (*agentv1.Ack, error) {
	if c == nil || c.control == nil || request == nil {
		return nil, errors.New("interactive task event request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "report-interactive-task-event", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.control.ReportInteractiveTaskEvent(callContext, request)
}

func (c *Client) ListRunActions(ctx context.Context, scope Scope, request *agentv1.ListRunActionsRequest, idempotencyKey string) (*agentv1.ListRunActionsResponse, error) {
	if c == nil || c.control == nil || request == nil {
		return nil, errors.New("list run actions request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "list-run-actions", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.control.ListRunActions(callContext, request)
}

func (c *Client) ListRunOutputs(ctx context.Context, scope Scope, request *agentv1.ListRunOutputsRequest, idempotencyKey string) (*agentv1.ListRunOutputsResponse, error) {
	if c == nil || c.control == nil || request == nil {
		return nil, errors.New("list run outputs request is incomplete")
	}
	callContext, wireContext, cancel, err := c.unaryRequest(ctx, scope, "list-run-outputs", idempotencyKey)
	if err != nil {
		return nil, err
	}
	defer cancel()
	request.Context = wireContext
	return c.control.ListRunOutputs(callContext, request)
}
