// Package ratelimit implements the auth quotas. The primary implementation is
// an atomic Redis Lua counter; when Redis is unavailable it falls back to a
// bounded in-process window, matching the reference failure policy.
package ratelimit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const window = time.Minute

// incrementWithTTL increments the key and sets the window only when the key
// has no expiry, so one logical minute is never extended by later requests.
var incrementWithTTL = redis.NewScript(`
local count = redis.call('INCR', KEYS[1])
if count == 1 or redis.call('PTTL', KEYS[1]) < 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return count
`)

// Limiter applies IP and account quotas.
type Limiter struct {
	client       *redis.Client
	ipLimit      int
	accountLimit int

	mu       sync.Mutex
	fallback map[string]windowCounter
}

type windowCounter struct {
	count     int
	expiresAt time.Time
}

// New builds a limiter. A nil client keeps every check in the in-process
// fallback, which is only appropriate for local development and tests.
func New(client *redis.Client, ipLimit, accountLimit int) *Limiter {
	return &Limiter{
		client:       client,
		ipLimit:      ipLimit,
		accountLimit: accountLimit,
		fallback:     make(map[string]windowCounter),
	}
}

// AllowIP consumes one unit of the client IP quota.
func (l *Limiter) AllowIP(ctx context.Context, clientIP string) bool {
	normalized := strings.TrimSpace(clientIP)
	if normalized == "" {
		normalized = "anonymous"
	}
	return l.acquire(ctx, "ratelimit:auth:"+normalized, l.ipLimit)
}

// AllowAccount consumes one unit of the normalized-account quota.
func (l *Limiter) AllowAccount(ctx context.Context, email string) bool {
	normalized := strings.ToLower(strings.TrimSpace(email))
	if normalized == "" {
		return true
	}
	sum := sha256.Sum256([]byte(normalized))
	return l.acquire(ctx, "ratelimit:auth:account:"+hex.EncodeToString(sum[:]), l.accountLimit)
}

// ForgetAccount invalidates the account-specific quota after committed
// erasure; the input is hashed before it becomes a Redis key.
func (l *Limiter) ForgetAccount(ctx context.Context, email string) {
	normalized := strings.ToLower(strings.TrimSpace(email))
	if normalized == "" {
		return
	}
	sum := sha256.Sum256([]byte(normalized))
	key := "ratelimit:auth:account:" + hex.EncodeToString(sum[:])
	if l.client != nil {
		if err := l.client.Del(ctx, key).Err(); err != nil {
			slog.Warn("redis unavailable while clearing erased account quota", "err", err)
		}
	}
	l.mu.Lock()
	delete(l.fallback, key)
	l.mu.Unlock()
}

func (l *Limiter) acquire(ctx context.Context, key string, limit int) bool {
	if l.client != nil {
		count, err := incrementWithTTL.Run(ctx, l.client, []string{key}, window.Milliseconds()).Int64()
		if err == nil {
			return count <= int64(limit)
		}
		// Reference policy: log and degrade to the bounded in-memory window
		// (fail open per replica) instead of rejecting every auth request.
		// The key is not logged: it carries the client IP or account hash.
		slog.Warn("redis unavailable for auth rate limiting, using in-memory fallback", "err", err)
	}
	return l.acquireInMemory(key, limit)
}

func (l *Limiter) acquireInMemory(key string, limit int) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.fallback) >= 10_000 {
		for existingKey, counter := range l.fallback {
			if counter.expiresAt.Before(now) {
				delete(l.fallback, existingKey)
			}
		}
	}
	counter, ok := l.fallback[key]
	if !ok || counter.expiresAt.Before(now) {
		l.fallback[key] = windowCounter{count: 1, expiresAt: now.Add(window)}
		return limit >= 1
	}
	counter.count++
	l.fallback[key] = counter
	return counter.count <= limit
}
