package domain

import "errors"

// Error kinds of the payments module. Every error the payments domain and
// application layers return wraps exactly one kind, so the transport layer can
// map it to a stable HTTP status with errors.Is:
//
//	ErrValidation   -> 400
//	ErrNotFound     -> 404 (also used to hide other users' payments)
//	ErrForbidden    -> 403 (role checks and reviewer-owns-payment only)
//	ErrConflict     -> 409 (idempotency mismatch/in-flight, concurrent write)
//	ErrDeclined     -> 422 (explicit fraud decline, no fraud details)
//	ErrInvalidState -> 409 (state transition not allowed, as in the reference)
//	ErrTransient    -> 503 (lost lease or other retryable failure)
var (
	ErrValidation   = errors.New("validation failed")
	ErrNotFound     = errors.New("not found")
	ErrForbidden    = errors.New("forbidden")
	ErrConflict     = errors.New("conflict")
	ErrDeclined     = errors.New("declined")
	ErrInvalidState = errors.New("invalid state")
	ErrTransient    = errors.New("transient failure")
)

// Error is a payments error with a public, client-safe message and a kind.
type Error struct {
	kind    error
	message string
	cause   error
}

// NewError returns an error of the given kind with a client-safe message.
func NewError(kind error, message string) *Error {
	return &Error{kind: kind, message: message}
}

// WrapError is NewError with an internal cause kept for errors.Is/As. The
// cause is never part of Error(), so it cannot leak to clients.
func WrapError(kind error, message string, cause error) *Error {
	return &Error{kind: kind, message: message, cause: cause}
}

// Error returns the client-safe message.
func (e *Error) Error() string { return e.message }

// Kind returns the kind sentinel.
func (e *Error) Kind() error { return e.kind }

// Unwrap exposes the kind and, when present, the internal cause.
func (e *Error) Unwrap() []error {
	if e.cause == nil {
		return []error{e.kind}
	}
	return []error{e.kind, e.cause}
}

// KindOf returns the kind of the outermost payments error in err's chain, or
// nil when err is not a payments error.
func KindOf(err error) error {
	var paymentsErr *Error
	if errors.As(err, &paymentsErr) {
		return paymentsErr.kind
	}
	return nil
}

func validationError(message string) *Error { return NewError(ErrValidation, message) }
