package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	paypg "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/messaging"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/outbox"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/projection"
	"github.com/jackc/pgx/v5/pgxpool"
)

func startBackgroundWorkers(ctx context.Context, pool *pgxpool.Pool, store *eventstore.Store, notifications *notificationsModule) (func() error, error) {
	runner, err := projection.NewRunner(pool, store, []projection.Projector{
		paypg.HistoryProjector{},
		notifications.projector,
	}, projection.DefaultBatchSize, slog.Default())
	if err != nil {
		return nil, err
	}
	retentionConfig, err := outbox.RuntimeConfigFromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}

	var (
		rabbitURL string
		cfg       messaging.Config
		publisher *messaging.Publisher
		relay     *outbox.Relay
	)
	rabbitURL, err = messaging.ResolveURL(os.Getenv)
	if err != nil {
		if errors.Is(err, messaging.ErrMissingURL) && !isProduction(os.Getenv("PAYMENTS_ENV")) {
			slog.Warn("RabbitMQ URL is not configured; outbox publishing and notification consuming are disabled")
		} else {
			return nil, err
		}
	} else {
		cfg = messaging.Config{URL: rabbitURL, ConnectionName: "payments-notifications"}
		publisher = messaging.NewPublisher(cfg, messaging.PublisherOptions{DeclareTopology: true})
		relay, err = outbox.NewRelay(pool, publisher, outbox.RelayConfig{})
		if err != nil {
			return nil, err
		}
	}

	workerCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	run := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil && !errors.Is(err, context.Canceled) {
				slog.Warn("background worker stopped", "worker", name, "error", err)
			}
		}()
	}
	run("async-projections", func() error { return runner.Run(workerCtx, 250*time.Millisecond) })
	run("retention-cleanup", func() error { return runRetentionCleanup(workerCtx, pool, retentionConfig) })
	if relay != nil {
		run("outbox-relay", func() error { return relay.Run(workerCtx, 250*time.Millisecond) })
		run("notification-consumer", func() error { return runNotificationConsumer(workerCtx, cfg, notifications.consumer) })
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	stop := func() error {
		cancel()
		var stopErr error
		select {
		case <-done:
		case <-time.After(shutdownTime):
			stopErr = errors.New("background workers did not stop before the shutdown deadline")
		}
		if publisher != nil {
			stopErr = errors.Join(stopErr, publisher.Close())
		}
		return stopErr
	}
	return stop, nil
}

func runRetentionCleanup(ctx context.Context, pool *pgxpool.Pool, cfg outbox.RuntimeConfig) error {
	sweep := func() {
		sweepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		result, err := outbox.PurgeAged(sweepCtx, pool, time.Now().UTC(), cfg.Cleanup)
		if err != nil {
			slog.WarnContext(sweepCtx, "retention cleanup failed; next interval will retry", "error", err)
			return
		}
		if result.PublishedOutboxDeleted+result.ProcessedEventsDeleted+result.ExpiredRefreshTokensDeleted > 0 {
			slog.InfoContext(sweepCtx, "retention cleanup completed", "published_outbox_deleted", result.PublishedOutboxDeleted,
				"processed_events_deleted", result.ProcessedEventsDeleted, "expired_refresh_tokens_deleted", result.ExpiredRefreshTokensDeleted)
		}
	}
	sweep()
	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			sweep()
		}
	}
}

func runNotificationConsumer(ctx context.Context, cfg messaging.Config, consumer *messaging.Consumer) error {
	backoff := time.Second
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		conn, err := messaging.Dial(cfg)
		if err == nil {
			err = declareTopology(conn)
		}
		if err == nil {
			err = consumer.Run(ctx, conn)
		}
		if conn != nil {
			_ = conn.Close()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("notification consumer reconnecting", "broker", messaging.Redact(cfg.URL), "error", err)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, 15*time.Second)
	}
}

func declareTopology(conn *amqp.Connection) error {
	channel, err := conn.Channel()
	if err != nil {
		return err
	}
	if err := messaging.DeclareTopology(channel); err != nil {
		_ = channel.Close()
		return err
	}
	return channel.Close()
}

func isProduction(value string) bool {
	value = strings.TrimSpace(value)
	return strings.EqualFold(value, "prod") || strings.EqualFold(value, "production")
}
