package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestTracingConfigFromEnv(t *testing.T) {
	tests := []struct {
		name         string
		env          map[string]string
		production   bool
		wantEndpoint string
		wantSample   float64
		wantError    bool
	}{
		{name: "local samples all traces", wantSample: 1},
		{name: "production samples ten percent", production: true, wantSample: 0.1},
		{name: "trace endpoint overrides general endpoint", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "https://traces.example/v1/traces"}, wantEndpoint: "https://traces.example/v1/traces", wantSample: 1},
		{name: "general endpoint is fallback", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318"}, wantEndpoint: "http://collector:4318", wantSample: 1},
		{name: "rejects relative endpoint", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "/v1/traces"}, wantError: true},
		{name: "rejects endpoint with embedded credentials", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://user:secret@collector:4318"}, wantError: true},
		{name: "rejects sampling above one", env: map[string]string{"TRACING_SAMPLING_PROBABILITY": "1.1"}, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg, err := TracingConfigFromEnv(func(name string) string { return test.env[name] }, test.production)
			if (err != nil) != test.wantError {
				t.Fatalf("TracingConfigFromEnv() error = %v, wantError %t", err, test.wantError)
			}
			if err != nil {
				return
			}
			if cfg.Endpoint != test.wantEndpoint || cfg.Probability != test.wantSample {
				t.Fatalf("config = (%q, %v), want (%q, %v)", cfg.Endpoint, cfg.Probability, test.wantEndpoint, test.wantSample)
			}
		})
	}
}

func TestNewLoggerAddsTraceIdentifiersWithoutLeakingThemWhenAbsent(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(traceHandler{slog.NewJSONHandler(&output, nil)})
	traceID, err := trace.TraceIDFromHex("0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	span := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled}))
	logger.InfoContext(span, "request handled")
	logger.Info("startup")
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d log lines, want 2", len(lines))
	}
	var request, startup map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &request); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &startup); err != nil {
		t.Fatal(err)
	}
	if request["trace_id"] != traceID.String() || request["span_id"] != spanID.String() {
		t.Fatalf("request log missing trace identifiers: %v", request)
	}
	if _, ok := startup["trace_id"]; ok {
		t.Fatalf("startup log has a trace id without a span: %v", startup)
	}
}
