package outbox

import (
	"testing"
	"time"
)

func TestRuntimeConfigFromEnvDefaultsAndReferenceDurations(t *testing.T) {
	cfg, err := RuntimeConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Interval != time.Hour || cfg.Cleanup.PublishedOutboxTTL != 7*24*time.Hour ||
		cfg.Cleanup.ProcessedEventsTTL != 30*24*time.Hour || cfg.Cleanup.ExpiredRefreshTokensTTL != 7*24*time.Hour ||
		cfg.Cleanup.BatchSize != 500 || cfg.Cleanup.MaxBatches != 20 {
		t.Fatalf("default config = %+v", cfg)
	}
	values := map[string]string{
		"RETENTION_CLEANUP_INTERVAL_MS":    "90000",
		"PUBLISHED_OUTBOX_RETENTION":       "P14D",
		"PROCESSED_EVENTS_RETENTION":       "P60D",
		"EXPIRED_REFRESH_TOKENS_RETENTION": "PT12H",
	}
	cfg, err = RuntimeConfigFromEnv(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Interval != 90*time.Second || cfg.Cleanup.PublishedOutboxTTL != 14*24*time.Hour ||
		cfg.Cleanup.ProcessedEventsTTL != 60*24*time.Hour || cfg.Cleanup.ExpiredRefreshTokensTTL != 12*time.Hour {
		t.Fatalf("configured values = %+v", cfg)
	}
}

func TestRuntimeConfigFromEnvRejectsInvalidValues(t *testing.T) {
	for name, value := range map[string]string{
		"RETENTION_CLEANUP_INTERVAL_MS":    "0",
		"PUBLISHED_OUTBOX_RETENTION":       "P0D",
		"PROCESSED_EVENTS_RETENTION":       "forever",
		"EXPIRED_REFRESH_TOKENS_RETENTION": "PT",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := RuntimeConfigFromEnv(func(key string) string {
				if key == name {
					return value
				}
				return ""
			})
			if err == nil {
				t.Fatal("expected invalid configuration error")
			}
		})
	}
}
