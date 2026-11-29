// Package webhook contains the provider registry at the payments adapter
// boundary. The contracts consumed by the application live in application.
package webhook

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
)

var (
	ErrInvalidSignature = application.ErrWebhookInvalidSignature
	ErrInvalidPayload   = application.ErrWebhookInvalidPayload
	ErrUnknownProvider  = application.ErrWebhookUnknownProvider
)

type Outcome = application.WebhookOutcome

const (
	OutcomeCompleted = application.WebhookCompleted
	OutcomeCancelled = application.WebhookCancelled
	OutcomeIgnored   = application.WebhookIgnored
)

type Event = application.WebhookEvent
type Request = application.WebhookRequest
type Verifier = application.WebhookVerifier

// Registry resolves a provider id to its signature verifier.
type Registry struct{ verifiers map[string]Verifier }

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

func (r *Registry) Lookup(provider string) (application.WebhookVerifier, error) {
	verifier, ok := r.verifiers[normalize(provider)]
	if !ok {
		return nil, ErrUnknownProvider
	}
	return verifier, nil
}

func normalize(provider string) string { return strings.ToLower(strings.TrimSpace(provider)) }
