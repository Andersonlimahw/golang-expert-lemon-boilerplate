package application

import (
	"context"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// OpenProviderIntent creates a provider intent only after the payment itself
// has committed. A provider failure is returned to the transport for logging;
// it must not change the already-committed create response.
type OpenProviderIntent struct {
	payments PaymentRepository
	provider PaymentProvider
	clock    Clock
	cache    PaymentCache
}

// NewOpenProviderIntent wires the post-commit provider call. cache may be nil.
func NewOpenProviderIntent(payments PaymentRepository, provider PaymentProvider, clock Clock, cache PaymentCache) *OpenProviderIntent {
	if payments == nil || provider == nil || clock == nil {
		panic("payments: OpenProviderIntent requires every dependency")
	}
	return &OpenProviderIntent{payments: payments, provider: provider, clock: clock, cache: cache}
}

// Execute opens and records an intent for the committed payment. The provider
// call is outside any database transaction; its payment id is the stable
// provider idempotency key.
func (uc *OpenProviderIntent) Execute(ctx context.Context, id domain.PaymentID) error {
	payment, err := uc.payments.Load(ctx, id)
	if err != nil {
		return err
	}
	if payment.Status() != domain.StatusPending {
		return domain.NewError(domain.ErrInvalidState, "Provider intent requires a pending payment")
	}
	if payment.ProviderReference() != "" {
		return nil
	}
	intent, err := uc.provider.CreateIntent(ctx, ProviderIntentRequest{
		PaymentID:   payment.ID(),
		UserID:      payment.UserID(),
		Money:       payment.Money(),
		Description: payment.Description(),
	})
	if err != nil {
		return err
	}
	if err := payment.RecordProviderIntent(intent.Provider, intent.Reference, now(uc.clock)); err != nil {
		return err
	}
	if err := uc.payments.Save(ctx, payment); err != nil {
		return err
	}
	payment.MarkCommitted()
	invalidatePaymentCache(ctx, uc.cache, id)
	return nil
}
