package phase6

import (
	"context"
	"sync"
	"sync/atomic"
)

// RuntimeDeliveryReceipt separates event reception from durable completion.
// A deferred receipt must not be acknowledged merely because work was queued.
type RuntimeDeliveryReceipt struct {
	deferred atomic.Bool
	once     sync.Once
	done     chan struct{}
	err      error
}

func NewRuntimeDeliveryReceipt() *RuntimeDeliveryReceipt {
	return &RuntimeDeliveryReceipt{done: make(chan struct{})}
}

func (r *RuntimeDeliveryReceipt) Defer() {
	if r != nil {
		r.deferred.Store(true)
	}
}

func (r *RuntimeDeliveryReceipt) Deferred() bool { return r != nil && r.deferred.Load() }

func (r *RuntimeDeliveryReceipt) Complete(err error) {
	if r != nil {
		r.once.Do(func() { r.err = err; close(r.done) })
	}
}

func (r *RuntimeDeliveryReceipt) Result(ctx context.Context, wait bool) (bool, error) {
	if !wait {
		select {
		case <-r.done:
			return true, r.err
		default:
			return false, nil
		}
	}
	select {
	case <-r.done:
		return true, r.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
