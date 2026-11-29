package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"unicode/utf16"

	"github.com/google/uuid"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/outbox"
)

// Published integration contract (broker side), kept separate from the
// persisted domain events. Names, routing keys and payload fields follow the
// reference PaymentOutboxMapper and OutboxRelayService.
const (
	aggregateType = "Payment"

	IntegrationPaymentCreated   = "PaymentCreated"
	IntegrationPaymentHeld      = "PaymentHeldForReview"
	IntegrationPaymentCompleted = "PaymentCompleted"
	IntegrationPaymentCancelled = "PaymentCancelled"

	RoutingPaymentCreated   = "payment.created"
	RoutingPaymentHeld      = "payment.held"
	RoutingPaymentCompleted = "payment.completed"
	RoutingPaymentCancelled = "payment.cancelled"

	// maxOutboundReason mirrors the reference OutboundText.MAX_REASON (UTF-16
	// code units).
	maxOutboundReason = 500
)

// integrationMessage maps one domain event to its outbox message. ok is false
// for events with no broker contract: PaymentProviderIntentCreated has no
// binding in the reference topology (it would only ever be returned as
// unroutable), so it stays in the event store and is not enqueued.
func integrationMessage(ctx context.Context, paymentID uuid.UUID, event domain.Event) (outbox.Message, bool, error) {
	var (
		eventType  string
		routingKey string
		payload    map[string]any
	)
	switch e := event.(type) {
	case domain.PaymentInitiated:
		eventType, routingKey = IntegrationPaymentCreated, RoutingPaymentCreated
		payload = createdPayload(e.PaymentID, e.UserID, e.Amount, e.Currency, e.Description)
	case domain.PaymentReleasedFromReview:
		// A released payment is announced as created, exactly like the
		// reference: it becomes PENDING for the first time.
		eventType, routingKey = IntegrationPaymentCreated, RoutingPaymentCreated
		payload = createdPayload(e.PaymentID, e.UserID, e.Amount, e.Currency, e.Description)
	case domain.PaymentHeldForReview:
		eventType, routingKey = IntegrationPaymentHeld, RoutingPaymentHeld
		payload = map[string]any{
			"paymentId":   string(e.PaymentID),
			"userId":      string(e.UserID),
			"amount":      json.Number(e.Amount),
			"currency":    e.Currency,
			"status":      string(domain.StatusUnderReview),
			"description": e.Description,
			"reason":      limitReason(e.Reason),
		}
	case domain.PaymentCompleted:
		eventType, routingKey = IntegrationPaymentCompleted, RoutingPaymentCompleted
		payload = map[string]any{"paymentId": string(e.PaymentID), "userId": string(e.UserID)}
	case domain.PaymentCancelled:
		eventType, routingKey = IntegrationPaymentCancelled, RoutingPaymentCancelled
		payload = map[string]any{"paymentId": string(e.PaymentID), "userId": string(e.UserID), "reason": limitReason(e.Reason)}
	case domain.PaymentRejectedInReview:
		eventType, routingKey = IntegrationPaymentCancelled, RoutingPaymentCancelled
		payload = map[string]any{"paymentId": string(e.PaymentID), "userId": string(e.UserID), "reason": limitReason(e.Reason)}
	default:
		return outbox.Message{}, false, nil
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return outbox.Message{}, false, fmt.Errorf("payments: encode %s: %w", eventType, err)
	}
	headers := map[string]string{"aggregateType": aggregateType}
	if correlation := eventstore.MetadataFromContext(ctx).CorrelationID; correlation != "" {
		headers[outbox.HeaderCorrelationID] = correlation
	}
	if traceparent := eventstore.MetadataFromContext(ctx).Traceparent; traceparent != "" {
		headers["traceparent"] = traceparent
	}
	return outbox.Message{
		AggregateType: aggregateType,
		AggregateID:   paymentID,
		EventType:     eventType,
		RoutingKey:    routingKey,
		Payload:       encoded,
		Headers:       headers,
		OccurredAt:    event.OccurredAt(),
	}, true, nil
}

func createdPayload(id domain.PaymentID, user domain.UserID, amount, currency, description string) map[string]any {
	return map[string]any{
		"paymentId":   string(id),
		"userId":      string(user),
		"amount":      json.Number(amount),
		"currency":    currency,
		"status":      string(domain.StatusPending),
		"description": description,
	}
}

// limitReason keeps at most maxOutboundReason UTF-16 code units, like Java's
// String.substring, without splitting a surrogate pair.
func limitReason(reason string) string {
	units := 0
	for i, r := range reason {
		width := utf16.RuneLen(r)
		if width < 0 {
			width = 1
		}
		if units+width > maxOutboundReason {
			return reason[:i]
		}
		units += width
	}
	return reason
}
