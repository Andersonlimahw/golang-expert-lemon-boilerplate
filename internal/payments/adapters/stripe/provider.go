// Package stripe provides the outbound Stripe PaymentIntent adapter.
package stripe

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/internal/outbound"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/resilience"
	stripeapi "github.com/stripe/stripe-go/v87"
)

const (
	ProviderID = "stripe"
	APIKeyEnv  = "STRIPE_API_KEY"
	BaseURLEnv = "STRIPE_BASE_URL"
	APIPath    = "/v1/payment_intents"

	DefaultBaseURL = "http://localhost:12111"
	localAPIKey    = "sk_test_local"
)

var (
	ErrUnavailable    = errors.New("stripe provider unavailable")
	ErrInvalidRequest = errors.New("invalid stripe intent request")
)

// Config contains only outbound API settings. Webhook verification is owned by
// the separate payments/adapters/webhook/stripe package.
type Config struct {
	BaseURL        string
	APIKey         string
	ConnectTimeout time.Duration
	ReadTimeout    time.Duration
}

// ConfigFromEnv reads the reference-compatible local defaults. Production
// requires an explicit API key and HTTPS endpoint.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	env := strings.ToLower(strings.TrimSpace(getenv(resilience.EnvVar)))
	if _, err := resilience.ProfileConfig(env); err != nil {
		return Config{}, err
	}
	production := env == resilience.ProfileProduction
	baseURL := strings.TrimSpace(getenv(BaseURLEnv))
	if baseURL == "" {
		if production {
			return Config{}, fmt.Errorf("%s is required in production", BaseURLEnv)
		}
		baseURL = DefaultBaseURL
	}
	key := strings.TrimSpace(getenv(APIKeyEnv))
	if key == "" {
		if production {
			return Config{}, fmt.Errorf("%s is required in production", APIKeyEnv)
		}
		key = localAPIKey
	}
	baseURL, err := outbound.ParseBaseURL(BaseURLEnv, baseURL, production)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{BaseURL: baseURL, APIKey: key, ConnectTimeout: 300 * time.Millisecond, ReadTimeout: 3 * time.Second}
	switch env {
	case resilience.ProfileLocal:
		cfg.ConnectTimeout = 500 * time.Millisecond
		cfg.ReadTimeout = 5 * time.Second
	case resilience.ProfileProduction:
		cfg.ConnectTimeout = 200 * time.Millisecond
		cfg.ReadTimeout = 2 * time.Second
	}
	return cfg, nil
}

// Client implements the application PSP port using Stripe's official Go SDK.
type Client struct {
	client *stripeapi.Client
}

var _ application.PaymentProvider = (*Client)(nil)

func New(cfg Config) (*Client, error) {
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	if cfg.APIKey == "" {
		return nil, errors.New("stripe: API key is required")
	}
	baseURL, err := outbound.ParseBaseURL("stripe base URL", cfg.BaseURL, false)
	if err != nil {
		return nil, err
	}
	if cfg.ConnectTimeout <= 0 || cfg.ReadTimeout <= 0 || cfg.ReadTimeout < cfg.ConnectTimeout {
		return nil, errors.New("stripe: connect and read timeouts must be positive, with read timeout at least connect timeout")
	}
	httpClient := outbound.NewHTTPClient(cfg.ConnectTimeout, 4)
	transport := httpClient.Transport.(*http.Transport)
	transport.ResponseHeaderTimeout = cfg.ReadTimeout
	httpClient.Timeout = cfg.ReadTimeout
	backends := stripeapi.NewBackendsWithConfig(&stripeapi.BackendConfig{
		URL:               stripeapi.String(baseURL),
		HTTPClient:        httpClient,
		MaxNetworkRetries: stripeapi.Int64(0),
	})
	return &Client{client: stripeapi.NewClient(cfg.APIKey, stripeapi.WithBackends(backends))}, nil
}

func (c *Client) ProviderID() string { return ProviderID }

func (c *Client) CreateIntent(ctx context.Context, request application.ProviderIntentRequest) (application.ProviderIntent, error) {
	if ctx == nil || request.PaymentID == "" || request.Money.IsZero() {
		return application.ProviderIntent{}, ErrInvalidRequest
	}
	amount, err := stripeMinorUnits(request)
	if err != nil {
		return application.ProviderIntent{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	params := &stripeapi.PaymentIntentCreateParams{
		Amount:   stripeapi.Int64(amount),
		Currency: stripeapi.String(strings.ToLower(request.Money.Currency().String())),
		Metadata: map[string]string{"payment_id": string(request.PaymentID)},
		AutomaticPaymentMethods: &stripeapi.PaymentIntentCreateAutomaticPaymentMethodsParams{
			Enabled: stripeapi.Bool(true),
		},
	}
	if request.Description != "" {
		params.Description = stripeapi.String(request.Description)
	}
	params.SetIdempotencyKey(string(request.PaymentID))
	intent, err := c.client.V1PaymentIntents.Create(ctx, params)
	if err != nil {
		if ctx.Err() != nil {
			return application.ProviderIntent{}, ctx.Err()
		}
		// Do not propagate SDK errors: they can include request diagnostics.
		return application.ProviderIntent{}, ErrUnavailable
	}
	if intent == nil || strings.TrimSpace(intent.ID) == "" {
		return application.ProviderIntent{}, ErrUnavailable
	}
	status := ""
	if intent.Status != "" {
		status = string(intent.Status)
	}
	return application.ProviderIntent{Provider: ProviderID, Reference: intent.ID, ProviderStatus: status}, nil
}

// stripeMinorUnits follows the pinned Java adapter's scale-two convention,
// except for its explicit zero-decimal currency list.
func stripeMinorUnits(request application.ProviderIntentRequest) (int64, error) {
	minor := request.Money.Amount().MinorUnits()
	if zeroDecimal(request.Money.Currency().String()) {
		if minor%100 != 0 {
			return 0, errors.New("amount cannot be represented in zero-decimal currency")
		}
		minor /= 100
	}
	if minor > math.MaxInt64 {
		return 0, errors.New("amount exceeds Stripe integer range")
	}
	return int64(minor), nil
}

func zeroDecimal(currency string) bool {
	switch strings.ToLower(currency) {
	case "bif", "clp", "djf", "gnf", "jpy", "kmf", "krw", "mga", "pyg", "rwf", "ugx", "vnd", "vuv", "xaf", "xof", "xpf":
		return true
	default:
		return false
	}
}
