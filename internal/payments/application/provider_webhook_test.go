package application_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

type webhookVerifierStub struct {
	provider string
	event    application.WebhookEvent
	err      error
	calls    int
}

func (s *webhookVerifierStub) ProviderID() string { return s.provider }
func (s *webhookVerifierStub) VerifyAndParse(application.WebhookRequest) (application.WebhookEvent, error) {
	s.calls++
	return s.event, s.err
}

type webhookRegistryStub struct {
	verifier application.WebhookVerifier
	calls    int
}

func (s *webhookRegistryStub) Lookup(provider string) (application.WebhookVerifier, error) {
	s.calls++
	if s.verifier == nil || !strings.EqualFold(provider, s.verifier.ProviderID()) {
		return nil, application.ErrWebhookUnknownProvider
	}
	return s.verifier, nil
}

type webhookEventStoreStub struct {
	items map[string]application.WebhookOutcome
}

func (s *webhookEventStoreStub) Claim(_ context.Context, event application.WebhookEvent) (bool, error) {
	if s.items == nil {
		s.items = make(map[string]application.WebhookOutcome)
	}
	key := event.Provider + "/" + event.EventID
	if _, exists := s.items[key]; exists {
		return false, nil
	}
	s.items[key] = "PROCESSING"
	return true, nil
}

func (s *webhookEventStoreStub) Resolve(_ context.Context, event application.WebhookEvent, outcome application.WebhookOutcome) error {
	key := event.Provider + "/" + event.EventID
	if s.items[key] != "PROCESSING" {
		return fmt.Errorf("event %s was not claimed", key)
	}
	s.items[key] = outcome
	return nil
}

func newWebhookUseCase(h *harness, verifier application.WebhookVerifier, store application.WebhookEventStore) *application.ProcessProviderWebhook {
	return application.NewProcessProviderWebhook(application.WebhookProcessDeps{
		Payments: h.payments, Events: store, Registry: &webhookRegistryStub{verifier: verifier}, Tx: h.tx, Clock: h.clock,
	})
}

