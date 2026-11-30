// Package main is the composition root and CLI of the payments platform.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/config"
	notificationpostgres "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/adapters/postgres"
	paypg "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/maintenance"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/messaging"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/observability"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/projection"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
	"github.com/gin-gonic/gin"
)

type runMode string

const (
	modeServe    runMode = "serve"
	modeMigrate  runMode = "migrate"
	modeRebuild  runMode = "rebuild-projection"
	shutdownTime         = 10 * time.Second
)

type databasePinger interface {
	Ping(context.Context) error
}

// newRouter wires the public operational surface and the business modules
// passed as mounts; nothing else may own routing.
func newRouter(database databasePinger, mounts ...func(gin.IRouter)) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	// Client addresses come only from identityweb.ClientIP and the
	// TRUSTED_PROXY_CIDRS allow-list; Gin's own forwarded-header parsing is off.
	_ = router.SetTrustedProxies(nil)
	router.Use(gin.Recovery(), sharedweb.Correlation())
	router.NoRoute(func(c *gin.Context) {
		sharedweb.Abort(c, http.StatusNotFound, "Resource Not Found", "The requested resource was not found.")
	})
	for _, mount := range mounts {
		mount(router)
	}

	operational := router.Group("/actuator")
	operational.GET("/health", readinessHandler(database))
	operational.GET("/health/readiness", readinessHandler(database))
	operational.GET("/health/liveness", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "UP"})
	})
	operational.GET("/info", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"service": "payments", "api": "v1"})
	})

	return router
}

func readinessHandler(database databasePinger) gin.HandlerFunc {
	return func(c *gin.Context) {
		if database == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "DOWN"})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := database.Ping(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "DOWN"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "UP"})
	}
}

// brokerQueueDepths returns nil when no broker is configured so the metrics
// endpoint simply omits queue series.
func brokerQueueDepths(getenv func(string) string) observability.QueueDepthFunc {
	url, err := messaging.ResolveURL(getenv)
	if err != nil {
		return nil
	}
	cfg := messaging.Config{URL: url, ConnectionName: "payments-metrics"}
	return func(ctx context.Context) (map[string]int, error) { return messaging.QueueDepths(ctx, cfg) }
}

