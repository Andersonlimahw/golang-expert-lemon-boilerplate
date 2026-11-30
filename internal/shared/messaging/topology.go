package messaging

import (
	"context"
	"fmt"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Payments topology, kept identical to the Java reference. The queue and
// dead-letter routing key keep their historical "created" names even though
// all four payment keys bind to the queue.
const (
	ExchangeEvents        = "payments.events"
	ExchangeDeadLetter    = "payments.events.dlx"
	QueueNotifications    = "payments.created.notifications"
	QueueNotificationsDLQ = "payments.created.notifications.dlq"
	DeadLetterRoutingKey  = "payment.created.dlq"

	RoutingKeyPaymentCreated   = "payment.created"
	RoutingKeyPaymentCompleted = "payment.completed"
	RoutingKeyPaymentCancelled = "payment.cancelled"
	RoutingKeyPaymentHeld      = "payment.held"
)

// PaymentRoutingKeys returns the four keys bound to QueueNotifications.
func PaymentRoutingKeys() []string {
	return []string{RoutingKeyPaymentCreated, RoutingKeyPaymentCompleted, RoutingKeyPaymentCancelled, RoutingKeyPaymentHeld}
}

// DeclareTopology idempotently declares the durable topic exchange, the
// durable direct dead-letter exchange, the notification queue with its
// dead-letter arguments and four bindings, and the dead-letter queue.
func DeclareTopology(ch *amqp.Channel) error {
	if err := ch.ExchangeDeclare(ExchangeEvents, amqp.ExchangeTopic, true, false, false, false, nil); err != nil {
		return fmt.Errorf("messaging: declare exchange %s: %w", ExchangeEvents, err)
	}
	if err := ch.ExchangeDeclare(ExchangeDeadLetter, amqp.ExchangeDirect, true, false, false, false, nil); err != nil {
		return fmt.Errorf("messaging: declare exchange %s: %w", ExchangeDeadLetter, err)
	}
	if _, err := ch.QueueDeclare(QueueNotifications, true, false, false, false, amqp.Table{
		"x-dead-letter-exchange":    ExchangeDeadLetter,
		"x-dead-letter-routing-key": DeadLetterRoutingKey,
	}); err != nil {
		return fmt.Errorf("messaging: declare queue %s: %w", QueueNotifications, err)
	}
	for _, key := range PaymentRoutingKeys() {
		if err := ch.QueueBind(QueueNotifications, key, ExchangeEvents, false, nil); err != nil {
			return fmt.Errorf("messaging: bind %s to %s: %w", QueueNotifications, key, err)
		}
	}
	if _, err := ch.QueueDeclare(QueueNotificationsDLQ, true, false, false, false, nil); err != nil {
		return fmt.Errorf("messaging: declare queue %s: %w", QueueNotificationsDLQ, err)
	}
	if err := ch.QueueBind(QueueNotificationsDLQ, DeadLetterRoutingKey, ExchangeDeadLetter, false, nil); err != nil {
		return fmt.Errorf("messaging: bind %s: %w", QueueNotificationsDLQ, err)
	}
	return nil
}

// QueueDepths reports ready-message counts for the notification queue and its
// dead-letter queue through passive declarations on a short-lived connection.
// It never declares or mutates topology.
func QueueDepths(ctx context.Context, cfg Config) (map[string]int, error) {
	conn, err := DialContext(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	depths := make(map[string]int, 2)
	for _, queue := range []string{QueueNotifications, QueueNotificationsDLQ} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ch, err := conn.Channel()
		if err != nil {
			return nil, fmt.Errorf("messaging: open channel: %w", err)
		}
		info, err := ch.QueueDeclarePassive(queue, true, false, false, false, nil)
		_ = ch.Close()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("messaging: inspect queue %s: %w", queue, err)
		}
		depths[queue] = info.Messages
	}
	return depths, nil
}
