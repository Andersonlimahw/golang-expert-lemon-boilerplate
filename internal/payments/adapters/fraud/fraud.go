// Package fraud is the HTTP adapter for the fraud screening provider. It
// implements application.FraudScreening against the reference's provider
// contract: POST /v1/screenings with an Idempotency-Key equal to the payment
// id and a JSON body {paymentId, userId, amount, currency}; the response is
// {outcome: CLEAR|DECLINED, reason?}.
package fraud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/internal/outbound"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/resilience"
)

// Provider contract.
const (
	ScreeningPath        = "/v1/screenings"
	IdempotencyKeyHeader = "Idempotency-Key"
)

// Configuration.
const (
	EnvBaseURL = "FRAUD_SCREENING_BASE_URL"
	// DefaultBaseURL is the Compose debug overlay's loopback port.
	DefaultBaseURL = "http://localhost:18090"
)

// Reasons recorded on the held-for-review event (internal, never returned to
// clients). Same meaning as the reference's fallback messages.
const (
	ReasonExhausted     = "Fraud screening unavailable after retrying transient failures. Payment is under review and is not approved."
	ReasonBulkheadFull  = "Fraud screening bulkhead is full. The call was not sent to the provider. Payment is under review and is not approved."
	ReasonCircuitOpen   = "Fraud screening circuit is open. Call was short-circuited without contacting the provider. Payment is under review and is not approved."
	ReasonUnexpected    = "Fraud screening did not return a usable decision. Payment is under review and is not approved."
	DefaultDeclineCause = "Fraud provider declined the payment"
)

// Config is the provider endpoint.
type Config struct {
	BaseURL        string
	ConnectTimeout time.Duration
}

// ConfigFromEnv reads FRAUD_SCREENING_BASE_URL. In production
// (PAYMENTS_ENV=production) it is required and must use https; elsewhere it
// defaults to the local stub. Connect timeouts follow the reference
// profiles: 300ms default, 500ms local, 200ms production.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	env := strings.ToLower(strings.TrimSpace(getenv(resilience.EnvVar)))
	if _, err := resilience.ProfileConfig(env); err != nil {
		return Config{}, err
	}
	production := env == resilience.ProfileProduction
	raw := strings.TrimSpace(getenv(EnvBaseURL))
	if raw == "" {
		if production {
			return Config{}, fmt.Errorf("%s is required in production", EnvBaseURL)
		}
		raw = DefaultBaseURL
	}
	baseURL, err := outbound.ParseBaseURL(EnvBaseURL, raw, production)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{BaseURL: baseURL, ConnectTimeout: 300 * time.Millisecond}
	switch env {
	case resilience.ProfileLocal:
		cfg.ConnectTimeout = 500 * time.Millisecond
	case resilience.ProfileProduction:
		cfg.ConnectTimeout = 200 * time.Millisecond
	}
	return cfg, nil
}

// Client screens payments over HTTP through a resilience policy.
type Client struct {
	endpoint string
	http     *http.Client
	policy   *resilience.Policy
	logger   *slog.Logger
}

var _ application.FraudScreening = (*Client)(nil)

