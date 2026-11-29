// Package testinfra starts disposable PostgreSQL and Redis containers for
// integration tests through Testcontainers. It is imported only by _test
// files. Without a working Docker daemon the tests fail; they never skip.
package testinfra

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// Images pinned to the Compose stack (docs/platform-versions.md).
const (
	PostgresImage = "postgres:16.16-alpine"
	RedisImage    = "redis:7.4.7-alpine"
)

const startTimeout = 3 * time.Minute

// Postgres starts PostgreSQL, applies the shared embedded migrations and
// returns a pool opened with the production postgres.OpenPool.
func Postgres(t testing.TB) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	container, err := tcpostgres.Run(ctx, PostgresImage,
		tcpostgres.WithDatabase("payments"),
		tcpostgres.WithUsername("payments"),
		tcpostgres.WithPassword("payments-test-only"),
		tcpostgres.BasicWaitStrategies(),
	)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start disposable PostgreSQL (Docker is required): %v", err)
	}
	databaseURL, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("disposable PostgreSQL URL: %v", err)
	}
	if err := postgres.Migrate(ctx, databaseURL); err != nil {
		t.Fatalf("migrate disposable PostgreSQL: %v", err)
	}
	pool, err := postgres.OpenPool(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open disposable PostgreSQL pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// RedisURL starts Redis and returns its redis:// URL.
func RedisURL(t testing.TB) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	container, err := tcredis.Run(ctx, RedisImage)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start disposable Redis (Docker is required): %v", err)
	}
	redisURL, err := container.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("disposable Redis URL: %v", err)
	}
	return redisURL
}

// Redis starts Redis and returns a connected client.
func Redis(t testing.TB) *goredis.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	options, err := goredis.ParseURL(RedisURL(t))
	if err != nil {
		t.Fatalf("parse disposable Redis URL: %v", err)
	}
	client := goredis.NewClient(options)
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping disposable Redis: %v", err)
	}
	return client
}
