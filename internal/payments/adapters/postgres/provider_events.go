package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	sharedpostgres "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// ProviderEventStore claims and resolves callbacks inside the transaction
// supplied by ProcessProviderWebhook. It cannot be used outside that unit.
type ProviderEventStore struct{}

func NewProviderEventStore() *ProviderEventStore { return &ProviderEventStore{} }

func (s *ProviderEventStore) Claim(ctx context.Context, event application.WebhookEvent) (bool, error) {
	tx, ok := sharedpostgres.TxFrom(ctx)
	if !ok {
		return false, errors.New("payments: provider-event claim requires a transaction")
	}
	var paymentID any
	if event.PaymentID != "" {
		paymentID = string(event.PaymentID)
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO payment_provider_events (provider, event_id, event_type, payment_id, outcome)
		VALUES ($1, $2, $3, $4::uuid, 'PROCESSING')
		ON CONFLICT (provider, event_id) DO NOTHING`,
		event.Provider, event.EventID, event.EventType, paymentID,
	)
	if err != nil {
		return false, fmt.Errorf("payments: insert provider event claim: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *ProviderEventStore) Resolve(ctx context.Context, event application.WebhookEvent, outcome application.WebhookOutcome) error {
	if outcome != application.WebhookCompleted && outcome != application.WebhookCancelled && outcome != application.WebhookIgnored {
		return fmt.Errorf("payments: invalid provider-event outcome %q", outcome)
	}
	tx, ok := sharedpostgres.TxFrom(ctx)
	if !ok {
		return errors.New("payments: provider-event resolution requires a transaction")
	}
	tag, err := tx.Exec(ctx, `
		UPDATE payment_provider_events SET outcome = $3
		WHERE provider = $1 AND event_id = $2 AND outcome = 'PROCESSING'`,
		event.Provider, event.EventID, string(outcome),
	)
	if err != nil {
		return fmt.Errorf("payments: update provider event outcome: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("payments: provider event %q was not claimed in this transaction", event.EventID)
	}
	return nil
}
