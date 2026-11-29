package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
)

const ProjectionHistory = "payment_history"

type HistoryProjector struct{}

func (HistoryProjector) Name() string       { return ProjectionHistory }
func (HistoryProjector) StreamType() string { return StreamType }

func (HistoryProjector) Apply(ctx context.Context, tx pgx.Tx, recorded eventstore.RecordedEvent) error {
	event, err := domain.UnmarshalEvent(domain.EventRecord{
		Name: recorded.EventType, SchemaVersion: recorded.SchemaVersion, Payload: recorded.Payload,
	})
	if err != nil {
		return fmt.Errorf("payments: decode history event %s: %w", recorded.EventType, err)
	}
	if event.AggregateID() != domain.PaymentID(recorded.StreamID.String()) {
		return errors.New("payments: history event id does not match its stream")
	}
	var metadata struct {
		ActorID string `json:"actorId"`
	}
	if len(recorded.Metadata) > 0 {
		if err := json.Unmarshal(recorded.Metadata, &metadata); err != nil {
			return fmt.Errorf("payments: decode history metadata: %w", err)
		}
	}
	var status domain.Status
	var actor, reason *string
	setActor := func(value string) {
		if value != "" {
			actor = &value
		}
	}
	switch e := event.(type) {
	case domain.PaymentInitiated:
		status = domain.StatusPending
		value := metadata.ActorID
		if value == "" {
			value = string(e.UserID)
		}
		setActor(value)
	case domain.PaymentHeldForReview:
		status = domain.StatusUnderReview
		value := metadata.ActorID
		if value == "" {
			value = string(e.UserID)
		}
		setActor(value)
		limited := limitReason(e.Reason)
		reason = &limited
	case domain.PaymentReleasedFromReview:
		status = domain.StatusPending
		setActor(string(e.ReviewerID))
	case domain.PaymentRejectedInReview:
		status = domain.StatusCancelled
		setActor(string(e.ReviewerID))
		limited := limitReason(e.Reason)
		reason = &limited
	case domain.PaymentCompleted:
		status = domain.StatusCompleted
		value := metadata.ActorID
		if value == "" {
			value = string(e.UserID)
		}
		setActor(value)
	case domain.PaymentCancelled:
		status = domain.StatusCancelled
		value := metadata.ActorID
		if value == "" {
			value = string(e.UserID)
		}
		setActor(value)
		limited := limitReason(e.Reason)
		reason = &limited
	case domain.PaymentProviderIntentCreated:
		status = domain.StatusPending
		setActor(metadata.ActorID)
	default:
		return errors.New("payments: unsupported event in history projection")
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO payment_history (payment_id, stream_version, event_type, status_after, actor_id, reason, occurred_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (payment_id, stream_version) DO NOTHING`,
		recorded.StreamID, recorded.StreamVersion, recorded.EventType, string(status), actor, reason, recorded.OccurredAt)
	if err != nil {
		return fmt.Errorf("payments: insert history projection: %w", err)
	}
	return nil
}

func (HistoryProjector) Truncate(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `TRUNCATE TABLE payment_history`); err != nil {
		return fmt.Errorf("payments: truncate history projection: %w", err)
	}
	return nil
}
