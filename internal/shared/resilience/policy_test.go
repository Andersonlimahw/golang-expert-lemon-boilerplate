package resilience

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return ctx.Err()
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *fakeClock) Sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

func testConfig() Config {
	return Config{
		MaxAttempts: 3, WaitDuration: 100 * time.Millisecond, BackoffMultiplier: 2, RandomizationFactor: 0.5,
		SlidingWindowSize: 4, MinimumCalls: 4, FailureRateThreshold: 50, OpenDuration: 20 * time.Second,
		HalfOpenCalls: 2, MaxConcurrentCalls: 2, Timeout: time.Second,
	}
}

func fixedRandom(v float64) func() float64 { return func() float64 { return v } }

func TestRetryableClassification(t *testing.T) {
	opErr := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"time limiter timeout", fmt.Errorf("%w after 1s", ErrTimeout), true},
		{"408", &StatusError{Code: 408}, true},
		{"429", &StatusError{Code: 429}, true},
		{"500", &StatusError{Code: 500}, true},
		{"503 wrapped", fmt.Errorf("fraud: %w", &StatusError{Code: 503}), true},
		{"400", &StatusError{Code: 400}, false},
		{"404", &StatusError{Code: 404}, false},
		{"409", &StatusError{Code: 409}, false},
		{"422 decline", &StatusError{Code: 422}, false},
		{"marked transient", Transient(io.EOF), true},
		{"net op error", opErr, true},
		{"unexpected EOF", io.ErrUnexpectedEOF, true},
		{"connection reset", fmt.Errorf("read: %w", syscall.ECONNRESET), true},
		{"circuit open", ErrCircuitOpen, false},
		{"bulkhead full", ErrBulkheadFull, false},
		{"caller cancelled", context.Canceled, false},
		{"caller deadline", context.DeadlineExceeded, false},
		{"unclassified", errors.New("boom"), false},
	}
	for _, tc := range cases {
		if got := Retryable(tc.err); got != tc.want {
			t.Errorf("Retryable(%s) = %t, want %t", tc.name, got, tc.want)
		}
		if got := IsBreakerFailure(tc.err); got != tc.want {
			t.Errorf("IsBreakerFailure(%s) = %t, want %t", tc.name, got, tc.want)
		}
	}
	if Transient(nil) != nil {
		t.Error("Transient(nil) must be nil")
	}
}

func TestRetryExponentialRandomizedBackoff(t *testing.T) {
	cfg := testConfig()
	cfg.MaxAttempts = 4
	cases := map[float64][]time.Duration{
		0:    {50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond},
		0.5:  {100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond},
		0.75: {125 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond},
	}
	for random, want := range cases {
		clock := newFakeClock()
		calls := 0
		_, err := withRetry(context.Background(), cfg, clock, fixedRandom(random), func(context.Context) (int, error) {
			calls++
			return 0, &StatusError{Code: 503}
		})
		var status *StatusError
		if !errors.As(err, &status) || status.Code != 503 {
			t.Fatalf("random %v: err = %v, want the last 503", random, err)
		}
		if calls != 4 {
			t.Fatalf("random %v: calls = %d, want 4", random, calls)
		}
		if got := clock.Sleeps(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("random %v: waits = %v, want %v", random, got, want)
		}
	}
}

func TestRetryStopsOnNonRetryableAndOnSuccess(t *testing.T) {
	clock := newFakeClock()
	calls := 0
	_, err := withRetry(context.Background(), testConfig(), clock, fixedRandom(0.5), func(context.Context) (int, error) {
		calls++
		return 0, &StatusError{Code: 422}
	})
	if calls != 1 || err == nil {
		t.Fatalf("422: calls = %d err = %v, want one attempt and the error", calls, err)
	}

	calls = 0
	got, err := withRetry(context.Background(), testConfig(), clock, fixedRandom(0.5), func(context.Context) (int, error) {
		calls++
		if calls == 1 {
			return 0, Transient(io.ErrUnexpectedEOF)
		}
		return 42, nil
	})
	if err != nil || got != 42 || calls != 2 {
		t.Fatalf("transient then success: (%d, %v) after %d calls", got, err, calls)
	}
}

func TestRetryStopsWhenCallerCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	_, err := withRetry(ctx, testConfig(), newFakeClock(), fixedRandom(0.5), func(context.Context) (int, error) {
		calls++
		cancel()
		return 0, &StatusError{Code: 503}
	})
	if calls != 1 || err == nil {
		t.Fatalf("calls = %d err = %v, want one attempt", calls, err)
	}
}

