package resilience

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"
)

// Clock supplies time to the circuit breaker (open duration) and the retry
// backoff. Tests inject a fake; production uses SystemClock.
type Clock interface {
	Now() time.Time
	// Sleep waits for d or until ctx is done, returning ctx.Err() then.
	Sleep(ctx context.Context, d time.Duration) error
}

// SystemClock is the wall clock.
type SystemClock struct{}

// Now returns the current time.
func (SystemClock) Now() time.Time { return time.Now() }

// Sleep waits for d or until ctx is done.
func (SystemClock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Policy is one provider's decorator chain. It is safe for concurrent use;
// share one Policy per provider so the breaker and bulkhead see every call.
type Policy struct {
	cfg     Config
	clock   Clock
	random  func() float64
	breaker *circuitBreaker
	permits chan struct{}
}

// Option customizes a Policy.
type Option func(*Policy)

// WithClock injects the clock used by the breaker and the retry backoff.
func WithClock(clock Clock) Option { return func(p *Policy) { p.clock = clock } }

// WithRandom injects the source of the backoff randomization. It must return
// values in [0, 1) and be safe for concurrent use.
func WithRandom(random func() float64) Option { return func(p *Policy) { p.random = random } }

// New validates cfg and builds a Policy.
func New(cfg Config, opts ...Option) (*Policy, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	p := &Policy{cfg: cfg, clock: SystemClock{}, random: rand.Float64}
	for _, opt := range opts {
		opt(p)
	}
	if p.clock == nil || p.random == nil {
		return nil, errors.New("resilience: clock and random source are required")
	}
	p.breaker = newCircuitBreaker(cfg, p.clock)
	p.permits = make(chan struct{}, cfg.MaxConcurrentCalls)
	return p, nil
}

// Config returns the policy settings.
func (p *Policy) Config() Config { return p.cfg }

// State returns the circuit breaker state.
func (p *Policy) State() State { return p.breaker.State() }

// Execute runs call through Retry(CircuitBreaker(Bulkhead(TimeLimiter(call)))).
// Each retry attempt is one breaker call, one bulkhead permit and one
// time-limited invocation. call must honor ctx cancellation.
func Execute[T any](ctx context.Context, p *Policy, call func(ctx context.Context) (T, error)) (T, error) {
	limited := func(ctx context.Context) (T, error) { return timeLimit(ctx, p.cfg.Timeout, call) }
	bulkheaded := func(ctx context.Context) (T, error) { return withBulkhead(ctx, p.permits, limited) }
	guarded := func(ctx context.Context) (T, error) { return withBreaker(ctx, p.breaker, bulkheaded) }
	return withRetry(ctx, p.cfg, p.clock, p.random, guarded)
}

// withRetry retries Retryable errors up to cfg.MaxAttempts with exponential,
// randomized backoff. The last error is returned unchanged.
func withRetry[T any](
	ctx context.Context, cfg Config, clock Clock, random func() float64, next func(context.Context) (T, error),
) (T, error) {
	interval := float64(cfg.WaitDuration)
	for attempt := 1; ; attempt++ {
		value, err := next(ctx)
		if err == nil || attempt >= cfg.MaxAttempts || !Retryable(err) || ctx.Err() != nil {
			return value, err
		}
		if sleepErr := clock.Sleep(ctx, backoff(interval, cfg.RandomizationFactor, random())); sleepErr != nil {
			var zero T
			return zero, errors.Join(err, sleepErr)
		}
		interval *= cfg.BackoffMultiplier
	}
}

// backoff returns a wait uniform in [interval*(1-factor), interval*(1+factor)].
func backoff(interval, factor, random float64) time.Duration {
	delta := interval * factor
	return time.Duration(interval - delta + random*2*delta)
}

// withBreaker asks the breaker for permission and records the outcome.
func withBreaker[T any](ctx context.Context, breaker *circuitBreaker, next func(context.Context) (T, error)) (T, error) {
	epoch, err := breaker.acquire()
	if err != nil {
		var zero T
		return zero, err
	}
	value, err := next(ctx)
	breaker.record(epoch, err)
	return value, err
}

// withBulkhead takes a permit without waiting or fails with ErrBulkheadFull.
func withBulkhead[T any](ctx context.Context, permits chan struct{}, next func(context.Context) (T, error)) (T, error) {
	select {
	case permits <- struct{}{}:
	default:
		var zero T
		return zero, ErrBulkheadFull
	}
	defer func() { <-permits }()
	return next(ctx)
}

// timeLimit runs next with a per-call deadline and returns at the deadline
// even if next has not returned yet; next's context is cancelled then. Its
// own deadline is reported as ErrTimeout, the caller's as the context error.
func timeLimit[T any](ctx context.Context, timeout time.Duration, next func(context.Context) (T, error)) (T, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				done <- result{err: fmt.Errorf("resilience: call panicked: %v", recovered)}
			}
		}()
		value, err := next(callCtx)
		done <- result{value: value, err: err}
	}()

	timedOut := func() error { return fmt.Errorf("%w after %s", ErrTimeout, timeout) }
	var zero T
	select {
	case r := <-done:
		if r.err != nil && ctx.Err() == nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			return zero, timedOut()
		}
		return r.value, r.err
	case <-callCtx.Done():
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		return zero, timedOut()
	}
}
