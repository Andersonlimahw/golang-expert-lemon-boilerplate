package messagingadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	sharedmessaging "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/messaging"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/outbox"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

const ConsumerName = "PaymentNotificationConsumer"

type paymentMessage struct {
	PaymentID string      `json:"paymentId"`
	UserID    string      `json:"userId"`
	Amount    json.Number `json:"amount"`
	Currency  string      `json:"currency"`
	Reason    string      `json:"reason"`
}

func NewConsumer(db postgres.TxBeginner, store *eventstore.Store) (*sharedmessaging.Consumer, error) {
	if store == nil {
		return nil, errors.New("notifications: event store is required")
	}
	handler := func(ctx context.Context, tx pgx.Tx, delivery sharedmessaging.Delivery) error {
		event, err := notificationFor(delivery, time.Now().UTC())
		if err != nil {
			return sharedmessaging.Permanent(err)
		}
		notificationID, err := uuid.Parse(event.NotificationID)
		if err != nil {
			return sharedmessaging.Permanent(err)
		}
		metadata := eventstore.Metadata{
			CorrelationID: delivery.Headers[outbox.HeaderCorrelationID],
			CausationID:   delivery.EventID.String(),
		}
		payload, err := json.Marshal(event)
		if err != nil {
			return fmt.Errorf("notifications: encode event: %w", err)
		}
		_, err = store.Append(ctx, tx, domain.StreamTypeNotification, notificationID, 0, []eventstore.NewEvent{{
			EventType:  domain.EventNotificationRecorded,
			Payload:    payload,
			Metadata:   metadata.JSON(),
			OccurredAt: event.CreatedAt,
		}})
		if err != nil {
			return fmt.Errorf("notifications: append notification event: %w", err)
		}
		return nil
	}
	return sharedmessaging.NewConsumer(db, sharedmessaging.ConsumerConfig{Name: ConsumerName}, handler)
}

func notificationFor(delivery sharedmessaging.Delivery, now time.Time) (domain.NotificationRecorded, error) {
	var payload paymentMessage
	if err := json.Unmarshal(delivery.Body, &payload); err != nil {
		return domain.NotificationRecorded{}, fmt.Errorf("invalid payment event payload: %w", err)
	}
	paymentID, err := uuid.Parse(payload.PaymentID)
	if err != nil || paymentID == uuid.Nil {
		return domain.NotificationRecorded{}, errors.New("invalid payment id")
	}
	userID, err := uuid.Parse(payload.UserID)
	if err != nil || userID == uuid.Nil {
		return domain.NotificationRecorded{}, errors.New("invalid user id")
	}
	result := domain.NotificationRecorded{
		NotificationID: uuid.NewString(),
		UserID:         userID.String(),
		PaymentID:      paymentID.String(),
		SourceEventID:  delivery.EventID.String(),
		CreatedAt:      now.UTC(),
	}
	switch delivery.EventType {
	case "PaymentCreated", "PaymentHeldForReview":
		amount, validAmount := new(big.Rat).SetString(strings.TrimSpace(payload.Amount.String()))
		if !validAmount || amount.Sign() <= 0 {
			return domain.NotificationRecorded{}, errors.New("invalid payment amount")
		}
		currency := strings.TrimSpace(payload.Currency)
		if len(currency) != 3 {
			return domain.NotificationRecorded{}, errors.New("invalid payment currency")
		}
		if delivery.EventType == "PaymentCreated" {
			result.Type, result.Title = "PAYMENT_CREATED", "Payment Received"
			result.Message = fmt.Sprintf("A new payment of %s %s was successfully created.", payload.Amount, currency)
		} else {
			result.Type, result.Title = "PAYMENT_HELD_FOR_REVIEW", "Payment under review"
			result.Message = fmt.Sprintf("A payment of %s %s is under review and was not approved.", payload.Amount, currency)
		}
	case "PaymentCompleted":
		result.Type, result.Title = "PAYMENT_COMPLETED", "Payment Completed"
		result.Message = "Payment " + paymentID.String() + " was completed."
	case "PaymentCancelled":
		result.Type, result.Title = "PAYMENT_CANCELLED", "Payment Cancelled"
		reason := strings.TrimSpace(payload.Reason)
		if reason == "" {
			reason = "no reason provided"
		}
		result.Message = fmt.Sprintf("Payment %s was cancelled: %s", paymentID, reason)
	default:
		return domain.NotificationRecorded{}, fmt.Errorf("unsupported payment event type %q", delivery.EventType)
	}
	return result, nil
}
