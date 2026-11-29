package fraud

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/internal/wiremocktest"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/resilience"
)

const fraudTestPaymentID = "9d392ba4-041d-40c3-a22d-500650fe7a6f"

func TestConfigFromEnvRejectsUnknownProfile(t *testing.T) {
	if _, err := ConfigFromEnv(func(key string) string {
		if key == resilience.EnvVar {
			return "prodution"
		}
		return ""
	}); err == nil {
		t.Fatal("unknown environment profile was silently accepted")
	}
}

func TestScreenClearDecisionAndProviderRequest(t *testing.T) {
	server := wiremocktest.Start(t, "fraud-clear.json")
	client := newTestClient(t, server.BaseURL)
	request := screeningRequest(t, "10.25", "USD")
	decision, err := client.Screen(context.Background(), request)
	if err != nil || decision.Outcome != domain.ScreeningClear {
		t.Fatalf("Screen = %+v, %v; want CLEAR", decision, err)
	}
	requests := server.Find(t, `{"method":"POST","url":"/v1/screenings"}`)
	if len(requests) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(requests))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(requests[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	if body["paymentId"] != fraudTestPaymentID || body["userId"] != "7f8a96e8-e6f8-4b3b-9b82-78333934d660" || fmt.Sprint(body["amount"]) != "10.25" || body["currency"] != "USD" {
		t.Fatalf("provider body = %s", requests[0].Body)
	}
	if got := requests[0].Headers[IdempotencyKeyHeader]; got != fraudTestPaymentID {
		t.Fatalf("idempotency key = %#v", got)
	}
}

func TestScreenDeclinesExplicit422AndHoldsUnknownDecision(t *testing.T) {
	t.Run("explicit decline", func(t *testing.T) {
		server := wiremocktest.Start(t, "fraud-decline.json")
		client := newTestClient(t, server.BaseURL)
		decision, err := client.Screen(context.Background(), screeningRequest(t, "4001.00", "USD"))
		if err != nil || decision.Outcome != domain.ScreeningDecline || decision.Reason != "Synthetic local decline for amount 4001.00" {
			t.Fatalf("Screen = %+v, %v", decision, err)
		}
	})
	t.Run("unrecognized decision", func(t *testing.T) {
		server := wiremocktest.Start(t, "fraud-under-review.json")
		client := newTestClient(t, server.BaseURL)
		decision, err := client.Screen(context.Background(), screeningRequest(t, "5000.00", "USD"))
		if err != nil || decision.Outcome != domain.ScreeningUnavailable || decision.Reason != ReasonUnexpected {
			t.Fatalf("Screen = %+v, %v; want fail-closed under review", decision, err)
		}
	})
}

func TestScreenRetriesTransientProviderFailureThenHolds(t *testing.T) {
	server := wiremocktest.Start(t, "fraud-unavailable.json")
	cfg := resilience.DefaultConfig()
	cfg.MaxAttempts = 2
	cfg.WaitDuration = 0
	cfg.SlidingWindowSize = 2
	cfg.MinimumCalls = 2
	cfg.Timeout = time.Second
	policy, err := resilience.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := New(Config{BaseURL: server.BaseURL, ConnectTimeout: 500 * time.Millisecond}, policy, nil)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := provider.Screen(context.Background(), screeningRequest(t, "4002.00", "USD"))
	if err != nil || decision.Outcome != domain.ScreeningUnavailable || decision.Reason != ReasonExhausted {
		t.Fatalf("Screen = %+v, %v; want safe unavailable fallback", decision, err)
	}
	if got := server.Count(t, `{"method":"POST","url":"/v1/screenings"}`); got != 2 {
		t.Fatalf("transient provider calls = %d, want 2", got)
	}
}

func newTestClient(t *testing.T, endpoint string) *Client {
	t.Helper()
	cfg := resilience.DefaultConfig()
	cfg.MaxAttempts = 1
	cfg.SlidingWindowSize = 1
	cfg.MinimumCalls = 1
	cfg.Timeout = 2 * time.Second
	policy, err := resilience.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(Config{BaseURL: endpoint, ConnectTimeout: 500 * time.Millisecond}, policy, nil)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func screeningRequest(t *testing.T, amount, currency string) application.ScreeningRequest {
	t.Helper()
	money, err := domain.NewMoney(amount, currency)
	if err != nil {
		t.Fatal(err)
	}
	return application.ScreeningRequest{
		PaymentID: domain.PaymentID(fraudTestPaymentID),
		UserID:    domain.UserID("7f8a96e8-e6f8-4b3b-9b82-78333934d660"),
		Money:     money,
	}
}