func prepareWebhookPayment(t *testing.T, h *harness, key string) (application.PaymentView, string) {
	t.Helper()
	view := h.mustCreate(t, alice, key)
	payment, err := h.payments.Load(context.Background(), domain.PaymentID(view.ID))
	if err != nil {
		t.Fatal(err)
	}
	ref := "pi_" + key
	if err := payment.RecordProviderIntent("stripe", ref, start.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := h.payments.Save(context.Background(), payment); err != nil {
		t.Fatal(err)
	}
	payment.MarkCommitted()
	return view, ref
}

func TestProcessProviderWebhookSettlesOnceAndDeduplicates(t *testing.T) {
	h := newHarness(t)
	view, reference := prepareWebhookPayment(t, h, "webhook-success")
	event := application.WebhookEvent{
		Provider: "stripe", EventID: "evt_success_1", EventType: "payment_intent.succeeded",
		PaymentID: domain.PaymentID(view.ID), ProviderReference: reference, Outcome: application.WebhookCompleted,
		OccurredAt: start.Add(3 * time.Second),
	}
	verifier := &webhookVerifierStub{provider: "stripe", event: event}
	store := &webhookEventStoreStub{}
	useCase := newWebhookUseCase(h, verifier, store)
	command := application.WebhookCommand{Provider: "stripe", RawBody: []byte("signed body"), Signature: "valid"}

	first, err := useCase.Execute(context.Background(), command)
	if err != nil || first.Outcome != application.WebhookCompleted {
		t.Fatalf("first settlement = %#v, %v", first, err)
	}
	if first.Provider != "stripe" || first.EventID != event.EventID {
		t.Fatalf("result identity = %#v", first)
	}

	second, err := useCase.Execute(context.Background(), command)
	if err != nil || second.Outcome != application.WebhookDuplicate {
		t.Fatalf("duplicate delivery = %#v, %v", second, err)
	}
	payment, err := h.payments.Load(context.Background(), domain.PaymentID(view.ID))
	if err != nil || payment.Status() != domain.StatusCompleted {
		t.Fatalf("settled payment = %v, %v", payment, err)
	}
	wantEvents := []string{domain.EventPaymentInitiated, domain.EventPaymentProviderIntentCreated, domain.EventPaymentCompleted}
	gotEvents := h.payments.StreamNames(domain.PaymentID(view.ID))
	if fmt.Sprint(gotEvents) != fmt.Sprint(wantEvents) {
		t.Fatalf("payment stream events = %v, want %v", gotEvents, wantEvents)
	}

	// The Java settlement service acknowledges any callback after the payment
	// leaves PENDING as ignored, including a distinct success event.
	verifier.event.EventID = "evt_success_2"
	third, err := useCase.Execute(context.Background(), command)
	if err != nil || third.Outcome != application.WebhookIgnored {
		t.Fatalf("second success event = %#v, %v", third, err)
	}
	if got := h.payments.StreamNames(domain.PaymentID(view.ID)); fmt.Sprint(got) != fmt.Sprint(wantEvents) {
		t.Fatalf("second success appended payment events: %v", got)
	}
}

func TestProcessProviderWebhookIgnoresUnknownMismatchAndHeldPayments(t *testing.T) {
	t.Run("unknown payment", func(t *testing.T) {
		h := newHarness(t)
		verifier := &webhookVerifierStub{provider: "stripe", event: application.WebhookEvent{
			EventID: "evt_unknown", EventType: "payment_intent.succeeded", PaymentID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
			ProviderReference: "pi_unknown", Outcome: application.WebhookCompleted,
		}}
		result, err := newWebhookUseCase(h, verifier, &webhookEventStoreStub{}).Execute(context.Background(), application.WebhookCommand{Provider: "stripe"})
		if err != nil || result.Outcome != application.WebhookIgnored {
			t.Fatalf("unknown payment = %#v, %v", result, err)
		}
	})

	t.Run("provider reference mismatch", func(t *testing.T) {
		h := newHarness(t)
		view, _ := prepareWebhookPayment(t, h, "webhook-mismatch")
		verifier := &webhookVerifierStub{provider: "stripe", event: application.WebhookEvent{
			EventID: "evt_mismatch", EventType: "payment_intent.succeeded", PaymentID: domain.PaymentID(view.ID),
			ProviderReference: "pi_wrong", Outcome: application.WebhookCompleted,
		}}
		result, err := newWebhookUseCase(h, verifier, &webhookEventStoreStub{}).Execute(context.Background(), application.WebhookCommand{Provider: "stripe"})
		payment, loadErr := h.payments.Load(context.Background(), domain.PaymentID(view.ID))
		if err != nil || loadErr != nil || result.Outcome != application.WebhookIgnored || payment.Status() != domain.StatusPending {
			t.Fatalf("mismatch = %#v, %v; payment=%v, %v", result, err, payment, loadErr)
		}
	})

	t.Run("held payment", func(t *testing.T) {
		h := newHarness(t)
		view := h.mustCreateHeld(t, alice, "webhook-held")
		verifier := &webhookVerifierStub{provider: "stripe", event: application.WebhookEvent{
			EventID: "evt_held", EventType: "payment_intent.succeeded", PaymentID: domain.PaymentID(view.ID),
			ProviderReference: "pi_held", Outcome: application.WebhookCompleted,
		}}
		result, err := newWebhookUseCase(h, verifier, &webhookEventStoreStub{}).Execute(context.Background(), application.WebhookCommand{Provider: "stripe"})
		if err != nil || result.Outcome != application.WebhookIgnored {
			t.Fatalf("held payment = %#v, %v", result, err)
		}
	})
}

func TestProcessProviderWebhookClipsCancellationReasonAtUTF16Boundary(t *testing.T) {
	h := newHarness(t)
	view, reference := prepareWebhookPayment(t, h, "webhook-cancel")
	reason := strings.Repeat("a", 499) + "😀" + "tail"
	verifier := &webhookVerifierStub{provider: "stripe", event: application.WebhookEvent{
		EventID: "evt_cancel", EventType: "payment_intent.payment_failed", PaymentID: domain.PaymentID(view.ID),
		ProviderReference: reference, Outcome: application.WebhookCancelled, Reason: reason, OccurredAt: start.Add(3 * time.Second),
	}}
	result, err := newWebhookUseCase(h, verifier, &webhookEventStoreStub{}).Execute(context.Background(), application.WebhookCommand{Provider: "stripe"})
	if err != nil || result.Outcome != application.WebhookCancelled {
		t.Fatalf("cancel settlement = %#v, %v", result, err)
	}
	records := h.payments.StreamRecords(domain.PaymentID(view.ID))
	event, err := domain.UnmarshalEvent(records[len(records)-1])
	if err != nil {
		t.Fatal(err)
	}
	cancelled, ok := event.(domain.PaymentCancelled)
	if !ok || cancelled.Reason != strings.Repeat("a", 499) {
		t.Fatalf("cancel reason = %q, want 499 UTF-16-safe units", cancelled.Reason)
	}
}

func TestProcessProviderWebhookChecksSizeBeforeProviderLookupAndPropagatesSignatureFailure(t *testing.T) {
	h := newHarness(t)
	registry := &webhookRegistryStub{}
	useCase := application.NewProcessProviderWebhook(application.WebhookProcessDeps{
		Payments: h.payments, Events: &webhookEventStoreStub{}, Registry: registry, Tx: h.tx, Clock: h.clock,
	})
	_, err := useCase.Execute(context.Background(), application.WebhookCommand{Provider: "unknown", RawBody: make([]byte, application.MaxWebhookBodyBytes+1)})
	if !errors.Is(err, application.ErrWebhookInvalidPayload) || registry.calls != 0 {
		t.Fatalf("oversized request = %v, provider lookups=%d", err, registry.calls)
	}

	signatureErr := errors.New("bad signature")
	verifier := &webhookVerifierStub{provider: "stripe", err: signatureErr}
	useCase = newWebhookUseCase(h, verifier, &webhookEventStoreStub{})
	_, err = useCase.Execute(context.Background(), application.WebhookCommand{Provider: "stripe"})
	if !errors.Is(err, signatureErr) {
		t.Fatalf("signature error = %v, want propagated sentinel", err)
	}
}
