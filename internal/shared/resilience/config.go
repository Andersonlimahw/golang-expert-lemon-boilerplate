// Package resilience wraps outbound provider calls in
// Retry(CircuitBreaker(Bulkhead(TimeLimiter(call)))), the order and the
// settings of the Java reference's Resilience4j "fraudScreening" instance.
// It uses only the standard library.
package resilience

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// EnvVar selects the profile: local, production or default (empty).
const EnvVar = "PAYMENTS_ENV"

// Profile names.
const (
	ProfileDefault    = "default"
	ProfileLocal      = "local"
	ProfileProduction = "production"
)

// Config holds every decorator setting.
type Config struct {
	// Retry.
	MaxAttempts         int           // total attempts, including the first
	WaitDuration        time.Duration // wait before the second attempt
	BackoffMultiplier   float64       // exponential multiplier between waits
	RandomizationFactor float64       // each wait is uniform in [w*(1-f), w*(1+f)]

	// Circuit breaker (count-based sliding window).
	SlidingWindowSize    int
	MinimumCalls         int
	FailureRateThreshold float64 // percent; the circuit opens at or above it
	OpenDuration         time.Duration
	HalfOpenCalls        int

	// Bulkhead: concurrent permits, no waiting.
	MaxConcurrentCalls int

	// Time limiter: per-attempt timeout.
	Timeout time.Duration
}

// DefaultConfig is the base profile (Java application.yml).
func DefaultConfig() Config {
	return Config{
		MaxAttempts:          3,
		WaitDuration:         100 * time.Millisecond,
		BackoffMultiplier:    2,
		RandomizationFactor:  0.5,
		SlidingWindowSize:    12,
		MinimumCalls:         12,
		FailureRateThreshold: 50,
		OpenDuration:         20 * time.Second,
		HalfOpenCalls:        2,
		MaxConcurrentCalls:   25,
		Timeout:              800 * time.Millisecond,
	}
}

// LocalConfig is the developer profile (Java application-local.yml). The
// half-open permits are inherited from the default profile.
func LocalConfig() Config {
	c := DefaultConfig()
	c.MaxAttempts = 4
	c.WaitDuration = 250 * time.Millisecond
	c.SlidingWindowSize = 16
	c.MinimumCalls = 16
	c.FailureRateThreshold = 60
	c.OpenDuration = 10 * time.Second
	c.MaxConcurrentCalls = 8
	c.Timeout = 2 * time.Second
	return c
}

// ProductionConfig is the production profile (Java application-prod.yml).
func ProductionConfig() Config {
	c := DefaultConfig()
	c.MaxAttempts = 2
	c.WaitDuration = 200 * time.Millisecond
	c.SlidingWindowSize = 20
	c.MinimumCalls = 20
	c.FailureRateThreshold = 40
	c.OpenDuration = 30 * time.Second
	c.HalfOpenCalls = 3
	c.MaxConcurrentCalls = 50
	c.Timeout = 400 * time.Millisecond
	return c
}

// ProfileConfig returns the named profile. An empty name is the default
// profile; an unknown name is an error so a typo never runs with defaults.
func ProfileConfig(name string) (Config, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", ProfileDefault:
		return DefaultConfig(), nil
	case ProfileLocal:
		return LocalConfig(), nil
	case ProfileProduction:
		return ProductionConfig(), nil
	default:
		return Config{}, fmt.Errorf("%s=%q is not one of local, production, default", EnvVar, name)
	}
}

// ConfigFromEnv selects the profile from PAYMENTS_ENV.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	return ProfileConfig(getenv(EnvVar))
}

// Validate rejects settings that cannot work. Like the Java configuration,
// the breaker's minimum calls must be at least the retry attempts, because
// every attempt is one breaker call and one logical request must not be able
// to open the circuit by itself.
func (c Config) Validate() error {
	var problems []string
	if c.MaxAttempts < 1 {
		problems = append(problems, "max attempts must be at least 1")
	}
	if c.WaitDuration < 0 {
		problems = append(problems, "wait duration must not be negative")
	}
	if c.BackoffMultiplier < 1 {
		problems = append(problems, "backoff multiplier must be at least 1")
	}
	if c.RandomizationFactor < 0 || c.RandomizationFactor >= 1 {
		problems = append(problems, "randomization factor must be in [0, 1)")
	}
	if c.SlidingWindowSize < 1 {
		problems = append(problems, "sliding window size must be at least 1")
	}
	if c.MinimumCalls < 1 || c.MinimumCalls > c.SlidingWindowSize {
		problems = append(problems, "minimum calls must be in [1, sliding window size]")
	}
	if c.MinimumCalls < c.MaxAttempts {
		problems = append(problems, "minimum calls must be at least max attempts")
	}
	if c.FailureRateThreshold <= 0 || c.FailureRateThreshold > 100 {
		problems = append(problems, "failure rate threshold must be in (0, 100]")
	}
	if c.OpenDuration <= 0 {
		problems = append(problems, "open duration must be positive")
	}
	if c.HalfOpenCalls < 1 {
		problems = append(problems, "half-open calls must be at least 1")
	}
	if c.MaxConcurrentCalls < 1 {
		problems = append(problems, "max concurrent calls must be at least 1")
	}
	if c.Timeout <= 0 {
		problems = append(problems, "timeout must be positive")
	}
	if len(problems) > 0 {
		return errors.New("resilience: invalid config: " + strings.Join(problems, "; "))
	}
	return nil
}

// MaxBudget is the worst-case duration of one logical call: every attempt
// runs to its timeout plus the largest randomized backoff between attempts.
// Use it to size leases that must outlive a provider call.
func (c Config) MaxBudget() time.Duration {
	total := time.Duration(c.MaxAttempts) * c.Timeout
	interval := float64(c.WaitDuration)
	for attempt := 1; attempt < c.MaxAttempts; attempt++ {
		total += time.Duration(interval * (1 + c.RandomizationFactor))
		interval *= c.BackoffMultiplier
	}
	return total
}
