// Package webhook holds the provider-neutral contract for inbound PSP
// callbacks: a verified event, the verifier interface each provider
// implements, and the registry that resolves the {provider} path segment.
// Deduplication and settlement are done by the caller in one transaction.
package webhook

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// Errors returned by verifiers and the registry. The HTTP slice maps the
// first two to 400 and ErrUnknownProvider to 404. Messages never contain the
// signature, the secret or the body.
var (
	ErrInvalidSignature = errors.New("webhook: invalid signature")
	ErrInvalidPayload   = errors.New("webhook: invalid payload")
	ErrUnknownProvider  = errors.New("webhook: unknown provider")
)

// Outcome is the settlement an event asks for, as in the reference: success
// completes the payment, failure or cancellation cancels it, anything else is
// acknowledged and ignored. The settlement use case can still downgrade an
// event to IGNORED (no addressable payment, held payment, reference
// mismatch) or report DUPLICATE.
type Outcome string

// Settlement outcomes.
const (
	OutcomeCompleted Outcome = "COMPLETED"
	OutcomeCancelled Outcome = "CANCELLED"
	OutcomeIgnored   Outcome = "IGNORED"
)

// Event is a verified provider callback translated to local meaning.
type Event struct {
	Provider string
	// EventID is the provider's unique delivery id and the dedupe key.
	EventID   string
	EventType string
	// PaymentID comes from provider metadata; empty when absent or not a
	// UUID, in which case the event cannot be addressed and is ignored.
	PaymentID         domain.PaymentID
	ProviderReference string
	Outcome           Outcome
	Reason            string
	OccurredAt        time.Time
}

// Request is a raw inbound callback. RawBody must be the exact bytes
// received: providers sign bytes, so nothing may re-serialize them.
type Request struct {
	RawBody []byte
	Header  http.Header
}

// Verifier verifies and parses one provider's callbacks.
type Verifier interface {
	ProviderID() string
	VerifyAndParse(request Request) (Event, error)
}

// Registry resolves a provider id to its verifier. There is no default, so a
// typo in the path never settles a payment at the wrong provider.
type Registry struct {
	verifiers map[string]Verifier
}

// NewRegistry indexes verifiers by normalized provider id and rejects
// duplicates.
func NewRegistry(verifiers ...Verifier) (*Registry, error) {
	byID := make(map[string]Verifier, len(verifiers))
	for _, verifier := range verifiers {
		if verifier == nil {
			return nil, errors.New("webhook: nil verifier")
		}
		id := normalize(verifier.ProviderID())
		if id == "" {
			return nil, errors.New("webhook: verifier has an empty provider id")
		}
		if _, exists := byID[id]; exists {
			return nil, fmt.Errorf("webhook: duplicate verifier for provider %q", id)
		}
		byID[id] = verifier
	}
	return &Registry{verifiers: byID}, nil
}

// Lookup returns the verifier for provider or an error wrapping
// ErrUnknownProvider.
func (r *Registry) Lookup(provider string) (Verifier, error) {
	verifier, ok := r.verifiers[normalize(provider)]
	if !ok {
		return nil, ErrUnknownProvider
	}
	return verifier, nil
}

func normalize(provider string) string { return strings.ToLower(strings.TrimSpace(provider)) }
