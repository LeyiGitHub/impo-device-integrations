package command

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMCPReservationAtomicallyBindsTargetSessionEpochAndArguments(t *testing.T) {
	l := NewLedger()
	params := map[string]any{"name": "ls.set_volume", "arguments": map[string]any{"value": "30"}}
	var freshCount atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, fresh, err := l.ReserveMCP("tenant", "product", "device", "session", 1, "action", "tools/call", params, time.Now())
			if err != nil {
				t.Error(err)
			}
			if fresh {
				freshCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if freshCount.Load() != 1 {
		t.Fatal("more than one sender claimed")
	}
	for _, args := range []struct {
		product, device, session string
		epoch                    uint64
		params                   map[string]any
	}{
		{"other", "device", "session", 1, params}, {"product", "other", "session", 1, params}, {"product", "device", "old-session", 1, params}, {"product", "device", "session", 2, params}, {"product", "device", "session", 1, map[string]any{"name": "ls.set_volume", "arguments": map[string]any{"value": "31"}}},
	} {
		if _, _, err := l.ReserveMCP("tenant", args.product, args.device, args.session, args.epoch, "action", "tools/call", args.params, time.Now()); !errors.Is(err, ErrIdentityConflict) {
			t.Fatal("identity collision accepted")
		}
	}
}
