package messagingadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/messaging"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/outbox"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testsupport"
	"github.com/google/uuid"
)

var notificationConsumerEnv = testsupport.NewEnv(true)

func TestMain(m *testing.M) {
	code := m.Run()
	notificationConsumerEnv.Close()
	os.Exit(code)
}

func TestPaymentDeliveryCreatesOneNotificationEventOnRedeliveryIntegration(t *testing.T) {
	pg, broker := notificationConsumerEnv.Get(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	registry := eventstore.NewRegistry()
	if err := postgres.RegisterEvents(registry); err != nil {
		t.Fatal(err)
	}
	consumer, err := NewConsumer(pg.Pool, eventstore.New(registry))
	if err != nil {
		t.Fatal(err)
	}
	connection, err := messaging.Dial(messaging.Config{URL: broker.URL, ConnectionName: t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	channel, err := connection.Channel()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = channel.Close() })
	if err := messaging.DeclareTopology(channel); err != nil {
		t.Fatal(err)
	}
	if _, err := channel.QueuePurge(messaging.QueueNotifications, false); err != nil {
		t.Fatal(err)
	}
	publisher := messaging.NewPublisher(messaging.Config{URL: broker.URL}, messaging.PublisherOptions{})
	t.Cleanup(func() { _ = publisher.Close() })
	consumerCtx, stop := context.WithCancel(ctx)
	consumerDone := make(chan error, 1)
	go func() { consumerDone <- consumer.Run(consumerCtx, connection) }()
	t.Cleanup(func() {
		stop()
		if err := <-consumerDone; err != nil && err != context.Canceled {
			t.Errorf("consumer stopped with %v", err)
		}
	})

	eventID := uuid.New()
	userID, paymentID := uuid.New(), uuid.New()
	envelope := outbox.Envelope{
		ID: eventID, AggregateType: "Payment", AggregateID: paymentID,
		EventType: "PaymentCreated", RoutingKey: "payment.created",
		Payload: []byte(fmt.Sprintf(`{"paymentId":%q,"userId":%q,"amount":12.50,"currency":"BRL"}`, paymentID, userID)),
		Headers: map[string]string{
			outbox.HeaderEventID: eventID.String(), outbox.HeaderEventType: "PaymentCreated",
			outbox.HeaderCorrelationID: "notification-integration-test",
		},
		OccurredAt: time.Now().UTC(),
	}
	for range 2 {
		for i, err := range publisher.PublishBatch(ctx, []outbox.Envelope{envelope}) {
			if err != nil {
				t.Fatalf("publish duplicate delivery %d: %v", i, err)
			}
		}
	}
	waitUntil(t, func() bool {
		var count int
		return pg.Pool.QueryRow(ctx, `SELECT count(*) FROM processed_events WHERE consumer = $1 AND event_id = $2`, ConsumerName, eventID).Scan(&count) == nil && count == 1 &&
			pg.Pool.QueryRow(ctx, `SELECT count(*) FROM event_store WHERE stream_type = $1 AND payload->>'sourceEventId' = $2`, domain.StreamTypeNotification, eventID.String()).Scan(&count) == nil && count == 1
	})
	var eventCount, processedCount int
	if err := pg.Pool.QueryRow(ctx, `SELECT count(*) FROM event_store WHERE stream_type = $1 AND payload->>'sourceEventId' = $2`, domain.StreamTypeNotification, eventID.String()).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if err := pg.Pool.QueryRow(ctx, `SELECT count(*) FROM processed_events WHERE consumer = $1 AND event_id = $2`, ConsumerName, eventID).Scan(&processedCount); err != nil {
		t.Fatal(err)
	}
	if eventCount != 1 || processedCount != 1 {
		t.Fatalf("notification events/inbox records = %d/%d, want 1/1", eventCount, processedCount)
	}
	var payload domain.NotificationRecorded
	var raw json.RawMessage
	if err := pg.Pool.QueryRow(ctx, `SELECT payload FROM event_store WHERE stream_type = $1 AND payload->>'sourceEventId' = $2`, domain.StreamTypeNotification, eventID.String()).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.UserID != userID.String() || payload.PaymentID != paymentID.String() || payload.SourceEventID != eventID.String() || payload.Type != "PAYMENT_CREATED" {
		t.Fatalf("recorded notification = %+v", payload)
	}
}

func waitUntil(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out waiting for notification event and inbox record")
}
