package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
)

const PaymentKeyPrefix = "payment:cache:"

// DefaultTombstoneTTL is how long an invalidation blocks read-through writes.
// A reader that loaded the row before the mutation committed cannot reinstall
// that stale row while the tombstone lives.
const DefaultTombstoneTTL = 10 * time.Second

// putScript writes a view unless the key holds an invalidation tombstone (an
// empty string) or a view with a higher version.
var putScript = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if current == '' then return 0 end
if current then
  local ok, decoded = pcall(cjson.decode, current)
  if ok and type(decoded) == 'table' and tonumber(decoded.version) and tonumber(decoded.version) > tonumber(ARGV[3]) then
    return 0
  end
end
redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
return 1
`)

// RedisPaymentCache stores only the payment response projection. The database
// remains authoritative; callers treat Redis errors as cache misses.
type RedisPaymentCache struct {
	client    redis.UniversalClient
	ttl       time.Duration
	tombstone time.Duration
	logger    *slog.Logger
	requests  *prometheus.CounterVec
}

var _ application.PaymentCache = (*RedisPaymentCache)(nil)

// NewRedisPaymentCache builds a fail-open cache adapter.
func NewRedisPaymentCache(client redis.UniversalClient, ttl time.Duration, logger *slog.Logger) (*RedisPaymentCache, error) {
	if client == nil {
		return nil, errors.New("payments/cache: Redis client is required")
	}
	if ttl <= 0 {
		return nil, errors.New("payments/cache: TTL must be positive")
	}
	if logger == nil {
		logger = slog.Default()
	}
	requests := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "payments_cache_requests_total",
		Help: "Payment detail cache lookups by result (hit, miss, error).",
	}, []string{"result"})
	return &RedisPaymentCache{client: client, ttl: ttl, tombstone: min(DefaultTombstoneTTL, ttl), logger: logger, requests: requests}, nil
}

// Collector exposes the lookup counters for registration by the composition
// root.
func (c *RedisPaymentCache) Collector() prometheus.Collector { return c.requests }

// Get looks up one payment. A tombstone is a miss. A malformed value is
// evicted best-effort and returned as an error so the application can use
// PostgreSQL.
func (c *RedisPaymentCache) Get(ctx context.Context, id domain.PaymentID) (application.PaymentView, bool, error) {
	key := PaymentKey(id)
	data, err := c.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		c.requests.WithLabelValues("miss").Inc()
		return application.PaymentView{}, false, nil
	}
	if err != nil {
		c.requests.WithLabelValues("error").Inc()
		return application.PaymentView{}, false, fmt.Errorf("payments/cache: read Redis value: %w", err)
	}
	if len(data) == 0 {
		c.requests.WithLabelValues("miss").Inc()
		return application.PaymentView{}, false, nil
	}
	var view application.PaymentView
	if err := json.Unmarshal(data, &view); err != nil || view.ID != id || view.UserID == "" {
		c.requests.WithLabelValues("error").Inc()
		if err == nil {
			err = errors.New("cached payment identity is invalid")
		}
		if delErr := c.client.Del(ctx, key).Err(); delErr != nil {
			c.logger.WarnContext(ctx, "invalid payment cache entry could not be evicted", "payment_id", id, "error", delErr)
		}
		return application.PaymentView{}, false, fmt.Errorf("payments/cache: decode Redis value: %w", err)
	}
	c.requests.WithLabelValues("hit").Inc()
	return view, true, nil
}

// Put writes a payment view using the configured expiration. It is a no-op
// while an invalidation tombstone is present or a newer version is cached.
func (c *RedisPaymentCache) Put(ctx context.Context, view application.PaymentView) error {
	data, err := json.Marshal(view)
	if err != nil {
		return fmt.Errorf("payments/cache: encode payment: %w", err)
	}
	keys := []string{PaymentKey(view.ID)}
	if err := putScript.Run(ctx, c.client, keys, data, c.ttl.Milliseconds(), view.Version).Err(); err != nil {
		return fmt.Errorf("payments/cache: write Redis value: %w", err)
	}
	return nil
}

// Invalidate replaces the entry with a short tombstone after the database
// transaction commits.
func (c *RedisPaymentCache) Invalidate(ctx context.Context, id domain.PaymentID) error {
	if err := c.client.Set(ctx, PaymentKey(id), "", c.tombstone).Err(); err != nil {
		return fmt.Errorf("payments/cache: invalidate Redis value: %w", err)
	}
	return nil
}

// PaymentKey returns the stable Redis key used by both payment reads and user
// erasure cleanup.
func PaymentKey(id domain.PaymentID) string { return PaymentKeyPrefix + string(id) }
