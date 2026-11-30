package main

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	identitydomain "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
	notificationpostgres "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/adapters/postgres"
	paymentcache "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/cache"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/fraud"
	paypg "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/ratelimit"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/stripe"
	webhookadapter "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/webhook"
	stripewebhook "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/webhook/stripe"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	paymentsweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/web"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/id"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/resilience"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
)

const defaultPaymentWriteRateLimit = 120

type paymentsModule struct {
	handlers        *paymentsweb.Handlers
	historyHandlers *paymentsweb.HistoryHandlers
	webhookHandlers *paymentsweb.WebhookHandlers
	store           *eventstore.Store
	cacheCollector  prometheus.Collector
}

// newPaymentsModule wires the payment domain/application use cases to the
// shared PostgreSQL and Redis clients and local/production provider settings.
func newPaymentsModule(
	pool *pgxpool.Pool,
	redisClient *redis.Client,
	verifier sharedweb.TokenVerifier,
	getenv func(string) string,
	store *eventstore.Store,
	writeLimiter *ratelimit.Limiter,
) (*paymentsModule, error) {
	if store == nil {
		var err error
		store, err = newEventStore()
		if err != nil {
			return nil, err
		}
	}
	repository := paypg.NewRepository(pool, store)
	queries := paypg.NewQueries(pool)
	idempotency := paypg.NewIdempotencyStore(pool, 0, 0)
	transactor := postgres.NewTransactor(pool)
	clock := paymentsClock{}
	cacheTTL, err := paymentCacheTTL(getenv)
	if err != nil {
		return nil, err
	}
	var paymentCache application.PaymentCache
	var cacheCollector prometheus.Collector
	if redisClient != nil {
		cacheAdapter, err := paymentcache.NewRedisPaymentCache(redisClient, cacheTTL, slog.Default())
		if err != nil {
			return nil, err
		}
		paymentCache, cacheCollector = cacheAdapter, cacheAdapter.Collector()
	}

	profile, err := resilience.ConfigFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	policy, err := resilience.New(profile)
	if err != nil {
		return nil, err
	}
	fraudConfig, err := fraud.ConfigFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	fraudClient, err := fraud.New(fraudConfig, policy, slog.Default())
	if err != nil {
		return nil, err
	}
	stripeConfig, err := stripe.ConfigFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	provider, err := stripe.New(stripeConfig)
	if err != nil {
		return nil, err
	}
	webhookSecret, err := stripeWebhookSecret(getenv)
	if err != nil {
		return nil, err
	}
	webhookVerifier, err := stripewebhook.NewVerifier(webhookSecret)
	if err != nil {
		return nil, err
	}
	webhookRegistry, err := webhookadapter.NewRegistry(webhookVerifier)
	if err != nil {
		return nil, err
	}
	limit, err := paymentWriteRateLimit(getenv)
	if err != nil {
		return nil, err
	}
	if writeLimiter == nil {
		writeLimiter = ratelimit.New(redisClient, limit)
	}
	create := application.NewCreatePayment(application.CreatePaymentDeps{
		Payments: repository, Tx: transactor, Screening: fraudClient, Idempotency: idempotency,
		Clock: clock, IDs: paymentIDs{},
	})
	lifecycle := application.LifecycleDeps{Payments: repository, Clock: clock, Cache: paymentCache}
	handlers := paymentsweb.NewHandlers(
		verifier,
		writeLimiter,
		create,
		application.NewOpenProviderIntent(repository, provider, clock, paymentCache),
		application.NewGetPayment(queries, paymentCache),
		application.NewListMyPayments(queries),
		application.NewListUnderReview(queries),
		application.NewReviewPayment(lifecycle),
		application.NewConfirmPayment(lifecycle),
		application.NewCancelPayment(lifecycle),
	)
	historyHandlers := paymentsweb.NewHistoryHandlers(verifier, application.NewGetPaymentHistory(queries))
	processWebhook := application.NewProcessProviderWebhook(application.WebhookProcessDeps{
		Payments: repository, Cache: paymentCache, Events: paypg.NewProviderEventStore(), Registry: webhookRegistry, Tx: transactor, Clock: clock,
	})
	return &paymentsModule{
		handlers: handlers, historyHandlers: historyHandlers,
		webhookHandlers: paymentsweb.NewWebhookHandlers(processWebhook), store: store, cacheCollector: cacheCollector,
	}, nil
}

func (m *paymentsModule) Mount(router gin.IRouter) {
	paymentsweb.RegisterRoutes(router, m.handlers)
	m.historyHandlers.Mount(router)
	paymentsweb.RegisterWebhookRoutes(router, m.webhookHandlers)
}

func newEventStore(protectors ...*privacy.Protector) (*eventstore.Store, error) {
	registry := eventstore.NewRegistry()
	for _, eventType := range []string{
		identitydomain.EventUserRegistered, identitydomain.EventUserDisabled,
		identitydomain.EventFamilyStarted, identitydomain.EventTokenRotated,
		identitydomain.EventTokenRevoked, identitydomain.EventFamilyRevoked,
		identitydomain.EventAnonymizationAsked,
	} {
		if err := registry.Register(eventType, 1); err != nil {
			return nil, fmt.Errorf("identity: register event schema: %w", err)
		}
	}
	if err := paypg.RegisterEvents(registry); err != nil {
		return nil, fmt.Errorf("payments: register event schemas: %w", err)
	}
	if err := notificationpostgres.RegisterEvents(registry); err != nil {
		return nil, err
	}
	return eventstore.New(registry, protectors...), nil
}

const localStripeWebhookSecret = "whsec_local_dev"

func stripeWebhookSecret(getenv func(string) string) (string, error) {
	secret := strings.TrimSpace(getenv("STRIPE_WEBHOOK_SECRET"))
	env := strings.TrimSpace(getenv("PAYMENTS_ENV"))
	production := strings.EqualFold(env, "prod") || strings.EqualFold(env, "production")
	if secret == "" {
		if production {
			return "", fmt.Errorf("STRIPE_WEBHOOK_SECRET is required in production")
		}
		return localStripeWebhookSecret, nil
	}
	if production && secret == localStripeWebhookSecret {
		return "", fmt.Errorf("STRIPE_WEBHOOK_SECRET must not use the local development default in production")
	}
	return secret, nil
}

// paymentsClock and paymentIDs are boundary-owned implementations of the
// application ports.
type paymentsClock struct{}

func (paymentsClock) Now() time.Time { return time.Now().UTC() }

type paymentIDs struct{}

func (paymentIDs) NewPaymentID() domain.PaymentID { return domain.PaymentID(id.NewUUID()) }

func paymentWriteRateLimit(getenv func(string) string) (int, error) {
	raw := strings.TrimSpace(getenv("PAYMENT_WRITE_RATE_LIMIT_PER_MINUTE"))
	if raw == "" {
		return defaultPaymentWriteRateLimit, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 {
		return 0, fmt.Errorf("PAYMENT_WRITE_RATE_LIMIT_PER_MINUTE must be a positive integer")
	}
	return limit, nil
}

func paymentCacheTTL(getenv func(string) string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv("PAYMENT_CACHE_TTL"))
	if raw == "" {
		return 10 * time.Minute, nil
	}
	value := raw
	if strings.HasPrefix(value, "PT") {
		value = strings.ToLower(strings.TrimPrefix(value, "PT"))
	}
	ttl, err := time.ParseDuration(value)
	if err != nil || ttl <= 0 {
		return 0, fmt.Errorf("PAYMENT_CACHE_TTL must be a positive Go duration such as 10m or ISO-8601 PT10M")
	}
	return ttl, nil
}
