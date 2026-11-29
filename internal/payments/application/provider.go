package application

import (
	"context"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// ProviderIntentRequest opens a provider-side intent for a payment. PaymentID
// is the provider idempotency key and is sent as metadata so a later webhook
// can address the local payment.
type ProviderIntentRequest struct {
	PaymentID   domain.PaymentID
	UserID      domain.UserID
	Money       domain.Money
	Description string
}

// ProviderIntent is the provider reference for a payment. ProviderStatus is
// the provider's own status, for diagnostics only; the local payment state
// stays authoritative. It never carries credentials.
type ProviderIntent struct {
	Provider       string
	Reference      string
	ProviderStatus string
}

// PaymentProvider is the outbound PSP port. Call CreateIntent only after the
// payment event transaction has committed, never inside Transactor.WithinTx.
// Any error means no intent was confirmed; retrying with the same PaymentID
// is safe because it is the idempotency key.
type PaymentProvider interface {
	// ProviderID is the stable lowercase id used in webhook paths.
	ProviderID() string
	CreateIntent(ctx context.Context, request ProviderIntentRequest) (ProviderIntent, error)
}
