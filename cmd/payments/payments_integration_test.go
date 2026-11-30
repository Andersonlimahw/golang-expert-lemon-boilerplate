package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/config"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/adapters/jwt"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/id"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

type paymentsWireMock struct{ BaseURL string }

func newPaymentsTestAPI(t *testing.T, requestedLimit ...string) (*api, *pgxpool.Pool, *paymentsWireMock, *config.Config) {
	return newPaymentsTestAPIWithFraudURL(t, "", requestedLimit...)
}

func newPaymentsTestAPIWithFraudURL(t *testing.T, fraudURL string, requestedLimit ...string) (*api, *pgxpool.Pool, *paymentsWireMock, *config.Config) {
	t.Helper()
	pool := testinfra.Postgres(t)
	redisURL := testinfra.RedisURL(t)
	providers := startPaymentsWireMock(t)
	if fraudURL == "" {
		fraudURL = providers.BaseURL
	}
	privatePEM, publicPEM, err := jwt.GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	rateLimit := "120"
	if len(requestedLimit) > 0 {
		rateLimit = requestedLimit[0]
	}
	values := map[string]string{
		"REDIS_URL": redisURL, "JWT_KEY_ID": "payments-jwt-key-test",
		"JWT_PRIVATE_KEY": privatePEM, "JWT_PUBLIC_KEY": publicPEM,
		"FRAUD_SCREENING_BASE_URL": fraudURL, "STRIPE_BASE_URL": providers.BaseURL,
		"STRIPE_WEBHOOK_SECRET":               "whsec_payments_test",
		"PAYMENT_WRITE_RATE_LIMIT_PER_MINUTE": rateLimit,
	}
	getenv := func(name string) string { return values[name] }
	cfg, err := config.LoadFrom(getenv)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := newIdentityModule(context.Background(), pool, cfg, getenv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(identity.Close)
	payments, err := newPaymentsModule(pool, identity.redis, identity.Verifier, getenv, nil, identity.writeLimiter)
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := newNotificationsModule(pool, identity.Verifier, payments.store)
	if err != nil {
		t.Fatal(err)
	}
	return &api{t: t, router: newRouter(pool, identity.Mount, payments.Mount, notifications.Mount), module: identity}, pool, providers, cfg
}

func startPaymentsWireMock(t *testing.T) *paymentsWireMock {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate payment integration test source")
	}
	mappingsDir := filepath.Join(filepath.Dir(source), "..", "..", "deploy", "wiremock", "mappings")
	var files []testcontainers.ContainerFile
	for _, pattern := range []string{"fraud-*.json", "psp-payment-intent.json"} {
		matches, err := filepath.Glob(filepath.Join(mappingsDir, pattern))
		if err != nil || len(matches) == 0 {
			t.Fatalf("no WireMock mappings match %q: %v", pattern, err)
		}
		for _, match := range matches {
			files = append(files, testcontainers.ContainerFile{
				HostFilePath: match, ContainerFilePath: "/home/wiremock/mappings/" + filepath.Base(match), FileMode: 0o644,
			})
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := testcontainers.Run(ctx, "wiremock/wiremock:3.13.2",
		testcontainers.WithExposedPorts("8080/tcp"), testcontainers.WithFiles(files...),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/__admin/mappings").WithPort("8080/tcp").WithStartupTimeout(2*time.Minute)),
	)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start local WireMock container: %v", err)
	}
	endpoint, err := container.PortEndpoint(ctx, "8080/tcp", "http")
	if err != nil {
		t.Fatalf("resolve local WireMock endpoint: %v", err)
	}
	return &paymentsWireMock{BaseURL: endpoint}
}

func (s *paymentsWireMock) Count(t *testing.T, pattern string) int {
	t.Helper()
	response, err := http.Post(s.BaseURL+"/__admin/requests/count", "application/json", bytes.NewBufferString(pattern))
	if err != nil {
		t.Fatalf("count WireMock requests: %v", err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close WireMock response body: %v", err)
		}
	}()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read WireMock count response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("WireMock request count = %d: %s", response.StatusCode, body)
	}
	var result struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode WireMock count response: %v", err)
	}
	return result.Count
}

