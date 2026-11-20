package agentbridge

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	defaultOpenAttempts            = 3
	defaultCircuitBreakerThreshold = 3
	defaultCircuitBreakerCooldown  = 5 * time.Second
)

// ErrCircuitOpen means Agent Runtime is in a short fail-fast period after
// repeated connection failures. The next robot session is not held up by a
// dependency that is already known to be unavailable.
var ErrCircuitOpen = errors.New("agent runtime circuit breaker is open")

// MetricsSnapshot exposes dependency health without coupling the bridge to a
// particular metrics SDK. Counters are process-wide for the shared Client.
type MetricsSnapshot struct {
	OpenAttempts          int64
	OpenSuccesses         int64
	OpenFailures          int64
	OpenRetries           int64
	CircuitOpenRejections int64
	StreamFailures        int64
	CommandFailures       int64
	CircuitOpen           bool
}

// MetricsProvider is optional so tests and alternate Runtime implementations
// do not need to implement observability just to satisfy Runtime.
type MetricsProvider interface {
	Metrics() MetricsSnapshot
}

type runtimeMetrics struct {
	openAttempts          atomic.Int64
	openSuccesses         atomic.Int64
	openFailures          atomic.Int64
	openRetries           atomic.Int64
	circuitOpenRejections atomic.Int64
	streamFailures        atomic.Int64
	commandFailures       atomic.Int64
}

type circuitBreaker struct {
	mu        sync.Mutex
	failures  int
	openUntil time.Time
	threshold int
	cooldown  time.Duration
}

func newCircuitBreaker(threshold int, cooldown time.Duration) circuitBreaker {
	return circuitBreaker{threshold: threshold, cooldown: cooldown}
}

func (b *circuitBreaker) allow(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.openUntil.IsZero() || !now.Before(b.openUntil) {
		if !b.openUntil.IsZero() {
			b.openUntil = time.Time{}
			b.failures = 0
		}
		return true
	}
	return false
}

func (b *circuitBreaker) success() {
	b.mu.Lock()
	b.failures = 0
	b.openUntil = time.Time{}
	b.mu.Unlock()
}

func (b *circuitBreaker) failure(now time.Time) {
	b.mu.Lock()
	b.failures++
	if b.failures >= b.threshold {
		b.openUntil = now.Add(b.cooldown)
	}
	b.mu.Unlock()
}

func (b *circuitBreaker) open(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.openUntil.IsZero() && now.Before(b.openUntil)
}

func normalizeResilience(config Config) Config {
	if config.OpenAttempts <= 0 {
		config.OpenAttempts = defaultOpenAttempts
	}
	if config.CircuitBreakerThreshold <= 0 {
		config.CircuitBreakerThreshold = defaultCircuitBreakerThreshold
	}
	if config.CircuitBreakerCooldown <= 0 {
		config.CircuitBreakerCooldown = defaultCircuitBreakerCooldown
	}
	return config
}

func retryDelay(attempt int) time.Duration {
	// A short bounded delay avoids synchronized reconnect storms while keeping
	// a robot's initial turn responsive. The gRPC ClientConn itself continues
	// its own transport-level reconnect attempts in the background.
	if attempt <= 1 {
		return 50 * time.Millisecond
	}
	return 100 * time.Millisecond
}

func retryableOpenError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded:
		return true
	default:
		return false
	}
}

func waitForRetry(ctx context.Context, delay time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