func TestTimeLimiter(t *testing.T) {
	t.Run("returns at the deadline even if the call ignores its context", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		start := time.Now()
		_, err := timeLimit(context.Background(), 50*time.Millisecond, func(context.Context) (int, error) {
			<-release
			return 1, nil
		})
		if !errors.Is(err, ErrTimeout) {
			t.Fatalf("err = %v, want ErrTimeout", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("returned after %s, want about 50ms", elapsed)
		}
	})
	t.Run("cancels the call context", func(t *testing.T) {
		_, err := timeLimit(context.Background(), 20*time.Millisecond, func(ctx context.Context) (int, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		})
		if !errors.Is(err, ErrTimeout) || !Retryable(err) || !IsBreakerFailure(err) {
			t.Fatalf("err = %v, want a retryable breaker-failure timeout", err)
		}
	})
	t.Run("caller cancellation is not a timeout", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := timeLimit(ctx, time.Second, func(ctx context.Context) (int, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		})
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrTimeout) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
	t.Run("fast call returns its value", func(t *testing.T) {
		got, err := timeLimit(context.Background(), time.Second, func(context.Context) (int, error) { return 7, nil })
		if err != nil || got != 7 {
			t.Fatalf("(%d, %v), want (7, nil)", got, err)
		}
	})
	t.Run("panic becomes an error", func(t *testing.T) {
		_, err := timeLimit(context.Background(), time.Second, func(context.Context) (int, error) { panic("boom") })
		if err == nil || Retryable(err) {
			t.Fatalf("err = %v, want a non-retryable error", err)
		}
	})
}

func TestBulkheadFailsFastWhenFull(t *testing.T) {
	permits := make(chan struct{}, 2)
	release := make(chan struct{})
	var started sync.WaitGroup
	var finished sync.WaitGroup
	for range 2 {
		started.Add(1)
		finished.Add(1)
		go func() {
			defer finished.Done()
			_, _ = withBulkhead(context.Background(), permits, func(context.Context) (int, error) {
				started.Done()
				<-release
				return 0, nil
			})
		}()
	}
	started.Wait()

	called := false
	_, err := withBulkhead(context.Background(), permits, func(context.Context) (int, error) {
		called = true
		return 0, nil
	})
	if !errors.Is(err, ErrBulkheadFull) || called {
		t.Fatalf("err = %v called = %t, want ErrBulkheadFull without calling", err, called)
	}

	close(release)
	finished.Wait()
	if _, err := withBulkhead(context.Background(), permits, func(context.Context) (int, error) { return 0, nil }); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestCircuitBreakerTransitions(t *testing.T) {
	clock := newFakeClock()
	cfg := testConfig()
	b := newCircuitBreaker(cfg, clock)
	call := func(err error) error {
		epoch, acquireErr := b.acquire()
		if acquireErr != nil {
			return acquireErr
		}
		b.record(epoch, err)
		return nil
	}
	fail := &StatusError{Code: 503}

	// Below the minimum number of calls the circuit stays closed.
	for _, err := range []error{fail, fail, fail} {
		_ = call(err)
	}
	if b.State() != StateClosed {
		t.Fatalf("state after 3 failures = %s, want CLOSED (minimum 4)", b.State())
	}
	_ = call(nil) // 3 of 4 = 75% -> open
	if b.State() != StateOpen {
		t.Fatalf("state = %s, want OPEN", b.State())
	}
	if err := call(nil); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("open circuit call = %v, want ErrCircuitOpen", err)
	}

	clock.Advance(cfg.OpenDuration - time.Nanosecond)
	if b.State() != StateOpen {
		t.Fatalf("state before open duration = %s, want OPEN", b.State())
	}
	clock.Advance(time.Nanosecond)
	if b.State() != StateHalfOpen {
		t.Fatalf("state after open duration = %s, want HALF_OPEN", b.State())
	}

	// Half-open permits exactly HalfOpenCalls calls.
	e1, err1 := b.acquire()
	e2, err2 := b.acquire()
	if err1 != nil || err2 != nil {
		t.Fatalf("half-open permits: %v %v", err1, err2)
	}
	if _, err := b.acquire(); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("third half-open call = %v, want ErrCircuitOpen", err)
	}
	b.record(e1, nil)
	b.record(e2, fail) // 50% >= threshold -> open again
	if b.State() != StateOpen {
		t.Fatalf("half-open at 50%% failures = %s, want OPEN", b.State())
	}

	clock.Advance(cfg.OpenDuration)
	e1, _ = b.acquire()
	e2, _ = b.acquire()
	b.record(e1, nil)
	b.record(e2, nil)
	if b.State() != StateClosed {
		t.Fatalf("half-open all successes = %s, want CLOSED", b.State())
	}
	// The closed window restarts empty: three failures stay below the minimum.
	for range 3 {
		_ = call(fail)
	}
	if b.State() != StateClosed {
		t.Fatalf("window was not reset after closing: %s", b.State())
	}
}

