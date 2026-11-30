package cache

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

func view(id string, version int64, status domain.Status) application.PaymentView {
	return application.PaymentView{
		ID: domain.PaymentID(id), UserID: "user-1", Amount: json.Number("10.00"), Currency: "BRL",
		Status: status, CreatedAt: time.Unix(0, 0).UTC(), UpdatedAt: time.Unix(0, 0).UTC(), Version: version,
	}
}

func newCache(t *testing.T) (*RedisPaymentCache, *redis.Client) {
	t.Helper()
	client := testinfra.Redis(t)
	cache, err := NewRedisPaymentCache(client, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cache, client
}

func TestRedisPaymentCacheReadThroughAndTTL(t *testing.T) {
	ctx := context.Background()
	cache, client := newCache(t)
	id := "11111111-1111-4111-8111-111111111111"
	if _, found, err := cache.Get(ctx, domain.PaymentID(id)); err != nil || found {
		t.Fatalf("empty cache: found=%v err=%v", found, err)
	}
	if err := cache.Put(ctx, view(id, 1, domain.StatusPending)); err != nil {
		t.Fatal(err)
	}
	got, found, err := cache.Get(ctx, domain.PaymentID(id))
	if err != nil || !found || got.Version != 1 || got.Amount != "10.00" {
		t.Fatalf("hit = %+v found=%v err=%v", got, found, err)
	}
	if ttl := client.PTTL(ctx, PaymentKey(domain.PaymentID(id))).Val(); ttl <= 0 || ttl > time.Minute {
		t.Fatalf("ttl = %s, want (0, 1m]", ttl)
	}
}

func TestRedisPaymentCacheTombstoneBlocksStaleReadThrough(t *testing.T) {
	ctx := context.Background()
	cache, client := newCache(t)
	id := domain.PaymentID("22222222-2222-4222-8222-222222222222")
	if err := cache.Put(ctx, view(string(id), 1, domain.StatusPending)); err != nil {
		t.Fatal(err)
	}
	if err := cache.Invalidate(ctx, id); err != nil {
		t.Fatal(err)
	}
	// A reader that loaded version 1 before the mutation committed must not
	// reinstall it.
	if err := cache.Put(ctx, view(string(id), 1, domain.StatusPending)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := cache.Get(ctx, id); err != nil || found {
		t.Fatalf("after invalidation: found=%v err=%v", found, err)
	}
	if ttl := client.PTTL(ctx, PaymentKey(id)).Val(); ttl <= 0 || ttl > DefaultTombstoneTTL {
		t.Fatalf("tombstone ttl = %s", ttl)
	}
	client.Del(ctx, PaymentKey(id))
	if err := cache.Put(ctx, view(string(id), 2, domain.StatusCompleted)); err != nil {
		t.Fatal(err)
	}
	if got, found, _ := cache.Get(ctx, id); !found || got.Version != 2 {
		t.Fatalf("after tombstone expiry = %+v found=%v", got, found)
	}
}

func TestRedisPaymentCacheNeverDowngradesVersion(t *testing.T) {
	ctx := context.Background()
	cache, _ := newCache(t)
	id := domain.PaymentID("33333333-3333-4333-8333-333333333333")
	if err := cache.Put(ctx, view(string(id), 3, domain.StatusCompleted)); err != nil {
		t.Fatal(err)
	}
	if err := cache.Put(ctx, view(string(id), 2, domain.StatusPending)); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := cache.Get(ctx, id); got.Version != 3 || got.Status != domain.StatusCompleted {
		t.Fatalf("downgraded to %+v", got)
	}
}

func TestRedisPaymentCacheEvictsMalformedEntry(t *testing.T) {
	ctx := context.Background()
	cache, client := newCache(t)
	id := domain.PaymentID("44444444-4444-4444-8444-444444444444")
	client.Set(ctx, PaymentKey(id), `{"id":"someone-else","userId":"x"}`, time.Minute)
	if _, found, err := cache.Get(ctx, id); err == nil || found {
		t.Fatalf("malformed entry: found=%v err=%v", found, err)
	}
	if n := client.Exists(ctx, PaymentKey(id)).Val(); n != 0 {
		t.Fatalf("malformed entry still present")
	}
}

func TestRedisPaymentCacheReportsOutage(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 100 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	cache, err := NewRedisPaymentCache(client, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id := domain.PaymentID("55555555-5555-4555-8555-555555555555")
	if _, _, err := cache.Get(ctx, id); err == nil {
		t.Fatal("Get during outage returned nil error")
	}
	if err := cache.Put(ctx, view(string(id), 1, domain.StatusPending)); err == nil {
		t.Fatal("Put during outage returned nil error")
	}
	if err := cache.Invalidate(ctx, id); err == nil {
		t.Fatal("Invalidate during outage returned nil error")
	}
}
