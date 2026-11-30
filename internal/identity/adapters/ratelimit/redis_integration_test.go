package ratelimit

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

// TestRedisQuotasIntegration exercises the Lua counter against a disposable
// Redis 7 container. It fails without Docker.
func TestRedisQuotasIntegration(t *testing.T) {
	client := testinfra.Redis(t)
	ctx := context.Background()

	t.Run("IP quota is atomic and windowed", func(t *testing.T) {
		clientIP := "198.51.100." + uniqueSuffix()
		key := "ratelimit:auth:" + clientIP
		limiter := New(client, 20, 15)

		// 40 concurrent requests: exactly the quota passes.
		var allowed atomic.Int32
		var wg sync.WaitGroup
		for attempt := 0; attempt < 40; attempt++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if limiter.AllowIP(ctx, clientIP) {
					allowed.Add(1)
				}
			}()
		}
		wg.Wait()
		if allowed.Load() != 20 {
			t.Fatalf("allowed = %d, want 20", allowed.Load())
		}
		ttl, err := client.PTTL(ctx, key).Result()
		if err != nil {
			t.Fatal(err)
		}
		if ttl <= 0 || ttl > time.Minute {
			t.Fatalf("counter TTL = %v, want within one minute", ttl)
		}
	})

	t.Run("account quota uses the SHA-256 of the normalized email", func(t *testing.T) {
		email := "Redis-" + uniqueSuffix() + "@Example.com"
		accountKey := "ratelimit:auth:account:" + hashForTest(email)
		limiter := New(client, 20, 15)
		for attempt := 0; attempt < 15; attempt++ {
			if !limiter.AllowAccount(ctx, email) {
				t.Fatalf("attempt %d blocked before the quota", attempt)
			}
		}
		if limiter.AllowAccount(ctx, "  "+email+"  ") {
			t.Fatal("16th request for the same normalized account passed")
		}
		count, err := client.Get(ctx, accountKey).Int()
		if err != nil {
			t.Fatalf("hashed account key missing: %v", err)
		}
		if count != 16 {
			t.Fatalf("account counter = %d, want 16", count)
		}
		if exists, _ := client.Exists(ctx, "ratelimit:auth:account:"+email).Result(); exists != 0 {
			t.Fatal("raw email was used as a Redis key")
		}
	})
}

// TestRedisFailureFallsBackToMemory mirrors the reference policy: when Redis
// is unreachable the limiter keeps enforcing the quota in process.
func TestRedisFailureFallsBackToMemory(t *testing.T) {
	client := redis.NewClient(&redis.Options{
		Addr:        "127.0.0.1:1",
		DialTimeout: 100 * time.Millisecond,
		MaxRetries:  -1,
	})
	t.Cleanup(func() { _ = client.Close() })
	limiter := New(client, 2, 1)
	ctx := context.Background()
	first := limiter.AllowIP(ctx, "203.0.113.9")
	second := limiter.AllowIP(ctx, "203.0.113.9")
	if !first || !second {
		t.Fatal("fallback rejected requests within the quota")
	}
	if limiter.AllowIP(ctx, "203.0.113.9") {
		t.Fatal("fallback did not enforce the quota")
	}
}
