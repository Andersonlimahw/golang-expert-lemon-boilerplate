package outbox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/messaging"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/outbox"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testsupport"
)

var env = testsupport.NewEnv(true)

func TestMain(m *testing.M) {
	code := m.Run()
	env.Close()
	os.Exit(code)
}

type fixture struct {
	ctx  context.Context
	pool *pgxpool.Pool
	url  string
	ch   *amqp.Channel
}

func setup(t *testing.T) fixture {
	t.Helper()
	pg, mq := env.Get(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	for _, statement := range []string{`DELETE FROM outbox_events`, `DELETE FROM processed_events`} {
		if _, err := pg.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := amqp.Dial(mq.URL)
	if err != nil {
		t.Fatalf("dial broker: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ch, err := conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	if err := messaging.DeclareTopology(ch); err != nil {
		t.Fatal(err)
	}
	for _, queue := range []string{messaging.QueueNotifications, messaging.QueueNotificationsDLQ} {
		if _, err := ch.QueuePurge(queue, false); err != nil {
			t.Fatal(err)
		}
	}
	return fixture{ctx: ctx, pool: pg.Pool, url: mq.URL, ch: ch}
}

func message(aggregateID uuid.UUID, routingKey string) outbox.Message {
	return outbox.Message{
		AggregateType: "Payment",
		AggregateID:   aggregateID,
		EventType:     "PaymentCreated",
		RoutingKey:    routingKey,
		Payload:       json.RawMessage(`{"paymentId":"` + aggregateID.String() + `"}`),
		Headers:       map[string]string{outbox.HeaderCorrelationID: "corr-" + aggregateID.String()[:8]},
	}
}

func enqueue(t *testing.T, f fixture, msgs ...outbox.Message) {
	t.Helper()
	if err := postgres.WithTx(f.ctx, f.pool, func(tx pgx.Tx) error {
		return outbox.Enqueue(f.ctx, tx, msgs...)
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
}

type row struct {
	published   bool
	attempts    int
	lastError   string
	leased      bool
	nextAttempt time.Duration // next_attempt_at - NOW()
}

func readRow(t *testing.T, f fixture, id uuid.UUID) row {
	t.Helper()
	var (
		r         row
		lastError *string
		seconds   float64
	)
	err := f.pool.QueryRow(f.ctx, `
		SELECT published_at IS NOT NULL, attempts, last_error, lease_owner IS NOT NULL OR lease_until IS NOT NULL,
		       EXTRACT(EPOCH FROM next_attempt_at - NOW())::float8
		FROM outbox_events WHERE id = $1`, id).Scan(&r.published, &r.attempts, &lastError, &r.leased, &seconds)
	if err != nil {
		t.Fatalf("read outbox row: %v", err)
	}
	if lastError != nil {
		r.lastError = *lastError
	}
	r.nextAttempt = time.Duration(seconds * float64(time.Second))
	return r
}

func TestRelayPublishesConfirmsAndMarksPublishedIntegration(t *testing.T) {
	f := setup(t)
	aggregateA, aggregateB := uuid.New(), uuid.New()
	base := time.Now().UTC()
	first := message(aggregateA, messaging.RoutingKeyPaymentCreated)
	first.ID = uuid.Must(uuid.NewV7())
	first.OccurredAt = base
	second := message(aggregateA, messaging.RoutingKeyPaymentCompleted)
	second.ID = uuid.Must(uuid.NewV7())
	second.EventType = "PaymentCompleted"
	second.OccurredAt = base.Add(time.Millisecond)
	other := message(aggregateB, messaging.RoutingKeyPaymentHeld)
	other.ID = uuid.Must(uuid.NewV7())
	other.OccurredAt = base
	enqueue(t, f, first, second, other)

	publisher := messaging.NewPublisher(messaging.Config{URL: f.url}, messaging.PublisherOptions{})
	t.Cleanup(func() {
		if err := publisher.Close(); err != nil {
			t.Errorf("close outbox publisher: %v", err)
		}
	})
	relay, err := outbox.NewRelay(f.pool, publisher, outbox.RelayConfig{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := relay.RunOnce(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Published != 3 || result.Failed != 0 {
		t.Fatalf("RunOnce = %+v, want 3 published", result)
	}
	for _, id := range []uuid.UUID{first.ID, second.ID, other.ID} {
		r := readRow(t, f, id)
		if !r.published || r.attempts != 0 || r.leased {
			t.Fatalf("row %s = %+v, want published without attempts or lease", id, r)
		}
	}

	var received []amqp.Delivery
	deadline := time.Now().Add(10 * time.Second)
	for len(received) < 3 && time.Now().Before(deadline) {
		delivery, ok, err := f.ch.Get(messaging.QueueNotifications, true)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		received = append(received, delivery)
	}
	if len(received) != 3 {
		t.Fatalf("queue received %d messages, want 3", len(received))
	}
	order := map[string]int{}
	for i, delivery := range received {
		order[delivery.MessageId] = i
		if delivery.DeliveryMode != amqp.Persistent || delivery.ContentType != "application/json" {
			t.Errorf("message %s is not persistent JSON", delivery.MessageId)
		}
		if delivery.Headers[outbox.HeaderEventID] != delivery.MessageId ||
			delivery.Headers[outbox.HeaderAggregateType] != "Payment" ||
			delivery.Headers[outbox.HeaderEventType] != delivery.Type ||
			delivery.Headers[outbox.HeaderCorrelationID] == nil {
			t.Errorf("message %s headers = %v", delivery.MessageId, delivery.Headers)
		}
	}
	if order[first.ID.String()] > order[second.ID.String()] {
		t.Fatal("events of one aggregate were published out of order")
	}
}

func TestUnroutableMessageIsNotMarkedPublishedIntegration(t *testing.T) {
	f := setup(t)
	// The Java reference routes payments.payment-provider-intent-created to a
	// key with no binding; RabbitMQ acks it and returns it as unroutable.
	unroutable := message(uuid.New(), "payment.paymentproviderintentcreated")
	unroutable.ID = uuid.Must(uuid.NewV7())
	routable := message(uuid.New(), messaging.RoutingKeyPaymentCreated)
	routable.ID = uuid.Must(uuid.NewV7())
	enqueue(t, f, unroutable, routable)

	publisher := messaging.NewPublisher(messaging.Config{URL: f.url}, messaging.PublisherOptions{})
	t.Cleanup(func() {
		if err := publisher.Close(); err != nil {
			t.Errorf("close outbox publisher: %v", err)
		}
	})
	relay, err := outbox.NewRelay(f.pool, publisher, outbox.RelayConfig{
		Backoff: outbox.Backoff{Base: 10 * time.Second, Max: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := relay.RunOnce(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Published != 1 || result.Failed != 1 {
		t.Fatalf("RunOnce = %+v, want 1 published and 1 failed", result)
	}
	r := readRow(t, f, unroutable.ID)
	if r.published || r.attempts != 1 || r.leased || !strings.Contains(r.lastError, "unroutable") || !strings.Contains(r.lastError, "NO_ROUTE") {
		t.Fatalf("unroutable row = %+v", r)
	}
	if r.nextAttempt < 8*time.Second || r.nextAttempt > 12*time.Second {
		t.Fatalf("next attempt in %s, want about 10s", r.nextAttempt)
	}
	if !readRow(t, f, routable.ID).published {
		t.Fatal("a failed row must not hold back the rest of its batch")
	}
	again, err := relay.RunOnce(f.ctx)
	if err != nil || again.Claimed != 0 {
		t.Fatalf("row in backoff was claimed again: %+v %v", again, err)
	}
}

func TestBrokerDownRecordsAttemptsBackoffAndParksIntegration(t *testing.T) {
	f := setup(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	downURL := "amqp://payments:down-s3cret@" + address + "/"

	msg := message(uuid.New(), messaging.RoutingKeyPaymentCreated)
	msg.ID = uuid.Must(uuid.NewV7())
	enqueue(t, f, msg)
	publisher := messaging.NewPublisher(messaging.Config{URL: downURL}, messaging.PublisherOptions{})
	t.Cleanup(func() {
		if err := publisher.Close(); err != nil {
			t.Errorf("close outbox publisher: %v", err)
		}
	})
	relay, err := outbox.NewRelay(f.pool, publisher, outbox.RelayConfig{
		MaxAttempts: 3,
		Backoff:     outbox.Backoff{Base: 10 * time.Second, Max: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	makeDue := func() {
		if _, err := f.pool.Exec(f.ctx, `UPDATE outbox_events SET next_attempt_at = NOW() WHERE id = $1`, msg.ID); err != nil {
			t.Fatal(err)
		}
	}

	for attempt, want := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second} {
		result, err := relay.RunOnce(f.ctx)
		if err != nil || result.Failed != 1 {
			t.Fatalf("attempt %d: RunOnce = %+v %v", attempt+1, result, err)
		}
		r := readRow(t, f, msg.ID)
		if r.published || r.attempts != attempt+1 || r.leased || r.lastError == "" {
			t.Fatalf("attempt %d row = %+v", attempt+1, r)
		}
		if strings.Contains(r.lastError, "down-s3cret") {
			t.Fatalf("last_error leaks the broker password: %q", r.lastError)
		}
		if r.nextAttempt < want-2*time.Second || r.nextAttempt > want+2*time.Second {
			t.Fatalf("attempt %d: next attempt in %s, want about %s", attempt+1, r.nextAttempt, want)
		}
		makeDue()
	}
	result, err := relay.RunOnce(f.ctx)
	if err != nil || result.Claimed != 0 {
		t.Fatalf("parked row (attempts == MaxAttempts) was claimed: %+v %v", result, err)
	}
}

type recordingPublisher struct {
	mu        sync.Mutex
	published map[uuid.UUID]int
}

func (p *recordingPublisher) PublishBatch(_ context.Context, batch []outbox.Envelope) []error {
	time.Sleep(5 * time.Millisecond) // widen the window for overlapping relays
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, env := range batch {
		p.published[env.ID]++
	}
	return make([]error, len(batch))
}

func TestConcurrentRelaysNeverPublishARowTwiceIntegration(t *testing.T) {
	f := setup(t)
	const rows = 120
	var msgs []outbox.Message
	for range rows {
		msgs = append(msgs, message(uuid.New(), messaging.RoutingKeyPaymentCreated))
	}
	enqueue(t, f, msgs...)

	publisher := &recordingPublisher{published: map[uuid.UUID]int{}}
	var wg sync.WaitGroup
	for i := range 3 {
		relay, err := outbox.NewRelay(f.pool, publisher, outbox.RelayConfig{Owner: "relay-" + string(rune('a'+i)), BatchSize: 7})
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				result, err := relay.RunOnce(f.ctx)
				if err != nil {
					t.Error(err)
					return
				}
				if result.Claimed == 0 {
					return
				}
			}
		}()
	}
	wg.Wait()
	if len(publisher.published) != rows {
		t.Fatalf("published %d distinct rows, want %d", len(publisher.published), rows)
	}
	for id, count := range publisher.published {
		if count != 1 {
			t.Fatalf("row %s published %d times", id, count)
		}
	}

	// A live lease of another relay is respected; an expired one is reclaimed.
	leased := message(uuid.New(), messaging.RoutingKeyPaymentCreated)
	leased.ID = uuid.Must(uuid.NewV7())
	enqueue(t, f, leased)
	if _, err := f.pool.Exec(f.ctx, `UPDATE outbox_events SET lease_owner = 'other', lease_until = NOW() + INTERVAL '1 hour' WHERE id = $1`, leased.ID); err != nil {
		t.Fatal(err)
	}
	relay, _ := outbox.NewRelay(f.pool, publisher, outbox.RelayConfig{})
	if result, err := relay.RunOnce(f.ctx); err != nil || result.Claimed != 0 {
		t.Fatalf("live lease was stolen: %+v %v", result, err)
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE outbox_events SET lease_until = NOW() - INTERVAL '1 second' WHERE id = $1`, leased.ID); err != nil {
		t.Fatal(err)
	}
	if result, err := relay.RunOnce(f.ctx); err != nil || result.Published != 1 {
		t.Fatalf("expired lease not reclaimed: %+v %v", result, err)
	}
}

func TestRetentionCleanupIsBoundedIntegration(t *testing.T) {
	f := setup(t)
	now := time.Now().UTC()
	insertOutbox := func(publishedAt *time.Time, occurredAt time.Time) {
		if _, err := f.pool.Exec(f.ctx, `
			INSERT INTO outbox_events (id, aggregate_type, aggregate_id, event_type, payload, occurred_at, published_at)
			VALUES ($1, 'Payment', $2, 'PaymentCreated', '{}', $3, $4)`,
			uuid.New(), uuid.New(), occurredAt, publishedAt); err != nil {
			t.Fatal(err)
		}
	}
	old := now.Add(-8 * 24 * time.Hour)
	recent := now.Add(-time.Hour)
	for range 7 {
		insertOutbox(&old, old)
	}
	insertOutbox(nil, now.Add(-30*24*time.Hour)) // unpublished rows are never purged
	insertOutbox(nil, now.Add(-30*24*time.Hour))
	insertOutbox(&recent, recent)
	for i := range 6 {
		processedAt := now.Add(-40 * 24 * time.Hour)
		if i == 5 {
			processedAt = recent
		}
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO processed_events (consumer, event_id, processed_at) VALUES ('test', $1, $2)`, uuid.New(), processedAt); err != nil {
			t.Fatal(err)
		}
	}
	userID, familyID := uuid.New(), uuid.New()
	insertRefreshToken := func(expiresAt time.Time, suffix int) {
		if _, err := f.pool.Exec(f.ctx, `
			INSERT INTO refresh_tokens (id, user_id, token_hash, family_id, is_revoked, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			uuid.New(), userID, fmt.Sprintf("%064x", suffix), familyID, suffix == 9, expiresAt); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 7 {
		insertRefreshToken(now.Add(-15*24*time.Hour), i+1)
	}
	insertRefreshToken(now.Add(-time.Hour), 8) // expired recently; retain for replay detection
	insertRefreshToken(now.Add(time.Hour), 9)  // revoked but not expired; retain for replay detection

	cfg := outbox.RetentionConfig{BatchSize: 3, MaxBatches: 2}
	first, err := outbox.PurgeAged(f.ctx, f.pool, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if first.PublishedOutboxDeleted != 6 || first.ProcessedEventsDeleted != 5 || first.ExpiredRefreshTokensDeleted != 6 {
		t.Fatalf("first sweep = %+v, want 6 outbox, 5 processed, 6 expired tokens", first)
	}
	second, err := outbox.PurgeAged(f.ctx, f.pool, now, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if second.PublishedOutboxDeleted != 1 || second.ProcessedEventsDeleted != 0 || second.ExpiredRefreshTokensDeleted != 1 {
		t.Fatalf("second sweep = %+v, want 1 remaining outbox row and expired token", second)
	}
	var unpublished, publishedLeft, processedLeft, refreshTokensLeft int
	if err := f.pool.QueryRow(f.ctx, `
		SELECT count(*) FILTER (WHERE published_at IS NULL), count(*) FILTER (WHERE published_at IS NOT NULL),
		       (SELECT count(*) FROM processed_events),
		       (SELECT count(*) FROM refresh_tokens)
		FROM outbox_events`).Scan(&unpublished, &publishedLeft, &processedLeft, &refreshTokensLeft); err != nil {
		t.Fatal(err)
	}
	if unpublished != 2 || publishedLeft != 1 || processedLeft != 1 || refreshTokensLeft != 2 {
		t.Fatalf("left unpublished=%d published=%d processed=%d refresh_tokens=%d, want 2/1/1/2", unpublished, publishedLeft, processedLeft, refreshTokensLeft)
	}
}
