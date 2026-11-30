package application_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

type providerFunc func(context.Context, application.ProviderIntentRequest) (application.ProviderIntent, error)

func (f providerFunc) ProviderID() string { return "test" }
func (f providerFunc) CreateIntent(ctx context.Context, request application.ProviderIntentRequest) (application.ProviderIntent, error) {
	return f(ctx, request)
}

func TestOpenProviderIntentCallsProviderAfterPaymentCommitAndRecordsReference(t *testing.T) {
	h := newHarness(t)
	view := h.mustCreate(t, alice, "provider-intent")
	calls := 0
	provider := providerFunc(func(_ context.Context, request application.ProviderIntentRequest) (application.ProviderIntent, error) {
		calls++
		if request.PaymentID != view.ID || request.UserID != alice.UserID || request.Money.Amount().String() != "10.00" {
			t.Fatalf("provider request = %+v", request)
		}
		loaded, err := h.payments.Load(context.Background(), view.ID)
		if err != nil || loaded.Status() != domain.StatusPending || loaded.ProjectionVersion() != 0 {
			t.Fatalf("provider called before create commit: payment=%v err=%v", loaded, err)
		}
		return application.ProviderIntent{Provider: "test", Reference: "intent-123"}, nil
	})
	uc := application.NewOpenProviderIntent(h.payments, provider, h.clock, nil)
	if err := uc.Execute(context.Background(), view.ID); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("provider calls = %d, want 1", calls)
	}
	loaded, err := h.payments.Load(context.Background(), view.ID)
	if err != nil || loaded.ProjectionVersion() != 1 {
		t.Fatalf("provider reference was not persisted: payment=%v err=%v", loaded, err)
	}
}

func TestOpenProviderIntentReturnsProviderFailureWithoutMutation(t *testing.T) {
	h := newHarness(t)
	view := h.mustCreate(t, alice, "provider-intent-failure")
	want := errors.New("provider unavailable")
	uc := application.NewOpenProviderIntent(h.payments, providerFunc(func(context.Context, application.ProviderIntentRequest) (application.ProviderIntent, error) {
		return application.ProviderIntent{}, want
	}), h.clock, nil)
	if err := uc.Execute(context.Background(), view.ID); !errors.Is(err, want) {
		t.Fatalf("provider error = %v, want %v", err, want)
	}
	loaded, err := h.payments.Load(context.Background(), view.ID)
	if err != nil || loaded.ProjectionVersion() != 0 || loaded.Status() != domain.StatusPending {
		t.Fatalf("provider failure mutated payment: payment=%v err=%v", loaded, err)
	}
}
