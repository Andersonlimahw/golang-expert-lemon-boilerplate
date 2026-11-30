package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
)

type operationalVerifier map[string]sharedweb.Principal

func (v operationalVerifier) VerifyAccessToken(token string) (sharedweb.Principal, error) {
	principal, ok := v[token]
	if !ok {
		return sharedweb.Principal{}, errors.New("invalid token")
	}
	return principal, nil
}

func TestOperationalSurfaceDefaultsAndAccessControl(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registry := prometheus.NewRegistry()
	registry.MustRegister(prometheus.NewGauge(prometheus.GaugeOpts{Name: "test_ready", Help: "Test readiness."}))
	verifier := operationalVerifier{
		"admin": {UserID: "admin-user", Roles: []string{"ADMIN"}},
		"user":  {UserID: "regular-user", Roles: []string{"USER"}},
	}

	surface, err := newOperationalSurface(func(string) string { return "" }, registry, verifier, "")
	if err != nil {
		t.Fatalf("newOperationalSurface() error = %v", err)
	}
	if surface.docsEnabled {
		t.Fatal("API docs are enabled by default")
	}
	router := gin.New()
	surface.Mount(router)

	tests := []struct {
		name       string
		path       string
		token      string
		wantStatus int
	}{
		{name: "metrics require authentication", path: "/actuator/prometheus", wantStatus: http.StatusUnauthorized},
		{name: "metrics require admin", path: "/actuator/prometheus", token: "user", wantStatus: http.StatusForbidden},
		{name: "admin can scrape metrics", path: "/actuator/prometheus", token: "admin", wantStatus: http.StatusOK},
		{name: "docs are disabled by default", path: "/v3/api-docs", token: "admin", wantStatus: http.StatusNotFound},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			router.ServeHTTP(recorder, request)
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, test.wantStatus, recorder.Body.String())
			}
		})
	}
}

func TestOperationalSurfaceDocsCanBeEnabledButStayProtected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registry := prometheus.NewRegistry()
	verifier := operationalVerifier{"admin": {UserID: "admin-user", Roles: []string{"ADMIN"}}}
	getenv := func(name string) string {
		if name == "API_DOCS_ENABLED" {
			return "true"
		}
		return ""
	}
	surface, err := newOperationalSurface(getenv, registry, verifier, "")
	if err != nil {
		t.Fatalf("newOperationalSurface() error = %v", err)
	}
	router := gin.New()
	surface.Mount(router)
	for _, test := range []struct {
		name       string
		token      string
		wantStatus int
	}{
		{name: "unauthenticated request", wantStatus: http.StatusUnauthorized},
		{name: "admin request", token: "admin", wantStatus: http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v3/api-docs", nil)
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			router.ServeHTTP(recorder, request)
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, test.wantStatus)
			}
		})
	}
}

func TestOperationalSurfaceRejectsPublicExposureAndConflictingDocsFlags(t *testing.T) {
	registry := prometheus.NewRegistry()
	verifier := operationalVerifier{"admin": {UserID: "admin-user", Roles: []string{"ADMIN"}}}
	for _, test := range []struct {
		name string
		env  map[string]string
	}{
		{name: "public endpoints", env: map[string]string{"EXPOSE_PUBLIC_DOCS_AND_METRICS": "true"}},
		{name: "conflicting documentation flags", env: map[string]string{"API_DOCS_ENABLED": "true", "SPRINGDOC_ENABLED": "false"}},
		{name: "invalid documentation flag", env: map[string]string{"API_DOCS_ENABLED": "yes"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := newOperationalSurface(func(name string) string { return test.env[name] }, registry, verifier, "")
			if err == nil {
				t.Fatal("newOperationalSurface() accepted unsafe or invalid configuration")
			}
		})
	}
}

func TestMetricsScrapeTokenCanScrapeMetricsButNotDocs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registry := prometheus.NewRegistry()
	verifier := operationalVerifier{"admin": {UserID: "admin-user", Roles: []string{"ADMIN"}}}
	const token = "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	surface, err := newOperationalSurface(func(name string) string {
		if name == "API_DOCS_ENABLED" {
			return "true"
		}
		return ""
	}, registry, verifier, token)
	if err != nil {
		t.Fatalf("newOperationalSurface() error = %v", err)
	}
	router := gin.New()
	surface.Mount(router)
	for _, test := range []struct {
		path       string
		token      string
		wantStatus int
	}{
		{path: "/actuator/prometheus", token: token, wantStatus: http.StatusOK},
		{path: "/v3/api-docs", token: token, wantStatus: http.StatusUnauthorized},
	} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("Authorization", "Bearer "+test.token)
		router.ServeHTTP(recorder, request)
		if recorder.Code != test.wantStatus {
			t.Fatalf("GET %s status = %d, want %d", test.path, recorder.Code, test.wantStatus)
		}
	}
}

func TestMetricsScrapeTokenFromEnv(t *testing.T) {
	const token = "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	t.Run("environment value", func(t *testing.T) {
		got, err := metricsScrapeTokenFromEnv(func(name string) string {
			if name == "METRICS_SCRAPE_TOKEN" {
				return token
			}
			return ""
		})
		if err != nil || got != token {
			t.Fatalf("metricsScrapeTokenFromEnv() = %q, %v", got, err)
		}
	})
	t.Run("file value", func(t *testing.T) {
		path := t.TempDir() + "/token"
		if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := metricsScrapeTokenFromEnv(func(name string) string {
			if name == "METRICS_SCRAPE_TOKEN_FILE" {
				return path
			}
			return ""
		})
		if err != nil || got != token {
			t.Fatalf("metricsScrapeTokenFromEnv() = %q, %v", got, err)
		}
	})
	t.Run("refuses two sources", func(t *testing.T) {
		_, err := metricsScrapeTokenFromEnv(func(name string) string {
			switch name {
			case "METRICS_SCRAPE_TOKEN_FILE":
				return "/does/not/need/to/exist"
			case "METRICS_SCRAPE_TOKEN":
				return token
			default:
				return ""
			}
		})
		if err == nil {
			t.Fatal("metricsScrapeTokenFromEnv() accepted two sources")
		}
	})
}
