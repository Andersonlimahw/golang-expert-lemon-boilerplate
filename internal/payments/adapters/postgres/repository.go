// Package postgres holds the PostgreSQL adapters of the payments module: the
// event-sourced repository (event store + synchronous projection + outbox in
// one transaction), the read-side queries and the idempotency store.
package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/outbox"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// StreamType is the event-store stream type of the Payment aggregate.
const StreamType = "Payment"

// eventNames lists every persisted payment event name.
var eventNames = []string{
	domain.EventPaymentInitiated,
	domain.EventPaymentHeldForReview,
	domain.EventPaymentReleasedFromReview,
	domain.EventPaymentRejectedInReview,
	domain.EventPaymentCompleted,
	domain.EventPaymentCancelled,
	domain.EventPaymentProviderIntentCreated,
}

// RegisterEvents registers the payment event names at their current schema
// version. Upcasters for older versions are registered here when a payload
// evolves.
func RegisterEvents(registry *eventstore.Registry) error {
	for _, name := range eventNames {
		if err := registry.Register(name, domain.CurrentEventSchemaVersion); err != nil {
			return fmt.Errorf("payments: register %s: %w", name, err)
		}
	}
	return nil
}

// Repository is the event-sourced PaymentRepository.
type Repository struct {
	db    postgres.TxBeginner
	read  postgres.DBTX
	store *eventstore.Store
}

var _ application.PaymentRepository = (*Repository)(nil)

// NewRepository builds the repository. pool serves both transactions and
// stand-alone reads (a *pgxpool.Pool satisfies both).
func NewRepository(pool interface {
	postgres.TxBeginner
	postgres.DBTX
}, store *eventstore.Store) *Repository {
	if pool == nil || store == nil {
		panic("payments/postgres: NewRepository needs a pool and an event store")
	}
	return &Repository{db: pool, read: pool, store: store}
}

// Load rebuilds a payment from its full stream.
func (r *Repository) Load(ctx context.Context, id domain.PaymentID) (*domain.Payment, error) {
	streamID, err := uuid.Parse(string(id))
	if err != nil {
		return nil, domain.NewError(domain.ErrNotFound, "Payment not found: "+string(id))
	}
	var db postgres.DBTX = r.read
	if tx, ok := postgres.TxFrom(ctx); ok {
		db = tx
	}
	recorded, err := r.store.ReadStream(ctx, db, StreamType, streamID, 0)
	if err != nil {
		return nil, fmt.Errorf("payments: read stream: %w", err)
	}
	if len(recorded) == 0 {
		return nil, domain.NewError(domain.ErrNotFound, "Payment not found: "+string(id))
	}
	history := make([]domain.Event, 0, len(recorded))
	for _, event := range recorded {
		decoded, err := domain.UnmarshalEvent(domain.EventRecord{
			Name: event.EventType, SchemaVersion: event.SchemaVersion, Payload: event.Payload,
		})
		if err != nil {
			return nil, fmt.Errorf("payments: decode %s v%d: %w", event.EventType, event.StreamVersion, err)
		}
		history = append(history, decoded)
	}
	return domain.Rehydrate(history)
}

