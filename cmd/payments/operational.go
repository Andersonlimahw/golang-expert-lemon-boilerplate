package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"

	apispec "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/api"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/observability"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
)

// operationalSurface owns request instrumentation and the protected
// metrics/docs routes. Health and info stay public in newRouter.
type operationalSurface struct {
	registry     *prometheus.Registry
	verifier     sharedweb.TokenVerifier
	metricsToken string
	docsEnabled  bool
	openAPIJSON  []byte
}

func newOperationalSurface(getenv func(string) string, registry *prometheus.Registry, verifier sharedweb.TokenVerifier, metricsToken string) (*operationalSurface, error) {
	if registry == nil {
		return nil, fmt.Errorf("operational surface: registry is required")
	}
	publicExposure, err := boolEnv(getenv, "EXPOSE_PUBLIC_DOCS_AND_METRICS", false)
	if err != nil {
		return nil, err
	}
	if publicExposure {
		return nil, fmt.Errorf("operational surface: public metrics and docs exposure is not supported")
	}
	apiDocs, err := boolEnv(getenv, "API_DOCS_ENABLED", false)
	if err != nil {
		return nil, err
	}
	legacyDocs, err := boolEnv(getenv, "SPRINGDOC_ENABLED", apiDocs)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(getenv("API_DOCS_ENABLED")) != "" && strings.TrimSpace(getenv("SPRINGDOC_ENABLED")) != "" && apiDocs != legacyDocs {
		return nil, fmt.Errorf("operational surface: API_DOCS_ENABLED and SPRINGDOC_ENABLED must agree when both are set")
	}
	if verifier == nil {
		return nil, fmt.Errorf("operational surface: a token verifier is required to protect metrics and docs")
	}
	spec, err := apispec.JSON()
	if err != nil {
		return nil, err
	}
	metricsToken = strings.TrimSpace(metricsToken)
	if metricsToken != "" && len(metricsToken) < 32 {
		return nil, fmt.Errorf("operational surface: metrics scrape token must contain at least 32 characters")
	}
	return &operationalSurface{registry: registry, verifier: verifier, metricsToken: metricsToken, docsEnabled: legacyDocs, openAPIJSON: spec}, nil
}

// metricsScrapeTokenFromEnv reads the optional bearer token from a mounted
// secret file. The value itself is never included in an error or log.
func metricsScrapeTokenFromEnv(getenv func(string) string) (string, error) {
	path := strings.TrimSpace(getenv("METRICS_SCRAPE_TOKEN_FILE"))
	environmentToken := strings.TrimSpace(getenv("METRICS_SCRAPE_TOKEN"))
	if path == "" {
		if environmentToken != "" && len(environmentToken) < 32 {
			return "", fmt.Errorf("operational surface: metrics scrape token must contain at least 32 characters")
		}
		return environmentToken, nil
	}
	if environmentToken != "" {
		return "", fmt.Errorf("operational surface: configure only one of METRICS_SCRAPE_TOKEN_FILE or METRICS_SCRAPE_TOKEN")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("operational surface: metrics scrape token file is unavailable")
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("operational surface: metrics scrape token must be a regular file")
	}
	value, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("operational surface: metrics scrape token file cannot be read")
	}
	token := strings.TrimSpace(string(value))
	if len(token) < 32 {
		return "", fmt.Errorf("operational surface: metrics scrape token must contain at least 32 characters")
	}
	return token, nil
}

// Instrument must be mounted before business routes so their handlers are
// traced and measured.
func (s *operationalSurface) Instrument(router gin.IRouter) {
	router.Use(otelgin.Middleware(observability.ServiceName), observability.HTTPMetrics(s.registry))
}

