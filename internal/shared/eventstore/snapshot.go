package eventstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// Snapshot is a serialized aggregate state at StreamVersion. Snapshots are a
// read optimization only; the stream stays the source of truth.
type Snapshot struct {
	StreamType    string
	StreamID      uuid.UUID
	StreamVersion int64
	SchemaVersion int
	State         json.RawMessage
	TakenAt       time.Time
}

// SaveSnapshot stores snap, replacing an older snapshot of the same stream.
// A snapshot never moves backwards: saving a version at or below the stored
// one is a no-op.
func (s *Store) SaveSnapshot(ctx context.Context, db postgres.DBTX, snap Snapshot) error {
	if snap.StreamType == "" || len(snap.StreamType) > maxStreamTypeLength || snap.StreamID == uuid.Nil {
		return fmt.Errorf("%w: snapshot stream is required", ErrInvalidEvent)
	}
	if snap.StreamVersion < 1 || snap.SchemaVersion < 1 {
		return fmt.Errorf("%w: snapshot versions must be positive", ErrInvalidEvent)
	}
	if !json.Valid(snap.State) {
		return fmt.Errorf("%w: snapshot state is not valid JSON", ErrInvalidEvent)
	}
	_, err := db.Exec(ctx, `
		INSERT INTO snapshots (stream_type, stream_id, stream_version, schema_version, state)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (stream_type, stream_id) DO UPDATE
		SET stream_version = EXCLUDED.stream_version,
		    schema_version = EXCLUDED.schema_version,
		    state = EXCLUDED.state,
		    taken_at = NOW()
		WHERE snapshots.stream_version < EXCLUDED.stream_version`,
		snap.StreamType, snap.StreamID, snap.StreamVersion, snap.SchemaVersion, string(snap.State))
	if err != nil {
		return fmt.Errorf("eventstore: save snapshot: %w", err)
	}
	return nil
}

// LoadSnapshot returns the latest snapshot of a stream, or false when none
// exists.
func (s *Store) LoadSnapshot(ctx context.Context, db postgres.DBTX, streamType string, streamID uuid.UUID) (Snapshot, bool, error) {
	snap := Snapshot{StreamType: streamType, StreamID: streamID}
	var state string
	err := db.QueryRow(ctx, `
		SELECT stream_version, schema_version, state::text, taken_at
		FROM snapshots WHERE stream_type = $1 AND stream_id = $2`, streamType, streamID,
	).Scan(&snap.StreamVersion, &snap.SchemaVersion, &state, &snap.TakenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Snapshot{}, false, nil
	}
	if err != nil {
		return Snapshot{}, false, fmt.Errorf("eventstore: load snapshot: %w", err)
	}
	snap.State = json.RawMessage(state)
	return snap, true, nil
}
