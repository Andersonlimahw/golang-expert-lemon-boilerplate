package outbox

import (
	"context"
	"fmt"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// RetentionConfig bounds one cleanup sweep. Zero values take the defaults.
type RetentionConfig struct {
	// PublishedOutboxTTL keeps published outbox rows this long. Default 7 days.
	PublishedOutboxTTL time.Duration
	// ProcessedEventsTTL keeps inbox dedupe rows this long. Default 30 days.
	ProcessedEventsTTL time.Duration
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
	PublishedOutboxDeleted int64
	ProcessedEventsDeleted int64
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
	return result, nil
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
