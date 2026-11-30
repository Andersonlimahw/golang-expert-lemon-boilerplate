package observability

import (
	"context"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

func TestOperationalCollectorCountsOnlyUnpublishedOutboxRows(t *testing.T) {
	pool := testinfra.Postgres(t)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO outbox_events (
			id, aggregate_type, aggregate_id, event_type, payload, occurred_at, published_at, attempts
		) VALUES
			('00000000-0000-4000-8000-000000000001', 'payment', '00000000-0000-4000-8000-000000000101', 'Published', '{}'::jsonb, NOW() - INTERVAL '10 minutes', NOW() - INTERVAL '9 minutes', 0),
			('00000000-0000-4000-8000-000000000004', 'payment', '00000000-0000-4000-8000-000000000104', 'PublishedParked', '{}'::jsonb, NOW() - INTERVAL '12 minutes', NOW() - INTERVAL '11 minutes', $1),
			('00000000-0000-4000-8000-000000000002', 'payment', '00000000-0000-4000-8000-000000000102', 'Pending', '{}'::jsonb, NOW() - INTERVAL '2 minutes', NULL, 0),
			('00000000-0000-4000-8000-000000000003', 'payment', '00000000-0000-4000-8000-000000000103', 'Parked', '{}'::jsonb, NOW() - INTERVAL '10 minutes', NULL, $1)
	`, ParkedAttempts)
	if err != nil {
		t.Fatalf("insert outbox fixtures: %v", err)
	}

	registry := prometheus.NewRegistry()
	if err := registry.Register(NewOperationalCollector(pool, nil, nil, nil)); err != nil {
		t.Fatalf("register operational collector: %v", err)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather operational metrics: %v", err)
	}
	values := make(map[string]float64, len(families))
	for _, family := range families {
		if len(family.Metric) == 1 && family.Metric[0].Gauge != nil {
			values[family.GetName()] = family.Metric[0].GetGauge().GetValue()
		}
	}
	if got := values["payments_outbox_pending"]; got != 1 {
		t.Errorf("pending outbox metric = %v, want 1 unpublished eligible row", got)
	}
	if got := values["payments_outbox_parked"]; got != 1 {
		t.Errorf("parked outbox metric = %v, want 1 unpublished parked row", got)
	}
	if got := values["payments_outbox_lag_seconds"]; got < 119 || got > 121 {
		t.Errorf("outbox lag metric = %v seconds, want about 120", got)
	}
}
