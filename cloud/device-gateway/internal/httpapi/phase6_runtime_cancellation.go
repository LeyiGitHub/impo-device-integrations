package httpapi

import (
	"context"
	"sync"
)

type phase6RuntimeCancelKey struct {
	runID      string
	generation uint64
}

type phase6RuntimeCancelCall struct {
	done chan struct{}
	err  error
}

// Only remote evidence may settle a Runtime execution. Local turn completion,
// playback cancellation and synthetic ledger terminals are not such evidence.
// Keep recent confirmations bounded; never evict an in-flight cancellation.
type phase6RuntimeCancellationState struct {
	mu        sync.Mutex
	inflight  map[phase6RuntimeCancelKey]*phase6RuntimeCancelCall
	confirmed map[phase6RuntimeCancelKey]bool
	order     []phase6RuntimeCancelKey
}

func (s *phase6RuntimeCancellationState) confirm(key phase6RuntimeCancelKey) {
	if key.runID == "" || key.generation == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirmLocked(key)
}

func (s *phase6RuntimeCancellationState) confirmLocked(key phase6RuntimeCancelKey) {
	if s.confirmed[key] {
		return
	}
	if s.confirmed == nil {
		s.confirmed = make(map[phase6RuntimeCancelKey]bool)
	}
	s.confirmed[key] = true
	s.order = append(s.order, key)
	const retainedTerminals = 128
	if len(s.order) > retainedTerminals {
		delete(s.confirmed, s.order[0])
		s.order = s.order[1:]
	}
}

func (s *phase6RuntimeCancellationState) cancel(ctx context.Context, key phase6RuntimeCancelKey, send func() error) error {
	s.mu.Lock()
	if s.confirmed[key] {
		s.mu.Unlock()
		return nil
	}
	if call := s.inflight[key]; call != nil {
		s.mu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.inflight == nil {
		s.inflight = make(map[phase6RuntimeCancelKey]*phase6RuntimeCancelCall)
	}
	call := &phase6RuntimeCancelCall{done: make(chan struct{})}
	s.inflight[key] = call
	s.mu.Unlock()

	err := send()
	s.mu.Lock()
	if err == nil {
		s.confirmLocked(key)
	}
	call.err = err
	delete(s.inflight, key)
	close(call.done)
	s.mu.Unlock()
	return err
}
