// Package ratelimit enforces authenticated payment write quotas.
package ratelimit

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	window      = time.Minute
	keyPrefix   = "ratelimit:payments:write:v1:"
	maxFallback = 10_000
)

var increment = redis.NewScript(`
local count = redis.call('INCR', KEYS[1])
if count == 1 or redis.call('PTTL', KEYS[1]) < 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return {count, redis.call('PTTL', KEYS[1])}
`)

type counter struct {
	count     int
	expiresAt time.Time
}

// Limiter allows limit writes per user in a fixed one-minute window. Redis
// runs the counter and TTL update atomically; a bounded local fallback keeps
// the same fail-open-per-replica behavior as the identity quotas.
type Limiter struct {
	client   *redis.Client
	limit    int
	mu       sync.Mutex
	fallback map[string]counter
}

// New builds a limiter. A nil client uses the in-process fallback, suitable
// only for local development and tests.
func New(client *redis.Client, limit int) *Limiter {
	if limit < 1 {
		panic("payments/ratelimit: limit must be positive")
	}
	return &Limiter{client: client, limit: limit, fallback: make(map[string]counter)}
}

// Allow consumes one quota unit and returns the retry delay in seconds when
// the request is over quota.
func (l *Limiter) Allow(ctx context.Context, userID string) (allowed bool, retryAfter int) {
	key := keyPrefix + userID
	if l.client != nil {
		result, err := increment.Run(ctx, l.client, []string{key}, window.Milliseconds()).Slice()
		if err == nil && len(result) == 2 {
			count, countOK := redisInteger(result[0])
			if countOK {
				if count <= int64(l.limit) {
					return true, 0
				}
				return false, int(window.Seconds())
			}
			err = redis.Nil
		}
		// The key contains only a verified user id and is intentionally omitted
		// from logs to keep request identities out of operational output.
		slog.Warn("redis unavailable for payment write rate limit; using local fallback", "err", err)
	}
	return l.allowLocal(key)
}

// ForgetUser clears the persisted and local write quota after committed user
// erasure. It remains safe to call on every idempotent DELETE retry.
func (l *Limiter) ForgetUser(ctx context.Context, userID string) error {
	key := keyPrefix + userID
	var err error
	if l.client != nil {
		err = l.client.Del(ctx, key).Err()
	}
	l.mu.Lock()
	delete(l.fallback, key)
	l.mu.Unlock()
	return err
}

func (l *Limiter) allowLocal(key string) (bool, int) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.fallback) >= maxFallback {
		for existing, value := range l.fallback {
			if !value.expiresAt.After(now) {
				delete(l.fallback, existing)
			}
		}
		if len(l.fallback) >= maxFallback {
			return false, int(window.Seconds())
		}
	}
	value, ok := l.fallback[key]
	if !ok || !value.expiresAt.After(now) {
		l.fallback[key] = counter{count: 1, expiresAt: now.Add(window)}
		return true, 0
	}
	value.count++
	l.fallback[key] = value
	if value.count <= l.limit {
		return true, 0
	}
	return false, int(window.Seconds())
}

func redisInteger(value any) (int64, bool) {
	switch number := value.(type) {
	case int64:
		return number, true
	case int:
		return int64(number), true
	default:
		return 0, false
	}
}