// New builds the adapter. The connect timeout must not exceed the policy's
// per-attempt timeout. A nil logger discards logs.
func New(cfg Config, policy *resilience.Policy, logger *slog.Logger) (*Client, error) {
	if policy == nil {
		return nil, errors.New("fraud: resilience policy is required")
	}
	baseURL, err := outbound.ParseBaseURL("fraud screening base URL", cfg.BaseURL, false)
	if err != nil {
		return nil, err
	}
	if cfg.ConnectTimeout <= 0 || cfg.ConnectTimeout > policy.Config().Timeout {
		return nil, fmt.Errorf("fraud: connect timeout must be positive and at most the time limiter timeout %s",
			policy.Config().Timeout)
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Client{
		endpoint: baseURL + ScreeningPath,
		http:     outbound.NewHTTPClient(cfg.ConnectTimeout, policy.Config().MaxConcurrentCalls),
		policy:   policy,
		logger:   logger,
	}, nil
}

type providerRequest struct {
	PaymentID string      `json:"paymentId"`
	UserID    string      `json:"userId"`
	Amount    json.Number `json:"amount"`
	Currency  string      `json:"currency"`
}

type providerResponse struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

// Screen always returns an explicit decision and a nil error: CLEAR or
// DECLINED from the provider, otherwise UNAVAILABLE with a reason (timeouts,
// 408/429/5xx after retries, I/O, open circuit, full bulkhead, unusable
// responses). Call it outside any database transaction.
func (c *Client) Screen(ctx context.Context, request application.ScreeningRequest) (domain.ScreeningDecision, error) {
	body, err := json.Marshal(providerRequest{
		PaymentID: string(request.PaymentID),
		UserID:    string(request.UserID),
		Amount:    json.Number(request.Money.Amount().String()),
		Currency:  request.Money.Currency().String(),
	})
	if err != nil {
		c.logger.Error("fraud screening request could not be encoded", "payment_id", request.PaymentID)
		return domain.ScreeningNotAvailable(ReasonUnexpected), nil
	}
	decision, err := resilience.Execute(ctx, c.policy, func(ctx context.Context) (domain.ScreeningDecision, error) {
		return c.exchange(ctx, request.PaymentID, body)
	})
	if err != nil {
		return c.fallback(request.PaymentID, err), nil
	}
	return decision, nil
}

func (c *Client) exchange(ctx context.Context, paymentID domain.PaymentID, body []byte) (domain.ScreeningDecision, error) {
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return domain.ScreeningDecision{}, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json")
	httpRequest.Header.Set(IdempotencyKeyHeader, string(paymentID))
	response, err := outbound.Do(ctx, c.http, httpRequest)
	if err != nil {
		return domain.ScreeningDecision{}, err
	}
	return c.interpret(paymentID, response)
}

// interpret maps a response. 408/429/5xx are transient errors (retried,
// breaker failures). An explicit decline (422 or 2xx with DECLINED) and any
// other 4xx are normal returns: never retried, never breaker failures.
func (c *Client) interpret(paymentID domain.PaymentID, response outbound.Response) (domain.ScreeningDecision, error) {
	status := &resilience.StatusError{Code: response.Status}
	if status.Transient() {
		return domain.ScreeningDecision{}, status
	}
	decision, ok := decisionFromBody(response.Body)
	if response.Status >= 400 {
		if response.Status == http.StatusUnprocessableEntity && ok && decision.Outcome == domain.ScreeningDecline {
			return decision, nil
		}
		c.logger.Error("fraud provider returned a client error without an explicit decline",
			"payment_id", paymentID, "status", response.Status)
		return domain.ScreeningNotAvailable(ReasonUnexpected), nil
	}
	if response.Status < 200 || response.Status > 299 || !ok {
		c.logger.Error("fraud provider returned no usable decision", "payment_id", paymentID, "status", response.Status)
		return domain.ScreeningNotAvailable(ReasonUnexpected), nil
	}
	return decision, nil
}

func decisionFromBody(body []byte) (domain.ScreeningDecision, bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return domain.ScreeningDecision{}, false
	}
	var parsed providerResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return domain.ScreeningDecision{}, false
	}
	switch strings.ToUpper(strings.TrimSpace(parsed.Outcome)) {
	case "CLEAR":
		return domain.ScreeningCleared(), true
	case "DECLINED":
		reason := strings.TrimSpace(parsed.Reason)
		if reason == "" {
			reason = DefaultDeclineCause
		}
		return domain.ScreeningDeclined(reason), true
	default:
		return domain.ScreeningDecision{}, false
	}
}

func (c *Client) fallback(paymentID domain.PaymentID, err error) domain.ScreeningDecision {
	switch {
	case errors.Is(err, resilience.ErrBulkheadFull):
		c.logger.Warn("fraud screening bulkhead is full", "payment_id", paymentID)
		return domain.ScreeningNotAvailable(ReasonBulkheadFull)
	case errors.Is(err, resilience.ErrCircuitOpen):
		c.logger.Warn("fraud screening short-circuited", "payment_id", paymentID)
		return domain.ScreeningNotAvailable(ReasonCircuitOpen)
	case resilience.Retryable(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		c.logger.Warn("fraud screening unavailable", "payment_id", paymentID, "err", err)
		return domain.ScreeningNotAvailable(ReasonExhausted)
	default:
		c.logger.Error("fraud screening failed unexpectedly", "payment_id", paymentID, "err", err)
		return domain.ScreeningNotAvailable(ReasonUnexpected)
	}
}
