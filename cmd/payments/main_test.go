package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type stubDatabase struct{ err error }

func (database stubDatabase) Ping(context.Context) error { return database.err }

func TestOperationalSurface(t *testing.T) {
	router := newRouter(stubDatabase{})

	tests := []struct {
		name       string
		path       string
		wantStatus int
		wantBody   string
	}{
		{name: "health is ready", path: "/actuator/health", wantStatus: http.StatusOK, wantBody: "UP"},
		{name: "readiness is ready", path: "/actuator/health/readiness", wantStatus: http.StatusOK, wantBody: "UP"},
		{name: "liveness is independent of database", path: "/actuator/health/liveness", wantStatus: http.StatusOK, wantBody: "UP"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, test.path, nil))
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, test.wantStatus)
			}
			var body map[string]string
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if body["status"] != test.wantBody {
				t.Fatalf("status field = %q, want %q", body["status"], test.wantBody)
			}
		})
	}

	t.Run("info is public", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/actuator/info", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
		}
	})

	t.Run("unknown routes are not found", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/actuator/unknown", nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
		}
	})

	t.Run("database failure makes readiness unavailable without leaking details", func(t *testing.T) {
		failedRouter := newRouter(stubDatabase{err: errors.New("postgres://user:secret@db:5432/payments failed")})
		recorder := httptest.NewRecorder()
		failedRouter.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/actuator/health/readiness", nil))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
		}
		if got := recorder.Body.String(); got != `{"status":"DOWN"}` {
			t.Fatalf("body exposes readiness details: %q", got)
		}
	})
}

func TestResolveMode(t *testing.T) {
	getenv := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	tests := []struct {
		name       string
		args       []string
		env        map[string]string
		wantMode   runMode
		wantTarget string
		wantError  bool
	}{
		{name: "defaults to serve", wantMode: modeServe},
		{name: "migration compatibility environment", env: map[string]string{"APP_MIGRATION_ONLY": "true"}, wantMode: modeMigrate},
		{name: "projection compatibility environment", env: map[string]string{"APP_PROJECTION_REBUILD": "payment-history"}, wantMode: modeRebuild, wantTarget: "payment-history"},
		{name: "rejects simultaneous maintenance modes", env: map[string]string{"APP_MIGRATION_ONLY": "true", "APP_PROJECTION_REBUILD": "notifications"}, wantError: true},
		{name: "rejects invalid migration flag", env: map[string]string{"APP_MIGRATION_ONLY": "yes"}, wantError: true},
		{name: "CLI overrides environment modes", args: []string{"serve"}, env: map[string]string{"APP_MIGRATION_ONLY": "true", "APP_PROJECTION_REBUILD": "notifications"}, wantMode: modeServe},
		{name: "CLI migration mode", args: []string{"migrate"}, env: map[string]string{"APP_MIGRATION_ONLY": "false"}, wantMode: modeMigrate},
		{name: "CLI projection mode", args: []string{"rebuild-projection", "notifications"}, wantMode: modeRebuild, wantTarget: "notifications"},
		{name: "rejects unknown CLI mode", args: []string{"destroy"}, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mode, target, err := resolveMode(test.args, getenv(test.env))
			if (err != nil) != test.wantError {
				t.Fatalf("resolveMode() error = %v, wantError %t", err, test.wantError)
			}
			if err != nil {
				return
			}
			if mode != test.wantMode || target != test.wantTarget {
				t.Fatalf("resolveMode() = (%q, %q), want (%q, %q)", mode, target, test.wantMode, test.wantTarget)
			}
		})
	}
}

func TestListenerAddr(t *testing.T) {
	tests := []struct {
		name      string
		env       map[string]string
		want      string
		wantError bool
	}{
		{name: "local loopback default", want: "127.0.0.1:18080"},
		{name: "explicit address wins", env: map[string]string{"PAYMENTS_ADDR": "127.0.0.1:18081", "PORT": "8080"}, want: "127.0.0.1:18081"},
		{name: "platform port binds all interfaces", env: map[string]string{"PORT": "8080"}, want: ":8080"},
		{name: "reject invalid port", env: map[string]string{"PORT": "70000"}, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			addr, err := listenerAddr(func(name string) string { return test.env[name] })
			if (err != nil) != test.wantError {
				t.Fatalf("listenerAddr() error = %v, wantError %t", err, test.wantError)
			}
			if err == nil && addr != test.want {
				t.Fatalf("listenerAddr() = %q, want %q", addr, test.want)
			}
		})
	}
}

func TestStripeWebhookSecretEnvironmentPolicy(t *testing.T) {
	tests := []struct {
		name      string
		env       map[string]string
		want      string
		wantError bool
	}{
		{name: "local default", env: map[string]string{}, want: localStripeWebhookSecret},
		{name: "local configured", env: map[string]string{"STRIPE_WEBHOOK_SECRET": "whsec_test"}, want: "whsec_test"},
		{name: "production requires a secret", env: map[string]string{"PAYMENTS_ENV": "production"}, wantError: true},
		{name: "production rejects local default", env: map[string]string{"PAYMENTS_ENV": "prod", "STRIPE_WEBHOOK_SECRET": localStripeWebhookSecret}, wantError: true},
		{name: "production accepts configured secret", env: map[string]string{"PAYMENTS_ENV": "production", "STRIPE_WEBHOOK_SECRET": "whsec_external"}, want: "whsec_external"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			getenv := func(name string) string { return test.env[name] }
			got, err := stripeWebhookSecret(getenv)
			if (err != nil) != test.wantError || (err == nil && got != test.want) {
				t.Fatalf("stripeWebhookSecret() = %q, %v; want %q, error=%t", got, err, test.want, test.wantError)
			}
		})
	}
}
