package resilience

import (
	"sync"
	"time"
)

// State is a circuit breaker state.
type State int

// Circuit breaker states.
const (
	StateClosed State = iota + 1
	StateOpen
	StateHalfOpen
)

func (s State) String() string {
	switch s {
	case StateClosed:
		return "CLOSED"
	case StateOpen:
		return "OPEN"
	case StateHalfOpen:
		return "HALF_OPEN"
	default:
		return "UNKNOWN"
	}
}

// circuitBreaker is a count-based sliding-window breaker. Closed: the last
// SlidingWindowSize outcomes are kept; once at least MinimumCalls are
// recorded and the failure rate reaches FailureRateThreshold the circuit
// opens. Open: calls fail with ErrCircuitOpen until OpenDuration elapses,
// then the circuit is half-open. Half-open: HalfOpenCalls calls are permitted;
// when all of them are recorded the circuit closes (rate below threshold) or
// opens again. Ignored outcomes return their half-open permit.
type circuitBreaker struct {
	cfg   Config
	clock Clock

	mu       sync.Mutex
	state    State
	epoch    uint64 // incremented on every transition; stale outcomes are dropped
	openedAt time.Time

	window   []bool // true = failure
	next     int
	recorded int
	failures int

	halfOpenGranted  int
	halfOpenRecorded int
	halfOpenFailures int
}

func newCircuitBreaker(cfg Config, clock Clock) *circuitBreaker {
	return &circuitBreaker{
		cfg:    cfg,
		clock:  clock,
		state:  StateClosed,
		window: make([]bool, cfg.SlidingWindowSize),
	}
}

// State returns the current state, moving an expired open circuit to
// half-open (the Java instance enables the automatic transition).
func (b *circuitBreaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireOpen()
	return b.state
}

// acquire grants permission for one call and returns the epoch to pass to
// record.
func (b *circuitBreaker) acquire() (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireOpen()
	switch b.state {
	case StateClosed:
		return b.epoch, nil
	case StateHalfOpen:
		if b.halfOpenGranted < b.cfg.HalfOpenCalls {
			b.halfOpenGranted++
			return b.epoch, nil
		}
	}
	return 0, ErrCircuitOpen
}

// record stores the outcome of a permitted call.
func (b *circuitBreaker) record(epoch uint64, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if epoch != b.epoch {
		return
	}
	if ignoredByBreaker(err) {
		if b.state == StateHalfOpen && b.halfOpenGranted > 0 {
			b.halfOpenGranted--
		}
		return
	}
	failure := IsBreakerFailure(err)
	switch b.state {
	case StateClosed:
		b.recordClosed(failure)
	case StateHalfOpen:
		b.halfOpenRecorded++
		if failure {
			b.halfOpenFailures++
		}
		if b.halfOpenRecorded >= b.cfg.HalfOpenCalls {
			if rate(b.halfOpenFailures, b.halfOpenRecorded) >= b.cfg.FailureRateThreshold {
				b.transition(StateOpen)
			} else {
				b.transition(StateClosed)
			}
		}
	}
}

func (b *circuitBreaker) recordClosed(failure bool) {
	if b.recorded == len(b.window) {
		if b.window[b.next] {
			b.failures--
		}
	} else {
		b.recorded++
	}
	b.window[b.next] = failure
	if failure {
		b.failures++
	}
	b.next = (b.next + 1) % len(b.window)
	if b.recorded >= b.cfg.MinimumCalls && rate(b.failures, b.recorded) >= b.cfg.FailureRateThreshold {
		b.transition(StateOpen)
	}
}

func (b *circuitBreaker) expireOpen() {
	if b.state == StateOpen && !b.clock.Now().Before(b.openedAt.Add(b.cfg.OpenDuration)) {
		b.transition(StateHalfOpen)
	}
}

func (b *circuitBreaker) transition(to State) {
	b.state = to
	b.epoch++
	b.halfOpenGranted, b.halfOpenRecorded, b.halfOpenFailures = 0, 0, 0
	if to == StateOpen {
		b.openedAt = b.clock.Now()
	}
	if to == StateClosed {
		clear(b.window)
		b.next, b.recorded, b.failures = 0, 0, 0
	}
}

func rate(failures, total int) float64 {
	if total == 0 {
		return 0
	}
	return float64(failures) * 100 / float64(total)
}
