// Package testsupport starts disposable Testcontainers dependencies for
// integration tests. It is imported only from _test files. Every helper
// returns an error when Docker is unavailable; callers must fail, never skip.
package testsupport

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcrabbitmq "github.com/testcontainers/testcontainers-go/modules/rabbitmq"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

const (
	// PostgresImage matches deploy/compose.yaml.
	PostgresImage = "postgres:16.16-alpine"
	// RabbitMQImage is the local compatibility line from docs/platform-versions.md.
	RabbitMQImage = "rabbitmq:3.13.7-management-alpine"
)

// Postgres is a migrated disposable database. Ports are random host ports.
type Postgres struct {
	URL       string
	Pool      *pgxpool.Pool
	container testcontainers.Container
}

// StartPostgres starts PostgreSQL, applies the embedded migrations and opens
// a pool.
func StartPostgres(ctx context.Context) (*Postgres, error) {
	container, err := tcpostgres.Run(ctx, PostgresImage,
		tcpostgres.WithDatabase("payments"),
		tcpostgres.WithUsername("payments"),
		tcpostgres.WithPassword("payments-test-only"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		if container != nil {
			_ = container.Terminate(context.WithoutCancel(ctx))
		}
		return nil, fmt.Errorf("start disposable PostgreSQL (Docker required): %w", err)
	}
	pg := &Postgres{container: container}
	pg.URL, err = container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		pg.Close()
		return nil, fmt.Errorf("disposable PostgreSQL URL: %w", err)
	}
	if err := postgres.Migrate(ctx, pg.URL); err != nil {
		pg.Close()
		return nil, err
	}
	pg.Pool, err = postgres.OpenPool(ctx, pg.URL)
	if err != nil {
		pg.Close()
		return nil, err
	}
	return pg, nil
}

// Close releases the pool and terminates the container.
func (p *Postgres) Close() {
	if p.Pool != nil {
		p.Pool.Close()
	}
	if p.container != nil {
		_ = p.container.Terminate(context.Background())
	}
}

// RabbitMQ is a disposable broker.
type RabbitMQ struct {
	URL       string
	Container *tcrabbitmq.RabbitMQContainer
}

// StartRabbitMQ starts the broker with test-only credentials.
func StartRabbitMQ(ctx context.Context) (*RabbitMQ, error) {
	container, err := tcrabbitmq.Run(ctx, RabbitMQImage,
		tcrabbitmq.WithAdminUsername("payments"),
		tcrabbitmq.WithAdminPassword("payments-test-only"),
		// The module's 60s default is too short when several packages boot
		// brokers in parallel on a loaded host; also wait for AMQP itself.
		testcontainers.WithWaitStrategyAndDeadline(3*time.Minute,
			wait.ForLog(".*Server startup complete.*").AsRegexp(),
			wait.ForListeningPort("5672/tcp"),
		),
	)
	if err != nil {
		if container != nil {
			_ = container.Terminate(context.WithoutCancel(ctx))
		}
		return nil, fmt.Errorf("start disposable RabbitMQ (Docker required): %w", err)
	}
	url, err := container.AmqpURL(ctx)
	if err != nil {
		_ = container.Terminate(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("disposable RabbitMQ URL: %w", err)
	}
	return &RabbitMQ{URL: url, Container: container}, nil
}

// Close terminates the broker.
func (r *RabbitMQ) Close() {
	if r.Container != nil {
		_ = r.Container.Terminate(context.Background())
	}
}

// Env starts the containers of one test package on first use, so unit tests
// in the same binary do not need Docker. Call Close from TestMain.
type Env struct {
	withRabbitMQ bool
	once         sync.Once
	pg           *Postgres
	mq           *RabbitMQ
	err          error
}

// NewEnv returns a lazy environment; withRabbitMQ also starts a broker.
func NewEnv(withRabbitMQ bool) *Env {
	return &Env{withRabbitMQ: withRabbitMQ}
}

// Get returns the started containers or fails the test. It never skips.
func (e *Env) Get(t testing.TB) (*Postgres, *RabbitMQ) {
	t.Helper()
	e.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		e.pg, e.err = StartPostgres(ctx)
		if e.err == nil && e.withRabbitMQ {
			e.mq, e.err = StartRabbitMQ(ctx)
		}
	})
	if e.err != nil {
		t.Fatalf("integration environment: %v", e.err)
	}
	return e.pg, e.mq
}

// Close terminates whatever was started.
func (e *Env) Close() {
	if e.pg != nil {
		e.pg.Close()
	}
	if e.mq != nil {
		e.mq.Close()
	}
}
