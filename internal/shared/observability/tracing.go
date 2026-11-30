package observability

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// ServiceName is the OpenTelemetry service.name of the API process.
const ServiceName = "payments-platform"

// TracingConfig is resolved from OTEL_EXPORTER_OTLP_TRACES_ENDPOINT (which
// takes precedence) or OTEL_EXPORTER_OTLP_ENDPOINT and
// TRACING_SAMPLING_PROBABILITY. An empty endpoint disables export.
type TracingConfig struct {
	Endpoint    string
	Probability float64
}

// TracingConfigFromEnv validates tracing settings without contacting the
// collector.
func TracingConfigFromEnv(getenv func(string) string, production bool) (TracingConfig, error) {
	probability := 1.0
	if production {
		probability = 0.1
	}
	endpoint := strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"))
	if endpoint == "" {
		endpoint = strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	}
	cfg := TracingConfig{Endpoint: endpoint, Probability: probability}
	if raw := strings.TrimSpace(getenv("TRACING_SAMPLING_PROBABILITY")); raw != "" {
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || value < 0 || value > 1 {
			return TracingConfig{}, errors.New("observability: TRACING_SAMPLING_PROBABILITY must be between 0 and 1")
		}
		cfg.Probability = value
	}
	if cfg.Endpoint != "" {
		parsed, err := url.Parse(cfg.Endpoint)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
			return TracingConfig{}, errors.New("observability: OTLP trace endpoint must be an absolute http:// or https:// URL without user information or fragment")
		}
	}
	return cfg, nil
}

// SetupTracing installs the global tracer provider and W3C propagators. The
// returned shutdown flushes pending spans.
func SetupTracing(ctx context.Context, cfg TracingConfig) (func(context.Context) error, error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	if cfg.Endpoint == "" {
		return func(context.Context) error { return nil }, nil
	}
	// otlptracehttp reads OTEL_EXPORTER_OTLP_* (endpoint, headers, TLS)
	// from the environment, including its trace-specific endpoint precedence.
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("observability: OTLP trace exporter: %w", err)
	}
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(attribute.String("service.name", ServiceName)))
	if err != nil {
		return nil, fmt.Errorf("observability: trace resource: %w", err)
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(2*time.Second)),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.Probability))),
	)
	otel.SetTracerProvider(provider)
	return provider.Shutdown, nil
}

// NewLogger returns a JSON slog logger that adds trace_id and span_id when the
// context carries a recorded span.
func NewLogger(level slog.Level) *slog.Logger {
	return slog.New(traceHandler{slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})})
}

type traceHandler struct{ slog.Handler }

func (h traceHandler) Handle(ctx context.Context, record slog.Record) error {
	if span := trace.SpanContextFromContext(ctx); span.IsValid() {
		record.AddAttrs(slog.String("trace_id", span.TraceID().String()), slog.String("span_id", span.SpanID().String()))
	}
	return h.Handler.Handle(ctx, record)
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceHandler{h.Handler.WithAttrs(attrs)}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{h.Handler.WithGroup(name)}
}