// Save appends the uncommitted events at the expected version, upserts the
// synchronous projection and enqueues the integration events, all in the
// caller's transaction (or a new one).
func (r *Repository) Save(ctx context.Context, payment *domain.Payment) error {
	uncommitted := payment.Uncommitted()
	if len(uncommitted) == 0 {
		return nil
	}
	streamID, err := uuid.Parse(string(payment.ID()))
	if err != nil {
		return fmt.Errorf("payments: payment id is not a UUID: %w", err)
	}
	userID, err := uuid.Parse(string(payment.UserID()))
	if err != nil {
		return fmt.Errorf("payments: user id is not a UUID: %w", err)
	}
	metadata := eventstore.MetadataFromContext(ctx).JSON()
	events := make([]eventstore.NewEvent, len(uncommitted))
	messages := make([]outbox.Message, 0, len(uncommitted))
	for i, event := range uncommitted {
		record, err := domain.MarshalEvent(event)
		if err != nil {
			return err
		}
		events[i] = eventstore.NewEvent{
			EventType:     record.Name,
			SchemaVersion: record.SchemaVersion,
			Payload:       record.Payload,
			Metadata:      metadata,
			OccurredAt:    event.OccurredAt(),
		}
		message, ok, err := integrationMessage(ctx, streamID, event)
		if err != nil {
			return err
		}
		if ok {
			messages = append(messages, message)
		}
	}

	return postgres.InTx(ctx, r.db, func(tx pgx.Tx) error {
		allowed, err := r.store.LockSubjectForWrite(ctx, tx, userID)
		if err != nil {
			return fmt.Errorf("payments: lock user privacy key: %w", err)
		}
		if !allowed {
			return domain.NewError(domain.ErrNotFound, "Payment owner not found")
		}
		if _, err := r.store.Append(ctx, tx, StreamType, streamID, payment.ExpectedVersion(), events); err != nil {
			if errors.Is(err, eventstore.ErrConcurrencyConflict) {
				return domain.WrapError(domain.ErrConflict,
					"Payment was modified concurrently: "+string(payment.ID()), err)
			}
			return fmt.Errorf("payments: append events: %w", err)
		}
		if err := upsertProjection(ctx, tx, payment); err != nil {
			return err
		}
		if len(messages) > 0 {
			if err := outbox.Enqueue(ctx, tx, messages...); err != nil {
				return fmt.Errorf("payments: enqueue integration events: %w", err)
			}
		}
		return nil
	})
}

// upsertProjection writes the payments row from the aggregate state after
// the new events. Deriving the row from state (instead of patching columns
// per event) gives the same result as the reference projector and keeps a
// rebuild trivial: rehydrate each stream and upsert.
func upsertProjection(ctx context.Context, tx pgx.Tx, payment *domain.Payment) error {
	var description, screening, held, reviewer, provider, reference *string
	optional := func(value string) *string {
		if value == "" {
			return nil
		}
		return &value
	}
	description = optional(payment.Description())
	screening = optional(limitReason(payment.ScreeningReason()))
	held = optional(limitReason(payment.HeldReason()))
	reviewer = optional(string(payment.ReviewerID()))
	provider = optional(payment.Provider())
	reference = optional(payment.ProviderReference())
	var reviewedAt any
	if at := payment.ReviewedAt(); !at.IsZero() {
		reviewedAt = at
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO payments (id, user_id, amount, currency, description, status, created_at, updated_at, version,
			screening_reason, held_reason, reviewer_id, reviewed_at, provider, provider_reference)
		VALUES ($1::uuid, $2::uuid, $3::numeric, $4, $5, $6, $7, $8, $9, $10, $11, $12::uuid, $13, $14, $15)
		ON CONFLICT (id) DO UPDATE SET
			status = EXCLUDED.status,
			updated_at = EXCLUDED.updated_at,
			version = EXCLUDED.version,
			screening_reason = EXCLUDED.screening_reason,
			held_reason = EXCLUDED.held_reason,
			reviewer_id = EXCLUDED.reviewer_id,
			reviewed_at = EXCLUDED.reviewed_at,
			provider = EXCLUDED.provider,
			provider_reference = EXCLUDED.provider_reference`,
		string(payment.ID()), string(payment.UserID()), payment.Money().Amount().String(),
		payment.Money().Currency().String(), description, string(payment.Status()),
		payment.CreatedAt(), payment.UpdatedAt(), payment.ProjectionVersion(),
		screening, held, reviewer, reviewedAt, provider, reference,
	)
	if err != nil {
		return fmt.Errorf("payments: upsert projection: %w", err)
	}
	return nil
}
