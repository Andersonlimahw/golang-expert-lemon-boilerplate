package observability

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
)

func TestHTTPMetricsUsesRouteTemplates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registry := prometheus.NewRegistry()
	router := gin.New()
	router.Use(HTTPMetrics(registry))
	router.GET("/payments/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for _, id := range []string{"payment-1", "payment-2"} {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/payments/"+id, nil))
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "http_server_requests_seconds" {
			continue
		}
		if len(family.Metric) != 1 {
			t.Fatalf("got %d metric label sets, want 1", len(family.Metric))
		}
		labels := map[string]string{}
		for _, label := range family.Metric[0].Label {
			labels[label.GetName()] = label.GetValue()
		}
		if labels["uri"] != "/payments/:id" || labels["status"] != "204" || labels["method"] != "GET" {
			t.Fatalf("unexpected metric labels: %v", labels)
		}
		return
	}
	t.Fatal("HTTP metric family not gathered")
}

func TestHTTPMetricsBoundsUnknownMethods(t *testing.T) {
	gin.SetMode(gin.TestMode)
	registry := prometheus.NewRegistry()
	router := gin.New()
	router.Use(HTTPMetrics(registry))
	for _, method := range []string{"SCAN1", "SCAN2", "SCAN3"} {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/unknown", nil))
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "http_server_requests_seconds" {
			continue
		}
		if len(family.Metric) != 1 {
			t.Fatalf("got %d metric label sets, want 1", len(family.Metric))
		}
		for _, label := range family.Metric[0].Label {
			if label.GetName() == "method" && label.GetValue() != "OTHER" {
				t.Fatalf("method label = %q, want OTHER", label.GetValue())
			}
		}
		return
	}
	t.Fatal("HTTP metric family not gathered")
}

func TestOperationalCollectorCachesQueueDepths(t *testing.T) {
	var calls atomic.Int64
	collector := NewOperationalCollector(nil, func(context.Context) (map[string]int, error) {
		calls.Add(1)
		return map[string]int{"notifications": 7}, nil
	}, map[string]string{"notifications": "main"}, nil)
	registry := prometheus.NewRegistry()
	if err := registry.Register(collector); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := registry.Gather(); err != nil {
			t.Fatal(err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("queue depth callback calls = %d, want 1", got)
	}
}

func TestOperationalCollectorRetriesQueueDepthsAfterFailure(t *testing.T) {
	var calls atomic.Int64
	collector := NewOperationalCollector(nil, func(context.Context) (map[string]int, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("broker not reachable yet")
		}
		return map[string]int{"notifications": 3}, nil
	}, map[string]string{"notifications": "main"}, nil)
	registry := prometheus.NewRegistry()
	if err := registry.Register(collector); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Gather(); err != nil {
		t.Fatal(err)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("queue depth callback calls = %d, want 2 (failure must not be cached)", got)
	}
	for _, family := range families {
		if family.GetName() == "payments_queue_messages" && len(family.Metric) == 1 {
			return
		}
	}
	t.Fatal("queue depth series missing after a successful retry")
}
