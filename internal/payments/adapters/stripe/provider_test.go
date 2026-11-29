package stripe

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/internal/wiremocktest"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

const testPaymentID = "9d392ba4-041d-40c3-a22d-500650fe7a6f"

func TestCreateIntentUsesStripeContractAndIdempotency(t *testing.T) {
	server := wiremocktest.Start(t, "psp-payment-intent.json")
	client, err := New(Config{
		BaseURL:        server.BaseURL,
		APIKey:         "sk_test_wiremock_only",
		ConnectTimeout: 500 * time.Millisecond,
		ReadTimeout:    3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	money, err := domain.NewMoney("10.25", "USD")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := client.CreateIntent(context.Background(), application.ProviderIntentRequest{
		PaymentID:   domain.PaymentID(testPaymentID),
		UserID:      domain.UserID("7f8a96e8-e6f8-4b3b-9b82-78333934d660"),
		Money:       money,
		Description: "order-42",
	})
	if err != nil {
		t.Fatalf("CreateIntent: %v; requests: %+v", err, server.Find(t, `{"method":"POST"}`))
	}
	if intent.Provider != ProviderID || intent.Reference != "pi_local_"+testPaymentID || intent.ProviderStatus != "requires_payment_method" {
		t.Fatalf("intent = %+v", intent)
	}
	requests := server.Find(t, `{"method":"POST","url":"/v1/payment_intents"}`)
	if len(requests) != 1 {
		t.Fatalf("Stripe requests = %d, want 1", len(requests))
	}
	request := requests[0]
	if !strings.Contains(request.Body, "amount=1025") || !strings.Contains(request.Body, "currency=usd") ||
		!strings.Contains(request.Body, "metadata[payment_id]="+testPaymentID) ||
		!strings.Contains(request.Body, "automatic_payment_methods[enabled]=true") ||
		!strings.Contains(request.Body, "description=order-42") {
		t.Fatalf("Stripe form body missing contract fields: %s", request.Body)
	}
	if got := request.Headers["Authorization"]; got == nil || !strings.Contains(strings.ToLower(got.(string)), "bearer sk_test_wiremock_only") {
		t.Fatalf("authorization header = %#v", got)
	}
	if got := request.Headers["Idempotency-Key"]; got == nil || got.(string) != testPaymentID {
		t.Fatalf("idempotency key = %#v", got)
	}
}

func TestCreateIntentHidesStripeDiagnostics(t *testing.T) {
	server := wiremocktest.Start(t, "psp-unauthorized.json")
	client, err := New(Config{BaseURL: server.BaseURL, APIKey: "sk_test_dummy", ConnectTimeout: time.Second, ReadTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	money, _ := domain.NewMoney("1.00", "USD")
	_, err = client.CreateIntent(context.Background(), application.ProviderIntentRequest{
		PaymentID: domain.PaymentID(testPaymentID),
		Money:     money,
	})
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "Missing credentials") || strings.Contains(err.Error(), "sk_test_dummy") {
		t.Fatalf("provider error = %v, want sanitized ErrUnavailable", err)
	}
}

func TestStripeZeroDecimalAmountMatchesReference(t *testing.T) {
	for _, test := range []struct {
		currency string
		amount   string
		want     int64
	}{
		{currency: "JPY", amount: "1.00", want: 1},
		{currency: "USD", amount: "1.00", want: 100},
	} {
		money, err := domain.NewMoney(test.amount, test.currency)
		if err != nil {
			t.Fatal(err)
		}
		got, err := stripeMinorUnits(application.ProviderIntentRequest{Money: money})
		if err != nil || got != test.want {
			t.Errorf("%s %s minor units = %d, %v; want %d", test.amount, test.currency, got, err, test.want)
		}
	}
	money, err := domain.NewMoney("1.01", "JPY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stripeMinorUnits(application.ProviderIntentRequest{Money: money}); err == nil {
		t.Fatal("fractional zero-decimal currency was accepted")
	}
}

func TestConfigFromEnvProfiles(t *testing.T) {
	values := map[string]string{"PAYMENTS_ENV": "local"}
	cfg, err := ConfigFromEnv(func(key string) string { return values[key] })
	if err != nil || cfg.BaseURL != DefaultBaseURL || cfg.APIKey != localAPIKey || cfg.ConnectTimeout != 500*time.Millisecond || cfg.ReadTimeout != 5*time.Second {
		t.Fatalf("local config = %+v, %v", cfg, err)
	}
	values["PAYMENTS_ENV"] = "production"
	if _, err := ConfigFromEnv(func(key string) string { return values[key] }); err == nil {
		t.Fatal("production config without key/base URL was accepted")
	}
	values[BaseURLEnv] = "https://api.stripe.com"
	values[APIKeyEnv] = "test-key"
	cfg, err = ConfigFromEnv(func(key string) string { return values[key] })
	if err != nil || cfg.BaseURL != "https://api.stripe.com" || cfg.ConnectTimeout != 200*time.Millisecond {
		t.Fatalf("production config = %+v, %v", cfg, err)
	}
	values[BaseURLEnv] = "http://api.stripe.com"
	if _, err := ConfigFromEnv(func(key string) string { return values[key] }); err == nil {
		t.Fatal("production config accepted http")
	}
	values["PAYMENTS_ENV"] = "prodution"
	if _, err := ConfigFromEnv(func(key string) string { return values[key] }); err == nil {
		t.Fatal("unknown environment profile was silently accepted")
	}
}