func TestPaymentsHTTPCreateReplayReadReviewAndDeclineIntegration(t *testing.T) {
	a, pool, providers, cfg := newPaymentsTestAPI(t)
	ownerIP := uniqueIP()
	ownerEmail := uniqueEmail("PaymentsOwner")
	owner, _ := a.mustLogin(ownerIP, ownerEmail)
	created := a.call(http.MethodPost, "/api/v1/payments", ownerIP,
		`{"amount":10.25,"currency":"BRL","description":"synthetic order"}`,
		"Authorization", "Bearer "+owner, "Idempotency-Key", "payment-http-key-1",
		"X-Correlation-Id", "payments-http-correlation-1")
	if created.code != http.StatusCreated || created.body["status"] != "PENDING" {
		t.Fatalf("create = %d %v, want 201 PENDING", created.code, created.body)
	}
	paymentID, ok := created.body["id"].(string)
	if !ok || created.header.Get("Location") != "/api/v1/payments/"+paymentID {
		t.Fatalf("create id/location = %q/%q", paymentID, created.header.Get("Location"))
	}
	var providerReference, correlationID, actorID string
	if err := pool.QueryRow(context.Background(), `SELECT provider_reference FROM payments WHERE id=$1::uuid`, paymentID).Scan(&providerReference); err != nil {
		t.Fatal(err)
	}
	if providerReference != "pi_local_"+paymentID {
		t.Fatalf("provider reference = %q", providerReference)
	}
	if err := pool.QueryRow(context.Background(), `SELECT metadata->>'correlationId', metadata->>'actorId'
		FROM event_store WHERE stream_id=$1::uuid ORDER BY stream_version LIMIT 1`, paymentID).Scan(&correlationID, &actorID); err != nil {
		t.Fatal(err)
	}
	if correlationID != "payments-http-correlation-1" || actorID != created.body["userId"] {
		t.Fatalf("event metadata = correlation %q actor %q", correlationID, actorID)
	}
	stripePattern := `{"method":"POST","url":"/v1/payment_intents"}`
	if count := providers.Count(t, stripePattern); count != 1 {
		t.Fatalf("initial Stripe intent requests = %d, want 1", count)
	}

	replay := a.call(http.MethodPost, "/api/v1/payments", ownerIP,
		`{"amount":10.25,"currency":"BRL","description":"synthetic order"}`,
		"Authorization", "Bearer "+owner, "Idempotency-Key", "payment-http-key-1")
	if replay.code != http.StatusCreated || replay.header.Get("Idempotent-Replayed") != "true" || replay.body["id"] != paymentID ||
		replay.header.Get("Location") != "/api/v1/payments/"+paymentID {
		t.Fatalf("replay = %d %v headers=%v", replay.code, replay.body, replay.header)
	}
	if count := providers.Count(t, stripePattern); count != 1 {
		t.Fatalf("replay opened another Stripe intent: %d requests", count)
	}

	detail := a.call(http.MethodGet, "/api/v1/payments/"+paymentID, ownerIP, "", "Authorization", "Bearer "+owner)
	if detail.code != http.StatusOK || detail.body["id"] != paymentID {
		t.Fatalf("detail = %d %v", detail.code, detail.body)
	}
	cacheKey := paymentCacheKeyPrefix + paymentID
	// The post-commit provider intent left an invalidation tombstone, so the
	// first read is served by PostgreSQL without reinstalling a cache entry.
	if tomb, err := a.module.redis.Get(context.Background(), cacheKey).Result(); err != nil || tomb != "" {
		t.Fatalf("payment cache after provider intent = %q, %v; want tombstone", tomb, err)
	}
	a.module.redis.Del(context.Background(), cacheKey) // tombstone expiry
	if again := a.call(http.MethodGet, "/api/v1/payments/"+paymentID, ownerIP, "", "Authorization", "Bearer "+owner); again.code != http.StatusOK {
		t.Fatalf("detail after tombstone expiry = %d %v", again.code, again.body)
	}
	if cached, err := a.module.redis.Get(context.Background(), cacheKey).Bytes(); err != nil {
		t.Fatalf("payment detail was not cached: %v", err)
	} else {
		var cacheBody map[string]any
		if err := json.Unmarshal(cached, &cacheBody); err != nil || cacheBody["status"] != "PENDING" {
			t.Fatalf("cached payment = %s, %v", cached, err)
		}
	}
	if ttl := a.module.redis.TTL(context.Background(), cacheKey).Val(); ttl <= 0 || ttl > 10*time.Minute {
		t.Fatalf("payment cache TTL = %s, want positive and at most 10m", ttl)
	}
	confirmed := a.call(http.MethodPost, "/api/v1/payments/"+paymentID+"/confirm", ownerIP, "", "Authorization", "Bearer "+owner)
	if confirmed.code != http.StatusOK || confirmed.body["status"] != "COMPLETED" {
		t.Fatalf("confirm = %d %v", confirmed.code, confirmed.body)
	}
	if tomb, err := a.module.redis.Get(context.Background(), cacheKey).Result(); err != nil || tomb != "" {
		t.Fatalf("payment cache after confirm = %q, %v; want tombstone", tomb, err)
	}
	refreshed := a.call(http.MethodGet, "/api/v1/payments/"+paymentID, ownerIP, "", "Authorization", "Bearer "+owner)
	if refreshed.code != http.StatusOK || refreshed.body["status"] != "COMPLETED" {
		t.Fatalf("detail after cache invalidation = %d %v", refreshed.code, refreshed.body)
	}
	page := a.call(http.MethodGet, "/api/v1/payments?page=0&size=20", ownerIP, "", "Authorization", "Bearer "+owner)
	if page.code != http.StatusOK || page.body["totalElements"] != float64(1) {
		t.Fatalf("owner list = %d %v", page.code, page.body)
	}
	other, _ := a.mustLogin(uniqueIP(), uniqueEmail("PaymentsOther"))
	if hidden := a.call(http.MethodGet, "/api/v1/payments/"+paymentID, uniqueIP(), "", "Authorization", "Bearer "+other); hidden.code != http.StatusNotFound {
		t.Fatalf("other owner's detail = %d %v, want 404", hidden.code, hidden.body)
	}

	declined := a.call(http.MethodPost, "/api/v1/payments", ownerIP,
		`{"amount":4001,"currency":"BRL"}`, "Authorization", "Bearer "+owner,
		"Idempotency-Key", "payment-http-decline-1")
	if declined.code != http.StatusUnprocessableEntity || declined.body["detail"] != "Payment was declined by fraud screening." {
		t.Fatalf("decline = %d %v", declined.code, declined.body)
	}
	if count := providers.Count(t, stripePattern); count != 1 {
		t.Fatalf("declined payment opened a Stripe intent: %d requests", count)
	}

	held := a.call(http.MethodPost, "/api/v1/payments", ownerIP,
		`{"amount":5000,"currency":"BRL"}`, "Authorization", "Bearer "+owner,
		"Idempotency-Key", "payment-http-review-1")
	if held.code != http.StatusCreated || held.body["status"] != "UNDER_REVIEW" {
		t.Fatalf("held create = %d %v", held.code, held.body)
	}
	queue := a.call(http.MethodGet, "/api/v1/payments/under-review", ownerIP, "", "Authorization", "Bearer "+owner)
	if queue.code != http.StatusForbidden {
		t.Fatalf("user review queue = %d %v, want 403", queue.code, queue.body)
	}
	issuer, err := newIssuer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	reviewerID := id.NewUUID()
	reviewer, _, err := issuer.IssueAccessToken(reviewerID, []string{"FRAUD_REVIEWER"})
	if err != nil {
		t.Fatal(err)
	}
	queue = a.call(http.MethodGet, "/api/v1/payments/under-review?sort=createdAt,asc", uniqueIP(), "", "Authorization", "Bearer "+reviewer)
	if queue.code != http.StatusOK || queue.body["totalElements"] != float64(1) {
		t.Fatalf("reviewer queue = %d %v", queue.code, queue.body)
	}
	heldID := held.body["id"].(string)
	approved := a.call(http.MethodPost, "/api/v1/payments/"+heldID+"/review?decision=APPROVE", uniqueIP(), "", "Authorization", "Bearer "+reviewer)
	if approved.code != http.StatusOK || approved.body["status"] != "PENDING" {
		t.Fatalf("review approval = %d %v", approved.code, approved.body)
	}
	if count := providers.Count(t, stripePattern); count != 2 {
		t.Fatalf("approved held payment should open one Stripe intent; requests=%d", count)
	}
}

