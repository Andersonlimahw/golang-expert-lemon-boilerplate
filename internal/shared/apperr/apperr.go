// Package apperr defines the transport-neutral error vocabulary shared by the
// business modules. Adapters map these kinds to RFC 7807 responses.
package apperr

// Kind classifies an error so the web adapter can pick a stable HTTP status
// without inspecting messages.
type Kind int

const (
	KindInternal Kind = iota
	KindValidation
	KindUnauthorized
	KindForbidden
	KindNotFound
	KindConflict
	KindRateLimit
	KindUnavailable
)

// Error is a classified application error. InvalidParams mirrors the
// reference field-error map; it is empty for errors without field details.
type Error struct {
	Kind           Kind
	Detail         string
	InvalidParams  map[string][]string
	RetryAfterSecs int
	// Cause stays server-side; the web adapter never serializes it.
	Cause error
}

func (e *Error) Error() string { return e.Detail }

func (e *Error) Unwrap() error { return e.Cause }

// Validation rejects a request that is syntactically valid JSON but violates
// a business rule.
func Validation(detail string) *Error {
	return &Error{Kind: KindValidation, Detail: detail}
}

// FieldValidation rejects a request with per-field messages.
func FieldValidation(detail string, params map[string][]string) *Error {
	return &Error{Kind: KindValidation, Detail: detail, InvalidParams: params}
}

// Unauthorized hides whether the presented credentials exist.
func Unauthorized(detail string) *Error {
	return &Error{Kind: KindUnauthorized, Detail: detail}
}

// Forbidden rejects an authenticated caller without the required authority.
func Forbidden(detail string) *Error {
	return &Error{Kind: KindForbidden, Detail: detail}
}

// NotFound reports a missing resource without leaking another owner's data.
func NotFound(detail string) *Error {
	return &Error{Kind: KindNotFound, Detail: detail}
}

// Conflict reports a uniqueness or idempotency clash.
func Conflict(detail string) *Error {
	return &Error{Kind: KindConflict, Detail: detail}
}

// RateLimit reports an exhausted quota and the seconds to wait.
func RateLimit(detail string, retryAfterSecs int) *Error {
	return &Error{Kind: KindRateLimit, Detail: detail, RetryAfterSecs: retryAfterSecs}
}

// Unavailable reports a transient dependency failure the caller may retry.
func Unavailable(detail string) *Error {
	return &Error{Kind: KindUnavailable, Detail: detail}
}

// Wrapf keeps the original error for logs while classifying the response.
// The client sees detail, never the wrapped cause.
func Wrapf(kind Kind, cause error, detail string) *Error {
	return &Error{Kind: kind, Detail: detail, Cause: cause}
}
