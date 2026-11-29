package messaging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/outbox"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// ErrPermanent marks a handler failure that retrying cannot fix. Wrap it
// with Permanent; the message is dead-lettered without further attempts.
var ErrPermanent = errors.New("messaging: permanent failure")

// ErrDeliveriesClosed means the broker closed the consumer channel; restart
// the consumer with a new connection.
var ErrDeliveriesClosed = errors.New("messaging: delivery channel closed")

// Permanent wraps err so the consumer rejects the message without retrying.
func Permanent(err error) error {
	return fmt.Errorf("%w: %w", ErrPermanent, err)
}

// Delivery is the validated view of a message handed to a Handler.
type Delivery struct {
	EventID     uuid.UUID
	EventType   string
	RoutingKey  string
	Headers     map[string]string
	Body        json.RawMessage
	Redelivered bool
}

// Handler applies a message's side effects inside tx. The inbox record is
// written in the same tx, so the effects commit exactly once per consumer
// and event id.
type Handler func(ctx context.Context, tx pgx.Tx, delivery Delivery) error

// ConsumerConfig tunes a consumer. Zero values take the defaults.
type ConsumerConfig struct {
	// Name is the processed_events.consumer value. Required, <= 150 chars.
	Name string
	// Queue defaults to QueueNotifications.
	Queue string
	// Prefetch defaults to 10.
	Prefetch int
	// MaxAttempts bounds handler attempts per delivery. Default 5.
	MaxAttempts int
	// RetryBase and RetryMax bound the exponential wait between attempts.
	// Defaults 200ms and 10s.
	RetryBase time.Duration
	RetryMax  time.Duration
	// Logger receives operational logs without payloads.
	Logger *slog.Logger
}

// Consumer runs a Handler with manual acks: a message is acked only after
// the handler and the inbox insert committed together, duplicates are acked
// without running the handler again, and poison messages are rejected
// without requeue so RabbitMQ dead-letters them.
type Consumer struct {
	db      postgres.TxBeginner
	cfg     ConsumerConfig
	handler Handler
	backoff outbox.Backoff
}

// NewConsumer validates the configuration.
func NewConsumer(db postgres.TxBeginner, cfg ConsumerConfig, handler Handler) (*Consumer, error) {
	if db == nil || handler == nil {
		return nil, errors.New("messaging: consumer needs a database and a handler")
	}
	if cfg.Name == "" || len(cfg.Name) > 150 {
		return nil, errors.New("messaging: consumer name must have 1..150 characters")
	}
	if cfg.Queue == "" {
		cfg.Queue = QueueNotifications
	}
	if cfg.Prefetch <= 0 {
		cfg.Prefetch = 10
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 5
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = 200 * time.Millisecond
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = 10 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Consumer{
		db:      db,
		cfg:     cfg,
		handler: handler,
		backoff: outbox.Backoff{Base: cfg.RetryBase, Max: cfg.RetryMax, Jitter: cfg.RetryBase / 2},
	}, nil
}

// Run consumes from the queue on a new channel of conn until ctx ends
// (returns ctx.Err()) or the broker closes the channel (returns
// ErrDeliveriesClosed). Deliveries are processed one at a time.
func (c *Consumer) Run(ctx context.Context, conn *amqp.Connection) error {
	ch, err := conn.Channel()
	if err != nil {
		return fmt.Errorf("messaging: open consumer channel: %w", err)
	}
	defer func() { _ = ch.Close() }()
	if err := ch.Qos(c.cfg.Prefetch, 0, false); err != nil {
		return fmt.Errorf("messaging: set prefetch: %w", err)
	}
	// Plain Consume on purpose: ConsumeWithContext issues basic.cancel from
	// its own goroutine when ctx ends, which races the deferred channel close
	// (two synchronous RPCs on one channel can swap replies and hang).
	// Closing the channel cancels the consumer and requeues unacked messages.
	deliveries, err := ch.Consume(c.cfg.Queue, c.cfg.Name, false, false, false, false, nil)
	if err != nil {
		return fmt.Errorf("messaging: consume %s: %w", c.cfg.Queue, err)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case delivery, ok := <-deliveries:
			if !ok {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return ErrDeliveriesClosed
			}
			c.handle(ctx, delivery)
		}
	}
}

