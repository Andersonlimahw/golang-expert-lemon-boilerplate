package resilience

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
)

// Errors produced by the decorators themselves. Callers map them to their own
// fallback (for fraud screening: hold the payment for review).
var (
	// ErrCircuitOpen means the circuit breaker short-circuited the call
	// without contacting the provider. It is never retried.
	ErrCircuitOpen = errors.New("resilience: circuit breaker is open")
	// ErrBulkheadFull means no concurrency permit was free. The call was not
	// sent; it is never retried and never recorded by the circuit breaker.
	ErrBulkheadFull = errors.New("resilience: bulkhead is full")
	// ErrTimeout means one attempt exceeded the time limiter. It is retried
	// and recorded as a circuit-breaker failure.
	ErrTimeout = errors.New("resilience: call timed out")
)

// StatusError reports an HTTP response status from a provider. Adapters
// return it for responses that are not a usable result.
type StatusError struct {
	Code int
}

func (e *StatusError) Error() string { return fmt.Sprintf("provider returned HTTP %d", e.Code) }

// Transient reports whether the status may succeed on another attempt:
// 408, 429 and every 5xx. Other 4xx responses are permanent.
func (e *StatusError) Transient() bool {
	return e.Code == 408 || e.Code == 429 || e.Code >= 500
}

// transientError marks a failure (typically I/O) as retryable.
type transientError struct{ err error }

func (e *transientError) Error() string { return e.err.Error() }
func (e *transientError) Unwrap() error { return e.err }

// Transient marks err as a transient I/O failure: it is retried and counted
// as a circuit-breaker failure. A nil err stays nil.
func Transient(err error) error {
	if err == nil {
		return nil
	}
	return &transientError{err: err}
}

// Retryable reports whether the retry decorator should try again after err:
// time-limiter timeouts, transient I/O errors and HTTP 408/429/5xx. An open
// circuit, a full bulkhead, the caller's own cancellation or deadline, other
// 4xx responses and unclassified errors are not retried.
func Retryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrTimeout) {
		return true
	}
	if errors.Is(err, ErrCircuitOpen) || errors.Is(err, ErrBulkheadFull) || callerStopped(err) {
		return false
	}
	return isFailure(err)
}

// callerStopped reports a cancellation or deadline of the caller's context.
// The time limiter converts its own deadline to ErrTimeout, so a remaining
// context error belongs to the caller.
func callerStopped(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// IsBreakerFailure reports whether err counts against the circuit breaker's
// failure rate. It uses the same classification as Retryable: provider 4xx
// responses other than 408/429 are successful calls from the breaker's point
// of view.
func IsBreakerFailure(err error) bool { return Retryable(err) }

func isFailure(err error) bool {
	var transient *transientError
	if errors.As(err, &transient) {
		return true
	}
	var status *StatusError
	if errors.As(err, &status) {
		return status.Transient()
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	return errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE)
}

// ignoredByBreaker reports errors the breaker neither records as a failure
// nor as a success: a full bulkhead (the call never reached the provider)
// and the caller's own cancellation or deadline.
func ignoredByBreaker(err error) bool {
	if errors.Is(err, ErrTimeout) {
		return false
	}
	return errors.Is(err, ErrBulkheadFull) || callerStopped(err)
}
