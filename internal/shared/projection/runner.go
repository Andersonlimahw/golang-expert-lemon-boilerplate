// Package projection runs fenced, checkpointed asynchronous read models.
package projection

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

const DefaultBatchSize = 200

// Projector applies one stream to one rebuildable read model.
type Projector interface {
	Name() string
	StreamType() string
	Apply(context.Context, pgx.Tx, eventstore.RecordedEvent) error
	Truncate(context.Context, pgx.Tx) error
}

// Runner polls projectors sequentially. Checkpoint rows serialize replicas;
// the event-store fence prevents a late commit with a lower sequence position
// from being skipped.
type Runner struct {
	db         *pgxpool.Pool
	store      *eventstore.Store
	projectors []Projector
	tailers    map[string]*eventstore.Tailer
	batchSize  int
	logger     *slog.Logger
	mu         sync.Mutex
}

func NewRunner(db *pgxpool.Pool, store *eventstore.Store, projectors []Projector, batchSize int, logger *slog.Logger) (*Runner, error) {
	if db == nil || store == nil || len(projectors) == 0 {
		return nil, errors.New("projection: database, event store, and projectors are required")
	}
	if batchSize <= 0 {
		batchSize = DefaultBatchSize
	}
	if logger == nil {
		logger = slog.Default()
	}
	seen := make(map[string]struct{}, len(projectors))
	tailers := make(map[string]*eventstore.Tailer, len(projectors))
	for _, projector := range projectors {
		if projector == nil || projector.Name() == "" || projector.StreamType() == "" {
			return nil, errors.New("projection: projector name and stream type are required")
		}
		if _, exists := seen[projector.Name()]; exists {
			return nil, fmt.Errorf("projection: duplicate projector %q", projector.Name())
		}
		seen[projector.Name()] = struct{}{}
		tailers[projector.Name()] = store.NewTailer(db, projector.StreamType())
	}
	return &Runner{db: db, store: store, projectors: append([]Projector(nil), projectors...), tailers: tailers, batchSize: batchSize, logger: logger}, nil
}

func (r *Runner) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		for _, projector := range r.projectors {
			if _, err := r.Poll(ctx, projector.Name()); err != nil && ctx.Err() == nil {
				r.logger.Warn("projection poll failed", "projection", projector.Name(), "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// Poll advances one registered projection through safe event-store positions.
func (r *Runner) Poll(ctx context.Context, name string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var projector Projector
	for _, candidate := range r.projectors {
		if candidate.Name() == name {
			projector = candidate
			break
		}
	}
	if projector == nil {
		return 0, fmt.Errorf("projection: unknown projector %q", name)
	}
	total := 0
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		if _, err := r.db.Exec(ctx, `INSERT INTO projection_checkpoints (projection) VALUES ($1) ON CONFLICT DO NOTHING`, name); err != nil {
			return total, fmt.Errorf("projection: ensure checkpoint: %w", err)
		}
		var after int64
		if err := r.db.QueryRow(ctx, `SELECT last_position FROM projection_checkpoints WHERE projection = $1`, name).Scan(&after); err != nil {
			return total, fmt.Errorf("projection: read checkpoint: %w", err)
		}
		events, err := r.tailers[name].Next(ctx, after, r.batchSize)
		if err != nil {
			return total, fmt.Errorf("projection: read fenced events: %w", err)
		}
		if len(events) == 0 {
			return total, nil
		}
		saved := false
		err = postgres.WithTx(ctx, r.db, func(tx pgx.Tx) error {
			var locked int64
			err := tx.QueryRow(ctx, `SELECT last_position FROM projection_checkpoints WHERE projection = $1 FOR UPDATE SKIP LOCKED`, name).Scan(&locked)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("projection: lock checkpoint: %w", err)
			}
			if locked != after {
				return nil
			}
			for _, event := range events {
				if err := projector.Apply(ctx, tx, event); err != nil {
					return fmt.Errorf("projection: apply %s at %d: %w", name, event.GlobalPosition, err)
				}
			}
			last := events[len(events)-1]
			if err := eventstore.SaveCheckpoint(ctx, tx, name, last.GlobalPosition, last.TransactionID); err != nil {
				return err
			}
			saved = true
			return nil
		})
		if err != nil {
			return total, err
		}
		if !saved {
			// Another replica owns this checkpoint or advanced it after our
			// read. Its commit (or the next scheduled poll) will make progress.
			return total, nil
		}
		total += len(events)
		if len(events) < r.batchSize {
			return total, nil
		}
	}
}

// Rebuild resets and replays exactly one projection in one transaction. The
// caller must hold the exclusive maintenance guard so no serving process or
// live projector can race the truncate.
func Rebuild(ctx context.Context, db *pgxpool.Pool, store *eventstore.Store, projector Projector, batchSize int) error {
	if db == nil || store == nil || projector == nil {
		return errors.New("projection: rebuild dependencies are required")
	}
	if batchSize <= 0 {
		batchSize = DefaultBatchSize
	}
	fence, err := eventstore.CaptureFence(ctx, db)
	if err != nil {
		return fmt.Errorf("projection: capture rebuild fence: %w", err)
	}
	for {
		settled, err := fence.Settled(ctx, db)
		if err != nil {
			return err
		}
		if settled {
			break
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return postgres.WithTx(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projection_checkpoints (projection) VALUES ($1) ON CONFLICT (projection) DO NOTHING`, projector.Name()); err != nil {
			return fmt.Errorf("projection: create rebuild checkpoint: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE projection_checkpoints SET last_position = 0, last_transaction_id = NULL, updated_at = NOW() WHERE projection = $1`, projector.Name()); err != nil {
			return fmt.Errorf("projection: reset checkpoint: %w", err)
		}
		if err := projector.Truncate(ctx, tx); err != nil {
			return fmt.Errorf("projection: truncate %s: %w", projector.Name(), err)
		}
		var after int64
		for {
			events, err := store.ReadAllAfter(ctx, tx, after, fence, batchSize, projector.StreamType())
			if err != nil {
				return fmt.Errorf("projection: replay %s: %w", projector.Name(), err)
			}
			if len(events) == 0 {
				break
			}
			for _, event := range events {
				if err := projector.Apply(ctx, tx, event); err != nil {
					return fmt.Errorf("projection: rebuild %s at %d: %w", projector.Name(), event.GlobalPosition, err)
				}
			}
			last := events[len(events)-1]
			after = last.GlobalPosition
			if err := eventstore.SaveCheckpoint(ctx, tx, projector.Name(), after, last.TransactionID); err != nil {
				return err
			}
			if len(events) < batchSize {
				break
			}
		}
		return nil
	})
}
