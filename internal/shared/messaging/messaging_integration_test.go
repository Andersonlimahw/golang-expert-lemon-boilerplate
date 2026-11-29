package messaging_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/messaging"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/outbox"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testsupport"
)

var env = testsupport.NewEnv(true)

func TestMain(m *testing.M) {
	code := m.Run()
	env.Close()
	os.Exit(code)
}

type fixture struct {
	ctx       context.Context
	pool      *pgxpool.Pool
	url       string
	conn      *amqp.Connection
	ch        *amqp.Channel
	publisher *messaging.Publisher
}

func setup(t *testing.T) fixture {
	t.Helper()
	pg, mq := env.Get(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS consumer_side_effects (event_id UUID NOT NULL, note TEXT NOT NULL)`,
		`DELETE FROM consumer_side_effects`,
		`DELETE FROM processed_events`,
	} {
		if _, err := pg.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := messaging.Dial(messaging.Config{URL: mq.URL, ConnectionName: t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ch, err := conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // declaration is idempotent
		if err := messaging.DeclareTopology(ch); err != nil {
			t.Fatal(err)
		}
	}
	for _, queue := range []string{messaging.QueueNotifications, messaging.QueueNotificationsDLQ} {
		if _, err := ch.QueuePurge(queue, false); err != nil {
			t.Fatal(err)
		}
	}
	publisher := messaging.NewPublisher(messaging.Config{URL: mq.URL}, messaging.PublisherOptions{})
	t.Cleanup(func() { _ = publisher.Close() })
	return fixture{ctx: ctx, pool: pg.Pool, url: mq.URL, conn: conn, ch: ch, publisher: publisher}
}

func envelope(id uuid.UUID, routingKey string, body string) outbox.Envelope {
	return outbox.Envelope{
		ID:            id,
		AggregateType: "Payment",
		AggregateID:   uuid.New(),
		EventType:     "PaymentCreated",
		RoutingKey:    routingKey,
		Payload:       []byte(body),
		Headers: map[string]string{
			outbox.HeaderEventID:   id.String(),
			outbox.HeaderEventType: "PaymentCreated",
		},
		OccurredAt: time.Now().UTC(),
	}
}

func publish(t *testing.T, f fixture, envelopes ...outbox.Envelope) {
	t.Helper()
	for i, err := range f.publisher.PublishBatch(f.ctx, envelopes) {
		if err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
}

func readyCount(t *testing.T, f fixture, queue string) int {
	t.Helper()
	state, err := f.ch.QueueDeclarePassive(queue, true, false, false, false, nil)
	if err != nil {
		t.Fatalf("inspect %s: %v", queue, err)
	}
	return state.Messages
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func count(t *testing.T, f fixture, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(f.ctx, sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// runConsumer starts the consumer and returns a stop function that waits
// until Run returned and the channel is closed (unacked messages requeued).
func runConsumer(t *testing.T, f fixture, consumer *messaging.Consumer) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan error, 1)
	go func() { done <- consumer.Run(ctx, f.conn) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("consumer stopped with %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func TestTopologyRoutesAllPaymentKeysIntegration(t *testing.T) {
	f := setup(t)
	if err := f.ch.ExchangeDeclarePassive(messaging.ExchangeEvents, amqp.ExchangeTopic, true, false, false, false, nil); err != nil {
		t.Fatalf("topic exchange: %v", err)
	}
	if err := f.ch.ExchangeDeclarePassive(messaging.ExchangeDeadLetter, amqp.ExchangeDirect, true, false, false, false, nil); err != nil {
		t.Fatalf("dead-letter exchange: %v", err)
	}
	var envelopes []outbox.Envelope
	for _, key := range messaging.PaymentRoutingKeys() {
		envelopes = append(envelopes, envelope(uuid.New(), key, `{"key":"`+key+`"}`))
	}
	publish(t, f, envelopes...)
	waitFor(t, "four routed messages", func() bool { return readyCount(t, f, messaging.QueueNotifications) == 4 })

	// The DLQ is bound to the dead-letter exchange with the historical key.
	if err := f.ch.PublishWithContext(f.ctx, messaging.ExchangeDeadLetter, messaging.DeadLetterRoutingKey, true, false,
		amqp.Publishing{Body: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "dead-letter binding", func() bool { return readyCount(t, f, messaging.QueueNotificationsDLQ) == 1 })
}

func TestConsumerDedupesRedeliveryIntegration(t *testing.T) {
	f := setup(t)
	var handled atomic.Int32
	consumer, err := messaging.NewConsumer(f.pool, messaging.ConsumerConfig{Name: "test-dedupe", RetryBase: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond},
		func(ctx context.Context, tx pgx.Tx, d messaging.Delivery) error {
			handled.Add(1)
			_, err := tx.Exec(ctx, `INSERT INTO consumer_side_effects (event_id, note) VALUES ($1, 'notified')`, d.EventID)
			return err
		})
	if err != nil {
		t.Fatal(err)
	}
	stop := runConsumer(t, f, consumer)

	id := uuid.Must(uuid.NewV7())
	publish(t, f, envelope(id, messaging.RoutingKeyPaymentCreated, `{"paymentId":"p1"}`))
	waitFor(t, "first delivery committed", func() bool {
		return count(t, f, `SELECT count(*) FROM processed_events WHERE consumer = 'test-dedupe' AND event_id = $1`, id) == 1
	})
	// At-least-once redelivery of the same event id (relay crash before mark).
	publish(t, f, envelope(id, messaging.RoutingKeyPaymentCompleted, `{"paymentId":"p1"}`))
	waitFor(t, "duplicate acked", func() bool { return readyCount(t, f, messaging.QueueNotifications) == 0 })
	time.Sleep(300 * time.Millisecond)
	stop() // closing the channel would requeue an unacked duplicate

	time.Sleep(200 * time.Millisecond)
	if ready := readyCount(t, f, messaging.QueueNotifications); ready != 0 {
		t.Fatalf("%d messages requeued: the duplicate was not acked", ready)
	}
	if n := count(t, f, `SELECT count(*) FROM consumer_side_effects WHERE event_id = $1`, id); n != 1 || handled.Load() != 1 {
		t.Fatalf("side effects=%d handler calls=%d, want 1 and 1", n, handled.Load())
	}
	if n := readyCount(t, f, messaging.QueueNotificationsDLQ); n != 0 {
		t.Fatalf("duplicate was dead-lettered (%d)", n)
	}
}

func TestConsumerRetriesTransientFailuresAtomicallyIntegration(t *testing.T) {
	f := setup(t)
	var calls atomic.Int32
	consumer, err := messaging.NewConsumer(f.pool, messaging.ConsumerConfig{Name: "test-retry", MaxAttempts: 4, RetryBase: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond},
		func(ctx context.Context, tx pgx.Tx, d messaging.Delivery) error {
			if _, err := tx.Exec(ctx, `INSERT INTO consumer_side_effects (event_id, note) VALUES ($1, 'attempt')`, d.EventID); err != nil {
				return err
			}
			if calls.Add(1) < 3 {
				return errors.New("transient database hiccup")
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	runConsumer(t, f, consumer)
	id := uuid.Must(uuid.NewV7())
	publish(t, f, envelope(id, messaging.RoutingKeyPaymentCreated, `{"paymentId":"p2"}`))
	waitFor(t, "processed after retries", func() bool {
		return count(t, f, `SELECT count(*) FROM processed_events WHERE consumer = 'test-retry'`) == 1
	})
	if n := count(t, f, `SELECT count(*) FROM consumer_side_effects WHERE event_id = $1`, id); n != 1 || calls.Load() != 3 {
		t.Fatalf("side effects=%d calls=%d, want 1 committed of 3 attempts", n, calls.Load())
	}
}

func TestPoisonMessagesReachDeadLetterQueueIntegration(t *testing.T) {
	f := setup(t)
	var permanentCalls, failingCalls atomic.Int32
	consumer, err := messaging.NewConsumer(f.pool, messaging.ConsumerConfig{Name: "test-poison", MaxAttempts: 3, RetryBase: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond},
		func(ctx context.Context, tx pgx.Tx, d messaging.Delivery) error {
			var body struct {
				Mode string `json:"mode"`
			}
			_ = json.Unmarshal(d.Body, &body)
			switch body.Mode {
			case "permanent":
				permanentCalls.Add(1)
				return messaging.Permanent(errors.New("unknown event type"))
			default:
				failingCalls.Add(1)
				return errors.New("always fails")
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	runConsumer(t, f, consumer)

	failing := uuid.Must(uuid.NewV7())
	permanent := uuid.Must(uuid.NewV7())
	publish(t, f,
		envelope(failing, messaging.RoutingKeyPaymentCreated, `{"mode":"fail"}`),
		envelope(permanent, messaging.RoutingKeyPaymentHeld, `{"mode":"permanent"}`),
	)
	if err := f.ch.PublishWithContext(f.ctx, messaging.ExchangeEvents, messaging.RoutingKeyPaymentCancelled, true, false, amqp.Publishing{
		MessageId: uuid.NewString(), Type: "PaymentCancelled", Body: []byte(`not json`),
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "three dead-lettered messages", func() bool { return readyCount(t, f, messaging.QueueNotificationsDLQ) == 3 })

	if failingCalls.Load() != 3 || permanentCalls.Load() != 1 {
		t.Fatalf("handler calls failing=%d permanent=%d, want 3 (bounded retries) and 1", failingCalls.Load(), permanentCalls.Load())
	}
	if n := count(t, f, `SELECT count(*) FROM processed_events WHERE consumer = 'test-poison'`); n != 0 {
		t.Fatalf("poison messages left %d inbox rows; a later valid delivery would be skipped", n)
	}
	delivery, ok, err := f.ch.Get(messaging.QueueNotificationsDLQ, true)
	if err != nil || !ok {
		t.Fatalf("get dead letter: %v %t", err, ok)
	}
	deaths, _ := delivery.Headers["x-death"].([]any)
	if len(deaths) == 0 {
		t.Fatalf("dead letter has no x-death header: %v", delivery.Headers)
	}
	death, _ := deaths[0].(amqp.Table)
	if death["reason"] != "rejected" || death["queue"] != messaging.QueueNotifications {
		t.Fatalf("x-death = %v, want rejected from %s", death, messaging.QueueNotifications)
	}
}