func resolveMode(args []string, getenv func(string) string) (runMode, string, error) {
	if len(args) > 0 {
		switch {
		case len(args) == 1 && (args[0] == string(modeServe) || args[0] == string(modeMigrate)):
			return runMode(args[0]), "", nil
		case len(args) == 2 && args[0] == string(modeRebuild) && strings.TrimSpace(args[1]) != "":
			return modeRebuild, strings.TrimSpace(args[1]), nil
		default:
			return "", "", errors.New("usage: payments [serve|migrate|rebuild-projection <name>]")
		}
	}

	migrationOnly := strings.TrimSpace(getenv("APP_MIGRATION_ONLY"))
	rebuildProjection := strings.TrimSpace(getenv("APP_PROJECTION_REBUILD"))
	if migrationOnly != "" && !strings.EqualFold(migrationOnly, "true") && !strings.EqualFold(migrationOnly, "false") {
		return "", "", errors.New("APP_MIGRATION_ONLY must be true or false")
	}
	if strings.EqualFold(migrationOnly, "true") && rebuildProjection != "" {
		return "", "", errors.New("APP_MIGRATION_ONLY and APP_PROJECTION_REBUILD are mutually exclusive")
	}
	if strings.EqualFold(migrationOnly, "true") {
		return modeMigrate, "", nil
	}
	if rebuildProjection != "" {
		return modeRebuild, rebuildProjection, nil
	}
	return modeServe, "", nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("payments stopped", "err", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	mode, projection, err := resolveMode(args, os.Getenv)
	if err != nil {
		return err
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if mode == modeMigrate {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return postgres.Migrate(ctx, databaseURL)
	}
	if mode == modeRebuild {
		return rebuildProjection(projection)
	}
	return serve(databaseURL)
}

func rebuildProjection(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("projection name is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	database, err := postgres.OpenPool(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer database.Close()
	identityConfig, err := config.Load()
	if err != nil {
		return err
	}
	protector, err := newPrivacyProtector(identityConfig.PrivacyKEKs)
	if err != nil {
		return err
	}
	guard, err := maintenance.AcquireRebuild(ctx, database)
	if err != nil {
		return err
	}
	defer func() { _ = guard.Close() }()
	store, err := newEventStore(protector)
	if err != nil {
		return err
	}
	var projector projection.Projector
	switch strings.TrimSpace(name) {
	case paypg.ProjectionHistory:
		projector = paypg.HistoryProjector{}
	case notificationpostgres.ProjectionName:
		projector = notificationpostgres.Projector{}
	default:
		return fmt.Errorf("unknown projection %q; known projections: %s, %s", name, paypg.ProjectionHistory, notificationpostgres.ProjectionName)
	}
	return projection.Rebuild(ctx, database, store, projector, projection.DefaultBatchSize)
}

func serve(databaseURL string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	slog.SetDefault(observability.NewLogger(slog.LevelInfo))
	// Configuration is validated before any connection so a bad deployment
	// fails fast and closed.
	identityConfig, err := config.Load()
	if err != nil {
		return err
	}
	tracingConfig, err := observability.TracingConfigFromEnv(os.Getenv, identityConfig.IsProduction())
	if err != nil {
		return err
	}
	shutdownTracing, err := observability.SetupTracing(ctx, tracingConfig)
	if err != nil {
		return err
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTracing(flushCtx); err != nil {
			slog.Warn("trace exporter shutdown incomplete", "error", err)
		}
	}()
	database, err := postgres.OpenPool(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer database.Close()
	guard, err := maintenance.AcquireServing(ctx, database)
	if err != nil {
		return err
	}
	defer func() {
		if err := guard.Close(); err != nil {
			slog.Warn("maintenance guard release failed", "error", err)
		}
	}()
	identity, err := newIdentityModule(ctx, database, identityConfig)
	if err != nil {
		return err
	}
	defer identity.Close()
	store, err := newEventStore(identity.Protector)
	if err != nil {
		return err
	}
	payments, err := newPaymentsModule(database, identity.redis, identity.Verifier, os.Getenv, store, identity.writeLimiter)
	if err != nil {
		return err
	}
	notifications, err := newNotificationsModule(database, identity.Verifier, payments.store)
	if err != nil {
		return err
	}
	stopWorkers, err := startBackgroundWorkers(ctx, database, payments.store, notifications)
	if err != nil {
		return err
	}
	defer func() {
		if err := stopWorkers(); err != nil {
			slog.Warn("background worker shutdown incomplete", "error", err)
		}
	}()

	registry := observability.NewRegistry()
	registry.MustRegister(observability.NewOperationalCollector(database, brokerQueueDepths(os.Getenv), map[string]string{
		messaging.QueueNotifications: "main", messaging.QueueNotificationsDLQ: "dlq",
	}, slog.Default()))
	if payments.cacheCollector != nil {
		registry.MustRegister(payments.cacheCollector)
	}
	metricsToken, err := metricsScrapeTokenFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	surface, err := newOperationalSurface(os.Getenv, registry, identity.Verifier, metricsToken)
	if err != nil {
		return err
	}

	addr, err := listenerAddr(os.Getenv)
	if err != nil {
		return err
	}

	server := &http.Server{
		Addr:              addr,
		Handler:           newRouter(database, surface.Instrument, surface.Mount, identity.Mount, payments.Mount, notifications.Mount),
		ReadHeaderTimeout: 10 * time.Second,
	}

	serverErr := make(chan error, 1)
	go func() {
		slog.Info("payments listening", "addr", addr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	select {
	case err := <-serverErr:
		// A failed bind must fail the process; exiting 0 here would mask
		// crash loops under Docker/Kubernetes/systemd. Listener errors carry
		// only the address and syscall, never configuration secrets.
		return fmt.Errorf("HTTP listener failed: %w", err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTime)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return errors.New("graceful shutdown failed")
		}
	}
	return nil
}

func listenerAddr(getenv func(string) string) (string, error) {
	if addr := strings.TrimSpace(getenv("PAYMENTS_ADDR")); addr != "" {
		return addr, nil
	}
	if rawPort := strings.TrimSpace(getenv("PORT")); rawPort != "" {
		port, err := strconv.Atoi(rawPort)
		if err != nil || port < 1 || port > 65535 {
			return "", errors.New("PORT must be an integer between 1 and 65535")
		}
		return net.JoinHostPort("", strconv.Itoa(port)), nil
	}
	// Local runs bind loopback so the Go app can coexist with the Java sample.
	return "127.0.0.1:18080", nil
}
