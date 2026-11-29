package outbox

import (
	"math/rand/v2"
	"time"
)

// Backoff schedules the next publish attempt: Base * 2^(attempts-1) plus a
// random jitter in [0, Jitter), capped at Max.
type Backoff struct {
	Base   time.Duration
	Max    time.Duration
	Jitter time.Duration
	// Rand returns a value in [0, n). nil uses math/rand/v2.
	Rand func(n int64) int64
}

// DefaultBackoff mirrors the reference: exponential seconds with a short
// jitter, capped at five minutes.
func DefaultBackoff() Backoff {
	return Backoff{Base: time.Second, Max: 300 * time.Second, Jitter: 2 * time.Second}
}

// Delay returns the wait after the given number of failed attempts (>= 1).
func (b Backoff) Delay(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	shift := min(attempts-1, 30)
	delay := b.Base << shift
	if delay <= 0 || delay > b.Max {
		delay = b.Max
	}
	if b.Jitter > 0 {
		random := b.Rand
		if random == nil {
			random = rand.Int64N
		}
		delay += time.Duration(random(int64(b.Jitter)))
	}
	return min(delay, b.Max)
}
