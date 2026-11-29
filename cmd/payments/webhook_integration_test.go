package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	paypg "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/postgres"
	webhookadapter "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/webhook"
	stripewebhook "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/webhook/stripe"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

const testWebhookSecret = "whsec_payments_test"

func stripeSignature(secret string, timestamp int64, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "%d.%s", timestamp, body)
	return fmt.Sprintf("t=%d,v1=%s", timestamp, hex.EncodeToString(mac.Sum(nil)))
}

func paymentWithStripeIntent(t *testing.T, a *api, pool *pgxpool.Pool) (string, string, string) {
	t.Helper()
	clientIP := uniqueIP()
	access, _ := a.mustLogin(clientIP, uniqueEmail("WebhookOwner"))
	created := a.call(http.MethodPost, "/api/v1/payments", clientIP,
		`{"amount":10.25,"currency":"BRL","description":"webhook integration"}`,
		"Authorization", "Bearer "+access, "Idempotency-Key", "webhook-payment-"+fmt.Sprint(time.Now().UnixNano()))
	if created.code != http.StatusCreated {
		t.Fatalf("webhook payment create = %d %v", created.code, created.body)
	}
	paymentID, ok := created.body["id"].(string)
	if !ok || paymentID == "" {
		t.Fatalf("payment id = %#v", created.body["id"])
	}
	var reference string
	if err := pool.QueryRow(context.Background(), "SELECT provider_reference FROM payments WHERE id=$1::uuid", paymentID).Scan(&reference); err != nil {
		t.Fatal(err)
	}
	if reference == "" {
		t.Fatal("payment has no Stripe provider reference")
	}
	return paymentID, reference, clientIP
}