func TestPaymentsHTTPMalformedBodyAndRateLimitProblem(t *testing.T) {
	a, _, _, _ := newPaymentsTestAPI(t, "1")
	ip := uniqueIP()
	user, _ := a.mustLogin(ip, uniqueEmail("PaymentsLimits"))

	badJSON := a.call(http.MethodPost, "/api/v1/payments", ip, `{"amount":`,
		"Authorization", "Bearer "+user, "Idempotency-Key", "bad-json")
	expectProblem(t, badJSON, http.StatusBadRequest)

	first := a.call(http.MethodPost, "/api/v1/payments", ip,
		`{"amount":1,"currency":"USD"}`,
		"Authorization", "Bearer "+user, "Idempotency-Key", "after-one")
	if first.code != http.StatusCreated {
		t.Fatalf("first request = %d %v", first.code, first.body)
	}
	limited := a.call(http.MethodPost, "/api/v1/payments", ip,
		`{"amount":2,"currency":"USD"}`,
		"Authorization", "Bearer "+user, "Idempotency-Key", "after-two")
	expectProblem(t, limited, http.StatusTooManyRequests)
	if limited.header.Get("Retry-After") != "60" {
		t.Fatalf("rate-limited Retry-After = %q, want 60", limited.header.Get("Retry-After"))
	}
}
