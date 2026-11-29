package ratelimit

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

func TestRedisQuotaIsAtomicPerUser(t *testing.T) {
	client := testinfra.Redis(t)
	limiter := New(client, 12)
	const requests = 36
	var allowed atomic.Int32
	var wait sync.WaitGroup
	for i := 0; i < requests; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if ok, _ := limiter.Allow(context.Background(), "user-1"); ok {
				allowed.Add(1)
			}
		}()
	}
	wait.Wait()
	if got := allowed.Load(); got != 12 {
		t.Fatalf("allowed = %d, want 12", got)
	}
}

func TestRedisFailureUsesLocalWindow(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 100_000_000, MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	limiter := New(client, 2)
	for _, want := range []bool{true, true, false} {
		got, retry := limiter.Allow(context.Background(), "user-2")
		if got != want {
			t.Fatalf("allowed = %v, want %v", got, want)
		}
		if !got && retry < 1 {
			t.Fatalf("retryAfter = %d, want positive seconds", retry)
		}
	}
}
