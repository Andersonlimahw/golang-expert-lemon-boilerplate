// Package main is the composition root and CLI of the payments platform.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
)

// newRouter wires the public operational surface. Business modules are
// attached here as they are implemented; nothing else may own routing.
func newRouter() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())

	operational := router.Group("/actuator")
	operational.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "UP"})
	})
	operational.GET("/info", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"service": "payments", "api": "v1"})
	})

	return router
}

func main() {
	addr := os.Getenv("PAYMENTS_ADDR")
	if addr == "" {
		// docs/spec/payments-platform-go.md: the API listens on 18080 locally
		// so it can run alongside the Java reference stack.
		addr = "127.0.0.1:18080"
	}

	server := &http.Server{
		Addr:              addr,
		Handler:           newRouter(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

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
		// crash loops under Docker/Kubernetes/systemd.
		slog.Error("listen failed", "err", err)
		os.Exit(1)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			slog.Error("graceful shutdown failed", "err", err)
			os.Exit(1)
		}
	}
}
