package voicecoord

import (
	"context"
	"sync"
	"time"
)

type EffectRunner interface {
	Run(context.Context, Effect, func(Event))
}

type RunnerFunc func(context.Context, Effect, func(Event))

func (f RunnerFunc) Run(ctx context.Context, effect Effect, post func(Event)) {
	f(ctx, effect, post)
}

// DeadlineRunner is the default bounded-wait implementation. Expiry affects
// only the correlated Turn/Response/Output; it never tears down the Session or
// a healthy Control link.
type DeadlineRunner struct{}

func (DeadlineRunner) Run(ctx context.Context, effect Effect, post func(Event)) {
	if effect.Kind != EffectScheduleDeadline || effect.DeadlineID == "" || effect.DeadlineAt.IsZero() {
		return
	}
	timer := time.NewTimer(time.Until(effect.DeadlineAt))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
		post(Event{Kind: EventDeadlineExpired, DeadlineID: effect.DeadlineID})
	}
}

type request struct {
	event Event
	reply chan Reduction
}

// Coordinator is a single-writer actor. All callers, timers and transport
// callbacks enter through Dispatch, so unrelated goroutines cannot partially
// update a session projection.
type Coordinator struct {
	ctx          context.Context
	cancel       context.CancelFunc
	controlInbox chan request
	dataInbox    chan request
	done         chan struct{}
	runner       EffectRunner
	once         sync.Once
}

func New(parent context.Context, runner EffectRunner) *Coordinator {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	c := &Coordinator{
		ctx: ctx, cancel: cancel,
		// Output progress is intentionally isolated from lifecycle/deadline work.
		// A congested PCM producer can apply backpressure to itself, but cannot
		// prevent interrupt, generation, link, or deadline events from entering.
		controlInbox: make(chan request, 64),
		dataInbox:    make(chan request, 128),
		done:         make(chan struct{}), runner: runner,
	}
	go c.loop()
	return c
}

func (c *Coordinator) Dispatch(event Event) Reduction {
	if c == nil {
		return Reduction{}
	}
	reply := make(chan Reduction, 1)
	inbox := c.controlInbox
	if event.Kind == EventOutputChunkSent {
		inbox = c.dataInbox
	}
	select {
	case inbox <- request{event: event, reply: reply}:
	case <-c.done:
		return Reduction{}
	}
	select {
	case result := <-reply:
		return result
	case <-c.done:
		return Reduction{}
	}
}

func (c *Coordinator) Snapshot() Snapshot {
	return c.Dispatch(Event{}).State
}

func (c *Coordinator) Close() {
	if c == nil {
		return
	}
	c.once.Do(c.cancel)
	<-c.done
}

func (c *Coordinator) loop() {
	defer close(c.done)
	state := Snapshot{}
	for {
		// Prefer control work whenever it is already queued. The nested select
		// does not starve data: it falls through to the blocking select once the
		// current control burst drains.
		var req request
		select {
		case <-c.ctx.Done():
			return
		case req = <-c.controlInbox:
		default:
			select {
			case <-c.ctx.Done():
				return
			case req = <-c.controlInbox:
			case req = <-c.dataInbox:
			}
		}
		if req.event.Kind == 0 {
			req.reply <- Reduction{State: state, Accepted: true}
			continue
		}
		result := Reduce(state, req.event)
		if result.Accepted {
			state = result.State
		}
		req.reply <- result
		if c.runner != nil {
			for _, effect := range result.Effects {
				effect := effect
				go c.runner.Run(c.ctx, effect, func(event Event) {
					c.Dispatch(event)
				})
			}
		}
	}
}
