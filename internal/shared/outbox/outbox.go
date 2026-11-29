// Package outbox implements the transactional outbox: rows enqueued in the
// same PostgreSQL transaction as the events they announce, a leased relay
// that publishes them after commit, and bounded retention cleanup.
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Headers propagated with every published message. HeaderRoutingKey is stored
// in outbox_events.headers because migration 000001 has no routing column.
const (
	HeaderEventID       = "X-Event-Id"
	HeaderEventType     = "X-Event-Type"
	HeaderAggregateType = "X-Aggregate-Type"
	HeaderAggregateID   = "X-Aggregate-Id"
	HeaderCorrelationID = "X-Correlation-Id"
	HeaderRoutingKey    = "X-Routing-Key"
)

const (
	maxAggregateTypeLength = 100
	maxEventTypeLength     = 150
	maxRoutingKeyLength    = 255
)

// ErrInvalidMessage reports a message that cannot be enqueued.
var ErrInvalidMessage = errors.New("outbox: invalid message")

// Message is one integration event to publish. Zero ID and OccurredAt are
// filled with a UUIDv7 and the current UTC time. RoutingKey is required: an
// event without a broker binding stays in the event store and is never
// enqueued (see docs/paridade-java-go.md).
type Message struct {
	ID            uuid.UUID
	AggregateType string
	AggregateID   uuid.UUID
	EventType     string
	RoutingKey    string
	Payload       json.RawMessage
	Headers       map[string]string
	OccurredAt    time.Time
}

// Envelope is a claimed row handed to a Publisher. Headers already contain
// the standard X-* headers.
type Envelope struct {
	ID            uuid.UUID
	AggregateType string
	AggregateID   uuid.UUID
	EventType     string
	RoutingKey    string
	Payload       []byte
	Headers       map[string]string
	OccurredAt    time.Time
	Attempts      int
}

// Publisher is the broker port the relay depends on. PublishBatch returns one
// error per envelope, in order; nil means the broker confirmed the message
// (ack) and did not return it as unroutable. It must not be called inside a
// database transaction.
type Publisher interface {
	PublishBatch(ctx context.Context, batch []Envelope) []error
}

// Enqueue inserts msgs inside the caller's transaction, normally the one
// that appended the events.
func Enqueue(ctx context.Context, tx pgx.Tx, msgs ...Message) error {
	for _, msg := range msgs {
		prepared, headers, err := prepare(msg)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO outbox_events (id, aggregate_type, aggregate_id, event_type, payload, headers, occurred_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			prepared.ID, prepared.AggregateType, prepared.AggregateID, prepared.EventType,
			string(prepared.Payload), headers, prepared.OccurredAt,
		); err != nil {
			return fmt.Errorf("outbox: enqueue %s: %w", prepared.EventType, err)
		}
	}
	return nil
}

func prepare(msg Message) (Message, []byte, error) {
	switch {
	case msg.AggregateType == "" || len(msg.AggregateType) > maxAggregateTypeLength:
		return Message{}, nil, fmt.Errorf("%w: aggregate type must have 1..%d characters", ErrInvalidMessage, maxAggregateTypeLength)
	case msg.AggregateID == uuid.Nil:
		return Message{}, nil, fmt.Errorf("%w: aggregate id is required", ErrInvalidMessage)
	case msg.EventType == "" || len(msg.EventType) > maxEventTypeLength:
		return Message{}, nil, fmt.Errorf("%w: event type must have 1..%d characters", ErrInvalidMessage, maxEventTypeLength)
	case msg.RoutingKey == "" || len(msg.RoutingKey) > maxRoutingKeyLength:
		return Message{}, nil, fmt.Errorf("%w: routing key is required for %s", ErrInvalidMessage, msg.EventType)
	case !json.Valid(msg.Payload):
		return Message{}, nil, fmt.Errorf("%w: payload of %s is not valid JSON", ErrInvalidMessage, msg.EventType)
	}
	if msg.ID == uuid.Nil {
		id, err := uuid.NewV7()
		if err != nil {
			return Message{}, nil, fmt.Errorf("outbox: generate id: %w", err)
		}
		msg.ID = id
	}
	if msg.OccurredAt.IsZero() {
		msg.OccurredAt = time.Now().UTC()
	}
	headers := make(map[string]string, len(msg.Headers)+1)
	maps.Copy(headers, msg.Headers)
	headers[HeaderRoutingKey] = msg.RoutingKey
	encoded, err := json.Marshal(headers)
	if err != nil {
		return Message{}, nil, fmt.Errorf("outbox: encode headers: %w", err)
	}
	return msg, encoded, nil
}