func TestStripeWebhookSettlementDeduplicationAndIgnoredOutcomesIntegration(t *testing.T) {
	a, pool, _, _ := newPaymentsTestAPI(t)
	paymentID, reference, ip := paymentWithStripeIntent(t, a, pool)
	post := func(eventID, eventType, providerReference, targetPayment string) response {
		timestamp := time.Now().Unix()
		body := fmt.Sprintf(`{"id":%q,"type":%q,"created":%d,"data":{"object":{"id":%q,"metadata":{"payment_id":%q}}}}`,
			eventID, eventType, timestamp, providerReference, targetPayment)
		return a.call(http.MethodPost, "/api/v1/webhooks/payments/stripe", ip, body,
			"Stripe-Signature", stripeSignature(testWebhookSecret, timestamp, body))
	}

	unknownProvider := a.call(http.MethodPost, "/api/v1/webhooks/payments/missing", ip, `{}`)
	if unknownProvider.code != http.StatusNotFound {
		t.Fatalf("unknown provider = %d %v, want 404", unknownProvider.code, unknownProvider.body)
	}

	badSignatureBody := `{"id":"evt_bad_signature","type":"payment_intent.succeeded"}`
	badSignature := a.call(http.MethodPost, "/api/v1/webhooks/payments/stripe", ip, badSignatureBody,
		"Stripe-Signature", "t=1,v1=bad")
	if badSignature.code != http.StatusBadRequest {
		t.Fatalf("invalid signature = %d %v, want 400", badSignature.code, badSignature.body)
	}

	unknownEvent := post("evt_unknown_type", "customer.updated", reference, paymentID)
	if unknownEvent.code != http.StatusOK || unknownEvent.body["outcome"] != string(application.WebhookIgnored) {
		t.Fatalf("unknown event = %d %v, want 200 IGNORED", unknownEvent.code, unknownEvent.body)
	}
	mismatch := post("evt_mismatched_reference", "payment_intent.succeeded", "pi_other", paymentID)
	if mismatch.code != http.StatusOK || mismatch.body["outcome"] != string(application.WebhookIgnored) {
		t.Fatalf("reference mismatch = %d %v, want 200 IGNORED", mismatch.code, mismatch.body)
	}

	success := post("evt_payment_success", "payment_intent.succeeded", reference, paymentID)
	if success.code != http.StatusOK || success.body["outcome"] != string(application.WebhookCompleted) {
		t.Fatalf("success settlement = %d %v, want 200 COMPLETED", success.code, success.body)
	}
	duplicate := post("evt_payment_success", "payment_intent.succeeded", reference, paymentID)
	if duplicate.code != http.StatusOK || duplicate.body["outcome"] != string(application.WebhookDuplicate) {
		t.Fatalf("duplicate settlement = %d %v, want 200 DUPLICATE", duplicate.code, duplicate.body)
	}
	secondSuccess := post("evt_payment_success_2", "payment_intent.succeeded", reference, paymentID)
	if secondSuccess.code != http.StatusOK || secondSuccess.body["outcome"] != string(application.WebhookIgnored) {
		t.Fatalf("second distinct success = %d %v, want 200 IGNORED", secondSuccess.code, secondSuccess.body)
	}

	var status string
	if err := pool.QueryRow(context.Background(), "SELECT status FROM payments WHERE id=$1::uuid", paymentID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "COMPLETED" {
		t.Fatalf("payment status = %s, want COMPLETED", status)
	}
	var completedRows int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM payment_provider_events WHERE provider='stripe' AND payment_id=$1::uuid AND outcome='COMPLETED'`, paymentID).Scan(&completedRows); err != nil {
		t.Fatal(err)
	}
	if completedRows != 1 {
		t.Fatalf("settlement event rows = %d, want one completed claim", completedRows)
	}

	owner, _ := a.mustLogin(uniqueIP(), uniqueEmail("WebhookHeld"))
	held := a.call(http.MethodPost, "/api/v1/payments", uniqueIP(), `{"amount":5000,"currency":"BRL"}`,
		"Authorization", "Bearer "+owner, "Idempotency-Key", "webhook-held-"+fmt.Sprint(time.Now().UnixNano()))
	if held.code != http.StatusCreated || held.body["status"] != "UNDER_REVIEW" {
		t.Fatalf("held payment seed = %d %v", held.code, held.body)
	}
	heldEvent := post("evt_held_payment", "payment_intent.succeeded", "pi_held", held.body["id"].(string))
	if heldEvent.code != http.StatusOK || heldEvent.body["outcome"] != string(application.WebhookIgnored) {
		t.Fatalf("held payment callback = %d %v, want 200 IGNORED", heldEvent.code, heldEvent.body)
	}

	cancelledPaymentID, cancelledReference, _ := paymentWithStripeIntent(t, a, pool)
	cancelledEvent := post("evt_payment_failed", "payment_intent.payment_failed", cancelledReference, cancelledPaymentID)
	if cancelledEvent.code != http.StatusOK || cancelledEvent.body["outcome"] != string(application.WebhookCancelled) {
		t.Fatalf("failure settlement = %d %v, want 200 CANCELLED", cancelledEvent.code, cancelledEvent.body)
	}
	var cancelledStatus string
	if err := pool.QueryRow(context.Background(), "SELECT status FROM payments WHERE id=$1::uuid", cancelledPaymentID).Scan(&cancelledStatus); err != nil {
		t.Fatal(err)
	}
	if cancelledStatus != "CANCELLED" {
		t.Fatalf("payment status after failure = %s, want CANCELLED", cancelledStatus)
	}
}

type resolveFailureEventStore struct {
	delegate application.WebhookEventStore
}

func (s resolveFailureEventStore) Claim(ctx context.Context, event application.WebhookEvent) (bool, error) {
	return s.delegate.Claim(ctx, event)
}

func (s resolveFailureEventStore) Resolve(ctx context.Context, event application.WebhookEvent, outcome application.WebhookOutcome) error {
	if err := s.delegate.Resolve(ctx, event, outcome); err != nil {
		return err
	}
	return fmt.Errorf("injected provider-event resolution failure")
}

func TestStripeWebhookSettlementAndDedupeRollBackTogetherIntegration(t *testing.T) {
	a, pool, _, _ := newPaymentsTestAPI(t)
	paymentID, reference, _ := paymentWithStripeIntent(t, a, pool)
	eventID := "evt_rollback"
	timestamp := time.Now().Unix()
	body := fmt.Sprintf(`{"id":%q,"type":"payment_intent.succeeded","created":%d,"data":{"object":{"id":%q,"metadata":{"payment_id":%q}}}}`,
		eventID, timestamp, reference, paymentID)
	verifier, err := stripewebhook.NewVerifier(testWebhookSecret)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := webhookadapter.NewRegistry(verifier)
	if err != nil {
		t.Fatal(err)
	}
	eventRegistry := eventstore.NewRegistry()
	if err := paypg.RegisterEvents(eventRegistry); err != nil {
		t.Fatal(err)
	}
	process := application.NewProcessProviderWebhook(application.WebhookProcessDeps{
		Payments: paypg.NewRepository(pool, eventstore.New(eventRegistry)),
		Events:   resolveFailureEventStore{delegate: paypg.NewProviderEventStore()},
		Registry: registry,
		Tx:       postgres.NewTransactor(pool),
		Clock:    paymentsClock{},
	})
	_, err = process.Execute(context.Background(), application.WebhookCommand{
		Provider: "stripe", RawBody: []byte(body), Signature: stripeSignature(testWebhookSecret, timestamp, body),
	})
	if err == nil {
		t.Fatal("expected resolution failure")
	}
	var status string
	if err := pool.QueryRow(context.Background(), "SELECT status FROM payments WHERE id=$1::uuid", paymentID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "PENDING" {
		t.Fatalf("payment status after rollback = %s, want PENDING", status)
	}
	var eventRows int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM payment_provider_events WHERE provider='stripe' AND event_id=$1", eventID).Scan(&eventRows); err != nil {
		t.Fatal(err)
	}
	if eventRows != 0 {
		t.Fatalf("provider event rows after rollback = %d, want 0", eventRows)
	}
}

func TestStripeWebhookConcurrentDeliverySettlesOnceIntegration(t *testing.T) {
	a, pool, _, _ := newPaymentsTestAPI(t)
	paymentID, reference, ip := paymentWithStripeIntent(t, a, pool)
	const deliveries = 8
	eventID := "evt_concurrent_delivery"
	timestamp := time.Now().Unix()
	body := fmt.Sprintf(`{"id":%q,"type":"payment_intent.succeeded","created":%d,"data":{"object":{"id":%q,"metadata":{"payment_id":%q}}}}`,
		eventID, timestamp, reference, paymentID)
	signature := stripeSignature(testWebhookSecret, timestamp, body)
	start := make(chan struct{})
	responses := make(chan response, deliveries)
	var workers sync.WaitGroup
	workers.Add(deliveries)
	for range deliveries {
		go func() {
			defer workers.Done()
			<-start
			responses <- a.call(http.MethodPost, "/api/v1/webhooks/payments/stripe", ip, body,
				"Stripe-Signature", signature)
		}()
	}
	close(start)
	workers.Wait()
	close(responses)

	completed, duplicate := 0, 0
	for got := range responses {
		if got.code != http.StatusOK {
			t.Fatalf("concurrent delivery = %d %v, want 200", got.code, got.body)
		}
		switch got.body["outcome"] {
		case string(application.WebhookCompleted):
			completed++
		case string(application.WebhookDuplicate):
			duplicate++
		default:
			t.Fatalf("concurrent delivery outcome = %v", got.body["outcome"])
		}
	}
	if completed != 1 || duplicate != deliveries-1 {
		t.Fatalf("outcomes = %d completed, %d duplicate; want 1 and %d", completed, duplicate, deliveries-1)
	}
	var status string
	if err := pool.QueryRow(context.Background(), "SELECT status FROM payments WHERE id=$1::uuid", paymentID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "COMPLETED" {
		t.Fatalf("payment status = %s, want COMPLETED", status)
	}
	var eventRows int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM payment_provider_events WHERE provider='stripe' AND event_id=$1", eventID).Scan(&eventRows); err != nil {
		t.Fatal(err)
	}
	if eventRows != 1 {
		t.Fatalf("provider event rows = %d, want one atomic claim", eventRows)
	}
}
