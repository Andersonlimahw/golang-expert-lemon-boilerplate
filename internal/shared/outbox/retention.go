package outbox

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// RetentionConfig bounds one cleanup sweep. Zero values take the defaults.
type RetentionConfig struct {
	// PublishedOutboxTTL keeps published outbox rows this long. Default 7 days.
	PublishedOutboxTTL time.Duration
	// ProcessedEventsTTL keeps inbox dedupe rows this long. Default 30 days.
	ProcessedEventsTTL time.Duration
	// ExpiredRefreshTokensTTL keeps refresh-token projection rows for a grace
	// period after expiry. Default 7 days; unexpired and recently expired rows
	// remain available for replay detection.
	ExpiredRefreshTokensTTL time.Duration
	// BatchSize is the row limit of each DELETE. Default 500.
	BatchSize int
	// MaxBatches bounds the DELETE statements per table per sweep. Default 20.
	MaxBatches int
}

func (c RetentionConfig) withDefaults() RetentionConfig {
	if c.PublishedOutboxTTL <= 0 {
		c.PublishedOutboxTTL = 7 * 24 * time.Hour
	}
	if c.ProcessedEventsTTL <= 0 {
		c.ProcessedEventsTTL = 30 * 24 * time.Hour
	}
	if c.ExpiredRefreshTokensTTL <= 0 {
		c.ExpiredRefreshTokensTTL = 7 * 24 * time.Hour
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 500
	}
	if c.MaxBatches <= 0 {
		c.MaxBatches = 20
	}
	return c
}

// RetentionResult counts deleted rows.
type RetentionResult struct {
	PublishedOutboxDeleted      int64
	ProcessedEventsDeleted      int64
	ExpiredRefreshTokensDeleted int64
}

// RuntimeConfig combines the scheduled sweep interval and the per-table
// retention bounds.
type RuntimeConfig struct {
	Interval time.Duration
	Cleanup  RetentionConfig
}

// RuntimeConfigFromEnv reads the reference-compatible retention settings.
// Durations accept Go syntax (7d is not a Go unit) and the ISO-8601 subset
// used by the reference, including P7D and PT1H.
func RuntimeConfigFromEnv(getenv func(string) string) (RuntimeConfig, error) {
	if getenv == nil {
		return RuntimeConfig{}, fmt.Errorf("outbox: environment reader is required")
	}
	cfg := RuntimeConfig{
		Interval: time.Hour,
		Cleanup:  RetentionConfig{}.withDefaults(),
	}
	if raw := strings.TrimSpace(getenv("RETENTION_CLEANUP_INTERVAL_MS")); raw != "" {
		milliseconds, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || milliseconds <= 0 || milliseconds > int64((time.Duration(1<<63-1))/time.Millisecond) {
			return RuntimeConfig{}, fmt.Errorf("outbox: RETENTION_CLEANUP_INTERVAL_MS must be a positive duration in milliseconds")
		}
		cfg.Interval = time.Duration(milliseconds) * time.Millisecond
	}
	for _, item := range []struct {
		name string
		dst  *time.Duration
	}{
		{"PUBLISHED_OUTBOX_RETENTION", &cfg.Cleanup.PublishedOutboxTTL},
		{"PROCESSED_EVENTS_RETENTION", &cfg.Cleanup.ProcessedEventsTTL},
		{"EXPIRED_REFRESH_TOKENS_RETENTION", &cfg.Cleanup.ExpiredRefreshTokensTTL},
	} {
		raw := strings.TrimSpace(getenv(item.name))
		if raw == "" {
			continue
		}
		value, err := parseRetentionDuration(raw)
		if err != nil || value <= 0 {
			return RuntimeConfig{}, fmt.Errorf("outbox: %s must be a positive Go or ISO-8601 duration", item.name)
		}
		*item.dst = value
	}
	return cfg, nil
}