// Mount registers metrics and, when enabled, the OpenAPI document.
func (s *operationalSurface) Mount(router gin.IRouter) {
	ops := router.Group("/actuator", s.metricsGuard()...)
	ops.GET("/prometheus", gin.WrapH(promhttp.HandlerFor(s.registry, promhttp.HandlerOpts{})))
	ops.GET("/metrics", s.metricNames)
	ops.GET("/metrics/:name", s.metric)
	if !s.docsEnabled {
		return
	}
	docs := router.Group("", s.guard()...)
	docs.GET("/v3/api-docs", func(c *gin.Context) { c.Data(http.StatusOK, "application/json", s.openAPIJSON) })
	docs.GET("/v3/api-docs.yaml", func(c *gin.Context) { c.Data(http.StatusOK, "application/yaml", apispec.YAML()) })
	docs.GET("/swagger-ui.html", func(c *gin.Context) { c.Redirect(http.StatusFound, "/swagger-ui/index.html") })
	docs.GET("/swagger-ui/*any", func(c *gin.Context) {
		// No third-party UI bundle is shipped; this page links the contract so
		// local tools (Postman, IDEs) can import it.
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Payments Platform API</title></head>`+
			`<body><h1>Payments Platform API</h1><p>OpenAPI: <a href="/v3/api-docs">JSON</a> · <a href="/v3/api-docs.yaml">YAML</a></p></body></html>`))
	})
}

func (s *operationalSurface) guard() []gin.HandlerFunc {
	return []gin.HandlerFunc{sharedweb.RequireBearer(s.verifier), func(c *gin.Context) {
		principal, ok := sharedweb.PrincipalFrom(c)
		if !ok || !principal.HasRole("ADMIN") {
			sharedweb.Abort(c, http.StatusForbidden, "Forbidden", "Access is denied.")
			return
		}
		c.Next()
	}}
}

func (s *operationalSurface) metricsGuard() []gin.HandlerFunc {
	verifier := metricsTokenVerifier{base: s.verifier, token: s.metricsToken}
	return []gin.HandlerFunc{sharedweb.RequireBearer(verifier), func(c *gin.Context) {
		principal, ok := sharedweb.PrincipalFrom(c)
		if !ok || !principal.HasRole("ADMIN") {
			sharedweb.Abort(c, http.StatusForbidden, "Forbidden", "Access is denied.")
			return
		}
		c.Next()
	}}
}

type metricsTokenVerifier struct {
	base  sharedweb.TokenVerifier
	token string
}

func (v metricsTokenVerifier) VerifyAccessToken(rawToken string) (sharedweb.Principal, error) {
	provided := sha256.Sum256([]byte(rawToken))
	expected := sha256.Sum256([]byte(v.token))
	if v.token != "" && subtle.ConstantTimeCompare(provided[:], expected[:]) == 1 {
		return sharedweb.Principal{UserID: "metrics-scraper", Roles: []string{"ADMIN"}}, nil
	}
	return v.base.VerifyAccessToken(rawToken)
}

func (s *operationalSurface) metricNames(c *gin.Context) {
	families, err := s.registry.Gather()
	if err != nil {
		sharedweb.Abort(c, http.StatusInternalServerError, "Internal Server Error", "An unexpected error occurred.")
		return
	}
	names := make([]string, 0, len(families))
	for _, family := range families {
		names = append(names, family.GetName())
	}
	sort.Strings(names)
	c.JSON(http.StatusOK, gin.H{"names": names})
}

type measurement struct {
	Statistic string  `json:"statistic"`
	Value     float64 `json:"value"`
}

func (s *operationalSurface) metric(c *gin.Context) {
	name := strings.TrimSpace(c.Param("name"))
	families, err := s.registry.Gather()
	if err != nil {
		sharedweb.Abort(c, http.StatusInternalServerError, "Internal Server Error", "An unexpected error occurred.")
		return
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		c.JSON(http.StatusOK, gin.H{"name": name, "measurements": aggregate(family)})
		return
	}
	sharedweb.Abort(c, http.StatusNotFound, "Resource Not Found", "The requested resource was not found.")
}

func aggregate(family *dto.MetricFamily) []measurement {
	var value, count, total float64
	for _, m := range family.GetMetric() {
		switch family.GetType() {
		case dto.MetricType_COUNTER:
			value += m.GetCounter().GetValue()
		case dto.MetricType_GAUGE:
			value += m.GetGauge().GetValue()
		case dto.MetricType_HISTOGRAM:
			count += float64(m.GetHistogram().GetSampleCount())
			total += m.GetHistogram().GetSampleSum()
		case dto.MetricType_SUMMARY:
			count += float64(m.GetSummary().GetSampleCount())
			total += m.GetSummary().GetSampleSum()
		default:
			value += m.GetUntyped().GetValue()
		}
	}
	switch family.GetType() {
	case dto.MetricType_HISTOGRAM, dto.MetricType_SUMMARY:
		return []measurement{{Statistic: "COUNT", Value: count}, {Statistic: "TOTAL", Value: total}}
	default:
		return []measurement{{Statistic: "VALUE", Value: value}}
	}
}

func boolEnv(getenv func(string) string, name string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", name)
	}
	return value, nil
}
