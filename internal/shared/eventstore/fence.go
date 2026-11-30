package eventstore

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// ErrFenceNotSettled means a transaction that may still write a position at
// or below the fence is in flight. Retry later with the same fence.
var ErrFenceNotSettled = errors.New("eventstore: fence not settled")

// Fence is a positional horizon for projections.
//
// global_position comes from a sequence, so a transaction can hold a lower
// position than one that commits before it. Reading "everything after my
// checkpoint" could then skip the lower position forever. A fence closes that
// window: Position is the highest position allocated when the fence was
// captured, and Boundary is a transaction id allocated right after. Append
// assigns its XID before drawing a position, so every position <= Position
// belongs to a transaction older than Boundary. Once the oldest running
// transaction is >= Boundary (Settled), every such position is either
// committed and visible or rolled back for good.
type Fence struct {
	Position int64
	Boundary uint64
}

// CaptureFence reads the current sequence horizon and allocates the boundary
// XID. db must not be inside a transaction: pass the pool so each statement
// commits on its own, otherwise the fence can never settle.
func CaptureFence(ctx context.Context, db postgres.DBTX) (Fence, error) {
	var fence Fence
	if err := db.QueryRow(ctx,
		`SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM event_store_global_position_seq`,
	).Scan(&fence.Position); err != nil {
		return Fence{}, fmt.Errorf("eventstore: read position horizon: %w", err)
	}
	var boundary string
	if err := db.QueryRow(ctx, `SELECT pg_current_xact_id()::text`).Scan(&boundary); err != nil {
		return Fence{}, fmt.Errorf("eventstore: allocate fence boundary: %w", err)
	}
	parsed, err := strconv.ParseUint(boundary, 10, 64)
	if err != nil {
		return Fence{}, fmt.Errorf("eventstore: parse fence boundary: %w", err)
	}
	fence.Boundary = parsed
	return fence, nil
}

// Settled reports whether every transaction older than the boundary has
// finished, so positions at or below the fence can no longer appear.
func (f Fence) Settled(ctx context.Context, db postgres.DBTX) (bool, error) {
	var settled bool
	if err := db.QueryRow(ctx,
		`SELECT pg_snapshot_xmin(pg_current_snapshot()) >= $1::text::xid8`,
		strconv.FormatUint(f.Boundary, 10),
	).Scan(&settled); err != nil {
		return false, fmt.Errorf("eventstore: check fence: %w", err)
	}
	return settled, nil
}

// ReadAllAfter returns up to limit events with after < global_position <=
// fence.Position in position order, optionally limited to streamTypes. It
// returns ErrFenceNotSettled instead of a batch that could hide a lower
// position committed later.
func (s *Store) ReadAllAfter(ctx context.Context, db postgres.DBTX, after int64, fence Fence, limit int, streamTypes ...string) ([]RecordedEvent, error) {
	if limit < 1 {
		return nil, fmt.Errorf("%w: limit must be positive", ErrInvalidEvent)
	}
	settled, err := fence.Settled(ctx, db)
	if err != nil {
		return nil, err
	}
	if !settled {
		return nil, ErrFenceNotSettled
	}
	query := `SELECT ` + selectColumns + ` FROM event_store
		WHERE global_position > $1 AND global_position <= $2`
	args := []any{after, fence.Position, limit}
	if len(streamTypes) > 0 {
		query += ` AND stream_type = ANY($4)`
		args = append(args, streamTypes)
	}
	query += ` ORDER BY global_position LIMIT $3`
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("eventstore: read all after %d: %w", after, err)
	}
	return s.collect(ctx, db, rows)
}

// Tailer feeds one projection: it keeps a fence across calls until the
// projection has caught up to it, so a busy store cannot starve the fence.
// A Tailer is not safe for concurrent use.
type Tailer struct {
	store       *Store
	db          postgres.DBTX
	streamTypes []string
	fence       *Fence
}

// NewTailer returns a tailer reading through db (a pool, not a transaction).
func (s *Store) NewTailer(db postgres.DBTX, streamTypes ...string) *Tailer {
	return &Tailer{store: s, db: db, streamTypes: append([]string(nil), streamTypes...)}
}

// Next returns up to limit events after the checkpoint position that are
// safe to project. An empty result means nothing is safe yet.
func (t *Tailer) Next(ctx context.Context, after int64, limit int) ([]RecordedEvent, error) {
	if t.fence == nil {
		fence, err := CaptureFence(ctx, t.db)
		if err != nil {
			return nil, err
		}
		t.fence = &fence
	}
	events, err := t.store.ReadAllAfter(ctx, t.db, after, *t.fence, limit, t.streamTypes...)
	if errors.Is(err, ErrFenceNotSettled) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(events) < limit {
		t.fence = nil // caught up with this fence; capture a newer one next time
	}
	return events, nil
}

// LoadCheckpoint returns the last projected position of projection, creating
// the checkpoint row at 0 when missing. Inside tx it locks the row so two
// runners of the same projection serialize.
func LoadCheckpoint(ctx context.Context, tx pgx.Tx, projection string) (int64, error) {
	if _, err := tx.Exec(ctx,
		`INSERT INTO projection_checkpoints (projection) VALUES ($1) ON CONFLICT (projection) DO NOTHING`,
		projection); err != nil {
		return 0, fmt.Errorf("eventstore: create checkpoint: %w", err)
	}
	var position int64
	if err := tx.QueryRow(ctx,
		`SELECT last_position FROM projection_checkpoints WHERE projection = $1 FOR UPDATE`,
		projection).Scan(&position); err != nil {
		return 0, fmt.Errorf("eventstore: load checkpoint: %w", err)
	}
	return position, nil
}

// SaveCheckpoint advances projection to position in the same transaction as
// the projected rows. It never moves a checkpoint backwards.
func SaveCheckpoint(ctx context.Context, tx pgx.Tx, projection string, position int64, transactionID uint64) error {
	_, err := tx.Exec(ctx, `
		UPDATE projection_checkpoints
		SET last_position = $2, last_transaction_id = $3::text::xid8, updated_at = NOW()
		WHERE projection = $1 AND last_position <= $2`,
		projection, position, strconv.FormatUint(transactionID, 10))
	if err != nil {
		return fmt.Errorf("eventstore: save checkpoint: %w", err)
	}
	return nil
}