func TestCircuitBreakerSlidingWindowEvictsOldOutcomes(t *testing.T) {
	b := newCircuitBreaker(testConfig(), newFakeClock())
	record := func(err error) {
		epoch, _ := b.acquire()
		b.record(epoch, err)
	}
	fail := Transient(io.EOF)
	record(fail)
	for range 4 {
		record(nil) // evicts the old failure
	}
	record(fail) // window: nil nil nil fail = 25%
	if b.State() != StateClosed {
		t.Fatalf("state = %s, want CLOSED at 25%%", b.State())
	}
	record(fail) // nil nil fail fail = 50%
	if b.State() != StateOpen {
		t.Fatalf("state = %s, want OPEN at 50%%", b.State())
	}
}

func TestCircuitBreakerIgnoresClientErrorsAndBulkhead(t *testing.T) {
	clock := newFakeClock()
	b := newCircuitBreaker(testConfig(), clock)
	for range 10 {
		epoch, _ := b.acquire()
		b.record(epoch, &StatusError{Code: 400})
		epoch, _ = b.acquire()
		b.record(epoch, ErrBulkheadFull)
		epoch, _ = b.acquire()
		b.record(epoch, context.Canceled)
	}
	if b.State() != StateClosed {
		t.Fatalf("state = %s, want CLOSED: 4xx, bulkhead and cancellations are not failures", b.State())
	}

	// An ignored outcome in half-open returns its permit.
	for range 4 {
		epoch, _ := b.acquire()
		b.record(epoch, ErrTimeout)
	}
	clock.Advance(testConfig().OpenDuration)
	epoch, _ := b.acquire()
	b.record(epoch, ErrBulkheadFull)
	if _, err := b.acquire(); err != nil {
		t.Fatalf("permit was not returned: %v", err)
	}
	if _, err := b.acquire(); err != nil {
		t.Fatalf("second permit: %v", err)
	}
}

func TestExecuteOrderRetryWrapsBreaker(t *testing.T) {
	clock := newFakeClock()
	cfg := testConfig()
	cfg.MaxAttempts, cfg.SlidingWindowSize, cfg.MinimumCalls, cfg.FailureRateThreshold = 2, 4, 4, 100
	p, err := New(cfg, WithClock(clock), WithRandom(fixedRandom(0.5)))
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	failing := func(context.Context) (int, error) {
		calls.Add(1)
		return 0, &StatusError{Code: 500}
	}
	// Each attempt is one breaker call: two logical calls x two attempts
	// fill the window of four and open the circuit.
	for range 2 {
		if _, err := Execute(context.Background(), p, failing); err == nil {
			t.Fatal("want error")
		}
	}
	if calls.Load() != 4 || p.State() != StateOpen {
		t.Fatalf("calls = %d state = %s, want 4 and OPEN", calls.Load(), p.State())
	}
	sleepsBefore := len(clock.Sleeps())
	if _, err := Execute(context.Background(), p, failing); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("err = %v, want ErrCircuitOpen", err)
	}
	if calls.Load() != 4 || len(clock.Sleeps()) != sleepsBefore {
		t.Fatal("an open circuit must not call the provider nor be retried")
	}
}

func TestExecuteOrderBreakerWrapsBulkheadWrapsTimeLimiter(t *testing.T) {
	cfg := testConfig()
	cfg.MaxAttempts, cfg.MaxConcurrentCalls, cfg.SlidingWindowSize, cfg.MinimumCalls = 1, 1, 3, 3
	cfg.FailureRateThreshold = 60
	cfg.Timeout = 50 * time.Millisecond
	p, err := New(cfg, WithClock(newFakeClock()), WithRandom(fixedRandom(0.5)))
	if err != nil {
		t.Fatal(err)
	}

	// Occupy the only permit with a call that respects its deadline late.
	holding := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := Execute(context.Background(), p, func(context.Context) (int, error) {
			close(holding)
			<-release
			return 0, nil
		})
		done <- err
	}()
	<-holding

	// While the permit is held: bulkhead rejects without the breaker
	// recording failures and without retrying.
	for range 5 {
		if _, err := Execute(context.Background(), p, func(context.Context) (int, error) {
			t.Error("must not be called")
			return 0, nil
		}); !errors.Is(err, ErrBulkheadFull) {
			t.Fatalf("err = %v, want ErrBulkheadFull", err)
		}
	}
	if p.State() != StateClosed {
		t.Fatalf("state = %s: bulkhead rejections must not open the circuit", p.State())
	}

	// The time limiter is inside the bulkhead: the permit is released at the
	// timeout even though the stuck call has not returned.
	if err := <-done; !errors.Is(err, ErrTimeout) {
		t.Fatalf("held call err = %v, want ErrTimeout", err)
	}
	if got, err := Execute(context.Background(), p, func(context.Context) (int, error) { return 9, nil }); err != nil || got != 9 {
		t.Fatalf("after timeout: (%d, %v), want the permit to be free", got, err)
	}
	close(release)

	// Timeouts are breaker failures: window timeout, success, timeout = 66%.
	_, _ = Execute(context.Background(), p, func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	})
	if p.State() != StateOpen {
		t.Fatalf("state = %s, want OPEN after timeout failures", p.State())
	}
}