// PurgeAged deletes published outbox rows and processed_events rows older
// than their TTL relative to now, in short batches so no statement holds
// many locks. Unpublished outbox rows (including parked ones) and the
// immutable event_store are never touched. A sweep stops after MaxBatches;
// the next sweep continues where it left off.
func PurgeAged(ctx context.Context, db postgres.DBTX, now time.Time, cfg RetentionConfig) (RetentionResult, error) {
	cfg = cfg.withDefaults()
	var result RetentionResult
	var err error
	result.PublishedOutboxDeleted, err = deleteInBatches(ctx, db, `
		DELETE FROM outbox_events
		WHERE id IN (
			SELECT id FROM outbox_events
			WHERE published_at IS NOT NULL AND published_at < $1
			ORDER BY published_at
			LIMIT $2)`, now.Add(-cfg.PublishedOutboxTTL), cfg)
	if err != nil {
		return result, fmt.Errorf("outbox: purge published rows: %w", err)
	}
	result.ProcessedEventsDeleted, err = deleteInBatches(ctx, db, `
		DELETE FROM processed_events
		WHERE (consumer, event_id) IN (
			SELECT consumer, event_id FROM processed_events
			WHERE processed_at < $1
			ORDER BY processed_at
			LIMIT $2)`, now.Add(-cfg.ProcessedEventsTTL), cfg)
	if err != nil {
		return result, fmt.Errorf("outbox: purge processed events: %w", err)
	}
	result.ExpiredRefreshTokensDeleted, err = deleteInBatches(ctx, db, `
		DELETE FROM refresh_tokens
		WHERE id IN (
			SELECT id FROM refresh_tokens
			WHERE expires_at < $1
			ORDER BY expires_at
			LIMIT $2)`, now.Add(-cfg.ExpiredRefreshTokensTTL), cfg)
	if err != nil {
		return result, fmt.Errorf("outbox: purge expired refresh tokens: %w", err)
	}
	return result, nil
}

func parseRetentionDuration(value string) (time.Duration, error) {
	if parsed, err := time.ParseDuration(value); err == nil {
		return parsed, nil
	}
	if !strings.HasPrefix(value, "P") || len(value) == 1 {
		return 0, fmt.Errorf("invalid duration")
	}
	var total time.Duration
	var digits strings.Builder
	inTime := false
	for _, char := range value[1:] {
		if char == 'T' && !inTime {
			inTime = true
			continue
		}
		if char >= '0' && char <= '9' {
			digits.WriteRune(char)
			continue
		}
		if digits.Len() == 0 {
			return 0, fmt.Errorf("invalid duration")
		}
		amount, err := strconv.ParseInt(digits.String(), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration")
		}
		digits.Reset()
		var unit time.Duration
		switch char {
		case 'D':
			if inTime {
				return 0, fmt.Errorf("invalid duration")
			}
			unit = 24 * time.Hour
		case 'H':
			if !inTime {
				return 0, fmt.Errorf("invalid duration")
			}
			unit = time.Hour
		case 'M':
			if !inTime {
				return 0, fmt.Errorf("invalid duration")
			}
			unit = time.Minute
		case 'S':
			if !inTime {
				return 0, fmt.Errorf("invalid duration")
			}
			unit = time.Second
		default:
			return 0, fmt.Errorf("invalid duration")
		}
		if amount > int64((time.Duration(1<<63-1))/unit) {
			return 0, fmt.Errorf("invalid duration")
		}
		total += time.Duration(amount) * unit
	}
	if digits.Len() != 0 || total <= 0 {
		return 0, fmt.Errorf("invalid duration")
	}
	return total, nil
}

func deleteInBatches(ctx context.Context, db postgres.DBTX, sql string, cutoff time.Time, cfg RetentionConfig) (int64, error) {
	var total int64
	for range cfg.MaxBatches {
		tag, err := db.Exec(ctx, sql, cutoff, cfg.BatchSize)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < int64(cfg.BatchSize) {
			break
		}
	}
	return total, nil
}
