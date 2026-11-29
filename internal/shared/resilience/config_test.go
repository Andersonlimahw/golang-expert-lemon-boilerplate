package resilience

import (
	"strings"
	"testing"
	"time"
)

func TestProfilesMatchJavaReference(t *testing.T) {
	cases := map[string]Config{
		ProfileDefault: {
			MaxAttempts: 3, WaitDuration: 100 * time.Millisecond, BackoffMultiplier: 2, RandomizationFactor: 0.5,
			SlidingWindowSize: 12, MinimumCalls: 12, FailureRateThreshold: 50, OpenDuration: 20 * time.Second,
			HalfOpenCalls: 2, MaxConcurrentCalls: 25, Timeout: 800 * time.Millisecond,
		},
		ProfileLocal: {
			MaxAttempts: 4, WaitDuration: 250 * time.Millisecond, BackoffMultiplier: 2, RandomizationFactor: 0.5,
			SlidingWindowSize: 16, MinimumCalls: 16, FailureRateThreshold: 60, OpenDuration: 10 * time.Second,
			HalfOpenCalls: 2, MaxConcurrentCalls: 8, Timeout: 2 * time.Second,
		},
		ProfileProduction: {
			MaxAttempts: 2, WaitDuration: 200 * time.Millisecond, BackoffMultiplier: 2, RandomizationFactor: 0.5,
			SlidingWindowSize: 20, MinimumCalls: 20, FailureRateThreshold: 40, OpenDuration: 30 * time.Second,
			HalfOpenCalls: 3, MaxConcurrentCalls: 50, Timeout: 400 * time.Millisecond,
		},
	}
	for name, want := range cases {
		got, err := ProfileConfig(name)
		if err != nil {
			t.Fatalf("ProfileConfig(%q): %v", name, err)
		}
		if got != want {
			t.Errorf("ProfileConfig(%q) = %+v, want %+v", name, got, want)
		}
		if err := got.Validate(); err != nil {
			t.Errorf("profile %q is invalid: %v", name, err)
		}
	}
}

func TestConfigFromEnvSelectsProfile(t *testing.T) {
	cases := map[string]Config{
		"":           DefaultConfig(),
		"default":    DefaultConfig(),
		"local":      LocalConfig(),
		" LOCAL ":    LocalConfig(),
		"production": ProductionConfig(),
	}
	for value, want := range cases {
		got, err := ConfigFromEnv(func(key string) string {
			if key != EnvVar {
				t.Fatalf("read unexpected env %q", key)
			}
			return value
		})
		if err != nil || got != want {
			t.Errorf("PAYMENTS_ENV=%q: got (%+v, %v), want %+v", value, got, err, want)
		}
	}
	if _, err := ConfigFromEnv(func(string) string { return "prod" }); err == nil {
		t.Fatal("unknown PAYMENTS_ENV must be rejected")
	}
}

func TestValidateRejectsMinimumCallsBelowAttempts(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MinimumCalls = cfg.MaxAttempts - 1
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "minimum calls must be at least max attempts") {
		t.Fatalf("Validate() = %v, want minimum-calls error", err)
	}
	if _, err := New(cfg); err == nil {
		t.Fatal("New must reject an invalid config")
	}
}

func TestMaxBudget(t *testing.T) {
	// Default: 3 attempts * 800ms + (100ms*1.5) + (200ms*1.5).
	if got, want := DefaultConfig().MaxBudget(), 2400*time.Millisecond+450*time.Millisecond; got != want {
		t.Fatalf("MaxBudget() = %s, want %s", got, want)
	}
}