type outcome int

const (
	outcomeAck outcome = iota
	outcomeDeadLetter
	outcomeRequeue
)

func (c *Consumer) handle(ctx context.Context, raw amqp.Delivery) {
	result, reason := c.process(ctx, raw)
	log := c.cfg.Logger.With("consumer", c.cfg.Name, "message_id", raw.MessageId, "routing_key", raw.RoutingKey)
	var err error
	switch result {
	case outcomeAck:
		err = raw.Ack(false)
	case outcomeDeadLetter:
		log.Warn("message rejected to dead-letter queue", "reason", reason)
		err = raw.Reject(false)
	case outcomeRequeue:
		err = raw.Nack(false, true)
	}
	if err != nil {
		// The broker redelivers an unacknowledged message; the inbox makes
		// the redelivery a no-op.
		log.Warn("message settlement failed", "error", err)
	}
}

// process decides the settlement of one delivery.
func (c *Consumer) process(ctx context.Context, raw amqp.Delivery) (outcome, string) {
	delivery, err := parseDelivery(raw)
	if err != nil {
		return outcomeDeadLetter, err.Error()
	}
	var lastErr error
	for attempt := 1; attempt <= c.cfg.MaxAttempts; attempt++ {
		lastErr = postgres.WithTx(ctx, c.db, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx,
				`INSERT INTO processed_events (consumer, event_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
				c.cfg.Name, delivery.EventID)
			if err != nil {
				return fmt.Errorf("record inbox: %w", err)
			}
			if tag.RowsAffected() == 0 {
				return nil // duplicate: already processed, ack without side effects
			}
			return c.handler(ctx, tx, delivery)
		})
		if lastErr == nil {
			return outcomeAck, ""
		}
		if errors.Is(lastErr, ErrPermanent) {
			return outcomeDeadLetter, lastErr.Error()
		}
		if ctx.Err() != nil {
			return outcomeRequeue, "shutting down"
		}
		c.cfg.Logger.Warn("message handling failed", "consumer", c.cfg.Name, "event_id", delivery.EventID,
			"attempt", attempt, "max_attempts", c.cfg.MaxAttempts, "error", lastErr)
		if attempt < c.cfg.MaxAttempts {
			timer := time.NewTimer(c.backoff.Delay(attempt))
			select {
			case <-ctx.Done():
				timer.Stop()
				return outcomeRequeue, "shutting down"
			case <-timer.C:
			}
		}
	}
	return outcomeDeadLetter, fmt.Sprintf("attempts exhausted: %v", lastErr)
}

// parseDelivery validates the envelope. Any failure is poison: retrying the
// same bytes cannot succeed.
func parseDelivery(raw amqp.Delivery) (Delivery, error) {
	headers := make(map[string]string, len(raw.Headers))
	for key, value := range raw.Headers {
		if text, ok := value.(string); ok {
			headers[key] = text
		}
	}
	body := bytes.TrimSpace(raw.Body)
	if len(body) == 0 || body[0] != '{' || !json.Valid(body) {
		return Delivery{}, errors.New("body is not a JSON object")
	}
	idText := headers[outbox.HeaderEventID]
	if idText == "" {
		idText = raw.MessageId
	}
	if idText == "" {
		var envelope struct {
			EventID string `json:"eventId"`
		}
		_ = json.Unmarshal(body, &envelope)
		idText = envelope.EventID
	}
	eventID, err := uuid.Parse(idText)
	if err != nil || eventID == uuid.Nil {
		return Delivery{}, errors.New("missing or invalid event id")
	}
	eventType := headers[outbox.HeaderEventType]
	if eventType == "" {
		eventType = raw.Type
	}
	if eventType == "" {
		return Delivery{}, errors.New("missing event type")
	}
	return Delivery{
		EventID:     eventID,
		EventType:   eventType,
		RoutingKey:  raw.RoutingKey,
		Headers:     headers,
		Body:        json.RawMessage(body),
		Redelivered: raw.Redelivered,
	}, nil
}
